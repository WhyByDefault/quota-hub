package app

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"
	"time"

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
	if !caps.FrontendAuthProvider || caps.FrontendAuthProviderOmitBody ||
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
		var requestHeaders http.Header
		if scope == core.MemberCallerScope(member.ID) {
			requestHeaders = headers
		}
		return routingRPC[pluginapi.RequestInterceptResponse](t, a, pluginabi.MethodRequestInterceptBefore,
			pluginapi.RequestInterceptRequest{CallerScope: scope, Headers: requestHeaders, Model: "ds-v4.1-flash"})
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
			pluginapi.RequestInterceptRequest{CallerScope: scope, Headers: http.Header{"Authorization": {"Bearer " + key}},
				RequestedModel: assigned, Metadata: map[string]any{"selected_auth_index": index}})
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

func TestMemberChangeDuringSelectedCredentialLookupStopsUpstream(t *testing.T) {
	for _, change := range []string{"rotate", "disable", "directory"} {
		t.Run(change, func(t *testing.T) {
			a, member, key := memberProxyFixture(t)
			const model = "ds-v4.1-flash"
			const authIndex = "selected"
			scope := core.MemberCallerScope(member.ID)
			headers := http.Header{"Authorization": {"Bearer " + key}}
			entered, release := make(chan struct{}), make(chan struct{})
			var once sync.Once
			defer once.Do(func() { close(release) })
			var upstream atomic.Int32
			hostbridge.Configure(func(_ string, method string, payload any) (json.RawMessage, error) {
				switch method {
				case pluginabi.MethodHostAuthModels:
					if payload.(pluginapi.HostAuthModelsRequest).AuthIndex != authIndex {
						t.Error("应只查所选凭证")
					}
					close(entered)
					<-release
					return json.Marshal(pluginapi.HostAuthModelsResponse{Credentials: []pluginapi.HostAuthModels{{
						AuthIndex: authIndex, Provider: providerKey, Models: []string{model},
					}}})
				case pluginabi.MethodHostHTTPDo:
					upstream.Add(1)
				default:
					t.Errorf("意外宿主回调 %s", method)
				}
				return nil, nil
			})
			request, _ := json.Marshal(pluginapi.RequestInterceptRequest{
				CallerScope: scope, Headers: headers, Model: model, RequestedModel: model,
				Metadata: map[string]any{"selected_auth_index": authIndex},
			})
			type result struct {
				Response pluginapi.RequestInterceptResponse `json:"result"`
			}
			done := make(chan result, 1)
			go func() {
				var got result
				raw, err := a.handleRoutingAfterAuth(request)
				if err != nil || json.Unmarshal(raw, &got) != nil {
					t.Error("后置拦截未返回有效结果")
				} else if !got.Response.Terminate {
					// 模拟 CPA 仅在后置拦截放行时派发。
					_, _ = hostbridge.Call("", pluginabi.MethodHostHTTPDo, nil)
				}
				done <- got
			}()
			select {
			case <-entered:
			case <-time.After(time.Second):
				t.Fatal("后置拦截未查询所选凭证")
			}
			var err error
			switch change {
			case "rotate":
				_, _, err = a.members.RotateKey(member.ID, member.AllowedModels)
			case "disable":
				_, err = a.members.SetStatus(member.ID, core.MemberDisabled)
			case "directory":
				err = a.members.Configure(t.TempDir())
			}
			if err != nil {
				t.Fatal(err)
			}
			once.Do(func() { close(release) })
			select {
			case got := <-done:
				if !got.Response.Terminate || got.Response.StatusCode != 403 || upstream.Load() != 0 {
					t.Fatal("宿主凭证查询期间失效的成员请求不得访问上游")
				}
			case <-time.After(time.Second):
				t.Fatal("释放后置查询后未收到结果")
			}
			if change == "directory" {
				if _, handled := a.memberForRequest(scope, nil); !handled {
					t.Fatal("切换状态目录后，已知 scope 缺少请求头时也不能视为原生")
				}
			}
		})
	}
}

func TestMemberExecutorBindsPayloadAndRechecksKey(t *testing.T) {
	a := MustNew(Options{Factories: BuiltinFactories()})
	cfg := a.Config()
	cfg.MembersEnabled, cfg.StateDir = true, t.TempDir()
	if err := a.ApplyConfig(cfg); err != nil {
		t.Fatal(err)
	}
	const official = "fixture/unit-model"
	const model = "cline-" + official
	a.models.LoadCachedState([]core.CachedModel{{VendorID: "cline", ID: official}})
	member, key, err := a.members.Invite("执行边界", core.MemberModels{model})
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	hostbridge.Configure(func(_ string, method string, payload any) (json.RawMessage, error) {
		if method != pluginabi.MethodHostHTTPDo {
			t.Fatalf("意外宿主回调 %s", method)
		}
		calls++
		raw, _ := json.Marshal(payload)
		var request struct{ Body []byte }
		var body struct{ Model string }
		if json.Unmarshal(raw, &request) != nil || json.Unmarshal(request.Body, &body) != nil ||
			body.Model != official {
			t.Fatal("出站请求体没有采用选定凭证的官方模型")
		}
		return json.Marshal(pluginapi.HTTPResponse{StatusCode: http.StatusOK, Body: []byte(`{}`)})
	})
	t.Cleanup(func() { hostbridge.Configure(nil) })
	rpc := executorRPCRequest{ExecutorRequest: pluginapi.ExecutorRequest{
		Model: model, AuthProvider: providerKey,
		Metadata:    map[string]any{pluginapi.CallerScopeMetadataKey: core.MemberCallerScope(member.ID), "requested_model": model},
		Headers:     http.Header{"Authorization": {"Bearer " + key}},
		Payload:     []byte(`{"model":"cline-fixture/unit-model","messages":[]}`),
		StorageJSON: []byte(`{"vendor":"cline","accessToken":"offline-cline-fixture"}`),
	}}
	execute := func(status int) {
		t.Helper()
		input, _ := json.Marshal(rpc)
		_, err := a.handleExecutorExecute(input)
		var pluginErr *core.PluginError
		if (status == 200 && err != nil) || (status != 200 && (!errors.As(err, &pluginErr) || pluginErr.HTTPStatus != status)) {
			t.Fatalf("期望状态 %d，执行错误类型为 %T", status, err)
		}
	}
	execute(200)
	rpc.OriginalRequest = []byte(`{"model":"cline-fixture/unit-model","model":"cline-fixture/unit-model"}`)
	execute(400)
	rpc.OriginalRequest = nil
	if _, _, err := a.members.RotateKey(member.ID, member.AllowedModels); err != nil {
		t.Fatal(err)
	}
	execute(403)
	if calls != 1 {
		t.Fatalf("只有正常请求可访问模拟上游，实际 %d 次", calls)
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
