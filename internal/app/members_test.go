package app

import (
	"encoding/json"
	"net/http"
	"net/url"
	"testing"

	"freetier2api-plugin/cpasdk/pluginabi"
	"freetier2api-plugin/cpasdk/pluginapi"
	"freetier2api-plugin/internal/core"
	"freetier2api-plugin/internal/hostbridge"
)

func TestMembersFrontendAuthAndIntercept(t *testing.T) {
	a, _ := routingTestApp(t)
	cfg := a.Config()
	cfg.StateDir = t.TempDir()
	cfg.MembersEnabled = true
	cfg.ImageAwareRouting = false
	if err := a.ApplyConfig(cfg); err != nil {
		t.Fatal(err)
	}
	if a.Registration().Capabilities.FrontendAuthProvider {
		t.Fatal("未验证的宿主版本不得注册成员认证")
	}
	a.noteHostSchema(pluginabi.SchemaVersion)
	stubMemberRegistry(t)
	a.models.SetAlias("workbuddycn", "deepseek-v4.1-flash", "ds-v4.1-flash")
	caps := a.Registration().Capabilities
	if !caps.FrontendAuthProvider || !caps.FrontendAuthProviderOmitBody ||
		!caps.RequestInterceptor || !caps.RequestInterceptorOmitBodyBefore ||
		!caps.ResponseInterceptor || !caps.ResponseInterceptorOmitRequestBodies {
		t.Fatal("关闭图片路由时仍需支持成员认证与入站拦截")
	}
	member, key, err := a.members.Invite("Alice", nil)
	if err != nil {
		t.Fatal(err)
	}
	auth := func(headers http.Header, query url.Values) pluginapi.FrontendAuthResponse {
		return routingRPC[pluginapi.FrontendAuthResponse](t, a, pluginabi.MethodFrontendAuthAuthenticate,
			pluginapi.FrontendAuthRequest{Method: "POST", Path: "/v1/chat/completions", Headers: headers, Query: query})
	}
	for _, headers := range []http.Header{
		{"Authorization": {"Bearer " + key}},
		{"X-Api-Key": {key}},
		{"X-Goog-Api-Key": {key}},
	} {
		if got := auth(headers, nil); !got.Authenticated || got.Principal != member.ID || len(got.Metadata) != 0 {
			t.Fatal("宿主应收到稳定、非秘密的成员 ID")
		}
	}
	if got := auth(http.Header{"Authorization": {"Bearer native-test-key"}}, nil); got.Authenticated || got.DenyStatusCode != 0 {
		t.Fatal("原生凭证应由其他 CPA 提供者处理")
	}
	if got := auth(nil, url.Values{"key": {key}}); got.Authenticated || got.DenyStatusCode != http.StatusUnauthorized {
		t.Fatal("成员凭证不得通过 URL 认证")
	}
	if got := auth(http.Header{"Authorization": {"Bearer " + key}, "X-Api-Key": {core.MemberKeyPrefix + "unknown"}}, nil); got.Authenticated || got.DenyStatusCode != http.StatusUnauthorized {
		t.Fatal("请求携带多个冲突的成员凭证应被拒绝")
	}
	_, nextKey, err := a.members.RotateKey(member.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := auth(http.Header{"X-Api-Key": {key}}, nil); got.Authenticated || got.DenyStatusCode != http.StatusUnauthorized {
		t.Fatal("重新签发后旧凭证应失效")
	}
	headers := http.Header{"Authorization": {"Bearer " + nextKey}}
	got := auth(headers, nil)
	if !got.Authenticated || got.Principal != member.ID {
		t.Fatal("新凭证鉴权的主体必须保持稳定")
	}
	scope := core.MemberCallerScope(got.Principal)
	intercept := func(scope string) pluginapi.RequestInterceptResponse {
		return routingRPC[pluginapi.RequestInterceptResponse](t, a, pluginabi.MethodRequestInterceptBefore,
			pluginapi.RequestInterceptRequest{CallerScope: scope, Model: "ds-v4.1-flash"})
	}
	if got := intercept(scope); got.Terminate {
		t.Fatal("有效成员请求应继续执行")
	}
	for _, status := range []core.MemberStatus{core.MemberDisabled, core.MemberRevoked} {
		if _, err := a.members.SetStatus(member.ID, status); err != nil {
			t.Fatal(err)
		}
		if got := auth(headers, nil); got.Authenticated || got.DenyStatusCode != http.StatusForbidden {
			t.Fatalf("状态 %q 应在 CPA 鉴权拦截", status)
		}
		if got := intercept(scope); !got.Terminate || got.StatusCode != http.StatusForbidden {
			t.Fatalf("状态 %q 应阻止已经完成鉴权但尚未进入上游选择的请求", status)
		}
	}
	if got := intercept(core.MemberCallerScope("native-test-key")); got.Terminate {
		t.Fatal("原生凭证的 CallerScope 不受成员状态影响")
	}
}

func stubMemberRegistry(t *testing.T) {
	t.Helper()
	hostbridge.Configure(func(_ string, method string, _ any) (json.RawMessage, error) {
		switch method {
		case pluginabi.MethodHostAuthList:
			return json.Marshal([]core.HostAuth{{Provider: core.ProviderKey, Name: "workbuddycn-fixture.json", AuthIndex: "fixture"}})
		case pluginabi.MethodHostAuthModels:
			return json.Marshal(pluginapi.HostAuthModelsResponse{Credentials: []pluginapi.HostAuthModels{
				{Provider: core.ProviderKey, AuthIndex: "fixture", Models: []string{"ds-v4.1-flash", "old-alias"}},
			}})
		default:
			t.Fatalf("意外宿主回调 %s", method)
			return nil, nil
		}
	})
	t.Cleanup(func() { hostbridge.Configure(nil) })
}

func memberProxyFixture(t *testing.T) (*App, core.Member, string) {
	t.Helper()
	a, _ := routingTestApp(t)
	cfg := a.Config()
	cfg.MembersEnabled = true
	cfg.StateDir = t.TempDir()
	if err := a.ApplyConfig(cfg); err != nil {
		t.Fatal(err)
	}
	a.noteHostSchema(pluginabi.SchemaVersion)
	a.models.SetAlias("workbuddycn", "deepseek-v4.1-flash", "ds-v4.1-flash")
	stubMemberRegistry(t)
	member, key, err := a.members.Invite("限定成员", core.MemberModels{"ds-v4.1-flash", "old-alias"})
	if err != nil {
		t.Fatal(err)
	}
	return a, member, key
}

func TestMemberProxyRejectsMismatchesBeforeExecution(t *testing.T) {
	a, m, key := memberProxyFixture(t)
	const assigned = "ds-v4.1-flash"
	scope := core.MemberCallerScope(m.ID)
	_, otherKey, err := a.members.Invite("其他成员", nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, endpoint := range []struct{ method, path string }{
		{"GET", "/v1beta/models"}, {"GET", "/v1/responses"}, {"POST", "/v1/models"},
		{"GET", "/v0/management/plugins/freetier/clients/export"}, {"POST", "/v0/management/plugins/freetier/members"},
		{"GET", "/v0/resource/plugins/freetier/console"}, {"POST", "/v1/other"},
	} {
		res := routingRPC[pluginapi.FrontendAuthResponse](t, a, pluginabi.MethodFrontendAuthAuthenticate, pluginapi.FrontendAuthRequest{
			Method: endpoint.method, Path: endpoint.path, Headers: http.Header{"Authorization": {"Bearer " + key}},
		})
		if res.Authenticated || res.DenyStatusCode != 403 {
			t.Fatalf("成员不应访问 %s", endpoint.path)
		}
	}
	before := func(scope, key, requested, model string) pluginapi.RequestInterceptResponse {
		return routingRPC[pluginapi.RequestInterceptResponse](t, a, pluginabi.MethodRequestInterceptBefore,
			pluginapi.RequestInterceptRequest{CallerScope: scope, Headers: http.Header{"Authorization": {"Bearer " + key}}, RequestedModel: requested, Model: model})
	}
	if before(scope, key, assigned, assigned).Terminate {
		t.Fatal("合法模型应通过前置拦截")
	}
	for _, bad := range []struct{ scope, key, requested, model string }{
		{scope, key, assigned, "rewritten"}, {scope, key, "unassigned", assigned}, {scope, key, "old-alias", "old-alias"}, {scope, key, "", ""},
		{scope, otherKey, assigned, assigned}, {"", key, assigned, assigned}, {core.MemberCallerScope("native"), key, assigned, assigned},
	} {
		res := before(bad.scope, bad.key, bad.requested, bad.model)
		if !res.Terminate || res.StatusCode != 403 || len(res.ResponseBody) == 0 || res.ResponseHeaders.Get("Cache-Control") != "no-store" {
			t.Fatal("未授权、失效别名、身份不符或模型被改写时必须在上游前终止")
		}
	}
	after := func(index string) pluginapi.RequestInterceptResponse {
		return routingRPC[pluginapi.RequestInterceptResponse](t, a, pluginabi.MethodRequestInterceptAfter,
			pluginapi.RequestInterceptRequest{CallerScope: scope, RequestedModel: assigned, Metadata: map[string]any{"selected_auth_index": index}})
	}
	if after("fixture").Terminate || !after("").Terminate || !after("foreign").Terminate {
		t.Fatal("选中凭证必须属于当前插件的模型池")
	}
	_, newKey, err := a.members.RotateKey(m.ID, core.MemberModels{assigned})
	if err != nil {
		t.Fatal(err)
	}
	if !before(scope, key, assigned, assigned).Terminate {
		t.Fatal("旧凭证不能继承轮换后的授权")
	}
	hostbridge.Configure(nil)
	if got := before(scope, newKey, assigned, assigned); !got.Terminate || got.StatusCode != 503 {
		t.Fatal("宿主目录故障必须拒绝执行")
	}
	if before(core.MemberCallerScope("native"), "native", assigned, assigned).Terminate {
		t.Fatal("宿主目录故障不得影响原生凭证")
	}
}

func TestMemberModelListNeverPassesThroughPrivateCatalog(t *testing.T) {
	a, m, key := memberProxyFixture(t)
	scope := core.MemberCallerScope(m.ID)
	catalog := func(kind, scope, provider, key string) pluginapi.ResponseInterceptResponse {
		return routingRPC[pluginapi.ResponseInterceptResponse](t, a, pluginabi.MethodResponseInterceptAfter,
			pluginapi.ResponseInterceptRequest{Kind: kind, RequestHeaders: http.Header{"Authorization": {"Bearer " + key}},
				Metadata: map[string]any{pluginapi.CallerScopeMetadataKey: scope, "access_provider": provider},
				Body:     []byte(`{"data":[{"id":"private-model"}]}`)})
	}
	const kind = pluginapi.ResponseInterceptKindModelList
	const provider = "plugin:freetier:members"
	memberList := func(scope, key string) pluginapi.ResponseInterceptResponse {
		return catalog(kind, scope, provider, key)
	}
	got := memberList(scope, key)
	var list struct {
		Data []map[string]string `json:"data"`
	}
	if got.Headers.Get("Cache-Control") != "no-store" || json.Unmarshal(got.Body, &list) != nil || len(list.Data) != 1 ||
		list.Data[0]["id"] != "ds-v4.1-flash" || len(list.Data[0]) != 3 {
		t.Fatal("成员模型列表只可返回授权、已发布且启用的模型摘要")
	}
	for _, res := range []pluginapi.ResponseInterceptResponse{
		catalog(kind, core.MemberCallerScope("native"), "native", "native"),
		catalog(pluginapi.ResponseInterceptKindExecution, scope, provider, key),
		catalog(pluginapi.ResponseInterceptKindCountTokens, scope, provider, key),
	} {
		if len(res.Body) > 0 || len(res.Headers) > 0 {
			t.Fatal("不应影响原生凭证或非目录响应")
		}
	}
	requireEmpty := func(got pluginapi.ResponseInterceptResponse) {
		t.Helper()
		if got.Headers.Get("Cache-Control") != "no-store" || string(got.Body) != `{"object":"list","data":[]}` {
			t.Fatal("身份或目录不可用时必须用空清单覆盖原响应")
		}
	}
	requireEmpty(memberList("", ""))
	requireEmpty(memberList("missing", key))
	requireEmpty(memberList(scope, core.MemberKeyPrefix+"unknown"))
	hostbridge.Configure(nil)
	requireEmpty(memberList(scope, key))
	if _, err := a.members.SetStatus(m.ID, core.MemberDisabled); err != nil {
		t.Fatal(err)
	}
	requireEmpty(memberList(scope, key))
}
