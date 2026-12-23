package admin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"freetier2api-plugin/cpasdk/pluginapi"
	"freetier2api-plugin/internal/core"
	"freetier2api-plugin/internal/hostbridge"
	"freetier2api-plugin/internal/state"
)

const diagnosticsSchema = 1

type doctorIssue struct {
	Code       string `json:"code"`
	Category   string `json:"category"`
	Severity   string `json:"severity"`
	Target     string `json:"target"`
	Suggestion string `json:"suggestion"`
}

type doctorReport struct {
	SchemaVersion   int           `json:"schema_version"`
	TokenExpiryDays int           `json:"token_expiry_days"`
	Summary         string        `json:"summary"`
	Issues          []doctorIssue `json:"issues"`
}

func (r *doctorReport) add(category, code, severity, target, suggestion string) {
	r.Issues = append(r.Issues, doctorIssue{code, category, severity, target, suggestion})
}

func (r *doctorReport) summarize() {
	var text strings.Builder
	fmt.Fprintf(&text, "Doctor 体检发现 %d 项提示（Token 预警窗口 %d 天）。", len(r.Issues), r.TokenExpiryDays)
	for _, issue := range r.Issues {
		fmt.Fprintf(&text, "\n[%s] %s · %s · %s", issue.Severity, issue.Code, issue.Target, issue.Suggestion)
	}
	r.Summary = text.String()
}

func (s *Service) handleDoctor(req pluginapi.ManagementRequest) pluginapi.ManagementResponse {
	cfg := s.deps.Config()
	days := cfg.NotifyTokenExpiryDays
	if settings := s.deps.State().Notify; settings != nil {
		days = settings.TokenExpiryDays
	}
	if days <= 0 || days > 365 {
		days = DefaultPluginConfig().NotifyTokenExpiryDays
	}
	report := doctorReport{SchemaVersion: diagnosticsSchema, TokenExpiryDays: days, Issues: []doctorIssue{}}
	authDir := report.checkConfig("config.yaml", cfg.Raw)
	report.checkState(cfg.StateDir)
	ctx, cancel := hostbridge.ManagementContext(req, requestTimeout)
	defer cancel()
	active := s.inspectCredentials(ctx, hostbridge.RequestCallbackID(req), authDir, time.Now(), &report)
	pools := s.diagnosticPools(active, &report)
	report.checkPools(pools)
	report.summarize()
	return diagnosticsResponse(report)
}

func diagnosticsResponse(payload any) pluginapi.ManagementResponse {
	response := JSONResponse(http.StatusOK, payload)
	response.Headers.Set("Cache-Control", "no-store")
	return response
}

// diagnosticPools 使用预设同一套模型来源、供应商状态和禁用键解释，仅持有读锁。
func (s *Service) diagnosticPools(active map[string]bool, report *doctorReport) map[string][]core.CachedModel {
	pools := map[string][]core.CachedModel{}
	c := s.deps.Model()
	if c == nil || c.store == nil {
		if report != nil {
			report.add("config", "catalog_unavailable", "warning", "models", "模型缓存不可用，请检查插件初始化状态。")
		}
		return pools
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	current := c.store.Snapshot()
	models := c.profileModelsLocked(active)
	disabled := c.disabledSetLocked(current.DisabledModels)
	byAliasKey := map[string]profileModel{}
	present := map[string]bool{}
	knownKeys := map[string]bool{}
	for _, model := range models {
		byAliasKey[model.aliasKey] = model
		knownKeys[model.key], knownKeys[model.ID] = true, true
		if model.active && !model.extra && !disabled[model.key] && !disabled[model.ID] {
			present[aliasScopedKey(model.VendorID, strings.ToLower(model.ID))] = true
		}
	}
	for _, key := range slices.Sorted(maps.Keys(current.ModelAliases)) {
		canonical := c.canonicalAliasKey(key)
		model, exists := byAliasKey[canonical]
		alias := c.aliases[canonical]
		if !exists || !model.active || disabled[model.key] || disabled[model.ID] || alias == "" {
			if report != nil {
				report.add("config", "alias_target_inactive", "warning", "model_aliases."+key, "检查别名目标是否存在、供应商是否启用以及模型是否被停用。")
			}
			continue
		}
		if !clientAliasSafe(alias) && report != nil {
			report.add("config", "alias_not_exportable", "warning", "model_aliases."+key, "客户端导出不支持包含空白、控制字符、逗号或花括号的别名，请改用短别名。")
		}
		if !strings.EqualFold(alias, model.ID) && present[aliasScopedKey(model.VendorID, strings.ToLower(alias))] {
			if report != nil {
				report.add("config", "alias_conflict", "warning", "model_aliases."+key, "更换与同供应商官方模型不冲突的别名。")
			}
			continue
		}
	}
	poolNames := map[string]string{}
	for _, model := range models {
		if !model.active || disabled[model.key] || disabled[model.ID] {
			continue
		}
		alias := c.aliases[model.aliasKey]
		if alias != "" && (strings.EqualFold(alias, model.ID) || !present[aliasScopedKey(model.VendorID, strings.ToLower(alias))]) {
			folded := strings.ToLower(alias)
			name, exists := poolNames[folded]
			if !exists {
				name = alias
				poolNames[folded] = name
			}
			pools[name] = append(pools[name], model.CachedModel)
		}
	}
	if report != nil {
		keys := slices.Concat(c.settings.DisabledModels, current.DisabledModels)
		slices.Sort(keys)
		for _, key := range slices.Compact(keys) {
			if !slices.ContainsFunc(c.ExpandKeys(key), func(expanded string) bool { return knownKeys[expanded] }) {
				report.add("config", "disabled_model_missing", "warning", "disabled_models."+key, "核对模型缓存和停用键，确认模型改名或下架后再清理旧键。")
			}
		}
		for _, item := range current.Models {
			if _, registered := c.registry.ByID(cachedVendorID(item)); strings.TrimSpace(item.ID) == "" || !registered {
				report.add("config", "cached_model_invalid", "warning", "models", "缓存中有缺少模型 ID 或供应商未知的条目，请刷新模型清单。")
				break
			}
		}
	}
	return pools
}

func (r *doctorReport) checkPools(pools map[string][]core.CachedModel) {
	for _, alias := range slices.Sorted(maps.Keys(pools)) {
		members := pools[alias]
		if len(members) < 2 {
			continue
		}
		var imageMismatch bool
		var known, unknown int
		var low, high float64
		for _, model := range members {
			imageMismatch = imageMismatch || model.SupportsImages != members[0].SupportsImages
			rate, ok := profileRate(model.Credits)
			if !ok {
				unknown++
				continue
			}
			if known == 0 {
				low, high = rate, rate
			}
			known++
			low, high = min(low, rate), max(high, rate)
		}
		if imageMismatch {
			r.add("pool", "pool_image_mismatch", "warning", alias, "将支持图片和仅支持文本的渠道拆成不同别名。")
		}
		if known > 0 && unknown > 0 {
			r.add("pool", "pool_rate_unknown", "warning", alias, "核实未知倍率渠道的计费后再合池。")
		}
		if high > low && (low == 0 || high >= 2*low) {
			r.add("pool", "pool_rate_mismatch", "warning", alias, "将免费和付费渠道或倍率相差至少两倍的渠道分池。")
		}
	}
}

// readDiagnosticFile 限制读取规模并跳过目录、管道等非普通文件。
func readDiagnosticFile(path string, limit int64) ([]byte, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0444 == 0 || info.Size() > limit {
		return nil, os.ErrPermission
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	raw, err := io.ReadAll(io.LimitReader(file, limit+1))
	if int64(len(raw)) > limit {
		return nil, os.ErrPermission
	}
	return raw, err
}

func (r *doctorReport) checkState(dir string) {
	if dir == "" {
		return
	}
	path := filepath.Join(dir, StateFileName)
	raw, err := readDiagnosticFile(path, 32<<20)
	switch {
	case errors.Is(err, os.ErrNotExist):
		if files, _ := filepath.Glob(path + ".corrupt-*"); len(files) > 0 {
			r.add("config", "state_quarantined", "warning", StateFileName, "发现已隔离的状态文件，请检查有效备份。")
		}
	case err != nil:
		r.add("config", "state_unreadable", "warning", StateFileName, "检查状态文件的可读性和大小。")
	default:
		var snapshot *state.State
		if json.Unmarshal(raw, &snapshot) != nil || snapshot == nil {
			r.add("config", "state_invalid", "error", StateFileName, "检查状态文件格式并从有效备份恢复。")
		}
	}
}

func (s *Service) inspectCredentials(ctx context.Context, callbackID, authDir string, now time.Time, report *doctorReport) map[string]bool {
	active := map[string]bool{}
	if s.registry == nil {
		return active
	}
	entries, err := hostbridge.ListAuths(ctx, callbackID, s.registry)
	if err != nil {
		report.add("credential", "credential_list_unavailable", "warning", "credentials", "检查宿主凭证清单是否可访问。")
	}
	if err == nil && len(entries) == 0 {
		report.add("credential", "credentials_empty", "info", "credentials", "如需启用供应商，请先添加账号。")
	}
	dirs := map[string]bool{}
	if authDir != "" {
		dirs[hostbridge.ResolveAuthPath(authDir)] = true
	}
	for index, entry := range entries {
		if ctx.Err() != nil {
			report.add("credential", "credential_check_incomplete", "warning", "credentials", "本次读取超时或已取消，请重试体检。")
			break
		}
		// 即使 label、文件名、ID 含密钥，也只输出清单中的位置。
		target := fmt.Sprintf("credentials[%d]", index+1)
		path := entry.Path
		var runtime *core.Credential
		if entry.Usable() || entry.RuntimeOnly || path == "" {
			if raw, runtimePath, ok := hostbridge.AuthJSONAndPath(ctx, callbackID, entry.AuthIndex); ok {
				runtime, _ = s.registry.ParseCredential(raw, entry.Name, nil)
				if path == "" {
					path = runtimePath
				}
			}
		}
		if path == "" && authDir != "" && !entry.RuntimeOnly && entry.Name != "" && filepath.Base(entry.Name) == entry.Name && entry.Name != "." && entry.Name != ".." {
			path = filepath.Join(authDir, entry.Name)
		}
		var disk *core.Credential
		switch {
		case path != "":
			dirs[filepath.Dir(path)] = true
			if raw := report.inspectCredentialFile(path, target); len(raw) != 0 {
				disk, _ = s.registry.ParseCredential(raw, entry.Name, nil)
				if disk == nil {
					report.add("credential", "credential_invalid", "error", target, "检查凭证格式并重新登录或导入。")
				}
			}
		case !entry.RuntimeOnly:
			report.add("credential", "credential_path_unknown", "warning", target, "检查宿主凭证清单中的文件路径。")
		case runtime == nil:
			report.add("credential", "credential_unreadable", "warning", target, "检查宿主是否能读取和解析运行期凭证。")
		}
		cred := runtime
		if cred == nil {
			cred = disk
		}
		if cred != nil {
			if entry.Usable() {
				active[cred.VendorIDValue()] = true
			}
			report.checkExpiry(target, cred.ExpiresAtValue(), now)
		}
	}
	for index, dir := range slices.Sorted(maps.Keys(dirs)) {
		report.inspectCredentialDir(dir, fmt.Sprintf("credential_dirs[%d]", index+1))
	}
	return active
}

func (r *doctorReport) inspectCredentialFile(path, target string) []byte {
	info, err := os.Stat(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		r.add("credential", "credential_missing", "error", target, "检查凭证文件是否已移动或删除，必要时重新导入。")
		return nil
	case err == nil && info.Mode().Perm()&0077 != 0:
		r.add("credential", "credential_permissions", "warning", target, "仅允许服务用户读取和写入凭证文件，例如权限 0600。")
	}
	raw, err := readDiagnosticFile(path, 4<<20)
	if err != nil {
		r.add("credential", "credential_unreadable", "error", target, "检查凭证文件类型、大小及服务用户的读取权限。")
	} else if len(raw) == 0 {
		r.add("credential", "credential_invalid", "error", target, "凭证文件为空，请重新登录或导入。")
	}
	return raw
}

func (r *doctorReport) inspectCredentialDir(dir, target string) {
	info, err := os.Stat(dir)
	switch {
	case errors.Is(err, os.ErrNotExist):
		r.add("credential", "credential_dir_missing", "warning", target, "检查宿主 oauth.auth-dir 与目录挂载。")
	case err != nil || !info.IsDir() || info.Mode().Perm()&0444 == 0 || info.Mode().Perm()&0111 == 0:
		r.add("credential", "credential_dir_unreadable", "error", target, "确认服务用户有目录读取和进入权限。")
	default:
		if f, err := os.Open(dir); err == nil {
			_, readErr := f.ReadDir(1)
			f.Close()
			if readErr != nil && readErr != io.EOF {
				r.add("credential", "credential_dir_unreadable", "error", target, "确认服务用户有目录读取和进入权限。")
			}
		} else {
			r.add("credential", "credential_dir_unreadable", "error", target, "确认服务用户有目录读取和进入权限。")
		}
		if info.Mode().Perm()&0077 != 0 {
			r.add("credential", "credential_dir_permissions", "warning", target, "仅允许服务用户访问凭证目录，例如权限 0700。")
		}
	}
}

func (r *doctorReport) checkExpiry(target string, unix int64, now time.Time) {
	if unix <= 0 {
		return
	}
	expiry := time.Unix(unix, 0)
	if !expiry.After(now) {
		r.add("token", "token_expired", "error", target, "Token 已过期，请重新登录或更新凭证。")
	} else if !expiry.After(now.Add(time.Duration(r.TokenExpiryDays) * 24 * time.Hour)) {
		r.add("token", "token_expiring", "warning", target, "Token 即将过期，请安排重新登录或更新凭证。")
	}
}
