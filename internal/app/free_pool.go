package app

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"

	"freetier2api-plugin/cpasdk/pluginabi"
	"freetier2api-plugin/cpasdk/pluginapi"
	"freetier2api-plugin/internal/admin"
	"freetier2api-plugin/internal/core"
	"freetier2api-plugin/internal/hostbridge"
	"freetier2api-plugin/internal/state"
)

const (
	freePoolHeader  = "X-Quota-Hub-Free-Pool"
	freePoolEmpty   = "free_pool_empty"
	freePoolMessage = "No eligible zero-rate channel for this free pool."
)

var freePoolErrorBody, _ = json.Marshal(map[string]map[string]string{"error": {
	"type": freePoolEmpty, "code": freePoolEmpty, "message": freePoolMessage, "action": "check_free_pool",
}})

func freePoolError() *core.PluginError {
	return core.RetryablePluginError(freePoolEmpty, string(freePoolErrorBody), http.StatusServiceUnavailable)
}

func rejectFreePool() ([]byte, error) {
	return core.OKEnvelope(pluginapi.RequestInterceptResponse{
		Terminate: true, StatusCode: http.StatusServiceUnavailable, ResponseBody: freePoolErrorBody,
		ResponseHeaders: http.Header{"Content-Type": {jsonContentType}, "Cache-Control": {"no-store"}},
	})
}

// model.route 让 CPA 在查模型提供方之前固定到插件，纯免费名与宿主原生模型同名时也不参与混选。
func (a *App) handleFreePoolRoute(request []byte) ([]byte, error) {
	var rpc pluginapi.ModelRouteRequest
	if err := decodeRequest(request, &rpc); err != nil {
		return nil, core.NewPluginError("invalid_request", "invalid model route request", http.StatusBadRequest)
	}
	return core.OKEnvelope(pluginapi.ModelRouteResponse{
		Handled:    a.models.FreeAlias(rpc.RequestedModel) != "",
		TargetKind: pluginapi.ModelRouteTargetProvider, Target: providerKey,
	})
}

func freePoolSelectionError() pluginapi.SchedulerPickResponse {
	return pluginapi.SchedulerPickResponse{
		Handled: true, Reject: true, RejectCode: freePoolEmpty, RejectReason: freePoolMessage,
		RejectHTTPStatus: http.StatusServiceUnavailable, RejectBody: freePoolErrorBody,
	}
}

func (a *App) pickFreePool(rpc pluginapi.SchedulerPickRequest, image bool) (pluginapi.SchedulerPickResponse, bool) {
	candidates := make([]admin.FreePoolCandidate, len(rpc.Candidates))
	for i, candidate := range rpc.Candidates {
		if candidate.Provider == providerKey {
			vendor := candidate.Attributes[core.VendorKey]
			fileID := core.FirstNonEmpty(candidate.Attributes["uid"], core.FileIDFromFileName(candidate.ID))
			candidates[i] = admin.FreePoolCandidate{VendorID: vendor, AccountID: admin.AccountID(vendor, fileID, candidate.ID)}
		}
	}
	requested, _ := rpc.Options.Metadata["requested_model"].(string)
	alias := a.models.CheckFreePoolCandidates(requested, rpc.Model, candidates)
	if marked := http.Header(rpc.Options.Headers).Get(freePoolHeader); marked != "" && alias != marked {
		return freePoolSelectionError(), true
	}
	if alias == "" {
		return pluginapi.SchedulerPickResponse{}, false
	}
	var out pluginapi.SchedulerPickResponse
	var halfOpen string
	eligible := 0
	for i, candidate := range rpc.Candidates {
		row := candidates[i]
		if candidate.Status != "disabled" && row.ModelID != "" && (!image || row.Images) {
			target := healthTarget{
				account: row.AccountID, vendor: row.VendorID, model: state.AccountModelKey(row.AccountID, row.ModelID),
			}
			allowed, trial := a.healthEligibility(target)
			if allowed && !a.store.FreePoolModelBlocked(target.model) {
				eligible++
				if trial && halfOpen == "" {
					halfOpen = candidate.ID
				}
				continue
			}
		}
		out.ExcludeCandidates = append(out.ExcludeCandidates, candidate.ID)
	}
	if eligible == 0 {
		return freePoolSelectionError(), true
	}
	if halfOpen != "" {
		return pluginapi.SchedulerPickResponse{Handled: true, AuthID: halfOpen}, true
	}
	return out, true
}

func (a *App) freePoolAvailable(ctx context.Context, requested, alias string, image bool) bool {
	accounts, published, err := a.healthInputs(ctx)
	if err != nil {
		return false
	}
	registered := make(map[string]bool)
	for _, entry := range published {
		if entry.Provider == providerKey && slices.ContainsFunc(entry.Models, func(model string) bool {
			return strings.EqualFold(model, alias)
		}) {
			registered[core.FirstNonEmpty(entry.AuthIndex, entry.ID)] = true
		}
	}
	for _, account := range accounts {
		if account.Entry.Disabled || account.Entry.Unavailable ||
			!registered[core.FirstNonEmpty(account.Entry.AuthIndex, account.Entry.ID)] {
			continue
		}
		target := accountHealthTarget(account, "")
		_, model, images := a.models.FreeRoute(requested, account.Vendor.ID(), target.account)
		if model == "" || (image && !images) {
			continue
		}
		target = accountHealthTarget(account, model)
		if allowed, _ := a.healthEligibility(target); allowed && !a.store.FreePoolModelBlocked(target.model) {
			return true
		}
	}
	return false
}

// freePoolSelectedProvider 同成员路径一样使用宿主的当前凭证快照，拦住绕过调度器的原生渠道。
func freePoolSelectedProvider(callbackID, authIndex string) bool {
	if authIndex == "" {
		return false
	}
	raw, err := hostbridge.Call(callbackID, pluginabi.MethodHostAuthModels, pluginapi.HostAuthModelsRequest{AuthIndex: authIndex})
	var chosen pluginapi.HostAuthModelsResponse
	return err == nil && json.Unmarshal(raw, &chosen) == nil && len(chosen.Credentials) == 1 &&
		chosen.Credentials[0].AuthIndex == authIndex && chosen.Credentials[0].Provider == providerKey
}

func (a *App) prepareFreePool(p *preparedExecution, requested, executionModel string, memberBody map[string]json.RawMessage) error {
	target := healthTargetFor(p.vendor.ID(), p.credential.FileIDValue(), p.rpc.AuthID, "")
	alias, model, images := a.models.FreeRoute(requested, p.vendor.ID(), target.account)
	marked := p.rpc.Headers.Get(freePoolHeader)
	p.rpc.Headers.Del(freePoolHeader)
	if marked != "" && alias != marked {
		return freePoolError()
	}
	if alias == "" {
		return nil
	}
	if model == "" || (a.models.FreeAlias(executionModel) != alias && !strings.EqualFold(executionModel, model)) {
		return freePoolError()
	}
	if a.Config().ImageAwareRouting && !images &&
		(hasImageInput(p.rpc.Payload) || hasImageInput(p.rpc.OriginalRequest)) {
		return freePoolError()
	}

	body := memberBody
	if body == nil {
		body = validateMemberModelBody(p.rpc.Payload)
		if body == nil {
			return invalidMemberModelBody()
		}
	}
	body["model"], _ = json.Marshal(model)
	p.rpc.Payload, _ = json.Marshal(body)
	p.model, p.alias, p.requested = model, alias, alias
	p.modelAliased = false
	p.ctx = core.WithFreePool(p.ctx)
	if a.store.FreePoolModelBlocked(p.healthTarget().model) {
		return freePoolError()
	}
	prior := p.admit
	modelKey, vendorID := p.healthTarget().model, p.vendor.ID()
	p.admit = func() error {
		if prior != nil {
			if err := prior(); err != nil {
				return err
			}
		}
		currentAlias, currentModel, _ := a.models.FreeRoute(requested, vendorID, target.account)
		if currentAlias != alias || currentModel != model || a.store.FreePoolModelBlocked(modelKey) {
			return freePoolError()
		}
		return nil
	}
	return nil
}
