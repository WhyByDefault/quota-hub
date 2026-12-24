package admin

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"math"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"freetier2api-plugin/cpasdk/pluginapi"
	"freetier2api-plugin/internal/core"
	"freetier2api-plugin/internal/hostbridge"
	"freetier2api-plugin/internal/state"
)

type modelProfileRequest struct {
	Profile       string   `json:"profile"`
	HideOfficial  *bool    `json:"hide_official"`
	HideDated     *bool    `json:"hide_dated"`
	HidePseudo    *bool    `json:"hide_pseudo"`
	Merge         *bool    `json:"merge"`
	LimitCredits  *bool    `json:"limit_credits"`
	MaxCredits    *float64 `json:"max_credits"`
	ExcludeFamily []string `json:"exclude_families"`
	PreviewID     string   `json:"preview_id,omitempty"`
}

type modelProfileRules struct {
	Profile       string   `json:"profile"`
	HideOfficial  bool     `json:"hide_official"`
	HideDated     bool     `json:"hide_dated"`
	HidePseudo    bool     `json:"hide_pseudo"`
	Merge         bool     `json:"merge"`
	LimitCredits  bool     `json:"limit_credits"`
	MaxCredits    float64  `json:"max_credits"`
	ExcludeFamily []string `json:"exclude_families"`
}

func (r modelProfileRequest) rules() (modelProfileRules, bool) {
	out := modelProfileRules{Profile: r.Profile}
	switch r.Profile {
	case "minimal", "balanced", "free":
		out.HideOfficial, out.HideDated, out.HidePseudo, out.Merge, out.LimitCredits = true, true, true, true, true
		if r.Profile == "minimal" {
			out.MaxCredits = 1
		}
		if r.Profile == "balanced" {
			out.MaxCredits = 2
		}
	case "full":
	default:
		return out, false
	}
	for _, override := range []struct {
		target *bool
		value  *bool
	}{
		{&out.HideOfficial, r.HideOfficial}, {&out.HideDated, r.HideDated}, {&out.HidePseudo, r.HidePseudo},
		{&out.Merge, r.Merge}, {&out.LimitCredits, r.LimitCredits},
	} {
		if override.value != nil {
			*override.target = *override.value
		}
	}
	if r.MaxCredits != nil {
		if *r.MaxCredits < 0 || math.IsNaN(*r.MaxCredits) || math.IsInf(*r.MaxCredits, 0) {
			return out, false
		}
		out.MaxCredits = *r.MaxCredits
	}
	if len(r.ExcludeFamily) > 32 {
		return out, false
	}
	for _, name := range r.ExcludeFamily {
		name = strings.ToLower(strings.TrimSpace(name))
		if !profileSlug.MatchString(name) || len(name) > 64 {
			return out, false
		}
		out.ExcludeFamily = append(out.ExcludeFamily, name)
	}
	slices.Sort(out.ExcludeFamily)
	out.ExcludeFamily = slices.Compact(out.ExcludeFamily)
	return out, true
}

type modelProfileDiff struct {
	Before    int                  `json:"before"`
	After     int                  `json:"after"`
	Merged    int                  `json:"merged"`
	Disabled  int                  `json:"disabled"`
	Enabled   int                  `json:"enabled"`
	Changes   []modelProfileChange `json:"changes"`
	Hits      []modelProfileHit    `json:"hits"`
	PreviewID string               `json:"preview_id"`
}

type modelProfileChange struct {
	Model       string `json:"model"`
	BeforeAlias string `json:"before_alias,omitempty"`
	AfterAlias  string `json:"after_alias,omitempty"`
	Disabled    bool   `json:"disabled"`
	WasDisabled bool   `json:"was_disabled"`
}

type modelProfileHit struct {
	Model string `json:"model"`
	Rule  string `json:"rule"`
}

type profileModel struct {
	core.CachedModel
	key, aliasKey, slug, short string
	active, extra              bool
	channels                   []string
}

type profilePool struct {
	name         string
	rate         float64
	images, tool bool
}

var (
	profileSlug       = regexp.MustCompile(`^[a-z0-9]+([._-][a-z0-9]+)*$`)
	profileDate       = regexp.MustCompile(`-(20[0-9]{2}-[01][0-9]-[0-3][0-9]|20[0-9]{2}[01][0-9][0-3][0-9]|[01][0-9][0-3][0-9])$`)
	profileVersion    = regexp.MustCompile(`^-(v?[0-9]+(\.[0-9]+)*)(-|$)`)
	minimalModelNames = map[string]string{
		"deepseek-v4.1-flash": "ds-v4.1-flash",
		"glm-5.3-flash":       "glm-5.3-flash",
		"hy4flash-free":       "hy4flash-free",
		"minimax-m4":          "minimax-m4",
		"qwen4-max":           "qwen4-max",
	}
	errProfileStale = errors.New("模型或配置已变化，请重新预览")
)

func profileName(vendor, id string) string {
	slug := strings.ToLower(strings.TrimSpace(id))
	slug = strings.TrimPrefix(slug, vendor+"-")
	slug = strings.ReplaceAll(slug, "_", "-")
	// 仅归一化已知族的版本拼写，保留代际、pro/flash 等档位与后缀。
	for _, family := range []string{"deepseek", "glm", "qwen", "minimax", "gemini", "gpt"} {
		if !strings.HasPrefix(slug, family) {
			continue
		}
		version := strings.TrimPrefix(slug, family)
		if family == "qwen" {
			slug = family + profileVersion.ReplaceAllString(version, "$1$3")
		} else if len(version) > 0 && version[0] >= '0' && version[0] <= '9' {
			slug = family + "-" + version
		}
		break
	}
	return slug
}

func profileRate(credits string) (float64, bool) {
	value := strings.ToLower(strings.TrimSpace(credits))
	if value == "免费" || value == "free" {
		return 0, true
	}
	value = strings.TrimSpace(strings.TrimSuffix(strings.TrimSuffix(strings.TrimPrefix(value, "x"), "×"), "x"))
	rate, err := strconv.ParseFloat(value, 64)
	return rate, err == nil && rate >= 0 && !math.IsInf(rate, 0)
}

func (r modelProfileRules) exclusions(model profileModel, rate float64, known bool) []string {
	var hits []string
	slug := model.slug
	if r.HideOfficial && strings.HasSuffix(slug, "-official") {
		hits = append(hits, "official")
	}
	if r.HideDated && profileDate.MatchString(strings.TrimSuffix(slug, "-official")) {
		hits = append(hits, "dated")
	}
	if r.HidePseudo && (slug == "auto" || strings.HasPrefix(slug, "auto-") || slug == "balanced-model" || slug == "default-model") {
		hits = append(hits, "pseudo")
	}
	if r.LimitCredits && ((known && rate > r.MaxCredits) || (!known && r.MaxCredits == 0)) {
		hits = append(hits, "credits")
	}
	for _, family := range r.ExcludeFamily {
		if strings.HasPrefix(slug, family) {
			hits = append(hits, "family:"+family)
		}
	}
	if r.Profile == "minimal" && minimalModelNames[slug] == "" {
		hits = append(hits, "minimal")
	}
	return hits
}

func modelPool(model profileModel, rate float64) profilePool {
	return profilePool{model.short, rate, model.SupportsImages, model.SupportsTool}
}

func (c *Catalog) profileModelsLocked(active map[string]bool) []profileModel {
	var models []profileModel
	seen := map[string]bool{}
	add := func(item core.CachedModel, extra bool) {
		vendor := cachedVendorID(item)
		id := strings.TrimSpace(item.ID)
		if id == "" || seen[aliasScopedKey(vendor, id)] {
			return
		}
		seen[aliasScopedKey(vendor, id)] = true
		item.ID, item.VendorID = id, vendor
		slug := profileName(vendor, id)
		if rate, known := profileRate(item.Credits); slug == "hy4flash" && known && rate == 0 {
			slug = "hy4flash-free"
		}
		models = append(models, profileModel{
			CachedModel: item, key: c.registry.ModelKeyFor(vendor, id), aliasKey: aliasScopedKey(vendor, id),
			slug: slug, short: core.FirstNonEmpty(minimalModelNames[slug], slug),
			active: active[vendor] && core.RealmEnabled(c.settings.EnabledRealms, item.Realm), extra: extra,
		})
	}
	for _, item := range c.cachedStateLocked() {
		add(item, false)
	}
	for _, entry := range c.settings.ExtraModels {
		prefix, bare := c.registry.SplitModelID(entry)
		for _, vendor := range c.registry.Vendors() {
			if prefix != "" && !c.prefixCoversVendor(prefix, vendor.ID()) {
				continue
			}
			if core.RealmEnabled(c.settings.EnabledRealms, vendor.Region()) {
				add(core.CachedModel{ID: bare, VendorID: vendor.ID(), Realm: vendor.Region()}, true)
			}
		}
	}
	slices.SortFunc(models, func(a, b profileModel) int { return cmp.Compare(a.aliasKey, b.aliasKey) })
	return models
}

func (c *Catalog) profilePlanLocked(current state.State, models []profileModel, rules modelProfileRules) (modelProfileDiff, map[string]string, []string, *state.ModelProfileState) {
	diff := modelProfileDiff{Changes: []modelProfileChange{}, Hits: []modelProfileHit{}}
	aliases := maps.Clone(current.ModelAliases)
	if aliases == nil {
		aliases = map[string]string{}
	}
	disabled := map[string]bool{}
	for _, key := range current.DisabledModels {
		disabled[key] = true
	}
	owned := &state.ModelProfileState{Aliases: map[string]string{}}
	activeAliases, activeDisabled := map[string]bool{}, map[string]bool{}
	canonical := map[string]string{}
	for _, model := range models {
		if model.active && !model.extra {
			activeAliases[model.aliasKey], activeDisabled[model.key] = true, true
		}
	}
	if previous := current.ModelProfile; previous != nil {
		// 已被手动修改、暂时下线或从缓存消失的条目保持原样。
		for key, alias := range previous.Aliases {
			if aliases[key] == alias {
				if activeAliases[key] {
					delete(aliases, key)
				} else {
					owned.Aliases[key] = alias
				}
			}
		}
		for _, key := range previous.Disabled {
			if disabled[key] {
				if activeDisabled[key] {
					delete(disabled, key)
				} else {
					owned.Disabled = append(owned.Disabled, key)
				}
			}
		}
	}
	baseDisabled := c.disabledSetLocked(slices.Collect(maps.Keys(disabled)))
	for _, key := range slices.Sorted(maps.Keys(aliases)) {
		canonical[c.canonicalAliasKey(key)] = aliases[key]
	}
	disable := func(model profileModel, hits []string) {
		owned.Disabled = append(owned.Disabled, model.key)
		disabled[model.key] = true
		for _, hit := range hits {
			diff.Hits = append(diff.Hits, modelProfileHit{model.key, hit})
		}
	}
	groups := map[profilePool][]profileModel{}
	for _, model := range models {
		if !model.active || model.extra || canonical[model.aliasKey] != "" || baseDisabled[model.ID] || baseDisabled[model.key] {
			continue
		}
		if model.channels != nil && !slices.ContainsFunc(model.channels, func(key string) bool {
			accountID, _, _ := strings.Cut(key, ".")
			mode := current.ModelAvailability[key].Mode
			return mode != state.ModelDisabled && mode != state.ModelExcluded &&
				current.ChannelHealth[key].ManualReason == "" && current.ChannelHealth[accountID].ManualReason == ""
		}) {
			continue
		}
		rate, known := profileRate(model.Credits)
		if hits := rules.exclusions(model, rate, known); len(hits) != 0 {
			disable(model, hits)
			continue
		}
		if rules.Merge && profileSlug.MatchString(model.short) {
			if !known {
				rate = math.Inf(1)
			}
			key := modelPool(model, rate)
			groups[key] = append(groups[key], model)
		}
	}
	c.poolProfileModels(models, groups, baseDisabled, canonical, aliases, owned, &diff, rules.Profile == "minimal", disable)
	slices.Sort(owned.Disabled)

	beforeDisabled := c.disabledSetLocked(current.DisabledModels)
	keys := slices.Sorted(maps.Keys(disabled))
	afterDisabled := c.disabledSetLocked(keys)
	diff.Before = c.profileModelCount(models, current.ModelAliases, beforeDisabled)
	diff.After = c.profileModelCount(models, aliases, afterDisabled)
	beforeAliases := map[string]string{}
	for _, key := range slices.Sorted(maps.Keys(current.ModelAliases)) {
		beforeAliases[c.canonicalAliasKey(key)] = current.ModelAliases[key]
	}
	for _, model := range models {
		was := beforeDisabled[model.key] || beforeDisabled[model.ID]
		now := afterDisabled[model.key] || afterDisabled[model.ID]
		old, next := beforeAliases[model.aliasKey], canonical[model.aliasKey]
		if was == now && old == next {
			continue
		}
		diff.Changes = append(diff.Changes, modelProfileChange{model.key, old, next, now, was})
		if was && !now {
			diff.Enabled++
		}
		if !was && now {
			diff.Disabled++
		}
	}
	slices.SortFunc(diff.Hits, func(a, b modelProfileHit) int {
		return cmp.Or(cmp.Compare(a.Model, b.Model), cmp.Compare(a.Rule, b.Rule))
	})
	activeKeys := []string{}
	for _, model := range models {
		if model.active {
			activeKeys = append(activeKeys, model.aliasKey)
		}
	}
	// 将确认绑定到规则、当前设置及实际可操作的模型集合。
	raw, _ := json.Marshal(struct {
		Rules                         modelProfileRules
		Diff                          modelProfileDiff
		Models                        []profileModel
		ActiveKeys                    []string
		CurrentAliases, NextAliases   map[string]string
		CurrentDisabled, NextDisabled []string
	}{rules, diff, models, activeKeys, current.ModelAliases, aliases, current.DisabledModels, keys})
	digest := sha256.Sum256(raw)
	diff.PreviewID = hex.EncodeToString(digest[:])
	return diff, aliases, keys, owned
}

func (c *Catalog) poolProfileModels(models []profileModel, groups map[profilePool][]profileModel, baseDisabled map[string]bool, canonical, aliases map[string]string,
	owned *state.ModelProfileState, diff *modelProfileDiff, minimal bool, disable func(profileModel, []string)) {
	byName := map[string][]profilePool{}
	for group := range groups {
		byName[group.name] = append(byName[group.name], group)
	}
	savedAliases := map[string][]string{}
	modelsByAliasKey := map[string]profileModel{}
	for _, model := range models {
		modelsByAliasKey[model.aliasKey] = model
	}
	for key, alias := range canonical {
		name := strings.ToLower(strings.TrimSpace(alias))
		savedAliases[name] = append(savedAliases[name], key)
	}
	addAlias := func(model profileModel, alias string) {
		aliases[model.aliasKey], canonical[model.aliasKey], owned.Aliases[model.aliasKey] = alias, alias, alias
		diff.Hits = append(diff.Hits, modelProfileHit{model.key, "pool"})
	}
	for _, name := range slices.Sorted(maps.Keys(byName)) {
		pools := byName[name]
		slices.SortFunc(pools, func(a, b profilePool) int {
			return cmp.Or(cmp.Compare(a.rate, b.rate), cmp.Compare(len(groups[b]), len(groups[a])),
				cmp.Compare(groups[a][0].aliasKey, groups[b][0].aliasKey))
		})
		if keys := savedAliases[name]; len(keys) != 0 {
			c.extendManualProfilePool(models, modelsByAliasKey, pools, groups, baseDisabled, canonical, keys, diff, minimal, addAlias, disable)
			continue
		}
		for _, group := range pools {
			candidates := groups[group]
			var chosen []profileModel
			chosenKeys, vendors := map[string]bool{}, map[string]bool{}
			for _, model := range candidates {
				if vendors[model.VendorID] || (math.IsInf(group.rate, 1) && len(chosen) > 0) {
					continue
				}
				vendors[model.VendorID], chosenKeys[model.aliasKey] = true, true
				chosen = append(chosen, model)
			}
			if len(chosen) < 2 && !minimal {
				continue
			}
			conflict := slices.ContainsFunc(models, func(model profileModel) bool {
				return !chosenKeys[model.aliasKey] && ((vendors[model.VendorID] && strings.EqualFold(model.ID, name)) ||
					strings.EqualFold(c.taggedModelID(model.VendorID, model.ID), name))
			})
			if conflict {
				for _, model := range chosen {
					diff.Hits = append(diff.Hits, modelProfileHit{model.key, "alias_conflict"})
				}
				continue
			}
			for _, model := range chosen {
				addAlias(model, name)
			}
			diff.Merged += len(chosen) - 1
			if minimal {
				for _, other := range pools {
					for _, model := range groups[other] {
						if !chosenKeys[model.aliasKey] {
							disable(model, []string{"minimal_pool"})
						}
					}
				}
			}
			break
		}
	}
}

// extendManualProfilePool 仅扩展可验证且已有可见模型的手动池。
func (c *Catalog) extendManualProfilePool(models []profileModel, modelsByAliasKey map[string]profileModel, pools []profilePool,
	groups map[profilePool][]profileModel, baseDisabled map[string]bool, canonical map[string]string, keys []string,
	diff *modelProfileDiff, minimal bool, addAlias func(profileModel, string), disable func(profileModel, []string)) {
	vendors := map[string]bool{}
	var anchor profilePool
	var alias string
	compatible, visible := true, false
	for _, key := range keys {
		vendor, _, _ := strings.Cut(key, ":")
		vendors[vendor] = true
		model, found := modelsByAliasKey[key]
		rate, known := profileRate(model.Credits)
		group := modelPool(model, rate)
		if !found || model.extra || !known || group.name != pools[0].name || (alias != "" && (anchor != group || alias != strings.TrimSpace(canonical[key]))) {
			compatible = false
			break
		}
		anchor, alias = group, strings.TrimSpace(canonical[key])
		visible = visible || (model.active && !baseDisabled[model.ID] && !baseDisabled[model.key])
	}
	if compatible && visible {
		for _, model := range models {
			existing := strings.TrimSpace(canonical[model.aliasKey])
			rate, known := profileRate(model.Credits)
			if model.active && !model.extra && !baseDisabled[model.ID] && !baseDisabled[model.key] &&
				existing != "" && !strings.EqualFold(existing, alias) && known && modelPool(model, rate) == anchor {
				diff.Hits = append(diff.Hits, modelProfileHit{model.key, "manual_alias_preserved"})
			}
		}
	}

	for _, group := range pools {
		for _, model := range groups[group] {
			switch {
			case compatible && visible && group != anchor && minimal:
				disable(model, []string{"minimal_pool"})
			case !compatible || !visible || group != anchor:
				diff.Hits = append(diff.Hits, modelProfileHit{model.key, "manual_pool_mismatch"})
			case vendors[model.VendorID] || c.aliasConflictsLocked(model.VendorID, model.ID, alias) != "" ||
				slices.ContainsFunc(models, func(other profileModel) bool {
					return other.aliasKey != model.aliasKey && ((other.VendorID == model.VendorID && strings.EqualFold(other.ID, alias)) ||
						strings.EqualFold(c.taggedModelID(other.VendorID, other.ID), alias))
				}):
				diff.Hits = append(diff.Hits, modelProfileHit{model.key, "alias_conflict"})
			default:
				vendors[model.VendorID] = true
				addAlias(model, alias)
				diff.Merged++
			}
		}
	}
}

// profileModelCount 模拟模型注册的禁用、别名、渠道前缀和同名去重。
func (c *Catalog) profileModelCount(models []profileModel, aliases map[string]string, disabled map[string]bool) int {
	canonical := map[string]string{}
	for _, key := range slices.Sorted(maps.Keys(aliases)) {
		canonical[c.canonicalAliasKey(key)] = strings.TrimSpace(aliases[key])
	}
	visible := func(m profileModel) bool {
		return (m.active || m.extra) && !disabled[m.key] && !disabled[m.ID]
	}
	present := map[string]bool{}
	for _, model := range models {
		if visible(model) && !model.extra {
			present[aliasScopedKey(model.VendorID, strings.ToLower(model.ID))] = true
		}
	}
	ids := map[string]bool{}
	for _, model := range models {
		if !visible(model) {
			continue
		}
		alias := canonical[model.aliasKey]
		id := model.ID
		tag := c.taggedModelID(model.VendorID, id)
		switch {
		case alias != "" && (model.extra || strings.EqualFold(alias, id) || !present[aliasScopedKey(model.VendorID, strings.ToLower(alias))]):
			id = alias
		case alias == "" && (model.extra || !present[aliasScopedKey(model.VendorID, strings.ToLower(tag))]):
			id = tag
		}
		ids[strings.ToLower(id)] = true
	}
	return len(ids)
}

func (s *Service) handleModelProfile(req pluginapi.ManagementRequest, action string) pluginapi.ManagementResponse {
	manager := s.deps.Model()
	if manager == nil || manager.store == nil {
		return modelProfileError(http.StatusServiceUnavailable, "模型状态不可用")
	}
	if action == "rollback" {
		manager.mu.Lock()
		defer manager.mu.Unlock()
		err := manager.store.RollbackModelProfile()
		switch {
		case errors.Is(err, state.ErrNoModelProfileBackup):
			return modelProfileError(http.StatusConflict, err.Error())
		case errors.Is(err, state.ErrMissingModelProfileBackup), errors.Is(err, state.ErrInvalidModelProfileBackup),
			errors.Is(err, state.ErrModelProfileBackupVersion):
			return modelProfileError(http.StatusInternalServerError, err.Error())
		case err != nil:
			return modelProfileError(http.StatusInternalServerError, "无法读取快照或写入模型状态")
		}
		manager.reloadModelSettingsLocked(manager.store.Snapshot())
		return JSONResponse(http.StatusOK, map[string]any{"ok": true, "restart_pending": true, "can_rollback": canRollbackModelProfile(manager.store.Snapshot())})
	}
	body, err := decodeRequest[modelProfileRequest](req.Body)
	if err != nil {
		return BadJSONRequestResponse()
	}
	rules, valid := body.rules()
	if !valid || (action == "apply" && len(body.PreviewID) != 64) {
		return modelProfileError(http.StatusBadRequest, "模型预设、规则或预览编号无效")
	}
	ctx, cancel := hostbridge.ManagementContext(req, requestTimeout)
	defer cancel()
	active := s.hostActiveVendors(ctx, hostbridge.RequestCallbackID(req))
	var channels map[string][]string
	if backend, ok := s.deps.(interface {
		ModelProfileChannels(context.Context) (map[string][]string, error)
	}); ok {
		channels, err = backend.ModelProfileChannels(ctx)
		if err != nil {
			return modelProfileError(http.StatusServiceUnavailable, "无法读取渠道模型状态")
		}
	}
	manager.mu.Lock()
	defer manager.mu.Unlock()
	models := manager.profileModelsLocked(active)
	for i := range models {
		models[i].channels = channels[models[i].aliasKey]
	}
	if action == "preview" {
		current := manager.store.Snapshot()
		diff, _, _, _ := manager.profilePlanLocked(current, models, rules)
		return JSONResponse(http.StatusOK, map[string]any{
			"ok": true, "diff": diff, "rules": rules, "can_rollback": canRollbackModelProfile(current),
		})
	}
	var diff modelProfileDiff
	changed, err := manager.store.ApplyModelProfile(func(current state.State) (map[string]string, []string, *state.ModelProfileState, error) {
		nextDiff, aliases, disabled, owned := manager.profilePlanLocked(current, models, rules)
		diff = nextDiff
		if diff.PreviewID != body.PreviewID {
			return nil, nil, nil, errProfileStale
		}
		if maps.Equal(current.ModelAliases, aliases) && slices.Equal(slices.Sorted(slices.Values(current.DisabledModels)), disabled) {
			return nil, nil, nil, nil
		}
		return aliases, disabled, owned, nil
	})
	if errors.Is(err, errProfileStale) {
		return modelProfileError(http.StatusConflict, err.Error())
	}
	if err != nil {
		return modelProfileError(http.StatusInternalServerError, "无法备份或写入模型状态")
	}
	current := manager.store.Snapshot()
	if changed {
		manager.reloadModelSettingsLocked(current)
	}
	return JSONResponse(http.StatusOK, map[string]any{"ok": true, "diff": diff, "changed": changed, "restart_pending": current.RestartPending, "can_rollback": canRollbackModelProfile(current)})
}

func canRollbackModelProfile(current state.State) bool {
	return current.ModelProfile != nil && current.ModelProfile.Backup != ""
}

func modelProfileError(status int, message string) pluginapi.ManagementResponse {
	return JSONResponse(status, map[string]any{"ok": false, "error": message})
}
