package admin

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"freetier2api-plugin/cpasdk/pluginabi"
	"freetier2api-plugin/cpasdk/pluginapi"
	"freetier2api-plugin/internal/core"
	"freetier2api-plugin/internal/hostbridge"
)

func TestUpstreamErrorsQueryAndRetention(t *testing.T) {
	service := newService(t)
	const authID = "synthetic-private-auth-id"
	hostbridge.Configure(func(_ string, method string, _ any) (json.RawMessage, error) {
		if method != pluginabi.MethodHostAuthList {
			t.Fatalf("诊断读取不应触达宿主方法 %s", method)
		}
		return json.RawMessage(`[{"id":"` + authID + `","provider":"freetier","status":"active","unavailable":true,"label":"synthetic-private-label"}]`), nil
	})
	t.Cleanup(func() { hostbridge.Configure(nil) })
	when := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	diagnostic, _ := core.DiagnoseExecutionError(&core.Failure{Kind: core.FailureKindRateLimit, Status: 429})
	evicted := service.RecordUpstreamError("traecn", "synthetic-private-file", authID, when, diagnostic)
	var last string
	for i := range upstreamErrorCapacity {
		last = service.RecordUpstreamError("traecn", "synthetic-private-file", authID, when.Add(time.Duration(i)*time.Second), diagnostic)
	}

	req := pluginapi.ManagementRequest{
		Method: http.MethodGet, Path: "/v0/management/plugins/freetier/upstream-errors",
	}
	query := func(id string, wantStatus int) pluginapi.ManagementResponse {
		t.Helper()
		req.Query = nil
		if id != "" {
			req.Query = url.Values{"request_id": {id}}
		}
		args, _ := json.Marshal(req)
		raw, err := service.Handle(args)
		if err != nil {
			t.Fatal(err)
		}
		var result struct{ Result pluginapi.ManagementResponse }
		if json.Unmarshal(raw, &result) != nil || result.Result.StatusCode != wantStatus ||
			result.Result.Headers.Get("Cache-Control") != "no-store" {
			t.Fatal("管理错误查询状态或缓存头不符")
		}
		if strings.Contains(string(result.Result.Body), "synthetic-private") {
			t.Fatal("管理诊断泄露了账号信息")
		}
		return result.Result
	}
	records := func(res pluginapi.ManagementResponse) []upstreamErrorRecord {
		t.Helper()
		var body struct {
			SchemaVersion int                   `json:"schema_version"`
			Records       []upstreamErrorRecord `json:"records"`
		}
		if json.Unmarshal(res.Body, &body) != nil || body.SchemaVersion != 1 || body.Records == nil {
			t.Fatal("诊断响应缺少 schema_version 或 records 数组")
		}
		return body.Records
	}
	all := records(query("", 200))
	if len(all) != upstreamErrorCapacity || all[0].RequestID != last || all[0].Health != "unavailable" {
		t.Fatal("记录上限、顺序或当前状态不符")
	}
	if len(records(query(last, 200))) != 1 || len(records(query(evicted, 200))) != 0 {
		t.Fatal("关联号查询未正确匹配现存记录")
	}
	query("synthetic-private-invalid", 400)

	req.Headers = http.Header{"Authorization": {"Bearer " + core.MemberKeyPrefix + "synthetic-fixture"}}
	query(last, 403)
}
