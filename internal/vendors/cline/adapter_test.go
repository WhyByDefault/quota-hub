package cline

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"freetier2api-plugin/cpasdk/pluginabi"
	"freetier2api-plugin/cpasdk/pluginapi"
	"freetier2api-plugin/internal/auth"
	"freetier2api-plugin/internal/core"
	"freetier2api-plugin/internal/hostbridge"
	"freetier2api-plugin/internal/logger"
)

func TestLoginRedactsUserCodeAndEmailInLogs(t *testing.T) {
	const userCode = "synthetic-user-code"
	const email = "synthetic-login@example.invalid"
	hostbridge.Configure(func(_, method string, payload any) (json.RawMessage, error) {
		if method != pluginabi.MethodHostHTTPDo {
			return nil, fmt.Errorf("unexpected host method %s", method)
		}
		raw, err := json.Marshal(payload)
		if err != nil {
			return nil, err
		}
		var req struct{ URL string }
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		var body string
		switch req.URL {
		case workosDeviceAuthURL:
			body = `{"device_code":"synthetic-device-code","user_code":"` + userCode + `"}`
		case workosAuthenticateURL:
			body = `{"access_token":"synthetic-workos-token"}`
		default:
			body = `{"data":{"accessToken":"synthetic-access","refreshToken":"synthetic-refresh","userInfo":{"email":"` + email + `"}}}`
		}
		return json.Marshal(map[string]any{"status_code": 200, "body": []byte(body)})
	})
	t.Cleanup(func() { hostbridge.Configure(nil) })
	v := Instances(core.Env{Logins: auth.NewSessionRegistry()})[0].(*adapter)
	_, since := logger.Snapshot(0, 1)
	start, err := v.LoginStart(context.Background(), nil)
	if err != nil || start.Metadata["user_code"] != userCode {
		t.Fatal("登录起始响应应向用户提供授权码")
	}
	result, err := v.LoginPoll(context.Background(), start.State)
	if err != nil || result.Status != pluginapi.AuthLoginStatusSuccess || result.Auth.Label != email {
		t.Fatal("合成登录应成功并保留可用的账号标签")
	}

	entries, _ := logger.Snapshot(since, 200)
	started, completed := false, false
	for _, entry := range entries {
		if strings.Contains(entry.Message, userCode) || strings.Contains(entry.Message, email) {
			t.Fatal("登录日志泄露用户码或邮箱")
		}
		started = started || strings.Contains(entry.Message, "已发起 cline 登录")
		completed = completed || strings.Contains(entry.Message, "cline 登录完成")
	}
	if !started || !completed {
		t.Fatal("缺少登录事件摘要")
	}
}

func TestConfigureBaseURLPerInstance(t *testing.T) {
	v := Instances(core.Env{})[0].(*adapter)
	v.Configure(core.Settings{}, map[string]string{"cline_base_url": "http://cline.test"})
	if v.baseURL != "http://cline.test" {
		t.Fatalf("baseURL = %q", v.baseURL)
	}
}

// TestModelCreditsFromCostTier 锁定控制台的「费用倍率」列取计费档。
//
// Cline 上游不提供数值倍率，最精确的成本信息就是 free / pass 两档；
// 未知档必须不出现条目（控制台显示「—」），不能伪装成免费。
func TestModelCreditsFromCostTier(t *testing.T) {
	v := Instances(core.Env{})[0].(*adapter)
	v.modelsToPluginAPI([]Model{
		{ID: "cline-free/glm-5.3", Name: "GLM", Cost: CostFree},
		{ID: "cline-pass/glm-5.3", Name: "GLM", Cost: CostPass},
		{ID: "cline-unknown/x", Name: "X"},
	})

	credits := v.ModelCredits()
	if got := credits["cline-free/glm-5.3"]; got != "免费" {
		t.Errorf("free tier = %q; want 免费", got)
	}
	if got := credits["cline-pass/glm-5.3"]; got != "订阅" {
		t.Errorf("pass tier = %q; want 订阅", got)
	}
	if _, ok := credits["cline-unknown/x"]; ok {
		t.Error("unknown cost tier must not be reported as a credits value")
	}
}
