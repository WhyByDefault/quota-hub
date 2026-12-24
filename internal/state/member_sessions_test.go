package state

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"freetier2api-plugin/internal/core"
)

func TestMemberGrantsSurviveReloadAndAreImmutable(t *testing.T) {
	dir := t.TempDir()
	store := newTestMemberStore(t, dir)
	for _, tc := range []struct {
		name          string
		grant         core.MemberModels
		first, second bool
	}{
		{"旧版", nil, true, true},
		{"空", core.MemberModels{}, false, false},
		{"白名单", core.MemberModels{"first"}, true, false},
	} {
		member, key, err := store.Invite(tc.name, tc.grant)
		if err != nil {
			t.Fatal(err)
		}
		if len(tc.grant) > 0 {
			tc.grant[0] = "second"
			member.AllowedModels[0] = "second"
			listing, _ := store.List()
			listing[len(listing)-1].AllowedModels[0] = "second"
			fromKey, _, _ := store.Authenticate(key)
			fromKey.AllowedModels[0] = "second"
			fromScope, _ := store.ResolveCallerScope(core.MemberCallerScope(member.ID))
			fromScope.AllowedModels[0] = "second"
		}
		for _, snapshot := range []*MemberStore{store, newTestMemberStore(t, dir)} {
			current, ok, err := snapshot.Authenticate(key)
			if err != nil || !ok || current.Allows("first") != tc.first || current.Allows("second") != tc.second ||
				current.Allows("first ") || current.Allows("") || current.Allows("FIRST") != tc.second {
				t.Fatalf("%s 的授权语义或快照隔离不正确", tc.name)
			}
		}
	}
	file := filepath.Join(dir, memberFile)
	raw, err := os.ReadFile(file)
	if err != nil || strings.Count(string(raw), "allowed_models") != 2 || !strings.Contains(string(raw), `"allowed_models":[]`) {
		t.Fatal("空清单必须保留，旧数据无须添加授权字段")
	}
	for _, bad := range []string{`"allow_models":[]`, `"allowed_models":null`, `"allowed_models":[],"allowed_models":["other"]`, `"allowed_models":["a","a"]`, `"allowed_models":[""]`} {
		corrupt := strings.Replace(string(raw), `"allowed_models":[]`, bad, 1)
		if err := os.WriteFile(file, []byte(corrupt), 0600); err != nil {
			t.Fatal(err)
		}
		var other MemberStore
		if err := other.Configure(dir); !errors.Is(err, ErrMemberStoreUnavailable) {
			t.Fatalf("授权字段损坏时应拒绝加载 %s", bad)
		}
	}
}

func TestMemberSessionLifecycleAndReplay(t *testing.T) {
	now := time.Unix(200, 0)
	dir := t.TempDir()
	store := newTestMemberStore(t, dir)
	member, key, err := store.Invite("成员", core.MemberModels{"first"})
	if err != nil {
		t.Fatal(err)
	}
	login := func(key string) string {
		t.Helper()
		m, token, err := store.Login(key, now)
		if err != nil || !reflect.DeepEqual(m, member) || !strings.HasPrefix(token, core.MemberSessionPrefix) || strings.Contains(token, key) {
			t.Fatal("登录必须产生与原始凭证分离的会话", err)
		}
		if len(m.AllowedModels) > 0 {
			m.AllowedModels[0] = "second"
		}
		return token
	}
	deny := func(token string) {
		t.Helper()
		if _, err := store.Session(token, now, 0); !errors.Is(err, ErrMemberNotFound) {
			t.Fatal("已失效的会话仍被接受", err)
		}
	}
	token := login(key)
	if _, _, err := store.Login(token, now); !errors.Is(err, ErrMemberNotFound) {
		t.Fatal("会话不能签发会话")
	}
	deny(key)
	m, err := store.Session(token, now, 1)
	if err != nil || !m.Allows("first") || m.Allows("second") {
		t.Fatal("会话未使用当前授权", err)
	}
	m.AllowedModels[0] = "second"
	if _, err := store.Session(token, now, 1); !errors.Is(err, ErrVerificationReplay) {
		t.Fatal("不应接受重放验证")
	}
	if m, err := store.Session(token, now, 3); err != nil || !m.Allows("first") {
		t.Fatal("可跳过已中断的序号", err)
	}
	if _, err := store.Session(token, now, 2); !errors.Is(err, ErrVerificationReplay) {
		t.Fatal("旧序号应拒绝")
	}
	if _, err := newTestMemberStore(t, dir).Session(token, now, 0); !errors.Is(err, ErrMemberNotFound) {
		t.Fatal("重启不得恢复会话")
	}
	if raw, err := os.ReadFile(filepath.Join(dir, memberFile)); err != nil || strings.Contains(string(raw), token) || strings.Contains(string(raw), memberKeyDigest(token)) {
		t.Fatal("会话或其摘要不应持久化")
	}
	if _, err := store.Session(token, now.Add(MemberSessionTTL-time.Nanosecond), 0); err != nil {
		t.Fatal("到期之前应可用", err)
	}
	if _, err := store.Session(token, now.Add(MemberSessionTTL), 0); !errors.Is(err, ErrMemberNotFound) {
		t.Fatal("不得续用过期会话")
	}
	token = login(key)
	store.Logout(token)
	deny(token)
	token = login(key)
	for i := 0; i < maxSessionsPerMember; i++ {
		now = now.Add(time.Second)
		login(key)
	}
	deny(token)
	if len(store.sessions) != maxSessionsPerMember {
		t.Fatal("未限制同一成员的并发会话")
	}
	token = login(key)
	store.ClearSessions()
	deny(token)
	token = login(key)
	for _, status := range []core.MemberStatus{core.MemberDisabled, core.MemberRevoked} {
		if _, err := store.SetStatus(member.ID, status); err != nil {
			t.Fatal(err)
		}
		if inactive, token, err := store.Login(key, now); err != nil || token != "" || inactive.Status != status {
			t.Fatal("失效凭证不得换取会话")
		}
		if m, err := store.Session(token, now, 0); err != nil || m.Status != status || m.Allows("first") {
			t.Fatal("旧会话应反映最新拒绝原因")
		}
		if status == core.MemberDisabled {
			if _, err := store.SetStatus(member.ID, core.MemberActive); err != nil {
				t.Fatal(err)
			}
			deny(token)
			token = login(key)
		}
	}
}

func TestMemberRotationCommitsScopesAndSessionsTogether(t *testing.T) {
	dir := t.TempDir()
	store := newTestMemberStore(t, dir)
	member, key, err := store.Invite("成员", core.MemberModels{"first"})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	_, token, err := store.Login(key, now)
	if err != nil {
		t.Fatal(err)
	}
	file := store.path
	store.path = filepath.Join(dir, "missing", memberFile)
	if _, key, err := store.RotateKey(member.ID, core.MemberModels{}); !errors.Is(err, ErrMemberStoreUnavailable) || key != "" {
		t.Fatal("轮换失败不得发出新密钥")
	}
	store.path = file
	if m, err := store.Session(token, now, 0); err != nil || !reflect.DeepEqual(m, member) {
		t.Fatal("写入失败不得改变会话或权限")
	}
	if _, key, err := store.RotateKey(member.ID, core.MemberModels{"duplicate", "duplicate"}); !errors.Is(err, core.ErrMemberModels) || key != "" {
		t.Fatal("授权无效不得签发")
	}
	m, key, err := store.RotateKey(member.ID, core.MemberModels{})
	if err != nil || m.Allows("first") {
		t.Fatal("轮换应能收回全部模型", err)
	}
	if _, err := store.Session(token, now, 0); !errors.Is(err, ErrMemberNotFound) {
		t.Fatal("旧会话应失效")
	}
	if m, found, err := newTestMemberStore(t, dir).Authenticate(key); err != nil || !found || m.Allows("first") {
		t.Fatal("轮换空清单必须落盘")
	}
	if m, _, err := store.RotateKey(member.ID, nil); err != nil || !m.Allows("second") {
		t.Fatal("轮换省略字段应恢复全部启用模型", err)
	}
}
