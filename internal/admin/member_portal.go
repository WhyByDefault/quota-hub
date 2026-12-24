package admin

import (
	"context"
	"embed"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"freetier2api-plugin/cpasdk/pluginapi"
	"freetier2api-plugin/internal/core"
	"freetier2api-plugin/internal/hostbridge"
	"freetier2api-plugin/internal/state"
)

//go:embed memberweb
var memberWeb embed.FS

var connectionAssets = []struct {
	path, file, contentType string
}{
	{"/connect", "index.html", "text/html; charset=utf-8"},
	{"/connect.js", "connect.js", "text/javascript; charset=utf-8"},
	{"/connect.css", "connect.css", "text/css; charset=utf-8"},
	{"/connect.license.txt", "LICENSE-react.txt", "text/plain; charset=utf-8"},
}

var connectionActions = []string{"login", "me", "export", "verify", "logout"}

// 管理资源只展示登录外壳，显式携带成员凭证的请求不返回控制台。
// 所有管理 API 仍由 CPA 管理中间件鉴权。
func carriesMemberCredential(headers http.Header) bool {
	for _, name := range []string{"Authorization", "X-Api-Key", "X-Goog-Api-Key", "X-Management-Key"} {
		for _, value := range headers.Values(name) {
			for _, field := range strings.Fields(value) {
				if strings.HasPrefix(field, core.MemberKeyPrefix) || strings.HasPrefix(field, core.MemberSessionPrefix) {
					return true
				}
			}
		}
	}
	return false
}

func connectionResources() []pluginapi.ResourceRoute {
	var routes []pluginapi.ResourceRoute
	for _, asset := range connectionAssets {
		routes = append(routes, pluginapi.ResourceRoute{Path: asset.path})
	}
	routes[0].Menu, routes[0].Description = "Quota Hub", "成员客户端接入"
	for _, action := range connectionActions {
		routes = append(routes, pluginapi.ResourceRoute{Path: "/connect/" + action})
	}
	return routes
}

func connectionError(status int, code string) pluginapi.ManagementResponse {
	return memberResponse(status, map[string]any{"ok": false, "code": code})
}

func connectionIdentityError(member core.Member, err error, login bool) pluginapi.ManagementResponse {
	switch {
	case errors.Is(err, state.ErrMemberNotFound):
		if login {
			return connectionError(http.StatusUnauthorized, "invalid_key")
		}
		return connectionError(http.StatusUnauthorized, "session_expired")
	case errors.Is(err, state.ErrVerificationReplay):
		return connectionError(http.StatusTooManyRequests, "rate_limited")
	case err != nil:
		return connectionError(http.StatusServiceUnavailable, "unavailable")
	case member.Status == core.MemberDisabled:
		return connectionError(http.StatusForbidden, "disabled")
	case member.Status == core.MemberRevoked:
		return connectionError(http.StatusForbidden, "revoked")
	default:
		return connectionError(http.StatusUnauthorized, "session_expired")
	}
}

func (s *Service) handleConnection(req pluginapi.ManagementRequest, callbackID string) pluginapi.ManagementResponse {
	prefix := "/v0/resource/plugins/" + s.deps.Identity().ID
	route := strings.TrimPrefix(req.Path, prefix)
	for _, asset := range connectionAssets {
		if route != asset.path {
			continue
		}
		data, err := memberWeb.ReadFile("memberweb/" + asset.file)
		if err != nil {
			return connectionError(http.StatusServiceUnavailable, "unavailable")
		}
		response := HTMLResponse(http.StatusOK, data)
		response.Headers.Set("Content-Type", asset.contentType)
		response.Headers.Set("X-Content-Type-Options", "nosniff")
		response.Headers.Set("Referrer-Policy", "no-referrer")
		response.Headers.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'self'")
		return response
	}
	action, ok := strings.CutPrefix(route, "/connect/")
	if !ok || !slices.Contains(connectionActions, action) {
		return connectionError(http.StatusNotFound, "not_found")
	}
	store, supported := s.deps.Members()
	if !supported || !s.deps.Config().MembersEnabled || store == nil {
		return connectionError(http.StatusServiceUnavailable, "unavailable")
	}
	if site := req.Headers.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" {
		return connectionError(http.StatusForbidden, "forbidden")
	}
	for key, values := range req.Query {
		if len(values) != 1 || (action != "export" && action != "verify") ||
			(key != "client" && key != "model" && (action != "export" || key != "lang")) {
			return connectionError(http.StatusBadRequest, "bad_request")
		}
	}
	// 只认一个 Authorization，永远不从 URL、Cookie、管理请求头或成员 ID 选身份。
	scheme, token, present := strings.Cut(req.Headers.Get("Authorization"), " ")
	if !present || !strings.EqualFold(scheme, "Bearer") || len(req.Headers.Values("Authorization")) != 1 ||
		len(token) > 128 || token == "" || req.Headers.Get("X-Api-Key") != "" || req.Headers.Get("X-Goog-Api-Key") != "" {
		return connectionIdentityError(core.Member{}, state.ErrMemberNotFound, action == "login")
	}
	if action == "login" {
		member, session, err := store.Login(token, time.Now())
		if err != nil || member.Status != core.MemberActive {
			return connectionIdentityError(member, err, true)
		}
		return memberResponse(http.StatusOK, map[string]any{"token": session, "expires_in": int(state.MemberSessionTTL.Seconds())})
	}
	var sequence uint64
	if action == "verify" {
		// 宿主只支持 GET 资源。显式验证头、不可重放序号与 Bearer 会话缺一不可。
		n, err := strconv.ParseUint(req.Headers.Get("X-Quota-Hub-Verify"), 10, 53)
		if err != nil || n == 0 || len(req.Headers.Values("X-Quota-Hub-Verify")) != 1 {
			return connectionError(http.StatusBadRequest, "bad_request")
		}
		sequence = n
	}
	member, err := store.Session(token, time.Now(), sequence)
	if err != nil || member.Status != core.MemberActive {
		return connectionIdentityError(member, err, false)
	}
	if action == "logout" {
		store.Logout(token)
		return memberResponse(http.StatusOK, map[string]bool{"ok": true})
	}

	client, model, language := req.Query.Get("client"), req.Query.Get("model"), req.Query.Get("lang")
	if action != "me" && (!slices.Contains([]string{"opencode", "cherry-studio", "cc-switch", "magpie", "api"}, client) ||
		(language != "" && language != "en" && language != "zh")) {
		return connectionError(http.StatusBadRequest, "bad_request")
	}
	if action != "me" && !member.Allows(model) {
		return connectionError(http.StatusForbidden, "model_unavailable")
	}
	base := req.Headers.Get("X-Quota-Hub-Base")
	if action != "verify" && (len(req.Headers.Values("X-Quota-Hub-Base")) != 1 || !validMemberBase(base, req.Headers.Get("Origin"))) {
		return connectionError(http.StatusBadRequest, "bad_request")
	}
	ctx, cancel := context.WithTimeout(req.RequestContext(), 20*time.Second)
	defer cancel()
	ctx = hostbridge.WithCallbackID(ctx, callbackID)
	verifyModel := ""
	if action == "verify" {
		verifyModel = model
	}
	models, verificationAuth, err := s.portalMemberModels(ctx, member, verifyModel)
	if err != nil {
		if action == "verify" && ctx.Err() != nil {
			return connectionError(http.StatusGatewayTimeout, "timeout")
		}
		return connectionError(http.StatusServiceUnavailable, "load_failed")
	}
	// 查询期间可能刚被撤销或换 Key。导出或执行之前再次获取身份。
	member, err = store.Session(token, time.Now(), 0)
	if err != nil || member.Status != core.MemberActive {
		return connectionIdentityError(member, err, false)
	}
	if action == "me" {
		return memberResponse(http.StatusOK, map[string]any{
			"display_name": member.DisplayName, "base_url": base, "models": models,
		})
	}
	if !slices.ContainsFunc(models, func(item MemberModel) bool { return item.ID == model }) {
		return connectionError(http.StatusForbidden, "model_unavailable")
	}
	if action == "verify" {
		if !member.Allows(model) {
			return connectionError(http.StatusForbidden, "model_unavailable")
		}
		if verificationAuth == "" {
			return connectionError(http.StatusUnprocessableEntity, "manual_verification")
		}
		result := s.verifyMember(ctx, member, model, verificationAuth, func() bool {
			latest, err := store.Session(token, time.Now(), 0)
			return err == nil && latest.ID == member.ID && latest.Allows(model)
		})
		latest, err := store.Session(token, time.Now(), 0)
		if err != nil || latest.Status != core.MemberActive {
			return connectionIdentityError(latest, err, false)
		}
		return result
	}
	snippet, ok := buildMemberSnippet(client, model, base, language, models)
	if !ok {
		return connectionError(http.StatusBadRequest, "bad_request")
	}
	return memberResponse(http.StatusOK, snippet)
}
