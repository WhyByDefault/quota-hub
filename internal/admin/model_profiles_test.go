package admin

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"freetier2api-plugin/internal/core"
	"freetier2api-plugin/internal/state"
)

func profileFixture(t *testing.T) (*Catalog, map[string]bool, []core.CachedModel) {
	t.Helper()
	c := newTestCatalog(t)
	active := map[string]bool{}
	for _, id := range []string{"workbuddycn", "workbuddyglobal", "codearts", "traecn", "zcodeglobal", "qodercn"} {
		if _, ok := c.registry.ByID(id); !ok {
			if err := c.registry.Register(&fakeVendor{Meta: core.Meta{VendorID: id, VendorRegion: "cn"}}); err != nil {
				t.Fatal(err)
			}
		}
		active[id] = id != "qodercn"
	}
	var models []core.CachedModel
	add := func(vendor, id, rate string, images, tools bool) {
		models = append(models, core.CachedModel{VendorID: vendor, ID: id, Credits: rate, SupportsImages: images, SupportsTool: tools})
	}
	add("workbuddycn", "DeepSeek-V4.1-Flash", "x0.1", true, true)
	add("workbuddyglobal", "workbuddyglobal-deepseek-v4.1-flash", "0.10X", true, true)
	add("codearts", "deepseek-v4.1-flash", "0.11X", true, true)
	add("traecn", "deepseek-v4.1-flash", "0.10X", false, true)
	add("zcodeglobal", "deepseek-v4.1-flash", "0.10X", true, false)
	add("codearts", "deepseek-v4.1-pro", "0.10X", true, true)
	add("qodercn", "auto", "0.00X", false, false)
	add("workbuddycn", "deepseek-v4.1-flash-1214", "0.11X", true, true)
	add("workbuddycn", "glm-5.3-flash-Official", "0.10X", true, true)
	add("workbuddycn", "auto-chat", "0.00X", false, false)
	add("workbuddycn", "gpt-5.5", "3.25X", true, true)
	add("workbuddycn", "minimax-m4", "0.50X", false, true)
	add("workbuddyglobal", "glm-5.3-flash", "0.10X", true, true)
	add("workbuddycn", "qwen-4-max", "1.00X", false, true)
	add("workbuddycn", "hy4flash", "0.00X", false, true)
	add("workbuddycn", "unknown-rate", "NaN", false, false)
	c.LoadCachedState(models)
	return c, active, models
}

func previewFixture(t *testing.T, c *Catalog, active map[string]bool, current state.State, request modelProfileRequest) (modelProfileDiff, map[string]string, []string, *state.ModelProfileState) {
	t.Helper()
	rules, ok := request.rules()
	if !ok {
		t.Fatal("规则无效")
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.profilePlanLocked(current, c.profileModelsLocked(active), rules)
}

func TestModelProfilesRulesAndSummary(t *testing.T) {
	c, active, _ := profileFixture(t)
	current := c.store.Snapshot()
	diff, aliases, disabled, _ := previewFixture(t, c, active, current, modelProfileRequest{Profile: "balanced"})
	wantAliases := map[string]string{
		"workbuddycn:DeepSeek-V4.1-Flash":                     "ds-v4.1-flash",
		"workbuddyglobal:workbuddyglobal-deepseek-v4.1-flash": "ds-v4.1-flash",
	}
	wantDisabled := []string{"workbuddycn:auto-chat", "workbuddycn:deepseek-v4.1-flash-1214", "workbuddycn:glm-5.3-flash-Official", "workbuddycn:gpt-5.5"}
	if !maps.Equal(aliases, wantAliases) || !slices.Equal(disabled, wantDisabled) {
		t.Fatalf("均衡 aliases=%v, disabled=%v", aliases, disabled)
	}
	if diff.Before != 15 || diff.After != 10 || diff.Merged != 1 || diff.Disabled != 4 || len(diff.Hits) != 6 || len(diff.Changes) != 6 {
		t.Fatalf("预览摘要不符：%+v", diff)
	}

	diff, aliases, _, _ = previewFixture(t, c, active, current, modelProfileRequest{Profile: "minimal"})
	if diff.After != 5 || aliases["workbuddycn:hy4flash"] != "hy4flash-free" || aliases["workbuddycn:qwen-4-max"] != "qwen4-max" {
		t.Fatalf("极简预设未生成五个池：%+v，别名 %v", diff, aliases)
	}

	diff, _, disabled, _ = previewFixture(t, c, active, current, modelProfileRequest{Profile: "free"})
	if diff.After != 1 || !slices.Contains(disabled, "workbuddycn:unknown-rate") {
		t.Fatalf("免费预设摘要：%+v", diff)
	}

	off := false
	diff, _, disabled, _ = previewFixture(t, c, active, current, modelProfileRequest{
		Profile: "balanced", HideOfficial: &off, HideDated: &off, HidePseudo: &off, LimitCredits: &off, Merge: &off,
		ExcludeFamily: []string{" GPT "},
	})
	if diff.After != 14 || !slices.Equal(disabled, []string{"workbuddycn:gpt-5.5"}) || diff.Hits[0].Rule != "family:gpt" {
		t.Fatalf("单项开关未生效：%+v", diff)
	}
}

func TestModelProfilesKeepManualAliasesAndRecompute(t *testing.T) {
	c, active, models := profileFixture(t)
	current := c.store.Snapshot()
	current.ModelAliases = map[string]string{
		"workbuddycn:DeepSeek-V4.1-Flash": "ds-v4.1-flash",
		"codearts:deepseek-v4.1-flash":    "ds-v4.1-flash",
		"traecn:deepseek-v4.1-flash":      "ds-v4.1-flash",
	}
	current.DisabledModels = []string{"qodercn:legacy"}
	_, aliases, disabled, owned := previewFixture(t, c, active, current, modelProfileRequest{Profile: "free"})
	if !maps.Equal(aliases, current.ModelAliases) || slices.Contains(disabled, "qodercn:auto") {
		t.Fatalf("手动设置或休眠渠道被覆盖：%v，%v", aliases, disabled)
	}
	current.ModelAliases, current.DisabledModels, current.ModelProfile = aliases, disabled, owned
	c.LoadCachedState(append(models, core.CachedModel{ID: "new-paid", VendorID: "workbuddycn", Credits: "1.00X"}))
	diff, _, updated, _ := previewFixture(t, c, active, current, modelProfileRequest{Profile: "free"})
	if diff.Disabled != 1 || !slices.Contains(updated, "workbuddycn:new-paid") {
		t.Fatalf("刷新后未重算：%+v", diff)
	}

	active["workbuddycn"] = false
	_, aliases, disabled, _ = previewFixture(t, c, active, current, modelProfileRequest{Profile: "full"})
	if !maps.Equal(aliases, current.ModelAliases) || !slices.Contains(disabled, "workbuddycn:gpt-5.5") ||
		slices.Contains(disabled, "zcodeglobal:deepseek-v4.1-flash") || !slices.Contains(disabled, "qodercn:legacy") {
		t.Fatalf("全量没有只清除活跃渠道的策展条目：%v，%v", aliases, disabled)
	}
}

func TestModelProfilesSameVendorConflictAndUniqueness(t *testing.T) {
	c, active, models := profileFixture(t)
	c.LoadCachedState(append(models, core.CachedModel{ID: "ds-v4.1-flash", VendorID: "workbuddycn"}))
	diff, aliases, _, _ := previewFixture(t, c, active, c.store.Snapshot(), modelProfileRequest{Profile: "balanced"})
	if len(aliases) != 0 || !slices.ContainsFunc(diff.Hits, func(hit modelProfileHit) bool { return hit.Rule == "alias_conflict" }) {
		t.Fatalf("未拦截同渠道缓存 ID 冲突：%v，%+v", aliases, diff)
	}
	c.LoadCachedState(append(models, core.CachedModel{
		ID: "workbuddycn-deepseek-v4.1-flash", VendorID: "workbuddycn", Credits: "0.10X", SupportsImages: true, SupportsTool: true,
	}))
	_, aliases, _, _ = previewFixture(t, c, active, c.store.Snapshot(), modelProfileRequest{Profile: "balanced"})
	if len(aliases) != 2 || aliases["workbuddycn:workbuddycn-deepseek-v4.1-flash"] != "" {
		t.Fatalf("同供应商出现重复别名：%v", aliases)
	}
}

func TestModelProfilesEmptyAndInvalid(t *testing.T) {
	c := newTestCatalog(t)
	diff, _, _, _ := previewFixture(t, c, nil, c.store.Snapshot(), modelProfileRequest{Profile: "free"})
	if diff.Before != 0 || diff.After != 0 || len(diff.PreviewID) != 64 {
		t.Fatalf("空缓存摘要：%+v", diff)
	}
	negative := -1.0
	for _, input := range []modelProfileRequest{
		{Profile: "unknown"}, {Profile: "free", MaxCredits: &negative}, {Profile: "full", ExcludeFamily: []string{"gpt*"}},
	} {
		if _, ok := input.rules(); ok {
			t.Fatalf("接受无效规则：%+v", input)
		}
	}
}

func TestModelProfilesConsoleWiring(t *testing.T) {
	page := Page("/plugins/freetier")
	for _, want := range []string{
		`id="modelProfileForm"`, `value="minimal"`, `value="balanced"`, `value="free"`, `value="full"`,
		`id="modelProfileApply" disabled`, `id="modelProfileResult" role="status"`, `item.textContent = line`,
		`body.preview_id = data.diff.preview_id`, `if (data.restart_pending) syncModelConfig();`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("控制台缺少 %s", want)
		}
	}
}
