package app

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"

	"freetier2api-plugin/cpasdk/pluginabi"
	"freetier2api-plugin/cpasdk/pluginapi"
	"freetier2api-plugin/internal/admin"
	"freetier2api-plugin/internal/auth"
	"freetier2api-plugin/internal/core"
	"freetier2api-plugin/internal/hostbridge"
	"freetier2api-plugin/internal/state"
)

func (d adminDeps) HealthSnapshot(ctx context.Context) (admin.HealthSnapshot, error) {
	accounts, published, err := d.app.healthInputs(ctx)
	if err != nil {
		return admin.HealthSnapshot{}, err
	}
	a := d.app
	a.health.mu.Lock()
	defer a.health.mu.Unlock()
	return a.healthSnapshotLocked(accounts, published), nil
}

func (d adminDeps) RoutingHealthChanged() { d.app.wakeHealthMonitor() }

func (a *App) healthInputs(ctx context.Context) ([]auth.Account, []pluginapi.HostAuthModels, error) {
	raw, err := hostbridge.CallCtx(ctx, pluginabi.MethodHostAuthModels, pluginapi.HostAuthModelsRequest{})
	if err != nil {
		return nil, nil, err
	}
	var published pluginapi.HostAuthModelsResponse
	if json.Unmarshal(raw, &published) != nil || published.Credentials == nil {
		return nil, nil, errors.New("host model snapshot unavailable")
	}
	accounts, failures := a.pool.Load(ctx, hostbridge.CallbackID(ctx), auth.Options{IncludeDisabled: true})
	for _, failure := range failures {
		if failure.Entry.ID == "" && failure.Entry.AuthIndex == "" {
			return nil, nil, errors.New("host account snapshot unavailable")
		}
	}
	return accounts, published.Credentials, ctx.Err()
}

func (a *App) healthSnapshotLocked(accounts []auth.Account, published []pluginapi.HostAuthModels) admin.HealthSnapshot {
	out := admin.HealthSnapshot{SchemaVersion: 1, Accounts: []admin.HealthAccount{}, Aliases: []admin.HealthAlias{}}
	current := a.SnapshotState()
	aliases := make(map[string]*admin.HealthAlias, len(current.ModelAliases))
	for _, alias := range current.ModelAliases {
		if name := strings.ToLower(strings.TrimSpace(alias)); name != "" {
			aliases[name] = &admin.HealthAlias{Alias: name, AliasID: healthDigest(name)}
		}
	}
	index := make(map[string]auth.Account, len(accounts))
	knownAccounts := make(map[string]bool, len(accounts))
	modelsByAccount := make(map[string][]string, len(published))
	for _, entry := range published {
		if entry.Provider == providerKey {
			modelsByAccount[core.FirstNonEmpty(entry.AuthIndex, entry.ID)] = entry.Models
		}
	}
	now := a.now()
	for _, account := range accounts {
		target := accountHealthTarget(account, "")
		knownAccounts[target.account] = true
		hostID := core.FirstNonEmpty(account.Entry.AuthIndex, account.Entry.ID)
		index[hostID] = account
		record := current.ChannelHealth[target.account]
		hostHealth := admin.HostHealth(account.Entry)
		status := healthStatus(record, a.health.checks[target.account] != nil, a.health.probes[target.account] != 0, now)
		if run := a.health.checks[target.account]; run != nil {
			status.CheckPhase, status.CheckQuota = run.phase, run.quota
		}
		if hostHealth == "disabled" || !a.models.RealmEnabled(account.Vendor.Region()) {
			status.Status = "disabled"
		} else if status.Status == "healthy" && hostHealth != "active" {
			status.Status = hostHealth
		}
		row := admin.HealthAccount{
			AccountID: target.account, VendorID: account.Vendor.ID(), HostHealth: hostHealth,
			HealthStatus: status, Models: []admin.HealthModel{},
		}
		known := make(map[string]bool)
		for _, model := range a.models.Registered(account.Vendor.ID()) {
			a.addHealthModel(&row, account, model.ID, current, known, now)
		}
		for _, name := range modelsByAccount[hostID] {
			official := a.resolveOutboundModel(account.Vendor.ID(), name)
			a.addHealthModel(&row, account, official, current, known, now)
		}
		sort.Slice(row.Models, func(i, j int) bool { return row.Models[i].ModelID < row.Models[j].ModelID })
		out.Accounts = append(out.Accounts, row)
	}
	for id, record := range current.ChannelHealth {
		if len(id) != 64 || knownAccounts[id] || record.VendorID == "" || !recordBlocked(record) {
			continue
		}
		// 无法解析或尚未登记到宿主的授权仍可显示自检失败。
		if _, ok := a.registry.ByID(record.VendorID); !ok {
			continue
		}
		status := healthStatus(record, a.health.checks[id] != nil, a.health.probes[id] != 0, now)
		if run := a.health.checks[id]; run != nil {
			status.CheckPhase, status.CheckQuota = run.phase, run.quota
		}
		out.Accounts = append(out.Accounts, admin.HealthAccount{
			AccountID: id, VendorID: record.VendorID, HostHealth: "unknown", Models: []admin.HealthModel{},
			HealthStatus: status,
		})
	}
	sort.Slice(out.Accounts, func(i, j int) bool { return out.Accounts[i].AccountID < out.Accounts[j].AccountID })
	for _, entry := range published {
		seen := make(map[string]bool)
		for _, name := range entry.Models {
			key := strings.ToLower(strings.TrimSpace(name))
			alias, found := aliases[key]
			if !found || seen[key] {
				continue
			}
			seen[key] = true
			account, known := index[core.FirstNonEmpty(entry.AuthIndex, entry.ID)]
			switch {
			case entry.Provider != providerKey || !known:
				// 宿主同名模型也可能由原生渠道或未解析的账号提供。保守地
				// 保留这些候选，不把它们计成已确认不可用。
				alias.Channels++
				alias.UnknownChannels++
			case !account.Entry.Disabled && a.models.RealmEnabled(account.Vendor.Region()):
				model := a.resolveOutboundModel(account.Vendor.ID(), name)
				if a.isModelDisabled(account.Vendor.ID(), model) {
					continue
				}
				target := accountHealthTarget(account, model)
				alias.Channels++
				accountRecord, modelRecord := current.ChannelHealth[target.account], current.ChannelHealth[target.model]
				switch {
				case current.ModelRouteBlocked(target.model, target.aliasKey, name):
				case a.health.checks[target.account] != nil:
					alias.CheckingChannels++
				case !recordBlocked(accountRecord) && !recordBlocked(modelRecord):
					alias.AvailableChannels++
				}
			}
		}
	}
	for _, alias := range aliases {
		out.Aliases = append(out.Aliases, *alias)
	}
	sort.Slice(out.Aliases, func(i, j int) bool { return out.Aliases[i].Alias < out.Aliases[j].Alias })
	return out
}

func (a *App) addHealthModel(row *admin.HealthAccount, account auth.Account, model string, current state.State, seen map[string]bool, now time.Time) {
	target := accountHealthTarget(account, model)
	record, found := current.ChannelHealth[target.model]
	disabled := current.ModelAvailability[target.model].Mode == state.ModelDisabled
	if (!found && !disabled) || seen[target.model] {
		return
	}
	seen[target.model] = true
	status := healthStatus(record, false, a.health.probes[target.model] != 0, now)
	if disabled || a.isModelDisabled(account.Vendor.ID(), model) || row.Status == "disabled" {
		status.Status = "disabled"
	}
	row.Models = append(row.Models, admin.HealthModel{HealthStatus: status, ModelID: model})
}

func recordBlocked(row state.ChannelHealth) bool {
	return row.ManualReason != "" || row.NextProbeAt != nil
}

func healthStatus(record state.ChannelHealth, checking, probing bool, now time.Time) admin.HealthStatus {
	status := admin.HealthStatus{
		Status: "healthy", CooldownStage: record.Stage, NextProbeAt: record.NextProbeAt,
		ManualReason: record.ManualReason, LastSelfCheck: record.SelfCheck,
	}
	if record.Error.Summary != "" {
		status.LastError = &record.Error
	}
	switch {
	case checking:
		status.Status = "checking"
		if status.ManualReason == selfCheckInterrupted {
			status.ManualReason = ""
		}
	case record.ManualReason != "":
		status.Status = "manual_required"
	case probing || (record.NextProbeAt != nil && !now.Before(*record.NextProbeAt)):
		status.Status = "half_open"
	case record.NextProbeAt != nil:
		status.Status = "cooling_down"
	}
	return status
}

func accountHealthTarget(account auth.Account, model string) healthTarget {
	return healthTargetFor(account.Vendor.ID(), account.Credential.FileIDValue(), account.Entry.ID, model)
}

func (d adminDeps) RecheckHealth(ctx context.Context, accountID, model string) error {
	a := d.app
	accounts, published, err := a.healthInputs(ctx)
	if err != nil {
		return core.NewPluginError("health_unavailable", "", http.StatusServiceUnavailable)
	}
	for _, account := range accounts {
		target := accountHealthTarget(account, "")
		if target.account != accountID || account.Entry.Disabled || !a.models.RealmEnabled(account.Vendor.Region()) {
			continue
		}
		if model != "" && !a.canRecheckModel(account, model, published) {
			return core.NewPluginError("unknown_health_model", "", http.StatusNotFound)
		}
		target = accountHealthTarget(account, model)
		if !a.queueHealthCheck(account.Vendor, account.Credential, target, model, "", false) {
			return core.NewPluginError("health_check_busy", "", http.StatusConflict)
		}
		return nil
	}
	return core.NewPluginError("unknown_health_account", "", http.StatusNotFound)
}

func (a *App) canRecheckModel(account auth.Account, model string, published []pluginapi.HostAuthModels) bool {
	vendorID := account.Vendor.ID()
	if a.isModelDisabled(vendorID, model) {
		return false
	}
	for _, entry := range published {
		if entry.Provider == providerKey && len(entry.Models) > 0 &&
			core.FirstNonEmpty(entry.AuthIndex, entry.ID) == core.FirstNonEmpty(account.Entry.AuthIndex, account.Entry.ID) {
			return slices.ContainsFunc(entry.Models, func(public string) bool { return a.resolveOutboundModel(vendorID, public) == model })
		}
	}
	return slices.ContainsFunc(a.models.Registered(vendorID), func(info pluginapi.ModelInfo) bool { return info.ID == model })
}

func (a *App) runHealthMonitor(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-a.health.wake:
			a.observeAliasHealth(ctx)
		}
	}
}

func (a *App) observeAliasHealth(ctx context.Context) {
	current := a.SnapshotState()
	if len(current.ModelAliases) == 0 && len(current.HealthAliasOutages) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	accounts, published, err := a.healthInputs(ctx)
	if err != nil {
		return
	}
	a.health.mu.Lock()
	defer a.health.mu.Unlock()
	view := a.healthSnapshotLocked(accounts, published)
	latest := a.SnapshotState()
	previous := latest.HealthAliasOutages
	next := make(map[string]bool)
	for _, alias := range view.Aliases {
		if alias.Channels == 0 || alias.CheckingChannels > 0 || alias.UnknownChannels > 0 {
			// 重载、自检和未解析的渠道都无法确认是否已经恢复。
			if previous[alias.AliasID] {
				next[alias.AliasID] = true
			}
			continue
		}
		if alias.AvailableChannels == 0 {
			next[alias.AliasID] = true
		}
	}
	if !maps.Equal(previous, next) {
		a.MutateState(func(current *state.State) { current.HealthAliasOutages = next })
		if latest.HealthRecovery {
			for _, alias := range view.Aliases {
				if previous[alias.AliasID] && !next[alias.AliasID] && alias.AvailableChannels > 0 {
					a.tasks.NotifyHealthTransition("对外别名已恢复", alias.AliasID, "recovered")
				}
			}
		}
		for id := range next {
			if !previous[id] {
				a.tasks.NotifyHealthTransition("对外别名下全部渠道不可用", id, "alias_unavailable")
			}
		}
	}
}
