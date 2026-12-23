package state

import (
	"errors"
	"os"
	"path/filepath"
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
