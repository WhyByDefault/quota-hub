package app

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"freetier2api-plugin/cpasdk/pluginabi"
	"freetier2api-plugin/cpasdk/pluginapi"
	"freetier2api-plugin/internal/core"
	"freetier2api-plugin/internal/hostbridge"
	"freetier2api-plugin/internal/state"
)

func awaitHealthEvents(t *testing.T, channel <-chan string, want int) []string {
	t.Helper()
	deadline := time.After(5 * time.Second)
	received := make([]string, 0, want)
	for len(received) < want {
		select {
		case message := <-channel:
			received = append(received, message)
		case <-deadline:
			t.Fatalf("收到 %d 条通知，预期 %d 条", len(received), want)
		}
	}
	return received
}

func healthTestSMTP(t *testing.T, fail bool) (int, <-chan string) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	messages := make(chan string, 32)
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
			serveHealthSMTP(conn, fail, messages)
		}
	}()
	return listener.Addr().(*net.TCPAddr).Port, messages
}

func serveHealthSMTP(conn net.Conn, fail bool, messages chan<- string) {
	client := textproto.NewConn(conn)
	defer client.Close()
	_ = client.PrintfLine("220 local fixture")
	for {
		line, err := client.ReadLine()
		if err != nil {
			return
		}
		switch {
		case line == "DATA":
			_ = client.PrintfLine("354 data follows")
			raw, err := client.ReadDotBytes()
			if err != nil {
				return
			}
			messages <- string(raw)
			if fail {
				_ = client.PrintfLine("550 fixture rejected mail")
				return
			}
			_ = client.PrintfLine("250 received")
		case line == "QUIT":
			_ = client.PrintfLine("221 bye")
			return
		default:
			_ = client.PrintfLine("250 OK")
		}
	}
}

func TestHealthHardFaultNotifiesWebhookAndSMTPOncePerOutage(t *testing.T) {
	for _, tc := range []struct {
		label    string
		failSMTP bool
	}{{"smtp_fallback", false}, {"all_channels_fail", true}} {
		t.Run(tc.label, func(t *testing.T) {
			a, now := healthTestApp(t)
			webhooks := make(chan string, 32)
			webhook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				raw, _ := io.ReadAll(r.Body)
				webhooks <- string(raw)
				w.WriteHeader(http.StatusInternalServerError)
			}))
			t.Cleanup(webhook.Close)
			port, emails := healthTestSMTP(t, tc.failSMTP)
			cfg := a.Config()
			cfg.NotifyWebhookURL = webhook.URL
			cfg.NotifySMTPHost, cfg.NotifySMTPPort, cfg.NotifySMTPTLS = "127.0.0.1", port, "none"
			cfg.NotifySMTPFrom, cfg.NotifySMTPTo = "sender@example.test", "recipient@example.test"
			a.storeConfig(cfg)

			target := healthTargetFor("traecn", "private-filename", "", "fixture")
			upstream := &core.Failure{Kind: core.FailureKindCredential, Status: 401, Code: "private-upstream-code", Msg: "Bearer private-upstream-text"}
			var attempts []healthAttempt
			for range 10 {
				attempt, err := a.beginHealthAttempt(target)
				if err != nil {
					t.Fatal(err)
				}
				attempts = append(attempts, attempt)
			}
			d, failure := core.DiagnoseExecutionError(upstream)
			for _, attempt := range attempts {
				a.finishHealthAttempt(attempt, d, failure, false)
			}
			for _, body := range awaitHealthEvents(t, webhooks, 2) {
				if !strings.Contains(body, target.account) || !strings.Contains(body, "reauthenticate") ||
					strings.Contains(body, "private-") {
					t.Fatal("健康通知缺少派生账号 ID、原因，或含敏感字段")
				}
			}
			emailCount := 1
			if tc.failSMTP {
				emailCount = 2
			}
			awaitHealthEvents(t, emails, emailCount)

			*now = now.Add(48 * time.Hour)
			if _, err := a.beginHealthAttempt(target); err == nil {
				t.Fatal("硬故障在通知时间窗后重新开放")
			}
			select {
			case <-webhooks:
				t.Fatal("同次硬故障重复发送 Webhook")
			case <-emails:
				t.Fatal("同次硬故障重复发送 SMTP")
			case <-time.After(250 * time.Millisecond):
			}
			a.health.mu.Lock()
			a.clearHealthLocked(target.account)
			a.health.mu.Unlock()
			recordHealthFailure(t, a, target, upstream)
			awaitHealthEvents(t, webhooks, 2)
			awaitHealthEvents(t, emails, emailCount)
		})
	}
}

func TestHealthAliasOutageUsesFullPublishedPoolAndDeduplicates(t *testing.T) {
	a, _ := healthTestApp(t)
	vendor := &healthTestVendor{}
	if err := a.registry.Register(vendor); err != nil {
		t.Fatal(err)
	}
	a.MutateState(func(current *state.State) {
		current.ModelAliases["autoclawcn:fixture-one"] = "pool"
	})
	a.models.LoadCachedState([]core.CachedModel{{VendorID: vendor.ID(), ID: "fixture-one"}})
	a.models.RefreshFromState()
	authEntries := []core.HostAuth{
		{ID: "autoclawcn-test-a", AuthIndex: "index-a", Name: "autoclawcn-test-a.json", Provider: providerKey, Status: "active"},
		{ID: "autoclawcn-test-b", AuthIndex: "index-b", Name: "autoclawcn-test-b.json", Provider: providerKey, Status: "active"},
	}
	published := pluginapi.HostAuthModelsResponse{}
	for _, entry := range authEntries {
		published.Credentials = append(published.Credentials, pluginapi.HostAuthModels{
			ID: entry.ID, AuthIndex: entry.AuthIndex, Provider: entry.Provider, Models: []string{"pool"},
		})
	}
	hostbridge.Configure(func(_, method string, _ any) (json.RawMessage, error) {
		switch method {
		case pluginabi.MethodHostAuthList:
			return json.Marshal(authEntries)
		case pluginabi.MethodHostAuthGet:
			return json.Marshal(pluginapi.HostAuthGetResponse{JSON: []byte(`{"vendor":"autoclawcn","token":"private-token"}`)})
		case pluginabi.MethodHostAuthModels:
			return json.Marshal(published)
		default:
			return nil, errors.New("unexpected callback")
		}
	})
	t.Cleanup(func() { hostbridge.Configure(nil) })
	first := healthTargetFor(vendor.ID(), authEntries[0].ID, "", "fixture-one")
	second := healthTargetFor(vendor.ID(), authEntries[1].ID, "", "fixture-one")
	failure := &core.Failure{Kind: core.FailureKindCredential, Status: 401}
	recordHealthFailure(t, a, first, failure)
	a.observeAliasHealth(context.Background())
	if len(a.SnapshotState().HealthAliasOutages) != 0 {
		t.Fatal("混池仍有健康备选时触发了告警")
	}
	recordHealthFailure(t, a, second, failure)

	messages := make(chan string, 16)
	var calls atomic.Int32
	webhook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		calls.Add(1)
		messages <- string(raw)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(webhook.Close)
	cfg := a.Config()
	cfg.NotifyWebhookURL = webhook.URL
	a.storeConfig(cfg)
	for range 3 {
		a.observeAliasHealth(context.Background())
	}
	if body := awaitHealthEvents(t, messages, 1)[0]; !strings.Contains(body, "alias_unavailable") ||
		!strings.Contains(body, healthDigest("pool")) || strings.Contains(body, "private-token") {
		t.Fatal("别名告警内容错误")
	}
	view, err := (adminDeps{app: a}).HealthSnapshot(context.Background())
	if err != nil || len(view.Aliases) != 1 {
		t.Fatalf("别名健康接口：%+v，%v", view.Aliases, err)
	}
	if alias := view.Aliases[0]; alias.Channels != 2 || alias.AvailableChannels != 0 {
		t.Fatalf("别名容量：%+v", alias)
	}
	a.health.mu.Lock()
	a.clearHealthLocked(second.account)
	a.health.mu.Unlock()
	a.observeAliasHealth(context.Background())
	if len(a.SnapshotState().HealthAliasOutages) != 0 || calls.Load() != 1 {
		t.Fatal("恢复后未清理状态，或者重复发送了别名告警")
	}
}

func TestHealthRecoveryNotifiesOnce(t *testing.T) {
	a, _ := healthTestApp(t)
	events := make(chan string, 8)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { raw, _ := io.ReadAll(r.Body); events <- string(raw) }))
	defer server.Close()
	a.MutateState(func(current *state.State) {
		current.HealthRecovery = true
		current.Notify = &state.NotifySettings{Alerts: true, WebhookURL: server.URL}
	})
	target := healthTargetFor("traecn", "fixture", "", "")
	recordHealthFailure(t, a, target, &core.Failure{Kind: core.FailureKindRateLimit})
	a.health.mu.Lock()
	a.clearHealthLocked(target.account)
	a.clearHealthLocked(target.account)
	a.health.mu.Unlock()
	if !strings.Contains(awaitHealthEvents(t, events, 1)[0], "recovered") {
		t.Fatal("缺少恢复通知")
	}
	select {
	case <-events:
		t.Fatal("重复恢复通知")
	case <-time.After(250 * time.Millisecond):
	}
}
