package admin

import (
	"context"
	"encoding/hex"
	"net"
	"net/http"
	"regexp"
	"strings"
	"time"

	"freetier2api-plugin/cpasdk/pluginapi"
	"freetier2api-plugin/internal/core"
	"freetier2api-plugin/internal/hostbridge"
	"freetier2api-plugin/internal/state"
)

const (
	modelAvailabilityPath = "/models/availability"
	modelProbePath        = "/models/probes"
	MaxModelProbeTargets  = 128
)

type ModelTarget struct {
	AccountID string `json:"account_id"`
	ModelID   string `json:"model_id"`
}

type ModelAvailabilityRow struct {
	ModelTarget
	VendorID               string                    `json:"vendor_id"`
	Mode                   string                    `json:"mode"`
	Result                 string                    `json:"result"`
	HostHealth             string                    `json:"host_health"`
	Published              bool                      `json:"published"`
	HealthStatus           string                    `json:"health_status"`
	RecommendationEligible bool                      `json:"recommendation_eligible"`
	LastProbe              *state.ModelProbeEvidence `json:"last_probe"`
}

type ModelProbeItem struct {
	ModelTarget
	VendorID string                    `json:"vendor_id"`
	Status   string                    `json:"status"`
	Reason   string                    `json:"reason,omitempty"`
	Evidence *state.ModelProbeEvidence `json:"evidence"`
}

type ModelProbeBatch struct {
	SchemaVersion int              `json:"schema_version"`
	ID            string           `json:"id"`
	Status        string           `json:"status"`
	CreatedAt     time.Time        `json:"created_at"`
	FinishedAt    *time.Time       `json:"finished_at"`
	Items         []ModelProbeItem `json:"items"`
}

type modelAvailabilityBackend interface {
	ModelAvailability(context.Context) ([]ModelAvailabilityRow, error)
	SetModelAvailability(context.Context, ModelTarget, string) (ModelAvailabilityRow, error)
	StartModelProbe(context.Context, []ModelTarget) (ModelProbeBatch, error)
	ModelProbe(string, bool) (ModelProbeBatch, error)
}

var modelIdentifier = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/+-]{0,255}$`)

// ValidModelIdentifier 接受模型目录标识，拒绝 URL、地址和路径式输入。
func ValidModelIdentifier(model string) bool {
	if !modelIdentifier.MatchString(model) || strings.Contains(model, "://") {
		return false
	}
	for segment := range strings.SplitSeq(model, "/") {
		host, _, _ := strings.Cut(segment, ":")
		if segment == "" || segment == "." || segment == ".." || net.ParseIP(host) != nil {
			return false
		}
	}
	return true
}

func validModelTarget(target ModelTarget) bool {
	_, digestErr := hex.DecodeString(target.AccountID)
	return len(target.AccountID) == 64 && digestErr == nil && strings.ToLower(target.AccountID) == target.AccountID &&
		ValidModelIdentifier(target.ModelID)
}

func (s *Service) modelAvailabilityResponse(req pluginapi.ManagementRequest, method string) pluginapi.ManagementResponse {
	backend, response := s.modelAvailabilityAccess(req)
	if backend == nil {
		return response
	}
	ctx, cancel := hostbridge.ManagementContext(req, requestTimeout)
	defer cancel()
	if method == http.MethodGet {
		rows, err := backend.ModelAvailability(ctx)
		return modelAvailabilityJSON(http.StatusOK, map[string]any{"schema_version": 1, "models": rows}, err)
	}
	body, err := decodeRequest[struct {
		ModelTarget
		Mode string `json:"mode"`
	}](req.Body)
	if err != nil || !validModelTarget(body.ModelTarget) {
		return modelAvailabilityError(http.StatusBadRequest, "invalid_model_target")
	}
	switch body.Mode {
	case state.ModelEnabled, state.ModelExcluded, state.ModelDisabled:
	default:
		return modelAvailabilityError(http.StatusBadRequest, "invalid_model_mode")
	}
	row, err := backend.SetModelAvailability(ctx, body.ModelTarget, body.Mode)
	return modelAvailabilityJSON(http.StatusOK, map[string]any{"schema_version": 1, "model": row}, err)
}

func (s *Service) modelProbeResponse(req pluginapi.ManagementRequest, method string) pluginapi.ManagementResponse {
	backend, response := s.modelAvailabilityAccess(req)
	if backend == nil {
		return response
	}
	if method == http.MethodGet {
		ids := req.Query["id"]
		if len(ids) != 1 || !validDiagnosticID(ids[0]) {
			return modelAvailabilityError(http.StatusBadRequest, "invalid_probe_id")
		}
		batch, err := backend.ModelProbe(ids[0], false)
		return modelAvailabilityJSON(http.StatusOK, batch, err)
	}
	if len(req.Body) > 64*1024 {
		return modelAvailabilityError(http.StatusBadRequest, "invalid_probe_targets")
	}
	body, err := decodeRequest[struct {
		Targets []ModelTarget `json:"targets"`
	}](req.Body)
	if err != nil || len(body.Targets) == 0 || len(body.Targets) > MaxModelProbeTargets {
		return modelAvailabilityError(http.StatusBadRequest, "invalid_probe_targets")
	}
	for _, target := range body.Targets {
		if !validModelTarget(target) {
			return modelAvailabilityError(http.StatusBadRequest, "invalid_model_target")
		}
	}
	ctx, cancel := hostbridge.ManagementContext(req, requestTimeout)
	defer cancel()
	batch, err := backend.StartModelProbe(ctx, body.Targets)
	return modelAvailabilityJSON(http.StatusAccepted, batch, err)
}

func (s *Service) cancelModelProbeResponse(req pluginapi.ManagementRequest) pluginapi.ManagementResponse {
	backend, response := s.modelAvailabilityAccess(req)
	if backend == nil {
		return response
	}
	body, err := decodeRequest[struct {
		ID string `json:"id"`
	}](req.Body)
	if err != nil || !validDiagnosticID(body.ID) {
		return modelAvailabilityError(http.StatusBadRequest, "invalid_probe_id")
	}
	batch, err := backend.ModelProbe(body.ID, true)
	return modelAvailabilityJSON(http.StatusOK, batch, err)
}

func (s *Service) modelAvailabilityAccess(req pluginapi.ManagementRequest) (modelAvailabilityBackend, pluginapi.ManagementResponse) {
	if carriesMemberCredential(req.Headers) {
		return nil, modelAvailabilityError(http.StatusForbidden, "forbidden")
	}
	backend, ok := s.deps.(modelAvailabilityBackend)
	if !ok {
		return nil, modelAvailabilityError(http.StatusServiceUnavailable, "model_availability_unavailable")
	}
	return backend, pluginapi.ManagementResponse{}
}

func modelAvailabilityError(status int, code string) pluginapi.ManagementResponse {
	response := diagnosticsResponse(map[string]any{"schema_version": 1, "error": code})
	response.StatusCode = status
	return response
}

func modelAvailabilityJSON(status int, payload any, err error) pluginapi.ManagementResponse {
	if err != nil {
		failure, ok := err.(*core.PluginError)
		if !ok {
			return modelAvailabilityError(http.StatusServiceUnavailable, "model_availability_unavailable")
		}
		return modelAvailabilityError(failure.HTTPStatus, failure.Code)
	}
	response := diagnosticsResponse(payload)
	response.StatusCode = status
	return response
}
