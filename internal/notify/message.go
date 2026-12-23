package notify

import (
	"strings"
	"time"
	"unicode/utf8"
)

// Kind 是消息类型。
type Kind string

const (
	// KindDailyReport 每日签到日报。
	KindDailyReport Kind = "daily_report"
	// KindAlert 异常告警。
	KindAlert Kind = "alert"
)

// Message 是一条待发送的通知。
type Message struct {
	Kind  Kind
	Title string
	// Body 是纯文本正文（多行用 \n 分隔）。发送器负责按通道格式转义/包装
	// （例如 Telegram 走纯文本 HTML 转义、飞书用 content.text）。
	Body string
	// Text 是覆盖正文的完整纯文本（非空时优先，便于告警按模板拼一行）。
	Text string
	// Timestamp 是消息生成时刻（展示用）。
	Timestamp time.Time

	// telegramChatID 由 Sender 注入（仅 Telegram 通道使用）。
	telegramChatID string
}

// TextContent 返回实际展示的正文：Title + Body 或 Text。
func (m Message) TextContent() string {
	if strings.TrimSpace(m.Text) != "" {
		return strings.TrimSpace(m.Text)
	}
	parts := make([]string, 0, 2)
	if title := strings.TrimSpace(m.Title); title != "" {
		parts = append(parts, title)
	}
	if body := strings.TrimSpace(m.Body); body != "" {
		parts = append(parts, body)
	}
	return strings.Join(parts, "\n")
}

// Subject 返回适合作为邮件主题 / webhook title 的标题。
func (m Message) Subject() string {
	if title := strings.TrimSpace(m.Title); title != "" {
		return title
	}
	text := m.TextContent()
	if index := strings.IndexByte(text, '\n'); index >= 0 {
		text = text[:index]
	}
	return Truncate(text, 80)
}

// ByteLen 返回正文字节数（测试/日志用）。
func (m Message) ByteLen() int { return len(m.TextContent()) }

// RuneLen 返回正文字符数。
func (m Message) RuneLen() int { return utf8.RuneCountInString(m.TextContent()) }

// webhookPayload 针对不同 Webhook 形态构造请求 JSON。
func webhookPayload(kind string, msg Message) map[string]any {
	text := msg.TextContent()
	switch kind {
	case TypeFeishu:
		return map[string]any{
			"msg_type": "text",
			"content":  map[string]any{"text": text},
		}
	case TypeWeCom:
		return map[string]any{
			"msgtype": "text",
			"text":    map[string]any{"content": text},
		}
	case TypeTelegram:
		return map[string]any{
			"chat_id":                  msg.telegramChatID,
			"text":                     text,
			"disable_web_page_preview": true,
		}
	default:
		return map[string]any{
			"title":     msg.Subject(),
			"text":      text,
			"content":   text,
			"kind":      string(msg.Kind),
			"timestamp": msg.Timestamp.Format(time.RFC3339),
		}
	}
}

// telegramChatID 在 Message 上携带 Telegram 目标（由 Sender 在发送前注入）。
//
// 只有 Telegram 通道需要；放在 Message 上而不是全局配置里，是为了让
// webhookPayload 保持纯函数、单测不依赖 Sender 内部状态。
func (m Message) withTelegramChatID(chatID string) Message {
	if m.telegramChatID != "" || chatID == "" {
		return m
	}
	m.telegramChatID = chatID
	return m
}
