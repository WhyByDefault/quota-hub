package admin

import (
	"errors"
	"net/http"
	"strings"

	"freetier2api-plugin/cpasdk/pluginapi"
	"freetier2api-plugin/internal/core"
	"freetier2api-plugin/internal/state"
)

func (s *Service) handleMembers(req pluginapi.ManagementRequest, action string) pluginapi.ManagementResponse {
	store, supported := s.deps.Members()
	if !supported {
		return memberError(http.StatusServiceUnavailable, "成员管理需要 CPA v8.1.27 或兼容版本")
	}
	if !s.deps.Config().MembersEnabled {
		return memberError(http.StatusServiceUnavailable, "成员管理未启用，请在插件配置中设置 members_enabled: true")
	}
	if store == nil {
		return memberStoreError(state.ErrMemberStoreUnavailable)
	}
	if action == "list" {
		members, err := store.List()
		if err != nil {
			return memberStoreError(err)
		}
		return memberResponse(http.StatusOK, map[string]any{"members": members})
	}
	if len(req.Body) > 4096 {
		return memberError(http.StatusRequestEntityTooLarge, "成员请求体过长")
	}
	switch action {
	case "invite":
		body, err := decodeRequest[struct {
			DisplayName string `json:"display_name"`
		}](req.Body)
		if err != nil {
			return memberError(http.StatusBadRequest, "请求体解析失败，请检查 JSON 格式")
		}
		member, key, err := store.Invite(body.DisplayName)
		if err != nil {
			return memberStoreError(err)
		}
		return memberResponse(http.StatusCreated, map[string]any{"member": member, "api_key": key})
	case "status", "rotate":
		body, err := decodeRequest[struct {
			ID     string            `json:"id"`
			Status core.MemberStatus `json:"status"`
		}](req.Body)
		if err != nil {
			return memberError(http.StatusBadRequest, "请求体解析失败，请检查 JSON 格式")
		}
		if strings.TrimSpace(body.ID) == "" {
			return memberError(http.StatusBadRequest, "请提供成员 ID")
		}
		if action == "rotate" {
			member, key, err := store.RotateKey(body.ID)
			if err != nil {
				return memberStoreError(err)
			}
			return memberResponse(http.StatusOK, map[string]any{"member": member, "api_key": key})
		}
		member, err := store.SetStatus(body.ID, body.Status)
		if err != nil {
			return memberStoreError(err)
		}
		return memberResponse(http.StatusOK, map[string]any{"member": member})
	default:
		return memberError(http.StatusNotFound, "未找到成员管理操作")
	}
}

func memberStoreError(err error) pluginapi.ManagementResponse {
	switch {
	case errors.Is(err, state.ErrMemberName), errors.Is(err, state.ErrMemberStatus):
		return memberError(http.StatusBadRequest, err.Error())
	case errors.Is(err, state.ErrMemberNotFound):
		return memberError(http.StatusNotFound, err.Error())
	case errors.Is(err, state.ErrMemberDuplicate), errors.Is(err, state.ErrMemberRevoked), errors.Is(err, state.ErrMemberLimit):
		return memberError(http.StatusConflict, err.Error())
	default:
		return memberError(http.StatusServiceUnavailable, "成员状态暂不可用，请检查状态目录后重试")
	}
}

func memberError(status int, message string) pluginapi.ManagementResponse {
	return memberResponse(status, map[string]any{"ok": false, "error": message})
}

func memberResponse(status int, payload any) pluginapi.ManagementResponse {
	response := JSONResponse(status, payload)
	response.Headers.Set("Cache-Control", "no-store")
	return response
}
