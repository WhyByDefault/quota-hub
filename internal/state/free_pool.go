package state

import (
	"maps"
	"slices"
	"time"
)

// FreePoolAuditRetention 是 state.json 保留的最近计费事件数。
const FreePoolAuditRetention = 500

func (s *State) AppendFreePoolAudit(events []FreePoolChange) {
	if len(events) >= FreePoolAuditRetention {
		s.FreePoolAudit = slices.Clone(events[len(events)-FreePoolAuditRetention:])
		return
	}
	overflow := max(0, len(s.FreePoolAudit)+len(events)-FreePoolAuditRetention)
	s.FreePoolAudit = append(slices.Delete(s.FreePoolAudit, 0, overflow), events...)
}

// FreePoolRate 是用于审计及跨重启去重的最后一次目录观察。
type FreePoolRate struct {
	VendorID  string    `json:"vendor_id"`
	ModelID   string    `json:"model_id"`
	AccountID string    `json:"account_id,omitempty"`
	Rate      string    `json:"rate"`
	At        time.Time `json:"at"`
}

type FreePoolChange struct {
	FreePoolRate
	PreviousRate string   `json:"previous_rate"`
	Reason       string   `json:"reason"`
	Aliases      []string `json:"aliases"`
	EmptyAliases []string `json:"empty_aliases"`
}

// FreePoolSnapshot 只读取纯免费数据，避免复用整份状态的深拷贝。
func (s *Store) FreePoolSnapshot(auditLimit int) (map[string]FreePoolRate, []FreePoolChange) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cache == nil {
		return nil, nil
	}
	audit := s.cache.FreePoolAudit
	return maps.Clone(s.cache.FreePoolRates), cloneFreePoolAudit(audit[max(0, len(audit)-auditLimit):])
}

func cloneFreePoolAudit(audit []FreePoolChange) []FreePoolChange {
	out := slices.Clone(audit)
	for i := range out {
		out[i].Aliases = slices.Clone(out[i].Aliases)
		out[i].EmptyAliases = slices.Clone(out[i].EmptyAliases)
	}
	return out
}
