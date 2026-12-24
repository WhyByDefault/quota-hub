package admin

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"sort"
	"strings"
	"time"

	"freetier2api-plugin/cpasdk/pluginapi"
	"freetier2api-plugin/internal/hostbridge"
	"freetier2api-plugin/internal/state"
	"freetier2api-plugin/internal/tasks"
)

type summaryPayload struct {
	SchemaVersion int                 `json:"schema_version"`
	Accounts      []summaryAccount    `json:"accounts"`
	Checkins      summaryCheckins     `json:"checkins"`
	QuotaTrends   []summaryQuotaTrend `json:"quota_trends"`
	AliasHits     []summaryAlias      `json:"alias_hits"`
}

type summaryAccount struct {
	AccountID      string             `json:"account_id"`
	VendorID       string             `json:"vendor_id"`
	Enabled        bool               `json:"enabled"`
	Health         string             `json:"health"`
	TokenExpiresAt *time.Time         `json:"token_expires_at"`
	Quota          *state.QuotaSample `json:"quota"`
}

type summaryQuotaTrend struct {
	AccountID string              `json:"account_id"`
	VendorID  string              `json:"vendor_id"`
	Samples   []state.QuotaSample `json:"samples"`
}

type summaryCheckins struct {
	Date    string           `json:"date"`
	Success int              `json:"success"`
	Failed  int              `json:"failed"`
	Skipped int              `json:"skipped"`
	Latest  []summaryCheckin `json:"latest"`
}

type summaryCheckin struct {
	AccountID string     `json:"account_id"`
	VendorID  string     `json:"vendor_id"`
	Date      string     `json:"date"`
	RunAt     *time.Time `json:"run_at"`
	Status    string     `json:"status"`
	Credit    int64      `json:"credit"`
}

func (s *Service) buildSummary(req pluginapi.ManagementRequest) summaryPayload {
	current := s.deps.State()
	today := s.tasks.Today()
	ctx, cancel := hostbridge.ManagementContext(req, requestTimeout)
	defer cancel()
	accounts := s.listAccountSummariesFromState(ctx, hostbridge.RequestCallbackID(req), current, today)
	return aggregateSummary(accounts, current.QuotaHistory, s.aliasStats.snapshot(), today, time.Now())
}

func opaqueAccountID(key string) string {
	if key == "" {
		return ""
	}
	digest := sha256.Sum256([]byte(key))
	return hex.EncodeToString(digest[:])
}

// AccountID 返回跨账号汇总、诊断和健康视图共享的派生标识。
func AccountID(vendorID, fileID, authID string) string {
	return opaqueAccountID(quotaCacheKey(vendorID, fileID, authID))
}

func aggregateSummary(accounts []accountSummary, history state.QuotaHistory, aliases []summaryAlias, today string, now time.Time) summaryPayload {
	out := summaryPayload{
		SchemaVersion: 1,
		Accounts:      make([]summaryAccount, 0, len(accounts)),
		Checkins:      summaryCheckins{Date: today, Latest: []summaryCheckin{}},
		QuotaTrends:   []summaryQuotaTrend{},
		AliasHits:     aliases,
	}
	for _, account := range accounts {
		key := quotaCacheKey(account.VendorID, account.FileID, account.AuthID)
		if key == "" {
			continue
		}
		// 文件名可能含昵称或密钥片段；只给客户端用于关联的派生 ID。
		id := opaqueAccountID(key)
		row := summaryAccount{AccountID: id, VendorID: account.VendorID, Enabled: !account.Disabled, Health: "unknown"}
		switch strings.ToLower(strings.TrimSpace(account.Status)) {
		case "active":
			row.Health = "active"
		case "error":
			row.Health = "error"
		case "pending", "refreshing", "unavailable":
			row.Health = "unavailable"
		}
		if account.unavailable {
			row.Health = "unavailable"
		}
		if expiry := account.tokenExpiry; expiry > 0 {
			expiresAt := time.Unix(expiry, 0).UTC()
			if expiresAt.Year() <= 9999 {
				row.TokenExpiresAt = &expiresAt
				if !now.Before(expiresAt) {
					row.Health = "expired"
				}
			}
		}
		if account.Disabled {
			row.Health = "disabled"
		}
		if account.SupportsQuota {
			samples := history[key]
			if len(samples) > 0 {
				row.Quota = &samples[len(samples)-1]
			}
			if q := account.Quota; q != nil && !q.observation.ObservedAt.IsZero() &&
				(row.Quota == nil || q.observation.ObservedAt.After(row.Quota.ObservedAt)) {
				row.Quota = &q.observation
			}
			out.QuotaTrends = append(out.QuotaTrends, summaryQuotaTrend{id, account.VendorID, append([]state.QuotaSample{}, samples...)})
		}
		out.Accounts = append(out.Accounts, row)
		out.Checkins.addAccount(id, account)
	}
	sort.Slice(out.Accounts, func(i, j int) bool { return out.Accounts[i].AccountID < out.Accounts[j].AccountID })
	sort.Slice(out.QuotaTrends, func(i, j int) bool { return out.QuotaTrends[i].AccountID < out.QuotaTrends[j].AccountID })
	sort.Slice(out.Checkins.Latest, func(i, j int) bool { return out.Checkins.Latest[i].AccountID < out.Checkins.Latest[j].AccountID })
	return out
}

func (s *summaryCheckins) addAccount(id string, account accountSummary) {
	latest := summaryCheckin{AccountID: id, VendorID: account.VendorID}
	hasToday := false
	for _, entry := range account.CheckinHistory {
		day := tasks.CheckinEntryDay(entry.RunAt)
		if day == "" {
			continue
		}
		switch entry.Status {
		case "success", "error", "already":
		default:
			continue
		}
		if day == s.Date {
			hasToday = true
			switch entry.Status {
			case "success":
				s.Success++
			case "error":
				s.Failed++
			case "already":
				s.Skipped++
			}
		}
		at, _ := time.Parse(time.RFC3339, entry.RunAt)
		if latest.RunAt == nil || at.After(*latest.RunAt) {
			at = at.UTC()
			latest.Date, latest.RunAt, latest.Status, latest.Credit = day, &at, entry.Status, entry.Credit
		}
	}

	// 旧版状态或跨日清理后，Checkin 只知道日期和累计字段。
	if record := account.Checkin; record != nil {
		day, status := record.LastDate, "confirmed"
		if record.ProvisionalDate > day {
			day, status = record.ProvisionalDate, "pending_confirmation"
		}
		if _, err := time.Parse(time.DateOnly, day); err == nil {
			if day > latest.Date {
				latest.Date, latest.Status, latest.RunAt, latest.Credit = day, status, nil, 0
			}
			if !hasToday && day == s.Date {
				if status == "confirmed" {
					s.Success++
				} else {
					s.Skipped++
				}
			}
		}
	}
	if latest.Date != "" {
		s.Latest = append(s.Latest, latest)
	}
}

func (s *Service) summaryResponse(req pluginapi.ManagementRequest) pluginapi.ManagementResponse {
	response := JSONResponse(http.StatusOK, s.buildSummary(req))
	response.Headers.Set("Cache-Control", "no-store")
	return response
}
