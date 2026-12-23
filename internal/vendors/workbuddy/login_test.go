package workbuddy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"freetier2api-plugin/cpasdk/pluginapi"
	"freetier2api-plugin/internal/auth"
	"freetier2api-plugin/internal/core"
	"freetier2api-plugin/internal/hostbridge"
)

// 本文件测试登录的待授权判定。
//
// 上游用业务码 11217 + "login ing..." 表示「授权尚未完成」——这是轮询期间的
// 正常状态。早期实现把所有非 0 业务码都当失败，用户在浏览器里完成授权后
// 仍会看到"授权失败"，而实际上只差最后一次轮询。

// TestIsLoginPendingRecognizesUpstreamCode 验证 11217 被识别为待授权。
func TestIsLoginPendingRecognizesUpstreamCode(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"upstream 11217 login ing", &core.Failure{
			Kind: core.FailureKindClient, Status: 200,
			Code: loginPendingCode,
		}, true},
		{"not found means not yet authorized", &core.Failure{Kind: core.FailureKindNotFound, Status: 404, Msg: "not found"}, true},
		{"plain pending wording", &core.Failure{Kind: core.FailureKindClient, Status: 200, Msg: "authorization pending"}, false},
		{"waiting wording", &core.Failure{Kind: core.FailureKindClient, Status: 200, Msg: "waiting for user"}, false},
		// 真失败不能被当成待授权，否则会一直轮询到超时。
		{"invalid state is fatal", &core.Failure{Kind: core.FailureKindClient, Status: 400, Msg: "invalid state"}, false},
		{"nil error", nil, false},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			if got := IsLoginPending(testCase.err); got != testCase.want {
				t.Fatalf("IsLoginPending = %v, want %v", got, testCase.want)
			}
		})
	}
}

func TestLoginPollRedactsUpstreamResponse(t *testing.T) {
	const marker = "synthetic-private-login"
	for _, tc := range []struct {
		status  int
		code    int
		message string
		want    pluginapi.AuthLoginStatus
	}{
		{200, 11217, marker, pluginapi.AuthLoginStatusPending},
		{200, 40100, "login ing...", pluginapi.AuthLoginStatusPending},
		{200, 40100, "login ing " + marker, pluginapi.AuthLoginStatusError},
		{200, 40100, "authorization pending", pluginapi.AuthLoginStatusError},
		{200, 40100, "waiting for user", pluginapi.AuthLoginStatusError},
		{403, 40100, "login ing...", pluginapi.AuthLoginStatusError},
		{403, 40100, "not authorized: " + marker, pluginapi.AuthLoginStatusError},
	} {
		t.Run(fmt.Sprintf("%d-%d-%s", tc.status, tc.code, tc.message), func(t *testing.T) {
			body := fmt.Sprintf(`{"code":%d,"msg":%q}`, tc.code, tc.message)
			hostbridge.Configure(func(_, _ string, _ any) (json.RawMessage, error) {
				return json.Marshal(map[string]any{"status_code": tc.status, "body": []byte(body)})
			})
			t.Cleanup(func() { hostbridge.Configure(nil) })
			logins := auth.NewSessionRegistry()
			StoreLoginSession(logins, "fixture", &PendingLogin{Region: RegionCN, State: marker})
			v := Instances(core.Env{Logins: logins})[0].(*adapter)
			got, err := v.LoginPoll(context.Background(), "fixture")
			if err != nil || got.Status != tc.want || strings.Contains(got.Message, marker) {
				t.Fatal("轮询状态应保留，消息仅返回摘要")
			}
		})
	}
}

func TestRefreshAndReportSummarizeTransportFailure(t *testing.T) {
	const marker = "synthetic-private-query"
	hostbridge.Configure(func(_, _ string, _ any) (json.RawMessage, error) {
		return nil, errors.New("host_call_failed: Get https://example.invalid/?secret=" + marker + ": Too Many Requests")
	})
	t.Cleanup(func() { hostbridge.Configure(nil) })
	ctx := context.Background()
	v := Instances(core.Env{})[0].(*adapter)
	client := v.client(ctx)
	cred := &Credential{RefreshToken: "synthetic-refresh"}
	cred.SetRealm(RegionCN)
	for _, err := range []error{
		client.RefreshToken(cred),
		client.ReportChatActivity(ctx, cred, "fixture", "fixture", "", ""),
	} {
		var failure *core.Failure
		if !errors.As(err, &failure) || failure.HTTPStatus() != 429 ||
			failure.Kind != core.FailureKindSoftRate || !failure.Retryable() || strings.Contains(err.Error(), marker) {
			t.Fatal("刷新与上报应保留限流分类并移除 URL")
		}
	}
}

func TestDailyCheckinRedactsUpstreamResponse(t *testing.T) {
	const marker = "synthetic-private-checkin"
	for _, tc := range []struct {
		body                            string
		already, notRecorded, wantError bool
	}{
		{`{"code":10001,"msg":"` + marker + `"}`, true, false, false},
		{`{"code":1002,"msg":"` + marker + `"}`, false, true, false},
		{`{"code":0,"msg":"失败 ` + marker + `"}`, false, false, true},
		{`{"code":0,"msg":"` + marker + `","data":{"message":"` + marker + `","credit":5}}`, false, false, false},
	} {
		hostbridge.Configure(func(_, _ string, payload any) (json.RawMessage, error) {
			raw, _ := json.Marshal(payload)
			if strings.Contains(string(raw), checkinActivityStatusPath) {
				return json.Marshal(map[string]any{"status_code": 404, "body": []byte(marker)})
			}
			return json.Marshal(map[string]any{"status_code": 200, "body": []byte(tc.body)})
		})
		t.Cleanup(func() { hostbridge.Configure(nil) })
		v := Instances(core.Env{})[0].(*adapter)
		got, err := v.client(context.Background()).DailyCheckin(&Credential{Domain: DefaultDomainFor(RegionCN)})
		if tc.wantError {
			if err == nil || strings.Contains(err.Error(), marker) {
				t.Fatal("签到失败应只返回固定摘要")
			}
		} else if err != nil || got.Already != tc.already || got.NotRecorded != tc.notRecorded ||
			strings.Contains(got.Message, marker) {
			t.Fatalf("签到结果状态或摘要不正确：%+v %v", got, err)
		}
	}
}
