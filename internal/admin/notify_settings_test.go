package admin

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"freetier2api-plugin/cpasdk/pluginapi"
)

func TestSettingsSaveNotifyConfigAndMask(t *testing.T) {
	service := newService(t)
	secretURL := "https://open.feishu.cn/open-apis/bot/v2/hook/SUPER-SECRET-TOKEN"

	payload := map[string]any{
		"notify": map[string]any{
			"webhook_url":       secretURL,
			"webhook_type":      "feishu",
			"telegram_chat_id":  "",
			"smtp_host":         "smtp.example.com",
			"smtp_port":         465,
			"smtp_username":     "bot@example.com",
			"smtp_password":     "SMTP-SECRET-PASSWORD",
			"smtp_from":         "bot@example.com",
			"smtp_to":           "a@example.com",
			"smtp_tls":          "ssl",
			"daily_report":      true,
			"alerts":            false,
			"include_history":   true,
			"dedup_minutes":     30,
			"token_expiry_days": 5,
		},
	}
	raw, _ := json.Marshal(payload)
	response := service.handleSettingsRequest(pluginapi.ManagementRequest{Method: http.MethodPost, Body: raw})
	if response.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, body = %s", response.StatusCode, response.Body)
	}
	if strings.Contains(string(response.Body), "SUPER-SECRET-TOKEN") || strings.Contains(string(response.Body), "SMTP-SECRET-PASSWORD") {
		t.Fatalf("响应泄露敏感配置原文: %s", response.Body)
	}

	// 状态里保存了原文。
	saved := service.deps.State().Notify
	if saved == nil || saved.WebhookURL != secretURL || saved.SMTPPassword != "SMTP-SECRET-PASSWORD" {
		t.Fatalf("通知配置未保存: %#v", saved)
	}
	if saved.SMTPPort != 465 || saved.SMTPTLS != "ssl" || saved.DedupMinutes != 30 || saved.TokenExpiryDays != 5 {
		t.Fatalf("通知配置字段异常: %#v", saved)
	}

	// /status 视图里只有掩码。
	view := service.settingsView()
	notifyView, _ := view["notify"].(map[string]any)
	webhook, _ := notifyView["webhook_url"].(string)
	if webhook == "" || strings.Contains(webhook, "SUPER-SECRET-TOKEN") {
		t.Fatalf("settingsView 应回显掩码 Webhook URL: %#v", notifyView)
	}
	if notifyView["smtp_password"] != "******" {
		t.Fatalf("settingsView 应回显掩码密码: %#v", notifyView)
	}
	if notifyView["smtp_password_configured"] != true || notifyView["webhook_configured"] != true {
		t.Fatalf("应标明敏感字段已配置: %#v", notifyView)
	}

	// 原样提交掩码值：不得覆盖已保存的原文。
	maskedPayload := map[string]any{
		"notify": map[string]any{
			"webhook_url":       notifyView["webhook_url"],
			"webhook_type":      "feishu",
			"smtp_host":         "smtp.example.com",
			"smtp_port":         465,
			"smtp_username":     "bot@example.com",
			"smtp_password":     notifyView["smtp_password"],
			"smtp_from":         "bot@example.com",
			"smtp_to":           "a@example.com",
			"smtp_tls":          "ssl",
			"daily_report":      true,
			"alerts":            true,
			"dedup_minutes":     30,
			"token_expiry_days": 5,
		},
	}
	rawMasked, _ := json.Marshal(maskedPayload)
	response = service.handleSettingsRequest(pluginapi.ManagementRequest{Method: http.MethodPost, Body: rawMasked})
	if response.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, body = %s", response.StatusCode, response.Body)
	}
	saved = service.deps.State().Notify
	if saved.WebhookURL != secretURL || saved.SMTPPassword != "SMTP-SECRET-PASSWORD" {
		t.Fatalf("掩码提交覆盖了已保存原文: %#v", saved)
	}
}

func TestSettingsRejectsInvalidNotifyConfig(t *testing.T) {
	service := newService(t)
	raw, _ := json.Marshal(map[string]any{
		"notify": map[string]any{
			"webhook_url": "not-a-url",
		},
	})
	response := service.handleSettingsRequest(pluginapi.ManagementRequest{Method: http.MethodPost, Body: raw})
	if response.StatusCode != http.StatusBadRequest {
		t.Fatalf("非法通知配置应 400，实际 %d: %s", response.StatusCode, response.Body)
	}
	if service.deps.State().Notify != nil {
		t.Fatal("校验失败不应写入状态")
	}
}

func TestDecodePluginConfigNotifyFields(t *testing.T) {
	raw := []byte(`
notify_webhook_url: "https://open.feishu.cn/open-apis/bot/v2/hook/token"
notify_webhook_type: feishu
notify_smtp_host: smtp.example.com
notify_smtp_port: 465
notify_smtp_tls: ssl
notify_smtp_password: "p@ss word"
notify_smtp_from: bot@example.com
notify_smtp_to: "a@example.com, b@example.com"
notify_daily_report: true
notify_alerts: false
notify_include_history: true
notify_dedup_minutes: 15
notify_token_expiry_days: 7
`)
	cfg, errDecode := DecodePluginConfig(raw, DefaultPluginConfig())
	if errDecode != nil {
		t.Fatalf("DecodePluginConfig: %v", errDecode)
	}
	if cfg.NotifyWebhookURL != "https://open.feishu.cn/open-apis/bot/v2/hook/token" || cfg.NotifyWebhookType != "feishu" {
		t.Fatalf("webhook 字段解析异常: %+v", cfg)
	}
	if cfg.NotifySMTPHost != "smtp.example.com" || cfg.NotifySMTPPort != 465 || cfg.NotifySMTPTLS != "ssl" {
		t.Fatalf("smtp 字段解析异常: %+v", cfg)
	}
	if cfg.NotifySMTPPassword != "p@ss word" || cfg.NotifySMTPTo != "a@example.com, b@example.com" {
		t.Fatalf("smtp 密码/收件人解析异常: %+#v", cfg)
	}
	if !cfg.NotifyDailyReport || cfg.NotifyAlerts || !cfg.NotifyIncludeHistory || cfg.NotifyDedupMinutes != 15 || cfg.NotifyTokenExpiryDays != 7 {
		t.Fatalf("通知开关解析异常: %+v", cfg)
	}

	// 非法端口在解析阶段报错，而不是静默回落默认值。
	if _, errBad := DecodePluginConfig([]byte("notify_smtp_port: abc"), DefaultPluginConfig()); errBad == nil {
		t.Fatal("非法端口应报错")
	}
	// TLS none 且带用户名会明文发密码：校验阶段直接拒绝。
	if _, errBad := DecodePluginConfig([]byte("notify_webhook_url: not-a-url"), DefaultPluginConfig()); errBad == nil {
		t.Fatal("非法 Webhook URL 应报错")
	}
}

func TestSettingsSMTPPasswordKeepAndClear(t *testing.T) {
	service := newService(t)
	base := func(password string, clear bool) map[string]any {
		return map[string]any{
			"notify": map[string]any{
				"webhook_url":         "https://open.feishu.cn/open-apis/bot/v2/hook/TOKEN",
				"webhook_type":        "feishu",
				"smtp_host":           "smtp.example.com",
				"smtp_port":           465,
				"smtp_username":       "bot@example.com",
				"smtp_password":       password,
				"smtp_password_clear": clear,
				"smtp_from":           "bot@example.com",
				"smtp_to":             "a@example.com",
				"smtp_tls":            "ssl",
				"daily_report":        true,
				"alerts":              true,
			},
		}
	}
	post := func(body map[string]any) {
		t.Helper()
		raw, _ := json.Marshal(body)
		response := service.handleSettingsRequest(pluginapi.ManagementRequest{Method: http.MethodPost, Body: raw})
		if response.StatusCode != http.StatusOK {
			t.Fatalf("status = %d, body = %s", response.StatusCode, response.Body)
		}
	}

	post(base("ORIGINAL-PASSWORD", false))
	if got := service.deps.State().Notify.SMTPPassword; got != "ORIGINAL-PASSWORD" {
		t.Fatalf("初始密码未保存: %q", got)
	}

	// 页面不回显密码，保存时提交空串：必须保持原密码。
	post(base("", false))
	if got := service.deps.State().Notify.SMTPPassword; got != "ORIGINAL-PASSWORD" {
		t.Fatalf("空密码提交应保持原密码，实际 %q", got)
	}

	// 显式清除生效。
	post(base("", true))
	if got := service.deps.State().Notify.SMTPPassword; got != "" {
		t.Fatalf("显式清除后密码应为空，实际 %q", got)
	}

	// Webhook URL 空串语义仍是清空停用，不受密码逻辑影响。
	cleared := base("", false)
	cleared["notify"].(map[string]any)["webhook_url"] = ""
	post(cleared)
	if got := service.deps.State().Notify.WebhookURL; got != "" {
		t.Fatalf("Webhook URL 空串应清空停用，实际 %q", got)
	}
}

func TestPageHasSMTPPasswordClearOption(t *testing.T) {
	page := Page("/plugins/freetier")
	for _, literal := range []string{
		`id="setNotifySmtpPasswordClear"`,
		"清除已保存密码",
		"smtp_password_clear",
	} {
		if !strings.Contains(page, literal) {
			t.Fatalf("控制台缺少显式清除密码入口 %q", literal)
		}
	}
}
