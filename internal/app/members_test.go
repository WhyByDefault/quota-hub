package app

import (
	"net/http"
	"net/url"
	"testing"

	"freetier2api-plugin/cpasdk/pluginabi"
	"freetier2api-plugin/cpasdk/pluginapi"
	"freetier2api-plugin/internal/core"
)

func TestMembersFrontendAuthAndIntercept(t *testing.T) {
	a := MustNew(Options{})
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
	caps := a.Registration().Capabilities
	if !caps.FrontendAuthProvider || !caps.FrontendAuthProviderOmitBody ||
		!caps.RequestInterceptor || !caps.RequestInterceptorOmitBodyBefore {
		t.Fatal("关闭图片路由时仍需支持成员认证与入站拦截")
	}
	member, key, err := a.members.Invite("Alice")
	if err != nil {
		t.Fatal(err)
	}
	auth := func(headers http.Header, query url.Values) pluginapi.FrontendAuthResponse {
		return routingRPC[pluginapi.FrontendAuthResponse](t, a, pluginabi.MethodFrontendAuthAuthenticate,
			pluginapi.FrontendAuthRequest{Headers: headers, Query: query})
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
	_, nextKey, err := a.members.RotateKey(member.ID)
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
			pluginapi.RequestInterceptRequest{CallerScope: scope})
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
