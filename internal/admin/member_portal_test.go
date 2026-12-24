package admin

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"freetier2api-plugin/cpasdk/pluginabi"
	"freetier2api-plugin/cpasdk/pluginapi"
	"freetier2api-plugin/internal/core"
	"freetier2api-plugin/internal/hostbridge"
	"freetier2api-plugin/internal/state"
)

func newPortalFixture(t *testing.T) (*Service, *state.MemberStore) {
	t.Helper()
	deps := newStubDeps(t)
	deps.cfg.MembersEnabled = true
	deps.memberAuthSupported = true
	deps.members = &state.MemberStore{}
	if err := deps.members.Configure(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	deps.manager = newTestCatalog(t)
	deps.registry = deps.manager.registry
	for _, vendor := range []string{"workbuddycn", "workbuddyglobal", "codearts"} {
		deps.manager.cached[vendor] = cachedVendor{
			models:  []pluginapi.ModelInfo{{ID: "official", ContextLength: 8192}, {ID: "other"}, {ID: "unused"}, {ID: "hidden"}},
			credits: map[string]string{"official": "0.00X", "other": "free", "unused": "1"},
		}
		deps.manager.aliases[vendor+":official"] = "available"
		deps.manager.aliases[vendor+":other"] = "another"
		deps.manager.aliases[vendor+":hidden"] = "private"
	}
	deps.manager.disabled["hidden"] = true
	return newServiceWithDeps(t, deps), deps.members
}

func TestMemberModelsRequireEnabledPublishedAndAllowed(t *testing.T) {
	svc, _ := newPortalFixture(t)
	hostbridge.Configure(func(callback, method string, _ any) (json.RawMessage, error) {
		if callback != "abi" {
			t.Fatal("宿主回调作用域错误")
		}
		switch method {
		case pluginabi.MethodHostAuthList:
			return json.Marshal([]core.HostAuth{
				{Provider: "freetier", AuthIndex: "one", Name: "workbuddycn-example.json"},
				{Provider: "freetier", AuthIndex: "two", Name: "codearts-private.json", Disabled: true},
				{Provider: "external", AuthIndex: "foreign", Name: "workbuddyglobal-foreign.json"},
			})
		case pluginabi.MethodHostAuthModels:
			return json.Marshal(pluginapi.HostAuthModelsResponse{Credentials: []pluginapi.HostAuthModels{
				{Provider: "freetier", AuthIndex: "one", Models: []string{"available", "another", "private", "stale"}},
				{Provider: "freetier", AuthIndex: "two", Models: []string{"available", "codearts-unused"}},
				{Provider: "external", AuthIndex: "foreign", Models: []string{"workbuddyglobal-unused"}},
				{Provider: "freetier", AuthIndex: "missing", Models: []string{"workbuddycn-unused"}},
			}})
		}
		t.Fatalf("意外的宿主请求 %s", method)
		return nil, nil
	})
	t.Cleanup(func() { hostbridge.Configure(nil) })
	ctx := hostbridge.WithCallbackID(t.Context(), "abi")
	member := core.Member{Status: core.MemberActive}
	all, err := svc.MemberModels(ctx, member)
	if err != nil || len(all) != 2 || all[0].ID != "another" || all[0].MinRate != nil || all[1].ID != "available" ||
		!slices.Equal(all[1].Sources, []string{"workbuddycn"}) || all[1].MinRate == nil || *all[1].MinRate != 0 {
		t.Fatalf("没有正确排除未发布、已禁用、非本插件及失效别名，或误报免费，数量 %d", len(all))
	}
	member.AllowedModels = core.MemberModels{"available", "private", "stale", "codearts-unused"}
	filtered, err := svc.MemberModels(ctx, member)
	if err != nil || len(filtered) != 1 || filtered[0].ID != "available" {
		t.Fatal("成员授权未取交集", err)
	}
	hostbridge.Configure(nil)
	if _, err := svc.MemberModels(ctx, member); err == nil {
		t.Fatal("目录不可用时禁止回退到全量缓存")
	}
	member.AllowedModels = core.MemberModels{}
	if empty, err := svc.MemberModels(ctx, member); err != nil || empty == nil || len(empty) != 0 {
		t.Fatal("无权限应返回 JSON 空数组")
	}
}

func TestMemberModelPoolCommonCapabilitiesAndRates(t *testing.T) {
	svc, _ := newPortalFixture(t)
	catalog := svc.deps.Model()
	pool := map[string]map[string]bool{"workbuddycn": {"available": true}, "workbuddyglobal": {"available": true}}
	global := catalog.cached["workbuddyglobal"]
	global.credits["official"] = "2.5X"
	global.models[0].ContextLength = 131072
	global.models[0].SupportedInputModalities = []string{"image"}
	global.models[0].SupportedGenerationMethods = []string{"tool_calls"}
	models := catalog.memberModels(pool)
	if len(models) != 1 || len(models[0].Sources) != 2 || models[0].Images || models[0].Tools || models[0].ContextLength != 8192 ||
		models[0].MinRate == nil || *models[0].MinRate != 0 || models[0].MaxRate == nil || *models[0].MaxRate != 2.5 {
		t.Fatal("混池须承诺共同能力，展示完整倍率区间")
	}
	for _, credits := range []string{"", "免费", "free", "unknown", "NaN", "Inf", "-1"} {
		global.credits["official"] = credits
		if model := catalog.memberModels(pool)[0]; model.MinRate != nil || model.MaxRate != nil {
			t.Fatal("任一来源未知应显示未知")
		}
	}
	catalog.settings.EnabledRealms = []string{"cn"}
	if onlyCN := catalog.memberModels(pool); len(onlyCN) != 1 || !slices.Equal(onlyCN[0].Sources, []string{"workbuddycn"}) {
		t.Fatal("应排除关闭的区域")
	}
}

func TestMemberExtraModelMustBePublished(t *testing.T) {
	svc, _ := newPortalFixture(t)
	catalog := svc.deps.Model()
	catalog.settings.ExtraModels = []string{"workbuddycn:extra", "workbuddycn:unpublished", "workbuddycn:hidden"}
	published := map[string]map[string]bool{"workbuddycn": {"workbuddycn-extra": true, "private": true}}
	models := catalog.memberModels(published)
	if len(models) != 1 || models[0].ID != "workbuddycn-extra" || models[0].MinRate != nil {
		t.Fatal("额外模型也要排除未发布和已禁用项，未知倍率不可视为免费")
	}
}

func TestMemberPortalBoundaryAndFreshIdentity(t *testing.T) {
	svc, store := newPortalFixture(t)
	const prefix = "/v0/resource/plugins/freetier/connect"
	const base = "https://quota.example/v1"
	member, key, err := store.Invite("仅本人", core.MemberModels{"available"})
	if err != nil {
		t.Fatal(err)
	}
	other, otherKey, err := store.Invite("其他人", nil)
	if err != nil {
		t.Fatal(err)
	}
	_, token, err := store.Login(key, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	_, otherToken, err := store.Login(otherKey, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	var mode string
	count := 0
	hostbridge.Configure(func(callback, method string, _ any) (json.RawMessage, error) {
		if callback != "abi" {
			t.Fatal("不应采用请求头伪造的 callback ID")
		}
		count++
		if mode == "broken" {
			return nil, errors.New("private-error")
		}
		switch method {
		case pluginabi.MethodHostAuthList:
			if mode == "disable" {
				if _, err := store.SetStatus(member.ID, core.MemberDisabled); err != nil {
					t.Fatal(err)
				}
			}
			return json.RawMessage(`[{"provider":"freetier","name":"workbuddycn-private.json","auth_index":"private-index"}]`), nil
		case pluginabi.MethodHostAuthModels:
			return json.RawMessage(`{"credentials":[{"provider":"freetier","auth_index":"private-index","models":["available","another","private"]}]}`), nil
		default:
			t.Fatalf("不应到达模型调用 %s", method)
			return nil, nil
		}
	})
	t.Cleanup(func() { hostbridge.Configure(nil) })
	call := func(path, secret string, headers http.Header, want int) string {
		t.Helper()
		path, raw, _ := strings.Cut(path, "?")
		query, _ := url.ParseQuery(raw)
		h := http.Header{"X-Quota-Hub-Base": {base}, "X-Host-Callback-Id": {"wrong"}}
		if secret != "" {
			h.Set("Authorization", "Bearer "+secret)
		}
		for k, vs := range headers {
			h[http.CanonicalHeaderKey(k)] = vs
		}
		wire, _ := json.Marshal(map[string]any{"Method": "GET", "Path": prefix + "/" + path, "Query": query, "Headers": h, "host_callback_id": "abi"})
		data, err := svc.Handle(wire)
		var response struct{ Result pluginapi.ManagementResponse }
		if err != nil || json.Unmarshal(data, &response) != nil {
			t.Fatal("成员资源应返回 JSON 响应")
		}
		got := response.Result
		if got.StatusCode != want || got.Headers.Get("Cache-Control") != "no-store" {
			t.Fatalf("%s 返回 HTTP %d，预期 %d，或未禁用缓存", path, got.StatusCode, want)
		}
		body := string(got.Body)
		for _, s := range []string{key, token, otherKey, otherToken, member.ID, other.ID, other.DisplayName, "another", "private", "official"} {
			if strings.Contains(body, s) {
				t.Fatalf("%s 返回了其他成员、凭证或内部信息", path)
			}
		}
		return body
	}
	call("me", "", nil, 401)
	call("me", key, nil, 401)
	call("me", token, http.Header{"Authorization": {"Bearer " + token, "Bearer " + otherToken}}, 401)
	call("me", token, http.Header{"X-Api-Key": {key}}, 401)
	call("me", token, http.Header{"Sec-Fetch-Site": {"cross-site"}}, 403)
	call("me", token, http.Header{"Origin": {"https://wrong.example"}}, 400)
	call("me", token, http.Header{"X-Quota-Hub-Base": {base, base}}, 400)
	call("me?id="+other.ID, token, nil, 400)
	call("export?model=available&model=another&client=api", token, nil, 400)
	call("verify?model=available&client=api", token, http.Header{"X-Quota-Hub-Base": {"file:///v1"}}, 400)
	call("export?model=another&client=api", token, nil, 403)
	call("verify?model=another&client=api", token, nil, 403)
	call("export?model=available&client=unknown", token, nil, 400)
	if count != 0 {
		t.Fatal("身份、参数与授权校验应在查询宿主之前进行")
	}
	me := call("me", token, nil, 200)
	if !strings.Contains(me, member.DisplayName) || !strings.Contains(me, "available") {
		t.Fatal("未返回本人和授权模型")
	}
	call("export?model=available&client=opencode", token, nil, 200)
	guide := call("verify?model=available&client=opencode&lang=en", token, nil, 200)
	var command memberSnippet
	if json.Unmarshal([]byte(guide), &command) != nil || command.ID != "api" || command.Model != "available" ||
		command.BaseURL != base || !strings.Contains(command.Content, "${QUOTA_HUB_KEY:?") ||
		!strings.Contains(command.Content, base+"/chat/completions' -i") || !strings.Contains(command.Instructions, "base URL") {
		t.Fatal("验证入口应返回授权模型的最小调用示例及英文指引")
	}
	mode = "broken"
	call("export?model=available&client=opencode", token, nil, 503)
	mode = "disable"
	if !strings.Contains(call("verify?model=available&client=api", token, nil, 403), "disabled") {
		t.Fatal("未及时发现禁用")
	}
	call("export?model=available&client=opencode", token, nil, 403)
	call("login", key, nil, 403)
	call("logout", otherToken, nil, 200)
	call("me", otherToken, nil, 401)
}

func TestMemberPortalRegistrationAndAssets(t *testing.T) {
	if len(newService(t).Registration().Resources) != 1 {
		t.Fatal("未开启成员功能时不得注册接入入口")
	}
	svc, _ := newPortalFixture(t)
	registered := svc.Registration().Resources
	for _, r := range connectionResources() {
		if !slices.ContainsFunc(registered, func(got pluginapi.ResourceRoute) bool { return r.Path == got.Path }) {
			t.Fatalf("缺少 %s", r.Path)
		}
	}
	for _, asset := range connectionAssets {
		got := svc.handleConnection(pluginapi.ManagementRequest{Path: "/v0/resource/plugins/freetier" + asset.path}, "")
		if got.StatusCode != 200 || len(got.Body) == 0 || got.Headers.Get("Cache-Control") != "no-store" ||
			got.Headers.Get("Content-Type") != asset.contentType || !strings.Contains(got.Headers.Get("Content-Security-Policy"), "default-src 'none'") {
			t.Fatalf("嵌入资源缺失或安全头不完整 %s", asset.path)
		}
		if asset.path == "/connect" && (!strings.Contains(string(got.Body), "./connect.js") || !strings.Contains(string(got.Body), "./connect.css")) {
			t.Fatal("入口未引用构建资源")
		}
	}
	if got := svc.handleConnection(pluginapi.ManagementRequest{Path: "/v0/resource/plugins/freetier/connect/../clients/export"}, ""); got.StatusCode != 404 {
		t.Fatal("不得路由到管理接口")
	}
}

func TestMemberGrantInputIsExplicit(t *testing.T) {
	for _, body := range []string{
		`{"display_name":"a","allowed_models":null}`, `{"display_name":"a","allowed_models":"all"}`,
		`{"display_name":"a","allowed_models":["a","a"]}`, `{"display_name":"a","allowed_models":["", "a"]}`,
		`{"display_name":"a","allowed_models":["x,y"]}`, `{"display_name":"a","allowed_models":[],"allowed_models":["a"]}`,
		`{"display_name":"a","allow_models":[]}`, `{"display_name":"a","allowed_models":[]} {}`,
		`{"display_name":"a","allowed_models":["` + strings.Repeat("x", 257) + `"]}`,
	} {
		if _, err := decodeMemberWrite([]byte(body), "invite"); err == nil {
			t.Fatal("拼错、重复或损坏的授权不得变成默认全量")
		}
	}
	if _, err := decodeMemberWrite([]byte(`{"id":"a","status":"active","allowed_models":[]}`), "status"); err == nil {
		t.Fatal("状态修改不得变更模型授权")
	}
	if body, err := decodeMemberWrite([]byte(`{"id":"a","allowed_models":[]}`), "rotate"); err != nil || body.AllowedModels == nil {
		t.Fatal("轮换应区分空清单和缺省授权")
	}
	ids := make(core.MemberModels, 129)
	for i := range ids {
		ids[i] = strings.Repeat("a", i+1)
	}
	if ids.Valid() || !ids[:128].Valid() {
		t.Fatal("条目数上限错误")
	}
}
