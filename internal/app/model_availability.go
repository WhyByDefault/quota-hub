package app

import (
	"cmp"
	"context"
	"net/http"
	"slices"

	"freetier2api-plugin/cpasdk/pluginapi"
	"freetier2api-plugin/internal/admin"
	"freetier2api-plugin/internal/auth"
	"freetier2api-plugin/internal/core"
	"freetier2api-plugin/internal/state"
)

type probeTarget struct {
	admin.ModelTarget
	health    healthTarget
	authIndex string
	published bool
}

// modelProbeCatalog 将供应商缓存和 CPA 当前账号级清单合并。缓存中的模型
// 仍可治理，但只有当前账号实际发布的模型可以出站。
func (a *App) modelProbeCatalog(accounts []auth.Account, published []pluginapi.HostAuthModels) map[string]probeTarget {
	byIndex := make(map[string][]string, len(published))
	for _, entry := range published {
		if entry.Provider == providerKey {
			byIndex[core.FirstNonEmpty(entry.AuthIndex, entry.ID)] = entry.Models
		}
	}
	targets := make(map[string]probeTarget)
	for _, account := range accounts {
		if account.Entry.Provider != providerKey {
			continue
		}
		vendor := account.Vendor.ID()
		index := core.FirstNonEmpty(account.Entry.AuthIndex, account.Entry.ID)
		add := func(model string, published bool) {
			if !admin.ValidModelIdentifier(model) {
				return
			}
			target := accountHealthTarget(account, model)
			if target.model == "" {
				return
			}
			if existing, ok := targets[target.model]; ok {
				existing.published = existing.published || published
				targets[target.model] = existing
				return
			}
			targets[target.model] = probeTarget{
				ModelTarget: admin.ModelTarget{AccountID: target.account, ModelID: model},
				health:      target, authIndex: index, published: published,
			}
		}
		for _, model := range a.models.Registered(vendor) {
			add(model.ID, false)
		}
		for _, name := range byIndex[index] {
			add(a.resolveOutboundModel(vendor, name), true)
		}
	}
	return targets
}

func (d adminDeps) ModelAvailability(ctx context.Context) ([]admin.ModelAvailabilityRow, error) {
	a := d.app
	accounts, published, err := a.healthInputs(ctx)
	if err != nil {
		return nil, probeError(http.StatusServiceUnavailable, "model_availability_unavailable")
	}
	targets := a.modelProbeCatalog(accounts, published)
	entries := make(map[string]core.HostAuth, len(accounts))
	for _, account := range accounts {
		entries[core.FirstNonEmpty(account.Entry.AuthIndex, account.Entry.ID)] = account.Entry
	}
	a.health.mu.Lock()
	defer a.health.mu.Unlock()
	current := a.SnapshotState()
	out := make([]admin.ModelAvailabilityRow, 0, len(targets))
	for _, target := range targets {
		out = append(out, a.modelAvailabilityRow(target, entries[target.authIndex], current))
	}
	slices.SortFunc(out, func(a, b admin.ModelAvailabilityRow) int {
		return cmp.Or(cmp.Compare(a.AccountID, b.AccountID), cmp.Compare(a.ModelID, b.ModelID))
	})
	return out, nil
}

func (a *App) modelAvailabilityRow(target probeTarget, entry core.HostAuth, current state.State) admin.ModelAvailabilityRow {
	saved := current.ModelAvailability[target.health.model]
	row := admin.ModelAvailabilityRow{
		ModelTarget: target.ModelTarget, VendorID: target.health.vendor,
		Mode: core.FirstNonEmpty(saved.Mode, state.ModelEnabled), Result: "unknown",
		HostHealth: admin.HostHealth(entry), LastProbe: saved.LastProbe, Published: target.published,
	}
	if saved.LastProbe != nil {
		row.Result = saved.LastProbe.Result
	}
	account, model := current.ChannelHealth[target.health.account], current.ChannelHealth[target.health.model]
	accountStatus := healthStatus(account, a.health.checks[target.health.account] != nil, a.health.probes[target.health.account] != 0, a.now())
	modelStatus := healthStatus(model, false, a.health.probes[target.health.model] != 0, a.now())
	row.HealthStatus = modelStatus.Status
	if accountStatus.Status != "healthy" {
		row.HealthStatus = accountStatus.Status
	}
	vendor, _ := a.registry.ByID(row.VendorID)
	if row.HostHealth == "disabled" || !a.vendorEnabled(vendor) || a.isModelDisabled(row.VendorID, target.ModelID) ||
		row.Mode == state.ModelDisabled {
		row.HealthStatus = "disabled"
	}
	row.RecommendationEligible = target.published && row.Mode == state.ModelEnabled && row.HealthStatus == "healthy" &&
		row.HostHealth != "unavailable" && row.HostHealth != "error"
	return row
}

func (d adminDeps) SetModelAvailability(ctx context.Context, input admin.ModelTarget, mode string) (admin.ModelAvailabilityRow, error) {
	a := d.app
	accounts, published, err := a.healthInputs(ctx)
	if err != nil {
		return admin.ModelAvailabilityRow{}, probeError(http.StatusServiceUnavailable, "model_availability_unavailable")
	}
	key := state.AccountModelKey(input.AccountID, input.ModelID)
	target, ok := a.modelProbeCatalog(accounts, published)[key]
	if !ok {
		return admin.ModelAvailabilityRow{}, probeError(http.StatusNotFound, "unknown_model_target")
	}
	var entry core.HostAuth
	for _, account := range accounts {
		if core.FirstNonEmpty(account.Entry.AuthIndex, account.Entry.ID) == target.authIndex {
			entry = account.Entry
			break
		}
	}
	a.health.mu.Lock()
	defer a.health.mu.Unlock()
	if err := a.store.SetModelAvailabilityMode(key, mode); err != nil {
		return admin.ModelAvailabilityRow{}, probeError(http.StatusServiceUnavailable, "model_availability_write_failed")
	}
	a.wakeHealthMonitor()
	return a.modelAvailabilityRow(target, entry, a.SnapshotState()), nil
}

// ModelProfileChannels 将预设的供应商模型聚合键映射回各账号模型，
// 让预设只选择仍有可入池账号的渠道。
func (d adminDeps) ModelProfileChannels(ctx context.Context) (map[string][]string, error) {
	accounts, published, err := d.app.healthInputs(ctx)
	if err != nil {
		// 旧宿主缺少账号级模型清单时，未治理的目录继续沿用既有预设入口。
		current := d.app.SnapshotState()
		for _, row := range current.ModelAvailability {
			if row.Mode == state.ModelDisabled || row.Mode == state.ModelExcluded {
				return nil, err
			}
		}
		for _, row := range current.ChannelHealth {
			if row.ManualReason != "" {
				return nil, err
			}
		}
		return nil, nil
	}
	channels := map[string][]string{}
	usable := make(map[string]bool, len(accounts))
	for _, account := range accounts {
		switch admin.HostHealth(account.Entry) {
		case "disabled", "unavailable", "error":
		default:
			usable[core.FirstNonEmpty(account.Entry.AuthIndex, account.Entry.ID)] = true
		}
	}
	for key, target := range d.app.modelProbeCatalog(accounts, published) {
		aliasKey := target.health.aliasKey
		if target.published && usable[target.authIndex] {
			channels[aliasKey] = append(channels[aliasKey], key)
		} else if _, known := channels[aliasKey]; !known {
			channels[aliasKey] = []string{}
		}
	}
	return channels, nil
}
