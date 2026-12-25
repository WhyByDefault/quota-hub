package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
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

func healthTestApp(t *testing.T) (*App, *time.Time) {
	t.Helper()
	now := time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)
	a := MustNew(Options{Now: func() time.Time { return now }})
	a.store.Configure(t.TempDir())
	t.Cleanup(a.store.Flush)
	return a, &now
}

func recordHealthFailure(t *testing.T, a *App, target healthTarget, upstream *core.Failure) {
	t.Helper()
	attempt, err := a.beginHealthAttempt(target)
	if err != nil {
		t.Fatal(err)
	}
	diagnostic, failure := core.DiagnoseExecutionError(upstream)
	a.finishHealthAttempt(attempt, diagnostic, failure, false)
}

func TestHealthCooldownSequenceAndConcurrentHalfOpen(t *testing.T) {
	a, now := healthTestApp(t)
	target := healthTargetFor("traecn", "test", "", "fixture-model")
	rate := &core.Failure{Kind: core.FailureKindRateLimit, Status: 200, Code: "4011", Msg: "private-fixture"}
	older, _ := a.beginHealthAttempt(target)
	for index, delay := range []time.Duration{5 * time.Minute, 15 * time.Minute, time.Hour, 6 * time.Hour, 6 * time.Hour} {
		recordHealthFailure(t, a, target, rate)
		row := a.store.HealthRecords(target.account)[target.account]
		if row.Stage != min(index+1, 4) || row.NextProbeAt == nil || !row.NextProbeAt.Equal(now.Add(delay)) {
			t.Fatalf("第 %d 轮退避错误：%+v", index+1, row)
		}
		a.finishHealthAttempt(older, core.ExecutionDiagnostic{}, nil, false)
		if _, err := a.beginHealthAttempt(target); err == nil {
			t.Fatal("冷却到期之前放行了请求")
		}
		*now = *row.NextProbeAt
	}
	var allowed atomic.Int32
	var wg sync.WaitGroup
	accepted := make(chan healthAttempt, 32)
	for range 32 {
		wg.Go(func() {
			if attempt, err := a.beginHealthAttempt(target); err == nil {
				allowed.Add(1)
				accepted <- attempt
			}
		})
	}
	wg.Wait()
	if got := allowed.Load(); got != 1 {
		t.Fatalf("半开并发放行 %d 次，预期 1", got)
	}
	attempt := <-accepted
	a.finishHealthAttempt(attempt, core.ExecutionDiagnostic{}, nil, true)
	retry, err := a.beginHealthAttempt(target)
	if err != nil || retry.probe == "" {
		t.Fatal("取消后半开名额没有释放")
	}
	a.finishHealthAttempt(retry, core.ExecutionDiagnostic{}, nil, false)
	recordHealthFailure(t, a, target, rate)
	if row := a.store.HealthRecords(target.account)[target.account]; row.Stage != 1 {
		t.Fatalf("成功后未重置阶段：%d", row.Stage)
	}
}

func TestHealthConfiguredCapRespectsUpstreamRetryAfter(t *testing.T) {
	a, now := healthTestApp(t)
	cfg := a.Config()
	cfg.HealthMaxCooldownMinutes = 2
	a.storeConfig(cfg)
	target := healthTargetFor("traecn", "test", "", "fixture-model")
	recordHealthFailure(t, a, target, &core.Failure{Kind: core.FailureKindRateLimit})
	*now = now.Add(2 * time.Minute)
	recordHealthFailure(t, a, target, &core.Failure{Kind: core.FailureKindRateLimit, RetryWait: 10 * time.Minute})
	row := a.store.HealthRecords(target.account)[target.account]
	if row.NextProbeAt == nil || !row.NextProbeAt.Equal(now.Add(10*time.Minute)) {
		t.Fatalf("未保留上游 Retry-After：%+v", row)
	}
}

func TestHealthHardFailuresPersistAndKeepScopesSeparate(t *testing.T) {
	a, now := healthTestApp(t)
	dir := t.TempDir()
	a.store.Configure(dir)
	blocked := healthTargetFor("zcodeglobal", "test-a", "", "fixture-one")
	sameAccount := healthTargetFor("zcodeglobal", "test-a", "", "fixture-two")
	otherAccount := healthTargetFor("zcodeglobal", "test-b", "", "fixture-one")
	recordHealthFailure(t, a, blocked, &core.Failure{Kind: core.FailureKindModelBlocked, Code: "1005", Status: 200})
	if row := a.store.HealthRecords(blocked.model)[blocked.model]; row.ManualReason != "quota_exhausted" {
		t.Fatalf("模型额度错误：%+v", row)
	}
	for _, target := range []healthTarget{sameAccount, otherAccount} {
		if _, err := a.beginHealthAttempt(target); err != nil {
			t.Fatal("模型熔断波及其他账号或模型")
		}
	}
	recordHealthFailure(t, a, sameAccount, &core.Failure{Kind: core.FailureKindCredential, Status: 401})
	*now = now.Add(365 * 24 * time.Hour)
	a.store.Flush()
	restarted := MustNew(Options{Now: func() time.Time { return *now }})
	restarted.store.Configure(dir)
	if _, err := restarted.store.Load(); err != nil {
		t.Fatal(err)
	}
	if _, err := restarted.beginHealthAttempt(sameAccount); err == nil {
		t.Fatal("重启或时间到期后放行了硬故障账号")
	}
	if _, err := restarted.beginHealthAttempt(otherAccount); err != nil {
		t.Fatal("账号熔断波及另一个账号")
	}
}

func TestHealthRoutesToFallbackAndRejectsWithoutAlternative(t *testing.T) {
	a, candidates := routingTestApp(t)
	a.store.Configure(t.TempDir())
	t.Cleanup(a.store.Flush)
	failed := candidates[2]
	target := healthTargetFor(failed.Attributes[core.VendorKey], failed.ID, "", "deepseek-v4.1-flash")
	recordHealthFailure(t, a, target, &core.Failure{Kind: core.FailureKindCredential, Status: 401})
	request := pluginapi.SchedulerPickRequest{Model: "ds-v4.1-flash", Candidates: []pluginapi.SchedulerAuthCandidate{failed, candidates[1]}}
	pick := a.pickRoute(request)
	if pick.Reject || len(pick.ExcludeCandidates) != 1 || pick.ExcludeCandidates[0] != failed.ID {
		t.Fatalf("备选路由：%+v", pick)
	}
	request.Candidates = request.Candidates[:1]
	pick = a.pickRoute(request)
	if !pick.Handled || !pick.Reject || pick.RejectHTTPStatus != 503 || pick.RejectCode != healthUnavailable {
		t.Fatalf("无备选路由：%+v", pick)
	}
}

type healthTestVendor struct {
	writeStubVendor
	quotaCalls atomic.Int32
	probeCalls atomic.Int32
	balance    atomic.Int64
	failProbe  atomic.Bool
	wrongProbe atomic.Bool
}

func (v *healthTestVendor) ID() string { return "autoclawcn" }
func (v *healthTestVendor) Parse(raw []byte, file string) (*core.Credential, error) {
	var fields struct{ Token string }
	if err := json.Unmarshal(raw, &fields); err != nil || fields.Token == "" {
		return nil, errors.New("invalid fixture")
	}
	return &core.Credential{VendorID: v.ID(), FileID: core.FileIDFromFileName(file), Token: fields.Token}, nil
}
func (v *healthTestVendor) StaticModels(context.Context) ([]pluginapi.ModelInfo, error) {
	return []pluginapi.ModelInfo{{ID: "fixture-one"}}, nil
}
func (v *healthTestVendor) Quota(context.Context, *core.Credential) (*pluginapi.QuotaFetchResponse, error) {
	v.quotaCalls.Add(1)
	return &pluginapi.QuotaFetchResponse{Summary: []pluginapi.QuotaMetric{{Key: "credit_remain", Value: float64(v.balance.Load())}}}, nil
}
func (v *healthTestVendor) ExecuteStream(_ context.Context, _ *core.Credential, req *core.ExecuteRequest, sink core.StreamSink) error {
	v.probeCalls.Add(1)
	if !req.HealthCheck || !req.Stream || req.Model != "fixture-one" || !bytes.Contains(req.Payload, []byte(`"max_tokens":1`)) {
		v.wrongProbe.Store(true)
	}
	if v.failProbe.Load() {
		return &core.Failure{Kind: core.FailureKindRateLimit, Code: "private-upstream-code", Msg: "private-upstream-text"}
	}
	return sink.Emit([]byte(`{"choices":[{"delta":{"content":"OK"}}]}`))
}

func waitHealthCheck(t *testing.T, a *App, account string) state.ChannelHealth {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		rows := a.store.HealthRecords(account)
		if row := rows[account]; row.SelfCheck != nil {
			return row
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("健康自检未在预期时间内完成")
	return state.ChannelHealth{}
}

func TestHealthAuthorizationWritesQuotaCheckAndMinimalProbe(t *testing.T) {
	a, _ := healthTestApp(t)
	vendor := &healthTestVendor{}
	if err := a.registry.Register(vendor); err != nil {
		t.Fatal(err)
	}
	hostbridge.Configure(func(_, method string, _ any) (json.RawMessage, error) {
		switch method {
		case pluginabi.MethodHostAuthSave:
			return json.RawMessage(`{"path":"/mock"}`), nil
		case pluginabi.MethodHostAuthList:
			return json.RawMessage(`[]`), nil
		default:
			return nil, errors.New("unexpected host call")
		}
	})
	t.Cleanup(func() { hostbridge.Configure(nil) })
	a.StartBackgroundWork()
	t.Cleanup(a.StopBackgroundWork)
	for _, tc := range []struct {
		label      string
		balance    int64
		failProbe  bool
		wantQuota  string
		wantResult string
		wantReason string
		wantProbes int32
	}{
		{"empty", 0, false, "exhausted", "failed", "quota_exhausted", 0},
		{"broken", 100, true, "ok", "failed", "self_check_failed", 1},
		{"fixed", 100, false, "ok", "passed", "", 1},
	} {
		t.Run(tc.label, func(t *testing.T) {
			vendor.balance.Store(tc.balance)
			vendor.failProbe.Store(tc.failProbe)
			beforeQuota, beforeProbe := vendor.quotaCalls.Load(), vendor.probeCalls.Load()
			response := routingRPC[pluginapi.ManagementResponse](t, a, pluginabi.MethodManagementHandle,
				pluginapi.ManagementRequest{Method: http.MethodPost, Path: "/plugins/freetier/accounts/add",
					Body: []byte(`{"vendor":"autoclawcn","label":"` + tc.label + `","credential_json":"{\"token\":\"offline-fixture\"}"}`)})
			if response.StatusCode != http.StatusOK {
				t.Fatalf("保存授权 HTTP %d", response.StatusCode)
			}
			account := admin.AccountID(vendor.ID(), "autoclawcn-"+tc.label, "")
			row := waitHealthCheck(t, a, account)
			if row.SelfCheck.Result != tc.wantResult || row.SelfCheck.Quota != tc.wantQuota ||
				row.ManualReason != tc.wantReason || row.Error.BusinessCode != nil {
				t.Fatalf("授权自检结果：%+v %+v", row, row.SelfCheck)
			}
			if vendor.quotaCalls.Load()-beforeQuota != 1 || vendor.probeCalls.Load()-beforeProbe != tc.wantProbes || vendor.wrongProbe.Load() {
				t.Fatal("未按预期执行唯一一次余额查询和最小流式请求")
			}
		})
	}
}

func TestHealthNativeAuthorizationWaitsUntilCredentialIsSaved(t *testing.T) {
	a, _ := healthTestApp(t)
	vendor := &healthTestVendor{}
	vendor.balance.Store(100)
	if err := a.registry.Register(vendor); err != nil {
		t.Fatal(err)
	}
	fileName := "autoclawcn-native.json"
	next := []byte(`{"vendor":"autoclawcn","token":"new-offline-credential"}`)
	var published atomic.Bool
	read := make(chan struct{}, 32)
	hostbridge.Configure(func(_, method string, _ any) (json.RawMessage, error) {
		switch method {
		case pluginabi.MethodHostAuthGet:
			raw := []byte(`{"vendor":"autoclawcn","token":"old-offline-credential"}`)
			if published.Load() {
				raw = next
			}
			read <- struct{}{}
			return json.Marshal(pluginapi.HostAuthGetResponse{JSON: raw})
		case pluginabi.MethodHostAuthList:
			return json.Marshal([]core.HostAuth{{ID: fileName, Name: fileName, AuthIndex: "fixture", Provider: providerKey}})
		case pluginabi.MethodHostRoutingResetCooldown:
			return json.Marshal(pluginapi.HostRoutingResetCooldownResponse{AuthIndex: "fixture"})
		default:
			return nil, errors.New("unexpected host call")
		}
	})
	t.Cleanup(func() { hostbridge.Configure(nil) })
	a.StartBackgroundWork()
	t.Cleanup(a.StopBackgroundWork)
	a.authorizationSaved(fileName, next, true)
	select {
	case <-read:
	case <-time.After(5 * time.Second):
		t.Fatal("未查询宿主持久化状态")
	}
	if vendor.quotaCalls.Load() != 0 || vendor.probeCalls.Load() != 0 {
		t.Fatal("宿主保存之前发出了自检请求")
	}
	published.Store(true)
	row := waitHealthCheck(t, a, admin.AccountID(vendor.ID(), core.FileIDFromFileName(fileName), ""))
	if row.SelfCheck.Result != "passed" || row.SelfCheck.HostCooldownReset != "cleared" || vendor.probeCalls.Load() != 1 {
		t.Fatalf("原生登录未完成自检：%+v", row)
	}
}

func TestHealthFreeBalanceAndKeepaliveRecordOnlyConfirmedHardFailures(t *testing.T) {
	a, _ := healthTestApp(t)
	vendor := &healthTestVendor{}
	credential := &core.Credential{VendorID: vendor.ID(), FileID: "test"}
	target := healthTargetFor(vendor.ID(), credential.FileIDValue(), "", "")
	observe := a.observeAccountHealth(vendor, credential, "")
	observe(&pluginapi.QuotaFetchResponse{}, nil)
	if len(a.store.HealthRecords()) != 0 {
		t.Fatal("缺失额度读数被当成耗尽")
	}
	observe(nil, core.NewPluginError("upstream_credential", "private upstream error", http.StatusUnauthorized))
	row := a.store.HealthRecords(target.account)[target.account]
	if row.ManualReason != "reauthenticate" || row.Error.UpstreamStatus != nil ||
		row.Error.BusinessCode != nil || bytes.Contains([]byte(row.Error.Summary), []byte("private")) {
		t.Fatalf("保活拒绝的健康摘要错误：%+v", row)
	}
}

func TestHealthReauthenticationNeedsBothChecksAndHost(t *testing.T) {
	a, now := healthTestApp(t)
	target := healthTargetFor("traecn", "fixture", "", "")
	modelKey := state.AccountModelKey(target.account, "fixture-model")
	a.MutateState(func(current *state.State) {
		current.ChannelHealth = map[string]state.ChannelHealth{
			target.account: {SelfCheck: &state.HealthSelfCheck{Quota: "ok", Result: "passed", HostCooldownReset: "unavailable"}},
			modelKey:       {ManualReason: "model_unavailable"},
		}
	})
	recordHealthFailure(t, a, target, &core.Failure{Kind: core.FailureKindCredential, Status: 401})
	if a.store.HealthRecords(target.account)[target.account].SelfCheck != nil {
		t.Fatal("新 401 继承了故障前自检")
	}
	for _, tc := range []struct {
		quota, result, host string
		failed, cleared     bool
	}{
		{"failed", "failed", "", true, false},
		{"ok", "failed", "", true, false},
		{"ok", "passed", "unavailable", false, false},
		{"ok", "passed", "cleared", false, true},
	} {
		previous := a.store.HealthRecords(target.account)[target.account]
		if view := healthStatus(previous, true, false, *now); view.Status != "checking" || view.ManualReason != "reauthenticate" {
			t.Fatal("自检期间丢失认证告警")
		}
		run := &healthCheckRun{}
		a.health.checks[target.account] = run
		var err error
		if tc.failed {
			err = errors.New("private")
		}
		a.finishAuthorizationCheck(run, target, "fixture-model", previous, state.HealthSelfCheck{Quota: tc.quota, Result: tc.result, HostCooldownReset: tc.host}, err, false)
		if blocked := recordBlocked(a.store.HealthRecords(modelKey)[modelKey]); blocked == tc.cleared {
			t.Fatal("模型记录必须等账号恢复后才能解除")
		}
		row := a.store.HealthRecords(target.account)[target.account]
		if (row.ManualReason == "") != tc.cleared || (row.ManualReason != "" && row.ManualReason != "reauthenticate") {
			t.Fatal("认证告警提前解除或未解除")
		}
	}
}

func TestHealthRuntimeBackoffCap(t *testing.T) {
	a, now := healthTestApp(t)
	a.MutateState(func(current *state.State) { current.HealthMaxCooldownMinutes = 2 })
	target := healthTargetFor("traecn", "fixture", "", "")
	recordHealthFailure(t, a, target, &core.Failure{Kind: core.FailureKindRateLimit})
	if row := a.store.HealthRecords(target.account)[target.account]; row.NextProbeAt == nil || !row.NextProbeAt.Equal(now.Add(2*time.Minute)) {
		t.Fatal("运行时上限未生效")
	}
}
