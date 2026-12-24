package app

import (
	"net/http"
	"strings"

	"freetier2api-plugin/cpasdk/pluginapi"
	"freetier2api-plugin/internal/core"
)

func supportsMemberAuth(hostSchema uint32) bool {
	// 成员功能只在已验证的 CPA v8.1.27（Schema 13）及兼容版本启用。
	return hostSchema >= 13
}

func (a *App) handleMemberAuthenticate(request []byte) ([]byte, error) {
	var rpc pluginapi.FrontendAuthRequest
	if decodeRequest(request, &rpc) != nil {
		return core.OKEnvelope(memberAuthDenied(http.StatusBadRequest, "Invalid authentication request"))
	}
	key, handled := memberRequestKey(rpc)
	if !handled {
		// 由 CPA 的其他提供者继续处理原有代理凭证。
		return core.OKEnvelope(pluginapi.FrontendAuthResponse{})
	}
	if key == "" || !a.Config().MembersEnabled || !supportsMemberAuth(a.hostSchema.Load()) {
		return core.OKEnvelope(memberAuthDenied(http.StatusUnauthorized, "Invalid member credential"))
	}
	member, found, err := a.members.Authenticate(key)
	switch {
	case err != nil:
		return core.OKEnvelope(memberAuthDenied(http.StatusServiceUnavailable, "Member authentication unavailable"))
	case !found:
		return core.OKEnvelope(memberAuthDenied(http.StatusUnauthorized, "Invalid member credential"))
	case member.Status != core.MemberActive:
		return core.OKEnvelope(memberAuthDenied(http.StatusForbidden, "Member access is disabled or revoked"))
	default:
		return core.OKEnvelope(pluginapi.FrontendAuthResponse{Authenticated: true, Principal: member.ID})
	}
}

func memberAuthDenied(status int, message string) pluginapi.FrontendAuthResponse {
	return pluginapi.FrontendAuthResponse{DenyStatusCode: status, DenyMessage: message}
}

// memberRequestKey 只接受请求头里的成员凭证。URL 可能被宿主或代理记录。
func memberRequestKey(rpc pluginapi.FrontendAuthRequest) (string, bool) {
	for _, name := range []string{"key", "auth_token"} {
		for _, value := range rpc.Query[name] {
			if strings.HasPrefix(strings.TrimSpace(value), core.MemberKeyPrefix) {
				return "", true
			}
		}
	}
	var key string
	for _, name := range []string{"Authorization", "X-Api-Key", "X-Goog-Api-Key"} {
		for _, header := range rpc.Headers.Values(name) {
			value := strings.TrimSpace(header)
			if name == "Authorization" {
				scheme, credential, ok := strings.Cut(value, " ")
				if !ok || !strings.EqualFold(scheme, "Bearer") {
					continue
				}
				value = strings.TrimSpace(credential)
			}
			if !strings.HasPrefix(value, core.MemberKeyPrefix) {
				continue
			}
			if key != "" && value != key {
				return "", true
			}
			key = value
		}
	}
	return key, key != ""
}
