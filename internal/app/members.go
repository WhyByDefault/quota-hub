package app

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"freetier2api-plugin/cpasdk/pluginapi"
	"freetier2api-plugin/internal/admin"
	"freetier2api-plugin/internal/core"
	"freetier2api-plugin/internal/hostbridge"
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
	case !memberProxyRoute(rpc.Method, rpc.Path):
		return core.OKEnvelope(memberAuthDenied(http.StatusForbidden, "This endpoint is unavailable to members"))
	}
	if rpc.Method == http.MethodPost {
		// CPA 的部分兼容入口会重建请求 JSON。先在认证时校验转换前的模型字段。
		body := rpc.DecodedBody
		if len(body) == 0 {
			body = rpc.Body
		}
		if len(body) != 0 && validateMemberModelBody(body) == nil {
			return core.OKEnvelope(memberAuthDenied(http.StatusBadRequest, ambiguousMemberModel))
		}
	}
	return core.OKEnvelope(pluginapi.FrontendAuthResponse{Authenticated: true, Principal: member.ID})
}

// 成员只进入 CPA 经过模型拦截的路径，避免其他目录、隧道和 WebSocket 旁路绕过授权。
func memberProxyRoute(method, path string) bool {
	if method == http.MethodGet {
		return path == "/v1/models" || strings.HasPrefix(path, "/v1/models/")
	}
	if method != http.MethodPost {
		return false
	}
	switch path {
	case "/v1/chat/completions", "/v1/completions", "/v1/messages", "/v1/messages/count_tokens",
		"/v1/responses", "/v1/responses/compact", "/backend-api/codex/responses", "/backend-api/codex/responses/compact":
		return true
	}
	return strings.HasPrefix(path, "/v1beta/models/") && (strings.HasSuffix(path, ":generateContent") ||
		strings.HasSuffix(path, ":streamGenerateContent") || strings.HasSuffix(path, ":countTokens"))
}

// CPA v8.1.27 向代理拦截器和执行器传入 caller scope 及原始请求头。
// 每次同时核对这两项，避免认证后发生轮换或套用另一成员的授权。
// 返回值的第二项区分成员请求和原生代理请求。成员身份不完整时必须拒绝。
func (a *App) memberForRequest(scope string, headers http.Header) (core.Member, bool) {
	key, sent := memberRequestKey(pluginapi.FrontendAuthRequest{Headers: headers})
	member, known := a.members.ResolveProxyMember(scope, key)
	if !a.Config().MembersEnabled {
		member = core.Member{}
	}
	return member, known || sent
}

func memberExecutionDenied() error {
	return core.NewPluginError("permission_error", "Member model access unavailable", http.StatusForbidden)
}

func memberVerificationTimeout() error {
	return core.NewPluginError("timeout", "Member verification expired", http.StatusGatewayTimeout)
}

func (a *App) prepareMemberExecution(p *preparedExecution) (map[string]json.RawMessage, error) {
	rpc := &p.rpc
	scope, _ := rpc.Metadata[pluginapi.CallerScopeMetadataKey].(string)
	p.ctx = hostbridge.WithCallbackID(context.Background(), rpc.HostCallbackID)
	if strings.HasPrefix(scope, admin.MemberVerificationScopePrefix) {
		if rpc.Stream || rpc.StreamID != "" || rpc.AuthProvider != providerKey {
			return nil, memberExecutionDenied()
		}
		check := a.admin.ClaimMemberVerification(scope, rpc.Model, rpc.AuthID)
		if check == nil {
			return nil, memberExecutionDenied()
		}
		p.verification = check
		ctx := hostbridge.WithCallbackID(check.Context, rpc.HostCallbackID)
		p.ctx = ctx
		p.admit = func() error {
			if ctx.Err() != nil {
				return memberVerificationTimeout()
			}
			if !a.Config().MembersEnabled || !check.Allowed() {
				return memberExecutionDenied()
			}
			return nil
		}
		return nil, p.admit()
	}

	member, handled := a.memberForRequest(scope, rpc.Headers)
	if !handled {
		return nil, nil
	}
	requested, _ := rpc.Metadata["requested_model"].(string)
	if !member.Allows(requested) || rpc.Model != requested || rpc.AuthProvider != providerKey {
		return nil, memberExecutionDenied()
	}
	originalHeaders := rpc.Headers
	p.admit = func() error {
		current, _ := a.memberForRequest(scope, originalHeaders)
		if !current.Allows(requested) {
			return memberExecutionDenied()
		}
		return nil
	}
	rpc.Headers = rpc.Headers.Clone()
	for _, name := range []string{"Authorization", "X-Api-Key", "X-Goog-Api-Key"} {
		rpc.Headers.Del(name)
	}

	// 先核对原始输入，再核对 CPA 转换后的请求体。转换可能已经改写 model，
	// 因此最终由已授权的执行模型覆盖，同时保留 JSON 数字的精度。
	if len(rpc.OriginalRequest) != 0 && !bytes.Equal(rpc.Payload, rpc.OriginalRequest) {
		if validateMemberModelBody(rpc.OriginalRequest) == nil {
			return nil, invalidMemberModelBody()
		}
	}
	body := validateMemberModelBody(rpc.Payload)
	if body == nil {
		return nil, invalidMemberModelBody()
	}
	return body, nil
}

func invalidMemberModelBody() error {
	return core.NewPluginError("invalid_request", ambiguousMemberModel, http.StatusBadRequest)
}

const ambiguousMemberModel = "Invalid or ambiguous model field"

// validateMemberModelBody 只允许一个规范的顶层 model，拒绝会被适配器或
// 原样转发的网关解释为另一模型的顶层字段。工具参数中同名字段不参与路由。
func validateMemberModelBody(raw []byte) map[string]json.RawMessage {
	dec := json.NewDecoder(bytes.NewReader(raw))
	start, err := dec.Token()
	if err != nil || start != json.Delim('{') {
		return nil
	}
	fields := make(map[string]json.RawMessage)
	for dec.More() {
		token, err := dec.Token()
		name, ok := token.(string)
		if err != nil || !ok {
			return nil
		}
		var value json.RawMessage
		if dec.Decode(&value) != nil {
			return nil
		}
		switch strings.ToLower(strings.ReplaceAll(name, "_", "")) {
		case "model":
			if name != "model" || fields[name] != nil || value[0] != '"' {
				return nil
			}
		case "modelid", "modelname", "modelconfig", "configname":
			return nil
		}
		fields[name] = value
	}
	if _, err := dec.Token(); err != nil {
		return nil
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil
	}
	return fields
}

// CPA 在模型列表与单模型查询中都会先调用此钩子，然后才按 ID 做详情筛选。
// 只返回成员目录的允许字段，宿主回调失败时用空清单覆盖原响应。
func (a *App) handleMemberModelList(request []byte) ([]byte, error) {
	var response pluginapi.ResponseInterceptResponse
	if bytes.HasPrefix(request, []byte(`{"Kind":"execution"`)) || bytes.HasPrefix(request, []byte(`{"Kind":"count_tokens"`)) {
		return core.OKEnvelope(response)
	}
	var rpc struct {
		Kind           string
		RequestHeaders http.Header
		Metadata       map[string]any
		HostCallbackID string `json:"host_callback_id"`
	}
	if decodeRequest(request, &rpc) != nil {
		return core.OKEnvelope(emptyMemberCatalog())
	}
	if rpc.Kind != pluginapi.ResponseInterceptKindModelList {
		return core.OKEnvelope(response)
	}
	scope, _ := rpc.Metadata[pluginapi.CallerScopeMetadataKey].(string)
	provider, _ := rpc.Metadata["access_provider"].(string)
	member, handled := a.memberForRequest(scope, rpc.RequestHeaders)
	if !handled && provider != "plugin:"+pluginID+":members" {
		return core.OKEnvelope(response)
	}
	response = emptyMemberCatalog()
	if member.Status != core.MemberActive {
		return core.OKEnvelope(response)
	}
	models, err := a.admin.MemberModels(hostbridge.WithCallbackID(context.Background(), rpc.HostCallbackID), member)
	if err != nil {
		return core.OKEnvelope(response)
	}
	// 查询期间可能禁用或轮换，按最新权限再次收窄。
	current, _ := a.memberForRequest(scope, rpc.RequestHeaders)
	data := make([]map[string]string, 0, len(models))
	for _, model := range models {
		if !current.Allows(model.ID) {
			continue
		}
		data = append(data, map[string]string{"id": model.ID, "object": "model", "owned_by": providerKey})
	}
	response.Body, _ = json.Marshal(map[string]any{"object": "list", "data": data})
	return core.OKEnvelope(response)
}

func emptyMemberCatalog() pluginapi.ResponseInterceptResponse {
	return pluginapi.ResponseInterceptResponse{
		Headers: http.Header{"Cache-Control": {"no-store"}}, ClearHeaders: []string{"Content-Length"},
		Body: []byte(`{"object":"list","data":[]}`),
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
