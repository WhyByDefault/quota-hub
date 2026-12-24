package state

import (
	"maps"
	"time"

	"freetier2api-plugin/internal/core"
)

// ChannelHealth 是单个账号或账号下单个模型的持久化健康记录。
// 键由派生账号 ID 和可选的模型散列组成。这里只保存安全诊断，无凭证材料。
type ChannelHealth struct {
	VendorID     string                   `json:"vendor_id,omitempty"`
	Stage        int                      `json:"cooldown_stage"`
	NextProbeAt  *time.Time               `json:"next_probe_at"`
	ManualReason string                   `json:"manual_reason,omitempty"`
	Error        core.ExecutionDiagnostic `json:"last_error"`
	SelfCheck    *HealthSelfCheck         `json:"last_self_check"`
}

type HealthSelfCheck struct {
	At                time.Time `json:"at"`
	Quota             string    `json:"quota"`
	Result            string    `json:"result"`
	HostCooldownReset string    `json:"host_cooldown_reset,omitempty"`
}

// HealthRecords 读取健康快照，避免调度热路径复制任务和模型状态。
func (s *Store) HealthRecords(keys ...string) map[string]ChannelHealth {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cache == nil {
		return nil
	}
	if len(keys) == 0 {
		return cloneHealthRecords(s.cache.ChannelHealth)
	}
	var result map[string]ChannelHealth
	for _, key := range keys {
		if row, found := s.cache.ChannelHealth[key]; found {
			if result == nil {
				result = make(map[string]ChannelHealth, len(keys))
			}
			result[key] = row
		}
	}
	return cloneHealthRecords(result)
}

func cloneHealthRecords(records map[string]ChannelHealth) map[string]ChannelHealth {
	out := maps.Clone(records)
	for key, row := range out {
		if row.NextProbeAt != nil {
			next := *row.NextProbeAt
			row.NextProbeAt = &next
		}
		if row.SelfCheck != nil {
			check := *row.SelfCheck
			row.SelfCheck = &check
		}
		if row.Error.UpstreamStatus != nil {
			status := *row.Error.UpstreamStatus
			row.Error.UpstreamStatus = &status
		}
		if row.Error.BusinessCode != nil {
			code := *row.Error.BusinessCode
			row.Error.BusinessCode = &code
		}
		out[key] = row
	}
	return out
}
