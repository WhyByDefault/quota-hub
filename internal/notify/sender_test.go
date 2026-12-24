package notify

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"freetier2api-plugin/internal/logger"
)

func TestWebhookSenderSendsTypedPayload(t *testing.T) {
	var got map[string]any
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.Method != http.MethodPost || !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
			t.Errorf("unexpected request: %s %s", r.Method, r.Header.Get("Content-Type"))
		}
		_ = json.NewDecoder(r.Body).Decode(&got)
		_, _ = w.Write([]byte(`{"code":0,"msg":"ok"}`))
	}))
	defer server.Close()

	cfg := Config{WebhookURL: server.URL + "/hook/token", WebhookType: TypeFeishu}.Normalize()
	sender := NewWebhookSender(cfg)
	if sender == nil {
		t.Fatal("已配置 Webhook 应构造发送器")
	}
	msg := Message{Kind: KindDailyReport, Title: "日报", Body: "成功 2", Timestamp: time.Now()}
	if err := sender.Send(context.Background(), msg); err != nil {
		t.Fatalf("Send: %v", err)
	}
	if hits.Load() != 1 {
		t.Fatalf("请求次数 = %d, want 1", hits.Load())
	}
	if got["msg_type"] != "text" {
		t.Fatalf("payload = %#v", got)
	}
}

func TestWebhookSenderTelegramChatID(t *testing.T) {
	var got map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&got)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer server.Close()
	cfg := Config{WebhookURL: server.URL + "/bot123:abc/sendMessage", WebhookType: TypeTelegram, TelegramChatID: "-1001"}.Normalize()
	if err := NewWebhookSender(cfg).Send(context.Background(), Message{Title: "t", Text: "t"}); err != nil {
		t.Fatalf("Send: %v", err)
	}
	if got["chat_id"] != "-1001" {
		t.Fatalf("chat_id = %#v", got["chat_id"])
	}
}

func TestWebhookSenderErrorsAndNoSecretLeak(t *testing.T) {
	t.Run("http status", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte("boom"))
		}))
		defer server.Close()
		cfg := Config{WebhookURL: server.URL + "/hook/SECRET-TOKEN", WebhookType: TypeGeneric}.Normalize()
		err := NewWebhookSender(cfg).Send(context.Background(), Message{Title: "t"})
		if err == nil || !strings.Contains(err.Error(), "500") {
			t.Fatalf("期望 HTTP 错误，实际 %v", err)
		}
		if strings.Contains(err.Error(), "SECRET-TOKEN") {
			t.Fatalf("错误信息泄露 token: %v", err)
		}
	})

	t.Run("business error", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(`{"code":19001,"msg":"token invalid"}`))
		}))
		defer server.Close()
		cfg := Config{WebhookURL: server.URL + "/hook/x", WebhookType: TypeFeishu}.Normalize()
		err := NewWebhookSender(cfg).Send(context.Background(), Message{Title: "t"})
		if err == nil || !strings.Contains(err.Error(), "19001") {
			t.Fatalf("200 响应里的业务失败应报错，实际 %v", err)
		}
		if strings.Contains(err.Error(), "token invalid") {
			t.Fatal("错误信息含 Webhook 响应原文")
		}
	})

	t.Run("generic ok false", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(`{"ok":false,"description":"denied"}`))
		}))
		defer server.Close()
		cfg := Config{WebhookURL: server.URL + "/hook/x", WebhookType: TypeGeneric}.Normalize()
		err := NewWebhookSender(cfg).Send(context.Background(), Message{Title: "t"})
		if err == nil || !strings.Contains(err.Error(), "ok=false") || strings.Contains(err.Error(), "denied") {
			t.Fatalf("ok=false 应报错，实际 %v", err)
		}
	})

	t.Run("wecom errcode", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(`{"errcode":93000,"errmsg":"invalid webhook url"}`))
		}))
		defer server.Close()
		cfg := Config{WebhookURL: server.URL + "/cgi-bin/webhook/send?key=SECRET", WebhookType: TypeWeCom}.Normalize()
		err := NewWebhookSender(cfg).Send(context.Background(), Message{Title: "t"})
		if err == nil || !strings.Contains(err.Error(), "93000") {
			t.Fatalf("企业微信 errcode!=0 应报错，实际 %v", err)
		}
		if strings.Contains(err.Error(), "SECRET") {
			t.Fatalf("错误信息泄露 key: %v", err)
		}
	})

	t.Run("wecom ok", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(`{"errcode":0,"errmsg":"ok"}`))
		}))
		defer server.Close()
		cfg := Config{WebhookURL: server.URL + "/cgi-bin/webhook/send?key=SECRET", WebhookType: TypeWeCom}.Normalize()
		if err := NewWebhookSender(cfg).Send(context.Background(), Message{Title: "t"}); err != nil {
			t.Fatalf("errcode=0 应视为成功: %v", err)
		}
	})
}

func TestDispatcherNoChannelsNoRequest(t *testing.T) {
	dispatcher := NewDispatcher(Config{})
	if dispatcher != nil {
		t.Fatal("未配置通道时不应构造 Dispatcher")
	}
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
	}))
	defer server.Close()
	// 只配置了开关但没填通道地址：不能产生任何外发请求。
	cfg := Config{DailyReport: true, Alerts: true}.Normalize()
	if NewDispatcher(cfg) != nil || cfg.Configured() {
		t.Fatal("无通道地址时不应视为已配置")
	}
	if hits.Load() != 0 {
		t.Fatal("不应产生外发请求")
	}
}

type flakyChannel struct {
	failures int
	calls    int
}

func (f *flakyChannel) Send(context.Context, Message) error {
	f.calls++
	if f.calls <= f.failures {
		return context.DeadlineExceeded
	}
	return nil
}

func TestDispatcherRetriesAndDegrades(t *testing.T) {
	// 失败一次后重试成功。
	flaky := &flakyChannel{failures: 1}
	dispatcher := &Dispatcher{webhook: flaky, attempts: 2, retryDelay: 0}
	if err := dispatcher.Send(context.Background(), Message{Title: "t"}); err != nil {
		t.Fatalf("重试应成功: %v", err)
	}
	if flaky.calls != 2 {
		t.Fatalf("calls = %d, want 2", flaky.calls)
	}

	// 一个通道全失败、另一个成功：整体成功（降级），且记录失败通道。
	failing := &flakyChannel{failures: 10}
	healthy := &flakyChannel{}
	dispatcher = &Dispatcher{webhook: failing, smtp: healthy, attempts: 2, retryDelay: 0}
	if err := dispatcher.Send(context.Background(), Message{Title: "t"}); err != nil {
		t.Fatalf("至少一个通道成功应返回 nil: %v", err)
	}
	if failing.calls != 2 || healthy.calls != 1 {
		t.Fatalf("calls failing=%d healthy=%d", failing.calls, healthy.calls)
	}

	// 全部失败返回错误。
	dispatcher = &Dispatcher{webhook: failing, attempts: 1, retryDelay: 0}
	if err := dispatcher.Send(context.Background(), Message{Title: "t"}); err == nil {
		t.Fatal("全部通道失败应返回错误")
	}
}

type leakingChannel struct{}

func (leakingChannel) Send(context.Context, Message) error {
	return fmt.Errorf("send failed for https://example.com/hook/SECRET-TOKEN password SECRET-PASSWORD")
}

func TestDispatcherScrubsLogsAndErrors(t *testing.T) {
	logger.SetLevel("debug")
	before, newest := logger.Snapshot(0, 1)
	dispatcher := &Dispatcher{
		webhook:  leakingChannel{},
		attempts: 1,
		secrets:  []string{"https://example.com/hook/SECRET-TOKEN", "SECRET-PASSWORD"},
	}
	err := dispatcher.Send(context.Background(), Message{Title: "t"})
	if err == nil {
		t.Fatal("全部通道失败应返回错误")
	}
	if strings.Contains(err.Error(), "SECRET-TOKEN") || strings.Contains(err.Error(), "SECRET-PASSWORD") {
		t.Fatalf("返回错误泄露敏感原文: %v", err)
	}
	entries, _ := logger.Snapshot(newest, 200)
	if len(entries) == 0 {
		t.Fatalf("未捕获到失败日志（before=%d）", len(before))
	}
	for _, entry := range entries {
		if strings.Contains(entry.Message, "SECRET-TOKEN") || strings.Contains(entry.Message, "SECRET-PASSWORD") {
			t.Fatalf("Dispatcher 日志泄露敏感原文: %s", entry.Message)
		}
	}
}
