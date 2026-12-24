package core

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

type MemberStatus string

const (
	MemberActive   MemberStatus = "active"
	MemberDisabled MemberStatus = "disabled"
	MemberRevoked  MemberStatus = "revoked"

	MemberKeyPrefix     = "qh-member-"
	MemberSessionPrefix = "qh-session-"
)

// Member 是管理员接口和调用归因可以使用的成员资料。
type Member struct {
	ID            string       `json:"id"`
	DisplayName   string       `json:"display_name"`
	Status        MemberStatus `json:"status"`
	AllowedModels MemberModels `json:"allowed_models,omitzero"`
}

// MemberModels 的 nil 表示沿用全部启用模型，非 nil 空切片明确拒绝所有模型。
// 使用 omitzero 保留 []，避免重启或重新签发时意外放宽权限。
type MemberModels []string

var ErrMemberModels = errors.New("模型授权须为不重复的模型 ID 数组，最多 128 项，每项最多 256 字节")

func (models *MemberModels) UnmarshalJSON(raw []byte) error {
	var ids []string
	if json.Unmarshal(raw, &ids) != nil || ids == nil || !MemberModels(ids).Valid() {
		return ErrMemberModels
	}
	*models = ids
	return nil
}

func (models MemberModels) Valid() bool {
	if len(models) > 128 {
		return false
	}
	seen := make(map[string]bool, len(models))
	for _, id := range models {
		if !MemberModelID(id) || seen[id] {
			return false
		}
		seen[id] = true
	}
	return true
}

// MemberModelID 排除无法安全写入客户端的变量、列表分隔符和凭证。
func MemberModelID(id string) bool {
	return len(id) <= 256 && utf8.ValidString(id) && !strings.Contains(id, MemberKeyPrefix) && !strings.Contains(id, MemberSessionPrefix) &&
		!strings.ContainsRune(id, utf8.RuneError) && ClientAliasSafe(id)
}

func ClientAliasSafe(alias string) bool {
	return alias != "" && !strings.ContainsAny(alias, ",{}") && strings.IndexFunc(alias, func(char rune) bool {
		return unicode.IsSpace(char) || unicode.IsControl(char)
	}) < 0
}

func (m Member) Allows(id string) bool {
	return m.Status == MemberActive && MemberModelID(id) &&
		(m.AllowedModels == nil || slices.Contains(m.AllowedModels, id))
}

func (m Member) Clone() Member {
	m.AllowedModels = slices.Clone(m.AllowedModels)
	return m
}

// MemberCallerScope 对齐 CPA v8.1.27 的 session.CallerScope。鉴权时提供的
// Principal 是成员 ID，因此重新签发凭证不会改变宿主产生的 scope。
func MemberCallerScope(id string) string {
	sum := sha256.Sum256([]byte("cli-proxy-api:caller-scope:v1\x00" + id))
	return hex.EncodeToString(sum[:])
}

// DecodeMemberFields 对成员写入请求和本地状态使用相同的严格字段检查。
// 消费调用者提供的字段表，拒绝重复键和未知键，防止错拼的授权被当作未设限。
func DecodeMemberFields(raw []byte, fields map[string]any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	start, err := dec.Token()
	if err != nil || start != json.Delim('{') {
		return errors.New("成员请求必须是对象")
	}
	for dec.More() {
		key, err := dec.Token()
		name, ok := key.(string)
		if err != nil || !ok || fields[name] == nil {
			return errors.New("成员请求字段无效")
		}
		if err := dec.Decode(fields[name]); err != nil {
			return err
		}
		delete(fields, name)
	}
	if _, err := dec.Token(); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF {
		return errors.New("成员请求存在多余内容")
	}
	return nil
}
