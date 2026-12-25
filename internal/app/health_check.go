package app

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"freetier2api-plugin/cpasdk/pluginabi"
	"freetier2api-plugin/cpasdk/pluginapi"
	"freetier2api-plugin/internal/admin"
	"freetier2api-plugin/internal/core"
	"freetier2api-plugin/internal/hostbridge"
	"freetier2api-plugin/internal/state"
)

const (
	selfCheckTimeout     = 30 * time.Second
	selfCheckInterrupted = "self_check_interrupted"
)

type healthCheckRun struct {
	phase  string
	quota  string
	cancel context.CancelFunc
	done   chan struct{}
}

func (d adminDeps) AuthorizationSaved(fileName string, raw []byte) {
	d.app.authorizationSaved(fileName, raw, false)
}

func (a *App) authorizationSaved(fileName string, raw []byte, waitForHost bool) {
	if strings.TrimSpace(fileName) == "" || len(raw) == 0 {
		return
	}
	credential, ok := a.registry.ParseCredential(raw, fileName, nil)
	if !ok {
		// 保存响应仍沿用原有契约，解析失败由当前健康状态显示。
		var fields map[string]any
		if json.Unmarshal(raw, &fields) == nil {
			if vendor, found := a.registry.Resolve(fileName, providerKey, fields); found {
				target := healthTargetFor(vendor.ID(), core.FileIDFromFileName(fileName), "", "")
				a.recordInvalidAuthorization(target)
			}
		}
		return
	}
	vendor, ok := a.registry.ByID(credential.VendorIDValue())
	if !ok {
		return
	}
	if !a.vendorEnabled(vendor) {
		return
	}
	a.pool.InvalidateCredentialCache()
	a.credentialMu.Lock()
	clear(a.credentialCache)
	a.credentialMu.Unlock()

	target := healthTargetFor(vendor.ID(), credential.FileIDValue(), fileName, "")
	a.queueHealthCheck(vendor, credential, target, "", fileName, waitForHost)
}

func (a *App) recordInvalidAuthorization(target healthTarget) {
	if target.account == "" {
		return
	}
	a.health.mu.Lock()
	defer a.health.mu.Unlock()
	old := a.store.HealthRecords(target.account)[target.account]
	if prior := a.health.checks[target.account]; prior != nil {
		prior.cancel()
		delete(a.health.checks, target.account)
	}
	reason := "invalid_credential"
	if old.ManualReason == "reauthenticate" {
		reason = old.ManualReason
	}
	a.setHealthLocked(target.account, state.ChannelHealth{
		VendorID:     target.vendor,
		ManualReason: reason,
		Error:        healthDiagnostic(&core.Failure{Kind: core.FailureKindCredential}),
		SelfCheck:    &state.HealthSelfCheck{At: a.now().UTC(), Quota: "not_checked", Result: "failed"},
	})
	a.health.reset[target.account] = a.health.seq
	if old.ManualReason == "" {
		a.tasks.NotifyHealthTransition("渠道需要人工恢复", target.account, "invalid_credential")
	}
}

func (a *App) queueHealthCheck(vendor core.Vendor, credential *core.Credential, target healthTarget, model, fileName string, waitForHost bool) bool {
	if target.account == "" {
		return false
	}
	a.backgroundMu.Lock()
	defer a.backgroundMu.Unlock()
	if a.backgroundCtx == nil {
		return false
	}
	ctx, cancel := context.WithCancel(a.backgroundCtx)
	run := &healthCheckRun{phase: "quota", cancel: cancel, done: make(chan struct{})}

	a.health.mu.Lock()
	previousRun := a.health.checks[target.account]
	if previousRun != nil && fileName == "" {
		a.health.mu.Unlock()
		cancel()
		return false
	}
	if previousRun != nil {
		previousRun.cancel()
	}
	a.health.checks[target.account] = run
	account := a.store.HealthRecords(target.account)[target.account]
	if account.ManualReason == "" {
		pending := account
		pending.VendorID = vendor.ID()
		pending.ManualReason = selfCheckInterrupted
		a.setHealthLocked(target.account, pending)
	}
	a.health.seq++
	a.health.reset[target.account] = a.health.seq
	a.health.mu.Unlock()

	a.backgroundWG.Add(1)
	go func() {
		defer a.backgroundWG.Done()
		defer close(run.done)
		defer cancel()
		defer func() {
			a.health.mu.Lock()
			if a.health.checks[target.account] == run {
				delete(a.health.checks, target.account)
			}
			a.health.mu.Unlock()
		}()
		if previousRun != nil {
			<-previousRun.done
		}
		if waitForHost && !a.waitForSavedAuthorization(ctx, fileName, credential) {
			a.finishAuthorizationCheck(run, target, "", account, state.HealthSelfCheck{}, nil, true)
			return
		}
		checkCtx, stop := context.WithTimeout(ctx, selfCheckTimeout)
		defer stop()
		result, probedModel, err := a.checkAuthorization(checkCtx, vendor, credential, model, func(quota string) {
			a.health.mu.Lock()
			run.phase = "connectivity"
			run.quota = quota
			a.health.mu.Unlock()
		})
		if err == nil && ctx.Err() == nil && (fileName != "" || recordBlocked(account)) {
			a.health.mu.Lock()
			run.phase = "confirming"
			a.health.mu.Unlock()
			result.HostCooldownReset = a.resetVerifiedHostCooldown(checkCtx, target.account, run, credential)
		}
		if ctx.Err() == nil {
			a.finishAuthorizationCheck(run, target, probedModel, account, result, err, false)
		}
	}()
	return true
}

func (a *App) resetVerifiedHostCooldown(ctx context.Context, accountID string, run *healthCheckRun, verified *core.Credential) string {
	fileID := verified.FileIDValue()
	entries, err := hostbridge.ListAuths(ctx, "", a.registry)
	if err != nil {
		return "unavailable"
	}
	for _, entry := range entries {
		if entry.Provider != providerKey || entry.Disabled || entry.AuthIndex == "" || hostbridge.AccountIdentity(entry) != fileID {
			continue
		}
		raw, found := hostbridge.AuthJSON(ctx, "", entry.AuthIndex)
		if !found {
			continue
		}
		credential, ok := a.registry.ParseCredential(raw, fileID, nil)
		if !ok || !sameVerifiedAuthorization(verified, credential) {
			continue
		}
		a.health.mu.Lock()
		current := a.health.checks[accountID] == run && ctx.Err() == nil
		a.health.mu.Unlock()
		if !current {
			return "unavailable"
		}
		request := pluginapi.HostRoutingResetCooldownRequest{AuthIndex: entry.AuthIndex}
		raw, err = hostbridge.CallCtx(ctx, pluginabi.MethodHostRoutingResetCooldown, request)
		var response pluginapi.HostRoutingResetCooldownResponse
		if err == nil && json.Unmarshal(raw, &response) == nil && response.AuthIndex == entry.AuthIndex {
			return "cleared"
		}
		return "unavailable"
	}
	return "unavailable"
}

// 原生登录 RPC 返回后才由 CPA 保存。仅当宿主读回本次登录的凭证后才做自检。
func (a *App) waitForSavedAuthorization(ctx context.Context, fileName string, expected *core.Credential) bool {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	for {
		raw, err := hostbridge.FetchAuthJSON(ctx, "", fileName, a.registry)
		if err == nil {
			if current, ok := a.registry.ParseCredential(raw, fileName, nil); ok && sameVerifiedAuthorization(expected, current) {
				return true
			}
		}
		select {
		case <-ctx.Done():
			return false
		case <-ticker.C:
		}
	}
}

func sameVerifiedAuthorization(expected, current *core.Credential) bool {
	return current.VendorIDValue() == expected.VendorIDValue() &&
		current.TokenValue() == expected.TokenValue() && current.RefreshTokenValue() == expected.RefreshTokenValue()
}

func healthDiagnostic(err error) core.ExecutionDiagnostic {
	d, _ := core.DiagnoseExecutionError(err)
	return healthDiagnosticFallback(d, err)
}

func healthDiagnosticFallback(d core.ExecutionDiagnostic, err error) core.ExecutionDiagnostic {
	// 部分免费额度接口已先翻译为 PluginError。只从固定状态恢复处置，
	// 源站状态和业务码仍保持未知，避免把宿主映射误写为源站字段。
	var e *core.PluginError
	if d.Category == core.FailureKindTransient && errors.As(err, &e) && e != nil {
		switch status := e.HTTPStatus; status {
		case http.StatusUnauthorized, http.StatusPaymentRequired, http.StatusTooManyRequests:
			d, _ = core.DiagnoseExecutionError(&core.Failure{Kind: core.ClassifyStatus(status)})
		}
	}
	return d
}

func (a *App) checkAuthorization(ctx context.Context, vendor core.Vendor, credential *core.Credential, model string, progress func(string)) (state.HealthSelfCheck, string, error) {
	result := state.HealthSelfCheck{Quota: "unsupported", Result: "failed"}
	if provider, supported := core.As[core.QuotaProvider](vendor); supported {
		quota, err := provider.Quota(ctx, credential)
		switch {
		case err != nil:
			result.Quota = "failed"
			return result, "", err
		case quota == nil:
			result.Quota = "failed"
			return result, "", errors.New("missing quota response")
		case a.accountQuotaExhausted(vendor.ID(), quota):
			result.Quota = "exhausted"
			return result, "", &core.Failure{Kind: core.FailureKindHardCredit}
		default:
			result.Quota = "ok"
		}
	}
	progress(result.Quota)
	if model == "" {
		models := a.models.Registered(vendor.ID())
		if len(models) == 0 {
			var err error
			models, err = core.ModelsFor(vendor, ctx, credential)
			if err != nil {
				return result, "", err
			}
		}
		best := 0.0
		for _, item := range a.models.FilterForVendor(vendor.ID(), models) {
			if item.ID == "" {
				continue
			}
			credits, _, _ := a.models.RoutingMetadata(vendor.ID(), item.ID)
			cost := routingCost(credits)
			if model == "" || cost < best || (cost == best && item.ID < model) {
				model, best = item.ID, cost
			}
		}
		if model == "" {
			return result, "", errNoHealthProbeModel
		}
	}
	sink := &healthProbeSink{}
	request := minimalModelRequest(model)
	request.HealthCheck = true
	err := vendor.ExecuteStream(ctx, credential, request, sink)
	switch {
	case sink.failure != nil:
		return result, model, sink.failure
	case sink.received && (err == nil || errors.Is(err, errHealthProbeComplete)):
		result.Result = "passed"
		return result, model, nil
	case err != nil:
		return result, model, err
	default:
		return result, model, errors.New("empty authorization probe response")
	}
}

func minimalModelRequest(model string) *core.ExecuteRequest {
	payload, _ := json.Marshal(map[string]any{
		"model": model, "stream": true, "max_tokens": 1,
		"messages": []map[string]string{{"role": "user", "content": "Reply with only OK."}},
	})
	return &core.ExecuteRequest{Model: model, Stream: true, Payload: payload}
}

var (
	errHealthProbeComplete = errors.New("authorization probe complete")
	errNoHealthProbeModel  = errors.New("no enabled model for authorization check")
)

type healthProbeSink struct {
	received bool
	failure  *core.Failure
	stop     context.CancelFunc
}

func (s *healthProbeSink) Emit(data []byte) error {
	data = executorStreamPayload(data)
	if s.failure = core.OpenAIExecutionError(data); s.failure != nil {
		if s.stop != nil {
			s.stop()
		}
		return s.failure
	}
	var chunk struct {
		Choices []struct {
			FinishReason string `json:"finish_reason"`
			Delta        struct {
				Content   string `json:"content"`
				Reasoning string `json:"reasoning_content"`
			} `json:"delta"`
		} `json:"choices"`
	}
	if json.Unmarshal(data, &chunk) == nil {
		for _, choice := range chunk.Choices {
			if choice.FinishReason != "" || choice.Delta.Content != "" || choice.Delta.Reasoning != "" {
				s.received = true
				if s.stop != nil {
					s.stop()
				}
				return errHealthProbeComplete
			}
		}
	}
	return nil
}

func (s *healthProbeSink) Close(string) error { return nil }

func (a *App) finishAuthorizationCheck(run *healthCheckRun, target healthTarget, model string, previous state.ChannelHealth, result state.HealthSelfCheck, err error, unpublished bool) {
	a.health.mu.Lock()
	defer a.health.mu.Unlock()
	if a.health.checks[target.account] != run {
		return
	}
	delete(a.health.checks, target.account)
	if unpublished {
		a.setHealthLocked(target.account, previous)
		return
	}
	result.At = a.now().UTC()
	row := state.ChannelHealth{VendorID: target.vendor, SelfCheck: &result}
	if err != nil {
		row.Error = healthDiagnostic(err)
		modelOnly, reason, _ := healthFailure(row.Error)
		row.ManualReason = core.FirstNonEmpty(reason, "self_check_failed")
		if errors.Is(err, errNoHealthProbeModel) {
			row.ManualReason = "no_probe_model"
		}
		if target.model != "" && model != "" && !recordBlocked(previous) && (modelOnly || reason == "") {
			firstFailure := a.store.HealthRecords(target.model)[target.model].ManualReason == ""
			a.setHealthLocked(target.model, row)
			a.setHealthLocked(target.account, previous)
			if firstFailure {
				a.tasks.NotifyHealthTransition("渠道模型需要人工恢复", target.model, row.ManualReason)
			}
			return
		}
	}
	// 持续认证故障不能被后续额度或探测失败覆盖。宿主未确认清除时仍需复查。
	if previous.ManualReason == "reauthenticate" && (err != nil || result.Quota != "ok" || result.Result != "passed" || result.HostCooldownReset != "cleared") {
		row.ManualReason = "reauthenticate"
		if err == nil {
			row.Error = previous.Error
		}
	}
	a.setHealthLocked(target.account, row)
	if row.ManualReason == "" {
		a.notifyHealthRecovery(target.account, previous)
	}
	a.health.reset[target.account] = a.health.seq
	if err == nil && row.ManualReason == "" && model != "" {
		a.clearHealthLocked(state.AccountModelKey(target.account, model))
	}
	if row.ManualReason != "" && (previous.ManualReason == "" || previous.ManualReason == selfCheckInterrupted) {
		a.tasks.NotifyHealthTransition("渠道需要人工恢复", target.account, row.ManualReason)
	}
}

// accountQuotaExhausted 只采用能代表账号级可用额度的信号。局部模型桶、
// 可选套餐余额和展示端补出的零值不能证明账号已耗尽。
func (a *App) accountQuotaExhausted(vendorID string, quota *pluginapi.QuotaFetchResponse) bool {
	if quota == nil {
		return false
	}
	var creditZero, positiveTotal bool
	for _, metric := range quota.Summary {
		if metric.Key == "quota_exceeded" && metric.Value == 1 {
			return true
		}
		switch metric.Key {
		case "credit_remain":
			creditZero = metric.Value == 0 && !strings.EqualFold(metric.Unit, "unlimited")
		case "credit_total":
			positiveTotal = metric.Value > 0
		}
	}
	if !creditZero {
		return false
	}
	switch vendorID {
	case "autoclawcn", "autoclawglobal", "raccoon":
		return true
	case "traecn", "traeglobal", "workbuddycn", "workbuddyglobal":
		// 空套餐也会产生 0/0。已知零倍率的模型无需依赖这份余额。
		for _, model := range a.models.FilterForVendor(vendorID, a.models.Registered(vendorID)) {
			credits, _, _ := a.models.RoutingMetadata(vendorID, model.ID)
			if routingCost(credits) == freeRouteCost {
				return false
			}
		}
		return positiveTotal
	default:
		return false
	}
}

// observeAccountHealth 采纳已有免费接口的硬故障信号，保活成功和普通余额读数
// 不解除摘除，恢复须由真实试探或人工自检确认。
func (a *App) observeAccountHealth(vendor core.Vendor, credential *core.Credential, authID string) func(*pluginapi.QuotaFetchResponse, error) {
	target := healthTargetFor(vendor.ID(), credential.FileIDValue(), authID, "")
	a.health.mu.Lock()
	attempt := healthAttempt{target: target}
	if a.health.checks[target.account] == nil {
		a.health.seq++
		attempt.seq = a.health.seq
	}
	a.health.mu.Unlock()
	return func(quota *pluginapi.QuotaFetchResponse, err error) {
		if err == nil {
			if !a.accountQuotaExhausted(vendor.ID(), quota) {
				return
			}
			err = &core.Failure{Kind: core.FailureKindHardCredit}
		}
		d := healthDiagnostic(err)
		if modelOnly, reason, _ := healthFailure(d); !modelOnly && reason != "" {
			a.finishHealthAttempt(attempt, d, core.ToPluginError(err).(*core.PluginError), false)
		}
	}
}

func (d taskDeps) ObserveAccountHealth(vendor core.Vendor, credential *core.Credential, authID string) func(*pluginapi.QuotaFetchResponse, error) {
	return d.app.observeAccountHealth(vendor, credential, authID)
}

func (d adminDeps) ObserveAccountHealth(vendor core.Vendor, credential *core.Credential, authID string) func(*pluginapi.QuotaFetchResponse, error) {
	return d.app.observeAccountHealth(vendor, credential, authID)
}

func (d adminDeps) ForgetAccountHealth(accountID string) {
	a := d.app
	a.health.mu.Lock()
	defer a.health.mu.Unlock()
	if run := a.health.checks[accountID]; run != nil {
		run.cancel()
		delete(a.health.checks, accountID)
	}
	a.health.seq++
	a.health.reset[accountID] = a.health.seq
	a.store.Mutate(func(current *state.State) {
		for key := range current.ChannelHealth {
			if key == accountID || strings.HasPrefix(key, accountID+".") {
				delete(current.ChannelHealth, key)
			}
		}
		for key := range current.ModelAvailability {
			if strings.HasPrefix(key, accountID+".") {
				delete(current.ModelAvailability, key)
			}
		}
	})
	a.wakeHealthMonitor()
}

var _ admin.AuthorizationHealth = adminDeps{}
