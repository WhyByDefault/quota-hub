package admin

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"freetier2api-plugin/cpasdk/pluginapi"
	"freetier2api-plugin/internal/core"
	"freetier2api-plugin/internal/state"
)

func TestFreePoolBillingTransitionsAndRecovery(t *testing.T) {
	c := newTestCatalog(t)
	t.Cleanup(c.store.Flush)
	const vendor = "workbuddyglobal"
	const model = "test-model"
	settings := ModelSettings{FreePoolAliases: []string{"locked", "shared=workbuddyglobal:test-model"}}
	c.Configure(settings)
	c.SetAlias(vendor, model, "locked")
	now := time.Date(2026, 12, 24, 17, 0, 0, 0, time.FixedZone("UTC+8", 8*3600))
	var alerts []state.FreePoolChange
	c.SetFreePoolHooks(func() time.Time { return now }, func(change state.FreePoolChange) {
		alerts = append(alerts, change)
	})
	models := []pluginapi.ModelInfo{{ID: model}}
	commit := func(raw string) {
		t.Helper()
		_, err := c.withCatalogProbe(context.Background(), vendor, "", func(ctx context.Context) ([]pluginapi.ModelInfo, error) {
			core.ReportCatalogRates(ctx, "", "vendor", models, func(row pluginapi.ModelInfo) string { return row.ID },
				func(pluginapi.ModelInfo) string { return raw })
			return models, nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	assertRoute := func(c *Catalog, want string) {
		t.Helper()
		for _, request := range []string{"LOCKED", "shared(high)"} {
			if alias, got, _ := c.FreeRoute(request, vendor, ""); alias == "" || got != want {
				t.Fatalf("%s 解析为 %q/%q，预期官方模型 %q", request, alias, got, want)
			}
		}
	}
	c.LoadCachedState([]core.CachedModel{{VendorID: vendor, ID: model, Credits: "0.00X"}})
	assertRoute(c, "")
	commit("0x")
	assertRoute(c, model)
	commit("0.15x")
	assertRoute(c, "")
	commit("0.15")
	if len(alerts) != 1 || !slices.Equal(alerts[0].Aliases, []string{"locked", "shared"}) ||
		!slices.Equal(alerts[0].EmptyAliases, alerts[0].Aliases) || alerts[0].At.Location() != time.UTC {
		t.Fatalf("摘除事件异常：%+v", alerts)
	}
	if len(c.Registered(vendor)) != 1 || c.ResolveOutboundModel(vendor, vendor+"-"+model) != model {
		t.Fatal("锁定池改变了缓存或直连")
	}

	c.store.Flush()
	saved, err := c.store.Load()
	if err != nil {
		t.Fatal(err)
	}
	restarted := NewCatalog(c.store, c.registry)
	restarted.Configure(settings)
	restarted.ReloadFromState(*saved)
	assertRoute(restarted, "")
	c = restarted
	c.SetFreePoolHooks(func() time.Time { return now.Add(time.Hour) }, func(change state.FreePoolChange) {
		alerts = append(alerts, change)
	})
	commit("0.15x")
	commit("0×")
	assertRoute(c, model)
	commit("")
	commit("低")
	assertRoute(c, "")
	view := c.FreePoolSnapshot()
	if len(alerts) != 2 || len(view.Audit) != 3 || view.Audit[0].Reason != "rate_unknown" ||
		view.Audit[1].Reason != "rate_restored" || view.Audit[2].Reason != "rate_nonzero" {
		t.Fatalf("恢复或去重失败：%+v，%+v", alerts, view.Audit)
	}
	for _, pool := range view.Pools {
		if len(pool.Members) != 0 || len(pool.Removed) != 1 || pool.Removed[0].Reason != "rate_unknown" {
			t.Fatalf("纯免费状态异常：%+v", pool)
		}
	}
}

func TestFreePoolConcurrentCatalogAndAliasUpdate(t *testing.T) {
	c := newTestCatalog(t)
	t.Cleanup(c.store.Flush)
	const vendor = "workbuddyglobal"
	const alias = "locked"
	c.Configure(ModelSettings{FreePoolAliases: []string{alias}})
	c.SetAlias(vendor, "a", alias)
	var wg sync.WaitGroup
	wg.Add(3)
	go func() {
		defer wg.Done()
		for i := range 128 {
			model := []string{"a", "b"}[i%2]
			c.commitCatalog(vendor, "", []pluginapi.ModelInfo{{ID: model}}, core.CatalogRates{
				Scope: "vendor", Rates: map[string]string{model: "0"},
			}, c.freePoolRevision())
		}
	}()
	go func() {
		defer wg.Done()
		for i := range 128 {
			c.SetAlias(vendor, []string{"a", "b"}[i%2], alias)
		}
	}()
	go func() {
		defer wg.Done()
		for range 256 {
			rows := []FreePoolCandidate{{VendorID: vendor}, {VendorID: vendor}}
			if got := c.CheckFreePoolCandidates(alias, "", rows); got != alias || rows[0] != rows[1] {
				t.Errorf("同一调度读取了不同目录：%q %+v", got, rows)
			}
			view := c.FreePoolSnapshot()
			pool := view.Pools[0]
			if len(pool.Members)+len(pool.Removed) != 1 {
				t.Errorf("别名更新只发布了一部分：%+v", pool)
			}
		}
	}()
	wg.Wait()
}

func TestFreePoolConfigList(t *testing.T) {
	for _, raw := range []string{
		"free_pool_aliases: locked,extra=workbuddyglobal:test",
		"free_pool_aliases:\n  - locked\n  - \"extra=workbuddyglobal:test\"",
		"free_pool_aliases: [locked, \"extra=workbuddyglobal:test\"]",
	} {
		cfg, err := DecodePluginConfig([]byte(raw), DefaultPluginConfig())
		if err != nil || !slices.Equal(cfg.FreePoolAliases, []string{"locked", "extra=workbuddyglobal:test"}) {
			t.Errorf("无效的纯免费配置解析：%+v %v", cfg.FreePoolAliases, err)
		}
	}
}

type accountRateVendor struct{ fakeVendor }

func (v *accountRateVendor) CatalogModelsForAuth(ctx context.Context, cred *core.Credential) ([]pluginapi.ModelInfo, error) {
	models := []pluginapi.ModelInfo{{ID: "model"}}
	core.ReportCatalogRatesAt(ctx, cred.FileIDValue(), "account", cred.Raw["at"].(time.Time), models,
		func(row pluginapi.ModelInfo) string { return row.ID }, func(pluginapi.ModelInfo) string { return cred.Raw["rate"].(string) })
	return models, nil
}

func TestFreePoolRequiresAccountEvidenceAndInvalidatesOlderProof(t *testing.T) {
	c := newTestCatalog(t)
	t.Cleanup(c.store.Flush)
	vendor := &accountRateVendor{fakeVendor: fakeVendor{Meta: core.Meta{VendorID: "priced", VendorRegion: "cn"}}}
	if err := c.registry.Register(vendor); err != nil {
		t.Fatal(err)
	}
	c.Configure(ModelSettings{FreePoolAliases: []string{"pool=priced:model"}})
	probe := func(file, rate string, at time.Time) {
		t.Helper()
		cred := &core.Credential{FileID: file, Raw: map[string]any{"rate": rate, "at": at}}
		if _, err := c.ProbeForAuth(context.Background(), vendor, cred, ""); err != nil {
			t.Fatal(err)
		}
	}
	route := func(file string) string {
		_, model, _ := c.FreeRoute("pool", vendor.ID(), AccountID(vendor.ID(), file, ""))
		return model
	}
	now := time.Now()
	probe("first", "0", now)
	if route("first") != "model" || route("other") != "" {
		t.Fatal("同一供应商的未取证账号不能借用另一账号的倍率")
	}
	probe("other", "0.5", now.Add(time.Second))
	if route("first") != "" || route("other") != "" {
		t.Fatal("确认非零后漏掉了更早的免费证明")
	}
	probe("first", "0", now)
	if route("first") != "" {
		t.Fatal("早于非零观测的目录缓存不能重新放行")
	}
	probe("first", "0", now.Add(2*time.Second))
	if route("first") != "model" || route("other") != "" {
		t.Fatal("重新观察到零后只恢复当次取证账号")
	}
}
