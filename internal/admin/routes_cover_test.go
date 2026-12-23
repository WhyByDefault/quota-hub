package admin

// 控制台调用的每一个管理端点，都必须在 Registration().Routes 里声明过。
//
// 宿主只转发已注册的精确路由：漏注册的路径会被 CPA 直接 404（空响应体），
// 前端 resp.json() 于是抛 "Unexpected end of JSON input" —— 报错完全指不到
// 真正原因。0.1.35 的「一键任务」就踩了这个坑：Handle 里有分支、路由表没声明。

import (
	"encoding/json"
	"net/http"

	"freetier2api-plugin/cpasdk/pluginapi"
	"regexp"
	"strings"
	"testing"
)

var consoleAPICall = regexp.MustCompile(`api\(\s*"([A-Za-z]+)"\s*,\s*"([^"$+]*)"`)

func TestConsoleCallsAreRegisteredRoutes(t *testing.T) {
	// 页面已拆成 page/*.html 片段，这里读拼接后的整页：正则跨片段也能匹配，
	// 且断言的是「用户实际拿到的那份页面」，不会漏掉某个片段里的调用。
	raw := []byte(Page("/plugins/freetier"))
	service := newService(t)
	id := service.deps.Identity()

	prefix := "/plugins/" + id.ID
	registered := map[string]bool{}
	for _, route := range service.Registration().Routes {
		registered[strings.ToUpper(route.Method)+" "+strings.TrimPrefix(route.Path, prefix)] = true
	}

	seen := map[string]bool{}
	for _, match := range consoleAPICall.FindAllStringSubmatch(string(raw), -1) {
		method, path := strings.ToUpper(match[1]), match[2]
		if index := strings.IndexByte(path, '?'); index >= 0 {
			path = path[:index]
		}
		if path == "" || strings.Contains(path, "%s") {
			continue
		}
		seen[method+" "+path] = true
		if !registered[method+" "+path] {
			t.Errorf("控制台调用 %s %s，但 Registration().Routes 未声明该路由", method, path)
		}
	}
	if len(seen) == 0 {
		t.Fatal("没有从 console.html 提取到任何 api() 调用，正则失效")
	}
	t.Logf("控制台调用的 %d 条路由全部已注册", len(seen))
}

func TestSummaryRoute(t *testing.T) {
	service := newService(t)
	for _, route := range service.Registration().Routes {
		if route.Method != http.MethodGet || route.Path != "/plugins/freetier/summary" {
			continue
		}
		request, err := json.Marshal(pluginapi.ManagementRequest{Method: route.Method, Path: "/v0/management" + route.Path})
		if err != nil {
			t.Fatal(err)
		}
		raw, err := service.Handle(request)
		if err != nil {
			t.Fatal(err)
		}
		var envelope struct {
			OK     bool
			Result pluginapi.ManagementResponse
		}
		if err := json.Unmarshal(raw, &envelope); err != nil {
			t.Fatal(err)
		}
		if !envelope.OK || envelope.Result.StatusCode != http.StatusOK || envelope.Result.Headers.Get("Cache-Control") != "no-store" {
			t.Fatalf("汇总接口响应异常：%s", raw)
		}
		var summary summaryPayload
		if err := json.Unmarshal(envelope.Result.Body, &summary); err != nil {
			t.Fatal(err)
		}
		if summary.SchemaVersion != 1 || summary.Accounts == nil || summary.QuotaTrends == nil ||
			summary.AliasHits == nil || summary.Checkins.Latest == nil || summary.Checkins.Date == "" ||
			len(summary.Accounts)+len(summary.QuotaTrends)+len(summary.AliasHits)+len(summary.Checkins.Latest) != 0 ||
			summary.Checkins.Success+summary.Checkins.Failed+summary.Checkins.Skipped != 0 {
			t.Fatalf("空状态契约不符：%s", envelope.Result.Body)
		}
		return
	}
	t.Fatal("未注册汇总路由")
}
