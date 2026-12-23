package tests

import (
	"encoding/json"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"freetier2api-plugin/cpasdk/pluginabi"
	"freetier2api-plugin/cpasdk/pluginapi"
)

func TestModelProfileManagementFlow(t *testing.T) {
	host := installFakeHost(t)
	setupTestPlugin(t)
	host.addAccount("1", "cn-account", sampleCredentialJSON("cn", "profile-fixture"))
	var refreshed atomic.Bool
	host.setUpstream(func(method, url, body string) fakeUpstreamResponse {
		if !strings.Contains(url, "/v3/config") {
			return fakeUpstreamResponse{Status: http.StatusNotFound}
		}
		modelID := "auto-chat"
		if refreshed.Load() {
			modelID = "auto-new"
		}
		return fakeUpstreamResponse{Status: http.StatusOK, Body: `{"code":0,"data":{"models":[{"id":"` + modelID + `","name":"Fixture"}]}}`}
	})

	call := func(action string, body any, status int) []byte {
		t.Helper()
		resp := managementCallWithBody(t, "POST", "/models/profiles/"+action, body)
		if resp.StatusCode != status {
			t.Fatalf("%s = %d, want %d: %s", action, resp.StatusCode, status, resp.Body)
		}
		return resp.Body
	}
	body := map[string]string{"profile": "balanced"}
	preview := func(wantRollback bool) string {
		t.Helper()
		var payload struct {
			CanRollback bool `json:"can_rollback"`
			Diff        struct {
				ID       string `json:"preview_id"`
				Disabled int    `json:"disabled"`
			}
		}
		if err := json.Unmarshal(call("preview", body, http.StatusOK), &payload); err != nil || payload.Diff.Disabled != 1 || payload.CanRollback != wantRollback {
			t.Fatalf("预览应停用一项：%+v %v", payload, err)
		}
		return payload.Diff.ID
	}
	if resp := managementCall(t, "POST", "/models/refresh"); resp.StatusCode != http.StatusOK {
		t.Fatalf("刷新模型失败：%s", resp.Body)
	}
	body["preview_id"] = preview(false)
	if len(testApp.SnapshotState().DisabledModels) != 0 {
		t.Fatal("预览写入了状态")
	}
	refreshed.Store(true)
	if resp := managementCall(t, "POST", "/models/refresh"); resp.StatusCode != http.StatusOK {
		t.Fatalf("再次刷新失败：%s", resp.Body)
	}
	call("apply", body, http.StatusConflict)
	body["preview_id"] = preview(false)
	checkRollback := func(raw []byte, want bool) {
		t.Helper()
		var payload struct {
			CanRollback *bool `json:"can_rollback"`
		}
		if err := json.Unmarshal(raw, &payload); err != nil || payload.CanRollback == nil || *payload.CanRollback != want {
			t.Fatalf("can_rollback 应为 %t：%s", want, raw)
		}
	}
	checkRollback(call("apply", body, http.StatusOK), true)
	checkRollback(call("preview", body, http.StatusOK), true)
	applied := testApp.SnapshotState()
	if len(applied.DisabledModels) != 1 || applied.DisabledModels[0] != "workbuddycn:auto-new" || !applied.RestartPending {
		t.Fatalf("应用结果不符：%v，待重载=%t", applied.DisabledModels, applied.RestartPending)
	}
	publicModels := func() []pluginapi.ModelInfo {
		t.Helper()
		raw := callMethod(t, pluginabi.MethodModelStatic, map[string]string{"host_callback_id": testCallbackID})
		var response pluginapi.ModelResponse
		if err := json.Unmarshal(raw, &response); err != nil {
			t.Fatal(err)
		}
		return response.Models
	}
	if models := publicModels(); len(models) != 0 {
		t.Fatalf("停用模型仍注册：%v", models)
	}
	checkRollback(call("rollback", nil, http.StatusOK), false)
	call("rollback", nil, http.StatusConflict)
	rolled := testApp.SnapshotState()
	if len(rolled.DisabledModels) != 0 || len(rolled.Models) == 0 || !rolled.RestartPending {
		t.Fatalf("回滚结果不符：%v，缓存 %d 条，待重载=%t", rolled.DisabledModels, len(rolled.Models), rolled.RestartPending)
	}
	if models := publicModels(); len(models) != 1 || models[0].ID != "workbuddycn-auto-new" {
		t.Fatalf("回滚后模型未恢复：%v", models)
	}
}
