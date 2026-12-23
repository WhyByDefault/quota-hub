package tasks

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"freetier2api-plugin/cpasdk/pluginapi"
	"freetier2api-plugin/internal/auth"
	"freetier2api-plugin/internal/core"
	"freetier2api-plugin/internal/hostbridge"
	"freetier2api-plugin/internal/notify"
	"freetier2api-plugin/internal/state"
)

// notifyServer 收集 Webhook POST 的请求体。
type notifyServer struct {
	server *httptest.Server
	mu     sync.Mutex
	bodies []string
	ch     chan string
	fail   atomic.Bool
}

func newNotifyServer(t *testing.T) *notifyServer {
	t.Helper()
	ns := &notifyServer{ch: make(chan string, 8)}
	ns.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		if ns.fail.Load() {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte("boom"))
			return
		}
		ns.mu.Lock()
		ns.bodies = append(ns.bodies, string(raw))
		ns.mu.Unlock()
		ns.ch <- string(raw)
		_, _ = w.Write([]byte(`{"code":0}`))
	}))
	t.Cleanup(ns.server.Close)
	return ns
}

func (n *notifyServer) wait(t *testing.T) string {
	t.Helper()
	select {
	case body := <-n.ch:
		return body
	case <-time.After(3 * time.Second):
		t.Fatal("等待通知发送超时")
		return ""
	}
}

func (n *notifyServer) count() int {
	n.mu.Lock()
	defer n.mu.Unlock()
	return len(n.bodies)
}

func webhookConfig(url string) notify.Config {
	return notify.Config{
		WebhookURL:      url,
		WebhookType:     notify.TypeGeneric,
		DailyReport:     true,
		Alerts:          true,
		DedupMinutes:    60,
		TokenExpiryDays: 3,
	}
}

func TestNotifyCheckinFailureAndDedup(t *testing.T) {
	ns := newNotifyServer(t)
	deps := newFakeDeps(time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC))
	deps.cfg.Notify = webhookConfig(ns.server.URL + "/hook")
	service := New(deps)

	vendor := &fakeCheckinVendor{id: "qoder", err: fmt.Errorf("upstream boom")}
	cred := &core.Credential{VendorID: "qoder", FileID: "u1", Label: "工作号"}
	service.Checkin(context.Background(), vendor, cred, CheckinTriggerSchedule)
	body := ns.wait(t)
	if !strings.Contains(body, "签到失败") || !strings.Contains(body, "工作号") || !strings.Contains(body, "upstream boom") {
		t.Fatalf("告警内容不符合预期: %s", body)
	}

	// 同一异常在去重窗口内再次发生：不再发送。
	service.Checkin(context.Background(), vendor, cred, CheckinTriggerSchedule)
	time.Sleep(50 * time.Millisecond)
	if count := ns.count(); count != 1 {
		t.Fatalf("去重窗口内重复告警：请求数 = %d, want 1", count)
	}
}

func TestNotifyNoCheckinActivityAlert(t *testing.T) {
	ns := newNotifyServer(t)
	deps := newFakeDeps(time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC))
	deps.cfg.Notify = webhookConfig(ns.server.URL + "/hook")
	service := New(deps)

	vendor := &fakeCheckinVendor{id: "trae", result: &core.CheckinResult{NotRecorded: true, Message: "未找到每日签到活动"}}
	cred := &core.Credential{VendorID: "trae", FileID: "u2", Label: "Trae 账号"}
	if _, errRun := service.Checkin(context.Background(), vendor, cred, CheckinTriggerSchedule); errRun != nil {
		t.Fatalf("Checkin: %v", errRun)
	}
	body := ns.wait(t)
	if !strings.Contains(body, "无可用签到活动") || !strings.Contains(body, "未找到每日签到活动") {
		t.Fatalf("无活动告警内容不符合预期: %s", body)
	}
}

func TestNotifyRateLimitAlert(t *testing.T) {
	ns := newNotifyServer(t)
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	deps := newFakeDeps(now)
	deps.cfg.Notify = webhookConfig(ns.server.URL + "/hook")
	service := &Service{deps: deps}

	service.markRateLimited("acct-1", []autoAllResult{{Status: "error", Message: "Too Many Requests"}})
	body := ns.wait(t)
	if !strings.Contains(body, "429") || !strings.Contains(body, "acct-1") {
		t.Fatalf("429 告警内容不符合预期: %s", body)
	}
}

func TestNotifyTokenExpiryAlert(t *testing.T) {
	ns := newNotifyServer(t)
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	deps := newFakeDeps(now)
	deps.cfg.Notify = webhookConfig(ns.server.URL + "/hook")
	service := &Service{deps: deps}

	cred := &core.Credential{VendorID: "workbuddy", FileID: "u3", Label: "WB", ExpiresAt: now.Add(24 * time.Hour).Unix()}
	service.checkTokenExpiry(&accountContext{vendor: &fakeCheckinVendor{id: "workbuddy"}, credential: cred})
	body := ns.wait(t)
	if !strings.Contains(body, "Token 即将过期") || !strings.Contains(body, "WB") {
		t.Fatalf("Token 过期告警内容不符合预期: %s", body)
	}

	// 过期时间远在窗口之外：不告警。
	far := &core.Credential{VendorID: "workbuddy", FileID: "u4", Label: "WB2", ExpiresAt: now.Add(30 * 24 * time.Hour).Unix()}
	service.checkTokenExpiry(&accountContext{vendor: &fakeCheckinVendor{id: "workbuddy"}, credential: far})
	time.Sleep(50 * time.Millisecond)
	if count := ns.count(); count != 1 {
		t.Fatalf("未到期账号不应告警：请求数 = %d, want 1", count)
	}

	// 同一天内过了一小时（超过 dedup_minutes=60）也不重复提醒。
	deps.now = now.Add(2 * time.Hour)
	service.checkTokenExpiry(&accountContext{vendor: &fakeCheckinVendor{id: "workbuddy"}, credential: cred})
	time.Sleep(50 * time.Millisecond)
	if count := ns.count(); count != 1 {
		t.Fatalf("Token 过期告警同一天内不应重复：请求数 = %d, want 1", count)
	}

	// 次日在预警窗口内仍会再提醒一次（按天粒度，不因旧键永久沉默）。
	deps.now = now.Add(24 * time.Hour)
	cred.ExpiresAt = deps.now.Add(24 * time.Hour).Unix()
	service.checkTokenExpiry(&accountContext{vendor: &fakeCheckinVendor{id: "workbuddy"}, credential: cred})
	body = ns.wait(t)
	if !strings.Contains(body, "Token 即将过期") {
		t.Fatalf("次日应在窗口内再次提醒: %s", body)
	}
}

// waitNotifyKeyReleased 等待去重键被回滚删除。
func waitNotifyKeyReleased(t *testing.T, deps *fakeDeps, key string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if _, ok := deps.State().NotifySent[key]; !ok {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("发送失败后去重键 %q 未被回滚", key)
}

func TestNotifyAlertFailureRollsBackDedupKey(t *testing.T) {
	ns := newNotifyServer(t)
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	deps := newFakeDeps(now)
	deps.cfg.Notify = webhookConfig(ns.server.URL + "/hook")
	service := New(deps)

	vendor := &fakeCheckinVendor{id: "qoder", err: fmt.Errorf("upstream boom")}
	cred := &core.Credential{VendorID: "qoder", FileID: "u1", Label: "工作号"}
	key := "checkin_failure:qoder:u1"
	ns.fail.Store(true)

	service.Checkin(context.Background(), vendor, cred, CheckinTriggerSchedule)
	if _, ok := deps.State().NotifySent[key]; !ok {
		t.Fatalf("告警应先原子占用去重键 %q 防并发重复", key)
	}
	waitNotifyKeyReleased(t, deps, key)

	// 通道恢复后，同一去重窗口内重试仍能送达。
	ns.fail.Store(false)
	service.Checkin(context.Background(), vendor, cred, CheckinTriggerSchedule)
	body := ns.wait(t)
	if !strings.Contains(body, "签到失败") {
		t.Fatalf("回滚后重发内容异常: %s", body)
	}
}

func TestDailyReportFailureAllowsResendSameDay(t *testing.T) {
	ns := newNotifyServer(t)
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	deps := newFakeDeps(now)
	deps.cfg.Notify = webhookConfig(ns.server.URL + "/hook")
	service := New(deps)
	key := "daily_report:" + service.todayString()
	outcomes := []checkinOutcome{
		{Label: "正常号", Vendor: "qoder", UID: "u-ok", Status: checkinStatusSuccess, Credit: 10},
	}

	ns.fail.Store(true)
	service.sendDailyReport(context.Background(), outcomes)
	if _, ok := deps.State().NotifySent[key]; !ok {
		t.Fatalf("日报应先占用当天去重键 %q", key)
	}
	waitNotifyKeyReleased(t, deps, key)

	ns.fail.Store(false)
	service.sendDailyReport(context.Background(), outcomes)
	body := ns.wait(t)
	if !strings.Contains(body, "签到日报") {
		t.Fatalf("失败回滚后当天应可重发日报: %s", body)
	}
	if _, ok := deps.State().NotifySent[key]; !ok {
		t.Fatal("重发成功后应保留下当天去重键，避免再次重复发送")
	}
}

func TestNotifyClaimIsConcurrentSafe(t *testing.T) {
	ns := newNotifyServer(t)
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	deps := newFakeDeps(now)
	deps.cfg.Notify = webhookConfig(ns.server.URL + "/hook")
	service := New(deps)

	const callers = 8
	var wg sync.WaitGroup
	var claimed atomic.Int32
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if service.claimNotify("daily_report:concurrent", 0) != "" {
				claimed.Add(1)
			}
		}()
	}
	wg.Wait()
	if got := claimed.Load(); got != 1 {
		t.Fatalf("并发占用同一去重键成功数 = %d, want 1", got)
	}
}

func TestNoNotifyConfigMakesNoExternalRequest(t *testing.T) {
	ns := newNotifyServer(t)
	// 只打开开关但不填通道地址：绝不允许外发任何请求。
	deps := newFakeDeps(time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC))
	deps.cfg.Notify = notify.Config{DailyReport: true, Alerts: true}
	service := New(deps)

	vendor := &fakeCheckinVendor{id: "qoder", err: fmt.Errorf("boom")}
	cred := &core.Credential{VendorID: "qoder", FileID: "u1"}
	service.Checkin(context.Background(), vendor, cred, CheckinTriggerSchedule)
	service.markRateLimited("acct-1", []autoAllResult{{Status: "error", Message: "Too Many Requests"}})
	time.Sleep(50 * time.Millisecond)
	if ns.count() != 0 {
		t.Fatal("未配置通知通道时不应产生外发请求")
	}
}

func TestDailyReportIncludesHistory(t *testing.T) {
	ns := newNotifyServer(t)
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	deps := newFakeDeps(now)
	deps.cfg.Notify = webhookConfig(ns.server.URL + "/hook")
	deps.cfg.Notify.IncludeHistory = true
	service := New(deps)

	historyKey := "qoder\x00u-hist"
	deps.state.CheckinHistory[historyKey] = []state.CheckinHistoryEntry{
		{RunAt: now.Format(time.RFC3339), Trigger: "schedule", Status: checkinStatusAlready, Message: "今日已签到"},
		{RunAt: now.Format(time.RFC3339), Trigger: "schedule", Status: checkinStatusSuccess, Message: "签到成功", Credit: 10},
	}
	service.sendDailyReport(context.Background(), []checkinOutcome{
		{Label: "历史号", Vendor: "qoder", UID: "u-hist", Status: checkinStatusAlready},
	})
	body := ns.wait(t)
	if !strings.Contains(body, "今日记录 2 次") || !strings.Contains(body, "已签 1") {
		t.Fatalf("日报未附带签到历史摘要: %s", body)
	}
}

// quotaCheckinVendor 同时提供签到与额度查询能力。
type quotaCheckinVendor struct {
	fakeCheckinVendor
	quota *pluginapi.QuotaFetchResponse
}

func (v *quotaCheckinVendor) Quota(context.Context, *core.Credential) (*pluginapi.QuotaFetchResponse, error) {
	return v.quota, nil
}

func TestDailyReportSendsSummaryAndQuota(t *testing.T) {
	ns := newNotifyServer(t)
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	deps := newFakeDeps(now)
	deps.cfg.Notify = webhookConfig(ns.server.URL + "/hook")
	service := New(deps)

	okVendor := &quotaCheckinVendor{
		fakeCheckinVendor: fakeCheckinVendor{id: "qoder", result: &core.CheckinResult{Credit: 120, Message: "签到成功"}},
		quota: &pluginapi.QuotaFetchResponse{Summary: []pluginapi.QuotaMetric{
			{Key: "remaining_quota", Label: "剩余额度", Value: 980, Unit: "points"},
		}},
	}
	badVendor := &fakeCheckinVendor{id: "trae", err: fmt.Errorf("上游 500")}
	okAccount := &accountContext{vendor: okVendor, credential: &core.Credential{VendorID: "qoder", FileID: "u-ok", Label: "正常号"}}
	badAccount := &accountContext{vendor: badVendor, credential: &core.Credential{VendorID: "trae", FileID: "u-bad", Label: "失败号"}}

	service.sendDailyReport(context.Background(), []checkinOutcome{
		{Label: "正常号", Vendor: "qoder", UID: "u-ok", Status: checkinStatusSuccess, Credit: 120, account: okAccount},
		{Label: "失败号", Vendor: "trae", UID: "u-bad", Status: checkinStatusError, Message: "上游 500", account: badAccount},
	})
	body := ns.wait(t)
	for _, want := range []string{"签到日报", "成功 1", "失败 1", "正常号", "+120 积分", "剩余额度 980", "上游 500"} {
		if !strings.Contains(body, want) {
			t.Errorf("日报缺少 %q: %s", want, body)
		}
	}

	// 同一天重复调用不重复发送。
	service.sendDailyReport(context.Background(), []checkinOutcome{
		{Label: "正常号", Vendor: "qoder", UID: "u-ok", Status: checkinStatusSuccess},
	})
	time.Sleep(50 * time.Millisecond)
	if count := ns.count(); count != 1 {
		t.Fatalf("同一天日报应去重：请求数 = %d, want 1", count)
	}
}

func TestRunCheckinAllSendsReport(t *testing.T) {
	ns := newNotifyServer(t)
	reg := core.NewRegistry()
	vendor := &fakeCheckinVendor{id: "qoder", result: &core.CheckinResult{Credit: 50, Message: "签到成功"}}
	reg.Register(vendor)
	cred := &core.Credential{VendorID: "qoder", FileID: "u1", Label: "账号一"}

	hostbridge.Configure(func(_ string, method string, payload any) (json.RawMessage, error) {
		switch method {
		case "host.auth.list":
			return json.Marshal([]map[string]any{
				{"id": "u1", "name": "u1.json", "auth_index": "u1.json", "provider": "freetier"},
			})
		case "host.auth.get":
			return json.Marshal(map[string]any{
				"auth_index": "u1.json",
				"name":       "u1.json",
				"json":       []byte(`{"token":"t"}`),
			})
		}
		return nil, fmt.Errorf("unexpected method: %s", method)
	})
	t.Cleanup(func() { hostbridge.Configure(nil) })

	pool := auth.NewPool(reg, func(_ context.Context, _ string, _ []byte, _ string, _ map[string]string) (*core.Credential, core.Vendor, error) {
		return cred, vendor, nil
	})
	deps := newFakeDeps(time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC))
	deps.pool = pool
	deps.registry = reg
	deps.cfg.AutoCheckin = true
	deps.cfg.AutoTasks = false
	deps.cfg.Notify = webhookConfig(ns.server.URL + "/hook")
	service := New(deps)

	service.runCheckinAll(context.Background())
	body := ns.wait(t)
	if !strings.Contains(body, "签到日报") || !strings.Contains(body, "成功 1") || !strings.Contains(body, "账号一") {
		t.Fatalf("签到结束后未收到预期日报: %s", body)
	}
}
