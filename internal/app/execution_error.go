package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"freetier2api-plugin/internal/core"
)

// executionError 统一非流式失败、建流失败与已开始的流式失败。
func (a *App) executionError(prepared preparedExecution, attempt healthAttempt, ctx context.Context, err error) *core.PluginError {
	var local *core.PluginError
	if errors.As(err, &local) && local != nil && local.Code == freePoolEmpty {
		a.finishHealthAttempt(attempt, core.ExecutionDiagnostic{}, nil, true)
		return freePoolError()
	}
	if errors.As(err, &local) && local != nil && local.Code == "permission_error" && local.HTTPStatus == http.StatusForbidden {
		a.finishHealthAttempt(attempt, core.ExecutionDiagnostic{}, nil, true)
		return memberExecutionDenied()
	}
	if errors.Is(err, context.Canceled) {
		a.finishHealthAttempt(attempt, core.ExecutionDiagnostic{}, nil, true)
		return core.ToPluginError(err).(*core.PluginError)
	}
	diagnostic, failure := core.DiagnoseExecutionError(err)
	health := healthDiagnosticFallback(diagnostic, err)
	a.finishHealthAttempt(attempt, health, failure, canceledHealthAttempt(ctx, err))
	if _, reason, cooling := healthFailure(health); reason != "" || cooling {
		failure.Retryable = true
	}
	requestID := a.admin.RecordUpstreamError(prepared.vendor.ID(), prepared.credential.FileIDValue(), prepared.rpc.AuthID, a.now(), diagnostic)

	errorType := "invalid_request_error"
	switch {
	case failure.HTTPStatus == http.StatusUnauthorized:
		errorType = "authentication_error"
	case failure.HTTPStatus == http.StatusForbidden:
		errorType = "permission_error"
	case failure.HTTPStatus == http.StatusTooManyRequests:
		errorType = "rate_limit_error"
	case failure.HTTPStatus >= http.StatusInternalServerError:
		errorType = "server_error"
	}
	// CPA 会沿用合法的 JSON 错误信封。把关联号也放进人类可读文案，
	// 供只保留 message 的客户端或宿主错误路径使用。
	detail := struct {
		Code      string `json:"code"`
		Message   string `json:"message"`
		Type      string `json:"type"`
		Action    string `json:"action"`
		RequestID string `json:"request_id"`
	}{
		Code:      failure.Code,
		Message:   fmt.Sprintf("%s（排障编号 %s）", diagnostic.Summary, requestID),
		Type:      errorType,
		Action:    diagnostic.Action,
		RequestID: requestID,
	}
	body, _ := json.Marshal(map[string]any{"error": detail})
	failure.Message = string(body)
	return failure
}
