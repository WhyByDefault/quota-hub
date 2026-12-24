package app

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"freetier2api-plugin/cpasdk/pluginabi"
	"freetier2api-plugin/cpasdk/pluginapi"
	"freetier2api-plugin/internal/admin"
	"freetier2api-plugin/internal/core"
	"freetier2api-plugin/internal/hostbridge"
)

const (
	routingImageHeader      = "X-Quota-Hub-Image-Input"
	imageUnavailableCode    = "image_input_unsupported"
	imageUnavailableMessage = "no available channel supports image input for the requested model"
	freeRouteCost           = -2
	unknownRouteCost        = -1
)

// handleSchedulerPick 只筛选宿主当前可用的候选。通过 ExcludeCandidates
// 交回同档成员，让宿主继续使用已配置的负载均衡、冷却及失败重试。
func (a *App) handleSchedulerPick(request []byte) ([]byte, error) {
	var rpc pluginapi.SchedulerPickRequest
	if errDecode := decodeRequest(request, &rpc); errDecode != nil {
		return nil, core.NewPluginError("invalid_request", "invalid scheduler request", http.StatusBadRequest)
	}
	return core.OKEnvelope(a.pickRoute(rpc))
}

type routeChannel struct {
	cost           float64
	model          string
	requested      string
	disabled       bool
	supportsImages bool
}

func (a *App) pickRoute(rpc pluginapi.SchedulerPickRequest) pluginapi.SchedulerPickResponse {
	cfg := a.Config()
	image := cfg.ImageAwareRouting && http.Header(rpc.Options.Headers).Get(routingImageHeader) == "1"
	if a.models.HasFreePools() || http.Header(rpc.Options.Headers).Get(freePoolHeader) != "" {
		if decision, locked := a.pickFreePool(rpc, image); locked {
			return decision
		}
	}
	var result pluginapi.SchedulerPickResponse
	_, model := a.registry.SplitModelID(rpc.Model)
	model = strings.TrimSpace(model)
	// 与宿主已发布模型的查找顺序一致，优先匹配完整模型名，
	// 找不到再去掉客户端请求的推理档位后缀。
	var baseModel string
	if start := strings.LastIndex(model, "("); start > 0 && strings.HasSuffix(model, ")") {
		baseModel = strings.TrimSpace(model[:start])
	}
	channels := make(map[string]routeChannel)
	eligible := make(map[string]float64)
	lowest := math.Inf(1)
	other := 0
	imageExcluded := false
	healthExcluded := false
	var probeCandidate string
	for _, candidate := range rpc.Candidates {
		if candidate.Provider != providerKey {
			other++
			continue
		}
		vendor, ok := a.registry.ByID(candidate.Attributes[core.VendorKey])
		if !ok {
			// 缺失渠道归属时无法确认图片能力。纯文本仍保留宿主候选。
			if image {
				result.ExcludeCandidates = append(result.ExcludeCandidates, candidate.ID)
				imageExcluded = true
			} else {
				eligible[candidate.ID] = unknownRouteCost
				lowest = min(lowest, unknownRouteCost)
			}
			continue
		}
		channel, ok := channels[vendor.ID()]
		if !ok {
			requested := model
			official := a.resolveOutboundModel(vendor.ID(), requested)
			credits, supportsImages, found := a.models.RoutingMetadata(vendor.ID(), official)
			if !found && official == model && baseModel != "" {
				requested = baseModel
				official = a.resolveOutboundModel(vendor.ID(), baseModel)
				credits, supportsImages, _ = a.models.RoutingMetadata(vendor.ID(), official)
			}
			channel = routeChannel{
				cost: routingCost(credits), supportsImages: supportsImages, model: official, requested: requested,
				disabled: !core.RealmEnabled(cfg.EnabledRealms, vendor.Region()) || a.isModelDisabled(vendor.ID(), official),
			}
			channels[vendor.ID()] = channel
		}
		if channel.disabled || (image && !channel.supportsImages) {
			result.ExcludeCandidates = append(result.ExcludeCandidates, candidate.ID)
			imageExcluded = imageExcluded || !channel.disabled
			continue
		}
		fileID := core.FirstNonEmpty(candidate.Attributes["uid"], core.FileIDFromFileName(candidate.ID))
		target := healthTargetFor(vendor.ID(), fileID, candidate.ID, channel.model)
		allowed, halfOpen := a.healthEligibility(target)
		if !allowed || a.store.ModelRouteBlocked(target.model, target.aliasKey, channel.requested) {
			result.ExcludeCandidates = append(result.ExcludeCandidates, candidate.ID)
			healthExcluded = true
			continue
		}
		if halfOpen && probeCandidate == "" {
			probeCandidate = candidate.ID
		}
		eligible[candidate.ID] = channel.cost
		lowest = min(lowest, channel.cost)
	}
	if len(eligible) == 0 && other == 0 && healthExcluded {
		const message = "no available channel for the requested model"
		body, _ := json.Marshal(map[string]map[string]string{"error": {
			"type": "server_error", "code": healthUnavailable, "message": message,
		}})
		return pluginapi.SchedulerPickResponse{
			Handled: true, Reject: true, RejectCode: healthUnavailable,
			RejectReason: message, RejectHTTPStatus: http.StatusServiceUnavailable, RejectBody: body,
		}
	}
	if len(eligible) == 0 && other == 0 && imageExcluded {
		// CPA 的 Claude 处理器只保留 error.type 和 message，Responses 使用 error.code。
		body, _ := json.Marshal(map[string]map[string]string{"error": {
			"type": imageUnavailableCode, "code": imageUnavailableCode, "message": imageUnavailableMessage,
		}})
		return pluginapi.SchedulerPickResponse{
			Handled: true, Reject: true, RejectCode: imageUnavailableCode,
			RejectReason: imageUnavailableMessage, RejectHTTPStatus: http.StatusBadRequest,
			RejectBody: body,
		}
	}
	// 让已到期的频道获得一次真实流量，即使同池有更低倍率的健康备选。
	// 执行入口才预留名额，宿主放弃本次选择时无需回收预留。
	if probeCandidate != "" {
		return pluginapi.SchedulerPickResponse{Handled: true, AuthID: probeCandidate}
	}
	if cfg.CostPriorityRouting {
		// 按宿主的输入顺序返回排除项，便于诊断与测试。
		for _, candidate := range rpc.Candidates {
			if cost, ok := eligible[candidate.ID]; ok && cost > lowest {
				result.ExcludeCandidates = append(result.ExcludeCandidates, candidate.ID)
			}
		}
	}
	return result
}

// routingCost 使用正数倍率本身排序。免费用 -2，未知用 -1，
// 让明确免费的渠道先用，未知渠道在所有已知付费倍率之前尝试。
func routingCost(credits string) float64 {
	value := strings.TrimSpace(strings.ToLower(credits))
	value = strings.TrimSpace(strings.TrimRight(strings.TrimPrefix(value, "x"), "x×"))
	if value == "免费" || value == "free" {
		return freeRouteCost
	}
	rate, err := strconv.ParseFloat(value, 64)
	switch {
	case err != nil || rate < 0 || math.IsNaN(rate) || math.IsInf(rate, 0):
		return unknownRouteCost
	case rate == 0:
		return freeRouteCost
	default:
		return rate
	}
}

// scheduler.pick 没有请求体字段。前置拦截器用一个内部请求头传递图片判定，
// 先清除同名来路头，避免客户端注入标记。选中凭证后由后置拦截器移除。
func (a *App) handleRoutingBeforeAuth(request []byte) ([]byte, error) {
	var rpc struct {
		Body           []byte
		Headers        http.Header
		CallerScope    string
		Model          string
		RequestedModel string
		HostCallbackID string `json:"host_callback_id"`
	}
	if errDecode := decodeRequest(request, &rpc); errDecode != nil {
		return nil, core.NewPluginError("invalid_request", "invalid routing request", http.StatusBadRequest)
	}
	var response pluginapi.RequestInterceptResponse
	// 客户端鉴权结束到选择上游之间如发生撤销，仍可终止尚未进入执行阶段的请求。
	if member, handled := a.memberForRequest(rpc.CallerScope, rpc.Headers); handled {
		if member.Status != core.MemberActive {
			return rejectMemberRequest(http.StatusForbidden, "Member access is disabled or revoked")
		}
		requested := core.FirstNonEmpty(rpc.RequestedModel, rpc.Model)
		if !member.Allows(requested) || (rpc.Model != "" && rpc.Model != requested) {
			return rejectMemberRequest(http.StatusForbidden, "Model is not enabled or assigned to this member")
		}
		models, err := a.admin.MemberModels(hostbridge.WithCallbackID(context.Background(), rpc.HostCallbackID), member)
		if err != nil {
			return rejectMemberRequest(http.StatusServiceUnavailable, "Member model catalog unavailable")
		}
		allowed := slices.ContainsFunc(models, func(model admin.MemberModel) bool { return model.ID == requested })
		current, _ := a.memberForRequest(rpc.CallerScope, rpc.Headers)
		if !allowed || !current.Allows(requested) {
			return rejectMemberRequest(http.StatusForbidden, "Model is not enabled or assigned to this member")
		}
	}
	requested := core.FirstNonEmpty(rpc.RequestedModel, rpc.Model)
	if rpc.Headers.Values(freePoolHeader) != nil {
		response.ClearHeaders = append(response.ClearHeaders, freePoolHeader)
	}
	image := a.Config().ImageAwareRouting && hasImageInput(rpc.Body)
	if alias := a.models.FreeAlias(requested); alias != "" {
		ctx := hostbridge.WithCallbackID(context.Background(), rpc.HostCallbackID)
		if !a.freePoolAvailable(ctx, requested, alias, image) {
			return rejectFreePool()
		}
		response.Headers = http.Header{freePoolHeader: {alias}}
	}
	if rpc.Headers.Values(routingImageHeader) != nil {
		response.ClearHeaders = append(response.ClearHeaders, routingImageHeader)
	}
	if image {
		if response.Headers == nil {
			response.Headers = make(http.Header)
		}
		response.Headers.Set(routingImageHeader, "1")
	}
	return core.OKEnvelope(response)
}

func rejectMemberRequest(status int, message string) ([]byte, error) {
	body, _ := json.Marshal(map[string]any{"error": map[string]string{"type": "permission_error", "message": message}})
	return core.OKEnvelope(pluginapi.RequestInterceptResponse{
		Terminate: true, StatusCode: status, ResponseBody: body,
		ResponseHeaders: http.Header{"Content-Type": {jsonContentType}, "Cache-Control": {"no-store"}},
	})
}

func (a *App) handleRoutingAfterAuth(request []byte) ([]byte, error) {
	var rpc struct {
		Headers        http.Header
		CallerScope    string
		Model          string
		RequestedModel string
		HostCallbackID string `json:"host_callback_id"`
		Metadata       struct {
			AuthIndex string `json:"selected_auth_index"`
		}
	}
	if errDecode := decodeRequest(request, &rpc); errDecode != nil {
		return nil, core.NewPluginError("invalid_request", "invalid routing request", http.StatusBadRequest)
	}
	// 宿主可能把同名模型同时注册到别的 provider。选中凭证后在出站前校验其归属。
	if member, handled := a.memberForRequest(rpc.CallerScope, rpc.Headers); handled {
		if !member.Allows(rpc.RequestedModel) || (rpc.Model != "" && rpc.Model != rpc.RequestedModel) || rpc.Metadata.AuthIndex == "" {
			return rejectMemberRequest(http.StatusForbidden, "Member model access unavailable")
		}
		raw, err := hostbridge.Call(rpc.HostCallbackID, pluginabi.MethodHostAuthModels, pluginapi.HostAuthModelsRequest{AuthIndex: rpc.Metadata.AuthIndex})
		var chosen pluginapi.HostAuthModelsResponse
		if err != nil || json.Unmarshal(raw, &chosen) != nil || len(chosen.Credentials) != 1 {
			return rejectMemberRequest(http.StatusServiceUnavailable, "Member model catalog unavailable")
		}
		entry := chosen.Credentials[0]
		current, _ := a.memberForRequest(rpc.CallerScope, rpc.Headers)
		if !current.Allows(rpc.RequestedModel) || entry.AuthIndex != rpc.Metadata.AuthIndex ||
			entry.Provider != providerKey || !slices.Contains(entry.Models, rpc.RequestedModel) {
			return rejectMemberRequest(http.StatusForbidden, "Model is not enabled for this member")
		}
	}
	requested := core.FirstNonEmpty(rpc.RequestedModel, rpc.Model)
	alias := a.models.FreeAlias(requested)
	marked := rpc.Headers.Get(freePoolHeader)
	if (marked != "" && alias != marked) ||
		(alias != "" && !freePoolSelectedProvider(rpc.HostCallbackID, rpc.Metadata.AuthIndex)) {
		return rejectFreePool()
	}
	var response pluginapi.RequestInterceptResponse
	if rpc.Headers.Values(routingImageHeader) != nil {
		response.ClearHeaders = []string{routingImageHeader}
	}
	return core.OKEnvelope(response)
}

// hasImageInput 只读协议的消息、输入项和内容块，不扫描提示词或工具定义。
// image_url、image、input_image 分别覆盖 Chat Completions、Anthropic 和 Responses。
func hasImageInput(body []byte) bool {
	var payload struct {
		Messages imageList[imageMessage]
		Input    imageList[responsesImageItem]
		Contents imageList[geminiImageContent]
	}
	if json.Unmarshal(body, &payload) != nil {
		return false
	}
	return bool(payload.Messages) || bool(payload.Input) || bool(payload.Contents)
}

// imageList 接受协议定义的对象或数组。纯文本内容可直接略过，
// 图片数据字段由解码器跳过，无需把整段 URL 或 base64 拷贝进结构。
type imageList[T interface{ isImage() bool }] bool

func (images *imageList[T]) UnmarshalJSON(raw []byte) error {
	var items []T
	var errDecode error
	switch raw[0] {
	case '[':
		errDecode = json.Unmarshal(raw, &items)
	case '{':
		items = make([]T, 1)
		errDecode = json.Unmarshal(raw, &items[0])
	}
	if errDecode != nil {
		return errDecode
	}
	for _, item := range items {
		if item.isImage() {
			*images = true
			break
		}
	}
	return nil
}

type imageMessage struct {
	imagePart
	Content imageList[imageBlock]
}

func (m imageMessage) isImage() bool {
	return m.imagePart.isImage() || bool(m.Content)
}

type responsesImageItem struct {
	imagePart
	Content json.RawMessage
	Output  json.RawMessage
}

func (item responsesImageItem) isImage() bool {
	// 先按类型选择字段。CPA 只读工具结果的 output，同级 content 可能是任意业务数据。
	if item.Type != "function_call_output" && item.Type != "custom_tool_call_output" {
		var blocks imageList[imageBlock]
		return item.imagePart.isImage() || (len(item.Content) > 0 && json.Unmarshal(item.Content, &blocks) == nil && bool(blocks))
	}
	if len(item.Output) == 0 {
		return false
	}
	if item.Output[0] != '"' {
		return structuredToolHasImage(item.Output)
	}
	var output string
	return json.Unmarshal(item.Output, &output) == nil && stringifiedToolHasImage(output)
}

// CPA 只检查结构化工具结果的直接成员。业务记录可能有数字 type 或任意
// content，逐项解码，避免一条普通记录使同批的有效图片失效。
func structuredToolHasImage(output json.RawMessage) bool {
	var parts []json.RawMessage
	switch output[0] {
	case '{':
		parts = []json.RawMessage{output}
	case '[':
		if json.Unmarshal(output, &parts) != nil {
			return false
		}
	default:
		return false
	}
	var hasImage, hasFile, invalidText bool
	for _, raw := range parts {
		var part map[string]json.RawMessage
		var kind string
		if json.Unmarshal(raw, &part) != nil || json.Unmarshal(part["type"], &kind) != nil {
			continue
		}
		switch kind {
		case "text", "input_text", "output_text":
			text := part["text"]
			invalidText = invalidText || len(text) == 0 || text[0] != '"'
		case "input_image", "image_url":
			fields, key := part, "image_url"
			if kind == "image_url" {
				fields, key = nil, "url"
				if json.Unmarshal(part["image_url"], &fields) != nil {
					return false
				}
			}
			var address string
			if json.Unmarshal(fields[key], &address) != nil || strings.TrimSpace(address) == "" {
				return false
			}
			if detail := fields["detail"]; len(detail) > 0 && detail[0] != '"' {
				return false
			}
			hasImage = true
		case "file", "input_file":
			if file := part["file"]; kind == "file" && len(file) > 0 && file[0] == '{' {
				part = nil
				if json.Unmarshal(file, &part) != nil {
					return false
				}
			}
			if !hasToolFileValue(part["file_id"]) && !hasToolFileValue(part["file_data"]) {
				return false
			}
			hasFile = true
		case "input_audio", "audio", "input_video", "video":
			return false
		}
	}
	// 文件混传时 CPA 单独提取媒体，其余格式错误的文本块按普通文本回退。
	return hasImage && (hasFile || !invalidText)
}

// CPA 按 ojson.Result.String() 是否为空判断文件字段。数字 0 也有效，
// 只有缺失、null 和空字符串会得到空值，文件数据无需解码。
func hasToolFileValue(raw json.RawMessage) bool {
	return len(raw) > 0 && string(raw) != "null" && string(raw) != `""`
}

// CPA 只展开全部由合法文本、图片块组成且至少包含一张图片的字符串化数组。
// 其它 JSON 是普通工具文本，不递归搜索业务字段。
func stringifiedToolHasImage(output string) bool {
	output = strings.Trim(output, " \t\r\n")
	if !strings.HasPrefix(output, "[") || !strings.HasSuffix(output, "]") {
		return false
	}
	var parts []map[string]any
	if json.Unmarshal([]byte(output), &parts) != nil {
		return false
	}
	found := false
	for _, part := range parts {
		switch part["type"] {
		case "text", "input_text", "output_text":
			if _, ok := part["text"].(string); !ok {
				return false
			}
		case "image_url", "input_image":
			fields, key := part, "image_url"
			if part["type"] == "image_url" {
				fields, _ = part["image_url"].(map[string]any)
				key = "url"
			}
			raw, _ := fields[key].(string)
			if !usableToolImageURL(strings.TrimSpace(raw)) {
				return false
			}
			if detail, ok := fields["detail"]; ok {
				value, _ := detail.(string)
				switch strings.ToLower(strings.TrimSpace(value)) {
				case "auto", "low", "high", "original":
				default:
					return false
				}
			}
			found = true
		default:
			return false
		}
	}
	return found
}

func usableToolImageURL(raw string) bool {
	if raw == "" || strings.ContainsAny(raw, " \t\r\n") {
		return false
	}
	if len(raw) >= 5 && strings.EqualFold(raw[:5], "data:") {
		header, payload, _ := strings.Cut(raw[5:], ",")
		mime, _, _ := strings.Cut(header, ";")
		return strings.TrimSpace(payload) != "" && len(mime) > len("image/") && strings.HasPrefix(strings.ToLower(mime), "image/")
	}
	u, err := url.Parse(raw)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Hostname() != ""
}

type imageBlock struct {
	imagePart
	// Anthropic 的 tool_result 可以携带图片内容块。
	Content imageList[imagePart]
}

func (b imageBlock) isImage() bool {
	return b.imagePart.isImage() || bool(b.Content)
}

type imagePart struct {
	Type string
}

func (p imagePart) isImage() bool {
	switch p.Type {
	case "image_url", "image", "input_image":
		return true
	}
	return false
}

type geminiImageContent struct {
	Parts imageList[geminiImagePart]
}

func (c geminiImageContent) isImage() bool {
	return bool(c.Parts)
}

// Gemini 的媒体字段是含 MIME 类型的对象。Responses 的 input_file.file_data
// 是字符串，将两者分开解析，避免内联文件干扰同请求中的 input_image。
type geminiImagePart struct {
	geminiMediaPart
	FunctionResponse      geminiFunctionResponse
	FunctionResponseSnake geminiFunctionResponse `json:"function_response"`
}

func (p geminiImagePart) isImage() bool {
	return p.geminiMediaPart.isImage() || bool(p.FunctionResponse.Parts) || bool(p.FunctionResponseSnake.Parts)
}

// 与宿主转换逻辑一致，只检查函数返回的媒体块，不扫描 response 中的任意业务数据。
type geminiFunctionResponse struct {
	Parts imageList[geminiMediaPart]
}

type geminiMediaPart struct {
	InlineData      imageMedia
	FileData        imageMedia
	InlineDataSnake imageMedia `json:"inline_data"`
	FileDataSnake   imageMedia `json:"file_data"`
}

func (p geminiMediaPart) isImage() bool {
	return p.InlineData.isImage() || p.FileData.isImage() || p.InlineDataSnake.isImage() || p.FileDataSnake.isImage()
}

type imageMedia struct {
	MimeType      string
	MimeTypeSnake string `json:"mime_type"`
}

func (m imageMedia) isImage() bool {
	return strings.HasPrefix(strings.ToLower(m.MimeType), "image/") || strings.HasPrefix(strings.ToLower(m.MimeTypeSnake), "image/")
}
