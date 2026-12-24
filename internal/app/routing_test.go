package app

import (
	"context"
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

const testInlinePDF = `{"type":"input_file","filename":"example.pdf","file_data":"data:application/pdf;base64,JVBERg=="}`

type routingTestVendor struct {
	writeStubVendor
	id string
}

func (v *routingTestVendor) ID() string   { return v.id }
func (v *routingTestVendor) Name() string { return v.id }
func (v *routingTestVendor) Parse([]byte, string) (*core.Credential, error) {
	return &core.Credential{}, nil
}

func (v *routingTestVendor) Execute(context.Context, *core.Credential, *core.ExecuteRequest) (*pluginapi.ExecutorResponse, error) {
	if v.id == "workbuddyglobal" {
		return nil, &core.Failure{Kind: core.FailureKindSoftRate, Status: http.StatusTooManyRequests}
	}
	return &pluginapi.ExecutorResponse{Payload: []byte(v.id)}, nil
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

func (v *routingTestVendor) StaticModels(context.Context) ([]pluginapi.ModelInfo, error) {
	return nil, errors.New("模拟探测失败")
}

func TestRoutingPreservesFallbackMetadata(t *testing.T) {
	a, candidates := routingTestApp(t)
	for _, tc := range []struct {
		id, rate string
		images   bool
	}{
		{"traecn", "0.12X", false}, {"workbuddycn", "0.11X", true},
	} {
		response := routingRPC[pluginapi.ModelResponse](t, a, pluginabi.MethodModelForAuth, pluginapi.AuthModelRequest{
			AuthID: tc.id, StorageJSON: []byte(`{"type":"freetier","vendor":"` + tc.id + `"}`),
		})
		if len(response.Models) != 1 || response.Models[0].ID != "ds-v4.1-flash" || core.ModelSupportsImages(response.Models[0]) != tc.images {
			t.Fatalf("%s 回退清单未保留别名或图片能力：%#v", tc.id, response.Models)
		}
		if rate, images, found := a.models.RoutingMetadata(tc.id, "deepseek-v4.1-flash"); !found || rate != tc.rate || images != tc.images {
			t.Errorf("%s 回退后倍率 %q，图片能力 %t，存在 %t", tc.id, rate, images, found)
		}
		got := routingRPC[pluginapi.SchedulerPickResponse](t, a, pluginabi.MethodSchedulerPick, pluginapi.SchedulerPickRequest{Model: "ds-v4.1-flash", Candidates: candidates[:2]})
		if got.Reject || !slices.Equal(got.ExcludeCandidates, []string{"traecn"}) {
			t.Errorf("%s 回退后应优先使用 0.11X 渠道：%#v", tc.id, got)
		}
	}
}

func TestRoutingRatePrecision(t *testing.T) {
	a, candidates := routingTestApp(t)
	for _, tc := range []struct{ higher, lower string }{
		{"0.004", "0.00"}, {"0.114", "0.111"}, {"0.004", "订阅"}, {"订阅", "0.00"},
	} {
		a.models.LoadCachedState([]core.CachedModel{
			{VendorID: "traecn", ID: "deepseek-v4.1-flash", Credits: core.FormatRate(tc.higher)},
			{VendorID: "workbuddycn", ID: "deepseek-v4.1-flash", Credits: core.FormatRate(tc.lower)},
		})
		got := routingRPC[pluginapi.SchedulerPickResponse](t, a, pluginabi.MethodSchedulerPick, pluginapi.SchedulerPickRequest{Model: "ds-v4.1-flash", Candidates: candidates[:2]})
		if got.Reject || !slices.Equal(got.ExcludeCandidates, []string{"traecn"}) {
			t.Errorf("%s 应排在 %s 之前：%#v", tc.lower, tc.higher, got)
		}
	}
}

func TestRoutingRetryAfterRateLimit(t *testing.T) {
	a, candidates := routingTestApp(t)
	before := routingRPC[pluginapi.RequestInterceptResponse](t, a, pluginabi.MethodRequestInterceptBefore, pluginapi.RequestInterceptRequest{Body: []byte(testImageBody)})
	req := pluginapi.SchedulerPickRequest{Model: "ds-v4.1-flash", Candidates: candidates, Options: pluginapi.SchedulerOptions{Headers: before.Headers}}
	// 宿主负责剔除已尝试凭证。仅在执行器返回可重试的限流错误后更新候选并重新调度。
	for attempt, want := range []string{"workbuddyglobal", "workbuddycn"} {
		pick := routingRPC[pluginapi.SchedulerPickResponse](t, a, pluginabi.MethodSchedulerPick, req)
		var available []string
		for _, c := range req.Candidates {
			if !slices.Contains(pick.ExcludeCandidates, c.ID) {
				available = append(available, c.ID)
			}
		}
		if pick.Handled || pick.Reject || !slices.Equal(available, []string{want}) {
			t.Fatalf("第 %d 次调度候选 %v，决策 %#v", attempt+1, available, pick)
		}
		id := available[0]
		rpc := pluginapi.ExecutorRequest{Model: req.Model, AuthID: id, StorageJSON: []byte(`{"type":"freetier","vendor":"` + id + `"}`), Payload: []byte(testImageBody)}
		if attempt == 0 {
			input, err := json.Marshal(rpc)
			if err != nil {
				t.Fatal(err)
			}
			_, err = a.HandleMethod(pluginabi.MethodExecutorExecute, input)
			var pe *core.PluginError
			if !errors.As(err, &pe) || !pe.Retryable || pe.HTTPStatus != http.StatusTooManyRequests {
				t.Fatalf("期望可重试的限流错误，实际为 %v", err)
			}
			req.Candidates = slices.DeleteFunc(req.Candidates, func(c pluginapi.SchedulerAuthCandidate) bool { return c.ID == id })
			continue
		}
		result := routingRPC[pluginapi.ExecutorResponse](t, a, pluginabi.MethodExecutorExecute, rpc)
		if string(result.Payload) != want {
			t.Fatalf("重试执行渠道 %q，期望 %q", result.Payload, want)
		}
	}
	result := routingRPC[pluginapi.ManagementResponse](t, a, pluginabi.MethodManagementHandle,
		pluginapi.ManagementRequest{Method: http.MethodGet, Path: "/v0/management/plugins/freetier/summary"})
	var summary struct {
		AliasHits []struct {
			Alias    string
			Attempts int
			Vendors  []struct {
				VendorID string `json:"vendor_id"`
				Success  int
				Failed   int
			}
		} `json:"alias_hits"`
	}
	if err := json.Unmarshal(result.Body, &summary); err != nil {
		t.Fatal(err)
	}
	if len(summary.AliasHits) != 1 || summary.AliasHits[0].Alias != req.Model || summary.AliasHits[0].Attempts != 2 {
		t.Fatalf("重试归因不符：%s", result.Body)
	}
	vendors := summary.AliasHits[0].Vendors
	if len(vendors) != 2 || vendors[0].VendorID != "workbuddycn" || vendors[0].Success != 1 ||
		vendors[1].VendorID != "workbuddyglobal" || vendors[1].Failed != 1 {
		t.Fatalf("供应商归因不符：%s", result.Body)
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
	got := pick()
	if !got.Handled || !got.Reject || got.RejectCode != imageUnavailableCode || got.RejectHTTPStatus != http.StatusBadRequest {
		t.Fatalf("纯文本池没有明确拒绝图片：%#v", got)
	}
	var body struct {
		Error struct{ Code, Type, Message string }
	}
	if err := json.Unmarshal(got.RejectBody, &body); err != nil || body.Error.Code != "image_input_unsupported" || body.Error.Type != imageUnavailableCode || body.Error.Message != imageUnavailableMessage {
		t.Fatalf("图片拒绝响应缺少结构化错误：%s (%v)", got.RejectBody, err)
	}
	req.Candidates = append(slices.Clone(req.Candidates), pluginapi.SchedulerAuthCandidate{ID: "elsewhere", Provider: "other"})
	if got := pick(); got.Reject || !slices.Equal(got.ExcludeCandidates, []string{"traecn"}) {
		t.Fatalf("其它 provider 应保留自己的能力判定：%#v", got)
	}
}

func TestRoutingConfiguration(t *testing.T) {
	a, candidates := routingTestApp(t)
	for _, tc := range []struct {
		name          string
		config        string
		scheduler     bool
		interceptor   bool
		textExcluded  []string
		imageExcluded []string
	}{
		{"均启用", "", true, true, []string{"traecn", "workbuddycn"}, []string{"traecn", "workbuddycn"}},
		{"仅成本优先", "image_aware_routing: false", true, false, []string{"traecn", "workbuddycn"}, []string{"traecn", "workbuddycn"}},
		{"仅图片过滤", "cost_priority_routing: false", true, true, nil, []string{"traecn"}},
		{"均关闭", "cost_priority_routing: false\nimage_aware_routing: false", false, false, nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := a.decodeConfig([]byte(tc.config))
			if err != nil {
				t.Fatal(err)
			}
			a.storeConfig(cfg)
			caps := a.Registration().Capabilities
			if caps.Scheduler != tc.scheduler || caps.SchedulerAcrossPriorities != tc.scheduler ||
				caps.RequestInterceptor != tc.interceptor || caps.RequestInterceptorOmitBodyAfter != tc.interceptor {
				t.Fatalf("注册能力与配置不符：%#v", caps)
			}
			before := routingRPC[pluginapi.RequestInterceptResponse](t, a, pluginabi.MethodRequestInterceptBefore,
				pluginapi.RequestInterceptRequest{Body: []byte(testImageBody)})
			if marked := before.Headers.Get(routingImageHeader) == "1"; marked != tc.interceptor {
				t.Fatalf("图片标记与配置不符：%t", marked)
			}
			req := pluginapi.SchedulerPickRequest{Model: "ds-v4.1-flash", Candidates: candidates[:3]}
			if got := routingRPC[pluginapi.SchedulerPickResponse](t, a, pluginabi.MethodSchedulerPick, req); got.Reject || !slices.Equal(got.ExcludeCandidates, tc.textExcluded) {
				t.Fatalf("文本路由排除项应为 %v，实际为 %#v", tc.textExcluded, got)
			}
			// 即使请求残留图片标记，关闭图片路由后调度器也应忽略它。
			req.Options.Headers = http.Header{routingImageHeader: {"1"}}
			if got := routingRPC[pluginapi.SchedulerPickResponse](t, a, pluginabi.MethodSchedulerPick, req); got.Reject || !slices.Equal(got.ExcludeCandidates, tc.imageExcluded) {
				t.Fatalf("图片路由排除项应为 %v，实际为 %#v", tc.imageExcluded, got)
			}
			req.Candidates = candidates[:1]
			if got := routingRPC[pluginapi.SchedulerPickResponse](t, a, pluginabi.MethodSchedulerPick, req); got.Reject != tc.interceptor {
				t.Fatalf("纯文本候选的图片拒绝行为与配置不符：%#v", got)
			}
		})
	}
}

func TestRoutingExecutorGuard(t *testing.T) {
	a, _ := routingTestApp(t)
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
	cfg, err := a.decodeConfig([]byte("image_aware_routing: false"))
	if err != nil {
		t.Fatal(err)
	}
	a.storeConfig(cfg)
	prepared, err := a.prepareExecution(input)
	if err != nil || prepared.model != "deepseek-v4.1-flash" || prepared.rpc.Headers.Get(routingImageHeader) != "" {
		t.Fatalf("执行准备结果为模型 %q，错误 %v", prepared.model, err)
	}
}

func TestRoutingMixedImageAndInlineFile(t *testing.T) {
	a, candidates := routingTestApp(t)
	const image = `{"type":"input_image","image_url":"https://example.test/photo.png"}`
	for _, body := range []string{
		`{"input":[{"role":"user","content":[` + image + "," + testInlinePDF + `]}]}`,
		`{"input":[{"role":"user","content":[` + testInlinePDF + "," + image + `]}]}`,
		`{"contents":[{"parts":[{"inline_data":{"mime_type":"application/pdf","data":"JVBERg=="}},{"file_data":{"mime_type":"image/png","file_uri":"https://example.test/image.png"}}]}]}`,
		`{"contents":[{"parts":[{"inlineData":{"mimeType":"image/png","data":"AA=="}},{"fileData":{"mimeType":"application/pdf","fileUri":"https://example.test/example.pdf"}}]}]}`,
	} {
		before := routingRPC[pluginapi.RequestInterceptResponse](t, a, pluginabi.MethodRequestInterceptBefore, pluginapi.RequestInterceptRequest{Body: []byte(body)})
		if before.Headers.Get(routingImageHeader) != "1" {
			t.Fatalf("混传请求缺少图片标记：%s", body)
		}
		// 使用宿主重试时仍有可用凭证的候选集，验证 Trae 与付费图片渠道会被区别对待。
		req := pluginapi.SchedulerPickRequest{Model: "ds-v4.1-flash", Candidates: candidates[:2],
			Options: pluginapi.SchedulerOptions{Headers: before.Headers}}
		if got := routingRPC[pluginapi.SchedulerPickResponse](t, a, pluginabi.MethodSchedulerPick, req); got.Reject ||
			!slices.Equal(got.ExcludeCandidates, []string{"traecn"}) {
			t.Fatalf("图片与内联文件混传应保留 WorkBuddy 国内版：%#v", got)
		}
		req.Candidates = candidates[:1]
		if got := routingRPC[pluginapi.SchedulerPickResponse](t, a, pluginabi.MethodSchedulerPick, req); !got.Reject ||
			got.RejectCode != imageUnavailableCode || got.RejectHTTPStatus != http.StatusBadRequest {
			t.Fatalf("图片与内联文件混传不能回退到纯文本渠道：%#v", got)
		}
	}
}

var geminiImageInputs = map[string]string{
	"函数返回内联图片":  `{"contents":[{"parts":[{"functionResponse":{"name":"plot","response":{},"parts":[{"inlineData":{"mimeType":"image/png","data":"AA=="}}]}}]}]}`,
	"函数返回图片文件":  `{"contents":[{"parts":[{"function_response":{"name":"plot","response":{},"parts":[{"file_data":{"mime_type":"image/PNG","file_uri":"https://example.test/chart.png"}}]}}]}]}`,
	"大写图片类型":    `{"contents":[{"parts":[{"inlineData":{"mimeType":"IMAGE/JPEG","data":"AA=="}}]}]}`,
	"混合大小写图片类型": `{"contents":[{"parts":[{"file_data":{"mime_type":"ImAgE/PNG","file_uri":"https://example.test/chart.png"}}]}]}`,
}

func TestRoutingGeminiImageOnlyTrae(t *testing.T) {
	a, candidates := routingTestApp(t)
	for name, body := range geminiImageInputs {
		t.Run(name, func(t *testing.T) {
			before := routingRPC[pluginapi.RequestInterceptResponse](t, a, pluginabi.MethodRequestInterceptBefore,
				pluginapi.RequestInterceptRequest{Body: []byte(body)})
			if before.Headers.Get(routingImageHeader) != "1" {
				t.Error("未标记图片输入")
			}
			got := routingRPC[pluginapi.SchedulerPickResponse](t, a, pluginabi.MethodSchedulerPick,
				pluginapi.SchedulerPickRequest{Model: "ds-v4.1-flash", Candidates: candidates[:1], Options: pluginapi.SchedulerOptions{Headers: before.Headers}})
			if !got.Handled || !got.Reject || got.RejectHTTPStatus != http.StatusBadRequest || got.RejectCode != "image_input_unsupported" {
				t.Fatalf("仅 Trae 可用时应拒绝图片请求，实际为 %#v", got)
			}
		})
	}
}

func TestHasImageInput(t *testing.T) {
	for name, body := range geminiImageInputs {
		if !hasImageInput([]byte(body)) {
			t.Errorf("漏判 Gemini 图片输入：%s", name)
		}
	}
	for _, input := range []string{
		testImageBody,
		`{"input":[{"type":"message","content":[{"type":"input_image","file_id":"file-test"}]}]}`,
		`{"input":[{"type":"function_call_output","output":[{"type":"input_image","image_url":"https://example.test/image.png"}]}]}`,
		`{"input":[{"type":"function_call_output","content":[{"type":42}],"output":{"type":"input_image","image_url":"https://example.test/image.png"}}]}`,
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
		`{"input":[{"role":"user","content":[` + testInlinePDF + `]}]}`,
		`{"contents":[{"parts":[{"file_data":{"mime_type":"application/pdf"}}]}]}`,
		`{"contents":[{"parts":[{"functionResponse":{"response":{"parts":[{"inlineData":{"mimeType":"image/png","data":"AA=="}}]},"parts":[{"inlineData":{"mimeType":"APPLICATION/PDF","data":"AA=="}}]}}]}]}`,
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

func TestRoutingStringifiedToolOutput(t *testing.T) {
	a, candidates := routingTestApp(t)
	const image = `{"type":"input_image","image_url":"data:image/png;base64,AA==","detail":"original"}`
	for _, tc := range []struct {
		kind, output string
		want         bool
	}{
		{"function_call_output", `[{"type":"input_text","text":"plot"},` + image + `]`, true},
		{"custom_tool_call_output", ` [{"type":"image_url","image_url":{"url":"https://example.test/plot","detail":"high"}}] `, true},
		{"message", `[` + image + `]`, false},
		{"function_call_output", image, false},
		{"function_call_output", `[` + image + `,{"type":"file"}]`, false},
		{"function_call_output", `[` + image + `,{"type":"text","text":42}]`, false},
		{"function_call_output", `[{"type":"input_image","image_url":"data:application/pdf;base64,AA=="}]`, false},
		{"function_call_output", `[{"type":"input_image","image_url":"https://example.test/img","detail":"bad"}]`, false},
		{"function_call_output", `[{"type":"input_image","image_url":"file:///local"}]`, false},
		{"function_call_output", `[` + image, false},
	} {
		body, err := json.Marshal(map[string]any{"input": []any{map[string]string{"type": tc.kind, "output": tc.output}}})
		if err != nil {
			t.Fatal(err)
		}
		before := routingRPC[pluginapi.RequestInterceptResponse](t, a, pluginabi.MethodRequestInterceptBefore, pluginapi.RequestInterceptRequest{Body: body})
		got := routingRPC[pluginapi.SchedulerPickResponse](t, a, pluginabi.MethodSchedulerPick,
			pluginapi.SchedulerPickRequest{Model: "ds-v4.1-flash", Candidates: candidates[:1], Options: pluginapi.SchedulerOptions{Headers: before.Headers}})
		if (before.Headers.Get(routingImageHeader) == "1") != tc.want || got.Reject != tc.want || (tc.want && (!got.Handled || got.RejectHTTPStatus != 400 || got.RejectCode != "image_input_unsupported")) {
			t.Errorf("%s %s 图片判定应为 %t，实际决策 %#v", tc.kind, tc.output, tc.want, got)
		}
	}
}

func TestRoutingStructuredToolOutput(t *testing.T) {
	a, candidates := routingTestApp(t)
	const image = `{"type":"input_image","image_url":"data:image/png;base64,AA=="}`
	const record = `{"type":42,"content":[{"type":"image_url"}]}`
	for _, tc := range []struct {
		name, output string
		want         bool
	}{
		{"业务对象", `{"content":[` + image + `]}`, false},
		{"业务数组", `[{"type":"record","content":[` + image + `]}]`, false},
		{"数字类型", record, false},
		{"数字文件标识", `[{"type":"input_file","file_id":42},` + image + `]`, true},
		{"嵌套零值文件标识", `[` + image + `,{"type":"file","file":{"file_id":0}}]`, true},
		{"数字文件数据", `[{"type":"input_file","file_data":123},` + image + `]`, true},
		{"空文件字段", `[{"type":"input_file","file_id":null,"file_data":""},` + image + `]`, false},
		{"数字记录在前", `[` + record + `,` + image + `]`, true},
		{"数字记录在后", `[` + image + `,` + record + `]`, true},
		{"混合标量", `[null,17,"text",` + image + `]`, true},
		{"直接图片对象", image, true},
		{"嵌套网址", `{"type":"image_url","image_url":{"url":"https://example.test/image.png","detail":"high"}}`, true},
		{"错误网址结构", `{"type":"image_url","image_url":"https://example.test/image.png"}`, false},
		{"空网址", `{"type":"input_image","image_url":" "}`, false},
		{"非字符串细节", `{"type":"input_image","image_url":"https://example.test/image.png","detail":42}`, false},
		{"非协议图片类型", `{"type":"image","content":[` + image + `]}`, false},
		{"文本结构错误", `[{"type":"text","text":42},` + image + `]`, false},
		{"嵌套文件与错误文本", `[{"type":"file","file":{"file_id":"file-test"}},{"type":"text","text":42},` + image + `]`, true},
		{"不支持的媒体", `[{"type":"audio"},` + image + `]`, false},
		{"文件及普通记录", `[{"type":"input_file","file_id":"file-test"},` + record + `,` + image + `]`, true},
	} {
		for _, kind := range []string{"function_call_output", "custom_tool_call_output"} {
			t.Run(kind+"/"+tc.name, func(t *testing.T) {
				body := []byte(`{"input":[{"type":"` + kind + `","call_id":"call_test","output":` + tc.output + `}]}`)
				before := routingRPC[pluginapi.RequestInterceptResponse](t, a, pluginabi.MethodRequestInterceptBefore, pluginapi.RequestInterceptRequest{Body: body})
				if (before.Headers.Get(routingImageHeader) == "1") != tc.want {
					t.Errorf("图片标记应为 %t", tc.want)
				}
				got := routingRPC[pluginapi.SchedulerPickResponse](t, a, pluginabi.MethodSchedulerPick,
					pluginapi.SchedulerPickRequest{Model: "ds-v4.1-flash", Candidates: candidates[:1], Options: pluginapi.SchedulerOptions{Headers: before.Headers}})
				if tc.want {
					if !got.Handled || !got.Reject || got.RejectHTTPStatus != http.StatusBadRequest || got.RejectCode != "image_input_unsupported" {
						t.Fatalf("仅 Trae 时应拒绝图片：%#v", got)
					}
				} else if got.Handled || got.Reject || len(got.ExcludeCandidates) > 0 {
					t.Fatalf("纯文本工具输出应放行：%#v", got)
				}
			})
		}
	}
}

func TestRoutingToolOutputIgnoresSiblingContent(t *testing.T) {
	a, candidates := routingTestApp(t)
	for _, kind := range []string{"function_call_output", "custom_tool_call_output"} {
		t.Run(kind, func(t *testing.T) {
			body := []byte(`{"input":[{"type":"` + kind + `","call_id":"call_test","output":"plain text","content":[{"type":"input_image","image_url":"https://example.test/photo.png"}]}]}`)
			before := routingRPC[pluginapi.RequestInterceptResponse](t, a, pluginabi.MethodRequestInterceptBefore,
				pluginapi.RequestInterceptRequest{Body: body})
			got := routingRPC[pluginapi.SchedulerPickResponse](t, a, pluginabi.MethodSchedulerPick,
				pluginapi.SchedulerPickRequest{Model: "ds-v4.1-flash", Candidates: candidates[:1], Options: pluginapi.SchedulerOptions{Headers: before.Headers}})
			if before.Headers.Get(routingImageHeader) != "" || got.Handled || got.Reject || len(got.ExcludeCandidates) != 0 {
				t.Fatalf("纯文本工具输出不应受同级 content 影响：%#v", got)
			}
		})
	}
}

func TestFreePoolRejectsPaidCandidatesAndNativeFallback(t *testing.T) {
	a, candidates := routingTestApp(t)
	a.models.Configure(admin.ModelSettings{FreePoolAliases: []string{"ds-v4.1-flash"}})
	candidates = append(candidates, pluginapi.SchedulerAuthCandidate{ID: "native", Provider: "openai"})
	result := a.pickRoute(pluginapi.SchedulerPickRequest{Model: "DS-V4.1-FLASH", Candidates: candidates})
	if !result.Handled || !result.Reject || result.RejectCode != freePoolEmpty || result.RejectHTTPStatus != 503 {
		t.Fatalf("展示缓存或宿主原生候选绕过了门禁：%+v", result)
	}
	original := a.pickRoute(pluginapi.SchedulerPickRequest{Model: "traecn-deepseek-v4.1-flash", Candidates: candidates[:1]})
	if original.Reject || len(original.ExcludeCandidates) > 0 {
		t.Fatalf("纯免费锁影响了直连：%+v", original)
	}
}
