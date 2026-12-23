package state

import (
	"encoding/json"
	"sort"
	"time"
)

const quotaHistoryDays = 30

// QuotaSample 只保留额度数字和采样时间，避免把供应商原始文本带入历史。
type QuotaSample struct {
	ObservedAt time.Time `json:"observed_at"`
	Remaining  int64     `json:"remaining"`
	Total      int64     `json:"total"`
	HasTotal   bool      `json:"has_total"`
	Unlimited  bool      `json:"unlimited"`
}

// QuotaHistory 以供应商和账号为键，每个 UTC 日期保留最后一个成功读数。
type QuotaHistory map[string][]QuotaSample

// UnmarshalJSON 跳过损坏的账号序列或采样点，避免连带丢弃整份状态。
func (h *QuotaHistory) UnmarshalJSON(raw []byte) error {
	*h = nil
	var entries map[string]json.RawMessage
	if json.Unmarshal(raw, &entries) != nil {
		return nil
	}
	for key, entry := range entries {
		var samples []json.RawMessage
		if json.Unmarshal(entry, &samples) != nil {
			continue
		}
		for _, rawSample := range samples {
			var decoded struct {
				QuotaSample
				Remaining *int64 `json:"remaining"`
			}
			if json.Unmarshal(rawSample, &decoded) == nil && decoded.Remaining != nil {
				decoded.QuotaSample.Remaining = *decoded.Remaining
				h.record(key, decoded.QuotaSample)
			}
		}
	}
	return nil
}

// RecordQuota 在现有状态更新中记录成功的额度查询。
func (s *State) RecordQuota(vendorID, accountID string, sample QuotaSample) {
	s.QuotaHistory.record(CheckinHistoryKey(vendorID, accountID), sample)
}

func (h *QuotaHistory) record(key string, sample QuotaSample) {
	if key == "" || sample.ObservedAt.IsZero() || sample.Remaining < 0 || (sample.HasTotal && sample.Total < 0) {
		return
	}
	if *h == nil {
		*h = make(QuotaHistory)
	}
	sample.ObservedAt = sample.ObservedAt.UTC()
	series := (*h)[key]
	day := sample.ObservedAt.Truncate(24 * time.Hour)
	i := sort.Search(len(series), func(i int) bool { return !series[i].ObservedAt.Truncate(24 * time.Hour).Before(day) })
	if i < len(series) && series[i].ObservedAt.Truncate(24*time.Hour).Equal(day) {
		if !sample.ObservedAt.Before(series[i].ObservedAt) {
			series[i] = sample
		}
		return
	}
	series = append(series, QuotaSample{})
	copy(series[i+1:], series[i:])
	series[i] = sample
	if len(series) > quotaHistoryDays {
		copy(series, series[1:])
		series = series[:quotaHistoryDays]
	}
	(*h)[key] = series
}
