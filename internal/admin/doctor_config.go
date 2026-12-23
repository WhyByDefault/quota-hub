package admin

import (
	"fmt"
	"strings"
)

func (r *doctorReport) checkConfig(path string, plugin map[string]string) string {
	for _, key := range []string{"notify_smtp_password", "notify_webhook_url"} {
		value, exists := plugin[key]
		if !exists || (strings.TrimSpace(value) == "" && (key == "notify_webhook_url" || strings.TrimSpace(plugin["notify_smtp_username"]) == "")) {
			continue
		}
		if isPlaceholder(value) {
			r.add("config", "config_key_placeholder", "warning", "plugins.configs.freetier."+key, "填写有效的通知凭据或关闭相应通知通道。")
		}
	}
	raw, err := readDiagnosticFile(path, 4<<20)
	if err != nil {
		r.add("config", "host_config_unavailable", "info", "config.yaml", "无法读取宿主工作目录的 config.yaml，请在宿主配置中核对 API Key 和管理密钥。")
		return ""
	}
	management, _ := doctorConfigField(string(raw), "management", "secret-key")
	keys, present := doctorConfigField(string(raw), "access", "api-keys")
	if !present {
		keys, _ = doctorConfigField(string(raw), "", "api-keys")
	}
	if len(management) == 0 {
		management, _ = doctorConfigField(string(raw), "remote-management", "secret-key")
	}
	for _, field := range []struct {
		name   string
		values []string
	}{{"management.secret-key", management}, {"access.api-keys", keys}} {
		if len(field.values) == 0 {
			r.add("config", "config_key_placeholder", "warning", field.name, "检查宿主配置并设置有效密钥。")
		}
		for index, value := range field.values {
			if isPlaceholder(value) {
				target := field.name
				if field.name == "access.api-keys" {
					target = fmt.Sprintf("%s[%d]", target, index+1)
				}
				r.add("config", "config_key_placeholder", "warning", target, "替换宿主配置中的空值或示例密钥。")
			}
		}
	}
	authDir, present := doctorConfigField(string(raw), "oauth", "auth-dir")
	if !present {
		authDir, _ = doctorConfigField(string(raw), "", "auth-dir")
	}
	if len(authDir) == 1 {
		return authDir[0]
	}
	return ""
}

func isPlaceholder(value string) bool {
	value = strings.ToLower(strings.TrimSpace(value))
	switch value {
	case "", "null", "~", "changeme", "example", "placeholder":
		return true
	}
	for _, prefix := range []string{"change_me", "change-me", "your-api-key", "your_api_key", "example-", "replace_me", "replace-me", "${", "<"} {
		if strings.HasPrefix(value, prefix) || strings.HasSuffix(value, "/"+prefix) {
			return true
		}
	}
	return false
}

// doctorConfigField 只读取 CPA 模板中的块映射、标量及标量列表。
func doctorConfigField(raw, section, field string) ([]string, bool) {
	inSection, found := section == "", false
	fieldIndent := 0
	var values []string
	for _, line := range strings.Split(raw, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		indent := len(line) - len(strings.TrimLeft(line, " \t"))
		if found {
			if indent >= fieldIndent && strings.HasPrefix(trimmed, "- ") {
				_, value, _ := doctorYAMLLine("value: " + strings.TrimSpace(trimmed[2:]))
				values = append(values, value)
				continue
			}
			break
		}
		key, value, ok := doctorYAMLLine(line)
		if !ok {
			continue
		}
		if indent == 0 && section != "" {
			inSection = key == section && value == ""
			continue
		}
		if !inSection || key != field || (section == "") != (indent == 0) {
			continue
		}
		found, fieldIndent = true, indent
		switch {
		case strings.HasPrefix(value, "[") && strings.HasSuffix(value, "]"):
			for _, entry := range strings.Split(value[1:len(value)-1], ",") {
				values = append(values, strings.Trim(strings.TrimSpace(entry), `"'`))
			}
		case value != "":
			values = append(values, value)
		}
	}
	return values, found
}

// doctorYAMLLine 兼容模板的单行注释和带引号标量。
func doctorYAMLLine(line string) (string, string, bool) {
	var quote rune
	for index, char := range line {
		switch {
		case quote != 0 && char == quote && (index == 0 || line[index-1] != '\\'):
			quote = 0
		case quote == 0 && (char == '"' || char == '\''):
			quote = char
		case quote == 0 && char == '#' && (index == 0 || line[index-1] == ' ' || line[index-1] == '\t'):
			return splitConfigLine(strings.TrimSpace(line[:index]))
		}
	}
	return splitConfigLine(line)
}
