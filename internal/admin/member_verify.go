package admin

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"freetier2api-plugin/cpasdk/pluginabi"
	"freetier2api-plugin/cpasdk/pluginapi"
	"freetier2api-plugin/internal/core"
	"freetier2api-plugin/internal/hostbridge"
)

const (
	// Cline 的非流式请求保留 max_tokens，适配器本身只发一次 HTTP 调用。
	MemberVerificationVendor = "cline"
	// CPA 对外部 Key 产生十六进制 scope。验证 scope 只由内部回调设置。
	MemberVerificationScopePrefix = "freetier-verify:"
)

type MemberVerification struct {
	Context context.Context
	Allowed func() bool
	model   string
	authID  string
	claimed atomic.Bool
}

// ClaimMemberVerification 保证宿主即使在同一凭证上重试，也只能执行一次。
func (s *Service) ClaimMemberVerification(scope, model, authID string) *MemberVerification {
	value, ok := s.verifications.Load(scope)
	if !ok {
		return nil
	}
	verification := value.(*MemberVerification)
	if verification.model != model || verification.authID != authID || !verification.claimed.CompareAndSwap(false, true) {
		return nil
	}
	return verification
}

func MemberVerificationBody(model string) []byte {
	body, _ := json.Marshal(map[string]any{
		"model": model, "max_tokens": 1, "stream": false, "reasoning_effort": "low",
		"messages": []map[string]string{{"role": "user", "content": "Reply only OK."}},
	})
	return body
}

// 固定到一个明确保留输出上限的 CPA 凭证。执行器在收到宿主回调后再次检查
// 验证身份和截止时间。页面只收到分类状态，不接收上游响应原文。
func (s *Service) verifyMember(ctx context.Context, member core.Member, model, authID string, allowed func() bool) pluginapi.ManagementResponse {
	if _, busy := s.verifying.LoadOrStore(member.ID, true); busy {
		return connectionError(http.StatusTooManyRequests, "rate_limited")
	}
	select {
	case s.verifySlots <- struct{}{}:
	default:
		s.verifying.Delete(member.ID)
		return connectionError(http.StatusTooManyRequests, "rate_limited")
	}
	scope := MemberVerificationScopePrefix + core.RandomHex(16)
	verification := &MemberVerification{Context: ctx, model: model, authID: authID, Allowed: allowed}
	s.verifications.Store(scope, verification)
	defer s.verifications.Delete(scope)
	request := pluginapi.HostModelExecutionRequest{
		EntryProtocol: "openai", ExitProtocol: "openai", Path: "/v1/chat/completions",
		Model: model, ForcedProvider: core.ProviderKey, AuthID: authID, CallerScope: scope,
		Body: MemberVerificationBody(model), Headers: http.Header{"Content-Type": {"application/json"}},
	}
	start := time.Now()
	done := make(chan pluginapi.ManagementResponse, 1)
	// 超时先返回页面。已派发的宿主回调退出后才释放名额。
	if !hostbridge.StartScopedWork(func() {
		result := connectionError(http.StatusForbidden, "model_unavailable")
		if allowed() {
			raw, err := hostbridge.CallCtx(ctx, pluginabi.MethodHostModelExecute, request)
			result = verificationResponse(raw, err, time.Since(start))
		}
		<-s.verifySlots
		s.verifying.Delete(member.ID)
		done <- result
	}) {
		<-s.verifySlots
		s.verifying.Delete(member.ID)
		return connectionError(http.StatusServiceUnavailable, "unavailable")
	}
	select {
	case result := <-done:
		if ctx.Err() != nil {
			return connectionError(http.StatusGatewayTimeout, "timeout")
		}
		return result
	case <-ctx.Done():
		return connectionError(http.StatusGatewayTimeout, "timeout")
	}
}

func verificationResponse(raw json.RawMessage, err error, elapsed time.Duration) pluginapi.ManagementResponse {
	var resp pluginapi.HostModelExecutionResponse
	if err != nil {
		var coded interface{ StatusCode() int }
		if errors.As(err, &coded) {
			resp.StatusCode = coded.StatusCode()
		}
		if errors.Is(err, context.DeadlineExceeded) {
			resp.StatusCode = http.StatusGatewayTimeout
		}
		resp.Body = []byte(err.Error())
	} else if json.Unmarshal(raw, &resp) != nil {
		return connectionError(http.StatusBadGateway, "verify_failed")
	}
	if err == nil && resp.StatusCode >= 200 && resp.StatusCode < 300 {
		var reply struct {
			Choices []struct{ Message *struct{ Role string } } `json:"choices"`
			Error   *struct {
				Code string
				Type string
			} `json:"error"`
		}
		if json.Unmarshal(resp.Body, &reply) == nil && reply.Error == nil && len(reply.Choices) > 0 &&
			reply.Choices[0].Message != nil && reply.Choices[0].Message.Role == "assistant" {
			return memberResponse(http.StatusOK, map[string]any{"ok": true, "latency_ms": elapsed.Milliseconds()})
		}
	}
	// 同一 429 可能是短期限流，也可能是额度已用尽。只用已知分类判断。
	reason := strings.ToLower(string(resp.Body))
	switch {
	case resp.StatusCode == http.StatusPaymentRequired || strings.Contains(reason, "insufficient_quota") ||
		strings.Contains(reason, "quota_exhausted") || strings.Contains(reason, "credential_quota") ||
		strings.Contains(reason, "insufficient balance") || strings.Contains(reason, "额度不足"):
		return connectionError(http.StatusPaymentRequired, "quota_exhausted")
	case resp.StatusCode == http.StatusTooManyRequests || strings.Contains(reason, "rate_limit"):
		return connectionError(http.StatusTooManyRequests, "rate_limited")
	case resp.StatusCode == http.StatusRequestTimeout || resp.StatusCode == http.StatusGatewayTimeout ||
		strings.Contains(reason, "deadline exceeded") || strings.Contains(reason, "timeout"):
		return connectionError(http.StatusGatewayTimeout, "timeout")
	case resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusServiceUnavailable ||
		strings.Contains(reason, "model_not_found") || strings.Contains(reason, "model_unavailable"):
		return connectionError(http.StatusServiceUnavailable, "model_unavailable")
	default:
		// 上游的认证错误属于渠道，成员会话由入口独立校验。
		return connectionError(http.StatusBadGateway, "verify_failed")
	}
}
