package admin

import (
	"regexp"
	"sort"
	"strings"
	"testing"
)

// 控制台是双语页面：面向用户的文案一律过 t()，英文版靠 translations 表兜底。
//
// 漏一个键不会报错，只会让英文界面里冒出一句中文——线上漏的正是「全部」和
// 计数括号里的全角「（」：切到英文后渠道页签写着「全部 6」，计数写成「(2 / 6」
// 只有右括号是半角。这类缺陷没有任何运行时信号，只能靠对账守住。
//
// 这里把「页面用到的键」与「translations 定义了的键」逐一对账，缺一个就红。
func TestConsolePageTranslationCoversUsage(t *testing.T) {
	page := Page("/plugins/freetier")

	defined := consoleTranslationKeys(t, page)
	if len(defined) < 200 {
		t.Fatalf("translations 只解析出 %d 个键，解析逻辑可能失效", len(defined))
	}

	// 前面必须是「非标识符字符」：createElement("input")、closest(".card") 里的
	// t( 是单词尾巴，不是翻译调用。不加这个边界，扫出来的全是误报。
	used := regexp.MustCompile(`(?:^|[^A-Za-z0-9_$.])t\("((?:[^"\\]|\\.)*)"\)`).FindAllStringSubmatch(page, -1)
	if len(used) < 100 {
		t.Fatalf("只扫到 %d 处 t() 调用，提取逻辑可能失效", len(used))
	}

	missing := map[string]struct{}{}
	for _, match := range used {
		key := unquoteJSString(match[1])
		if _, ok := defined[key]; !ok {
			missing[key] = struct{}{}
		}
	}
	if len(missing) == 0 {
		return
	}

	keys := make([]string, 0, len(missing))
	for key := range missing {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	t.Fatalf("以下文案调用了 t() 但 translations 里没有对应键，英文界面会直接显示中文：\n  %s",
		strings.Join(keys, "\n  "))
}

func TestConsoleMemberControlsHaveEnglishLabels(t *testing.T) {
	page := Page("/plugins/freetier")
	translations := consoleTranslationBody(t, page)
	for id, english := range map[string]string{
		"memberInviteButton": "Invite member",
		"memberRefresh":      "Refresh members",
		"memberCopy":         "Copy",
		"memberDismiss":      "Close",
	} {
		button := regexp.MustCompile(`<button\b[^>]*\bid="` + id + `"[^>]*>([^<]+)</button>`)
		match := button.FindStringSubmatch(page)
		if len(match) != 2 {
			t.Errorf("未找到成员控件 %s 的静态文案", id)
			continue
		}
		label := strings.TrimSpace(match[1])
		entry := regexp.MustCompile(`"` + regexp.QuoteMeta(label) + `"\s*:\s*"` + regexp.QuoteMeta(english) + `"`)
		if !entry.MatchString(translations) {
			t.Errorf("成员控件 %s 缺少英语翻译 %q", id, english)
		}
	}
}

func TestConsoleMemberGuideHasEnglishTranslations(t *testing.T) {
	translations := consoleTranslationBody(t, Page("/plugins/freetier"))
	for _, label := range []string{
		"打开成员工作台", "请将入口和凭证分别交付。列表中的模型授权在重新签发时生效。",
		"模型授权", "全部启用模型", "指定模型", "不分配模型", "用英文逗号分隔模型 ID",
	} {
		entry := regexp.MustCompile(`"` + regexp.QuoteMeta(label) + `"\s*:\s*"`)
		if !entry.MatchString(translations) {
			t.Errorf("成员工作台引导文案缺少英语翻译：%s", label)
		}
	}
}

// consoleTranslationKeys 从页面里抠出 translations 对象的键集合。
//
// 页面是拼装出来的 JS，不是 JSON：键值对里既有中文全角标点也有转义引号，
// 所以只取对象字面量那一段，再用「字符串后面跟冒号」的形式认键。
func consoleTranslationKeys(t *testing.T, page string) map[string]struct{} {
	t.Helper()
	body := consoleTranslationBody(t, page)
	keys := map[string]struct{}{}
	for _, match := range regexp.MustCompile(`"((?:[^"\\]|\\.)*)"\s*:`).FindAllStringSubmatch(body, -1) {
		keys[unquoteJSString(match[1])] = struct{}{}
	}
	return keys
}

func consoleTranslationBody(t *testing.T, page string) string {
	t.Helper()
	const marker = "var translations = {"
	start := strings.Index(page, marker)
	if start < 0 {
		t.Fatal("页面里找不到 translations 定义")
	}
	end := strings.Index(page[start:], "\n  };")
	if end < 0 {
		t.Fatal("translations 对象没有按预期收尾")
	}
	return page[start : start+end]
}

// unquoteJSString 只处理扫描时会遇到的两种转义：\" 和 \\。
func unquoteJSString(raw string) string {
	if !strings.Contains(raw, `\`) {
		return raw
	}
	return strings.NewReplacer(`\"`, `"`, `\\`, `\`).Replace(raw)
}
