package codearts

// 本文件实现华为云 CodeArts 的上游错误分类。
//
// 上游的错误有两个落点，两边都要认：
//   - HTTP 4xx/5xx 的响应体；
//   - HTTP 200 响应体 / SSE `data:` 帧里的业务错误信封（error_code + error_msg）。
//     后一种不识别就会被当成「流里没有 finish_reason」，被插件的通用错误覆盖，
//     用户看不到 benefit not found 这类可操作原因（issue #58）。

import (
	"encoding/json"
	"net/http"
	"strings"

	"freetier2api-plugin/internal/core"
)

const (
	// benefitCodeMarker 是「账号对该模型没有免费福利配额」的 InferHub 错误码前缀。
	benefitCodeMarker = "InferHub.4004.200"
	benefitMsgMarker  = "benefit not found"
	// benefitHint 是给用户的可操作提示，用于解释福利通道故障。
	benefitHint = "免费福利通道缺少有效权益；上游开放时可通过「一键签到」领取，签到无法恢复已关闭的通道。使用积分推理需明确开启 codearts_credit_enabled（会消耗账号积分）"
)

// errorEnvelope 是 CodeArts / InferHub 的业务错误信封。
//
// 与 OpenAI 的 {"error":{...}} 不是一回事：后者是已经翻译好的错误帧，
// 只有前者带 error_code / error_msg。
type errorEnvelope struct {
	ErrorCode    string          `json:"error_code"`
	ErrorMsg     string          `json:"error_msg"`
	ErrorMessage string          `json:"error_message"`
	Message      string          `json:"message"`
	Error        json.RawMessage `json:"error"`
}

// carriesError 报告信封里是否真的带业务错误。
func (e errorEnvelope) carriesError() bool {
	return strings.TrimSpace(e.ErrorCode) != "" || strings.TrimSpace(e.ErrorMsg) != ""
}

// errorField 返回 error 字段的字符串形态（有的接口把错误文案放在这里）。
func (e errorEnvelope) errorField() string {
	var text string
	if len(e.Error) > 0 && json.Unmarshal(e.Error, &text) == nil {
		return strings.TrimSpace(text)
	}
	return ""
}

// Classify 把 CodeArts 的上游响应分类成共享的上游错误。
func Classify(status int, body string) *core.Failure {
	var envelope errorEnvelope
	_ = json.Unmarshal([]byte(body), &envelope)

	code := core.FirstNonEmpty(envelope.ErrorCode, envelope.errorField())
	msg := core.FirstNonEmpty(envelope.ErrorMsg, envelope.ErrorMessage, envelope.Message,
		envelope.errorField(), body)
	return classifyFailure(status, code, msg, false)
}

// ErrorFromPayload 识别 HTTP 200 响应体 / SSE data: 帧里的业务错误信封。
//
// 返回的 Failure 不带 Status：这条错误发生在「传输成功」的响应里，状态码由
// 分类推导（见 core.Failure.HTTPStatus），而不是照抄上游的 200。
func ErrorFromPayload(payload []byte) (*core.Failure, bool) {
	var envelope errorEnvelope
	if errUnmarshal := json.Unmarshal(payload, &envelope); errUnmarshal != nil {
		return nil, false
	}
	if !envelope.carriesError() {
		return nil, false
	}
	return classifyFailure(0, strings.TrimSpace(envelope.ErrorCode), core.FirstNonEmpty(envelope.ErrorMsg, envelope.ErrorMessage, envelope.Message, envelope.errorField()), true), true
}

// OpenAIErrorFrame 把业务错误翻成 OpenAI 错误帧。
//
// 宿主只认 {"error":{"message":...}} 形态的终止帧（见宿主 chunkTerminalError）：
// 认不出上游帧时它会用「流提前结束」覆盖真实原因，这正是 issue #58 的现象。
func OpenAIErrorFrame(failure *core.Failure) ([]byte, error) {
	failure = dialogueFailure(failure)
	return json.Marshal(map[string]any{
		"error": map[string]any{
			"message": failure.Msg,
			"type":    "upstream_error",
			"code":    failure.Code,
		},
	})
}

// classifyFailure 归纳 (status, code, msg) → Failure。
//
// payloadErr 表示错误出现在 200 包体/帧里（status 传 0）：这类错误的处置要按
// 「这条请求/这个模型不可用」来判，不能照搬 HTTP 状态码规则。
func classifyFailure(status int, code, msg string, payloadErr bool) *core.Failure {
	switch {
	case isSecurityTokenExpired(code, msg):
		// STS security token 过期是**可续期**的凭证问题：refresh_token 能换一套
		// 新凭据。状态按 401 归一，宿主的保活重试才会先刷新再重查，而不是把
		// 账号直接标成不可用。
		return &core.Failure{Kind: core.FailureKindCredential, Status: http.StatusUnauthorized, Msg: "CodeArts 上游临时凭证已过期"}
	case status == http.StatusUnauthorized || status == http.StatusForbidden ||
		strings.Contains(code, "ExpiredToken") || strings.Contains(code, "InvalidToken"):
		failure := &core.Failure{Kind: core.FailureKindCredential, Status: status, Msg: "CodeArts 上游拒绝凭证"}
		if isBenefitMissing(code, msg) {
			failure.Code = benefitCodeMarker
			failure.Msg = "CodeArts 上游缺少免费福利配额"
		}
		return failure
	case isBenefitMissing(code, msg):
		if payloadErr {
			// 该账号对这个模型没有免费福利：换模型或换账号即可，凭证本身没坏。
			// 归到 model_blocked（可重试、404）而不是 credential——401 会让宿主
			// 直接禁用凭证，把「某个模型不可用」升级成「账号失效」。
			return &core.Failure{Kind: core.FailureKindModelBlocked, Code: benefitCodeMarker, Msg: "CodeArts 上游缺少免费福利配额"}
		}
		return &core.Failure{Kind: core.FailureKindCredential, Status: status, Code: benefitCodeMarker, Msg: "CodeArts 上游缺少免费福利配额"}
	case status == http.StatusTooManyRequests || strings.Contains(code, "Throttling"):
		return &core.Failure{Kind: core.FailureKindRateLimit, Status: status, Msg: "CodeArts 上游请求受限，请稍后重试"}
	case status >= 500:
		return &core.Failure{Kind: core.FailureKindTransient, Status: status, Msg: "CodeArts 上游服务暂时不可用"}
	default:
		return &core.Failure{Kind: core.FailureKindClient, Status: status, Msg: "CodeArts 上游请求失败"}
	}
}

// dialogueFailure 只为对话错误追加操作指引；管理页刚执行完签到时不重复催领。
func dialogueFailure(failure *core.Failure) *core.Failure {
	if failure.Code != benefitCodeMarker {
		return failure
	}
	copy := *failure
	copy.Msg = benefitHint
	return &copy
}

// isSecurityTokenExpired 判断是否为华为云 STS 临时凭据过期。
//
// 网关对这种过期的状态码是 400（不是 401），错误码 APIG.0602、正文
// "the security token has expired"。只按状态码分类会把它当成客户端参数错误，
// 于是额度查询与签到永远拿不到重试机会。
func isSecurityTokenExpired(code, msg string) bool {
	if strings.Contains(code, "APIG.0602") {
		return true
	}
	lower := strings.ToLower(msg)
	return strings.Contains(lower, "security token has expired") ||
		strings.Contains(lower, "securitytoken has expired")
}

// isBenefitMissing 判断是否为「账号没有该模型的免费福利」。
func isBenefitMissing(code, msg string) bool {
	return strings.Contains(code, benefitCodeMarker) ||
		strings.Contains(strings.ToLower(msg), benefitMsgMarker)
}
