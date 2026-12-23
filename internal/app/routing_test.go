package app

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"testing"

	"freetier2api-plugin/cpasdk/pluginabi"
	"freetier2api-plugin/cpasdk/pluginapi"
	"freetier2api-plugin/internal/admin"
	"freetier2api-plugin/internal/core"
	"freetier2api-plugin/internal/state"
)

const testImageBody = `{"messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"https://example.test/photo.png"}}]}]}`

type routingTestVendor struct {
	writeStubVendor
	id string
}

func (v *routingTestVendor) ID() string   { return v.id }
func (v *routingTestVendor) Name() string { return v.id }
func (v *routingTestVendor) Parse([]byte, string) (*core.Credential, error) {
	return &core.Credential{}, nil
}

func routingTestApp(t *testing.T) (*App, []pluginapi.SchedulerAuthCandidate) {
	t.Helper()
	a := MustNew(Options{})
	catalog := state.State{ModelAliases: map[string]string{}}
	var candidates []pluginapi.SchedulerAuthCandidate
	for _, model := range []core.CachedModel{
		{VendorID: "traecn", ID: "deepseek-v4.1-flash", Credits: "0.12X"},
		{VendorID: "workbuddycn", ID: "deepseek-v4.1-flash", Credits: "0.11X", SupportsImages: true},
		{VendorID: "workbuddyglobal", ID: "deepseek-v4.1-flash", Credits: "0.00X", SupportsImages: true},
		{VendorID: "unknown", ID: "deepseek-v4.1-flash", Credits: "订阅"},
	} {
		if err := a.registry.Register(&routingTestVendor{id: model.VendorID}); err != nil {
			t.Fatal(err)
		}
		catalog.ModelAliases[model.VendorID+":"+model.ID] = "ds-v4.1-flash"
		catalog.Models = append(catalog.Models, model)
		candidates = append(candidates, pluginapi.SchedulerAuthCandidate{
			ID: model.VendorID, Provider: providerKey, Attributes: map[string]string{core.VendorKey: model.VendorID},
		})
	}
	a.models.ReloadFromState(catalog)
	a.models.LoadCachedState(catalog.Models)
	return a, candidates
}

func routingRPC[T any](t *testing.T, a *App, method string, request any) T {
	t.Helper()
	input, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	output, err := a.HandleMethod(method, input)
	if err != nil {
		t.Fatal(err)
	}
	var envelope struct {
		OK     bool
		Result T
	}
	if err := json.Unmarshal(output, &envelope); err != nil || !envelope.OK {
		t.Fatalf("%s: %s (%v)", method, output, err)
	}
	return envelope.Result
}

func TestCostRoutingUsesCheapestRemainingTier(t *testing.T) {
	a, candidates := routingTestApp(t)
	candidates[0].Priority = 10
	for _, tc := range []struct {
		name     string
		pool     []pluginapi.SchedulerAuthCandidate
		excluded []string
	}{
		{"免费优先于高优先级", candidates[:3], []string{"traecn", "workbuddycn"}},
		{"免费不可用", candidates[:2], []string{"traecn"}},
		{"低倍率也不可用", candidates[:1], nil},
		{"免费优先于未知", candidates, []string{"traecn", "workbuddycn", "unknown"}},
		{"未知优先于正倍率", []pluginapi.SchedulerAuthCandidate{candidates[0], candidates[1], candidates[3]}, []string{"traecn", "workbuddycn"}},
		{"同档委托宿主", []pluginapi.SchedulerAuthCandidate{
			candidates[2], {ID: "free-peer", Provider: providerKey, Attributes: candidates[2].Attributes},
		}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result := routingRPC[pluginapi.SchedulerPickResponse](t, a, pluginabi.MethodSchedulerPick,
				pluginapi.SchedulerPickRequest{Model: "DS-V4.1-FLASH", Candidates: tc.pool})
			if !slices.Equal(result.ExcludeCandidates, tc.excluded) || result.Handled || result.AuthID != "" {
				t.Fatalf("decision = %#v, want exclusions %v", result, tc.excluded)
			}
		})
	}
	result := routingRPC[pluginapi.SchedulerPickResponse](t, a, pluginabi.MethodSchedulerPick,
		pluginapi.SchedulerPickRequest{Model: "ds-v4.1-flash(high)", Candidates: candidates[:3]})
	if !slices.Equal(result.ExcludeCandidates, []string{"traecn", "workbuddycn"}) {
		t.Fatalf("推理后缀请求未匹配别名：%#v", result)
	}
}

func TestRoutingImageMarkerAndExclusions(t *testing.T) {
	a, candidates := routingTestApp(t)
	before := routingRPC[pluginapi.RequestInterceptResponse](t, a, pluginabi.MethodRequestInterceptBefore,
		pluginapi.RequestInterceptRequest{Body: []byte(testImageBody)})
	if before.Headers.Get(routingImageHeader) != "1" {
		t.Fatal("没有标记图片请求")
	}
	noImage := routingRPC[pluginapi.RequestInterceptResponse](t, a, pluginabi.MethodRequestInterceptBefore,
		pluginapi.RequestInterceptRequest{Headers: before.Headers, Body: []byte(`{"messages":[{"content":"text"}]}`)})
	if noImage.Headers != nil || !slices.Equal(noImage.ClearHeaders, []string{routingImageHeader}) {
		t.Fatalf("客户端标记没有清除：%#v", noImage)
	}
	after := routingRPC[pluginapi.RequestInterceptResponse](t, a, pluginabi.MethodRequestInterceptAfter,
		pluginapi.RequestInterceptRequest{Headers: before.Headers})
	if !slices.Equal(after.ClearHeaders, []string{routingImageHeader}) {
		t.Fatalf("出站标记没有清除：%#v", after)
	}
	req := pluginapi.SchedulerPickRequest{Model: "ds-v4.1-flash", Candidates: candidates[:3],
		Options: pluginapi.SchedulerOptions{Headers: before.Headers}}
	pick := func() pluginapi.SchedulerPickResponse {
		return routingRPC[pluginapi.SchedulerPickResponse](t, a, pluginabi.MethodSchedulerPick, req)
	}
	if got := pick(); !slices.Equal(got.ExcludeCandidates, []string{"traecn", "workbuddycn"}) {
		t.Fatalf("图片请求未优先选择免费渠道：%#v", got)
	}
	a.models.Configure(admin.ModelSettings{
		EnabledRealms: []string{"global"}, DisabledModels: []string{"workbuddyglobal:deepseek-v4.1-flash"},
	})
	if got := pick(); !slices.Equal(got.ExcludeCandidates, []string{"traecn", "workbuddyglobal"}) {
		t.Fatalf("图片请求未避开禁用模型：%#v", got)
	}
	req.Candidates = candidates[:1]
	if got := pick(); !got.Handled || !got.Reject || got.RejectCode != imageUnavailableCode || got.RejectHTTPStatus != http.StatusBadRequest {
		t.Fatalf("纯文本池没有明确拒绝图片：%#v", got)
	}
	req.Candidates = append(slices.Clone(req.Candidates), pluginapi.SchedulerAuthCandidate{ID: "elsewhere", Provider: "other"})
	if got := pick(); got.Reject || !slices.Equal(got.ExcludeCandidates, []string{"traecn"}) {
		t.Fatalf("其它 provider 应保留自己的能力判定：%#v", got)
	}
}

func TestRoutingConfigurationAndExecutorGuard(t *testing.T) {
	a, candidates := routingTestApp(t)
	rpc := executorRPCRequest{ExecutorRequest: pluginapi.ExecutorRequest{
		Model: "ds-v4.1-flash", AuthID: "traecn-test.json", StorageJSON: []byte(`{"type":"freetier","vendor":"traecn"}`),
		Payload: []byte(testImageBody), Headers: http.Header{routingImageHeader: {"1"}},
	}}
	input, err := json.Marshal(rpc)
	if err != nil {
		t.Fatal(err)
	}
	for _, method := range []string{pluginabi.MethodExecutorExecute, pluginabi.MethodExecutorExecuteStream} {
		_, err := a.HandleMethod(method, input)
		var pluginErr *core.PluginError
		if !errors.As(err, &pluginErr) || pluginErr.Code != imageUnavailableCode {
			t.Errorf("%s error = %v", method, err)
		}
	}
	cfg, err := a.decodeConfig([]byte("cost_priority_routing: false\nimage_aware_routing: false"))
	if err != nil {
		t.Fatal(err)
	}
	a.storeConfig(cfg)
	if caps := a.Registration().Capabilities; caps.Scheduler || caps.RequestInterceptor {
		t.Fatalf("路由开关关闭后仍注册能力：%#v", caps)
	}
	if got := a.pickRoute(pluginapi.SchedulerPickRequest{Model: rpc.Model, Candidates: candidates,
		Options: pluginapi.SchedulerOptions{Headers: rpc.Headers}}); got.Reject || len(got.ExcludeCandidates) != 0 {
		t.Fatalf("路由关闭后仍过滤：%#v", got)
	}
	prepared, err := a.prepareExecution(input)
	if err != nil || prepared.model != "deepseek-v4.1-flash" || prepared.rpc.Headers.Get(routingImageHeader) != "" {
		t.Fatalf("执行准备结果为模型 %q，错误 %v", prepared.model, err)
	}
}

func TestHasImageInput(t *testing.T) {
	for _, input := range []string{
		testImageBody,
		`{"input":[{"type":"message","content":[{"type":"input_image","file_id":"file-test"}]}]}`,
		`{"messages":[{"content":[{"type":"tool_result","content":"text"},{"type":"image","source":{"type":"base64","data":"AA=="}}]}]}`,
		`{"messages":[{"content":[{"type":"tool_result","content":[{"type":"image"}]}]}]}`,
		`{"contents":[{"parts":[{"inlineData":{"mimeType":"image/png","data":"AA=="}}]}]}`,
		`{"contents":[{"parts":[{"file_data":{"mime_type":"image/png","file_uri":"https://example.test/image.png"}}]}]}`,
	} {
		if !hasImageInput([]byte(input)) {
			t.Errorf("漏判图片输入 %s", input)
		}
	}
	for _, input := range []string{
		`{"messages":[{"content":"image_url"}],"tools":[{"type":"image"}]}`,
		`{"input":"input_image","contents":[{"parts":[{"inlineData":{"mimeType":"audio/wav"}}]}]}`,
		`{"messages":`,
	} {
		if hasImageInput([]byte(input)) {
			t.Errorf("误判图片输入 %s", input)
		}
	}
}

func TestRoutingCostUnknownValues(t *testing.T) {
	for _, raw := range []string{"", "-0.10X", "NaN", "+Inf", "订阅"} {
		if got := routingCost(raw); got != unknownRouteCost {
			t.Errorf("routingCost(%q) = %v, want unknown", raw, got)
		}
	}
	for _, raw := range []string{"0.00X", "0.00×", "免费"} {
		if got := routingCost(raw); got != freeRouteCost {
			t.Errorf("routingCost(%q) = %v, want free", raw, got)
		}
	}
}
