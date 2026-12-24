package admin

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"freetier2api-plugin/cpasdk/pluginapi"
	"freetier2api-plugin/internal/core"
	"freetier2api-plugin/internal/state"
)

func TestMembersManagementRoutes(t *testing.T) {
	deps := newStubDeps(t)
	service := newServiceWithDeps(t, deps)
	call := func(method, path, body string, want int) pluginapi.ManagementResponse {
		t.Helper()
		raw, err := json.Marshal(pluginapi.ManagementRequest{Method: method, Path: path, Body: []byte(body)})
		if err != nil {
			t.Fatal(err)
		}
		raw, err = service.Handle(raw)
		if err != nil {
			t.Fatal(err)
		}
		var envelope struct{ Result pluginapi.ManagementResponse }
		if err := json.Unmarshal(raw, &envelope); err != nil {
			t.Fatal(err)
		}
		if envelope.Result.StatusCode != want {
			t.Fatalf("%s %s: HTTP %d，预期 %d", method, path, envelope.Result.StatusCode, want)
		}
		if want != http.StatusNotFound && envelope.Result.Headers.Get("Cache-Control") != "no-store" {
			t.Fatal("成员管理响应必须禁止缓存")
		}
		return envelope.Result
	}
	const members = "/v0/management/plugins/freetier/members"
	call("GET", members, "", http.StatusServiceUnavailable)
	deps.memberAuthSupported = true
	service = newServiceWithDeps(t, deps)
	call("GET", members, "", http.StatusServiceUnavailable)

	deps.cfg.MembersEnabled = true
	deps.members = &state.MemberStore{}
	if err := deps.members.Configure(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	service = newServiceWithDeps(t, deps)
	registration := service.Registration()
	if slices.ContainsFunc(registration.Resources, func(route pluginapi.ResourceRoute) bool {
		return strings.Contains(route.Path, "members")
	}) {
		t.Fatal("成员接口不得注册为公开资源")
	}
	for _, endpoint := range []string{"/members", "/members/status", "/members/rotate"} {
		call("POST", "/v0/resource/plugins/freetier"+endpoint, `{"display_name":"Alice","id":"missing","status":"revoked"}`, http.StatusNotFound)
	}
	call("GET", "/v0/resource/plugins/freetier/members", "", http.StatusNotFound)
	if got := call("GET", members, "", http.StatusOK); string(got.Body) != `{"members":[]}` {
		t.Fatal("空列表 JSON 格式错误")
	}
	call("POST", members, `{"display_name":`, http.StatusBadRequest)
	call("POST", members, `{"display_name":"   "}`, http.StatusBadRequest)
	call("POST", members, `{"display_name":"`+strings.Repeat("字", 81)+`"}`, http.StatusBadRequest)
	call("POST", members, strings.Repeat(" ", 4097), http.StatusRequestEntityTooLarge)
	created := call("POST", members, `{"display_name":" Alice "}`, http.StatusCreated)
	var invite struct {
		Member core.Member
		APIKey string `json:"api_key"`
	}
	if err := json.Unmarshal(created.Body, &invite); err != nil ||
		invite.Member.ID == "" || !strings.HasPrefix(invite.APIKey, core.MemberKeyPrefix) {
		t.Fatal("签发响应不完整", err)
	}
	call("POST", members, `{"display_name":"alice"}`, http.StatusConflict)
	list := call("GET", members, "", http.StatusOK)
	if strings.Contains(string(list.Body), invite.APIKey) || strings.Contains(string(list.Body), "key_") ||
		!strings.Contains(string(list.Body), invite.Member.ID) {
		t.Fatal("列表应包含成员 ID，且省略所有凭证材料")
	}
	call("POST", members+"/status", `{"id":"missing","status":"revoked"}`, http.StatusNotFound)
	call("POST", members+"/status", `{"id":"`+invite.Member.ID+`","status":"unknown"}`, http.StatusBadRequest)
	revoke := `{"id":"` + invite.Member.ID + `","status":"revoked"}`
	call("POST", members+"/status", revoke, http.StatusOK)
	call("POST", members+"/status", revoke, http.StatusConflict)
	call("POST", members+"/rotate", `{"id":"`+invite.Member.ID+`"}`, http.StatusConflict)
}
