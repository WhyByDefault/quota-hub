package admin

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"time"

	"freetier2api-plugin/cpasdk/pluginapi"
	"freetier2api-plugin/internal/core"
	"freetier2api-plugin/internal/state"
)

const freePoolAuditLimit = 100

type freePoolTarget struct {
	vendor string
	model  string
}

type catalogRateScope struct {
	vendor  string
	account string
}

type freePoolCatalog struct {
	revision    uint64
	paused      bool
	resumedAt   time.Time
	failedAt    map[string]time.Time
	targets     map[string][]freePoolTarget
	live        map[catalogRateScope]map[string]string
	invalidated map[string]map[string]time.Time
	probes      map[string]chan struct{}
	now         func() time.Time
	alert       func(state.FreePoolChange)
}

func (c *Catalog) SetFreePoolHooks(now func() time.Time, alert func(state.FreePoolChange)) {
	c.freePools.now, c.freePools.alert = now, alert
}

// PauseFreePoolEvidence 隔离供应商或存储配置重载前后的目录观察。
func (c *Catalog) PauseFreePoolEvidence() func() {
	c.mu.Lock()
	c.freePools.paused = true
	c.freePools.revision++
	clear(c.freePools.live)
	clear(c.freePools.failedAt)
	clear(c.freePools.invalidated)
	c.mu.Unlock()
	return func() {
		c.mu.Lock()
		c.freePools.paused = false
		c.freePools.resumedAt = time.Now()
		c.freePools.revision++
		c.mu.Unlock()
	}
}

func (c *Catalog) freePoolRevision() uint64 {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.freePools.revision
}

// reloadFreePoolsLocked 与别名及禁用项在同一个目录锁内发布。
func (c *Catalog) reloadFreePoolsLocked() {
	previous := c.freePools.targets
	targets := make(map[string][]freePoolTarget, len(c.settings.FreePoolAliases))
	for _, spec := range c.settings.FreePoolAliases {
		alias, target, explicit := strings.Cut(spec, "=")
		alias = strings.ToLower(strings.TrimSpace(alias))
		if alias == "" {
			continue
		}
		if _, ok := targets[alias]; !ok {
			targets[alias] = nil
		}
		if explicit {
			if vendor, model := c.VendorForAliasScope(target); vendor != "" && model != "" {
				targets[alias] = append(targets[alias], freePoolTarget{vendor, model})
			}
		}
	}
	for key, alias := range c.aliases {
		alias = strings.ToLower(alias)
		if _, locked := targets[alias]; locked {
			vendor, model, ok := strings.Cut(key, ":")
			if ok {
				targets[alias] = append(targets[alias], freePoolTarget{vendor, model})
			}
		}
	}
	for alias, pool := range targets {
		slices.SortFunc(pool, func(a, b freePoolTarget) int {
			if n := strings.Compare(a.vendor, b.vendor); n != 0 {
				return n
			}
			return strings.Compare(a.model, b.model)
		})
		targets[alias] = slices.Compact(pool)
	}
	c.freePools.targets = targets
	if c.store != nil && !sameFreeTargets(previous, targets) {
		// 新标记的池先用已有的同进程目录证据建立审计基线。
		for scope, rates := range c.freePools.live {
			c.emitFreePoolAlerts(c.recordFreeRatesLocked(scope, rates, time.Time{}))
		}
	}
}

func sameFreeTargets(a, b map[string][]freePoolTarget) bool {
	return maps.EqualFunc(a, b, slices.Equal)
}

func (c *Catalog) freeAliasLocked(requested string) string {
	_, bare := c.registry.SplitModelID(requested)
	bare = strings.ToLower(strings.TrimSpace(bare))
	if _, ok := c.freePools.targets[bare]; ok {
		return bare
	}
	// 宿主把推理档位附加在模型名后。
	if i := strings.LastIndex(bare, "("); i > 0 && strings.HasSuffix(bare, ")") {
		base := strings.TrimSpace(bare[:i])
		if _, ok := c.freePools.targets[base]; ok {
			return base
		}
	}
	return ""
}

// hasFreePoolVendorLocked 是 hasFreePoolVendor 的写锁版本（调用方持有 c.mu）。
func (c *Catalog) hasFreePoolVendorLocked(vendor string) bool {
	for _, targets := range c.freePools.targets {
		for _, target := range targets {
			if target.vendor == vendor {
				return true
			}
		}
	}
	return false
}

func (c *Catalog) HasFreePools() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return len(c.freePools.targets) != 0
}

func (c *Catalog) hasFreePoolVendor(vendor string) bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.hasFreePoolVendorLocked(vendor)
}

func (c *Catalog) FreeAlias(requested string) string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.freeAliasLocked(requested)
}

// FreeRoute 原子解析锁定别名、官方 ID、倍率及配置禁用。被锁定时空 ID 表示拒绝。
func (c *Catalog) FreeRoute(requested, vendor, account string) (alias, model string, images bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.freeRouteLocked(c.freeAliasLocked(requested), vendor, account)
}

func (c *Catalog) freeRouteLocked(alias, vendor, account string) (string, string, bool) {
	if alias == "" {
		return "", "", false
	}
	target, ok := c.freeTargetLocked(alias, vendor)
	if !ok || c.freeReasonLocked(target, account) != "" {
		return alias, "", false
	}
	entry := c.cached[vendor]
	for _, info := range entry.models {
		if strings.EqualFold(info.ID, target.model) {
			return alias, info.ID, core.ModelSupportsImages(info)
		}
	}
	return alias, "", false
}

type FreePoolCandidate struct {
	VendorID  string
	AccountID string
	ModelID   string
	Images    bool
}

// CheckFreePoolCandidates 让一次调度看到相同目录与配置版本。
func (c *Catalog) CheckFreePoolCandidates(requested, normalized string, candidates []FreePoolCandidate) string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	alias := c.freeAliasLocked(requested)
	if alias == "" {
		alias = c.freeAliasLocked(normalized)
	}
	if alias != "" {
		for i := range candidates {
			row := &candidates[i]
			_, row.ModelID, row.Images = c.freeRouteLocked(alias, row.VendorID, row.AccountID)
		}
	}
	return alias
}

func (c *Catalog) freeTargetLocked(alias, vendor string) (freePoolTarget, bool) {
	var target freePoolTarget
	for _, item := range c.freePools.targets[alias] {
		if item.vendor != vendor {
			continue
		}
		if target.model != "" {
			return freePoolTarget{}, false
		}
		target = item
	}
	if target.model != "" && c.aliasConflictsLocked(vendor, target.model, alias) != "" {
		return freePoolTarget{}, false
	}
	return target, target.model != ""
}

func (c *Catalog) freeReasonLocked(target freePoolTarget, account string) string {
	vendor, ok := c.registry.ByID(target.vendor)
	if !ok || !core.RealmEnabled(c.settings.EnabledRealms, vendor.Region()) ||
		c.disabled[target.model] || c.disabled[aliasScopedKey(target.vendor, target.model)] {
		return "disabled"
	}
	model := strings.ToLower(target.model)
	if c.freePools.live[catalogRateScope{vendor: target.vendor}][model] == "0" ||
		(account != "" && c.freePools.live[catalogRateScope{vendor: target.vendor, account: account}][model] == "0") {
		if len(c.cached[target.vendor].models) > 0 && c.registeredLocked(target.vendor, target.model) {
			return ""
		}
	}
	return "rate_unverified"
}

// withCatalogProbe 串行化同供应商目录调用及提交。等候只发生于刷新侧，普通选路只读快照。
func (c *Catalog) withCatalogProbe(ctx context.Context, vendor, account string,
	fetch func(context.Context) ([]pluginapi.ModelInfo, error),
) ([]pluginapi.ModelInfo, error) {
	c.probeMu.Lock()
	slot := c.freePools.probes[vendor]
	if slot == nil {
		slot = make(chan struct{}, 1)
		c.freePools.probes[vendor] = slot
	}
	c.probeMu.Unlock()
	select {
	case slot <- struct{}{}:
		defer func() { <-slot }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	c.mu.RLock()
	revision := c.freePools.revision
	cutoff := c.freeRateCutoffLocked(vendor)
	c.mu.RUnlock()
	ctx = core.WithCatalogRateCutoff(ctx, cutoff)
	ctx, observation := core.CollectCatalogRates(ctx)
	models, err := fetch(ctx)
	if err == nil {
		observed := observation()
		if !c.commitCatalog(vendor, account, models, observed, revision) {
			// 本轮目录没有给出可用于取证的倍率证据（未上报、账号不明或目录回退）：
			// 只撤销资格，不算一次计费观察。
			c.invalidateFreeRates(vendor, account, revision)
		}
	} else if !errors.Is(ctx.Err(), context.Canceled) && !errors.Is(err, context.Canceled) {
		// 超时、5xx 与网络抖动只撤销当前免费资格：不写审计、不发计费变动告警，
		// 持久化的最后一次成功观察留作后续比较基线。
		c.invalidateFreeRates(vendor, account, revision)
	}
	return models, err
}

func (c *Catalog) ProbeForAuth(ctx context.Context, vendor core.Vendor, credential *core.Credential, authID string) ([]pluginapi.ModelInfo, error) {
	models, err := c.withCatalogProbe(ctx, vendor.ID(), AccountID(vendor.ID(), credential.FileIDValue(), authID),
		func(ctx context.Context) ([]pluginapi.ModelInfo, error) {
			if provider, ok := core.As[core.CatalogModelsProvider](vendor); ok && c.hasFreePoolVendor(vendor.ID()) {
				return provider.CatalogModelsForAuth(ctx, credential)
			}
			return core.ModelsFor(vendor, ctx, credential)
		})
	if err == nil && len(models) != 0 {
		c.persistProbed()
	}
	return models, err
}

// commitCatalog 发布目录缓存与本轮倍率证据，返回本轮证据是否已处理
// （记录了一次可用观察，或已按目录回退撤销资格）。未处理时由探测侧撤销资格。
func (c *Catalog) commitCatalog(vendor, account string, models []pluginapi.ModelInfo, observed core.CatalogRates, revision uint64) bool {
	var credits map[string]string
	if len(models) != 0 {
		credits = c.creditsFromProvider(vendor)
	}
	c.mu.Lock()
	if len(models) != 0 && (!observed.Unavailable || len(c.cached[vendor].models) == 0) {
		c.cached[vendor] = cachedVendor{models: slices.Clone(models), credits: credits, fetchedAt: time.Now()}
	}
	if observed.FileID != "" {
		account = AccountID(vendor, observed.FileID, "")
	}
	if observed.Scope == "vendor" {
		account = ""
	}
	var alerts []state.FreePoolChange
	handled := false
	if revision == c.freePools.revision && !c.freePools.paused {
		switch {
		case observed.Unavailable:
			// 目录回退（旧缓存、过期条目）不是一次新的计费观察：只撤销资格。
			c.invalidateFreeRatesLocked(vendor, account)
			handled = true
		case observed.Scope != "" && (account != "" || observed.Scope == "vendor"):
			alerts = c.observeFreeRatesLocked(catalogRateScope{vendor, account}, observed.Rates, observed.ObservedAt)
			handled = true
		}
	}
	c.mu.Unlock()
	c.emitFreePoolAlerts(alerts)
	return handled
}

func (c *Catalog) invalidateFreeRates(vendor, account string, revision uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if revision == c.freePools.revision && !c.freePools.paused {
		c.invalidateFreeRatesLocked(vendor, account)
	}
}

func (c *Catalog) invalidateFreeRatesLocked(vendor, account string) {
	if !c.hasFreePoolVendorLocked(vendor) {
		// 非纯免费供应商的探测失败不影响任何池：不动证据，也不改变它的目录缓存策略。
		return
	}
	for scope := range c.freePools.live {
		if scope.vendor == vendor && (account == "" || scope.account == "" || scope.account == account) {
			delete(c.freePools.live, scope)
		}
	}
	// 失败期间拒绝复用旧倍率，保留最后一次成功观察作为计费变更的比较基线。
	c.freePools.failedAt[vendor] = time.Now()
}

// freeRateCutoffLocked 返回该供应商可接受的证据观察时刻下限。
//
// 非纯免费供应商返回零值：它们的目录缓存与取证策略保持原样。
func (c *Catalog) freeRateCutoffLocked(vendor string) time.Time {
	if !c.hasFreePoolVendorLocked(vendor) {
		return time.Time{}
	}
	failedAt := c.freePools.failedAt[vendor]
	if failedAt.After(c.freePools.resumedAt) {
		return failedAt
	}
	return c.freePools.resumedAt
}

func (c *Catalog) emitFreePoolAlerts(alerts []state.FreePoolChange) {
	if c.freePools.alert != nil {
		for _, alert := range alerts {
			c.freePools.alert(alert)
		}
	}
}

func (c *Catalog) observeFreeRatesLocked(scope catalogRateScope, rates map[string]string, observedAt time.Time) []state.FreePoolChange {
	rates = maps.Clone(rates)
	if observedAt.IsZero() {
		observedAt = time.Now()
	}
	if observedAt.Before(c.freeRateCutoffLocked(scope.vendor)) {
		return nil
	}
	invalidated := c.freePools.invalidated[scope.vendor]
	for model, rate := range rates {
		if observedAt.Before(invalidated[model]) {
			delete(rates, model)
			continue
		}
		if rate != "0" {
			if invalidated == nil {
				invalidated = make(map[string]time.Time)
				c.freePools.invalidated[scope.vendor] = invalidated
			}
			invalidated[model] = observedAt
			for key, other := range c.freePools.live {
				if key != scope && key.vendor == scope.vendor && other[model] == "0" {
					delete(other, model)
				}
			}
		}
	}
	c.freePools.live[scope] = rates
	return c.recordFreeRatesLocked(scope, rates, observedAt)
}

func (c *Catalog) recordFreeRatesLocked(scope catalogRateScope, rates map[string]string, observedAt time.Time) []state.FreePoolChange {
	if c.store == nil || len(c.freePools.targets) == 0 {
		return nil
	}
	byModel := make(map[string][]string)
	for alias, targets := range c.freePools.targets {
		for _, target := range targets {
			if target.vendor == scope.vendor {
				byModel[target.model] = append(byModel[target.model], alias)
			}
		}
	}
	if len(byModel) == 0 {
		return nil
	}
	last, _ := c.store.FreePoolSnapshot(0)
	changed := make(map[string]state.FreePoolRate)
	var audit, alerts []state.FreePoolChange
	now := c.freePools.now().UTC()
	for _, model := range slices.Sorted(maps.Keys(byModel)) {
		modelKey := strings.ToLower(model)
		if !observedAt.IsZero() && observedAt.Before(c.freePools.invalidated[scope.vendor][modelKey]) {
			continue
		}
		key := scope.vendor + ":" + scope.account + ":" + modelKey
		rate := rates[modelKey]
		prior, exists := last[key]
		if exists && rate == prior.Rate {
			continue
		}
		next := state.FreePoolRate{VendorID: scope.vendor, ModelID: model, AccountID: scope.account, Rate: rate, At: now}
		changed[key] = next
		var reason string
		switch {
		case prior.Rate == "0" && rate == "":
			reason = "rate_unknown"
		case prior.Rate == "0":
			reason = "rate_nonzero"
		case exists && rate == "0":
			reason = "rate_restored"
		}
		if reason == "" {
			continue
		}
		aliases := byModel[model]
		slices.Sort(aliases)
		event := state.FreePoolChange{FreePoolRate: next, PreviousRate: prior.Rate, Reason: reason,
			Aliases: slices.Compact(aliases), EmptyAliases: []string{}}
		if prior.Rate == "0" {
			for _, alias := range event.Aliases {
				if !c.poolHasFreeRateLocked(alias) {
					event.EmptyAliases = append(event.EmptyAliases, alias)
				}
			}
			alerts = append(alerts, event)
		}
		audit = append(audit, event)
	}
	if len(changed) > 0 {
		c.store.Mutate(func(current *state.State) {
			if current.FreePoolRates == nil {
				current.FreePoolRates = make(map[string]state.FreePoolRate)
			}
			maps.Copy(current.FreePoolRates, changed)
			current.AppendFreePoolAudit(audit)
		})
	}
	return alerts
}

func (c *Catalog) poolHasFreeRateLocked(alias string) bool {
	for _, target := range c.freePools.targets[alias] {
		if _, ok := c.freeTargetLocked(alias, target.vendor); !ok {
			continue
		}
		for scope := range c.freePools.live {
			if scope.vendor == target.vendor && c.freeReasonLocked(target, scope.account) == "" {
				return true
			}
		}
	}
	return false
}

type FreePoolSnapshot struct {
	SchemaVersion int                    `json:"schema_version"`
	Pools         []FreePool             `json:"pools"`
	Audit         []state.FreePoolChange `json:"audit"`
}

type FreePool struct {
	Alias   string           `json:"alias"`
	Members []FreePoolMember `json:"members"`
	Removed []FreePoolMember `json:"removed"`
}

type FreePoolMember struct {
	VendorID  string     `json:"vendor_id"`
	ModelID   string     `json:"model_id"`
	AccountID string     `json:"account_id,omitempty"`
	Rate      *string    `json:"rate"`
	Reason    string     `json:"reason"`
	ChangedAt *time.Time `json:"changed_at"`
}

func (c *Catalog) FreePoolSnapshot() FreePoolSnapshot {
	c.mu.RLock()
	defer c.mu.RUnlock()
	out := FreePoolSnapshot{SchemaVersion: 1, Pools: []FreePool{}, Audit: []state.FreePoolChange{}}
	var last map[string]state.FreePoolRate
	if c.store != nil {
		var audit []state.FreePoolChange
		last, audit = c.store.FreePoolSnapshot(freePoolAuditLimit)
		out.Audit = append(out.Audit, audit...)
		slices.Reverse(out.Audit)
	}
	for _, alias := range slices.Sorted(maps.Keys(c.freePools.targets)) {
		pool := FreePool{Alias: alias, Members: []FreePoolMember{}, Removed: []FreePoolMember{}}
		for _, target := range c.freePools.targets[alias] {
			rows := []state.FreePoolRate{}
			for _, row := range last {
				if row.VendorID == target.vendor && strings.EqualFold(row.ModelID, target.model) {
					rows = append(rows, row)
				}
			}
			if len(rows) == 0 {
				rows = append(rows, state.FreePoolRate{VendorID: target.vendor, ModelID: target.model})
			}
			slices.SortFunc(rows, func(a, b state.FreePoolRate) int { return strings.Compare(a.AccountID, b.AccountID) })
			for _, row := range rows {
				member := FreePoolMember{VendorID: row.VendorID, ModelID: row.ModelID, AccountID: row.AccountID,
					Reason: c.freeReasonLocked(target, row.AccountID)}
				if _, ok := c.freeTargetLocked(alias, target.vendor); !ok {
					member.Reason = "alias_conflict"
				}
				if row.Rate != "" {
					member.Rate = &row.Rate
				}
				if !row.At.IsZero() {
					member.ChangedAt = &row.At
				}
				if member.Reason == "" {
					pool.Members = append(pool.Members, member)
				} else {
					if member.Reason == "rate_unverified" && !row.At.IsZero() {
						switch row.Rate {
						case "":
							member.Reason = "rate_unknown"
						case "0":
						default:
							member.Reason = "rate_nonzero"
						}
					}
					pool.Removed = append(pool.Removed, member)
				}
			}
		}
		out.Pools = append(out.Pools, pool)
	}
	return out
}
