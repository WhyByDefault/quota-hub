package state

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"freetier2api-plugin/internal/logger"
)

type ModelProfileState struct {
	Aliases  map[string]string `json:"aliases,omitempty"`
	Disabled []string          `json:"disabled,omitempty"`
	Backup   string            `json:"backup,omitempty"`
}

const modelProfileStamp = "20060102T150405.000000000Z"

const (
	legacyModelProfileVersion = 1
	modelProfileBackupVersion = 2
)

var (
	ErrNoModelProfileBackup      = errors.New("没有可回滚的模型预设快照")
	ErrMissingModelProfileBackup = errors.New("模型预设快照文件缺失")
	ErrInvalidModelProfileBackup = errors.New("模型预设快照内容或时间戳无效")
	ErrModelProfileBackupVersion = errors.New("模型预设快照版本不受支持")
)

type modelProfileBackup struct {
	Version        int                `json:"version"`
	Stamp          string             `json:"stamp"`
	ModelAliases   map[string]string  `json:"model_aliases"`
	DisabledModels []string           `json:"disabled_models"`
	ModelProfile   *ModelProfileState `json:"model_profile"`
}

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
	stamp := time.Now().UTC()
	var path string
	for {
		profile.Backup = stamp.Format(modelProfileStamp)
		path = filepath.Join(s.dir, modelProfileBackupName(profile.Backup))
		if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
			break
		} else if err != nil {
			return false, err
		}
		stamp = stamp.Add(time.Nanosecond)
	}
	saved := modelProfileBackup{
		Version: modelProfileBackupVersion, Stamp: profile.Backup,
		ModelAliases: current.ModelAliases, DisabledModels: current.DisabledModels,
	}
	if current.ModelProfile != nil {
		// 保留策展所有权，截断回滚链。
		previous := *current.ModelProfile
		previous.Backup = ""
		saved.ModelProfile = &previous
	}
	raw, err := json.Marshal(saved)
	if err != nil {
		return false, err
	}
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
	s.pruneModelProfileBackupsLocked(profile.Backup)
	return true, nil
}

// 主状态提交成功后才清理，始终保留它实际引用的快照。
func (s *Store) pruneModelProfileBackupsLocked(keep string) {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		logger.Error("枚举模型预设快照失败：%T", err)
		return
	}
	for _, entry := range entries {
		name := entry.Name()
		stamp, ok := strings.CutPrefix(name, "state.json.profile-")
		if !ok || !strings.HasSuffix(stamp, ".bak") || !entry.Type().IsRegular() {
			continue
		}
		stamp = strings.TrimSuffix(stamp, ".bak")
		if stamp == keep || !validModelProfileStamp(stamp) {
			continue
		}
		s.removeModelProfileBackupLocked(stamp)
	}
}

func validModelProfileStamp(stamp string) bool {
	parsed, err := time.Parse(modelProfileStamp, stamp)
	return err == nil && parsed.Format(modelProfileStamp) == stamp
}

func (s *Store) removeModelProfileBackupLocked(stamp string) {
	if err := os.Remove(filepath.Join(s.dir, modelProfileBackupName(stamp))); err != nil && !errors.Is(err, os.ErrNotExist) {
		logger.Error("清理模型预设快照失败：%T", err)
	}
}

// RollbackModelProfile 只恢复模型设置，保留快照之后的缓存与其他设置。
func (s *Store) RollbackModelProfile() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cache == nil || s.cache.ModelProfile == nil || s.cache.ModelProfile.Backup == "" {
		return ErrNoModelProfileBackup
	}
	stamp := s.cache.ModelProfile.Backup
	if !validModelProfileStamp(stamp) {
		return ErrInvalidModelProfileBackup
	}
	raw, err := os.ReadFile(filepath.Join(s.dir, modelProfileBackupName(stamp)))
	if errors.Is(err, os.ErrNotExist) {
		return ErrMissingModelProfileBackup
	}
	if err != nil {
		return err
	}
	// 旧全量状态也只解码模型字段。
	var saved modelProfileBackup
	if err := json.Unmarshal(raw, &saved); err != nil {
		return ErrInvalidModelProfileBackup
	}
	switch saved.Version {
	case legacyModelProfileVersion:
		if saved.Stamp != "" || (saved.ModelProfile != nil && saved.ModelProfile.Backup != "" &&
			(!validModelProfileStamp(saved.ModelProfile.Backup) || saved.ModelProfile.Backup == stamp)) {
			return ErrInvalidModelProfileBackup
		}
	case modelProfileBackupVersion:
		if saved.Stamp != stamp || (saved.ModelProfile != nil && saved.ModelProfile.Backup != "") {
			return ErrInvalidModelProfileBackup
		}
		// 这些字段可以为空，但缺失表示快照不完整。
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(raw, &fields); err != nil ||
			fields["model_aliases"] == nil || fields["disabled_models"] == nil || fields["model_profile"] == nil {
			return ErrInvalidModelProfileBackup
		}
	default:
		return ErrModelProfileBackupVersion
	}
	next := *s.cache
	next.ModelAliases = saved.ModelAliases
	next.DisabledModels = saved.DisabledModels
	next.ModelProfile = saved.ModelProfile
	next.RestartPending = true
	if err := s.commitModelProfileLocked(next); err != nil {
		return err
	}
	// 旧格式仍可沿链回滚。只清理本次已消费的快照。
	s.removeModelProfileBackupLocked(stamp)
	return nil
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
