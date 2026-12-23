package codearts

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"freetier2api-plugin/internal/core"
)

// streamErrorFrame 是 issue #58 里上游用 HTTP 200 的 data: 帧返回的业务错误。
// 只把 requestId / traceId 换成了合成值，结构与上游原文一致。
const streamErrorFrame = `{"error_code":"InferHub.4004.200","error_msg":"benefit not found","details":[` +
	`{"error_code":"InferHub.4004.200","error_msg":"requestId: req-fixture-0001"},` +
	`{"error_code":"InferHub.4004.200","error_msg":"timestamps: 202610291647"},` +
	`{"error_code":"InferHub.4004.200","error_msg":"modelId: codearts-glm-5.3"},` +
	`{"error_code":"InferHub.4004.200","error_msg":"traceId: trace-fixture-0001"}]}`

func TestErrorFromPayloadRedactsUpstreamTrace(t *testing.T) {
	failure, okFailure := ErrorFromPayload([]byte(streamErrorFrame))
	if !okFailure {
		t.Fatal("error_code/error_msg 信封必须被识别为业务错误")
	}
	if failure.Kind != core.FailureKindModelBlocked {
		t.Fatalf("kind = %s, want model_blocked（换模型/换号即可，不能判成凭证失效）", failure.Kind)
	}
	if failure.Code != "InferHub.4004.200" {
		t.Fatalf("code = %q, want InferHub.4004.200", failure.Code)
	}
	if failure.Msg != "CodeArts 上游缺少免费福利配额" {
		t.Fatal("业务错误必须使用固定摘要")
	}
	if strings.Contains(failure.Msg, benefitHint) {
		t.Fatal("分类层不应把对话操作指引带进管理端签到结果")
	}
}

// TestErrorFromPayloadIgnoresNormalFrames 验证合法帧不会被误判成错误。
func TestErrorFromPayloadIgnoresNormalFrames(t *testing.T) {
	for _, payload := range []string{
		`{"error":{"message":"host generated error","type":"server_error"}}`,
		`{"choices":[{"index":0,"delta":{"content":"hi"}}]}`,
		`{"error_code":"","error_msg":""}`,
		`not json`,
	} {
		if _, okFailure := ErrorFromPayload([]byte(payload)); okFailure {
			t.Fatalf("不该识别为业务错误: %s", payload)
		}
	}
}

// TestClassifyHTTPEnvelopeRedactsTrace 验证 HTTP 错误体同样按信封解析。
func TestClassifyHTTPEnvelopeRedactsTrace(t *testing.T) {
	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden} {
		failure := Classify(status, streamErrorFrame)
		public := dialogueFailure(failure)
		if failure.Kind != core.FailureKindCredential || public.HTTPStatus() != status ||
			public.Retryable() || public.Msg != benefitHint {
			t.Fatalf("HTTP %d 的福利错误须保留凭证分类及固定提示", status)
		}
		if strings.Contains(failure.Error(), "req-fixture-0001") {
			t.Fatal("HTTP 错误泄露 requestId")
		}
	}
}

// TestClassifyEmptyBodyIsReadable 验证上游 500 无正文时也有可读原因。
func TestClassifyEmptyBodyIsReadable(t *testing.T) {
	failure := Classify(http.StatusInternalServerError, "")
	if failure.Kind != core.FailureKindTransient || failure.Msg != "CodeArts 上游服务暂时不可用" {
		t.Fatalf("failure = %+v, want transient + readable status text", failure)
	}
}

// TestOpenAIErrorFrame 锁定错误帧形态：宿主只认 {"error":{"message":...}}。
func TestOpenAIErrorFrame(t *testing.T) {
	failure, okFailure := ErrorFromPayload([]byte(streamErrorFrame))
	if !okFailure {
		t.Fatal("fixture 必须是可识别的业务错误")
	}
	frame, errFrame := OpenAIErrorFrame(failure)
	if errFrame != nil {
		t.Fatalf("marshal error frame: %v", errFrame)
	}
	var payload struct {
		Error struct {
			Message string `json:"message"`
			Type    string `json:"type"`
			Code    string `json:"code"`
		} `json:"error"`
	}
	if errUnmarshal := json.Unmarshal(frame, &payload); errUnmarshal != nil {
		t.Fatalf("decode error frame: %v (%s)", errUnmarshal, frame)
	}
	if strings.Contains(string(frame), "fixture-0001") {
		t.Fatal("错误帧泄露上游追踪字段")
	}
	if !strings.Contains(payload.Error.Message, benefitHint) || strings.Contains(failure.Msg, benefitHint) {
		t.Fatal("对话帧应追加指引且不修改原始分类错误")
	}
	if payload.Error.Type != "upstream_error" || payload.Error.Code != "InferHub.4004.200" {
		t.Fatalf("error frame = %+v", payload.Error)
	}
}

// TestClassifySnapErrors 锁住 snap 网关错误的分类：STS 过期
// 必须归成可续期的凭证错误（状态 401），宿主的保活重试才会触发。
func TestClassifySnapErrors(t *testing.T) {
	signature := Classify(400, `{"error_code":"APIG.0301","error_msg":"verify ak sk signature fail"}`)
	if signature.HTTPStatus() != http.StatusBadRequest || strings.Contains(signature.Error(), "signature fail") {
		t.Fatal("签名错误须保留状态并移除正文")
	}

	expired := Classify(400, `{"error_code":"APIG.0602","error_msg":"Bad request: the security token has expired"}`)
	if expired.Kind != core.FailureKindCredential || expired.HTTPStatus() != http.StatusUnauthorized {
		t.Fatalf("STS 过期应归为 401 凭证错误: kind=%v status=%d", expired.Kind, expired.HTTPStatus())
	}
}
