package state

import (
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"freetier2api-plugin/internal/core"
)

func TestModelProfileBackupAndRollback(t *testing.T) {
	dir := t.TempDir()
	store := NewStore()
	store.Configure(dir)
	t.Cleanup(store.Flush)
	store.Mutate(func(st *State) {
		st.ModelAliases["vendor:original"] = "manual"
		st.Models = []core.CachedModel{{ID: "original"}}
		st.Notify = &NotifySettings{SMTPPassword: "fixture-smtp", WebhookURL: "https://example.invalid/fixture"}
		st.Checkin = map[string]CheckinRecord{"fixture": {Streak: 1}}
	})
	changed, err := store.ApplyModelProfile(func(current State) (map[string]string, []string, *ModelProfileState, error) {
		current.ModelAliases["vendor:generated"] = "pool"
		return current.ModelAliases, []string{"vendor:other"}, &ModelProfileState{Disabled: []string{"vendor:other"}}, nil
	})
	if err != nil || !changed {
		t.Fatalf("应用失败：%t %v", changed, err)
	}
	current := store.Snapshot()
	path := filepath.Join(dir, modelProfileBackupName(current.ModelProfile.Backup))
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 || !current.RestartPending {
		t.Fatalf("快照权限或重载标记错误：%v %v", info, err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"version", "stamp", "model_aliases", "disabled_models", "model_profile"} {
		if _, ok := fields[field]; !ok {
			t.Fatalf("快照缺少 %s", field)
		}
		delete(fields, field)
	}
	if len(fields) != 0 {
		t.Fatal("快照包含模型设置以外的字段")
	}
	reopened := NewStore()
	reopened.Configure(dir)
	t.Cleanup(reopened.Flush)
	if loaded, err := reopened.Load(); err != nil || loaded.ModelAliases["vendor:generated"] != "pool" {
		t.Fatalf("落盘后无法重读：%v", err)
	}
	reopened.Mutate(func(st *State) {
		st.Models = append(st.Models, core.CachedModel{ID: "new"})
		st.NotifySent["fixture"] = "later"
	})
	if err := reopened.RollbackModelProfile(); err != nil {
		t.Fatal(err)
	}
	rolled := reopened.Snapshot()
	if len(rolled.ModelAliases) != 1 || rolled.ModelAliases["vendor:original"] != "manual" || len(rolled.DisabledModels) != 0 ||
		len(rolled.Models) != 2 || rolled.NotifySent["fixture"] != "later" || !rolled.RestartPending {
		t.Fatal("没有恢复模型配置，或覆盖了其他状态")
	}
	if err := reopened.RollbackModelProfile(); !errors.Is(err, ErrNoModelProfileBackup) {
		t.Fatalf("无更早快照时应返回明确错误：%v", err)
	}
}

func TestModelProfileFailedWriteDoesNotPublishState(t *testing.T) {
	dir := t.TempDir()
	store := NewStore()
	store.Configure(dir)
	if err := os.Mkdir(filepath.Join(dir, "state.json"), 0o700); err != nil {
		t.Fatal(err)
	}
	changed, err := store.ApplyModelProfile(func(State) (map[string]string, []string, *ModelProfileState, error) {
		return map[string]string{"vendor:model": "alias"}, nil, &ModelProfileState{}, nil
	})
	if err == nil || changed || len(store.Snapshot().ModelAliases) != 0 {
		t.Fatalf("写失败后发布了变更：%t %v", changed, err)
	}
	if backups, err := filepath.Glob(filepath.Join(dir, "state.json.profile-*.bak")); err != nil || len(backups) != 0 {
		t.Fatalf("写失败留下了不可用快照：%v %v", backups, err)
	}
}

func TestModelProfileKeepsLatestBackup(t *testing.T) {
	dir := t.TempDir()
	store := NewStore()
	store.Configure(dir)
	t.Cleanup(store.Reset)
	older := modelProfileBackupName("20200101T000000.000000000Z")
	unrelated := "state.json.profile-unrelated.bak"
	for _, name := range []string{older, unrelated} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	apply := func(alias string) {
		t.Helper()
		aliases := map[string]string{"vendor:model": alias}
		changed, err := store.ApplyModelProfile(func(State) (map[string]string, []string, *ModelProfileState, error) {
			return aliases, nil, &ModelProfileState{Aliases: aliases}, nil
		})
		if !changed || err != nil {
			t.Fatalf("应用失败：%t %v", changed, err)
		}
	}
	apply("first")
	first := store.Snapshot().ModelProfile.Backup
	apply("second")
	latest := store.Snapshot().ModelProfile.Backup
	for _, name := range []string{older, modelProfileBackupName(first)} {
		if _, err := os.Stat(filepath.Join(dir, name)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("旧快照未清理：%v", err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, unrelated)); err != nil {
		t.Fatal(err)
	}
	if err := store.RollbackModelProfile(); err != nil {
		t.Fatal(err)
	}
	rolled := store.Snapshot()
	if rolled.ModelAliases["vendor:model"] != "first" || !maps.Equal(rolled.ModelAliases, rolled.ModelProfile.Aliases) || rolled.ModelProfile.Backup != "" {
		t.Fatal("最新快照未恢复先前的别名和所有权，或保留了已清理的回滚指针")
	}
	if _, err := os.Stat(filepath.Join(dir, modelProfileBackupName(latest))); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("已消费快照未清理：%v", err)
	}
}

func TestModelProfileRollbackLegacyBackup(t *testing.T) {
	dir := t.TempDir()
	store := NewStore()
	store.Configure(dir)
	t.Cleanup(store.Reset)
	const stamp = "20200101T000000.000000000Z"
	const earlier = "20191231T000000.000000000Z"
	raw := []byte(`{"version":1,"notify":{"smtp_password":"fixture"},"model_aliases":{"vendor:model":"old"},"model_profile":{"backup":"` + earlier + `"}}`)
	if err := os.WriteFile(filepath.Join(dir, modelProfileBackupName(stamp)), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	store.Mutate(func(st *State) {
		st.Notify = &NotifySettings{SMTPPassword: "fixture-current"}
		st.ModelProfile = &ModelProfileState{Backup: stamp}
	})
	if err := store.RollbackModelProfile(); err != nil {
		t.Fatal(err)
	}
	current := store.Snapshot()
	if current.ModelAliases["vendor:model"] != "old" || current.Notify.SMTPPassword != "fixture-current" || current.ModelProfile.Backup != earlier {
		t.Fatal("旧格式未按原回滚链恢复模型字段，或改写了通知配置")
	}
}

func TestModelProfileRollbackInvalidBackupLeavesState(t *testing.T) {
	const stamp = "20200101T000000.000000000Z"
	for _, tt := range []struct {
		name, raw string
		want      error
	}{
		{"missing", "", ErrMissingModelProfileBackup},
		{"malformed", `{"version":`, ErrInvalidModelProfileBackup},
		{"timestamp", `{"version":2,"stamp":"other"}`, ErrInvalidModelProfileBackup},
		{"incomplete", `{"version":2,"stamp":"` + stamp + `"}`, ErrInvalidModelProfileBackup},
		{"version", `{"version":99}`, ErrModelProfileBackupVersion},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			store := NewStore()
			store.Configure(dir)
			t.Cleanup(store.Reset)
			store.Mutate(func(st *State) {
				st.ModelAliases["vendor:model"] = "keep"
				st.ModelProfile = &ModelProfileState{Backup: stamp}
			})
			store.Flush()
			before := store.Snapshot()
			if tt.raw != "" {
				if err := os.WriteFile(filepath.Join(dir, modelProfileBackupName(stamp)), []byte(tt.raw), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if err := store.RollbackModelProfile(); !errors.Is(err, tt.want) {
				t.Fatalf("回滚错误 = %v，预期 %v", err, tt.want)
			}
			reopened := NewStore()
			reopened.Configure(dir)
			disk, err := reopened.Load()
			if err != nil || !reflect.DeepEqual(before, *disk) || !reflect.DeepEqual(before, store.Snapshot()) {
				t.Fatalf("回滚失败后状态发生变更：%v", err)
			}
		})
	}
}
