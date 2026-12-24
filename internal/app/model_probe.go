package app

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"freetier2api-plugin/cpasdk/pluginabi"
	"freetier2api-plugin/cpasdk/pluginapi"
	"freetier2api-plugin/internal/admin"
	"freetier2api-plugin/internal/auth"
	"freetier2api-plugin/internal/core"
	"freetier2api-plugin/internal/hostbridge"
	"freetier2api-plugin/internal/logger"
	"freetier2api-plugin/internal/state"
)

const (
	maxActiveProbeBatches = 8
	keepProbeBatches      = 32
	modelProbeBackoff     = time.Minute
)

type modelProbeRuntime struct {
	mu      sync.Mutex
	batches map[string]*modelProbeBatch
	claimed map[string]bool
	queue   []modelProbeWork
	recent  []string
	active  int
	wake    chan struct{}
}

type modelProbeBatch struct {
	view     admin.ModelProbeBatch
	ctx      context.Context
	cancel   context.CancelFunc
	pending  int
	stateDir string
}

type modelProbeWork struct {
	batch  *modelProbeBatch
	target probeTarget
	index  int
}

type modelProbeDone struct {
	work           modelProbeWork
	attempt        healthAttempt
	evidence       *state.ModelProbeEvidence
	diagnostic     core.ExecutionDiagnostic
	failure        *core.PluginError
	fileID, authID string
	skip           string
}

func probeError(status int, code string) *core.PluginError {
	return core.NewPluginError(code, "", status)
}

func (d adminDeps) StartModelProbe(ctx context.Context, inputs []admin.ModelTarget) (admin.ModelProbeBatch, error) {
	a := d.app
	stateDir := a.Config().StateDir
	accounts, published, err := a.healthInputs(ctx)
	if err != nil {
		return admin.ModelProbeBatch{}, probeError(http.StatusServiceUnavailable, "model_availability_unavailable")
	}
	catalog := a.modelProbeCatalog(accounts, published)
	seen := make(map[string]bool, len(inputs))
	targets := make([]probeTarget, 0, len(inputs))
	for _, input := range inputs {
		key := state.AccountModelKey(input.AccountID, input.ModelID)
		target, ok := catalog[key]
		if !ok {
			return admin.ModelProbeBatch{}, probeError(http.StatusNotFound, "unknown_model_target")
		}
		if !seen[key] {
			seen[key] = true
			targets = append(targets, target)
		}
	}
	a.backgroundMu.Lock()
	defer a.backgroundMu.Unlock()
	if a.backgroundCtx == nil || ctx.Err() != nil || a.Config().StateDir != stateDir {
		return admin.ModelProbeBatch{}, probeError(http.StatusServiceUnavailable, "model_probe_unavailable")
	}
	runtime := &a.modelProbes
	runtime.mu.Lock()
	defer runtime.mu.Unlock()
	for _, target := range targets {
		if runtime.claimed[target.health.model] {
			return admin.ModelProbeBatch{}, probeError(http.StatusConflict, "model_probe_busy")
		}
	}
	if runtime.active >= maxActiveProbeBatches {
		return admin.ModelProbeBatch{}, probeError(http.StatusTooManyRequests, "model_probe_queue_full")
	}

	batchCtx, cancel := context.WithCancel(a.backgroundCtx)
	batch := &modelProbeBatch{
		ctx: batchCtx, cancel: cancel, pending: len(targets), stateDir: stateDir,
		view: admin.ModelProbeBatch{
			SchemaVersion: 1, ID: admin.NewDiagnosticID(), Status: "queued", CreatedAt: a.now().UTC(),
			Items: make([]admin.ModelProbeItem, 0, len(targets)),
		},
	}
	runtime.batches[batch.view.ID] = batch
	runtime.active++
	for index, target := range targets {
		runtime.claimed[target.health.model] = true
		runtime.queue = append(runtime.queue, modelProbeWork{batch: batch, target: target, index: index})
		batch.view.Items = append(batch.view.Items, admin.ModelProbeItem{
			ModelTarget: target.ModelTarget, VendorID: target.health.vendor, Status: "queued",
		})
	}
	runtime.signal()
	return batch.snapshot(), nil
}

func (d adminDeps) ModelProbe(id string, cancel bool) (admin.ModelProbeBatch, error) {
	runtime := &d.app.modelProbes
	runtime.mu.Lock()
	defer runtime.mu.Unlock()
	batch := runtime.batches[id]
	if batch == nil {
		return admin.ModelProbeBatch{}, probeError(http.StatusNotFound, "model_probe_not_found")
	}
	if cancel && batch.pending != 0 {
		batch.view.Status = "canceling"
		batch.cancel()
		runtime.cancelQueued(d.app.now())
	}
	return batch.snapshot(), nil
}

func (b *modelProbeBatch) snapshot() admin.ModelProbeBatch {
	view := b.view
	view.Items = slices.Clone(view.Items)
	return view
}

func (r *modelProbeRuntime) signal() {
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

func (r *modelProbeRuntime) cancelQueued(now time.Time) {
	r.queue = slices.DeleteFunc(r.queue, func(work modelProbeWork) bool {
		if work.batch.ctx.Err() == nil {
			return false
		}
		r.finish(modelProbeDone{work: work}, true, now)
		return true
	})
}

func (r *modelProbeRuntime) finish(done modelProbeDone, canceled bool, now time.Time) {
	batch := done.work.batch
	item := &batch.view.Items[done.work.index]
	switch {
	case canceled:
		item.Status = "canceled"
	case done.skip != "":
		item.Status, item.Reason = "skipped", done.skip
	default:
		item.Status, item.Evidence = "completed", done.evidence
	}
	delete(r.claimed, done.work.target.health.model)
	batch.pending--
	if batch.pending != 0 {
		return
	}
	batch.view.Status = "completed"
	if canceled {
		batch.view.Status = "canceled"
	}
	finished := now.UTC()
	batch.view.FinishedAt = &finished
	batch.cancel()
	r.active--
	r.recent = append(r.recent, batch.view.ID)
	if len(r.recent) > keepProbeBatches {
		delete(r.batches, r.recent[0])
		r.recent = slices.Delete(r.recent, 0, 1)
	}
}

func (a *App) runModelProbes(ctx context.Context) {
	runtime := &a.modelProbes
	done := make(chan modelProbeDone)
	stopping := ctx.Done()
	running := 0
	for {
		runtime.mu.Lock()
		if ctx.Err() != nil {
			runtime.cancelQueued(a.now())
		}
		for ctx.Err() == nil && running < a.Config().ModelProbeConcurrency && len(runtime.queue) > 0 {
			work := runtime.queue[0]
			runtime.queue[0] = modelProbeWork{}
			runtime.queue = runtime.queue[1:]
			work.batch.view.Status = "running"
			work.batch.view.Items[work.index].Status = "running"
			running++
			go func() { done <- a.probeModel(work) }()
		}
		runtime.mu.Unlock()
		if ctx.Err() != nil && running == 0 {
			return
		}
		select {
		case completed := <-done:
			a.finishModelProbe(completed)
			running--
		case <-runtime.wake:
		case <-stopping:
			stopping = nil
		}
	}
}

func (a *App) finishModelProbe(done modelProbeDone) {
	runtime := &a.modelProbes
	runtime.mu.Lock()
	defer runtime.mu.Unlock()
	// 在批次锁内裁定完成和取消。后台取消也只检查一次，避免提交证据后改判。
	canceled := done.work.batch.ctx.Err() != nil
	target := done.work.target.health
	if done.evidence != nil && a.Config().StateDir != done.work.batch.stateDir {
		done.evidence, done.skip = nil, "configuration_changed"
	}
	evidence := done.evidence
	if !canceled && evidence != nil {
		if done.failure == nil {
			evidence.RequestID = admin.NewDiagnosticID()
			logger.Info("模型探测完成 request_id=%s vendor_id=%s result=%s", evidence.RequestID, target.vendor, evidence.Result)
		} else {
			evidence.RequestID = a.admin.RecordUpstreamError(target.vendor, done.fileID, done.authID, evidence.ProbedAt, done.diagnostic)
		}
		// 先写入脱敏证据，再让健康变化生效。
		a.store.Mutate(func(current *state.State) {
			if current.ModelAvailability == nil {
				current.ModelAvailability = make(map[string]state.ModelAvailability)
			}
			row := current.ModelAvailability[target.model]
			row.LastProbe = evidence
			current.ModelAvailability[target.model] = row
		})
	}
	a.finishHealthAttempt(done.attempt, done.diagnostic, done.failure, canceled || evidence == nil)
	runtime.finish(done, canceled, a.now())
}

// currentProbeAccount 在排队之后复核 CPA 归属、状态、凭证与发布目录。
func (a *App) currentProbeAccount(ctx context.Context, target probeTarget) (auth.Account, string) {
	if !target.published {
		return auth.Account{}, "model_not_published"
	}
	request := pluginapi.HostAuthModelsRequest{AuthIndex: target.authIndex}
	raw, err := hostbridge.CallCtx(ctx, pluginabi.MethodHostAuthModels, request)
	var response pluginapi.HostAuthModelsResponse
	if err != nil || json.Unmarshal(raw, &response) != nil {
		return auth.Account{}, "host_unavailable"
	}
	accounts, _ := a.pool.Load(ctx, "", auth.Options{Targets: []string{target.authIndex}, IncludeDisabled: true})
	for _, account := range accounts {
		if account.Entry.Provider != providerKey || core.FirstNonEmpty(account.Entry.AuthIndex, account.Entry.ID) != target.authIndex ||
			accountHealthTarget(account, target.ModelID) != target.health {
			continue
		}
		if account.Entry.Disabled || !a.vendorEnabled(account.Vendor) || a.isModelDisabled(target.health.vendor, target.ModelID) {
			return auth.Account{}, "model_disabled"
		}
		if health := admin.HostHealth(account.Entry); health == "unavailable" || health == "error" || health == "disabled" {
			return auth.Account{}, "host_unavailable"
		}
		for _, entry := range response.Credentials {
			if entry.Provider == providerKey && core.FirstNonEmpty(entry.AuthIndex, entry.ID) == target.authIndex &&
				slices.ContainsFunc(entry.Models, func(name string) bool {
					model := a.resolveOutboundModel(target.health.vendor, name)
					return state.AccountModelKey(target.AccountID, model) == target.health.model
				}) {
				return account, ""
			}
		}
	}
	return auth.Account{}, "model_not_published"
}

var errProbeAdmission = errors.New("model probe admission closed")

func (a *App) probeModel(work modelProbeWork) modelProbeDone {
	cfg := a.Config()
	ctx, cancel := context.WithTimeout(work.batch.ctx, time.Duration(cfg.ModelProbeTimeoutSeconds)*time.Second)
	defer cancel()
	target := work.target
	if cfg.StateDir != work.batch.stateDir {
		return modelProbeDone{work: work, skip: "configuration_changed"}
	}
	account, skip := a.currentProbeAccount(ctx, target)
	if skip != "" {
		return modelProbeDone{work: work, skip: skip}
	}
	last := a.store.LastModelProbe(target.health.model)
	if last != nil && (last.Result == "unknown" || last.Result == "timeout") && a.now().Before(last.ProbedAt.Add(modelProbeBackoff)) {
		return modelProbeDone{work: work, skip: "probe_backoff"}
	}
	attempt, err := a.beginHealthAttempt(target.health)
	if err != nil {
		return modelProbeDone{work: work, skip: "health_blocked"}
	}
	var denied atomic.Bool
	admit := func() error {
		a.health.mu.Lock()
		defer a.health.mu.Unlock()
		if a.Config().StateDir != work.batch.stateDir || a.health.checks[target.AccountID] != nil ||
			a.health.changed[target.AccountID] > attempt.seq || a.health.changed[target.health.model] > attempt.seq ||
			a.health.reset[target.AccountID] > attempt.seq || a.health.reset[target.health.model] > attempt.seq ||
			a.store.ModelRouteBlocked(target.health.model, target.health.aliasKey, "") {
			denied.Store(true)
			return errProbeAdmission
		}
		return nil
	}
	if err := admit(); err != nil {
		return modelProbeDone{work: work, attempt: attempt, skip: "health_blocked"}
	}
	// 在宿主 HTTP 槽位上复核健康状态，并让取消延伸到建流阶段。
	streamCtx, stop := context.WithCancel(hostbridge.WithCancelableHTTP(hostbridge.WithHTTPAdmission(ctx, admit)))
	defer stop()
	request := minimalModelRequest(target.ModelID)
	request.ModelProbe = true
	sink := &healthProbeSink{stop: stop}
	start := time.Now()
	err = account.Vendor.ExecuteStream(streamCtx, account.Credential, request, sink)
	switch {
	case a.Config().StateDir != work.batch.stateDir:
		return modelProbeDone{work: work, attempt: attempt, skip: "configuration_changed"}
	case denied.Load():
		return modelProbeDone{work: work, attempt: attempt, skip: "health_blocked"}
	}
	at := a.now().UTC()
	evidence := &state.ModelProbeEvidence{ProbedAt: at, DurationMS: time.Since(start).Milliseconds()}
	if sink.received && sink.failure == nil {
		evidence.Result, evidence.Action = "available", "none"
		return modelProbeDone{work: work, attempt: attempt, evidence: evidence}
	}
	if sink.failure != nil {
		err = sink.failure
	}
	if err == nil {
		err = errors.New("empty model probe response")
	}
	result, diagnostic, failure := classifyModelProbe(ctx, err)
	evidence.Result, evidence.Action = result, diagnostic.Action
	evidence.UpstreamStatus, evidence.UpstreamCode = diagnostic.UpstreamStatus, diagnostic.BusinessCode
	return modelProbeDone{
		work: work, attempt: attempt, evidence: evidence, diagnostic: diagnostic, failure: failure,
		fileID: account.Credential.FileIDValue(), authID: account.Entry.ID,
	}
}

func classifyModelProbe(ctx context.Context, err error) (string, core.ExecutionDiagnostic, *core.PluginError) {
	diagnostic, failure := core.DiagnoseExecutionError(err)
	classified := healthDiagnosticFallback(diagnostic, err)
	var timeout net.Error
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded), errors.Is(err, context.DeadlineExceeded),
		errors.As(err, &timeout) && timeout.Timeout():
		classified.Category = core.FailureKindTransient
		classified.Action = "retry_later"
		classified.Summary = "等待上游响应超时，请稍后重试。"
		return "timeout", classified, failure
	}
	switch valueOrEmpty(classified.BusinessCode) {
	case "4011":
		if classified.Category == core.FailureKindClient || classified.Category == core.FailureKindModelBlocked {
			classified.Category, classified.Action = core.FailureKindRateLimit, "wait_cooldown"
			classified.Summary = "上游限制了请求频率，请等待冷却后再试。"
		}
	case "1005":
		if classified.Category == core.FailureKindClient {
			classified.Category, classified.Action = core.FailureKindModelBlocked, "quota_exhausted"
			classified.Summary = "上游报告该模型额度不足，请联系管理员检查模型额度或切换模型。"
		}
	}
	switch modelOnly, reason, cooldown := healthFailure(classified); {
	case cooldown:
		return "rate_limited", classified, failure
	case reason == "reauthenticate":
		return "unauthorized", classified, failure
	case reason == "quota_exhausted":
		return "quota_exhausted", classified, failure
	case modelOnly:
		if classified.UpstreamStatus != nil && *classified.UpstreamStatus == http.StatusBadRequest {
			return "http_400_forbidden", classified, failure
		}
		return "model_unavailable", classified, failure
	default:
		return "unknown", classified, failure
	}
}

func valueOrEmpty(value *string) string {
	if value != nil {
		return *value
	}
	return ""
}
