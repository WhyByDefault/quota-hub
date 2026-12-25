package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"freetier2api-plugin/internal/admin"
	"freetier2api-plugin/internal/core"
	"freetier2api-plugin/internal/state"
)

const healthUnavailable = "channel_unavailable"

var healthCooldowns = [...]time.Duration{5 * time.Minute, 15 * time.Minute, time.Hour, 6 * time.Hour}

type healthRuntime struct {
	mu      sync.Mutex
	seq     uint64
	changed map[string]uint64
	reset   map[string]uint64
	probes  map[string]uint64
	checks  map[string]*healthCheckRun
	wake    chan struct{}
}

type healthTarget struct {
	account  string
	model    string
	vendor   string
	aliasKey string
}

type healthAttempt struct {
	target healthTarget
	seq    uint64
	probe  string
}

func healthTargetFor(vendorID, fileID, authID, model string) healthTarget {
	account := admin.AccountID(vendorID, fileID, authID)
	return healthTarget{account: account, vendor: vendorID, model: state.AccountModelKey(account, model),
		aliasKey: strings.ToLower(strings.TrimSpace(vendorID)) + ":" + strings.TrimSpace(model)}
}

func healthDigest(value string) string {
	digest := sha256.Sum256([]byte(strings.ToLower(strings.TrimSpace(value))))
	return hex.EncodeToString(digest[:])
}

func (p preparedExecution) healthTarget() healthTarget {
	return healthTargetFor(p.vendor.ID(), p.credential.FileIDValue(), p.rpc.AuthID, p.model)
}

func (a *App) healthEligibility(target healthTarget) (eligible, probing bool) {
	if target.account == "" {
		return true, false
	}
	a.health.mu.Lock()
	defer a.health.mu.Unlock()
	allowed, probe := a.healthAdmissionLocked(target, a.now())
	return allowed, probe != ""
}

// healthAdmissionLocked 先应用账号级状态，再应用模型级状态。只有两个维度
// 都允许出站时才预留试探名额，避免阻塞的模型耗掉账号的复测机会。
func (a *App) healthAdmissionLocked(target healthTarget, now time.Time) (bool, string) {
	if a.health.checks[target.account] != nil {
		return false, ""
	}
	rows := a.store.HealthRecords(target.account, target.model)
	var probe string
	for _, key := range []string{target.account, target.model} {
		row := rows[key]
		if row.ManualReason != "" || a.health.probes[key] != 0 {
			return false, ""
		}
		if row.NextProbeAt != nil {
			if now.Before(*row.NextProbeAt) {
				return false, ""
			}
			if probe == "" {
				probe = key
			}
		}
	}
	return true, probe
}

func (a *App) beginHealthAttempt(target healthTarget) (healthAttempt, error) {
	return a.beginRoutedHealthAttempt(target, "")
}

func (a *App) beginRoutedHealthAttempt(target healthTarget, requested string) (healthAttempt, error) {
	attempt := healthAttempt{target: target}
	if target.account == "" {
		return attempt, nil
	}
	a.health.mu.Lock()
	defer a.health.mu.Unlock()
	allowed, probe := a.healthAdmissionLocked(target, a.now())
	if !allowed || a.store.ModelRouteBlocked(target.model, target.aliasKey, requested) {
		return attempt, core.RetryablePluginError(healthUnavailable, "所选渠道暂不可用，请稍后重试。", http.StatusServiceUnavailable)
	}
	a.health.seq++
	attempt.seq, attempt.probe = a.health.seq, probe
	if probe != "" {
		a.health.probes[probe] = attempt.seq
	}
	return attempt, nil
}

// healthFailure 沿用供应商已分类的作用域。一般的 429 影响该账号，
// 明确的模型权限或模型额度耗尽只影响该账号下的模型。
func healthFailure(d core.ExecutionDiagnostic) (modelOnly bool, manualReason string, cooldown bool) {
	switch d.Category {
	case core.FailureKindCredential, core.FailureKindSessionDead:
		return false, "reauthenticate", false
	case core.FailureKindHardCredit, core.FailureKindQuota:
		return false, "quota_exhausted", false
	case core.FailureKindModelBlocked:
		if d.Action == "quota_exhausted" {
			return true, "quota_exhausted", false
		}
		return true, "model_unavailable", false
	case core.FailureKindRateLimit, core.FailureKindSoftRate:
		return false, "", true
	default:
		return false, "", false
	}
}

// finishHealthAttempt 只允许获得本次试探名额的请求解除冷却。
// 状态变更前已在途的请求不会清除或拉长新一轮状态。
func (a *App) finishHealthAttempt(attempt healthAttempt, diagnostic core.ExecutionDiagnostic, failure *core.PluginError, canceled bool) {
	if attempt.seq == 0 {
		return
	}
	a.health.mu.Lock()
	defer a.health.mu.Unlock()
	target := attempt.target
	if attempt.probe != "" && a.health.probes[attempt.probe] == attempt.seq {
		delete(a.health.probes, attempt.probe)
	}
	if canceled || a.health.checks[target.account] != nil {
		return
	}
	modelOnly, reason, cooling := healthFailure(diagnostic)
	key := target.account
	if modelOnly {
		key = target.model
	}
	if failure != nil && reason == "" && !cooling && attempt.probe == "" {
		return
	}
	if reason == "" && !cooling && diagnostic.Action == "check_request" {
		// 参数、内容或上下文错误不能判断半开渠道的可用性。
		return
	}
	if a.health.reset[target.account] > attempt.seq || a.health.reset[target.model] > attempt.seq {
		return
	}
	if a.health.changed[target.account] > attempt.seq || a.health.changed[target.model] > attempt.seq {
		// 同批普通请求中的硬故障仍可升级一个刚建立的冷却。
		if reason == "" {
			return
		}
	}
	if failure == nil {
		if attempt.probe != "" {
			a.clearHealthLocked(attempt.probe)
		}
		return
	}
	if attempt.probe != "" && reason == "" {
		key = attempt.probe
	}
	if key == "" {
		return
	}
	rows := a.store.HealthRecords(key, attempt.probe)
	row := rows[key]
	if row.ManualReason != "" || (row.NextProbeAt != nil && attempt.probe != key && reason == "") {
		return
	}
	if reason != "" {
		// 新硬故障使之前的自检失效，避免把历史通过误作本轮恢复。
		row.SelfCheck = nil
		row.Stage, row.NextProbeAt, row.ManualReason = 0, nil, reason
	} else {
		row.Stage = min(max(row.Stage, 0)+1, len(healthCooldowns))
		minutes := a.SnapshotState().HealthMaxCooldownMinutes
		if minutes == 0 {
			minutes = a.Config().HealthMaxCooldownMinutes
		}
		limit := time.Duration(minutes) * time.Minute
		if limit <= 0 {
			limit = healthCooldowns[len(healthCooldowns)-1]
		}
		backoff := limit
		if row.Stage < len(healthCooldowns) {
			backoff = min(healthCooldowns[row.Stage-1], limit)
		}
		delay := max(backoff, healthRetryAfter(failure))
		next := a.now().Add(delay).UTC()
		row.NextProbeAt = &next
	}
	row.Error = diagnostic
	row.VendorID = target.vendor
	a.setHealthLocked(key, row)
	if reason != "" {
		a.tasks.NotifyHealthTransition("渠道需要人工恢复", key, reason)
	}
}

func healthRetryAfter(failure *core.PluginError) time.Duration {
	// 避免未经约束的宿主数值溢出 time.Duration。
	return time.Duration(min(failure.RetryAfterSeconds, 86400*365)) * time.Second
}

func (a *App) clearHealthLocked(key string) {
	previous := a.store.HealthRecords(key)[key]
	a.setHealthLocked(key, state.ChannelHealth{VendorID: previous.VendorID, SelfCheck: previous.SelfCheck})
	a.health.reset[key] = a.health.seq
	a.notifyHealthRecovery(key, previous)
}

func (a *App) notifyHealthRecovery(key string, previous state.ChannelHealth) {
	if recordBlocked(previous) && previous.ManualReason != selfCheckInterrupted && a.SnapshotState().HealthRecovery {
		a.tasks.NotifyHealthTransition("渠道已恢复", key, "recovered")
	}
}

func (a *App) setHealthLocked(key string, row state.ChannelHealth) {
	a.health.seq++
	a.health.changed[key] = a.health.seq
	a.store.Mutate(func(current *state.State) {
		if current.ChannelHealth == nil {
			current.ChannelHealth = map[string]state.ChannelHealth{}
		}
		if row.ManualReason == "" && row.NextProbeAt == nil && row.SelfCheck == nil {
			delete(current.ChannelHealth, key)
			return
		}
		current.ChannelHealth[key] = row
	})
	a.wakeHealthMonitor()
}

func (a *App) wakeHealthMonitor() {
	select {
	case a.health.wake <- struct{}{}:
	default:
	}
}

func canceledHealthAttempt(ctx context.Context, err error) bool {
	return errors.Is(ctx.Err(), context.Canceled) || errors.Is(err, context.Canceled)
}
