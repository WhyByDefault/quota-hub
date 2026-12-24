package admin

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"freetier2api-plugin/cpasdk/pluginapi"
	"freetier2api-plugin/internal/core"
	"freetier2api-plugin/internal/state"
)

// probeFailureVendor 只在测试里用：让一次目录探测按调用方要求成功、失败或回退。
func freePoolProbe(t *testing.T, c *Catalog, vendor string,
	fetch func(ctx context.Context) ([]pluginapi.ModelInfo, error),
) error {
	t.Helper()
	_, err := c.withCatalogProbe(context.Background(), vendor, "", fetch)
	return err
}

func reportVendorRates(ctx context.Context, models []pluginapi.ModelInfo, raw string) {
	core.ReportCatalogRates(ctx, "", "vendor", models,
		func(row pluginapi.ModelInfo) string { return row.ID },
		func(pluginapi.ModelInfo) string { return raw })
}

// 瞬时探测错误只撤销免费资格：不写 rate_unknown 审计、不发计费变动告警，
// 目录缓存保留；后续真实的 0 → 非零仍按正常路径摘除并告警一次。
func TestFreePoolProbeFailureRevokesWithoutAuditOrAlert(t *testing.T) {
	c := newTestCatalog(t)
	t.Cleanup(c.store.Flush)
	const vendor, model = "workbuddyglobal", "test-model"
	c.Configure(ModelSettings{FreePoolAliases: []string{"pool=" + vendor + ":" + model}})
	var alerts []state.FreePoolChange
	c.SetFreePoolHooks(time.Now, func(change state.FreePoolChange) { alerts = append(alerts, change) })
	models := []pluginapi.ModelInfo{{ID: model}}
	route := func() string {
		_, got, _ := c.FreeRoute("pool", vendor, "")
		return got
	}
	audit := func() []state.FreePoolChange {
		_, events := c.store.FreePoolSnapshot(state.FreePoolAuditRetention)
		return events
	}

	if err := freePoolProbe(t, c, vendor, func(ctx context.Context) ([]pluginapi.ModelInfo, error) {
		reportVendorRates(ctx, models, "0")
		return models, nil
	}); err != nil {
		t.Fatal(err)
	}
	if route() != model {
		t.Fatal("明确的零倍率观察后应放行")
	}

	// 上游 5xx / 网络抖动 / 超时：三种都只撤销资格。
	for _, tc := range []struct {
		name  string
		fetch func(ctx context.Context) ([]pluginapi.ModelInfo, error)
	}{
		{"上游 5xx", func(context.Context) ([]pluginapi.ModelInfo, error) {
			return nil, fmt.Errorf("upstream catalog failed: 503")
		}},
		{"网络抖动", func(context.Context) ([]pluginapi.ModelInfo, error) {
			return nil, errors.New("connection reset by peer")
		}},
		{"超时", func(ctx context.Context) ([]pluginapi.ModelInfo, error) {
			timeout, cancel := context.WithTimeout(ctx, 5*time.Millisecond)
			defer cancel()
			<-timeout.Done()
			return nil, timeout.Err()
		}},
	} {
		if err := freePoolProbe(t, c, vendor, tc.fetch); err == nil {
			t.Fatalf("%s：探测应当失败", tc.name)
		}
		if route() != "" {
			t.Fatalf("%s：探测失败后仍放行（未 fail-closed）", tc.name)
		}
		if len(alerts) != 0 || len(audit()) != 0 {
			t.Fatalf("%s：瞬时错误不应产生审计或告警：%+v %+v", tc.name, alerts, audit())
		}
		if len(c.Registered(vendor)) != 1 {
			t.Fatalf("%s：目录缓存被清空", tc.name)
		}
	}

	// 失败后重新观察到零：恢复资格，但基线未变，不产生恢复事件。
	if err := freePoolProbe(t, c, vendor, func(ctx context.Context) ([]pluginapi.ModelInfo, error) {
		reportVendorRates(ctx, models, "0")
		return models, nil
	}); err != nil {
		t.Fatal(err)
	}
	if route() != model || len(alerts) != 0 || len(audit()) != 0 {
		t.Fatalf("恢复零倍率不应产生事件：route=%q alerts=%+v audit=%+v", route(), alerts, audit())
	}

	// 真实的 0 → 非零：正常摘除，告警一次并写审计。
	if err := freePoolProbe(t, c, vendor, func(ctx context.Context) ([]pluginapi.ModelInfo, error) {
		reportVendorRates(ctx, models, "0.25")
		return models, nil
	}); err != nil {
		t.Fatal(err)
	}
	if route() != "" || len(alerts) != 1 || alerts[0].Reason != "rate_nonzero" {
		t.Fatalf("真实变价应摘除并告警一次：route=%q alerts=%+v", route(), alerts)
	}
	if events := audit(); len(events) != 1 || events[0].Reason != "rate_nonzero" || events[0].PreviousRate != "0" {
		t.Fatalf("审计应保留失败前的比较基线：%+v", events)
	}

	// 再次抖动与重复的非零观察都不再告警。
	if err := freePoolProbe(t, c, vendor, func(context.Context) ([]pluginapi.ModelInfo, error) {
		return nil, errors.New("connection reset by peer")
	}); err == nil {
		t.Fatal("探测应当失败")
	}
	if err := freePoolProbe(t, c, vendor, func(ctx context.Context) ([]pluginapi.ModelInfo, error) {
		reportVendorRates(ctx, models, "0.25")
		return models, nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(alerts) != 1 || len(audit()) != 1 {
		t.Fatalf("同一故障被重复提醒：alerts=%d audit=%d", len(alerts), len(audit()))
	}
}

// 取消不是探测错误：不得撤销已经取得的免费资格。
func TestFreePoolCanceledProbeKeepsEvidence(t *testing.T) {
	c := newTestCatalog(t)
	t.Cleanup(c.store.Flush)
	const vendor, model = "workbuddyglobal", "test-model"
	c.Configure(ModelSettings{FreePoolAliases: []string{"pool=" + vendor + ":" + model}})
	models := []pluginapi.ModelInfo{{ID: model}}
	if err := freePoolProbe(t, c, vendor, func(ctx context.Context) ([]pluginapi.ModelInfo, error) {
		reportVendorRates(ctx, models, "0")
		return models, nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name  string
		fetch func(ctx context.Context) ([]pluginapi.ModelInfo, error)
	}{
		{"上游返回取消错误", func(context.Context) ([]pluginapi.ModelInfo, error) {
			return nil, fmt.Errorf("aborted: %w", context.Canceled)
		}},
		{"调用方取消", func(ctx context.Context) ([]pluginapi.ModelInfo, error) {
			canceled, cancel := context.WithCancel(ctx)
			cancel()
			return nil, canceled.Err()
		}},
	} {
		if err := freePoolProbe(t, c, vendor, tc.fetch); err == nil {
			t.Fatalf("%s：探测应当失败", tc.name)
		}
		if _, got, _ := c.FreeRoute("pool", vendor, ""); got != model {
			t.Fatalf("%s：取消被误判为计费未知", tc.name)
		}
	}
}

// 目录回退（旧缓存、过期条目）与「本轮没有倍率证据」都不是计费观察：
// 只撤销资格，不写审计、不告警，且早于失败的旧观察不能重新入池。
func TestFreePoolUnavailableAndEvidenceFreeProbesRevokeQuietly(t *testing.T) {
	c := newTestCatalog(t)
	t.Cleanup(c.store.Flush)
	const vendor, model = "workbuddyglobal", "test-model"
	c.Configure(ModelSettings{FreePoolAliases: []string{"pool=" + vendor + ":" + model}})
	var alerts []state.FreePoolChange
	c.SetFreePoolHooks(time.Now, func(change state.FreePoolChange) { alerts = append(alerts, change) })
	models := []pluginapi.ModelInfo{{ID: model}}
	route := func() string {
		_, got, _ := c.FreeRoute("pool", vendor, "")
		return got
	}
	seed := func() {
		t.Helper()
		if err := freePoolProbe(t, c, vendor, func(ctx context.Context) ([]pluginapi.ModelInfo, error) {
			reportVendorRates(ctx, models, "0")
			return models, nil
		}); err != nil {
			t.Fatal(err)
		}
		if route() != model {
			t.Fatal("零倍率观察后应放行")
		}
	}
	stale := time.Now().Add(-time.Hour)

	for _, tc := range []struct {
		name  string
		fetch func(ctx context.Context) ([]pluginapi.ModelInfo, error)
	}{
		{"目录回退", func(ctx context.Context) ([]pluginapi.ModelInfo, error) {
			core.ReportCatalogRateUnavailable(ctx, "")
			return models, nil
		}},
		{"本轮没有倍率证据", func(context.Context) ([]pluginapi.ModelInfo, error) {
			return models, nil
		}},
		{"账号不明的账号级证据", func(ctx context.Context) ([]pluginapi.ModelInfo, error) {
			core.ReportCatalogRates(ctx, "", "account", models,
				func(row pluginapi.ModelInfo) string { return row.ID },
				func(pluginapi.ModelInfo) string { return "0" })
			return models, nil
		}},
	} {
		seed()
		if err := freePoolProbe(t, c, vendor, tc.fetch); err != nil {
			t.Fatalf("%s：%v", tc.name, err)
		}
		if route() != "" {
			t.Fatalf("%s：没有新证据却仍然放行", tc.name)
		}
		if len(alerts) != 0 {
			t.Fatalf("%s：不应告警：%+v", tc.name, alerts)
		}
		if _, events := c.store.FreePoolSnapshot(state.FreePoolAuditRetention); len(events) != 0 {
			t.Fatalf("%s：不应写审计：%+v", tc.name, events)
		}
		if len(c.Registered(vendor)) != 1 {
			t.Fatalf("%s：目录缓存被清空", tc.name)
		}
		// 早于失败的旧观察（缓存回放）不能重新入池。
		if err := freePoolProbe(t, c, vendor, func(ctx context.Context) ([]pluginapi.ModelInfo, error) {
			core.ReportCatalogRatesAt(ctx, "", "vendor", stale, models,
				func(row pluginapi.ModelInfo) string { return row.ID },
				func(pluginapi.ModelInfo) string { return "0" })
			return models, nil
		}); err != nil {
			t.Fatal(err)
		}
		if route() != "" || len(alerts) != 0 {
			t.Fatalf("%s：旧缓存证据被重新接受", tc.name)
		}
	}
}

// 非纯免费供应商的探测失败不改变它的目录缓存策略，也不产生证据状态。
func TestFreePoolProbeFailureLeavesUnrelatedVendorUntouched(t *testing.T) {
	c := newTestCatalog(t)
	t.Cleanup(c.store.Flush)
	c.Configure(ModelSettings{FreePoolAliases: []string{"pool=workbuddyglobal:test-model"}})
	if err := freePoolProbe(t, c, "codearts", func(context.Context) ([]pluginapi.ModelInfo, error) {
		return nil, errors.New("upstream catalog failed: 503")
	}); err == nil {
		t.Fatal("探测应当失败")
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	if !c.freePools.failedAt["codearts"].IsZero() || !c.freeRateCutoffLocked("codearts").IsZero() {
		t.Fatal("非纯免费供应商被写入了失败水位")
	}
	if len(c.freePools.live) != 0 {
		t.Fatalf("非纯免费供应商不应留下证据：%+v", c.freePools.live)
	}
}

// 没有前值的首次观察不算计费变化：记录倍率、不写审计、不告警，但仍默认拒绝。
func TestFreePoolFirstNonzeroObservationIsNotAChange(t *testing.T) {
	c := newTestCatalog(t)
	t.Cleanup(c.store.Flush)
	const vendor, model = "workbuddyglobal", "test-model"
	c.Configure(ModelSettings{FreePoolAliases: []string{"pool=" + vendor + ":" + model}})
	var alerts []state.FreePoolChange
	c.SetFreePoolHooks(time.Now, func(change state.FreePoolChange) { alerts = append(alerts, change) })
	models := []pluginapi.ModelInfo{{ID: model}}
	if err := freePoolProbe(t, c, vendor, func(ctx context.Context) ([]pluginapi.ModelInfo, error) {
		reportVendorRates(ctx, models, "0.25")
		return models, nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, got, _ := c.FreeRoute("pool", vendor, ""); got != "" {
		t.Fatal("首次观察即为非零时必须拒绝")
	}
	if len(alerts) != 0 {
		t.Fatalf("无前值不应告警：%+v", alerts)
	}
	if _, events := c.store.FreePoolSnapshot(state.FreePoolAuditRetention); len(events) != 0 {
		t.Fatalf("无前值不应写审计：%+v", events)
	}
	rates, _ := c.store.FreePoolSnapshot(0)
	if rate, ok := rates[vendor+"::"+model]; !ok || rate.Rate != "0.25" {
		t.Fatalf("首次观察应记录倍率：%+v", rates)
	}
	// 同一非零状态重复观察不产生事件。
	if err := freePoolProbe(t, c, vendor, func(ctx context.Context) ([]pluginapi.ModelInfo, error) {
		reportVendorRates(ctx, models, "0.25")
		return models, nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(alerts) != 0 {
		t.Fatalf("重复观察不应告警：%+v", alerts)
	}
}

// 重启后证据为空（默认拒绝），失败水位不跨进程；重新取证后恢复。
func TestFreePoolRestartAfterProbeFailureRejectsUntilReobserved(t *testing.T) {
	c := newTestCatalog(t)
	t.Cleanup(c.store.Flush)
	const vendor, model = "workbuddyglobal", "test-model"
	settings := ModelSettings{FreePoolAliases: []string{"pool=" + vendor + ":" + model}}
	c.Configure(settings)
	models := []pluginapi.ModelInfo{{ID: model}}
	if err := freePoolProbe(t, c, vendor, func(ctx context.Context) ([]pluginapi.ModelInfo, error) {
		reportVendorRates(ctx, models, "0")
		return models, nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := freePoolProbe(t, c, vendor, func(context.Context) ([]pluginapi.ModelInfo, error) {
		return nil, errors.New("upstream catalog failed: 503")
	}); err == nil {
		t.Fatal("探测应当失败")
	}
	c.store.Flush()
	saved, errLoad := c.store.Load()
	if errLoad != nil {
		t.Fatal(errLoad)
	}
	restarted := NewCatalog(c.store, c.registry)
	restarted.Configure(settings)
	restarted.ReloadFromState(*saved)
	if _, got, _ := restarted.FreeRoute("pool", vendor, ""); got != "" {
		t.Fatal("重启后不得沿用进程内的免费证据")
	}
	if err := freePoolProbe(t, restarted, vendor, func(ctx context.Context) ([]pluginapi.ModelInfo, error) {
		reportVendorRates(ctx, models, "0")
		return models, nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, got, _ := restarted.FreeRoute("pool", vendor, ""); got != model {
		t.Fatal("重启后重新取证应恢复放行")
	}
}
