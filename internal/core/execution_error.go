package core

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
)

// ExecutionDiagnostic 是可交给管理接口的上游错误快照。空字段表示上游未提供可安全确认的值。
type ExecutionDiagnostic struct {
	Category       FailureKind `json:"category"`
	UpstreamStatus *int        `json:"upstream_status"`
	BusinessCode   *string     `json:"upstream_code"`
	Summary        string      `json:"summary"`
	Action         string      `json:"action"`
}

// DiagnoseExecutionError 保留宿主处置语义，只从分类和经确认的业务码生成对外数据。
func DiagnoseExecutionError(err error) (ExecutionDiagnostic, *PluginError) {
	pluginErr := *ToPluginError(err).(*PluginError)
	var diagnostic ExecutionDiagnostic
	var upstream UpstreamError
	var origin interface{ UpstreamOrigin() (int, string) }
	var failure *Failure
	switch {
	case errors.As(err, &failure) && failure != nil:
		diagnostic.Category = failure.Kind
		diagnostic.setOrigin(failure.Status, failure.Code)
	case errors.As(err, &upstream):
		diagnostic.Category = FailureKind(upstream.UpstreamKind())
		if errors.As(err, &origin) {
			diagnostic.setOrigin(origin.UpstreamOrigin())
		}
	default:
		if classified := classifyTransportError(err); classified != nil {
			diagnostic.Category = classified.Kind
			diagnostic.setOrigin(classified.Status, "")
		}
	}
	if diagnostic.Category == FailureKindClient && diagnostic.UpstreamStatus != nil {
		switch *diagnostic.UpstreamStatus {
		case http.StatusUnauthorized:
			diagnostic.Category = FailureKindCredential
		case http.StatusTooManyRequests:
			diagnostic.Category = FailureKindRateLimit
		}
	}
	if diagnostic.Category == FailureKindClient && diagnostic.BusinessCode != nil {
		switch *diagnostic.BusinessCode {
		case "model_not_found", "model_not_allowed", "model_forbidden", "model_blocked":
			diagnostic.Category = FailureKindModelBlocked
		}
	}
	diagnostic.selectAction()
	if errors.Is(err, context.DeadlineExceeded) {
		diagnostic.Summary = "等待上游响应超时，请稍后重试。"
	}
	pluginErr.Code = upstreamCode(diagnostic.Category.String())
	pluginErr.Message = diagnostic.Summary
	return diagnostic, &pluginErr
}

func (d *ExecutionDiagnostic) setOrigin(status int, code string) {
	if status >= 100 && status <= 599 {
		d.UpstreamStatus = &status
	}
	if code = safeBusinessCode(code); code != "" {
		d.BusinessCode = &code
	}
}

func safeBusinessCode(code string) string {
	// code 字段也可能装有动态标识或敏感原文，仅输出已知的协议常量。
	switch code {
	case "429", "1001", "1005", "1008", "1210",
		"3001", "3006", "3007", "3008", "3009", "3010", "3012",
		"4001", "4004", "4008", "4011", "4023", "6004", "9074",
		"11102", "11115", "11128", "11135", "11140", "14018", "50110",
		"400000", "410000", "APIG.0602", "InferHub.4004.200",
		"model_not_found", "model_not_allowed", "model_forbidden",
		"invalid_api_key", "rate_limit_exceeded", "insufficient_quota",
		"quota_exceeded", "insufficient_credit", "model_blocked":
		return code
	default:
		return ""
	}
}

func (d *ExecutionDiagnostic) selectAction() {
	switch d.Category {
	case FailureKindCredential, FailureKindSessionDead:
		d.Action, d.Summary = "reauthenticate", "上游拒绝了认证，请联系管理员检查凭证并在需要时重新登录。"
	case FailureKindHardCredit, FailureKindQuota:
		d.Action, d.Summary = "quota_exhausted", "上游返回额度或权益不足，请联系管理员检查可用额度或切换模型。"
	case FailureKindSoftRate, FailureKindRateLimit:
		d.Action, d.Summary = "wait_cooldown", "上游限制了请求频率，请等待冷却后再试。"
	case FailureKindModelBlocked:
		d.Action, d.Summary = "disable_model", "上游报告模型不可用，请联系管理员检查额度和模型权限，确认不可用后可停用该模型。"
	case FailureKindBadParams, FailureKindClient, FailureKindChannelRejected:
		d.Action, d.Summary = "check_request", "上游无法处理此请求，请检查模型和请求参数后再试。"
	case FailureKindPromptTooLong:
		d.Action, d.Summary = "check_request", "请求超过上游上下文限制，请缩短输入后再试。"
	case FailureKindContentBlocked:
		d.Action, d.Summary = "check_request", "上游内容校验未通过，请检查输入后再试。"
	case FailureKindImageInvalid:
		d.Action, d.Summary = "check_request", "上游拒绝了图片参数，请检查图片格式和大小后再试。"
	case FailureKindAccountFault:
		d.Action, d.Summary = "retry_later", "上游报告渠道暂不可用，请稍后重试或联系管理员。"
	case FailureKindNone, FailureKindNotFound, FailureKindServer, FailureKindWAFBlock, FailureKindTransient, FailureKindBusy:
		d.Action, d.Summary = "retry_later", "上游响应异常，请稍后重试。"
	default:
		d.Category = FailureKindTransient
		d.Action, d.Summary = "retry_later", "未能完成上游请求，请稍后重试。"
	}
	if d.BusinessCode == nil {
		return
	}
	switch {
	case *d.BusinessCode == "InferHub.4004.200" ||
		(d.Category == FailureKindModelBlocked && *d.BusinessCode == "4004"):
		d.Action, d.Summary = "quota_exhausted", "免费福利通道缺少有效权益，请联系管理员检查权益或切换模型。"
	case d.Category == FailureKindModelBlocked && *d.BusinessCode == "1005":
		d.Action, d.Summary = "quota_exhausted", "上游报告该模型额度不足，请联系管理员检查模型额度或切换模型。"
	}
}

// OpenAIExecutionError 识别透传供应商在成功响应或 SSE 中返回的标准错误信封。
// 只用于执行器出口。常规完成正文和分片保持原始字节。
func OpenAIExecutionError(payload []byte) *Failure {
	if !bytes.Contains(payload, []byte(`"error"`)) && !bytes.Contains(payload, []byte(`\u`)) {
		return nil
	}
	var envelope struct {
		Error json.RawMessage `json:"error"`
	}
	if json.Unmarshal(payload, &envelope) != nil || len(envelope.Error) == 0 ||
		(envelope.Error[0] != '{' && envelope.Error[0] != '"') {
		return nil
	}
	var detail struct {
		Code json.RawMessage `json:"code"`
		Type string          `json:"type"`
	}
	_ = json.Unmarshal(envelope.Error, &detail)
	code := readBusinessCode(detail.Code)
	kind := FailureKindClient
	switch code {
	case "model_not_found", "model_not_allowed", "model_forbidden", "model_blocked":
		kind = FailureKindModelBlocked
	case "invalid_api_key":
		kind = FailureKindCredential
	case "insufficient_quota", "quota_exceeded", "insufficient_credit":
		kind = FailureKindHardCredit
	case "rate_limit_exceeded":
		kind = FailureKindRateLimit
	default:
		switch detail.Type {
		case "authentication_error":
			kind = FailureKindCredential
		case "rate_limit_error":
			kind = FailureKindRateLimit
		case "server_error":
			kind = FailureKindTransient
		}
	}
	// 透传接口未把原始 HTTP 状态带到执行器出口。
	return &Failure{Kind: kind, Code: code}
}

// ReadUpstreamBusinessCode 读取 JSON 错误信封中已知的业务码常量。
func ReadUpstreamBusinessCode(body string) string {
	var fields, nested map[string]json.RawMessage
	if json.Unmarshal([]byte(body), &fields) != nil {
		return ""
	}
	_ = json.Unmarshal(fields["error"], &nested)
	for _, object := range []map[string]json.RawMessage{fields, nested} {
		for _, key := range []string{"code", "errCode", "error_code"} {
			if code := safeBusinessCode(readBusinessCode(object[key])); code != "" {
				return code
			}
		}
	}
	return ""
}

func readBusinessCode(raw json.RawMessage) string {
	var value string
	if len(raw) == 0 || len(raw) > 64 {
		return ""
	}
	if raw[0] == '"' {
		if json.Unmarshal(raw, &value) == nil && value != "0" {
			return value
		}
		return ""
	}
	if code, err := strconv.ParseInt(string(raw), 10, 64); err == nil && code != 0 {
		return string(raw)
	}
	return ""
}
