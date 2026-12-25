package admin

import (
	"context"
	"encoding/hex"
	"net/http"
	"strings"
	"time"

	"freetier2api-plugin/cpasdk/pluginapi"
	"freetier2api-plugin/internal/core"
	"freetier2api-plugin/internal/hostbridge"
	"freetier2api-plugin/internal/state"
)

const healthPath = "/health"

// AuthorizationHealth 连接授权保存和已存在的免费额度查询。
type AuthorizationHealth interface {
	AuthorizationSaved(fileName string, raw []byte)
	ForgetAccountHealth(accountID string)
	ObserveAccountHealth(core.Vendor, *core.Credential, string) func(*pluginapi.QuotaFetchResponse, error)
}

type healthBackend interface {
	HealthSnapshot(ctx context.Context) (HealthSnapshot, error)
	RecheckHealth(ctx context.Context, accountID, model string) error
	RoutingHealthChanged()
}

func (s *Service) routingHealthChanged() {
	if health, ok := s.deps.(healthBackend); ok {
		health.RoutingHealthChanged()
	}
}

type HealthSnapshot struct {
	SchemaVersion int             `json:"schema_version"`
	Accounts      []HealthAccount `json:"accounts"`
	Aliases       []HealthAlias   `json:"aliases"`
}

type HealthStatus struct {
	CheckQuota    string                    `json:"check_quota,omitempty"`
	CheckPhase    string                    `json:"check_phase,omitempty"`
	Status        string                    `json:"status"`
	CooldownStage int                       `json:"cooldown_stage"`
	NextProbeAt   *time.Time                `json:"next_probe_at"`
	ManualReason  string                    `json:"manual_reason,omitempty"`
	LastError     *core.ExecutionDiagnostic `json:"last_error"`
	LastSelfCheck *state.HealthSelfCheck    `json:"last_self_check"`
}

type HealthAccount struct {
	HealthStatus
	AccountID  string        `json:"account_id"`
	VendorID   string        `json:"vendor_id"`
	HostHealth string        `json:"host_health"`
	Models     []HealthModel `json:"models"`
}

type HealthModel struct {
	HealthStatus
	ModelID string `json:"model_id"`
}

type HealthAlias struct {
	AliasID           string `json:"alias_id"`
	Alias             string `json:"alias"`
	Channels          int    `json:"channels"`
	AvailableChannels int    `json:"available_channels"`
	CheckingChannels  int    `json:"checking_channels"`
	UnknownChannels   int    `json:"unknown_channels"`
}

func (s *Service) healthResponse(req pluginapi.ManagementRequest, recheck bool) pluginapi.ManagementResponse {
	if carriesMemberCredential(req.Headers) {
		return connectionError(http.StatusForbidden, "forbidden")
	}
	health, ok := s.deps.(healthBackend)
	if !ok {
		return healthResponseError(http.StatusServiceUnavailable, "health_unavailable")
	}
	ctx, cancel := hostbridge.ManagementContext(req, requestTimeout)
	defer cancel()
	if !recheck {
		view, err := health.HealthSnapshot(ctx)
		if err != nil {
			return healthResponseError(http.StatusServiceUnavailable, "health_unavailable")
		}
		return diagnosticsResponse(view)
	}
	input, err := decodeRequest[struct {
		AccountID string `json:"account_id"`
		ModelID   string `json:"model_id"`
	}](req.Body)
	_, digestErr := hex.DecodeString(input.AccountID)
	if err != nil || len(input.AccountID) != 64 || digestErr != nil ||
		strings.ToLower(input.AccountID) != input.AccountID || len(input.ModelID) > 256 {
		return healthResponseError(http.StatusBadRequest, "invalid_health_target")
	}
	if err := health.RecheckHealth(ctx, input.AccountID, input.ModelID); err != nil {
		failure := core.ToPluginError(err).(*core.PluginError)
		return healthResponseError(failure.HTTPStatus, failure.Code)
	}
	response := diagnosticsResponse(map[string]bool{"ok": true})
	response.StatusCode = http.StatusAccepted
	return response
}

func healthResponseError(status int, code string) pluginapi.ManagementResponse {
	response := diagnosticsResponse(map[string]string{"error": code})
	response.StatusCode = status
	return response
}
