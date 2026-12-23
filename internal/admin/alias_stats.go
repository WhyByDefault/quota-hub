package admin

import (
	"context"
	"errors"
	"net/http"
	"sort"
	"sync"

	"freetier2api-plugin/internal/core"
)

const maxTrackedAliases = 512

type aliasExecutionStats struct {
	mu   sync.RWMutex
	hits map[string]map[string]summaryAliasVendor
}

type summaryAlias struct {
	Alias    string               `json:"alias"`
	Attempts uint64               `json:"attempts"`
	Vendors  []summaryAliasVendor `json:"vendors"`
}

type summaryAliasVendor struct {
	VendorID        string  `json:"vendor_id"`
	Attempts        uint64  `json:"attempts"`
	Share           float64 `json:"share"`
	Success         uint64  `json:"success"`
	Failed          uint64  `json:"failed"`
	LastErrorReason string  `json:"last_error_reason"`
}

// RecordAliasExecution 接收执行层已完成的供应商调用。计数与错误分类只保存在进程内。
func (s *Service) RecordAliasExecution(alias, vendorID string, err error) {
	if alias == "" || len(alias) > 256 {
		return
	}
	reason := ""
	if err != nil {
		reason = aliasErrorReason(err)
	}
	stats := &s.aliasStats
	stats.mu.Lock()
	defer stats.mu.Unlock()
	vendors := stats.hits[alias]
	if vendors == nil {
		if len(stats.hits) >= maxTrackedAliases {
			return
		}
		if stats.hits == nil {
			stats.hits = make(map[string]map[string]summaryAliasVendor)
		}
		vendors = make(map[string]summaryAliasVendor)
		stats.hits[alias] = vendors
	}
	row := vendors[vendorID]
	row.VendorID = vendorID
	row.Attempts++
	if err == nil {
		row.Success++
	} else {
		row.Failed++
		row.LastErrorReason = reason
	}
	vendors[vendorID] = row
}

// aliasErrorReason 只保留长度受控的分类标识，原始报错可能含上游响应或凭证。
func aliasErrorReason(err error) string {
	switch {
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	}
	classified, _ := core.ToPluginError(err).(*core.PluginError)
	if classified == nil {
		return "upstream_error"
	}
	switch classified.HTTPStatus {
	case http.StatusUnauthorized, http.StatusForbidden:
		return "auth_rejected"
	case http.StatusPaymentRequired:
		return "quota_exhausted"
	case http.StatusTooManyRequests:
		return "rate_limited"
	case http.StatusRequestTimeout, http.StatusGatewayTimeout:
		return "timeout"
	case http.StatusServiceUnavailable:
		return "upstream_unavailable"
	case http.StatusBadRequest, http.StatusUnprocessableEntity:
		return "request_rejected"
	default:
		return "upstream_error"
	}
}

func (s *aliasExecutionStats) snapshot() []summaryAlias {
	s.mu.RLock()
	out := make([]summaryAlias, 0, len(s.hits))
	for alias, vendors := range s.hits {
		row := summaryAlias{Alias: alias, Vendors: make([]summaryAliasVendor, 0, len(vendors))}
		for _, vendor := range vendors {
			row.Attempts += vendor.Attempts
			row.Vendors = append(row.Vendors, vendor)
		}
		out = append(out, row)
	}
	s.mu.RUnlock()
	for _, row := range out {
		for i := range row.Vendors {
			row.Vendors[i].Share = float64(row.Vendors[i].Attempts) / float64(row.Attempts)
		}
		sort.Slice(row.Vendors, func(i, j int) bool { return row.Vendors[i].VendorID < row.Vendors[j].VendorID })
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Alias < out[j].Alias })
	return out
}
