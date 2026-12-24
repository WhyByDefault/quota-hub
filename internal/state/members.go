package state

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"freetier2api-plugin/internal/core"
)

const (
	memberFile        = "members.json"
	memberFileVersion = 1
	memberIDPrefix    = "qhm_"
	maxMembers        = 200
	maxMemberName     = 80
)

var (
	ErrMemberStoreUnavailable = errors.New("成员状态不可用")
	ErrMemberName             = errors.New("请输入 1 至 80 个字符的成员显示名")
	ErrMemberDuplicate        = errors.New("该显示名已被邀请，请查看成员列表")
	ErrMemberLimit            = errors.New("已达到 200 名成员的上限")
	ErrMemberNotFound         = errors.New("找不到该成员")
	ErrMemberRevoked          = errors.New("该成员已撤销访问")
	ErrMemberStatus           = errors.New("成员状态无效")
)

type memberRecord struct {
	core.Member
	KeyDigest string `json:"key_digest"`
}

func (r *memberRecord) UnmarshalJSON(raw []byte) error {
	return core.DecodeMemberFields(raw, map[string]any{
		"id": &r.ID, "display_name": &r.DisplayName, "status": &r.Status,
		"allowed_models": &r.AllowedModels, "key_digest": &r.KeyDigest,
	})
}

type memberSnapshot struct {
	records []memberRecord
	byID    map[string]int
	byKey   map[string]core.Member
	byScope map[string]core.Member
}

type memberFileData struct {
	Version int            `json:"version"`
	Members []memberRecord `json:"members"`
}

// MemberStore 将访问状态单独同步落盘，避免签到等普通状态的延迟写入及损坏回退策略。
type MemberStore struct {
	mu       sync.RWMutex
	path     string
	snapshot *memberSnapshot
	sessions map[string]memberSession
	// 旧目录的 scope 只用于拒绝仍在途的请求。
	previousScopes map[string]struct{}
}

func (s *MemberStore) Configure(dir string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	path := filepath.Join(dir, memberFile)
	if s.path == path && s.snapshot != nil {
		return nil
	}
	if s.snapshot != nil {
		if s.previousScopes == nil {
			s.previousScopes = make(map[string]struct{})
		}
		for scope := range s.snapshot.byScope {
			s.previousScopes[scope] = struct{}{}
		}
	}
	s.path = path
	s.snapshot = nil
	s.sessions = nil
	records := []memberRecord{}
	raw, err := os.ReadFile(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		return ErrMemberStoreUnavailable
	default:
		var data memberFileData
		if core.DecodeMemberFields(raw, map[string]any{"version": &data.Version, "members": &data.Members}) != nil ||
			data.Version != memberFileVersion || data.Members == nil {
			return ErrMemberStoreUnavailable
		}
		records = data.Members
	}
	snapshot, err := indexMembers(records)
	if err != nil {
		return err
	}
	s.snapshot = snapshot
	return nil
}

func (s *MemberStore) List() ([]core.Member, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.snapshot == nil {
		return nil, ErrMemberStoreUnavailable
	}
	members := make([]core.Member, 0, len(s.snapshot.records))
	for _, record := range s.snapshot.records {
		members = append(members, record.Member.Clone())
	}
	return members, nil
}

// Authenticate 用凭证摘要查找成员，调用者负责按成员状态决定是否放行。
func (s *MemberStore) Authenticate(key string) (core.Member, bool, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.snapshot == nil {
		return core.Member{}, false, ErrMemberStoreUnavailable
	}
	member, found := s.snapshot.byKey[memberKeyDigest(key)]
	return member.Clone(), found, nil
}

// ResolveCallerScope 查询 CPA 鉴权后提供的 scope，包含已禁用或撤销的成员。
func (s *MemberStore) ResolveCallerScope(scope string) (core.Member, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.snapshot == nil {
		return core.Member{}, false
	}
	member, found := s.snapshot.byScope[scope]
	return member.Clone(), found
}

// ResolveProxyMember 在同一个快照中核对 CPA 的稳定身份和本次请求使用的 Key。
// 第二个返回值标记成员 scope，即使凭证轮换或原目录已卸载也必须拒绝。
func (s *MemberStore) ResolveProxyMember(scope, key string) (core.Member, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.snapshot != nil {
		if member, found := s.snapshot.byScope[scope]; found {
			if key != "" && s.snapshot.byKey[memberKeyDigest(key)].ID == member.ID {
				return member.Clone(), true
			}
			return core.Member{}, true
		}
	}
	_, known := s.previousScopes[scope]
	return core.Member{}, known
}

func (s *MemberStore) Invite(name string, models core.MemberModels) (core.Member, string, error) {
	if !models.Valid() {
		return core.Member{}, "", core.ErrMemberModels
	}
	name = strings.TrimSpace(name)
	if !validMemberName(name) {
		return core.Member{}, "", ErrMemberName
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.snapshot == nil {
		return core.Member{}, "", ErrMemberStoreUnavailable
	}
	for _, record := range s.snapshot.records {
		if strings.EqualFold(record.DisplayName, name) {
			return core.Member{}, "", ErrMemberDuplicate
		}
	}
	if len(s.snapshot.records) >= maxMembers {
		return core.Member{}, "", ErrMemberLimit
	}
	id := memberIDPrefix + hex.EncodeToString(randomMemberBytes(16))
	key := newMemberKey()
	member := core.Member{ID: id, DisplayName: name, Status: core.MemberActive, AllowedModels: slices.Clone(models)}
	records := append(slices.Clone(s.snapshot.records), memberRecord{Member: member, KeyDigest: memberKeyDigest(key)})
	if err := s.commitLocked(records); err != nil {
		return core.Member{}, "", err
	}
	return member.Clone(), key, nil
}

func (s *MemberStore) SetStatus(id string, status core.MemberStatus) (core.Member, error) {
	if !validMemberStatus(status) {
		return core.Member{}, ErrMemberStatus
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	record, err := s.mutableMemberLocked(id)
	if err != nil {
		return core.Member{}, err
	}
	if record.Status == status {
		return record.Member.Clone(), nil
	}
	record.Status = status
	if err := s.replaceLocked(record); err != nil {
		return core.Member{}, err
	}
	if status == core.MemberActive {
		// 恢复成员访问时，禁用前取得的登录会话不得复活。
		s.expireSessionsLocked(record.KeyDigest)
	}
	return record.Member.Clone(), nil
}

func (s *MemberStore) RotateKey(id string, models core.MemberModels) (core.Member, string, error) {
	if !models.Valid() {
		return core.Member{}, "", core.ErrMemberModels
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	record, err := s.mutableMemberLocked(id)
	if err != nil {
		return core.Member{}, "", err
	}
	key := newMemberKey()
	previous := record.KeyDigest
	record.KeyDigest = memberKeyDigest(key)
	record.AllowedModels = slices.Clone(models)
	if err := s.replaceLocked(record); err != nil {
		return core.Member{}, "", err
	}
	s.expireSessionsLocked(previous)
	return record.Member.Clone(), key, nil
}

func (s *MemberStore) mutableMemberLocked(id string) (memberRecord, error) {
	if s.snapshot == nil {
		return memberRecord{}, ErrMemberStoreUnavailable
	}
	index, found := s.snapshot.byID[id]
	if !found {
		return memberRecord{}, ErrMemberNotFound
	}
	record := s.snapshot.records[index]
	if record.Status == core.MemberRevoked {
		return memberRecord{}, ErrMemberRevoked
	}
	return record, nil
}

func (s *MemberStore) replaceLocked(record memberRecord) error {
	records := slices.Clone(s.snapshot.records)
	records[s.snapshot.byID[record.ID]] = record
	return s.commitLocked(records)
}

func (s *MemberStore) commitLocked(records []memberRecord) error {
	snapshot, err := indexMembers(records)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(memberFileData{Version: memberFileVersion, Members: records})
	if err != nil || writeStateFile(s.path, raw, false) != nil {
		return ErrMemberStoreUnavailable
	}
	s.snapshot = snapshot
	return nil
}

func indexMembers(records []memberRecord) (*memberSnapshot, error) {
	if len(records) > maxMembers {
		return nil, ErrMemberStoreUnavailable
	}
	snapshot := &memberSnapshot{
		records: records, byID: make(map[string]int, len(records)),
		byKey: make(map[string]core.Member, len(records)), byScope: make(map[string]core.Member, len(records)),
	}
	for index, record := range records {
		id, ok := strings.CutPrefix(record.ID, memberIDPrefix)
		if !ok || !validMemberHex(id, 16) || !validMemberHex(record.KeyDigest, sha256.Size) ||
			!validMemberStatus(record.Status) || !validMemberName(record.DisplayName) || !record.AllowedModels.Valid() ||
			strings.TrimSpace(record.DisplayName) != record.DisplayName {
			return nil, ErrMemberStoreUnavailable
		}
		if _, found := snapshot.byID[record.ID]; found {
			return nil, ErrMemberStoreUnavailable
		}
		if _, found := snapshot.byKey[record.KeyDigest]; found {
			return nil, ErrMemberStoreUnavailable
		}
		for _, previous := range records[:index] {
			if strings.EqualFold(previous.DisplayName, record.DisplayName) {
				return nil, ErrMemberStoreUnavailable
			}
		}
		snapshot.byID[record.ID] = index
		snapshot.byKey[record.KeyDigest] = record.Member
		snapshot.byScope[core.MemberCallerScope(record.ID)] = record.Member
	}
	return snapshot, nil
}

func validMemberStatus(status core.MemberStatus) bool {
	return status == core.MemberActive || status == core.MemberDisabled || status == core.MemberRevoked
}

func validMemberName(name string) bool {
	return name != "" && utf8.ValidString(name) && utf8.RuneCountInString(name) <= maxMemberName &&
		strings.IndexFunc(name, unicode.IsControl) == -1
}

func validMemberHex(value string, size int) bool {
	if len(value) != size*2 || strings.ToLower(value) != value {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}

func randomMemberBytes(size int) []byte {
	bytes := make([]byte, size)
	// 自 Go 1.24 起 crypto/rand.Read 在成功返回时保证填满缓冲区。
	_, _ = rand.Read(bytes)
	return bytes
}

func newMemberKey() string {
	return core.MemberKeyPrefix + hex.EncodeToString(randomMemberBytes(32))
}

func memberKeyDigest(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:])
}
