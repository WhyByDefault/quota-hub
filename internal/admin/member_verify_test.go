package admin

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"freetier2api-plugin/cpasdk/pluginabi"
	"freetier2api-plugin/cpasdk/pluginapi"
	"freetier2api-plugin/internal/core"
	"freetier2api-plugin/internal/hostbridge"
)

func TestMemberCatalogTimeoutDuringHostCallback(t *testing.T) {
	svc, _ := newPortalFixture(t)
	member := core.Member{Status: core.MemberActive}
	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	defer once.Do(func() { close(release) })
	hostbridge.Configure(func(_ string, method string, _ any) (json.RawMessage, error) {
		if method != pluginabi.MethodHostAuthModels {
			t.Errorf("到期后不得继续查询目录，收到 %s", method)
			return nil, errors.New("unexpected callback")
		}
		close(entered)
		<-release
		return json.RawMessage(`{"credentials":[]}`), nil
	})
	t.Cleanup(func() { hostbridge.Configure(nil) })
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, _, err := svc.portalMemberModels(ctx, member, "")
		done <- err
	}()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("目录未查询宿主")
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("目录应返回取消状态，收到 %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("目录查询等待了不可抢占的宿主回调")
	}
	once.Do(func() { close(release) })
	deadline := time.Now().Add(time.Second)
	for len(svc.memberCatalogSlots) != 0 {
		if time.Now().After(deadline) {
			t.Fatal("目录查询未释放名额")
		}
		time.Sleep(time.Millisecond)
	}
}

func TestMemberVerificationStatusMapping(t *testing.T) {
	_, limited := hostbridge.DecodeEnvelope([]byte(`{"ok":false,"error":{"code":"busy","message":"internal-private","http_status":429}}`))
	cases := []struct {
		status int
		body   string
		err    error
		want   int
		code   string
	}{
		{200, `{"choices":[{"message":{"role":"assistant","content":"internal-private"}}]}`, nil, 200, ""},
		{200, `{"error":{"code":"insufficient_quota"}}`, nil, 402, "quota_exhausted"},
		{200, `{"choices":[]}`, nil, 502, "verify_failed"},
		{200, `{"choices":[{"message":{"role":"user","content":"internal-private"}}]}`, nil, 502, "verify_failed"},
		{200, "internal-private", nil, 502, "verify_failed"},
		{429, `{"error":{"code":"insufficient_quota"}}`, nil, 402, "quota_exhausted"},
		{429, "internal-private", nil, 429, "rate_limited"},
		{402, "internal-private", nil, 402, "quota_exhausted"},
		{503, "internal-private", nil, 503, "model_unavailable"},
		{404, "internal-private", nil, 503, "model_unavailable"},
		{401, "internal-private", nil, 502, "verify_failed"},
		{408, "internal-private", nil, 504, "timeout"},
		{0, "", limited, 429, "rate_limited"},
		{0, "", context.DeadlineExceeded, 504, "timeout"},
		{0, "", errors.New("quota_exhausted: internal-private"), 402, "quota_exhausted"},
		{0, "", errors.New("internal-private"), 502, "verify_failed"},
	}
	for i, tc := range cases {
		raw, _ := json.Marshal(pluginapi.HostModelExecutionResponse{StatusCode: tc.status, Body: []byte(tc.body)})
		got := verificationResponse(raw, tc.err, 37*time.Millisecond)
		var outcome struct {
			OK      bool
			Code    string
			Latency int `json:"latency_ms"`
		}
		if json.Unmarshal(got.Body, &outcome) != nil || strings.Contains(string(got.Body), "internal-private") ||
			got.Headers.Get("Cache-Control") != "no-store" || got.StatusCode != tc.want || outcome.Code != tc.code ||
			outcome.OK != (tc.want == 200) || (outcome.OK && outcome.Latency != 37) {
			t.Fatalf("验证结果 %d 状态错误或泄漏上游响应，收到 HTTP %d、分类 %q", i, got.StatusCode, outcome.Code)
		}
	}
}

func TestMemberVerificationBoundedAndScoped(t *testing.T) {
	svc := newService(t)
	member := core.Member{ID: "first", Status: core.MemberActive}
	verify := func(ctx context.Context, model string) pluginapi.ManagementResponse {
		return svc.verifyMember(ctx, member, model, "pinned-auth", func() bool { return true })
	}
	ctx, cancel := context.WithCancel(hostbridge.WithCallbackID(t.Context(), "from-abi"))
	defer cancel()
	started := make(chan pluginapi.HostModelExecutionRequest, 2)
	wait := make(chan struct{})
	var release sync.Once
	defer release.Do(func() { close(wait) })
	hostbridge.Configure(func(callback, method string, payload any) (json.RawMessage, error) {
		if callback != "from-abi" || method != pluginabi.MethodHostModelExecute {
			t.Error("验证未绑定请求回调")
		}
		started <- payload.(pluginapi.HostModelExecutionRequest)
		<-wait
		return nil, errors.New("internal-private")
	})
	t.Cleanup(func() { hostbridge.Configure(nil) })
	result := make(chan pluginapi.ManagementResponse, 1)
	go func() { result <- verify(ctx, "selected") }()
	select {
	case req := <-started:
		if !strings.HasPrefix(req.CallerScope, MemberVerificationScopePrefix) || req.ForcedProvider != core.ProviderKey ||
			req.AuthID != "pinned-auth" ||
			req.Path != "/v1/chat/completions" || len(req.Headers) != 1 || req.Headers.Get("Content-Type") != "application/json" ||
			req.Model != "selected" || req.EntryProtocol != "openai" || req.ExitProtocol != "openai" {
			t.Fatal("验证必须限于当前成员、渠道和所选模型，不透传浏览器请求")
		}
		var prompt struct {
			Model     string
			MaxTokens int `json:"max_tokens"`
			Stream    bool
			Messages  []struct{ Role, Content string }
		}
		if json.Unmarshal(req.Body, &prompt) != nil || prompt.Model != "selected" || prompt.MaxTokens != 1 || prompt.Stream ||
			len(prompt.Messages) != 1 || prompt.Messages[0].Role != "user" || prompt.Messages[0].Content != "Reply only OK." {
			t.Fatal("应发出固定的单条非流式最小调用")
		}
		if svc.ClaimMemberVerification(req.CallerScope, "selected", "other-auth") != nil ||
			svc.ClaimMemberVerification(req.CallerScope, "selected", req.AuthID) == nil ||
			svc.ClaimMemberVerification(req.CallerScope, "selected", req.AuthID) != nil {
			t.Fatal("只允许选中的凭证执行一次")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("验证未到达宿主")
	}
	if verify(ctx, "other").StatusCode != http.StatusTooManyRequests {
		t.Fatal("同一成员并发验证应拒绝")
	}
	cancel()
	if got := <-result; got.StatusCode != http.StatusGatewayTimeout {
		t.Fatal("取消后应及时返回")
	}
	if verify(t.Context(), "selected").StatusCode != http.StatusTooManyRequests {
		t.Fatal("宿主尚未返回，不能启动另一请求")
	}
	release.Do(func() { close(wait) })
	deadline := time.Now().Add(time.Second)
	for {
		if _, busy := svc.verifying.Load(member.ID); !busy {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("验证名额没有释放")
		}
		time.Sleep(time.Millisecond)
	}
	if len(started) != 0 || len(svc.verifySlots) != 0 {
		t.Fatal("验证请求重复或占用名额未释放")
	}
	for range cap(svc.verifySlots) {
		svc.verifySlots <- struct{}{}
	}
	if verify(t.Context(), "selected").StatusCode != 429 {
		t.Fatal("应限制同时进入宿主的调用数")
	}
}
