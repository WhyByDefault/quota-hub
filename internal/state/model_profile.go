package state

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"
)

type ModelProfileState struct {
	Aliases  map[string]string `json:"aliases,omitempty"`
	Disabled []string          `json:"disabled,omitempty"`
	Backup   string            `json:"backup,omitempty"`
}

const modelProfileStamp = "20060102T150405.000000000Z"

var ErrNoModelProfileBackup = errors.New("没有可回滚的模型预设快照")

func modelProfileBackupName(stamp string) string {
	return "state.json.profile-" + stamp + ".bak"
}

// ApplyModelProfile 同步提交模型配置。状态提交成功后才发布内存快照。
func (s *Store) ApplyModelProfile(plan func(current State) (aliases map[string]string, disabled []string, profile *ModelProfileState, err error)) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	current := s.cache
	if current == nil {
		current = New()
	}
	aliases, disabled, profile, err := plan(clone(current))
	if err != nil || profile == nil {
		return false, err
	}
	raw, err := json.Marshal(current)
	if err != nil {
		return false, err
	}
	profile.Backup = time.Now().UTC().Format(modelProfileStamp)
	path := filepath.Join(s.dir, modelProfileBackupName(profile.Backup))
	if err := writeStateFile(path, raw, false); err != nil {
		return false, err
	}
	next := *current
	next.ModelAliases = aliases
	next.DisabledModels = disabled
	next.ModelProfile = profile
	next.RestartPending = true
	if err := s.commitModelProfileLocked(next); err != nil {
		_ = os.Remove(path)
		return false, err
	}
	return true, nil
}

// RollbackModelProfile 只恢复模型设置，保留快照之后的缓存与其他设置。
func (s *Store) RollbackModelProfile() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cache == nil || s.cache.ModelProfile == nil || s.cache.ModelProfile.Backup == "" {
		return ErrNoModelProfileBackup
	}
	stamp := s.cache.ModelProfile.Backup
	if _, err := time.Parse(modelProfileStamp, stamp); err != nil {
		return err
	}
	raw, err := os.ReadFile(filepath.Join(s.dir, modelProfileBackupName(stamp)))
	if err != nil {
		return err
	}
	var saved State
	if err := json.Unmarshal(raw, &saved); err != nil {
		return err
	}
	if saved.Version != Version {
		return errors.New("模型预设快照的状态版本不受支持")
	}
	next := *s.cache
	next.ModelAliases = saved.ModelAliases
	next.DisabledModels = saved.DisabledModels
	next.ModelProfile = saved.ModelProfile
	next.RestartPending = true
	return s.commitModelProfileLocked(next)
}

func (s *Store) commitModelProfileLocked(next State) error {
	next.Version = Version
	raw, err := json.Marshal(&next)
	if err != nil {
		return err
	}
	if err := writeStateFile(s.pathLocked(), raw, true); err != nil {
		return err
	}
	s.cache = &next
	s.dirty = false
	return nil
}
