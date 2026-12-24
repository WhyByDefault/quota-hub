package state

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func auditEvent(i int) FreePoolChange {
	return FreePoolChange{
		FreePoolRate: FreePoolRate{VendorID: "vendor", ModelID: fmt.Sprintf("model-%04d", i), Rate: "0.5"},
		Reason:       "rate_nonzero",
	}
}

// 追加超过保留上限时保留最新的一批，最旧的事件先被裁掉。
func TestAppendFreePoolAuditKeepsNewestWithinRetention(t *testing.T) {
	total := FreePoolAuditRetention + 120
	var s State
	for i := range total {
		s.AppendFreePoolAudit([]FreePoolChange{auditEvent(i)})
	}
	if len(s.FreePoolAudit) != FreePoolAuditRetention {
		t.Fatalf("审计条数 = %d，预期 %d", len(s.FreePoolAudit), FreePoolAuditRetention)
	}
	if got := s.FreePoolAudit[0].ModelID; got != fmt.Sprintf("model-%04d", total-FreePoolAuditRetention) {
		t.Fatalf("最旧保留事件 = %s，预期 %d 号", got, total-FreePoolAuditRetention)
	}
	if got := s.FreePoolAudit[len(s.FreePoolAudit)-1].ModelID; got != fmt.Sprintf("model-%04d", total-1) {
		t.Fatalf("最新事件 = %s，预期 %d 号", got, total-1)
	}
	// 未超限时不得丢事件，顺序也要保持。
	var small State
	small.AppendFreePoolAudit([]FreePoolChange{auditEvent(1), auditEvent(2)})
	small.AppendFreePoolAudit([]FreePoolChange{auditEvent(3)})
	if len(small.FreePoolAudit) != 3 || small.FreePoolAudit[0].ModelID != "model-0001" ||
		small.FreePoolAudit[2].ModelID != "model-0003" {
		t.Fatalf("未超限时被改动：%+v", small.FreePoolAudit)
	}
}

// 单批事件本身就超过上限时只保留这批的最新一段。
func TestAppendFreePoolAuditLargeBatch(t *testing.T) {
	total := FreePoolAuditRetention + 37
	events := make([]FreePoolChange, 0, total)
	for i := range total {
		events = append(events, auditEvent(i))
	}
	var s State
	s.AppendFreePoolAudit(events)
	if len(s.FreePoolAudit) != FreePoolAuditRetention ||
		s.FreePoolAudit[0].ModelID != fmt.Sprintf("model-%04d", total-FreePoolAuditRetention) ||
		s.FreePoolAudit[FreePoolAuditRetention-1].ModelID != fmt.Sprintf("model-%04d", total-1) {
		t.Fatalf("大批量裁剪错误：%d 条，首条 %s", len(s.FreePoolAudit), s.FreePoolAudit[0].ModelID)
	}
}

// 旧的 state.json 可能已经膨胀：加载时裁剪到上限，并在下一次落盘时写回。
func TestLoadTrimsOversizedFreePoolAudit(t *testing.T) {
	dir := t.TempDir()
	total := FreePoolAuditRetention + 64
	oversized := State{Version: Version}
	for i := range total {
		oversized.FreePoolAudit = append(oversized.FreePoolAudit, auditEvent(i))
	}
	raw, errMarshal := json.Marshal(&oversized)
	if errMarshal != nil {
		t.Fatal(errMarshal)
	}
	if errWrite := os.WriteFile(filepath.Join(dir, "state.json"), raw, 0o600); errWrite != nil {
		t.Fatal(errWrite)
	}

	store := NewStore()
	store.Configure(dir)
	loaded, errLoad := store.Load()
	if errLoad != nil {
		t.Fatal(errLoad)
	}
	if len(loaded.FreePoolAudit) != FreePoolAuditRetention ||
		loaded.FreePoolAudit[0].ModelID != fmt.Sprintf("model-%04d", total-FreePoolAuditRetention) {
		t.Fatalf("加载未裁剪：%d 条", len(loaded.FreePoolAudit))
	}
	// API 只返回最近 N 条，且最新优先由调用方反转。
	_, recent := store.FreePoolSnapshot(100)
	if len(recent) != 100 || recent[99].ModelID != fmt.Sprintf("model-%04d", total-1) {
		t.Fatalf("最近 100 条错误：%d 条，末条 %s", len(recent), recent[len(recent)-1].ModelID)
	}

	store.Flush()
	restarted := NewStore()
	restarted.Configure(dir)
	again, errAgain := restarted.Load()
	if errAgain != nil {
		t.Fatal(errAgain)
	}
	if len(again.FreePoolAudit) != FreePoolAuditRetention ||
		again.FreePoolAudit[FreePoolAuditRetention-1].ModelID != fmt.Sprintf("model-%04d", total-1) {
		t.Fatalf("重启后未保持裁剪结果：%d 条", len(again.FreePoolAudit))
	}
}

// 未超限的旧状态必须原样保留，不因为裁剪逻辑丢事件。
func TestLoadKeepsFreePoolAuditWithinRetention(t *testing.T) {
	dir := t.TempDir()
	store := NewStore()
	store.Configure(dir)
	if _, err := store.Load(); err != nil {
		t.Fatal(err)
	}
	store.Mutate(func(s *State) {
		for i := range 3 {
			s.AppendFreePoolAudit([]FreePoolChange{auditEvent(i)})
		}
	})
	store.Flush()

	reloaded := NewStore()
	reloaded.Configure(dir)
	loaded, err := reloaded.Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded.FreePoolAudit) != 3 || loaded.FreePoolAudit[2].ModelID != "model-0002" {
		t.Fatalf("未超限审计被改动：%+v", loaded.FreePoolAudit)
	}
}
