package notify

import (
	"strings"
	"testing"
	"time"
)

func TestConfigDefaultsAndResolveType(t *testing.T) {
	cfg := Config{}.Normalize()
	if cfg.WebhookType != TypeAuto || cfg.SMTPPort != 587 || cfg.SMTPTLS != TLSStartTLS {
		t.Fatalf("unexpected defaults: %+v", cfg)
	}
	if cfg.DedupMinutes != DefaultDedupMinutes || cfg.TokenExpiryDays != DefaultTokenExpiryDays {
		t.Fatalf("unexpected window defaults: %+v", cfg)
	}
	if cfg.Configured() {
		t.Fatal("空配置不应视为已配置通道")
	}
	cases := map[string]string{
		"https://open.feishu.cn/open-apis/bot/v2/hook/abc":         TypeFeishu,
		"https://open.larksuite.com/open-apis/bot/v2/hook/abc":     TypeFeishu,
		"https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=abc": TypeWeCom,
		"https://api.telegram.org/bot123:abc/sendMessage":          TypeTelegram,
		"https://example.com/hooks/abc":                            TypeGeneric,
	}
	for raw, want := range cases {
		got := Config{WebhookURL: raw}.Normalize().ResolveWebhookType()
		if got != want {
			t.Errorf("ResolveWebhookType(%q) = %q, want %q", raw, got, want)
		}
	}
	explicit := Config{WebhookURL: "https://example.com/x", WebhookType: TypeFeishu}.Normalize()
	if explicit.ResolveWebhookType() != TypeFeishu {
		t.Fatal("显式 webhook 类型应优先于自动识别")
	}
}

func TestConfigValidate(t *testing.T) {
	if err := (Config{}).Validate(); err != nil {
		t.Fatalf("空配置应合法: %v", err)
	}
	bad := []Config{
		{WebhookURL: "not-a-url"},
		{WebhookURL: "ftp://example.com/x"},
		{WebhookURL: "https://example.com/x", WebhookType: "slack"},
		{WebhookURL: "https://api.telegram.org/bot1:x/sendMessage"}, // 缺 chat_id
		{SMTPHost: "smtp.example.com"},                              // 缺收件人
		{SMTPHost: "smtp.example.com", SMTPTo: "not-an-email", SMTPFrom: "a@b.com"},
		{SMTPHost: "smtp.example.com", SMTPTo: "a@b.com"}, // 缺发件人
		{SMTPHost: "smtp.example.com", SMTPTo: "a@b.com", SMTPFrom: "a@b.com", SMTPTLS: "tls"},
		{SMTPHost: "smtp.example.com", SMTPTo: "a@b.com", SMTPFrom: "a@b.com", SMTPPort: 70000},
		{SMTPHost: "smtp.example.com", SMTPTo: "a@b.com", SMTPFrom: "a@b.com", SMTPUsername: "bot@example.com", SMTPPassword: "pw", SMTPTLS: TLSNone},
		{DedupMinutes: -1},
		{TokenExpiryDays: -1},
	}
	for index, cfg := range bad {
		if err := cfg.Validate(); err == nil {
			t.Errorf("case %d 应校验失败: %+v", index, cfg)
		}
	}
	good := []Config{
		{WebhookURL: "https://open.feishu.cn/open-apis/bot/v2/hook/token"},
		{WebhookURL: "https://api.telegram.org/bot1:x/sendMessage", TelegramChatID: "123"},
		{SMTPHost: "smtp.example.com", SMTPPort: 465, SMTPTLS: TLSImplicit, SMTPTo: "a@b.com, c@d.com", SMTPFrom: "Bot <bot@example.com>"},
	}
	for index, cfg := range good {
		if err := cfg.Validate(); err != nil {
			t.Errorf("case %d 应校验通过: %v", index, err)
		}
	}
}

func TestParseRecipients(t *testing.T) {
	got, err := ParseRecipients("Alice <a@example.com>; b@example.com")
	if err != nil {
		t.Fatalf("ParseRecipients: %v", err)
	}
	if len(got) != 2 || got[0] != "a@example.com" || got[1] != "b@example.com" {
		t.Fatalf("unexpected recipients: %#v", got)
	}
	if _, err := ParseRecipients("  ,  "); err == nil {
		t.Fatal("空收件人应报错")
	}
	if _, err := ParseRecipients("bad"); err == nil {
		t.Fatal("非法邮箱应报错")
	}
}

func TestWebhookPayloadShapes(t *testing.T) {
	msg := Message{Kind: KindAlert, Title: "标题", Body: "正文", Timestamp: time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)}
	feishu := webhookPayload(TypeFeishu, msg)
	if feishu["msg_type"] != "text" {
		t.Fatalf("feishu payload = %#v", feishu)
	}
	content, _ := feishu["content"].(map[string]any)
	if content["text"] != "标题\n正文" {
		t.Fatalf("feishu text = %#v", content)
	}
	wecom := webhookPayload(TypeWeCom, msg)
	if wecom["msgtype"] != "text" {
		t.Fatalf("wecom payload = %#v", wecom)
	}
	telegram := webhookPayload(TypeTelegram, msg.withTelegramChatID("42"))
	if telegram["chat_id"] != "42" || telegram["text"] != "标题\n正文" {
		t.Fatalf("telegram payload = %#v", telegram)
	}
	generic := webhookPayload(TypeGeneric, msg)
	if generic["title"] != "标题" || generic["text"] != "标题\n正文" {
		t.Fatalf("generic payload = %#v", generic)
	}
}

func TestMessageTruncateAndScrub(t *testing.T) {
	if got := Truncate("abcdef", 3); !strings.HasPrefix(got, "abc") {
		t.Fatalf("Truncate = %q", got)
	}
	url := "https://open.feishu.cn/open-apis/bot/v2/hook/SECRET-TOKEN-VALUE"
	masked := MaskURL(url)
	if strings.Contains(masked, "SECRET-TOKEN-VALUE") {
		t.Fatalf("MaskURL 未遮蔽 token: %s", masked)
	}
	if !strings.Contains(masked, "/hook/") {
		t.Fatalf("MaskURL 应保留端点结构: %s", masked)
	}
	if got := MaskURL("https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=KEY123"); strings.Contains(got, "KEY123") {
		t.Fatalf("MaskURL 未遮蔽查询串: %s", got)
	}
	if got := MaskURL("https://api.telegram.org/bot123456:SECRET/sendMessage"); strings.Contains(got, "SECRET") {
		t.Fatalf("MaskURL 未遮蔽 telegram bot token: %s", got)
	}
	if got := Scrub("failed url "+url+" password hunter2", url, "hunter2"); strings.Contains(got, "SECRET-TOKEN-VALUE") || strings.Contains(got, "hunter2") {
		t.Fatalf("Scrub 泄露敏感原文: %s", got)
	}
	if MaskSecret("short") != "******" || MaskPassword("pw") != "******" || MaskPassword("") != "" {
		t.Fatal("MaskSecret / MaskPassword 行为异常")
	}
}
