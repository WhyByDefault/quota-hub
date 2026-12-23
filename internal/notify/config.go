// Package notify 提供签到日报与异常告警的外发通道：Webhook 与 SMTP 邮件。
//
// 分层边界：本包只依赖标准库与 logger（见 tests/architecture_test.go 的
// layerRules），不感知任务引擎、状态文件或管理接口。调用方把配置与消息交给
// 这里，由本包决定如何编码、发送与脱敏。
//
// 安全约定：Webhook URL 路径/查询串中的 token 与 SMTP 密码属于敏感字段，
// 任何日志与错误信息都不得输出原文；本包提供 MaskURL / MaskSecret / Scrub
// 供调用方统一脱敏。
package notify

import (
	"fmt"
	"net/mail"
	"net/url"
	"strings"
	"time"
)

// Webhook 格式类型。
const (
	// TypeAuto 按 URL 主机名自动识别飞书 / 企业微信 / Telegram，其余走通用 JSON。
	TypeAuto = "auto"
	// TypeFeishu 飞书自定义机器人（msg_type + content.text）。
	TypeFeishu = "feishu"
	// TypeWeCom 企业微信群机器人（msgtype + text.content）。
	TypeWeCom = "wecom"
	// TypeTelegram Telegram Bot API sendMessage（chat_id + text）。
	TypeTelegram = "telegram"
	// TypeGeneric 通用 JSON Webhook（title / text / content / timestamp）。
	TypeGeneric = "generic"
)

// SMTP 加密模式。
const (
	TLSStartTLS = "starttls"
	TLSImplicit = "ssl"
	TLSNone     = "none"
)

// 默认值。
const (
	DefaultWebhookType     = TypeAuto
	DefaultSMTPPort        = 587
	DefaultSMTPTLS         = TLSStartTLS
	DefaultDedupMinutes    = 60
	DefaultTokenExpiryDays = 3
)

// Config 是通知通道配置。
type Config struct {
	WebhookURL     string
	WebhookType    string
	TelegramChatID string

	SMTPHost     string
	SMTPPort     int
	SMTPUsername string
	SMTPPassword string
	SMTPFrom     string
	SMTPTo       string
	SMTPTLS      string

	// DailyReport 开启每日签到日报。
	DailyReport bool
	// Alerts 开启异常告警。
	Alerts bool
	// IncludeHistory 在日报中附带当天签到历史摘要。
	IncludeHistory bool
	// DedupMinutes 是同一异常告警的去重窗口（分钟）；0 使用默认值 60。
	DedupMinutes int
	// TokenExpiryDays 是 Token 过期预警的提前天数；0 使用默认值 3。
	TokenExpiryDays int
}

// WithDefaults 补齐缺省值（不会修改接收者）。
func (c Config) WithDefaults() Config {
	if strings.TrimSpace(c.WebhookType) == "" {
		c.WebhookType = DefaultWebhookType
	}
	if c.SMTPPort <= 0 {
		c.SMTPPort = DefaultSMTPPort
	}
	if strings.TrimSpace(c.SMTPTLS) == "" {
		c.SMTPTLS = DefaultSMTPTLS
	}
	if c.DedupMinutes <= 0 {
		c.DedupMinutes = DefaultDedupMinutes
	}
	if c.TokenExpiryDays <= 0 {
		c.TokenExpiryDays = DefaultTokenExpiryDays
	}
	return c
}

// Normalize 清洗字段前后的空白并补默认值。
func (c Config) Normalize() Config {
	c.WebhookURL = strings.TrimSpace(c.WebhookURL)
	c.WebhookType = strings.ToLower(strings.TrimSpace(c.WebhookType))
	c.TelegramChatID = strings.TrimSpace(c.TelegramChatID)
	c.SMTPHost = strings.TrimSpace(c.SMTPHost)
	c.SMTPUsername = strings.TrimSpace(c.SMTPUsername)
	c.SMTPFrom = strings.TrimSpace(c.SMTPFrom)
	c.SMTPTo = strings.TrimSpace(c.SMTPTo)
	c.SMTPTLS = strings.ToLower(strings.TrimSpace(c.SMTPTLS))
	return c.WithDefaults()
}

// WebhookConfigured 报告是否配置了 Webhook 通道。
func (c Config) WebhookConfigured() bool {
	return strings.TrimSpace(c.WebhookURL) != ""
}

// SMTPConfigured 报告是否配置了 SMTP 通道（主机与收件人是必需项）。
func (c Config) SMTPConfigured() bool {
	return strings.TrimSpace(c.SMTPHost) != "" && strings.TrimSpace(c.SMTPTo) != ""
}

// Configured 报告是否至少配置了一个外发通道。
//
// 未配置时调用方必须短路：不得发起任何外发请求。
func (c Config) Configured() bool {
	return c.WebhookConfigured() || c.SMTPConfigured()
}

// ResolveWebhookType 返回实际使用的 Webhook 格式（auto 按主机名识别）。
func (c Config) ResolveWebhookType() string {
	kind := strings.ToLower(strings.TrimSpace(c.WebhookType))
	if kind == "" {
		kind = TypeAuto
	}
	if kind != TypeAuto {
		return kind
	}
	parsed, errParse := url.Parse(strings.TrimSpace(c.WebhookURL))
	if errParse != nil {
		return TypeGeneric
	}
	host := strings.ToLower(parsed.Hostname())
	switch {
	case host == "api.telegram.org":
		return TypeTelegram
	case strings.Contains(host, "feishu.cn"), strings.Contains(host, "larksuite.com"):
		return TypeFeishu
	case strings.Contains(host, "qyapi.weixin.qq.com"):
		return TypeWeCom
	default:
		return TypeGeneric
	}
}

// DedupWindow 返回异常告警的去重窗口。
func (c Config) DedupWindow() time.Duration {
	minutes := c.DedupMinutes
	if minutes <= 0 {
		minutes = DefaultDedupMinutes
	}
	return time.Duration(minutes) * time.Minute
}

// TokenExpiryWindow 返回 Token 过期预警的提前窗口。
func (c Config) TokenExpiryWindow() time.Duration {
	days := c.TokenExpiryDays
	if days <= 0 {
		days = DefaultTokenExpiryDays
	}
	return time.Duration(days) * 24 * time.Hour
}

// Secrets 返回配置里的敏感原文列表，供 Scrub 过滤日志/错误输出。
func (c Config) Secrets() []string {
	out := make([]string, 0, 2)
	if value := strings.TrimSpace(c.WebhookURL); value != "" {
		out = append(out, value)
	}
	if value := strings.TrimSpace(c.SMTPPassword); value != "" {
		out = append(out, value)
	}
	return out
}

// Validate 校验通知配置；错误信息指向具体键名。
func (c Config) Validate() error {
	cfg := c.Normalize()
	if url := cfg.WebhookURL; url != "" {
		parsed, errParse := urlparse(url)
		if errParse != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
			return fmt.Errorf("notify_webhook_url is not a valid http(s) URL")
		}
	}
	switch cfg.WebhookType {
	case TypeAuto, TypeFeishu, TypeWeCom, TypeTelegram, TypeGeneric:
	default:
		return fmt.Errorf("notify_webhook_type %q is not supported (want auto, feishu, wecom, telegram or generic)", cfg.WebhookType)
	}
	if cfg.ResolveWebhookType() == TypeTelegram && cfg.TelegramChatID == "" {
		return fmt.Errorf("notify_telegram_chat_id is required for Telegram webhook")
	}
	smtpTouched := cfg.SMTPHost != "" || cfg.SMTPTo != "" || cfg.SMTPUsername != "" ||
		cfg.SMTPFrom != "" || strings.TrimSpace(c.SMTPPassword) != ""
	if smtpTouched {
		if cfg.SMTPHost == "" {
			return fmt.Errorf("notify_smtp_host is empty")
		}
		if cfg.SMTPPort < 1 || cfg.SMTPPort > 65535 {
			return fmt.Errorf("notify_smtp_port %d is out of range (1-65535)", cfg.SMTPPort)
		}
		if cfg.SMTPTo == "" {
			return fmt.Errorf("notify_smtp_to is empty")
		}
		if _, errAddr := ParseRecipients(cfg.SMTPTo); errAddr != nil {
			return fmt.Errorf("notify_smtp_to: %w", errAddr)
		}
		sender := cfg.SMTPFrom
		if sender == "" {
			sender = cfg.SMTPUsername
		}
		if sender == "" {
			return fmt.Errorf("notify_smtp_from is empty")
		}
		if _, errAddr := mail.ParseAddress(sender); errAddr != nil {
			return fmt.Errorf("notify_smtp_from is not a valid email address")
		}
	}
	switch cfg.SMTPTLS {
	case TLSStartTLS, TLSImplicit, TLSNone:
	default:
		return fmt.Errorf("notify_smtp_tls %q is not supported (want starttls, ssl or none)", cfg.SMTPTLS)
	}
	// 无加密连接上带用户名认证等同于明文发送密码：校验阶段直接拒绝，
	// 避免用户在不知情的情况下把授权码暴露给网络中间人。
	if cfg.SMTPTLS == TLSNone && cfg.SMTPUsername != "" {
		return fmt.Errorf("notify_smtp_tls: none with notify_smtp_username sends the password in plaintext; use starttls or ssl")
	}
	if c.DedupMinutes < 0 || c.DedupMinutes > 10080 {
		return fmt.Errorf("notify_dedup_minutes %d is out of range (0-10080)", c.DedupMinutes)
	}
	if c.TokenExpiryDays < 0 || c.TokenExpiryDays > 365 {
		return fmt.Errorf("notify_token_expiry_days %d is out of range (0-365)", c.TokenExpiryDays)
	}
	return nil
}

// ParseRecipients 解析逗号 / 分号分隔的收件人列表。
func ParseRecipients(raw string) ([]string, error) {
	fields := strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || r == ';' || r == '\n' || r == '\r'
	})
	out := make([]string, 0, len(fields))
	for _, field := range fields {
		trimmed := strings.TrimSpace(field)
		if trimmed == "" {
			continue
		}
		addr, errAddr := mail.ParseAddress(trimmed)
		if errAddr != nil {
			return nil, fmt.Errorf("%q is not a valid email address", trimmed)
		}
		out = append(out, addr.Address)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("no recipients")
	}
	return out, nil
}

// urlparse 是 url.Parse 的小包装，方便单测替换/集中处理。
func urlparse(raw string) (*url.URL, error) { return url.Parse(raw) }
