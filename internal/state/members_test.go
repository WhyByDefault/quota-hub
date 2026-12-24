package state

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"freetier2api-plugin/internal/core"
)

func TestMemberLifecycleAndReload(t *testing.T) {
	dir := t.TempDir()
	store := newTestMemberStore(t, dir)
	if members, err := store.List(); err != nil || members == nil || len(members) != 0 {
		t.Fatal("新状态应返回空列表", err)
	}
	member, firstKey, err := store.Invite("  Alice  ", nil)
	if err != nil || member.DisplayName != "Alice" || member.Status != core.MemberActive || firstKey == "" {
		t.Fatal("邀请失败", err)
	}
	if _, _, err := store.Invite("alice", nil); !errors.Is(err, ErrMemberDuplicate) {
		t.Fatal("应拒绝同名邀请", err)
	}
	scope := core.MemberCallerScope(member.ID)
	if got, ok := store.ResolveCallerScope(scope); !ok || !reflect.DeepEqual(got, member) {
		t.Fatal("无法从 CallerScope 归因")
	}
	if _, err := store.SetStatus(member.ID, core.MemberDisabled); err != nil {
		t.Fatal(err)
	}
	store = newTestMemberStore(t, dir)
	if got, found, err := store.Authenticate(firstKey); err != nil || !found || got.ID != member.ID || got.Status != core.MemberDisabled {
		t.Fatal("重启后应保留禁用状态", err)
	}
	current, nextKey, err := store.RotateKey(member.ID, nil)
	if err != nil || current.ID != member.ID || current.Status != core.MemberDisabled || nextKey == firstKey || nextKey == "" {
		t.Fatal("重新签发应保留身份及访问状态", err)
	}
	if _, found, err := store.Authenticate(firstKey); err != nil || found {
		t.Fatal("旧凭证应失效", err)
	}
	if _, err := store.SetStatus(member.ID, core.MemberActive); err != nil {
		t.Fatal(err)
	}
	if got, found, err := store.Authenticate(nextKey); err != nil || !found || !reflect.DeepEqual(got, member) {
		t.Fatal("新凭证应对应原成员", err)
	}
	if _, err := store.SetStatus(member.ID, core.MemberRevoked); err != nil {
		t.Fatal(err)
	}
	store = newTestMemberStore(t, dir)
	got, found := store.ResolveCallerScope(scope)
	if !found || got.ID != member.ID || got.Status != core.MemberRevoked {
		t.Fatal("重启后应仍能归因，且保留终态")
	}
	if _, err := store.SetStatus(member.ID, core.MemberActive); !errors.Is(err, ErrMemberRevoked) {
		t.Fatal("撤销状态不可恢复", err)
	}
	if _, _, err := store.RotateKey(member.ID, nil); !errors.Is(err, ErrMemberRevoked) {
		t.Fatal("撤销状态不可重新签发", err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, memberFile))
	if err != nil || strings.Contains(string(raw), firstKey) || strings.Contains(string(raw), nextKey) ||
		!strings.Contains(string(raw), memberKeyDigest(nextKey)) {
		t.Fatal("落盘文件应只保存凭证摘要", err)
	}
}

func TestMemberWriteFailureKeepsCommittedState(t *testing.T) {
	dir := t.TempDir()
	store := newTestMemberStore(t, dir)
	member, key, err := store.Invite("Alice", nil)
	if err != nil {
		t.Fatal(err)
	}
	store.path = filepath.Join(dir, "missing", memberFile)
	if _, err := store.SetStatus(member.ID, core.MemberRevoked); !errors.Is(err, ErrMemberStoreUnavailable) {
		t.Fatal("撤销写盘失败应返回错误", err)
	}
	if _, newKey, err := store.RotateKey(member.ID, nil); !errors.Is(err, ErrMemberStoreUnavailable) || newKey != "" {
		t.Fatal("写盘失败不得返回未生效的凭证", err)
	}
	if got, found, err := store.Authenticate(key); err != nil || !found || !reflect.DeepEqual(got, member) {
		t.Fatal("有失败写入时保留此前成功提交的状态", err)
	}
	reloaded := newTestMemberStore(t, dir)
	if got, found := reloaded.ResolveCallerScope(core.MemberCallerScope(member.ID)); !found || !reflect.DeepEqual(got, member) {
		t.Fatal("磁盘状态应与有效状态一致")
	}
}

func TestMemberCorruptStateDeniesAuthenticationAndWrites(t *testing.T) {
	store := newTestMemberStore(t, t.TempDir())
	member, key, err := store.Invite("Alice", nil)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	path := filepath.Join(dir, memberFile)
	corrupt := `{"version":1,"members":null}`
	if err := os.WriteFile(path, []byte(corrupt), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := store.Configure(dir); !errors.Is(err, ErrMemberStoreUnavailable) {
		t.Fatal("损坏的成员数据应拒绝加载", err)
	}
	if _, ok := store.ResolveCallerScope(core.MemberCallerScope(member.ID)); ok {
		t.Fatal("切换到不可用目录后不能读取旧目录中的成员")
	}
	if _, found, err := store.Authenticate(key); found || !errors.Is(err, ErrMemberStoreUnavailable) {
		t.Fatal("损坏时应拒绝成员认证", err)
	}
	if _, _, err := store.Invite("Bob", nil); !errors.Is(err, ErrMemberStoreUnavailable) {
		t.Fatal("损坏时应拒绝写入", err)
	}
	if raw, err := os.ReadFile(path); err != nil || string(raw) != corrupt {
		t.Fatal("应保留原有成员状态文件供管理员恢复", err)
	}
}

func TestConcurrentMemberInviteHasOneOwner(t *testing.T) {
	store := newTestMemberStore(t, t.TempDir())
	results := make(chan error, 8)
	var group sync.WaitGroup
	for range cap(results) {
		group.Go(func() {
			_, _, err := store.Invite("同一成员", nil)
			results <- err
		})
	}
	group.Wait()
	close(results)
	successes := 0
	for err := range results {
		switch {
		case err == nil:
			successes++
		case !errors.Is(err, ErrMemberDuplicate):
			t.Fatal(err)
		}
	}
	if successes != 1 {
		t.Fatalf("同一成员应只成功邀请一次，实际成功 %d 次", successes)
	}
}

func newTestMemberStore(t *testing.T, dir string) *MemberStore {
	t.Helper()
	store := &MemberStore{}
	if err := store.Configure(dir); err != nil {
		t.Fatal(err)
	}
	return store
}
