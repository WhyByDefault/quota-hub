package admin

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"freetier2api-plugin/internal/core"
	"freetier2api-plugin/internal/state"
)

func TestSummaryCheckinsAndQuota(t *testing.T) {
	const secret = "fake-credential-for-summary-test"
	now := time.Date(2026, 12, 23, 1, 0, 0, 0, time.UTC)
	var current state.State
	raw := `{"quota_history":{
		"workbuddycn\u0000file": [
			{"observed_at":"2026-12-22T22:00:00Z","remaining":60},
			{"observed_at":"2026-12-21T22:00:00Z","remaining":100},
			{"observed_at":"2026-12-22T21:00:00Z","remaining":61},
			{"observed_at":"2026-12-23T00:00:00Z","remaining":"invalid"},
			{"observed_at":"2026-12-23T00:00:00Z"}, null
		],
		"traecn\u0000file":[{"observed_at":"2026-12-23T00:00:00Z","remaining":9}],
		"broken": "invalid"
	}}`
	if err := json.Unmarshal([]byte(raw), &current); err != nil {
		t.Fatal(err)
	}
	accounts := []accountSummary{
		{FileID: "file", Label: secret, VendorID: "workbuddycn", SupportsQuota: true, Status: "active",
			tokenExpiry: now.Add(-time.Hour).Unix(), Checkin: &state.CheckinRecord{LastDate: "2026-12-23"},
			CheckinHistory: []state.CheckinHistoryEntry{
				{RunAt: "2026-12-22T15:59:00Z", Status: "success"},
				{RunAt: "2026-12-22T16:00:00Z", Status: "success", Credit: 7},
				{RunAt: "2026-12-22T17:00:00Z", Status: "already"},
				{RunAt: "2026-12-22T18:00:00Z", Status: "error", Message: secret},
				{RunAt: "bad", Status: "error"},
			}},
		{FileID: "file", NativeLabel: secret, VendorID: "traecn", SupportsQuota: true, Disabled: true,
			Checkin: &state.CheckinRecord{LastDate: "2026-12-22"}},
		{FileID: "empty", VendorID: "workbuddyglobal", SupportsQuota: true},
	}
	got := aggregateSummary(accounts, current.QuotaHistory, []summaryAlias{}, "2026-12-23", now)
	if got.Checkins.Success != 1 || got.Checkins.Failed != 1 || got.Checkins.Skipped != 1 || len(got.Checkins.Latest) != 2 {
		t.Fatalf("签到汇总不符：%+v", got.Checkins)
	}
	for _, latest := range got.Checkins.Latest {
		if latest.VendorID == "workbuddycn" && (latest.Status != "error" || latest.Date != "2026-12-23" || latest.RunAt == nil) {
			t.Fatalf("最近一次签到不符：%+v", latest)
		}
	}
	for _, trend := range got.QuotaTrends {
		switch trend.VendorID {
		case "workbuddycn":
			if len(trend.Samples) != 2 || trend.Samples[0].Remaining != 100 || trend.Samples[1].Remaining != 60 {
				t.Fatalf("额度趋势不符：%+v", trend)
			}
		case "traecn":
			if len(trend.Samples) != 1 || trend.Samples[0].Remaining != 9 {
				t.Fatalf("额度串号：%+v", trend)
			}
		case "workbuddyglobal":
			if trend.Samples == nil || len(trend.Samples) != 0 {
				t.Fatalf("空趋势不符：%+v", trend)
			}
		}
	}
	if len(got.Accounts) != 3 || got.Accounts[0].AccountID == got.Accounts[1].AccountID {
		t.Fatalf("账号标识不唯一：%+v", got.Accounts)
	}
	for _, account := range got.Accounts {
		if account.VendorID == "workbuddycn" && (account.Quota == nil || account.Quota.Remaining != 60 || account.Health != "expired" || account.TokenExpiresAt == nil) {
			t.Fatalf("账号快照不符：%+v", account)
		}
	}
	body, err := json.Marshal(got)
	if err != nil || strings.Contains(string(body), secret) {
		t.Fatalf("汇总序列化或脱敏失败：%v", err)
	}
}

func TestSummaryAliasStatsAndPollingDoNotWriteState(t *testing.T) {
	deps := newStubDeps(t)
	dir := t.TempDir()
	deps.store.Configure(dir)
	t.Cleanup(deps.store.Flush)
	service := newServiceWithDeps(t, deps)
	secret := strings.Repeat("fake-bearer-token ", 200)
	service.RecordAliasExecution("ds-v4.1-flash", "workbuddyglobal", errors.New(secret))
	service.RecordAliasExecution("ds-v4.1-flash", "workbuddyglobal", core.NewPluginError("sensitive_code", secret, 429))
	service.RecordAliasExecution("ds-v4.1-flash", "workbuddycn", nil)
	service.RecordAliasExecution("ds-v4.1-flash", "traecn", nil)
	row := service.aliasStats.snapshot()[0]
	if row.Attempts != 4 || len(row.Vendors) != 3 {
		t.Fatalf("渠道汇总不符：%+v", row)
	}
	for _, vendor := range row.Vendors {
		if vendor.VendorID == "workbuddyglobal" {
			if vendor.Failed != 2 || vendor.Success != 0 || vendor.Share != 0.5 || vendor.LastErrorReason != "rate_limited" {
				t.Fatalf("失败汇总不符：%+v", vendor)
			}
		} else if vendor.Success != 1 || vendor.Failed != 0 || vendor.Share != 0.25 {
			t.Fatalf("成功汇总不符：%+v", vendor)
		}
	}
	var group sync.WaitGroup
	for range 8 {
		group.Go(func() {
			for range 50 {
				service.RecordAliasExecution("ds-v4.1-flash", "traecn", nil)
				if _, err := service.Handle([]byte(`{"method":"GET","path":"/plugins/freetier/summary"}`)); err != nil {
					t.Error(err)
				}
			}
		})
	}
	group.Wait()
	if got := service.aliasStats.snapshot()[0].Attempts; got != 404 {
		t.Fatalf("并发计数为 %d，期望 404", got)
	}
	deps.store.Flush()
	if _, err := os.Stat(filepath.Join(dir, "state.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("执行计数与汇总轮询产生了状态写盘：%v", err)
	}
}
