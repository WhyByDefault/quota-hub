package state

import (
	"testing"
	"time"
)

func TestQuotaHistoryRollsByUTCDay(t *testing.T) {
	store := NewStore()
	store.Configure(t.TempDir())
	epoch := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	store.Mutate(func(current *State) {
		for day := 35; day >= 0; day-- {
			current.RecordQuota("vendor", "file", QuotaSample{ObservedAt: epoch.AddDate(0, 0, day), Remaining: int64(day)})
		}
		current.RecordQuota("vendor", "file", QuotaSample{ObservedAt: epoch.AddDate(0, 0, 35).Add(time.Hour), Remaining: 99})
		current.RecordQuota("vendor", "file", QuotaSample{ObservedAt: epoch.AddDate(0, 0, 35), Remaining: 42})
	})
	store.Flush()
	if _, err := store.Load(); err != nil {
		t.Fatal(err)
	}
	key := CheckinHistoryKey("vendor", "file")
	samples := store.Snapshot().QuotaHistory[key]
	if len(samples) != 30 || samples[0].Remaining != 6 || samples[29].Remaining != 99 {
		t.Fatalf("滚动历史不符：%+v", samples)
	}
	samples[29].Remaining = 0
	if store.Snapshot().QuotaHistory[key][29].Remaining != 99 {
		t.Fatal("历史快照修改了原始状态")
	}
}
