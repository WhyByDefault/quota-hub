package admin

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"

	"freetier2api-plugin/cpasdk/pluginabi"
	"freetier2api-plugin/cpasdk/pluginapi"
	"freetier2api-plugin/internal/core"
	"freetier2api-plugin/internal/hostbridge"
)

// MemberModel 是成员可见字段。禁止透传宿主账号、文件名、上游原名或整个管理目录。
type MemberModel struct {
	ID            string   `json:"id"`
	Sources       []string `json:"sources"`
	ContextLength int64    `json:"context_length"`
	Images        bool     `json:"images"`
	Tools         bool     `json:"tools"`
	MinRate       *float64 `json:"min_rate"`
	MaxRate       *float64 `json:"max_rate"`
}

// MemberModels 只读取宿主注册表与本地快照。成员登录、导出、验证和代理共用同一判据。
// 已发布但刚刚禁用、尚未发布的别名、非本插件模型均不放行。
func (s *Service) MemberModels(ctx context.Context, member core.Member) ([]MemberModel, error) {
	models, _, err := s.memberModels(ctx, member, "")
	return models, err
}

// memberModels 同时查找可固定用于最小验证的宿主凭证。此凭证 ID 仅供插件内部使用。
func (s *Service) memberModels(ctx context.Context, member core.Member, verifyModel string) ([]MemberModel, string, error) {
	if member.Status != core.MemberActive || (member.AllowedModels != nil && len(member.AllowedModels) == 0) {
		return []MemberModel{}, "", nil
	}
	catalog := s.deps.Model()
	if catalog == nil || s.registry == nil {
		return nil, "", errors.New("成员模型目录未就绪")
	}
	raw, err := hostbridge.CallCtx(ctx, pluginabi.MethodHostAuthModels, pluginapi.HostAuthModelsRequest{})
	if err != nil {
		return nil, "", err
	}
	var published pluginapi.HostAuthModelsResponse
	if json.Unmarshal(raw, &published) != nil || published.Credentials == nil {
		return nil, "", errors.New("宿主模型目录不可用")
	}
	accounts, err := hostbridge.ListAuths(ctx, hostbridge.CallbackID(ctx), s.registry)
	if err != nil {
		return nil, "", err
	}
	active := make(map[string]core.HostAuth)
	for _, account := range accounts {
		if account.AuthIndex != "" && account.Usable() && account.Provider == core.ProviderKey {
			active[account.AuthIndex] = account
		}
	}
	byVendor := make(map[string]map[string]bool)
	var verificationAuth string
	for _, entry := range published.Credentials {
		account, ok := active[entry.AuthIndex]
		if !ok || entry.Provider != core.ProviderKey || len(entry.Models) == 0 {
			continue
		}
		vendor, ok := s.registry.Resolve(account.Name, account.Provider, nil)
		if !ok {
			// 历史凭证可能未按渠道前缀命名。
			data, found := hostbridge.AuthJSON(ctx, hostbridge.CallbackID(ctx), account.AuthIndex)
			if !found {
				continue
			}
			credential, parsed := s.registry.ParseCredential(data, account.Name, nil)
			if !parsed {
				continue
			}
			vendor, ok = s.registry.ByID(credential.VendorIDValue())
			if !ok {
				continue
			}
		}
		if byVendor[vendor.ID()] == nil {
			byVendor[vendor.ID()] = make(map[string]bool)
		}
		for _, id := range entry.Models {
			if member.Allows(id) {
				byVendor[vendor.ID()][id] = true
			}
		}
		if vendor.ID() == MemberVerificationVendor && !account.Unavailable && !strings.EqualFold(account.Status, "unavailable") &&
			entry.ID != "" && verifyModel != "" && slices.Contains(entry.Models, verifyModel) &&
			(verificationAuth == "" || entry.ID < verificationAuth) {
			verificationAuth = entry.ID
		}
	}
	results := catalog.memberModels(byVendor)
	if !slices.ContainsFunc(results, func(m MemberModel) bool {
		return m.ID == verifyModel && slices.Contains(m.Sources, MemberVerificationVendor)
	}) {
		verificationAuth = ""
	}
	return results, verificationAuth, ctx.Err()
}

func (s *Service) portalMemberModels(ctx context.Context, member core.Member, verifyModel string) ([]MemberModel, string, error) {
	select {
	case s.memberCatalogSlots <- struct{}{}:
	default:
		return nil, "", errors.New("成员模型目录查询繁忙")
	}
	type result struct {
		models []MemberModel
		authID string
		err    error
	}
	done := make(chan result, 1)
	if !hostbridge.StartScopedWork(func() {
		models, authID, err := s.memberModels(ctx, member, verifyModel)
		<-s.memberCatalogSlots
		done <- result{models, authID, err}
	}) {
		<-s.memberCatalogSlots
		return nil, "", errors.New("成员模型目录不可用")
	}
	select {
	case got := <-done:
		if ctx.Err() != nil {
			return nil, "", ctx.Err()
		}
		return got.models, got.authID, got.err
	case <-ctx.Done():
		return nil, "", ctx.Err()
	}
}

func (c *Catalog) memberModels(published map[string]map[string]bool) []MemberModel {
	// 额外配置也必须由 CPA 实际注册到启用凭证；仅出现在控制台配置中不算可用。
	extras := c.ExtraModels()
	c.mu.RLock()
	defer c.mu.RUnlock()
	pools := make(map[string]MemberModel)
	for _, vendorID := range slices.Sorted(maps.Keys(published)) {
		vendor, ok := c.registry.ByID(vendorID)
		if !ok || !core.RealmEnabled(c.settings.EnabledRealms, vendor.Region()) {
			continue
		}
		cached := c.cached[vendorID]
		enabled := make([]pluginapi.ModelInfo, 0, len(cached.models))
		for _, model := range cached.models {
			if !c.disabled[model.ID] && !c.disabled[c.registry.ModelKeyFor(vendorID, model.ID)] {
				enabled = append(enabled, model)
			}
		}
		for _, extra := range extras {
			if extra.OwnedBy != vendorID || c.disabled[extra.ID] || c.disabled[c.registry.ModelKeyFor(vendorID, extra.ID)] {
				continue
			}
			if !slices.ContainsFunc(enabled, func(item pluginapi.ModelInfo) bool { return item.ID == extra.ID }) {
				enabled = append(enabled, extra)
			}
		}
		for i, model := range c.applyAliasesLocked(vendorID, enabled) {
			if !published[vendorID][model.ID] {
				continue
			}
			credits := cached.credits[enabled[i].ID]
			rate, known := profileRate(credits)
			known = known && !strings.EqualFold(strings.TrimSpace(credits), "free") && strings.TrimSpace(credits) != "免费"
			item, exists := pools[model.ID]
			if !exists {
				item = MemberModel{ID: model.ID, Images: core.ModelSupportsImages(model), Tools: core.ModelSupportsTools(model), ContextLength: model.ContextLength}
				if known {
					item.MinRate, item.MaxRate = &rate, &rate
				}
			} else {
				// 混池只承诺所有来源共有的能力。任一渠道缺少计价信息时不推断免费。
				item.Images = item.Images && core.ModelSupportsImages(model)
				item.Tools = item.Tools && core.ModelSupportsTools(model)
				item.ContextLength = min(item.ContextLength, model.ContextLength)
				if !known {
					item.MinRate, item.MaxRate = nil, nil
				} else if item.MinRate != nil {
					low, high := min(*item.MinRate, rate), max(*item.MaxRate, rate)
					item.MinRate, item.MaxRate = &low, &high
				}
			}
			item.Sources = append(item.Sources, vendorID)
			pools[model.ID] = item
		}
	}
	result := make([]MemberModel, 0, len(pools))
	for _, id := range slices.Sorted(maps.Keys(pools)) {
		result = append(result, pools[id])
	}
	return result
}
