package admin

import (
	"encoding/json"
	"net/netip"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"

	"freetier2api-plugin/internal/core"
)

type clientField struct {
	Label    string `json:"label"`
	Value    string `json:"value"`
	Copyable bool   `json:"copyable"`
}

type memberSnippet struct {
	clientSnippet
	Model   string        `json:"model"`
	BaseURL string        `json:"base_url"`
	Fields  []clientField `json:"fields,omitempty"`
}

// CPA 的资源回调不提供 HTTP Host。页面从当前部署地址推导公开 Base URL，
// 仅用于本次展示和配置，不参与验证请求的路由，也不写入任何状态。
var publicBasePattern = regexp.MustCompile(`^https?://[a-zA-Z0-9.\[\]:-]+(/[a-zA-Z0-9._~-]+)*/v1$`)

func validMemberBase(base, origin string) bool {
	if len(base) > 1024 || !publicBasePattern.MatchString(base) || strings.Contains(base, core.MemberKeyPrefix) || strings.Contains(base, core.MemberSessionPrefix) {
		return false
	}
	u, err := url.Parse(base)
	if err != nil || u.Hostname() == "" || u.User != nil || path.Clean(u.Path) != u.Path || strings.HasSuffix(u.Host, ":") {
		return false
	}
	if strings.ContainsAny(u.Host, "[]") {
		ip, err := netip.ParseAddr(u.Hostname())
		if err != nil || !ip.Is6() || !strings.HasPrefix(u.Host, "[") {
			return false
		}
	}
	if port := u.Port(); port != "" {
		n, err := strconv.ParseUint(port, 10, 16)
		if err != nil || n == 0 {
			return false
		}
	}
	return origin == "" || origin == u.Scheme+"://"+u.Host
}

func memberOpenCode(base string, ids []string) string {
	provider := struct {
		Name     string `json:"name"`
		Package  string `json:"package"`
		Settings struct {
			BaseURL string `json:"baseURL"`
			APIKey  string `json:"apiKey"`
		} `json:"settings"`
		Models orderedModels `json:"models"`
	}{Name: "Quota Hub", Package: openCodePackage, Models: ids}
	provider.Settings.BaseURL = base
	provider.Settings.APIKey = "{env:QUOTA_HUB_KEY}"
	raw, _ := json.MarshalIndent(map[string]any{
		"$schema": "https://opencode.ai/config.json", "model": "quota-hub/" + ids[0],
		"providers": map[string]any{"quota-hub": provider},
	}, "", "  ")
	return string(raw)
}

// buildMemberSnippet 与管理导出共用模型名安全规则和片段契约。只接收已授权的目录。
// 按定稿给成员生成独立文件，不改变已发布的管理员配置格式和环境变量名。
func buildMemberSnippet(client, selected, base, language string, models []MemberModel) (memberSnippet, bool) {
	text := func(zh, en string) string {
		if language == "en" {
			return en
		}
		return zh
	}
	found := false
	ids := []string{selected}
	for _, model := range models {
		if !core.MemberModelID(model.ID) {
			return memberSnippet{}, false
		}
		if model.ID == selected {
			found = true
		} else {
			ids = append(ids, model.ID)
		}
	}
	if !found || !validMemberBase(base, "") {
		return memberSnippet{}, false
	}
	snippet := memberSnippet{Model: selected, BaseURL: base}
	snippet.ID = client
	switch client {
	case "opencode":
		snippet.Name, snippet.Filename, snippet.Format = "OpenCode 2.x", "opencode.json", "json"
		snippet.Instructions = text("合并到 opencode.json，在本机设置环境变量 QUOTA_HUB_KEY。", "Merge into opencode.json and set QUOTA_HUB_KEY locally.")
		snippet.Content = memberOpenCode(base, ids)
	case "cc-switch":
		snippet.Name, snippet.Filename, snippet.Format = "cc-switch", "quota-hub-global.json", "json"
		snippet.Instructions = text("合并到 ~/.config/opencode/opencode.json（已有 jsonc 时优先合并到该文件）。在 cc-switch 的 OpenCode 页导入当前配置，再在本机设置 QUOTA_HUB_KEY。", "Merge into ~/.config/opencode/opencode.json, preferring the existing .jsonc file. Import the current configuration in the OpenCode tab of cc-switch and set QUOTA_HUB_KEY locally.")
		snippet.Content = memberOpenCode(base, ids)
	case "cherry-studio":
		snippet.Name, snippet.Filename, snippet.Format = "Cherry Studio", "cherry-studio.txt", "fields"
		snippet.Instructions = text("设置 → 模型服务 → 添加 OpenAI 供应商。逐项粘贴，手动添加每个模型。", "In Settings → Model Service, add an OpenAI provider. Paste each field and add the model IDs individually.")
		snippet.Fields = []clientField{
			{text("供应商类型", "Provider type"), "OpenAI", true},
			{text("供应商名称", "Provider name"), "Quota Hub", true},
			{text("API 地址", "API address"), strings.TrimSuffix(base, "/v1"), true},
			{text("API 密钥", "API key"), text("在本机填写成员 Key", "Enter your member key locally"), false},
		}
		for _, id := range ids {
			snippet.Fields = append(snippet.Fields, clientField{text("模型 ID", "Model ID"), id, true})
		}
		lines := make([]string, 0, len(snippet.Fields))
		for _, item := range snippet.Fields {
			lines = append(lines, item.Label+text("：", ": ")+item.Value)
		}
		snippet.Content = strings.Join(lines, "\n")
	case "magpie":
		snippet.Name, snippet.Filename, snippet.Format = "Magpie", "magpie.txt", "uri"
		snippet.Instructions = text("在浏览器打开链接，核对地址与模型，在 Magpie 内手填成员 Key。", "Open the link in your browser, check the address and models, then enter your member key in Magpie.")
		for i, id := range ids {
			ids[i] = url.QueryEscape(id)
		}
		snippet.Content = "https://usemagpie.ai/import#name=Quota%20Hub&chat=" + url.QueryEscape(base) + "&models=" + strings.Join(ids, ",")
	case "api":
		snippet.Name, snippet.Filename, snippet.Format = text("直接 API", "Direct API"), "request.sh", "shell"
		snippet.Instructions = text("先在本机终端设置环境变量 QUOTA_HUB_KEY。命令已填入当前接入地址和所选模型，换部署或模型时替换对应值。", "Set the QUOTA_HUB_KEY environment variable in your local shell. The command uses the current base URL and selected model. Replace those values if you change deployments or models.")
		type message struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		}
		data, _ := json.Marshal(struct {
			Model     string    `json:"model"`
			Messages  []message `json:"messages"`
			MaxTokens int       `json:"max_tokens"`
		}{selected, []message{{"user", text("你好", "Hello")}}, 1})
		snippet.Content = strings.Join([]string{
			"curl -sS '" + base + "/chat/completions' -i -g",
			"  -H \"Authorization: Bearer ${QUOTA_HUB_KEY:?" + text("请先设置成员密钥", "Set your member key first") + "}\"",
			"  -H \"Content-Type: application/json\"",
			"  -d '" + strings.ReplaceAll(string(data), "'", "'\"'\"'") + "'",
		}, " \\\n")
	default:
		return memberSnippet{}, false
	}
	return snippet, true
}
