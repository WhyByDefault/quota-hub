package qoder

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"freetier2api-plugin/cpasdk/pluginabi"
	"freetier2api-plugin/cpasdk/pluginapi"
	"freetier2api-plugin/internal/auth"
	"freetier2api-plugin/internal/core"
	"freetier2api-plugin/internal/hostbridge"
	"freetier2api-plugin/internal/logger"
)

func TestLoginLogsExcludeEmailAndAuthorizationParameters(t *testing.T) {
	const email = "synthetic-qoder@example.invalid"
	const nonce = "synthetic-qoder-user-authorization"
	endpoints := GetEndpoints(RegionCN)
	hostbridge.Configure(func(_, _ string, payload any) (json.RawMessage, error) {
		raw, _ := json.Marshal(payload)
		var request struct{ URL string }
		if err := json.Unmarshal(raw, &request); err != nil {
			return nil, err
		}
		body := `{}`
		switch {
		case strings.HasPrefix(request.URL, endpoints.PollEndpoint):
			if !strings.Contains(request.URL, nonce) {
				return nil, fmt.Errorf("授权轮询缺少合成参数")
			}
			body = `{"token":"dt-synthetic","refresh_token":"synthetic-refresh"}`
		case request.URL == endpoints.UserinfoBase:
			body = `{"userId":"synthetic-id","email":"` + email + `"}`
		}
		return json.Marshal(map[string]any{"status_code": 200, "body": []byte(body)})
	})
	t.Cleanup(func() { hostbridge.Configure(nil) })
	logins := auth.NewSessionRegistry()
	v := Instances(core.Env{Logins: logins})[0].(*adapter)
	logins.Register(v.ID(), "fixture", loginFlowTTL, 0, &pendingLogin{region: RegionCN, nonce: nonce})
	_, since := logger.Snapshot(0, 1)
	result, err := v.LoginPoll(context.Background(), "fixture")
	if err != nil || result.Status != pluginapi.AuthLoginStatusSuccess || !strings.Contains(string(result.Auth.StorageJSON), email) {
		t.Fatal("合成登录应成功并保存邮箱")
	}
	entries, _ := logger.Snapshot(since, 200)
	for _, entry := range entries {
		if strings.Contains(entry.Message, email) || strings.Contains(entry.Message, nonce) {
			t.Fatal("登录日志含邮箱或授权参数")
		}
	}
}

func TestCallQoderRedactsRequestLogsAndHTTPError(t *testing.T) {
	const prompt = "synthetic-private-prompt"
	const tool = "synthetic-private-tool"
	const upstream = "synthetic-private-upstream"
	level := logger.CurrentLevel()
	logger.SetLevel("debug")
	t.Cleanup(func() { logger.SetLevel(level) })
	var outbound struct {
		Body    []byte
		Headers http.Header
	}
	hostbridge.Configure(func(_, method string, payload any) (json.RawMessage, error) {
		switch method {
		case pluginabi.MethodHostHTTPDoStream:
			raw, err := json.Marshal(payload)
			if err != nil {
				return nil, err
			}
			if err := json.Unmarshal(raw, &outbound); err != nil {
				return nil, err
			}
			return json.RawMessage(`{"status_code":403,"stream_id":"synthetic-stream"}`), nil
		case pluginabi.MethodHostHTTPStreamRead:
			return json.Marshal(map[string]any{"payload": []byte(upstream), "done": true})
		case pluginabi.MethodHostHTTPStreamClose:
			return nil, nil
		default:
			return nil, fmt.Errorf("unexpected host method %s", method)
		}
	})
	t.Cleanup(func() { hostbridge.Configure(nil) })

	bridge := &Bridge{
		sess: &SessionContext{}, client: NewBearerClient(&SessionContext{}),
		templateBase: map[string]interface{}{"model_config": map[string]interface{}{}},
	}
	_, since := logger.Snapshot(0, 1)
	err := bridge.CallQoderWithOpts(context.Background(), "", []interface{}{
		map[string]interface{}{"role": "user", "content": prompt},
	}, "FIXTURE-MODEL", []string{tool}, CallOpts{}, func(Delta) {})
	pluginErr, ok := core.ToPluginError(err).(*core.PluginError)
	if len(outbound.Body) == 0 || !ok || pluginErr.HTTPStatus != http.StatusForbidden || pluginErr.Retryable {
		t.Fatal("合成请求应到达宿主并保留 HTTP 403 错误分类")
	}
	if strings.Contains(string(outbound.Body), prompt) || strings.Contains(string(outbound.Body), tool) {
		t.Fatal("宿主桥发送的正文应为编码形式")
	}
	// 在测试中还原传输编码，确认真实出站请求携带业务输入，日志脱敏不改写请求。
	translated := make([]byte, len(outbound.Body))
	for i, b := range outbound.Body {
		if b >= 128 || c2s[b] < 0 {
			t.Fatal("出站请求编码无效")
		}
		translated[i] = byte(c2s[b])
	}
	chunk := len(translated) / 3
	std := string(translated[len(translated)-chunk:]) + string(translated[chunk:len(translated)-chunk]) + string(translated[:chunk])
	plain, errDecode := base64.StdEncoding.DecodeString(std)
	if errDecode != nil || !strings.Contains(string(plain), prompt) || !strings.Contains(string(plain), tool) ||
		!strings.Contains(string(plain), `"key":"fixture-model"`) {
		t.Fatal("完整出站请求必须保留提示词、工具与映射后的模型")
	}
	if strings.Contains(string(core.ErrorEnvelopeFromError(pluginErr)), upstream) {
		t.Fatal("非流式错误信封泄露上游正文")
	}
	entries, _ := logger.Snapshot(since, 200)
	found := false
	for _, entry := range entries {
		if strings.Contains(entry.Message, prompt) || strings.Contains(entry.Message, tool) {
			t.Fatal("请求日志泄露提示词或完整请求")
		}
		found = found || strings.Contains(entry.Message, "callQoder 提示词=")
	}
	if !found {
		t.Fatal("缺少请求摘要日志")
	}
}

func TestExtractDeltaLogsResponseSummary(t *testing.T) {
	level := logger.CurrentLevel()
	logger.SetLevel("debug")
	t.Cleanup(func() { logger.SetLevel(level) })

	_, since := logger.Snapshot(0, 1)
	ExtractDelta(`{"invalid":synthetic-private-content}`)
	ExtractDelta(`{"headers":{"Cookie":"synthetic-private-content"}}`)
	ExtractDelta(`{"body":"{\"detail\":\"synthetic-private-content\"}"}`)
	envelope := ExtractDelta(`{"statusCodeValue":500,"body":"synthetic-private-content"}`)
	business := ExtractDelta(`{"body":"{\"code\":\"115\",\"message\":\"synthetic-private-content\"}"}`)
	for _, delta := range []Delta{envelope, business} {
		if delta.Err == nil || strings.Contains(delta.Err.Error(), "synthetic-private-content") {
			t.Fatal("流式错误应保留分类并移除上游正文")
		}
	}
	entries, _ := logger.Snapshot(since, 200)

	count := 0
	for _, entry := range entries {
		if strings.Contains(entry.Message, "synthetic-private-content") {
			t.Fatal("流解析日志泄露响应正文")
		}
		if strings.HasPrefix(entry.Message, "[delta] ") {
			count++
		}
	}
	if count != 5 {
		t.Fatalf("预期 5 条流解析日志，实际 %d 条", count)
	}
}

func TestReadQoderResponseBodyLimit(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, strings.Repeat("x", int(shortResponseMaxBytes)+1))
	}))
	defer server.Close()

	resp, err := server.Client().Get(server.URL)
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	defer resp.Body.Close()
	if _, err = readQoderResponseBody(resp.Body); err == nil {
		t.Fatal("expected oversized response to be rejected")
	} else if !strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("unexpected oversized response error: %v", err)
	}
}

func TestReadQoderResponseBodyAllowsNormalResponse(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	defer server.Close()

	resp, err := server.Client().Get(server.URL)
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	defer resp.Body.Close()
	body, err := readQoderResponseBody(resp.Body)
	if err != nil {
		t.Fatalf("normal response rejected: %v", err)
	}
	if string(body) != `{"ok":true}` {
		t.Fatalf("body = %q", body)
	}
}

func TestDecodeChatRequestMaxTokens(t *testing.T) {
	tests := []struct {
		name    string
		body    string
		want    int
		wantErr bool
	}{
		{name: "current field", body: `{"max_completion_tokens":256}`, want: 256},
		{name: "legacy field", body: `{"max_tokens":128}`, want: 128},
		{name: "current field takes precedence", body: `{"max_completion_tokens":256,"max_tokens":128}`, want: 256},
		{name: "zero selects provider default", body: `{"max_completion_tokens":0,"max_tokens":128}`, want: 0},
		{name: "fraction rejected", body: `{"max_completion_tokens":1.5}`, wantErr: true},
		{name: "string rejected", body: `{"max_tokens":"128"}`, wantErr: true},
		{name: "negative rejected", body: `{"max_tokens":-1}`, wantErr: true},
	}

	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			request, errDecode := decodeChatRequest([]byte(testCase.body))
			if testCase.wantErr {
				if errDecode == nil {
					t.Fatal("expected invalid token limit to be rejected")
				}
				return
			}
			if errDecode != nil {
				t.Fatalf("decode chat request: %v", errDecode)
			}
			if request.MaxTokens != testCase.want {
				t.Fatalf("MaxTokens = %d, want %d", request.MaxTokens, testCase.want)
			}
		})
	}
}

func TestMergeToolCallDeltas(t *testing.T) {
	delta1 := []interface{}{
		map[string]interface{}{
			"index": 0,
			"id":    "call_bash_1",
			"type":  "function",
			"function": map[string]interface{}{
				"name":      "Bash",
				"arguments": "{\"command\": \"",
			},
		},
	}
	delta2 := []interface{}{
		map[string]interface{}{
			"index": 0,
			"function": map[string]interface{}{
				"arguments": "ls -la\"}",
			},
		},
	}
	delta3Bad := []interface{}{
		map[string]interface{}{
			"index": 1,
			"id":    "call_unnamed",
			"type":  "function",
			"function": map[string]interface{}{
				"name":      "",
				"arguments": "{}",
			},
		},
	}

	var accumulated []interface{}
	accumulated = mergeToolCallDeltas(accumulated, delta1)
	accumulated = mergeToolCallDeltas(accumulated, delta2)
	accumulated = mergeToolCallDeltas(accumulated, delta3Bad)

	valid := filterValidToolCalls(accumulated)
	if len(valid) != 1 {
		t.Fatalf("expected 1 valid tool call after filtering unnamed calls, got %d", len(valid))
	}

	call := valid[0].(map[string]interface{})
	if call["id"] != "call_bash_1" {
		t.Errorf("expected id 'call_bash_1', got %v", call["id"])
	}
	fn := call["function"].(map[string]interface{})
	if fn["name"] != "Bash" {
		t.Errorf("expected name 'Bash', got %v", fn["name"])
	}
	if fn["arguments"] != `{"command": "ls -la"}` {
		t.Errorf("expected merged arguments '{\"command\": \"ls -la\"}', got %v", fn["arguments"])
	}
}

// ==================== 专有协议测试 ====================

func TestMapModel(t *testing.T) {
	// MapModel 只处理「索引未命中」的兜底：本插件自己注册的模型由
	// Bridge.resolveModel 先走 modelIndex（见 TestBridgeResolveModel）。
	cases := []struct {
		agent    string
		model    string
		expected string
	}{
		{"codex", "gfmodel", "gfmodel"},
		{"codex", "gmodel", "gmodel"},
		{"codex", "kmodel_latest", "kmodel_latest"},
		{"codex", "qmodel_38max", "qmodel_38max"},
		{"claude", "claude-sonnet-4-6", "gmodel"}, // sonnet 模糊匹配兜底
		{"codex", "Performance", "performance"},   // 大小写归一
	}

	for _, c := range cases {
		got := MapModel(c.agent, c.model)
		if got != c.expected {
			t.Errorf("MapModel(%q, %q) = %q; want %q", c.agent, c.model, got, c.expected)
		}
	}
}

func TestBridgeResolveModel(t *testing.T) {
	var index modelIndex
	index.replace(testModels())
	bridge := &Bridge{models: &index}

	cases := []struct {
		agent    string
		model    string
		expected string
	}{
		// 对外 slug → 上游 key
		{"codex", "deepseek-v4-pro", "dmodel"},
		{"codex", "qwen3.8-max", "qmodel_38max"},
		{"codex", "glm-5.3", "gmodel"},
		// 大小写不敏感
		{"codex", "DeepSeek-V4-Pro", "dmodel"},
		// 旧上游 key 仍可直传（向后兼容）
		{"codex", "dmodel", "dmodel"},
		{"codex", "qmodel_38max", "qmodel_38max"},
		// 索引未命中 → 内置映射兜底
		{"claude", "claude-sonnet-4-6", "gmodel"},
	}
	for _, c := range cases {
		if got := bridge.resolveModel(c.agent, c.model); got != c.expected {
			t.Errorf("resolveModel(%q, %q) = %q; want %q", c.agent, c.model, got, c.expected)
		}
	}
}

func TestBridgeResolveModelWithoutIndex(t *testing.T) {
	// 没有索引时（测试/独立构造）退回 MapModel，行为与变更前一致。
	bridge := &Bridge{}
	if got := bridge.resolveModel("claude", "claude-sonnet-4-6"); got != "gmodel" {
		t.Errorf("resolveModel without index = %q; want gmodel", got)
	}
}
