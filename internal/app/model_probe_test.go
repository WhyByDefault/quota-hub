package app

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	"freetier2api-plugin/cpasdk/pluginapi"
	"freetier2api-plugin/internal/core"
	"freetier2api-plugin/internal/state"
)

func TestClassifyModelProbe(t *testing.T) {
	for _, tc := range []struct {
		name, result, action, code string
		err                        error
	}{
		{"模型权限", "http_400_forbidden", "disable_model", "model_not_allowed",
			&core.Failure{Kind: core.FailureKindClient, Status: 400, Code: "model_not_allowed"}},
		{"裸400", "unknown", "check_request", "",
			&core.Failure{Kind: core.FailureKindClient, Status: 400, Code: "private-code", Msg: "private-detail"}},
		{"凭证", "unauthorized", "reauthenticate", "",
			&core.Failure{Kind: core.FailureKindCredential, Status: 401}},
		{"限流", "rate_limited", "wait_cooldown", "",
			&core.Failure{Kind: core.FailureKindSoftRate, Status: 429}},
		{"4011", "rate_limited", "wait_cooldown", "4011",
			&core.Failure{Kind: core.FailureKindRateLimit, Status: 200, Code: "4011"}},
		{"1005模型额度", "quota_exhausted", "quota_exhausted", "1005",
			&core.Failure{Kind: core.FailureKindModelBlocked, Status: 200, Code: "1005"}},
		{"1005账号额度", "quota_exhausted", "quota_exhausted", "1005",
			&core.Failure{Kind: core.FailureKindHardCredit, Status: 200, Code: "1005"}},
		{"超时", "timeout", "retry_later", "", context.DeadlineExceeded},
		{"未知", "unknown", "retry_later", "", errors.New("private-detail")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result, diagnostic, _ := classifyModelProbe(context.Background(), tc.err)
			code := ""
			if diagnostic.BusinessCode != nil {
				code = *diagnostic.BusinessCode
			}
			raw, _ := json.Marshal(diagnostic)
			if result != tc.result || diagnostic.Action != tc.action || code != tc.code || strings.Contains(string(raw), "private-") {
				t.Fatalf("分类错误 %s %s", result, raw)
			}
		})
	}
}

func TestModelGovernanceRoutingPreservesExplicitAliasAndOtherAccounts(t *testing.T) {
	a, candidates := routingTestApp(t)
	a.store.Configure(t.TempDir())
	t.Cleanup(a.store.Flush)
	const model, alias = "deepseek-v4.1-flash", "ds-v4.1-flash"
	chosen := candidates[0]
	sameVendor := chosen
	sameVendor.ID = "other-account"
	cfg := a.Config()
	cfg.CostPriorityRouting = false
	a.storeConfig(cfg)
	rpc := pluginapi.SchedulerPickRequest{Model: alias, Candidates: []pluginapi.SchedulerAuthCandidate{chosen, sameVendor, candidates[1]}}
	target := healthTargetFor("traecn", chosen.ID, chosen.ID, model)
	a.store.Mutate(func(current *state.State) {
		current.ModelAliases = map[string]string{target.aliasKey: alias}
	})
	setMode := func(mode string) {
		t.Helper()
		if err := a.store.SetModelAvailabilityMode(target.model, mode); err != nil {
			t.Fatal(err)
		}
	}
	setMode(state.ModelExcluded)
	if got := a.pickRoute(rpc); len(got.ExcludeCandidates) != 0 {
		t.Fatal("手动配置的别名应保持路由")
	}
	a.store.Mutate(func(current *state.State) {
		current.ModelProfile = &state.ModelProfileState{Aliases: map[string]string{target.aliasKey: alias}}
	})
	if got := a.pickRoute(rpc); !slices.Equal(got.ExcludeCandidates, []string{chosen.ID}) {
		t.Fatalf("自动池应只排除目标账号，实际 %v", got.ExcludeCandidates)
	}
	if _, err := a.beginRoutedHealthAttempt(target, alias); err == nil {
		t.Fatal("执行入口应拒绝自动池已排除的账号模型")
	}
	setMode(state.ModelDisabled)
	if _, err := a.beginRoutedHealthAttempt(target, model); err == nil {
		t.Fatal("执行入口应拒绝已停用模型")
	}
	if len(a.models.Registered("traecn")) == 0 || a.models.ResolveOutboundModel("traecn", alias) != model {
		t.Fatal("治理误删了目录或别名")
	}
	setMode(state.ModelEnabled)
	if got := a.pickRoute(rpc); len(got.ExcludeCandidates) != 0 {
		t.Fatalf("恢复后未重新入池 %+v", got)
	}
	if _, err := a.beginRoutedHealthAttempt(target, alias); err != nil {
		t.Fatal("恢复后执行仍拦截", err)
	}
}

func TestModelProbeRateLimitOnlyCoolsAccount(t *testing.T) {
	app, now := healthTestApp(t)
	target := healthTargetFor("traecn", "fixture", "", "fixture-model")
	attempt, err := app.beginHealthAttempt(target)
	if err != nil {
		t.Fatal(err)
	}
	_, diagnostic, failure := classifyModelProbe(context.Background(),
		&core.Failure{Kind: core.FailureKindRateLimit, Status: http.StatusOK, Code: "4011"})
	app.finishHealthAttempt(attempt, diagnostic, failure, false)
	row := app.store.HealthRecords(target.account)[target.account]
	if row.NextProbeAt == nil || row.ManualReason != "" || len(app.SnapshotState().ModelAvailability) != 0 {
		t.Fatalf("限流应仅进入冷却 %+v", row)
	}
	if _, err := app.beginHealthAttempt(target); err == nil {
		t.Fatal("主动探测绕过冷却")
	}
	*now = *row.NextProbeAt
	if attempt, err = app.beginHealthAttempt(target); err != nil || attempt.probe != target.account {
		t.Fatal("未使用既有半开名额", err)
	}
	if _, err := app.beginHealthAttempt(target); err == nil {
		t.Fatal("重复使用半开名额")
	}
}
