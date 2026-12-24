package state

import (
	"encoding/hex"
	"errors"
	"strings"
	"time"

	"freetier2api-plugin/internal/core"
)

const (
	MemberSessionTTL     = 15 * time.Minute
	maxSessionsPerMember = 8
)

var ErrVerificationReplay = errors.New("请勿重复提交验证请求")

// 会话只活在本实例的内存中。每次按当前凭证摘要重新取成员，不复制一份长期有效的权限。
type memberSession struct {
	keyDigest        string
	expires          time.Time
	lastVerification uint64
}

func (s *MemberStore) Login(key string, now time.Time) (core.Member, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.snapshot == nil {
		return core.Member{}, "", ErrMemberStoreUnavailable
	}
	digest := memberKeyDigest(key)
	member, ok := s.snapshot.byKey[digest]
	if !ok || !strings.HasPrefix(key, core.MemberKeyPrefix) {
		return core.Member{}, "", ErrMemberNotFound
	}
	if member.Status != core.MemberActive {
		return member.Clone(), "", nil
	}
	if s.sessions == nil {
		s.sessions = make(map[string]memberSession)
	}
	var count int
	var oldest string
	for id, item := range s.sessions {
		if !now.Before(item.expires) {
			delete(s.sessions, id)
		} else if item.keyDigest == digest {
			count++
			if oldest == "" || item.expires.Before(s.sessions[oldest].expires) {
				oldest = id
			}
		}
	}
	if count >= maxSessionsPerMember {
		delete(s.sessions, oldest)
	}
	token := core.MemberSessionPrefix + hex.EncodeToString(randomMemberBytes(32))
	s.sessions[memberKeyDigest(token)] = memberSession{keyDigest: digest, expires: now.Add(MemberSessionTTL)}
	return member.Clone(), token, nil
}

// Session 每次检查有效期、轮换和当前状态。验证序号由本次登录从 1 递增，
// 防止浏览器或中间代理重发同一个 GET 时重复消耗额度。
func (s *MemberStore) Session(token string, now time.Time, verification uint64) (core.Member, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.snapshot == nil {
		return core.Member{}, ErrMemberStoreUnavailable
	}
	id := memberKeyDigest(token)
	item, exists := s.sessions[id]
	member, found := s.snapshot.byKey[item.keyDigest]
	if !exists || !found || !now.Before(item.expires) {
		delete(s.sessions, id)
		return core.Member{}, ErrMemberNotFound
	}
	if verification != 0 && member.Status == core.MemberActive {
		if verification <= item.lastVerification {
			return core.Member{}, ErrVerificationReplay
		}
		item.lastVerification = verification
		s.sessions[id] = item
	}
	return member.Clone(), nil
}

func (s *MemberStore) Logout(token string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.sessions, memberKeyDigest(token))
}

func (s *MemberStore) expireSessionsLocked(digest string) {
	for id, item := range s.sessions {
		if item.keyDigest == digest {
			delete(s.sessions, id)
		}
	}
}

// ClearSessions 关闭成员功能时结束登录，即使之后切回同一个目录也需重新登录。
func (s *MemberStore) ClearSessions() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sessions = nil
}
