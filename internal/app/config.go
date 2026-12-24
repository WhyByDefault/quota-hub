package app

// 本文件负责全局配置与落盘状态的 App 级入口。
//
// 配置解析/校验在 internal/admin，state.json 的读写/快照在
// internal/state；App 持有实例，不再使用包级全局。

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"freetier2api-plugin/internal/admin"
	"freetier2api-plugin/internal/catalog"
	"freetier2api-plugin/internal/core"
	"freetier2api-plugin/internal/logger"
	"freetier2api-plugin/internal/state"
	"freetier2api-plugin/internal/tasks"
)

type pluginConfig = admin.PluginConfig

type pluginState = state.State

func defaultPluginConfig() pluginConfig { return admin.DefaultPluginConfig() }

func defaultStateDir() string { return admin.DefaultStateDir() }

// Config 返回当前生效的配置副本。
func (a *App) Config() pluginConfig {
	if cfg := a.cfg.Load(); cfg != nil {
		return *cfg
	}
	return defaultPluginConfig()
}

func (a *App) storeConfig(cfg pluginConfig) { a.cfg.Store(&cfg) }

func (a *App) decodeConfig(raw []byte) (pluginConfig, error) {
	cfg, errDecode := admin.DecodePluginConfig(raw, defaultPluginConfig())
	if errDecode != nil {
		return cfg, errDecode
	}
	for _, spec := range cfg.FreePoolAliases {
		if _, target, explicit := strings.Cut(spec, "="); explicit {
			if vendor, _ := a.models.VendorForAliasScope(target); vendor == "" {
				return cfg, fmt.Errorf("free_pool_aliases requires a unique vendor instance")
			}
		}
	}
	cfg.DisabledModels = a.models.ExpandDisabledList(cfg.DisabledModels)
	return cfg, nil
}

// ApplyConfig 应用配置：初始化日志与状态目录、设置指纹盐、下发供应商配置。
func (a *App) ApplyConfig(cfg pluginConfig) error {
	if errDir := ensureStateDir(cfg); errDir != nil {
		return errDir
	}
	logger.SetLevel(cfg.LogLevel)
	if errLog := logger.InitFile(cfg.LogToFile, filepath.Join(cfg.StateDir, "logs")); errLog != nil {
		logger.Error("初始化日志文件输出失败：%T", errLog)
	}
	// 宿主日志镜像：面板的日志页只读宿主 main.log，不开这个开关
	// 插件日志在面板里完全不可见。路径留空时按状态目录自动探测。
	hostLogFile := strings.TrimSpace(cfg.HostLogFile)
	if hostLogFile == "" && cfg.LogToHost {
		hostLogFile = logger.ResolveHostLogFile(cfg.StateDir)
	}
	logger.InitHostSink(cfg.LogToHost, hostLogFile, logger.LevelFromName(cfg.HostLogLevel))
	current := a.Config()
	if freePoolConfigChanged(current, cfg) {
		resume := a.models.PauseFreePoolEvidence()
		defer resume()
		if len(current.FreePoolAliases) > 0 || len(cfg.FreePoolAliases) > 0 {
			logger.Info("纯免费池：目录或路由配置已变化，等待新的倍率观察")
		}
	}
	if filepath.Clean(current.StateDir) != filepath.Clean(cfg.StateDir) {
		a.store.Flush()
	}
	a.store.Configure(cfg.StateDir)
	// 模型快照落在同一个状态目录下：上游抖动时用它兜底，代替编译期写死的清单。
	catalog.Configure(cfg.StateDir)
	salt, errSalt := a.ensureMachineSalt(cfg)
	if errSalt != nil {
		return errSalt
	}
	a.machineSalt = salt
	if cfg.MembersEnabled {
		if err := a.members.Configure(cfg.StateDir); err != nil {
			logger.Error("成员状态加载失败，成员认证与管理暂不可用")
		}
	} else {
		a.members.ClearSessions()
	}
	a.storeConfig(cfg)
	a.models.Configure(admin.ModelSettings{
		EnabledRealms:    cfg.EnabledRealms,
		ExtraModels:      cfg.ExtraModels,
		DisabledModels:   cfg.DisabledModels,
		FreePoolAliases:  cfg.FreePoolAliases,
		ContextWindowFor: core.DefaultContextWindow,
	})
	a.models.RefreshFromState()
	a.configureVendors(cfg)
	return nil
}

// freePoolConfigChanged 判断一次配置变更是否可能改变目录或倍率证据。
//
// 只有这些变更才需要暂停纯免费证据：状态目录、启用域、纯免费别名，以及供应商
// 目录请求实际读取的覆盖键。通知开关、日志级别、自动任务、禁用模型等与目录
// 无关的改动不再清空证据（禁用项由路由快照直接过滤）。cline / autoclaw /
// zcode / minimaxcode 不上报倍率证据，它们的基址键因此不在清单里。
func freePoolConfigChanged(current, next pluginConfig) bool {
	if filepath.Clean(current.StateDir) != filepath.Clean(next.StateDir) ||
		!slices.Equal(current.EnabledRealms, next.EnabledRealms) ||
		!slices.Equal(current.FreePoolAliases, next.FreePoolAliases) {
		return true
	}
	for _, key := range []string{
		"machine_salt",
		"workbuddy_user_agent", "workbuddy_client_version", "workbuddy_cli_version", "workbuddy_client_name",
		"workbuddy_device_token", "workbuddy_device_token_file", "workbuddy_passthrough_ip",
		"raccoon_llm_base_url", "raccoon_auth_base_url", "raccoon_origin",
		"codearts_credit_enabled",
	} {
		if strings.TrimSpace(current.Raw[key]) != strings.TrimSpace(next.Raw[key]) {
			return true
		}
	}
	// Trae 按实例前缀读取 <实例ID>_ide_version / _ide_version_code：按后缀匹配，
	// 不写死实例名。
	for _, key := range catalogVersionKeys(current.Raw, next.Raw) {
		if strings.TrimSpace(current.Raw[key]) != strings.TrimSpace(next.Raw[key]) {
			return true
		}
	}
	return false
}

func catalogVersionKeys(raws ...map[string]string) []string {
	var keys []string
	for _, raw := range raws {
		for key := range raw {
			if !strings.HasSuffix(key, "_ide_version") && !strings.HasSuffix(key, "_ide_version_code") {
				continue
			}
			if !slices.Contains(keys, key) {
				keys = append(keys, key)
			}
		}
	}
	return keys
}

func ensureStateDir(cfg pluginConfig) error {
	dir := strings.TrimSpace(cfg.StateDir)
	if dir == "" {
		return fmt.Errorf("state_dir is empty")
	}
	if errMkdir := os.MkdirAll(dir, 0o700); errMkdir != nil {
		return fmt.Errorf("create state dir %s: %w", dir, errMkdir)
	}
	return nil
}

func saltFilePath(cfg pluginConfig) string {
	return filepath.Join(cfg.StateDir, admin.SaltFileName)
}

func (a *App) loadState(cfg pluginConfig) (*pluginState, error) {
	a.store.Configure(cfg.StateDir)
	catalog.Configure(cfg.StateDir)
	loaded, errLoad := a.store.Load()
	if errLoad != nil {
		return nil, errLoad
	}
	a.models.ReloadFromState(*loaded)
	return loaded, nil
}

// SnapshotState 返回状态副本。
func (a *App) SnapshotState() pluginState { return a.store.Snapshot() }

// MutateState 在锁内修改状态并立即落盘。
func (a *App) MutateState(mutate func(*pluginState)) { a.store.Mutate(mutate) }

func (a *App) ensureMachineSalt(cfg pluginConfig) (string, error) {
	if override := strings.TrimSpace(cfg.Raw["machine_salt"]); override != "" {
		return override, nil
	}
	path := saltFilePath(cfg)
	if raw, errRead := os.ReadFile(path); errRead == nil {
		if salt := strings.TrimSpace(string(raw)); salt != "" {
			return salt, nil
		}
	}
	buf := make([]byte, 24)
	if _, errRand := rand.Read(buf); errRand != nil {
		return "", fmt.Errorf("generate machine salt: %w", errRand)
	}
	salt := hex.EncodeToString(buf)
	if errWrite := os.WriteFile(path, []byte(salt+"\n"), 0o600); errWrite != nil {
		return "", fmt.Errorf("write machine salt: %w", errWrite)
	}
	logger.Info("已生成机器盐")
	return salt, nil
}

// taskConfig 把全局配置投影成任务引擎需要的最小形状。
//
// 投影而不是直接传 admin.PluginConfig，是为了让 internal/tasks 不必依赖
// 管理接口包（仓库分层守卫禁止 tasks → admin）。
func taskConfig(cfg admin.PluginConfig) tasks.Config {
	return tasks.Config{
		EnabledRealms:         cfg.EnabledRealms,
		AutoCheckin:           cfg.AutoCheckin,
		AutoCheckinAt:         cfg.AutoCheckinAt,
		AutoTasks:             cfg.AutoTasks,
		AutoRaccoonDailyGrant: cfg.AutoRaccoonDailyGrant,
		Notify:                cfg.NotifyConfig(),
	}
}
