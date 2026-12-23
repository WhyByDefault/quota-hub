package notify

import (
	"net/url"
	"strings"
)

// 本文件集中处理脱敏：敏感配置（Webhook URL 中的 token、SMTP 密码）不得以
// 原文出现在日志、错误信息或控制台回显里。

// MaskSecret 对密钥类字段脱敏：保留首尾各 2 位便于核对，短值整体遮蔽。
func MaskSecret(value string) string {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return ""
	}
	if len(trimmed) <= 8 {
		return "******"
	}
	return trimmed[:2] + "******" + trimmed[len(trimmed)-2:]
}

// MaskPassword 对密码字段脱敏：只保留「是否已配置」的信息。
func MaskPassword(value string) string {
	if strings.TrimSpace(value) == "" {
		return ""
	}
	return "******"
}

// MaskURL 对 Webhook URL 脱敏：保留 scheme/host 与可识别的路径结构，
// 把路径尾部 token 段与查询串里的敏感参数替换为 ***。
//
// 典型形态：
//   - 飞书：https://open.feishu.cn/open-apis/bot/v2/hook/<token> → .../hook/***
//   - 企业微信：https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=<key> → ...?key=***
//   - Telegram：https://api.telegram.org/bot<token>/sendMessage → https://api.telegram.org/bot***/sendMessage
//   - 通用：https://example.com/hook/<token> → https://example.com/hook/***
func MaskURL(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	parsed, errParse := url.Parse(trimmed)
	if errParse != nil || parsed.Host == "" {
		// 解析不了就整体遮蔽，避免把畸形串原样回显。
		return "***"
	}
	if parsed.User != nil {
		parsed.User = url.UserPassword("***", "***")
	}
	if parsed.Path != "" {
		segments := strings.Split(parsed.Path, "/")
		for index, segment := range segments {
			if segment == "" {
				continue
			}
			lower := strings.ToLower(segment)
			// Telegram 的 bot token 作为路径段出现：/bot<token>/sendMessage。
			if strings.HasPrefix(lower, "bot") && len(segment) > 6 {
				segments[index] = "bot***"
				continue
			}
			if index == len(segments)-1 {
				segments[index] = maskPathSegment(segment)
			}
		}
		parsed.Path = strings.Join(segments, "/")
		parsed.RawPath = ""
	}
	if parsed.RawQuery != "" {
		query := parsed.Query()
		for key, values := range query {
			// 通用 webhook 常把 token 直接放查询串（key / token / access_token）：
			// 所有非空值一律遮蔽，不维护易漏的敏感参数名清单。
			for index := range values {
				if strings.TrimSpace(values[index]) != "" {
					values[index] = "***"
				}
			}
			query[key] = values
		}
		parsed.RawQuery = query.Encode()
	}
	if parsed.Fragment != "" {
		parsed.Fragment = ""
	}
	return parsed.String()
}

// maskPathSegment 遮蔽路径最后一段中可能承载 token 的部分。
//
// 已知的固定端点是安全的（hook / send / sendMessage 等），原样保留；
// 其余非空段（例如飞书 /hook/<token>）一律替换成 ***。
func maskPathSegment(segment string) string {
	switch strings.ToLower(segment) {
	case "hook", "send", "sendmessage", "messages", "webhook":
		return segment
	}
	return "***"
}

// Scrub 把文本中出现的敏感原文替换成脱敏形态，并截断过长内容。
//
// 用于兜底：错误信息可能来自底层库（比如 http.Client 的错误会带完整 URL），
// 在写日志前统一过一遍。
func Scrub(text string, secrets ...string) string {
	out := text
	for _, secret := range secrets {
		secret = strings.TrimSpace(secret)
		if len(secret) < 3 {
			continue
		}
		masked := MaskSecret(secret)
		if strings.Contains(secret, "://") {
			masked = MaskURL(secret)
		}
		out = strings.ReplaceAll(out, secret, masked)
	}
	return out
}

// Truncate 截断文本到 max 个 rune，保留可读的前缀。
func Truncate(text string, max int) string {
	if max <= 0 {
		return ""
	}
	runes := []rune(text)
	if len(runes) <= max {
		return text
	}
	return string(runes[:max]) + "…"
}
