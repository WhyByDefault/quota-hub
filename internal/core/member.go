package core

import (
	"crypto/sha256"
	"encoding/hex"
)

type MemberStatus string

const (
	MemberActive   MemberStatus = "active"
	MemberDisabled MemberStatus = "disabled"
	MemberRevoked  MemberStatus = "revoked"

	MemberKeyPrefix = "qh-member-"
)

// Member 是管理员接口和调用归因可以使用的成员资料。
type Member struct {
	ID          string       `json:"id"`
	DisplayName string       `json:"display_name"`
	Status      MemberStatus `json:"status"`
}

// MemberCallerScope 对齐 CPA v8.1.27 的 session.CallerScope。鉴权时提供的
// Principal 是成员 ID，因此重新签发凭证不会改变宿主产生的 scope。
func MemberCallerScope(id string) string {
	sum := sha256.Sum256([]byte("cli-proxy-api:caller-scope:v1\x00" + id))
	return hex.EncodeToString(sum[:])
}
