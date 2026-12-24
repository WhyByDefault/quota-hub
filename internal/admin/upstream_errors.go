package admin

import (
	"crypto/rand"
	"encoding/hex"
	"net/http"
	"strings"
	"sync"
	"time"

	"freetier2api-plugin/cpasdk/pluginapi"
	"freetier2api-plugin/internal/core"
	"freetier2api-plugin/internal/hostbridge"
	"freetier2api-plugin/internal/logger"
)

const upstreamErrorCapacity = 256
const upstreamErrorPath = "/upstream-errors"

type upstreamErrorRecord struct {
	core.ExecutionDiagnostic
	RequestID  string    `json:"request_id"`
	OccurredAt time.Time `json:"occurred_at"`
	VendorID   string    `json:"vendor_id"`
	ChannelID  string    `json:"channel_id"`
	Health     string    `json:"health"`
	hostAuthID string
}

type upstreamErrorHistory struct {
	mu      sync.Mutex
	records [upstreamErrorCapacity]upstreamErrorRecord
	next    int
	count   int
}

// RecordUpstreamError 保存有上限的进程内快照，日志只记录固定分类、供应商和关联号。
func (s *Service) RecordUpstreamError(vendorID, fileID, authID string, occurredAt time.Time, diagnostic core.ExecutionDiagnostic) string {
	id := NewDiagnosticID()
	record := upstreamErrorRecord{
		ExecutionDiagnostic: diagnostic,
		RequestID:           id,
		OccurredAt:          occurredAt.UTC(),
		VendorID:            vendorID,
		ChannelID:           AccountID(vendorID, fileID, authID),
		hostAuthID:          opaqueAccountID(strings.TrimSpace(authID)),
	}
	history := &s.upstreamErrors
	history.mu.Lock()
	history.records[history.next] = record
	history.next = (history.next + 1) % len(history.records)
	history.count = min(history.count+1, len(history.records))
	history.mu.Unlock()

	logger.Error("上游执行失败 request_id=%s vendor_id=%s category=%s action=%s", id, vendorID, diagnostic.Category, diagnostic.Action)
	return id
}

func NewDiagnosticID() string {
	var randomID [16]byte
	_, _ = rand.Read(randomID[:])
	return hex.EncodeToString(randomID[:])
}

func (h *upstreamErrorHistory) snapshot(id string) []upstreamErrorRecord {
	h.mu.Lock()
	defer h.mu.Unlock()
	records := make([]upstreamErrorRecord, 0, h.count)
	for offset := 1; offset <= h.count; offset++ {
		record := h.records[(h.next-offset+len(h.records))%len(h.records)]
		if id == "" || id == record.RequestID {
			records = append(records, record)
		}
	}
	return records
}

func (s *Service) upstreamErrorsResponse(req pluginapi.ManagementRequest) pluginapi.ManagementResponse {
	if carriesMemberCredential(req.Headers) {
		return connectionError(http.StatusForbidden, "forbidden")
	}
	var id string
	if values, present := req.Query["request_id"]; present {
		if len(values) != 1 || !validDiagnosticID(values[0]) {
			response := diagnosticsResponse(map[string]string{"error": "invalid_request_id"})
			response.StatusCode = http.StatusBadRequest
			return response
		}
		id = values[0]
	}

	records := s.upstreamErrors.snapshot(id)
	if len(records) > 0 {
		s.fillUpstreamHealth(req, records)
	}
	return diagnosticsResponse(struct {
		SchemaVersion int                   `json:"schema_version"`
		Records       []upstreamErrorRecord `json:"records"`
	}{SchemaVersion: 1, Records: records})
}

func validDiagnosticID(value string) bool {
	if len(value) != 32 {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil && value == strings.ToLower(value)
}

// fillUpstreamHealth 读取查询时的宿主快照。没有对应状态时返回 unknown。
func (s *Service) fillUpstreamHealth(req pluginapi.ManagementRequest, records []upstreamErrorRecord) {
	ctx, cancel := hostbridge.ManagementContext(req, requestTimeout)
	defer cancel()
	auths, _ := hostbridge.ListAuths(ctx, hostbridge.RequestCallbackID(req), s.registry)
	healthByChannel := make(map[string]string, len(auths))
	for _, auth := range auths {
		health := HostHealth(auth)
		for _, id := range []string{auth.ID, auth.AuthIndex} {
			if channel := opaqueAccountID(strings.TrimSpace(id)); channel != "" {
				healthByChannel[channel] = health
			}
		}
	}
	for i := range records {
		records[i].Health = core.FirstNonEmpty(healthByChannel[records[i].hostAuthID], "unknown")
	}
}

// HostHealth 归一化 CPA 当前凭证状态，供管理诊断使用。
func HostHealth(auth core.HostAuth) string {
	switch {
	case auth.Disabled || auth.Status == "disabled":
		return "disabled"
	case auth.Unavailable:
		return "unavailable"
	}
	switch auth.Status {
	case "active", "error", "unavailable":
		return auth.Status
	case "pending", "refreshing":
		return "unavailable"
	default:
		return "unknown"
	}
}
