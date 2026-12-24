package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"

	"freetier2api-plugin/internal/logger"
)

// webhookTimeout 是单次 Webhook 外发的超时上限。
const webhookTimeout = 10 * time.Second

// WebhookSender 通过 HTTP POST 发送 JSON Webhook。
type WebhookSender struct {
	cfg    Config
	client *http.Client
}

// NewWebhookSender 构造 Webhook 发送器；未配置 Webhook 时返回 nil。
func NewWebhookSender(cfg Config) *WebhookSender {
	normalized := cfg.Normalize()
	if !normalized.WebhookConfigured() {
		return nil
	}
	return &WebhookSender{
		cfg:    normalized,
		client: &http.Client{Timeout: webhookTimeout},
	}
}

// WithClient 返回替换了底层 HTTP 客户端的副本（测试注入用）。
func (s *WebhookSender) WithClient(client *http.Client) *WebhookSender {
	if s == nil || client == nil {
		return s
	}
	copied := *s
	copied.client = client
	return &copied
}

// Send 发送一条消息。非 2xx 响应或响应体声明失败（飞书/企微 code != 0）视为失败。
func (s *WebhookSender) Send(ctx context.Context, msg Message) error {
	if s == nil || !s.cfg.WebhookConfigured() {
		return fmt.Errorf("webhook is not configured")
	}
	kind := s.cfg.ResolveWebhookType()
	msg = msg.withTelegramChatID(s.cfg.TelegramChatID)
	payload := webhookPayload(kind, msg)
	raw, errMarshal := json.Marshal(payload)
	if errMarshal != nil {
		return fmt.Errorf("marshal webhook payload: %w", errMarshal)
	}
	req, errNew := http.NewRequestWithContext(ctx, http.MethodPost, s.cfg.WebhookURL, bytes.NewReader(raw))
	if errNew != nil {
		return fmt.Errorf("invalid webhook URL")
	}
	req.Header.Set("Content-Type", "application/json")
	resp, errDo := s.client.Do(req)
	if errDo != nil {
		return fmt.Errorf("webhook request failed (%T)", errDo)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("webhook returned HTTP %d", resp.StatusCode)
	}
	if errBiz := webhookBusinessError(kind, body); errBiz != nil {
		return fmt.Errorf("webhook rejected message: %w", errBiz)
	}
	logger.Debug("通知：Webhook 已发送（类型=%s，字节=%d）", kind, len(raw))
	return nil
}

// webhookBusinessError 识别 200 响应里的业务失败。
//
// 飞书 / 企业微信 / Telegram 在参数错误时都可能返回 HTTP 200 + 非 0 code，
// 只看状态码会把「token 失效」误判为已送达。
func webhookBusinessError(kind string, body []byte) error {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil
	}
	var envelope struct {
		Code       *int  `json:"code"`
		StatusCode *int  `json:"status_code"`
		ErrCode    *int  `json:"errcode"`
		OK         *bool `json:"ok"`
	}
	if errUnmarshal := json.Unmarshal(trimmed, &envelope); errUnmarshal != nil {
		return nil
	}
	switch kind {
	case TypeFeishu:
		// 飞书成功响应：{"code":0,"msg":"success"} 或 {"StatusCode":0}
		if envelope.Code != nil && *envelope.Code != 0 {
			return fmt.Errorf("feishu code=%d", *envelope.Code)
		}
		if envelope.StatusCode != nil && *envelope.StatusCode != 0 {
			return fmt.Errorf("feishu status_code=%d", *envelope.StatusCode)
		}
	case TypeWeCom:
		// 企业微信成功响应：{"errcode":0,"errmsg":"ok"}；旧版/兼容网关也可能
		// 返回 code 字段，两种都识别。
		if envelope.ErrCode != nil && *envelope.ErrCode != 0 {
			return fmt.Errorf("wecom errcode=%d", *envelope.ErrCode)
		}
		if envelope.Code != nil && *envelope.Code != 0 {
			return fmt.Errorf("wecom code=%d", *envelope.Code)
		}
	default:
		if envelope.OK != nil && !*envelope.OK {
			return fmt.Errorf("webhook ok=false")
		}
	}
	return nil
}
