package admin

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"freetier2api-plugin/cpasdk/pluginabi"
	"freetier2api-plugin/cpasdk/pluginapi"
	"freetier2api-plugin/internal/core"
	"freetier2api-plugin/internal/hostbridge"
)

// 只向同一 CPA 发一条固定的最小请求。宿主负责模型路由、冷却和代理，
// 不转发浏览器输入的地址、请求头或密钥，也不把上游响应和错误原文发回页面。
func (s *Service) verifyMember(ctx context.Context, member core.Member, model string) pluginapi.ManagementResponse {
	if _, busy := s.verifying.LoadOrStore(member.ID, true); busy {
		return connectionError(http.StatusTooManyRequests, "rate_limited")
	}
	select {
	case s.verifySlots <- struct{}{}:
	default:
		s.verifying.Delete(member.ID)
		return connectionError(http.StatusTooManyRequests, "rate_limited")
	}
	body, _ := json.Marshal(map[string]any{
		"model": model, "max_tokens": 1, "stream": false,
		"messages": []map[string]string{{"role": "user", "content": "Reply only OK."}},
	})
	request := pluginapi.HostModelExecutionRequest{
		EntryProtocol: "openai", ExitProtocol: "openai", Path: "/v1/chat/completions",
		Model: model, ForcedProvider: core.ProviderKey, CallerScope: core.MemberCallerScope(member.ID),
		Body: body, Headers: http.Header{"Content-Type": {"application/json"}},
	}
	start := time.Now()
	done := make(chan pluginapi.ManagementResponse, 1)
	// CGO 回调不可抢占，超时先返回前端。回调退出前继续占用名额，防止重复调用。
	go func() {
		defer func() { <-s.verifySlots; s.verifying.Delete(member.ID) }()
		if ctx.Err() != nil {
			return
		}
		raw, err := hostbridge.CallCtx(ctx, pluginabi.MethodHostModelExecute, request)
		done <- verificationResponse(raw, err, time.Since(start))
	}()
	select {
	case result := <-done:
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
