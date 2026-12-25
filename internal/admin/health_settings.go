package admin

import (
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode"

	"freetier2api-plugin/cpasdk/pluginapi"
	"freetier2api-plugin/internal/hostbridge"
	"freetier2api-plugin/internal/notify"
	"freetier2api-plugin/internal/state"
)

// 不回显目标、主机和凭证。未提交的通道沿用当前配置，替换通道时不继承旧密钥。
type healthSettingsInput struct {
	MaxMinutes int   `json:"max_minutes"`
	Recovery   *bool `json:"recovery"`
	Alerts     *bool `json:"alerts"`
	Webhook    *struct {
		URL    string `json:"url"`
		ChatID string `json:"chat_id"`
	} `json:"webhook"`
	SMTP *struct {
		Host     string `json:"host"`
		Port     int    `json:"port"`
		Username string `json:"username"`
		Password string `json:"password"`
		From     string `json:"from"`
		To       string `json:"to"`
		TLS      string `json:"tls"`
	} `json:"smtp"`
}

func (s *Service) healthSettings(req pluginapi.ManagementRequest, method string) pluginapi.ManagementResponse {
	cfg := s.tasks.NotifyConfig()
	if method == http.MethodPost {
		input, err := decodeRequest[healthSettingsInput](req.Body)
		invalid := healthResponseError(http.StatusBadRequest, "invalid_health_settings")
		if err != nil || input.MaxMinutes < 1 || input.MaxMinutes > 10080 || input.Alerts == nil || input.Recovery == nil {
			return invalid
		}
		if w := input.Webhook; w != nil {
			w.URL = strings.TrimSpace(w.URL)
			u, err := url.Parse(w.URL)
			if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Fragment != "" {
				return invalid
			}
			cfg.WebhookURL, cfg.WebhookType, cfg.TelegramChatID = w.URL, notify.TypeAuto, w.ChatID
		}
		if m := input.SMTP; m != nil {
			m.Host = strings.TrimSpace(m.Host)
			if m.Host == "" || strings.IndexFunc(m.Host, unicode.IsSpace) >= 0 || strings.ContainsAny(m.Host, "/\\") || m.Port < 1 || m.Port > 65535 || (m.TLS != "ssl" && m.TLS != "starttls") {
				return invalid
			}
			cfg.SMTPHost, cfg.SMTPPort, cfg.SMTPUsername, cfg.SMTPPassword = m.Host, m.Port, m.Username, m.Password
			cfg.SMTPFrom, cfg.SMTPTo, cfg.SMTPTLS = m.From, m.To, m.TLS
		}
		changeNotify := input.Webhook != nil || input.SMTP != nil || cfg.Alerts != *input.Alerts
		cfg.Alerts = *input.Alerts
		cfg = cfg.Normalize()
		if cfg.Validate() != nil || (changeNotify && cfg.Alerts && !cfg.Configured()) || (*input.Recovery && (!cfg.Alerts || !cfg.Configured())) {
			return invalid
		}
		s.deps.MutateState(func(current *state.State) {
			current.HealthMaxCooldownMinutes = input.MaxMinutes
			current.HealthRecovery = *input.Recovery
			if !changeNotify {
				return
			}
			current.Notify = &state.NotifySettings{
				WebhookURL: cfg.WebhookURL, WebhookType: cfg.WebhookType, TelegramChatID: cfg.TelegramChatID,
				SMTPHost: cfg.SMTPHost, SMTPPort: cfg.SMTPPort, SMTPUsername: cfg.SMTPUsername, SMTPPassword: cfg.SMTPPassword,
				SMTPFrom: cfg.SMTPFrom, SMTPTo: cfg.SMTPTo, SMTPTLS: cfg.SMTPTLS,
				DailyReport: cfg.DailyReport, Alerts: cfg.Alerts, IncludeHistory: cfg.IncludeHistory,
				DedupMinutes: cfg.DedupMinutes, TokenExpiryDays: cfg.TokenExpiryDays,
			}
		})
	}
	current := s.deps.State()
	minutes := current.HealthMaxCooldownMinutes
	if minutes == 0 {
		minutes = s.deps.Config().HealthMaxCooldownMinutes
	}
	return diagnosticsResponse(map[string]any{"max_minutes": minutes, "alerts": cfg.Alerts, "recovery": current.HealthRecovery,
		"webhook_configured": cfg.WebhookConfigured(), "smtp_configured": cfg.SMTPConfigured()})
}

func (s *Service) testHealthNotification(req pluginapi.ManagementRequest) pluginapi.ManagementResponse {
	input, err := decodeRequest[struct {
		Channel string `json:"channel"`
	}](req.Body)
	cfg := s.tasks.NotifyConfig()
	switch input.Channel {
	case "webhook":
		cfg.SMTPHost = ""
	case "smtp":
		cfg.WebhookURL = ""
	default:
		return healthResponseError(http.StatusBadRequest, "invalid_channel")
	}
	if err != nil || !cfg.Configured() {
		return healthResponseError(http.StatusBadRequest, "invalid_channel")
	}
	ctx, cancel := hostbridge.ManagementContext(req, 30*time.Second)
	defer cancel()
	if notify.NewDispatcher(cfg).Send(ctx, notify.Message{Kind: notify.KindAlert, Title: "Quota Hub", Body: "渠道健康通知测试 / Channel health test"}) != nil {
		return healthResponseError(http.StatusBadGateway, "delivery_failed")
	}
	return diagnosticsResponse(map[string]bool{"ok": true})
}
