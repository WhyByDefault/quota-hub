package app

// 本文件是 model provider 能力的 ABI 适配层。

import (
	"context"
	"net/http"

	"freetier2api-plugin/cpasdk/pluginapi"
	"freetier2api-plugin/internal/core"
	"freetier2api-plugin/internal/hostbridge"
	"freetier2api-plugin/internal/logger"
)

type staticModelRPCRequest struct {
	pluginapi.StaticModelRequest
	HostCallbackID string `json:"host_callback_id,omitempty"`
}

type authModelRPCRequest struct {
	pluginapi.AuthModelRequest
	HostCallbackID string `json:"host_callback_id,omitempty"`
}

func (a *App) handleModelStatic(request []byte) ([]byte, error) {
	var rpc staticModelRPCRequest
	if errDecode := decodeRequest(request, &rpc); errDecode != nil {
		return nil, core.NewPluginError("invalid_request", errDecode.Error(), http.StatusBadRequest)
	}
	ctx := hostbridge.WithCallbackID(context.Background(), rpc.HostCallbackID)
	models, errModels := a.models.StaticModels(ctx)
	if errModels != nil {
		return nil, core.ToPluginError(errModels)
	}
	return core.OKEnvelope(pluginapi.ModelResponse{Provider: providerKey, Models: models})
}

func (a *App) handleModelRegister(request []byte) ([]byte, error) {
	var rpc staticModelRPCRequest
	if errDecode := decodeRequest(request, &rpc); errDecode != nil {
		return nil, core.NewPluginError("invalid_request", errDecode.Error(), http.StatusBadRequest)
	}
	ctx := hostbridge.WithCallbackID(context.Background(), rpc.HostCallbackID)
	models, errModels := a.models.StaticModels(ctx)
	if errModels != nil {
		return nil, core.ToPluginError(errModels)
	}
	return core.OKEnvelope(pluginapi.ModelRegistrationResponse{Provider: providerKey, Models: models})
}

func (a *App) handleModelForAuth(request []byte) ([]byte, error) {
	var rpc authModelRPCRequest
	if errDecode := decodeRequest(request, &rpc); errDecode != nil {
		return nil, core.NewPluginError("invalid_request", errDecode.Error(), http.StatusBadRequest)
	}
	ctx := hostbridge.WithCallbackID(context.Background(), rpc.HostCallbackID)
	credential, vendor, errResolve := a.resolveVendorCredential(ctx, rpc.HostCallbackID, rpc.StorageJSON, rpc.AuthID, rpc.Attributes)
	if errResolve != nil {
		logger.Debug("按授权查模型：无可用凭证（%T）", errResolve)
		return core.OKEnvelope(pluginapi.ModelResponse{Provider: providerKey})
	}
	if !a.models.RealmEnabled(vendor.Region()) {
		return core.OKEnvelope(pluginapi.ModelResponse{Provider: providerKey})
	}
	models, errModels := core.ModelsFor(vendor, ctx, credential)
	if errModels != nil {
		// 探测失败 ≠ 该凭证没有模型。进程内模型缓存挂在 App 实例上，热重载后
		// 随旧实例一起消失，宿主重新加载每个凭证都会现场探测一轮；上游一次抖动
		// （429、超时、瞬时 5xx）就会让整家供应商从 /v1/models 上消失，只能手动
		// 重存设置才恢复。这里回落到 state.json 里最近一次成功的清单，把「瞬时
		// 失败」与「凭证真的不可用」分开——后者由供应商返回空清单表达，不走这里。
		// 计费通道类供应商（core.ModelFallbackVeto）例外：那份清单即权限判据，
		// 探测失败必须如实报空。
		cached := a.models.Registered(vendor.ID())
		if len(cached) == 0 || core.VetoesModelFallback(vendor) {
			logger.Debug("按授权查模型：%s 探测模型失败：%T", vendor.ID(), errModels)
			return core.OKEnvelope(pluginapi.ModelResponse{Provider: providerKey})
		}
		logger.Info("按授权查模型：%s 探测失败，回落到缓存 %d 个模型：%T",
			vendor.ID(), len(cached), errModels)
		// 回退只读已有目录，避免用本次失败探测的空倍率覆盖缓存或刷新成功时间。
		models = cached
	} else if !a.models.CacheProbedModels(vendor.ID(), models) {
		// 只缓存成功探测的官方清单，空清单交给宿主淘汰坏凭证。
		logger.Info("按授权查模型：%s 未返回模型（宿主将丢弃该凭证）", vendor.ID())
	}
	return core.OKEnvelope(pluginapi.ModelResponse{
		Provider: providerKey,
		Models:   a.models.ApplyAliases(vendor.ID(), a.models.FilterForVendor(vendor.ID(), models)),
	})
}

func (a *App) applyModelCatalog(_ pluginConfig) {
	a.models.ClearRestartPending()
	snapshot := a.SnapshotState()
	a.models.ReloadFromState(snapshot)
	a.models.LoadCachedState(snapshot.Models)
}

func (a *App) refreshModelsFromUpstream(ctx context.Context) (int, error) {
	total, errRefresh := a.models.RefreshFromUpstream(ctx)
	if errRefresh != nil {
		return 0, core.ToPluginError(errRefresh)
	}
	return total, nil
}

func (a *App) resolveOutboundModel(vendorID, model string) string {
	return a.models.ResolveOutboundModel(vendorID, model)
}

func (a *App) applyModelAliases(vendorID string, models []pluginapi.ModelInfo) []pluginapi.ModelInfo {
	return a.models.ApplyAliases(vendorID, models)
}

func (a *App) isModelDisabled(vendorID, modelID string) bool {
	return a.models.IsDisabled(vendorID, modelID)
}
