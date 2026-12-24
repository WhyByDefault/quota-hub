package app

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"freetier2api-plugin/cpasdk/pluginabi"
	"freetier2api-plugin/cpasdk/pluginapi"
	"freetier2api-plugin/internal/admin"
	"freetier2api-plugin/internal/core"
	"freetier2api-plugin/internal/hostbridge"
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

type modelProbeTestVendor struct {
	healthTestVendor
	returning atomic.Bool
}

func (v *modelProbeTestVendor) ExecuteStream(context.Context, *core.Credential, *core.ExecuteRequest, core.StreamSink) error {
	v.returning.Store(true)
	return &core.Failure{Kind: core.FailureKindRateLimit, Status: http.StatusTooManyRequests,
		Code: "private-fixture-code", Msg: "private-fixture-message"}
}

func TestModelProbeCompletionAndCancellation(t *testing.T) {
	for _, tc := range []struct {
		name        string
		pauseAt     int32
		cancelBatch bool
	}{
		{"批次取消先到", 1, true},
		{"完成判定先于后台取消", 2, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			vendor := &modelProbeTestVendor{}
			var clockReads atomic.Int32
			paused, resume := make(chan struct{}), make(chan struct{})
			now := time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)
			a := MustNew(Options{Now: func() time.Time {
				// 上游返回后，第一次时钟读取生成证据，第二次计算下一轮冷却。
				if vendor.returning.Load() && clockReads.Add(1) == tc.pauseAt {
					close(paused)
					<-resume
				}
				return now
			}})
			a.store.Configure(t.TempDir())
			t.Cleanup(a.store.Flush)
			if err := a.registry.Register(vendor); err != nil {
				t.Fatal(err)
			}

			const file, model = "autoclawcn-probe", "fixture-one"
			entry := core.HostAuth{ID: file, Name: file + ".json", AuthIndex: "fixture-index", Provider: providerKey, Status: "active"}
			hostbridge.Configure(func(_, method string, _ any) (json.RawMessage, error) {
				switch method {
				case pluginabi.MethodHostAuthList:
					return json.Marshal([]core.HostAuth{entry})
				case pluginabi.MethodHostAuthGet:
					return json.Marshal(pluginapi.HostAuthGetResponse{JSON: []byte(`{"vendor":"autoclawcn","token":"offline-fixture"}`)})
				case pluginabi.MethodHostAuthModels:
					return json.Marshal(pluginapi.HostAuthModelsResponse{Credentials: []pluginapi.HostAuthModels{
						{ID: entry.ID, AuthIndex: entry.AuthIndex, Provider: entry.Provider, Models: []string{model}},
					}})
				default:
					return nil, errors.New("unexpected callback")
				}
			})
			t.Cleanup(func() { hostbridge.Configure(nil) })
			target := healthTargetFor(vendor.ID(), file, "", model)
			a.MutateState(func(current *state.State) {
				current.ChannelHealth = map[string]state.ChannelHealth{
					target.account: {VendorID: vendor.ID(), Stage: 1, NextProbeAt: &now},
				}
			})
			ctx, stop := context.WithCancel(t.Context())
			a.backgroundCtx = ctx
			stopped := make(chan struct{})
			go func() {
				defer close(stopped)
				a.runModelProbes(ctx)
			}()
			t.Cleanup(func() {
				stop()
				<-stopped
			})
			release := sync.OnceFunc(func() { close(resume) })
			t.Cleanup(release)

			deps := adminDeps{app: a}
			batch, err := deps.StartModelProbe(t.Context(), []admin.ModelTarget{{AccountID: target.account, ModelID: model}})
			if err != nil {
				t.Fatal(err)
			}
			select {
			case <-paused:
			case <-time.After(5 * time.Second):
				t.Fatal("探测未到达预期时序")
			}
			if tc.cancelBatch {
				batch, err = deps.ModelProbe(batch.ID, true)
				if err != nil || batch.Status != "canceling" {
					t.Fatalf("运行中的探测未进入取消状态：%s，%v", batch.Status, err)
				}
			}
			stop()
			release()
			<-stopped

			batch, err = deps.ModelProbe(batch.ID, false)
			if err != nil {
				t.Fatal(err)
			}
			item := batch.Items[0]
			health := a.store.HealthRecords(target.account)[target.account]
			evidence := a.store.LastModelProbe(target.model)
			if tc.cancelBatch {
				if batch.Status != "canceled" || item.Status != "canceled" || item.Evidence != nil || evidence != nil ||
					health.Stage != 1 || health.NextProbeAt == nil || !health.NextProbeAt.Equal(now) {
					t.Fatal("取消的探测修改了冷却或保留了证据")
				}
				attempt, err := a.beginHealthAttempt(target)
				if err != nil || attempt.probe != target.account {
					t.Fatal("取消后未归还半开名额", err)
				}
				a.finishHealthAttempt(attempt, core.ExecutionDiagnostic{}, nil, true)
				return
			}
			if batch.Status != "completed" || item.Status != "completed" || item.Evidence == nil ||
				evidence == nil || evidence.RequestID == "" || evidence.RequestID != item.Evidence.RequestID ||
				evidence.Result != "rate_limited" || evidence.UpstreamCode != nil || evidence.Action != "wait_cooldown" ||
				health.Stage != 2 || health.NextProbeAt == nil || !health.NextProbeAt.Equal(now.Add(15*time.Minute)) {
				t.Fatalf("已生效的冷却缺少对应的脱敏证据：批次 %s，项目 %s，冷却阶段 %d", batch.Status, item.Status, health.Stage)
			}
		})
	}
}
