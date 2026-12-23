package admin

import (
	"encoding/json"
	"maps"
	"net/url"
	"slices"
	"strings"
	"unicode"

	"freetier2api-plugin/cpasdk/pluginapi"
	"freetier2api-plugin/internal/hostbridge"
)

const (
	clientBaseURL        = "http://127.0.0.1:8317/v1"
	clientKeyPlaceholder = "REPLACE_WITH_CPA_API_KEY"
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
		if clientAliasSafe(model) {
			out.Models = append(out.Models, model)
		}
	}
	out.SkippedModelCount = len(models) - len(out.Models)
	models = out.Models
	if len(models) == 0 {
		return out
	}
	modelMap := map[string]map[string]string{}
	for _, model := range models {
		modelMap[model] = map[string]string{"name": model}
	}
	openCode, _ := json.MarshalIndent(map[string]any{
		"providers": map[string]any{"quota-hub": map[string]any{
			"name": "quota-hub", "package": "@opencode/ai/providers/openai-compatible",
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

// clientAliasSafe 拒绝客户端会解释成变量或文件引用的花括号，以及模型列表分隔符。
func clientAliasSafe(alias string) bool {
	return alias != "" && !strings.ContainsAny(alias, ",{}") && strings.IndexFunc(alias, func(char rune) bool {
		return unicode.IsSpace(char) || unicode.IsControl(char)
	}) < 0
}
