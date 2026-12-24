package admin

import (
	"encoding/json"
	"net/url"
	"slices"
	"strings"
	"testing"
)

func TestMemberExportContracts(t *testing.T) {
	const base = "https://quota.example/proxy/v1"
	available := []MemberModel{{ID: "a"}, {ID: "z/1+2"}, {ID: "zz"}}
	files := map[string]string{"opencode": "opencode.json", "cherry-studio": "cherry-studio.txt", "cc-switch": "quota-hub-global.json", "magpie": "magpie.txt", "api": "request.sh"}
	for client, file := range files {
		zh, ok := buildMemberSnippet(client, "z/1+2", base, "zh", available)
		en, translated := buildMemberSnippet(client, "z/1+2", base, "en", available)
		if !ok || !translated || zh.Instructions == en.Instructions || zh.Filename != file || zh.ID != client || zh.Model != "z/1+2" || zh.BaseURL != base {
			t.Fatalf("%s 导出基本字段不符", client)
		}
		for _, snippet := range []memberSnippet{zh, en} {
			if strings.Contains(snippet.Content, clientKeyPlaceholder) || strings.Contains(snippet.Content, "qh-member-") || strings.Contains(snippet.Content, "qh-session-") {
				t.Fatalf("%s 包含不应出现的密钥字段", client)
			}
			switch client {
			case "opencode", "cc-switch":
				var config struct {
					Schema    string `json:"$schema"`
					Model     string
					Providers map[string]struct {
						Name, Package string
						Settings      map[string]string
						Models        map[string]struct{ Name string }
					}
				}
				if err := json.Unmarshal([]byte(snippet.Content), &config); err != nil {
					t.Fatal(err)
				}
				provider := config.Providers["quota-hub"]
				if config.Schema != "https://opencode.ai/config.json" || config.Model != "quota-hub/z/1+2" ||
					provider.Name != "Quota Hub" || provider.Package != "@opencode/ai/providers/openai-compatible" ||
					provider.Settings["baseURL"] != base || provider.Settings["apiKey"] != "{env:QUOTA_HUB_KEY}" ||
					len(provider.Models) != len(available) || !strings.Contains(snippet.Content, "\"models\": {\n        \"z/1+2\":") {
					t.Fatalf("%s 须使用完整的 OpenCode 2.x 格式并优先选中模型", client)
				}
				for _, model := range available {
					if provider.Models[model.ID].Name != model.ID {
						t.Fatal("目录名称不一致")
					}
				}
			case "cherry-studio":
				if len(snippet.Fields) != 7 || snippet.Fields[2].Value != "https://quota.example/proxy" ||
					snippet.Fields[3].Copyable || snippet.Fields[4].Value != "z/1+2" {
					t.Fatal("Cherry Studio 应提供根地址、手填密钥及逐个模型")
				}
				lines := strings.Split(snippet.Content, "\n")
				for i, field := range snippet.Fields {
					if !strings.HasPrefix(lines[i], field.Label) || !strings.HasSuffix(lines[i], field.Value) || field.Copyable != (i != 3) {
						t.Fatal("清单与复制字段不一致")
					}
				}
			case "magpie":
				prefix, fragment, ok := strings.Cut(snippet.Content, "#")
				args, err := url.ParseQuery(fragment)
				if !ok || prefix != "https://usemagpie.ai/import" || err != nil || len(args) != 3 || args.Get("name") != "Quota Hub" || args.Get("chat") != base ||
					!slices.Equal(strings.Split(args.Get("models"), ","), []string{"z/1+2", "a", "zz"}) {
					t.Fatal("Magpie 应使用 HTTPS 片段并保留模型名")
				}
			case "api":
				if !strings.HasPrefix(snippet.Content, "curl -sS '"+base+"/chat/completions' ") || !strings.Contains(snippet.Content, "${QUOTA_HUB_KEY:?") ||
					!strings.Contains(snippet.Content, `{"model":"z/1+2","messages":[{"role":"user","content":`) || strings.Contains(snippet.Content, "zz") {
					t.Fatal("最小调用只应使用所选模型")
				}
			}
		}
	}
}

func TestMemberExportRejectsUnsafeValues(t *testing.T) {
	const base = "https://quota.example/v1"
	for _, address := range []string{"", "file:///v1", "https://user@quota.example/v1", "https://quota.example/v1?key=test", "https://quota.example:/v1", "https://quota.example:65536/v1",
		"https://quota.example/../v1", "https://quota.example/qh-member-example/v1", "https://quota.example/qh-session-example/v1", "https://quota.example/$(id)/v1", "https://quota.example/a;exit/v1", "https://quota.example/v1#other"} {
		if validMemberBase(address, "") {
			t.Fatalf("不安全地址 %q", address)
		}
	}
	if !validMemberBase("http://[::1]:8317/v1", "http://[::1]:8317") || validMemberBase(base, "https://wrong.example") {
		t.Fatal("地址与来源必须一致")
	}
	for _, alias := range []string{"", "qh-member-example", "qh-session-example", "bad,name", "bad name", "{env:NAME}", "a\nb", strings.Repeat("z", 257)} {
		if _, ok := buildMemberSnippet("opencode", alias, base, "zh", []MemberModel{{ID: alias}}); ok {
			t.Fatal("不安全的别名不应导出")
		}
	}
	if _, ok := buildMemberSnippet("opencode", "other", base, "zh", []MemberModel{{ID: "a"}}); ok {
		t.Fatal("不能导出未授权模型")
	}
	if _, ok := buildMemberSnippet("unknown", "a", base, "zh", []MemberModel{{ID: "a"}}); ok {
		t.Fatal("未知客户端应拒绝")
	}
	shell, ok := buildMemberSnippet("api", "a'b", base, "zh", []MemberModel{{ID: "a'b"}})
	if !ok || !strings.Contains(shell.Content, `a'"'"'b`) {
		t.Fatal("单引号需要按 shell 语义转义")
	}
}
