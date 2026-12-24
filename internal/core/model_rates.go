package core

import (
	"context"
	"encoding/json"
	"regexp"
	"strings"
	"time"

	"freetier2api-plugin/cpasdk/pluginapi"
)

// CatalogRates 随同本次目录返回原始计费证据。展示倍率、旧缓存及活动标签不能作证。
type CatalogRates struct {
	// FileID 为空时 Scope 必须为 "vendor" 才能用于任意账号。
	FileID     string
	Scope      string
	Rates      map[string]string
	ObservedAt time.Time
	// Unavailable 表示本轮目录没有可用的新证据（上游不可用、只回退到旧缓存）。
	// 它只撤销免费资格，不是一次计费观察：不写审计，也不发计费变动告警。
	Unavailable bool
}

type catalogRatesKey struct{}
type catalogRateCutoffKey struct{}

// WithCatalogRateCutoff 把「可接受的证据观察时刻下限」带进供应商的目录调用：
// 早于它的缓存条目不能当作本轮证据，供应商需要重新取证。
func WithCatalogRateCutoff(ctx context.Context, cutoff time.Time) context.Context {
	return context.WithValue(ctx, catalogRateCutoffKey{}, cutoff)
}

// CatalogRateCutoff 读取下限；未设置时返回零值（不过滤任何缓存）。
func CatalogRateCutoff(ctx context.Context) time.Time {
	cutoff, _ := ctx.Value(catalogRateCutoffKey{}).(time.Time)
	return cutoff
}

// ReportCatalogRateUnavailable 保留目录回退，同时将取证失败单独报告给目录层。
func ReportCatalogRateUnavailable(ctx context.Context, fileID string) {
	if record, ok := ctx.Value(catalogRatesKey{}).(func(CatalogRates)); ok {
		record(CatalogRates{FileID: fileID, Unavailable: true})
	}
}

func CollectCatalogRates(ctx context.Context) (context.Context, func() CatalogRates) {
	var observed CatalogRates
	return context.WithValue(ctx, catalogRatesKey{}, func(rates CatalogRates) { observed = rates }),
		func() CatalogRates { return observed }
}

func ReportCatalogRates[T any](ctx context.Context, fileID, scope string, models []T, id, rate func(T) string) {
	ReportCatalogRatesAt(ctx, fileID, scope, time.Now(), models, id, rate)
}

// ReportCatalogRatesAt 保留供应商缓存中原始目录的观察时刻。
func ReportCatalogRatesAt[T any](ctx context.Context, fileID, scope string, at time.Time, models []T, id, rate func(T) string) {
	record, ok := ctx.Value(catalogRatesKey{}).(func(CatalogRates))
	if !ok {
		return
	}
	out := make(map[string]string, len(models))
	for _, model := range models {
		key := strings.ToLower(strings.TrimSpace(id(model)))
		if key != "" {
			out[key] = MergeCatalogRate(out, key, rate(model))
		}
	}
	record(CatalogRates{FileID: fileID, Scope: scope, Rates: out, ObservedAt: at})
}

// MergeCatalogRate 要求同一模型的多条有效来源均明确为零。
func MergeCatalogRate(rates map[string]string, model, raw string) string {
	next, zero := ParseCatalogRate(raw)
	current, exists := rates[model]
	if !exists || current == "0" {
		return next
	}
	if zero || current != "" {
		return current
	}
	return next
}

var decimalRate = regexp.MustCompile(`^\+?([0-9]+(\.[0-9]*)?|\.[0-9]+)([eE][+-]?[0-9]+)?$`)

// ParseCatalogRate 在原始十进制文本上判断零，避免浮点下溢变成免费。
func ParseCatalogRate(raw string) (string, bool) {
	value := strings.TrimSpace(strings.ToLower(raw))
	value = strings.TrimSpace(strings.TrimSuffix(strings.TrimSuffix(value, "credits"), "credit"))
	if head, ok := strings.CutPrefix(value, "x"); ok {
		value = strings.TrimSpace(head)
	} else if strings.HasSuffix(value, "x") {
		value = strings.TrimSpace(strings.TrimSuffix(value, "x"))
	} else if strings.HasSuffix(value, "×") {
		value = strings.TrimSpace(strings.TrimSuffix(value, "×"))
	}
	if len(value) > 96 || !decimalRate.MatchString(value) {
		return "", false
	}
	base, _, _ := strings.Cut(value, "e")
	if strings.Trim(base, "0.+") == "" {
		return "0", true
	}
	return value, false
}

// CatalogRateText 只保留上游字符串和数值的原始表示。
func CatalogRateText(raw json.RawMessage) string {
	var label string
	if json.Unmarshal(raw, &label) == nil {
		return strings.TrimSpace(label)
	}
	var number json.Number
	if json.Unmarshal(raw, &number) == nil {
		return number.String()
	}
	return ""
}

type freePoolRequestKey struct{}

func FreePoolModelError() *PluginError {
	return RetryablePluginError("free_pool_empty", "No eligible zero-rate channel for this free pool.", 503)
}

func WithFreePool(ctx context.Context) context.Context {
	return context.WithValue(ctx, freePoolRequestKey{}, true)
}

func IsFreePool(ctx context.Context) bool {
	locked, _ := ctx.Value(freePoolRequestKey{}).(bool)
	return locked
}

// CatalogModelsProvider 为依赖共享注册清单的供应商提供实际账号证据。
type CatalogModelsProvider interface {
	CatalogModelsForAuth(context.Context, *Credential) ([]pluginapi.ModelInfo, error)
}
