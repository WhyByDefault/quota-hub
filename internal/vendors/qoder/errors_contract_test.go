package qoder

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"freetier2api-plugin/internal/core"
)

func TestWrapTransportErrorKeepsCancelledRequestNonRetryable(t *testing.T) {
	const marker = "synthetic-private-cancellation"
	err := WrapTransportError(&url.Error{Op: "Get", URL: "https://example.invalid/?secret=" + marker, Err: context.Canceled})
	if !errors.Is(err, context.Canceled) || isRetryableStreamError(err) {
		t.Fatal("取消请求必须保留哨兵且禁止流重试")
	}
	classified := ClassifyCredentialError(err)
	pluginErr, ok := core.ToPluginError(classified).(*core.PluginError)
	if !errors.Is(classified, context.Canceled) || !ok || pluginErr.Retryable || pluginErr.HTTPStatus != 499 ||
		strings.Contains(pluginErr.Message, marker) {
		t.Fatal("宿主取消信封不得重试或暴露 URL")
	}
}

func TestWrapTransportErrorPreservesRetryClassification(t *testing.T) {
	const marker = "synthetic-private-query"
	for _, tc := range []struct {
		reason string
		retry  bool
	}{
		{"connection reset", true},
		{"unsupported protocol scheme", false},
	} {
		err := WrapTransportError(&url.Error{Op: "Get", URL: "https://fixture.invalid/?secret=" + marker, Err: errors.New(tc.reason)})
		credentialErr := ClassifyCredentialError(err).(*core.Failure)
		if isRetryableStreamError(err) != tc.retry || credentialErr.Retryable() != tc.retry ||
			strings.Contains(err.Error(), marker) || strings.Contains(credentialErr.Error(), marker) {
			t.Fatal("传输错误应保留瞬时分类，公开摘要不得包含 URL")
		}
	}
}

// TestUpstreamErrorQueueMapsTo503 锁住排队错误的对外契约。
//
// 回归点：UpstreamError 曾只实现 Error()，ToPluginError 归类失败后一律兜底
// 502，客户端把「排队」当服务器故障立刻重打，正好加剧高峰。排队必须是
// 503 + Retry-After，且不触发宿主换号（模型级排队与账号无关）。
func TestUpstreamErrorQueueMapsTo503(t *testing.T) {
	upstream := QueueSignalError(QueueSignal{
		Queued: true, ModelKey: "synthetic-private", QueueType: "synthetic-private", RetryAfterSeconds: 30,
	})

	var contract core.UpstreamError = upstream
	if got := contract.HTTPStatus(); got != http.StatusServiceUnavailable {
		t.Fatalf("HTTPStatus = %d, want 503", got)
	}
	if contract.Retryable() {
		t.Fatal("排队不应触发换号重试")
	}
	if got := contract.UpstreamKind(); got != core.FailureKindBusy.String() {
		t.Fatalf("UpstreamKind = %q, want %q", got, core.FailureKindBusy)
	}

	var hinter core.RetryHinter = upstream
	if got := hinter.RetryAfter(); got != 30*time.Second {
		t.Fatalf("RetryAfter = %s, want 30s", got)
	}

	pluginErr, ok := core.ToPluginError(upstream).(*core.PluginError)
	if !ok {
		t.Fatalf("ToPluginError 返回 %T，期望 *core.PluginError", core.ToPluginError(upstream))
	}
	if pluginErr.HTTPStatus != http.StatusServiceUnavailable {
		t.Fatalf("plugin HTTPStatus = %d, want 503", pluginErr.HTTPStatus)
	}
	if pluginErr.RetryAfterSeconds != 30 {
		t.Fatalf("RetryAfterSeconds = %d, want 30", pluginErr.RetryAfterSeconds)
	}
	if pluginErr.Retryable {
		t.Fatal("plugin.Retryable 应为 false")
	}
	if strings.Contains(pluginErr.Message, "synthetic-private") {
		t.Fatal("排队错误泄露上游字段")
	}
}

// TestUpstreamErrorContentPolicyMapsTo400 内容审核是用户侧问题：400、不重试。
func TestUpstreamErrorContentPolicyMapsTo400(t *testing.T) {
	upstream := &UpstreamError{ErrType: ErrTypeContentPolicy, Message: "内容审核未通过"}
	var contract core.UpstreamError = upstream
	if got := contract.HTTPStatus(); got != http.StatusBadRequest {
		t.Fatalf("HTTPStatus = %d, want 400", got)
	}
	if contract.Retryable() {
		t.Fatal("内容审核不应重试")
	}
}

// TestUpstreamErrorTransientMapsTo502 瞬时故障仍按 502 可重试，保持既有行为。
func TestUpstreamErrorTransientMapsTo502(t *testing.T) {
	upstream := &UpstreamError{Status: http.StatusBadGateway, ErrType: ErrTypeTransient, Message: "上游抖动"}
	var contract core.UpstreamError = upstream
	if got := contract.HTTPStatus(); got != http.StatusBadGateway {
		t.Fatalf("HTTPStatus = %d, want 502", got)
	}
	if !contract.Retryable() {
		t.Fatal("瞬时故障应可重试")
	}
}
