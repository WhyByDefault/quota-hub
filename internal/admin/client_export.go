package admin

import (
	"bytes"
	"encoding/json"
	"maps"
	"net/url"
	"slices"
	"strings"

	"freetier2api-plugin/cpasdk/pluginapi"
	"freetier2api-plugin/internal/core"
	"freetier2api-plugin/internal/hostbridge"
)

const (
	clientBaseURL        = "http://127.0.0.1:8317/v1"
	clientKeyPlaceholder = "REPLACE_WITH_CPA_API_KEY"
	openCodePackage      = "@opencode/ai/providers/openai-compatible"
)

type clientSnippet struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	Filename     string `json:"filename"`
	Format       string `json:"format"`
	Instructions string `json:"instructions"`
	Content      string `json:"content"`
}

type clientExport struct {
	SchemaVersion     int             `json:"schema_version"`
	BaseURL           string          `json:"base_url"`
	APIKeyPlaceholder string          `json:"api_key_placeholder"`
	Models            []string        `json:"models"`
	Clients           []clientSnippet `json:"clients"`
	RestartPending    bool            `json:"restart_pending"`
	SkippedModelCount int             `json:"skipped_model_count"`
}

func (s *Service) handleClientExport(req pluginapi.ManagementRequest) pluginapi.ManagementResponse {
	ctx, cancel := hostbridge.ManagementContext(req, requestTimeout)
	defer cancel()
	var active map[string]bool
	if s.registry != nil {
		active = s.hostActiveVendors(ctx, hostbridge.RequestCallbackID(req))
	}
	pools := s.diagnosticPools(active, nil)
	models := slices.Sorted(maps.Keys(pools))
	result := buildClientExport(models)
	result.RestartPending = s.deps.State().RestartPending
	return diagnosticsResponse(result)
}

func buildClientExport(models []string) clientExport {
	out := clientExport{SchemaVersion: diagnosticsSchema, BaseURL: clientBaseURL, APIKeyPlaceholder: clientKeyPlaceholder, Models: []string{}, Clients: []clientSnippet{}}
	for _, model := range models {
		if core.ClientAliasSafe(model) {
			out.Models = append(out.Models, model)
		}
	}
	out.SkippedModelCount = len(models) - len(out.Models)
	models = out.Models
	if len(models) == 0 {
		return out
	}
	modelMap := orderedModels(slices.Compact(slices.Sorted(slices.Values(models))))
	openCode, _ := json.MarshalIndent(map[string]any{
		"providers": map[string]any{"quota-hub": map[string]any{
			"name": "quota-hub", "package": openCodePackage,
			"env": []string{"CPA_API_KEY"}, "settings": map[string]string{"baseURL": clientBaseURL},
			"models": modelMap,
		}},
	}, "", "  ")
	cherry := "供应商名称: quota-hub\nAPI 格式: OpenAI\nBase URL: " + clientBaseURL +
		"\nAPI Key: " + clientKeyPlaceholder + "\n模型 ID:\n" + strings.Join(models, "\n")
	ccSwitch, _ := json.MarshalIndent(map[string]any{
		"provider": map[string]any{"quota-hub": map[string]any{
			"name": "quota-hub", "npm": "@ai-sdk/openai-compatible",
			"options": map[string]string{"baseURL": clientBaseURL, "apiKey": clientKeyPlaceholder},
			"models":  modelMap,
		}},
	}, "", "  ")
	magpie := url.Values{"name": {"quota-hub"}, "chat": {clientBaseURL}, "models": {strings.Join(models, ",")}}
	out.Clients = []clientSnippet{
		{"opencode", "OpenCode", "quota-hub.opencode.json", "json", "将 providers.quota-hub 合并到 OpenCode 2.x 的 opencode.json，并在环境变量 CPA_API_KEY 中设置代理 API Key。", string(openCode)},
		{"cherry-studio", "Cherry Studio", "quota-hub.cherry-studio.txt", "fields", "新建 OpenAI 自定义供应商，逐项粘贴字段并添加所列模型 ID。", cherry},
		{"cc-switch", "CC Switch", "quota-hub.cc-switch.json", "json", "将 provider.quota-hub 合并到 OpenCode 全局配置，在 CC Switch 的 OpenCode 页签导入当前配置，再设置代理 API Key。", string(ccSwitch)},
		{"magpie", "Magpie", "quota-hub.magpie.txt", "uri", "在浏览器打开链接并在导入对话框中填写代理 API Key。", "magpie://import?" + magpie.Encode()},
	}
	return out
}

// encoding/json 默认按字典序输出 map，客户端需优先显示当前选中的模型。
type orderedModels []string

func (models orderedModels) MarshalJSON() ([]byte, error) {
	var buf bytes.Buffer
	buf.WriteByte('{')
	for i, id := range models {
		if i != 0 {
			buf.WriteByte(',')
		}
		name, _ := json.Marshal(id)
		buf.Write(name)
		buf.WriteString(`:{"name":`)
		buf.Write(name)
		buf.WriteByte('}')
	}
	buf.WriteByte('}')
	return buf.Bytes(), nil
}
