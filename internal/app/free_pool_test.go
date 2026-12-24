package app

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"
	"time"

	"freetier2api-plugin/cpasdk/pluginabi"
	"freetier2api-plugin/cpasdk/pluginapi"
	"freetier2api-plugin/internal/admin"
	"freetier2api-plugin/internal/core"
	"freetier2api-plugin/internal/hostbridge"
	"freetier2api-plugin/internal/state"
)

const freePoolTestVendorID = "freevendor"

// freePoolTestVendor 按调用方给定的倍率上报账号级目录证据；fail 非空时模拟探测错误。
type freePoolTestVendor struct {
	writeStubVendor
	rate string
	fail error
}

func (v *freePoolTestVendor) ID() string     { return freePoolTestVendorID }
func (v *freePoolTestVendor) Name() string   { return "Free Vendor" }
func (v *freePoolTestVendor) Region() string { return "global" }

func (v *freePoolTestVendor) CatalogModelsForAuth(ctx context.Context, cred *core.Credential) ([]pluginapi.ModelInfo, error) {
	if v.fail != nil {
		return nil, v.fail
	}
	models := []pluginapi.ModelInfo{{ID: "model"}}
	core.ReportCatalogRatesAt(ctx, cred.FileIDValue(), "account", time.Now(), models,
		func(row pluginapi.ModelInfo) string { return row.ID },
		func(pluginapi.ModelInfo) string { return v.rate })
	return models, nil
}

func freePoolTestApp(t *testing.T, rate string) (*App, *freePoolTestVendor, *core.Credential) {
	t.Helper()
	a := MustNew(Options{})
	vendor := &freePoolTestVendor{rate: rate}
	if err := a.registry.Register(vendor); err != nil {
		t.Fatal(err)
	}
	a.store.Configure(t.TempDir())
	if _, err := a.store.Load(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.store.Flush)
	cfg := a.Config()
	cfg.StateDir = t.TempDir()
	cfg.EnabledRealms = []string{"cn", "global"}
	cfg.FreePoolAliases = []string{"pool=" + freePoolTestVendorID + ":model"}
	cfg.ImageAwareRouting = false
	if err := a.ApplyConfig(cfg); err != nil {
		t.Fatal(err)
	}
	cred := &core.Credential{FileID: "file-1"}
	return a, vendor, cred
}

func freePoolProbe(t *testing.T, a *App, vendor *freePoolTestVendor, cred *core.Credential) {
	t.Helper()
	if _, err := a.models.ProbeForAuth(context.Background(), vendor, cred, ""); err != nil {
		t.Fatal(err)
	}
}

func freePoolRouted(a *App, cred *core.Credential) string {
	_, model, _ := a.models.FreeRoute("pool", freePoolTestVendorID, admin.AccountID(freePoolTestVendorID, cred.FileIDValue(), ""))
	return model
}

// 只有目录与路由相关的配置变更才暂停纯免费证据。
func TestFreePoolConfigChangedScopes(t *testing.T) {
	base := func() pluginConfig {
		return pluginConfig{
			StateDir:        "/state",
			EnabledRealms:   []string{"cn", "global"},
			FreePoolAliases: []string{"pool=freevendor:model"},
			Raw: map[string]string{
				"machine_salt":              "salt",
				"traecn_ide_version_code":   "20260922",
				"workbuddy_user_agent":      "ua",
				"raccoon_llm_base_url":      "https://llm.example.test",
				"raccoon_auth_base_url":     "https://auth.example.test",
				"raccoon_points_base_url":   "https://points.example.test",
				"codearts_credit_enabled":   "true",
				"cline_base_url":            "https://cline.example.test",
				"minimaxcode_cn_base_url":   "https://minimax.example.test",
				"unknown_future_vendor_key": "value",
			},
		}
	}
	for _, tc := range []struct {
		name   string
		change func(cfg *pluginConfig)
		want   bool
	}{
		{"完全相同", func(*pluginConfig) {}, false},
		{"通知开关", func(cfg *pluginConfig) { cfg.NotifyAlerts = true }, false},
		{"日志级别", func(cfg *pluginConfig) { cfg.LogLevel = "debug" }, false},
		{"宿主日志镜像", func(cfg *pluginConfig) { cfg.LogToHost = true; cfg.HostLogLevel = "debug" }, false},
		{"自动任务", func(cfg *pluginConfig) { cfg.AutoCheckin = true; cfg.AutoTasks = true }, false},
		{"禁用模型", func(cfg *pluginConfig) { cfg.DisabledModels = []string{"freevendor:model"} }, false},
		{"无关供应商基址", func(cfg *pluginConfig) { cfg.Raw["cline_base_url"] = "https://other.example.test" }, false},
		{"额度基址", func(cfg *pluginConfig) { cfg.Raw["raccoon_points_base_url"] = "https://other.example.test" }, false},
		{"未知键", func(cfg *pluginConfig) { cfg.Raw["unknown_future_vendor_key"] = "other" }, false},
		{"仅空白差异", func(cfg *pluginConfig) { cfg.Raw["machine_salt"] = "  salt  " }, false},
		{"状态目录", func(cfg *pluginConfig) { cfg.StateDir = "/other" }, true},
		{"状态目录等价写法", func(cfg *pluginConfig) { cfg.StateDir = "/state/" }, false},
		{"启用域", func(cfg *pluginConfig) { cfg.EnabledRealms = []string{"cn"} }, true},
		{"纯免费别名", func(cfg *pluginConfig) { cfg.FreePoolAliases = []string{"pool=freevendor:other"} }, true},
		{"机器盐", func(cfg *pluginConfig) { cfg.Raw["machine_salt"] = "other" }, true},
		{"Trae 目录版本", func(cfg *pluginConfig) { cfg.Raw["traecn_ide_version_code"] = "20260101" }, true},
		{"新增实例的目录版本", func(cfg *pluginConfig) { cfg.Raw["traefoo_ide_version"] = "1.0" }, true},
		{"WorkBuddy 目录请求头", func(cfg *pluginConfig) { cfg.Raw["workbuddy_user_agent"] = "other" }, true},
		{"小浣熊目录基址", func(cfg *pluginConfig) { cfg.Raw["raccoon_llm_base_url"] = "https://other.example.test" }, true},
		{"小浣熊鉴权基址", func(cfg *pluginConfig) { cfg.Raw["raccoon_auth_base_url"] = "https://other.example.test" }, true},
		{"CodeArts 计费通道", func(cfg *pluginConfig) { cfg.Raw["codearts_credit_enabled"] = "false" }, true},
	} {
		current, next := base(), base()
		tc.change(&next)
		if got := freePoolConfigChanged(current, next); got != tc.want {
			t.Errorf("%s：freePoolConfigChanged = %t，预期 %t", tc.name, got, tc.want)
		}
	}
}

// 无关配置变更不清空证据、不丢审计；相关配置变更暂停证据但保留审计，重启后仍可恢复。
func TestApplyConfigKeepsEvidenceForUnrelatedChange(t *testing.T) {
	a, vendor, cred := freePoolTestApp(t, "0")
	freePoolProbe(t, a, vendor, cred)
	if freePoolRouted(a, cred) != "model" {
		t.Fatal("零倍率观察后应放行")
	}
	vendor.rate = "0.25"
	freePoolProbe(t, a, vendor, cred)
	vendor.rate = "0"
	freePoolProbe(t, a, vendor, cred)
	if freePoolRouted(a, cred) != "model" {
		t.Fatal("重新观察到零后应恢复放行")
	}
	_, auditBefore := a.store.FreePoolSnapshot(state.FreePoolAuditRetention)
	if len(auditBefore) != 2 {
		t.Fatalf("审计基线异常：%+v", auditBefore)
	}

	unrelated := a.Config()
	unrelated.NotifyAlerts = !unrelated.NotifyAlerts
	unrelated.LogLevel = "debug"
	if err := a.ApplyConfig(unrelated); err != nil {
		t.Fatal(err)
	}
	if freePoolRouted(a, cred) != "model" {
		t.Fatal("无关配置变更清空了纯免费证据")
	}
	if _, audit := a.store.FreePoolSnapshot(state.FreePoolAuditRetention); len(audit) != 2 {
		t.Fatalf("无关配置变更改动了审计：%+v", audit)
	}

	related := a.Config()
	related.FreePoolAliases = append(related.FreePoolAliases, "second="+freePoolTestVendorID+":model")
	if err := a.ApplyConfig(related); err != nil {
		t.Fatal(err)
	}
	if freePoolRouted(a, cred) != "" {
		t.Fatal("纯免费别名变更后应暂停证据直到重新取证")
	}
	if _, audit := a.store.FreePoolSnapshot(state.FreePoolAuditRetention); len(audit) != 2 {
		t.Fatalf("暂停证据不得丢失审计：%+v", audit)
	}
	freePoolProbe(t, a, vendor, cred)
	if freePoolRouted(a, cred) != "model" {
		t.Fatal("重新取证后应恢复放行")
	}
}

// 执行器在出站前再核对一次：证据被撤销（真实变价或瞬时探测错误）都要拒绝。
func TestFreePoolExecutorAdmitRejectsRevokedEvidence(t *testing.T) {
	a, vendor, cred := freePoolTestApp(t, "0")
	freePoolProbe(t, a, vendor, cred)
	prepare := func(marked string) (preparedExecution, error) {
		p := preparedExecution{
			rpc: executorRPCRequest{ExecutorRequest: pluginapi.ExecutorRequest{
				Model: "pool", Payload: []byte(`{"model":"pool"}`), Headers: http.Header{},
			}},
			vendor:     vendor,
			credential: cred,
			ctx:        context.Background(),
		}
		if marked != "" {
			p.rpc.Headers.Set(freePoolHeader, marked)
		}
		err := a.prepareFreePool(&p, "pool", "pool", map[string]json.RawMessage{"model": json.RawMessage(`"pool"`)})
		return p, err
	}

	// 非纯免费请求不受影响。
	other := preparedExecution{rpc: executorRPCRequest{ExecutorRequest: pluginapi.ExecutorRequest{
		Model: "other", Payload: []byte(`{"model":"other"}`), Headers: http.Header{},
	}}, vendor: vendor, credential: cred, ctx: context.Background()}
	if err := a.prepareFreePool(&other, "other", "other", nil); err != nil || other.admit != nil {
		t.Fatalf("非纯免费请求被拦截：%v", err)
	}

	// 宿主标记与解析出的别名不一致时直接拒绝。
	if _, err := prepare("other-pool"); err == nil {
		t.Fatal("标记与别名不一致时必须拒绝")
	}

	p, err := prepare("")
	if err != nil {
		t.Fatal(err)
	}
	if !core.IsFreePool(p.ctx) || p.model != "model" || p.admit == nil {
		t.Fatalf("纯免费执行未固定模型或缺少出站前复核：%+v", p)
	}
	if err := p.admit(); err != nil {
		t.Fatalf("证据有效时出站前复核不应拒绝：%v", err)
	}

	// 真实变价后，出站前复核必须拒绝。
	vendor.rate = "0.25"
	freePoolProbe(t, a, vendor, cred)
	assertFreePoolRejected(t, p.admit)

	// 重新取证后再放行。
	vendor.rate = "0"
	freePoolProbe(t, a, vendor, cred)
	if err := p.admit(); err != nil {
		t.Fatalf("重新取证后应放行：%v", err)
	}

	// 瞬时探测错误同样 fail-closed。
	vendor.fail = errors.New("upstream catalog failed: 503")
	if _, errProbe := a.models.ProbeForAuth(context.Background(), vendor, cred, ""); errProbe == nil {
		t.Fatal("探测应当失败")
	}
	assertFreePoolRejected(t, p.admit)
	vendor.fail = nil
	freePoolProbe(t, a, vendor, cred)
	if err := p.admit(); err != nil {
		t.Fatalf("探测恢复后应放行：%v", err)
	}
}

func assertFreePoolRejected(t *testing.T, admit func() error) {
	t.Helper()
	err := admit()
	var pluginErr *core.PluginError
	if !errors.As(err, &pluginErr) || pluginErr.Code != freePoolEmpty || pluginErr.HTTPStatus != http.StatusServiceUnavailable {
		t.Fatalf("出站前复核应返回 free_pool_empty/503，实际：%v", err)
	}
}

// after-auth 层：标记与别名不一致、选中凭证不属于本插件或宿主查询失败都要拒绝。
func TestFreePoolAfterAuthRejectsForeignProvider(t *testing.T) {
	a, _, _ := freePoolTestApp(t, "0")
	respond := func(credentials []pluginapi.HostAuthModels, err error) {
		hostbridge.Configure(func(_, method string, _ any) (json.RawMessage, error) {
			if method != pluginabi.MethodHostAuthModels {
				return nil, errors.New("unexpected method " + method)
			}
			if err != nil {
				return nil, err
			}
			return json.Marshal(pluginapi.HostAuthModelsResponse{Credentials: credentials})
		})
	}
	t.Cleanup(func() { hostbridge.Configure(nil) })
	afterAuth := func(t *testing.T, marked, authIndex string) pluginapi.RequestInterceptResponse {
		t.Helper()
		raw, err := json.Marshal(map[string]any{
			"headers":          http.Header{freePoolHeader: {marked}},
			"model":            "pool",
			"requested_model":  "pool",
			"host_callback_id": "callback-1",
			"metadata":         map[string]string{"selected_auth_index": authIndex},
		})
		if err != nil {
			t.Fatal(err)
		}
		output, err := a.HandleMethod(pluginabi.MethodRequestInterceptAfter, raw)
		if err != nil {
			t.Fatal(err)
		}
		var envelope struct {
			OK     bool
			Result pluginapi.RequestInterceptResponse
		}
		if err := json.Unmarshal(output, &envelope); err != nil || !envelope.OK {
			t.Fatalf("after-auth 响应异常：%s (%v)", output, err)
		}
		return envelope.Result
	}
	rejected := func(t *testing.T, got pluginapi.RequestInterceptResponse, name string) {
		t.Helper()
		if !got.Terminate || got.StatusCode != http.StatusServiceUnavailable || !json.Valid(got.ResponseBody) {
			t.Fatalf("%s：应终止并返回 503，实际：%+v", name, got)
		}
		var body struct {
			Error struct {
				Code string `json:"code"`
			} `json:"error"`
		}
		if err := json.Unmarshal(got.ResponseBody, &body); err != nil || body.Error.Code != freePoolEmpty {
			t.Fatalf("%s：响应体应为 free_pool_empty：%s", name, got.ResponseBody)
		}
	}

	respond([]pluginapi.HostAuthModels{{AuthIndex: "auth-1", Provider: providerKey}}, nil)
	if got := afterAuth(t, "pool", "auth-1"); got.Terminate {
		t.Fatalf("本插件凭证应放行：%+v", got)
	}
	rejected(t, afterAuth(t, "other-pool", "auth-1"), "标记与别名不一致")
	rejected(t, afterAuth(t, "pool", ""), "缺少选中凭证")

	respond([]pluginapi.HostAuthModels{{AuthIndex: "auth-1", Provider: "openai"}}, nil)
	rejected(t, afterAuth(t, "pool", "auth-1"), "宿主原生渠道")

	respond([]pluginapi.HostAuthModels{
		{AuthIndex: "auth-1", Provider: providerKey},
		{AuthIndex: "auth-2", Provider: providerKey},
	}, nil)
	rejected(t, afterAuth(t, "pool", "auth-1"), "选中凭证不唯一")

	respond(nil, errors.New("host unavailable"))
	rejected(t, afterAuth(t, "pool", "auth-1"), "宿主查询失败")
}
