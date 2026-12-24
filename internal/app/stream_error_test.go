package app

import (
	"encoding/json"
	"net/http"
	"testing"

	"freetier2api-plugin/cpasdk/pluginabi"
	"freetier2api-plugin/internal/core"
	"freetier2api-plugin/internal/hostbridge"
)

func TestCloseStreamPreservesHostErrorDetail(t *testing.T) {
	failure := &core.PluginError{
		Code: "upstream_soft_rate", Message: "请等待冷却后再试", HTTPStatus: http.StatusTooManyRequests,
		Retryable: true, RetryAfterSeconds: 15,
	}
	var received struct {
		StreamID    string          `json:"stream_id"`
		Message     string          `json:"error"`
		ErrorDetail pluginabi.Error `json:"error_detail"`
	}
	hostbridge.Configure(func(_ string, method string, payload any) (json.RawMessage, error) {
		if method != pluginabi.MethodHostStreamClose {
			t.Fatalf("意外宿主方法：%s", method)
		}
		raw, _ := json.Marshal(payload)
		if err := json.Unmarshal(raw, &received); err != nil {
			t.Fatal(err)
		}
		return json.RawMessage("{}"), nil
	})
	t.Cleanup(func() { hostbridge.Configure(nil) })

	closeStream("", "stream-fixture", failure)
	if received.StreamID != "stream-fixture" || received.Message != failure.Message ||
		received.ErrorDetail != (pluginabi.Error{
			Code: failure.Code, Message: failure.Message, HTTPStatus: failure.HTTPStatus,
			Retryable: failure.Retryable, RetryAfterSeconds: failure.RetryAfterSeconds,
		}) {
		t.Fatal("关闭流时丢失宿主错误详情")
	}
}
