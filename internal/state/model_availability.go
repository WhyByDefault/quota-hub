package state

import (
	"crypto/sha256"
	"encoding/hex"
	"maps"
	"strings"
	"time"
)

const (
	ModelEnabled  = "enabled"
	ModelExcluded = "excluded"
	ModelDisabled = "disabled"
)

type ModelProbeEvidence struct {
	Result         string    `json:"result"`
	ProbedAt       time.Time `json:"probed_at"`
	DurationMS     int64     `json:"duration_ms"`
	UpstreamStatus *int      `json:"upstream_status"`
	UpstreamCode   *string   `json:"upstream_code"`
	Action         string    `json:"action"`
	RequestID      string    `json:"request_id"`
}

type ModelAvailability struct {
	Mode      string              `json:"mode,omitempty"`
	LastProbe *ModelProbeEvidence `json:"last_probe,omitempty"`
}

// SetModelAvailabilityMode 先原子写盘，再公开管理操作的结果。
func (s *Store) SetModelAvailabilityMode(key, mode string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cache == nil {
		s.cache = New()
	}
	row := s.cache.ModelAvailability[key]
	if mode == ModelEnabled {
		mode = ""
	}
	if row.Mode == mode {
		return nil
	}
	row.Mode = mode
	next := *s.cache
	next.ModelAvailability = maps.Clone(next.ModelAvailability)
	switch {
	case row.Mode == "" && row.LastProbe == nil:
		delete(next.ModelAvailability, key)
	default:
		if next.ModelAvailability == nil {
			next.ModelAvailability = make(map[string]ModelAvailability)
		}
		next.ModelAvailability[key] = row
	}
	return s.commitStateLocked(next)
}

// AccountModelKey 与渠道健康记录共用账号标识和官方模型散列。
func AccountModelKey(accountID, model string) string {
	model = strings.ToLower(strings.TrimSpace(model))
	if accountID == "" || model == "" {
		return ""
	}
	digest := sha256.Sum256([]byte(model))
	return accountID + "." + hex.EncodeToString(digest[:])
}

func (s *Store) ModelRouteBlocked(key, aliasKey, requested string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cache == nil {
		return false
	}
	return s.cache.ModelRouteBlocked(key, aliasKey, requested)
}

func (s State) ModelRouteBlocked(key, aliasKey, requested string) bool {
	switch s.ModelAvailability[key].Mode {
	case ModelDisabled:
		return true
	case ModelExcluded:
		return requested != "" && s.ModelProfile != nil &&
			strings.EqualFold(s.ModelProfile.Aliases[aliasKey], requested) &&
			strings.EqualFold(s.ModelAliases[aliasKey], requested)
	}
	return false
}

func (s *Store) LastModelProbe(key string) *ModelProbeEvidence {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cache == nil {
		return nil
	}
	return cloneProbeEvidence(s.cache.ModelAvailability[key].LastProbe)
}

func cloneModelAvailability(records map[string]ModelAvailability) map[string]ModelAvailability {
	out := maps.Clone(records)
	for key, row := range out {
		row.LastProbe = cloneProbeEvidence(row.LastProbe)
		out[key] = row
	}
	return out
}

func cloneProbeEvidence(evidence *ModelProbeEvidence) *ModelProbeEvidence {
	if evidence == nil {
		return nil
	}
	copy := *evidence
	if evidence.UpstreamStatus != nil {
		status := *evidence.UpstreamStatus
		copy.UpstreamStatus = &status
	}
	if evidence.UpstreamCode != nil {
		code := *evidence.UpstreamCode
		copy.UpstreamCode = &code
	}
	return &copy
}

// FreePoolModelBlocked 对纯免费自动池同时尊重排除和禁用。
func (s *Store) FreePoolModelBlocked(key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cache == nil {
		return false
	}
	mode := s.cache.ModelAvailability[key].Mode
	return mode == ModelExcluded || mode == ModelDisabled
}
