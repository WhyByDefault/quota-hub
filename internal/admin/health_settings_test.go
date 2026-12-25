package admin

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"freetier2api-plugin/cpasdk/pluginapi"
	"freetier2api-plugin/internal/state"
)

func TestHealthSettingsIsolation(t *testing.T) {
	s := newService(t)
	for _, item := range []struct{ method, route string }{
		{"GET", "health"}, {"GET", "upstream-errors"}, {"GET", "health/settings"}, {"POST", "health/settings"}, {"POST", "health/test"}, {"POST", "health/recheck"}, {"POST", "settings"},
	} {
		for _, prefix := range []string{"qh-member-", "qh-session-"} {
			req := pluginapi.ManagementRequest{Method: item.method, Path: "/v0/management/plugins/freetier/" + item.route, Headers: http.Header{"Authorization": {"Bearer " + prefix + strings.Repeat("a", 64)}}}
			wire, _ := json.Marshal(req)
			raw, err := s.Handle(wire)
			var reply struct{ Result pluginapi.ManagementResponse }
			if err != nil || json.Unmarshal(raw, &reply) != nil || reply.Result.StatusCode != 403 || reply.Result.Headers.Get("Cache-Control") != "no-store" {
				t.Fatalf("成员访问 %s 未拒绝", item.route)
			}
		}
	}
	for _, asset := range []string{"health", "css", "js"} {
		r := s.workspaceAsset(pluginapi.ManagementRequest{}, asset)
		if r.StatusCode != 200 || len(r.Body) == 0 || r.Headers.Get("Cache-Control") != "no-store" || (asset == "health" && !strings.Contains(string(r.Body), "?workspace=css")) {
			t.Fatalf("健康静态资源 %s 不可用", asset)
		}
	}
}

func TestHealthSettingsValidationAndRedaction(t *testing.T) {
	s := newService(t)
	save := func(body string, want int) {
		t.Helper()
		r := s.healthSettings(pluginapi.ManagementRequest{Body: []byte(body)}, http.MethodPost)
		if r.StatusCode != want || strings.Contains(string(r.Body), "private") || r.Headers.Get("Cache-Control") != "no-store" {
			t.Fatalf("设置返回 %d，预期 %d 或脱敏异常", r.StatusCode, want)
		}
	}
	for _, body := range []string{
		`{"max_minutes":10081,"alerts":false,"recovery":false}`,
		`{"max_minutes":0,"alerts":false,"recovery":false}`,
		`{"max_minutes":30,"alerts":true,"recovery":false,"webhook":{"url":"http://private.invalid"}}`,
		`{"max_minutes":30,"alerts":true,"recovery":false,"smtp":{"host":"private.invalid","port":587,"tls":"ssl","to":"invalid","from":"mail@example.test"}}`,
		`{"max_minutes":30,"alerts":false,"recovery":true}`,
	} {
		save(body, 400)
	}
	for _, host := range []string{"mail host", "mail/host", "mail\thost", "mail　host"} {
		save(`{"max_minutes":30,"alerts":true,"recovery":false,"smtp":{"host":"`+host+`","port":587,"tls":"ssl","to":"mail@example.test","from":"sender@example.test"}}`, 400)
	}
	if s.deps.State().Notify != nil {
		t.Fatal("校验失败写入了通知配置")
	}
	save(`{"max_minutes":30,"alerts":true,"recovery":true,"webhook":{"url":"  https://private.invalid/hook  "},"smtp":{"host":"  private.invalid  ","port":587,"tls":"starttls","to":"mail@example.test","from":"sender@example.test","password":" private "}}`, 200)
	save(`{"max_minutes":90,"alerts":true,"recovery":true}`, 200)
	current := s.deps.State()
	if !current.HealthRecovery || current.HealthMaxCooldownMinutes != 90 || current.Notify.SMTPHost != "private.invalid" || current.Notify.SMTPPassword != " private " || current.Notify.WebhookURL != "https://private.invalid/hook" {
		t.Fatal("部分更新未保留原通道")
	}
}

func TestHealthTestDeliveryWithRetry(t *testing.T) {
	s := newService(t)
	var attempts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if attempts.Add(1) <= 2 {
			http.Error(w, "private", 500)
		}
	}))
	defer server.Close()
	s.deps.MutateState(func(current *state.State) { current.Notify = &state.NotifySettings{WebhookURL: server.URL} })
	for _, want := range []int{502, 200} {
		r := s.testHealthNotification(pluginapi.ManagementRequest{Body: []byte(`{"channel":"webhook"}`)})
		if r.StatusCode != want || strings.Contains(string(r.Body), "private") {
			t.Fatalf("测试发送 HTTP %d", r.StatusCode)
		}
	}
	if attempts.Load() != 3 {
		t.Fatal("失败未走既有通道重试")
	}
}
