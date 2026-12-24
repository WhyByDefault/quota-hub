// 本文件解析与校验插件的全局配置（宿主下发的 config.yaml 片段）。
//
// 放在 admin 包内：配置只有两个消费方——组合根读取它启动，以及管理接口
// 读取/回写运行期设置，二者都已经依赖 admin。
package admin

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"freetier2api-plugin/internal/core"
	"freetier2api-plugin/internal/notify"
)

// PluginConfig 是 plugins.configs.freetier 解析出的有效全局配置。
type PluginConfig struct {
	// EnabledRealms 是启用的域：逗号分隔的 cn / global 子集。
	EnabledRealms []string
	// ExtraModels 是额外注册的模型名（不含 realm 前缀）。
	ExtraModels []string
	// DisabledModels 是配置声明的禁用模型（原始写法，展开由模型层完成）。
	DisabledModels  []string
	FreePoolAliases []string
	// CostPriorityRouting 优先调度同名池中的低倍率渠道。
	CostPriorityRouting bool
	// ImageAwareRouting 只把图片请求交给确认支持图片的渠道。
	ImageAwareRouting bool
	// HealthMaxCooldownMinutes 限制插件对上游暂时性故障的退避时长。
	HealthMaxCooldownMinutes int
	ModelProbeTimeoutSeconds int
	ModelProbeConcurrency    int
	// MembersEnabled 由部署者显式开启托管成员凭证。
	MembersEnabled bool
	// StateDir 是插件状态目录（机器盐、模型缓存、任务记录、日志）。
	StateDir string
	// LogLevel 控制插件日志：debug / info / error。
	LogLevel string
	// LogToFile 为 true 时把日志写入 <StateDir>/logs。
	LogToFile bool
	// LogToHost 为 true 时把插件日志镜像进宿主日志文件（管理面板可见）。
	LogToHost bool
	// HostLogFile 是宿主日志文件路径，空表示按 StateDir 自动探测。
	HostLogFile string
	// HostLogLevel 是镜像到宿主日志的最低级别：debug / info / error。
	HostLogLevel string

	// AutoCheckin 开启每日自动签到。
	AutoCheckin bool
	// AutoCheckinAt 是自动签到时间（本地时区 HH:MM）。
	AutoCheckinAt string
	// AutoTasks 开启成长任务的每日自动闭环。
	AutoTasks bool
	// AutoRaccoonDailyGrant 开启小浣熊「每日积分」任务（网页端 setting_info）。
	AutoRaccoonDailyGrant bool

	// Notify* 是签到日报与异常告警的通知配置（Webhook / SMTP 邮件）。
	NotifyWebhookURL      string
	NotifyWebhookType     string
	NotifyTelegramChatID  string
	NotifySMTPHost        string
	NotifySMTPPort        int
	NotifySMTPUsername    string
	NotifySMTPPassword    string
	NotifySMTPFrom        string
	NotifySMTPTo          string
	NotifySMTPTLS         string
	NotifyDailyReport     bool
	NotifyAlerts          bool
	NotifyIncludeHistory  bool
	NotifyDedupMinutes    int
	NotifyTokenExpiryDays int

	// Raw 是配置的原始键值表（key → 原文），供供应商解析专属键。
	Raw map[string]string
}

const (
	// DefaultLogLevel 是默认日志级别。
	DefaultLogLevel = "info"
	// DefaultCheckinAt 是默认签到时间。
	DefaultCheckinAt = "10:00"
	// DefaultStateDirName 是默认状态目录名。
	DefaultStateDirName = ".freetier-plugin"
	// StateDirEnvOverride 是状态目录的环境变量覆盖项。
	StateDirEnvOverride = "FREETIER2API_PLUGIN_HOME"
	// StateFileName 是状态文件名。
	StateFileName = "state.json"
	// SaltFileName 是机器盐文件名。
	SaltFileName = "machine_salt"
	// DefaultRealmList 是默认启用的域。
	DefaultRealmList = "cn,global"

	// RealmCN / RealmGlobal 是受支持的域。
	RealmCN     = "cn"
	RealmGlobal = "global"
)

// listValuedConfigKeys 是「允许用 YAML 列表写法」的配置键。
var listValuedConfigKeys = map[string]bool{
	"enabled_realms":    true,
	"extra_models":      true,
	"disabled_models":   true,
	"free_pool_aliases": true,
}

// Default 返回内置默认配置（不含供应商默认值）。
func DefaultPluginConfig() PluginConfig {
	return PluginConfig{
		EnabledRealms:            SplitList(DefaultRealmList),
		StateDir:                 DefaultStateDir(),
		LogLevel:                 DefaultLogLevel,
		CostPriorityRouting:      true,
		ImageAwareRouting:        true,
		HealthMaxCooldownMinutes: 360,
		ModelProbeTimeoutSeconds: 15,
		ModelProbeConcurrency:    3,
		// 宿主日志镜像默认开启：面板日志页只读宿主 main.log，
		// 不开这个开关插件日志在面板里完全不可见。
		LogToHost:     true,
		HostLogLevel:  DefaultLogLevel,
		AutoCheckin:   true,
		AutoCheckinAt: DefaultCheckinAt,
		AutoTasks:     true,
		// 小浣熊每日积分默认开启（网页端 setting_info 触发发放，幂等）。
		AutoRaccoonDailyGrant: true,
		// 通知通道默认都未配置；开启开关，配好通道后即可直接生效。
		NotifyWebhookType:     notify.DefaultWebhookType,
		NotifySMTPPort:        notify.DefaultSMTPPort,
		NotifySMTPTLS:         notify.DefaultSMTPTLS,
		NotifyDailyReport:     true,
		NotifyAlerts:          true,
		NotifyDedupMinutes:    notify.DefaultDedupMinutes,
		NotifyTokenExpiryDays: notify.DefaultTokenExpiryDays,
	}
}

// DefaultStateDir 推断默认状态目录：环境变量 > 宿主凭证目录子路径 > 用户主目录 > 临时目录。
//
// 三级回退是为了让插件在只读 HOME（容器、CI）里也能起来。
func DefaultStateDir() string {
	if env := strings.TrimSpace(os.Getenv(StateDirEnvOverride)); env != "" {
		return env
	}
	if home, errHome := os.UserHomeDir(); errHome == nil && strings.TrimSpace(home) != "" {
		cpaDir := filepath.Join(home, ".cli-proxy-api")
		if info, errStat := os.Stat(cpaDir); errStat == nil && info.IsDir() {
			return filepath.Join(cpaDir, "freetier")
		}
		return filepath.Join(home, DefaultStateDirName)
	}
	return filepath.Join(os.TempDir(), DefaultStateDirName)
}

// Decode 解析宿主传入的配置 YAML，base 为起始默认值（供应商默认值由调用方补）。
//
// 支持 `key: value` 标量行、# 注释、单双引号字符串，以及列表字段的块/流式写法。
func DecodePluginConfig(raw []byte, base PluginConfig) (PluginConfig, error) {
	cfg := base
	if cfg.Raw == nil {
		cfg.Raw = map[string]string{}
	}
	if len(raw) == 0 {
		return cfg, nil
	}
	lines := normalizeListConfigLines(strings.Split(string(raw), "\n"))
	for lineNo, line := range lines {
		key, value, ok := splitConfigLine(line)
		if !ok {
			continue
		}
		if errLine := applyConfigLine(&cfg, key, value); errLine != nil {
			return cfg, fmt.Errorf("config line %d: %w", lineNo+1, errLine)
		}
	}
	if errValidate := ValidatePluginConfig(cfg); errValidate != nil {
		return cfg, errValidate
	}
	return cfg, nil
}

func applyConfigLine(cfg *PluginConfig, key, value string) error {
	if cfg.Raw == nil {
		cfg.Raw = map[string]string{}
	}
	cfg.Raw[key] = value
	switch key {
	case "enabled_realms":
		realms, errRealms := ParseRealms(value)
		if errRealms != nil {
			return errRealms
		}
		cfg.EnabledRealms = realms
	case "extra_models":
		cfg.ExtraModels = SplitList(stripInlineList(value))
	case "disabled_models":
		cfg.DisabledModels = SplitList(stripInlineList(value))
	case "free_pool_aliases":
		cfg.FreePoolAliases = SplitList(stripInlineList(value))
		for i, item := range cfg.FreePoolAliases {
			item = strings.Trim(item, `"'`)
			alias, target, explicit := strings.Cut(item, "=")
			if alias == "" || strings.ContainsAny(alias, `"':=/()`) {
				return fmt.Errorf("invalid free_pool_aliases name")
			}
			vendor, model, scoped := strings.Cut(target, ":")
			if explicit && (!scoped || vendor == "" || model == "" || strings.ContainsAny(target, `"'=`)) {
				return fmt.Errorf("free_pool_aliases targets must use vendor:model")
			}
			cfg.FreePoolAliases[i] = item
		}
	case "cost_priority_routing":
		cfg.CostPriorityRouting = ParseBool(value, cfg.CostPriorityRouting)
	case "image_aware_routing":
		cfg.ImageAwareRouting = ParseBool(value, cfg.ImageAwareRouting)
	case "health_max_cooldown_minutes":
		minutes, err := strconv.Atoi(strings.TrimSpace(value))
		if err != nil || minutes < 1 || minutes > 10080 {
			return fmt.Errorf("health_max_cooldown_minutes must be between 1 and 10080")
		}
		cfg.HealthMaxCooldownMinutes = minutes
	case "model_probe_timeout_seconds":
		seconds, err := strconv.Atoi(strings.TrimSpace(value))
		if err != nil || seconds < 1 || seconds > 60 {
			return fmt.Errorf("model_probe_timeout_seconds must be between 1 and 60")
		}
		cfg.ModelProbeTimeoutSeconds = seconds
	case "model_probe_concurrency":
		concurrency, err := strconv.Atoi(strings.TrimSpace(value))
		if err != nil || concurrency < 1 || concurrency > 8 {
			return fmt.Errorf("model_probe_concurrency must be between 1 and 8")
		}
		cfg.ModelProbeConcurrency = concurrency
	case "members_enabled":
		cfg.MembersEnabled = ParseBool(value, cfg.MembersEnabled)
	case "state_dir":
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			cfg.StateDir = trimmed
		}
	case "log_level":
		if trimmed := strings.ToLower(strings.TrimSpace(value)); trimmed != "" {
			cfg.LogLevel = trimmed
		}
	case "log_to_file":
		cfg.LogToFile = ParseBool(value, cfg.LogToFile)
	case "log_to_host":
		cfg.LogToHost = ParseBool(value, cfg.LogToHost)
	case "host_log_file":
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			cfg.HostLogFile = trimmed
		}
	case "host_log_level":
		if trimmed := strings.ToLower(strings.TrimSpace(value)); trimmed != "" {
			cfg.HostLogLevel = trimmed
		}
	case "auto_checkin":
		cfg.AutoCheckin = ParseBool(value, cfg.AutoCheckin)
	case "auto_checkin_at":
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			cfg.AutoCheckinAt = trimmed
		}
	case "auto_tasks":
		cfg.AutoTasks = ParseBool(value, cfg.AutoTasks)
	case "auto_raccoon_daily_grant":
		cfg.AutoRaccoonDailyGrant = ParseBool(value, cfg.AutoRaccoonDailyGrant)
	case "notify_webhook_url":
		cfg.NotifyWebhookURL = strings.TrimSpace(value)
	case "notify_webhook_type":
		if trimmed := strings.ToLower(strings.TrimSpace(value)); trimmed != "" {
			cfg.NotifyWebhookType = trimmed
		}
	case "notify_telegram_chat_id":
		cfg.NotifyTelegramChatID = strings.TrimSpace(value)
	case "notify_smtp_host":
		cfg.NotifySMTPHost = strings.TrimSpace(value)
	case "notify_smtp_port":
		port, errPort := parseOptionalInt(value)
		if errPort != nil {
			return fmt.Errorf("notify_smtp_port: %w", errPort)
		}
		if port > 0 {
			cfg.NotifySMTPPort = port
		}
	case "notify_smtp_username":
		cfg.NotifySMTPUsername = strings.TrimSpace(value)
	case "notify_smtp_password":
		cfg.NotifySMTPPassword = value
	case "notify_smtp_from":
		cfg.NotifySMTPFrom = strings.TrimSpace(value)
	case "notify_smtp_to":
		cfg.NotifySMTPTo = strings.TrimSpace(value)
	case "notify_smtp_tls":
		if trimmed := strings.ToLower(strings.TrimSpace(value)); trimmed != "" {
			cfg.NotifySMTPTLS = trimmed
		}
	case "notify_daily_report":
		cfg.NotifyDailyReport = ParseBool(value, cfg.NotifyDailyReport)
	case "notify_alerts":
		cfg.NotifyAlerts = ParseBool(value, cfg.NotifyAlerts)
	case "notify_include_history":
		cfg.NotifyIncludeHistory = ParseBool(value, cfg.NotifyIncludeHistory)
	case "notify_dedup_minutes":
		minutes, errMinutes := parseOptionalInt(value)
		if errMinutes != nil {
			return fmt.Errorf("notify_dedup_minutes: %w", errMinutes)
		}
		if minutes > 0 {
			cfg.NotifyDedupMinutes = minutes
		}
	case "notify_token_expiry_days":
		days, errDays := parseOptionalInt(value)
		if errDays != nil {
			return fmt.Errorf("notify_token_expiry_days: %w", errDays)
		}
		if days > 0 {
			cfg.NotifyTokenExpiryDays = days
		}
	}
	return nil
}

// parseOptionalInt 解析正整数配置（空值返回 0 表示未设置）。
func parseOptionalInt(raw string) (int, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return 0, nil
	}
	value, errParse := strconv.Atoi(trimmed)
	if errParse != nil {
		return 0, fmt.Errorf("%q is not an integer", trimmed)
	}
	if value < 0 {
		return 0, fmt.Errorf("%d must be non-negative", value)
	}
	return value, nil
}

// NotifyConfig 把通知配置投影成 notify.Config。
func (cfg PluginConfig) NotifyConfig() notify.Config {
	return notify.Config{
		WebhookURL:      cfg.NotifyWebhookURL,
		WebhookType:     cfg.NotifyWebhookType,
		TelegramChatID:  cfg.NotifyTelegramChatID,
		SMTPHost:        cfg.NotifySMTPHost,
		SMTPPort:        cfg.NotifySMTPPort,
		SMTPUsername:    cfg.NotifySMTPUsername,
		SMTPPassword:    cfg.NotifySMTPPassword,
		SMTPFrom:        cfg.NotifySMTPFrom,
		SMTPTo:          cfg.NotifySMTPTo,
		SMTPTLS:         cfg.NotifySMTPTLS,
		DailyReport:     cfg.NotifyDailyReport,
		Alerts:          cfg.NotifyAlerts,
		IncludeHistory:  cfg.NotifyIncludeHistory,
		DedupMinutes:    cfg.NotifyDedupMinutes,
		TokenExpiryDays: cfg.NotifyTokenExpiryDays,
	}
}

// Validate 校验配置。错误信息直接指向有问题的键，便于运维定位。
func ValidatePluginConfig(cfg PluginConfig) error {
	if len(cfg.EnabledRealms) == 0 {
		return fmt.Errorf("enabled_realms is empty (want a subset of cn,global)")
	}
	if _, _, errClock := ParseClock(cfg.AutoCheckinAt); errClock != nil {
		return fmt.Errorf("auto_checkin_at: %w", errClock)
	}
	switch cfg.LogLevel {
	case "debug", "info", "error":
	default:
		return fmt.Errorf("log_level %q is not supported (want debug, info or error)", cfg.LogLevel)
	}
	switch cfg.HostLogLevel {
	case "debug", "info", "error":
	default:
		return fmt.Errorf("host_log_level %q is not supported (want debug, info or error)", cfg.HostLogLevel)
	}
	if strings.TrimSpace(cfg.StateDir) == "" {
		return fmt.Errorf("state_dir is empty")
	}
	if errNotify := cfg.NotifyConfig().Validate(); errNotify != nil {
		return errNotify
	}
	return nil
}

// ParseRealms 解析 realm 列表并去重。
func ParseRealms(raw string) ([]string, error) {
	items := SplitList(stripInlineList(raw))
	out := make([]string, 0, len(items))
	seen := make(map[string]bool, len(items))
	for _, item := range items {
		realm := strings.ToLower(strings.TrimSpace(item))
		switch realm {
		case RealmCN, RealmGlobal:
		default:
			return nil, fmt.Errorf("enabled_realms contains unsupported realm %q (want cn or global)", item)
		}
		if seen[realm] {
			continue
		}
		seen[realm] = true
		out = append(out, realm)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("enabled_realms is empty (want a subset of cn,global)")
	}
	return out, nil
}

// ParseBool 解析布尔值，无法解析时保留 fallback。
func ParseBool(raw string, fallback bool) bool {
	value, ok := parseStrictBool(raw)
	if !ok {
		return fallback
	}
	return value
}

// parseStrictBool 解析布尔值，无法解析时返回 ok=false（配置校验用）。
func parseStrictBool(raw string) (value bool, ok bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "true", "yes", "on", "1":
		return true, true
	case "false", "no", "off", "0":
		return false, true
	}
	return false, false
}

// ParseClock 解析 HH:MM 格式的本地时间并转成可读错误。
//
// 判定本身在 core.ParseClock：后台排程解析同一个字段，两边各写一套曾导致
// 「校验通过的设置排程不认」。
func ParseClock(raw string) (hour, minute int, err error) {
	hour, minute, ok := core.ParseClock(raw)
	if !ok {
		return 0, 0, fmt.Errorf("%q is not a HH:MM time (want 00:00-23:59)", raw)
	}
	return hour, minute, nil
}

// SplitList 按逗号或空白切分列表项。
func SplitList(raw string) []string {
	fields := strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || r == ' ' || r == '\t' || r == '\n' || r == ';'
	})
	out := make([]string, 0, len(fields))
	for _, field := range fields {
		if trimmed := strings.TrimSpace(field); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

// splitConfigLine 拆出 `key: value`；跳过空行、注释、列表项与非标量行。
func splitConfigLine(line string) (key, value string, ok bool) {
	trimmed := strings.TrimRight(line, "\r")
	trimmed = strings.TrimLeft(trimmed, " \t")
	if trimmed == "" || strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, "-") {
		return "", "", false
	}
	idx := strings.Index(trimmed, ":")
	if idx < 0 {
		return "", "", false
	}
	key = strings.TrimSpace(trimmed[:idx])
	value = strings.TrimSpace(trimmed[idx+1:])
	// 去掉行尾注释：只在值不是引号串时才处理，避免吃掉引号里的 ` #`。
	if !strings.HasPrefix(value, "\"") && !strings.HasPrefix(value, "'") {
		if hash := strings.Index(value, " #"); hash >= 0 {
			value = strings.TrimSpace(value[:hash])
		}
	}
	value = strings.Trim(value, `"'`)
	if key == "" {
		return "", "", false
	}
	return key, value, true
}

// normalizeListConfigLines 把列表字段的块写法归一化成单行标量。
func normalizeListConfigLines(lines []string) []string {
	out := make([]string, 0, len(lines))
	index := -1
	key := ""
	var items []string
	flush := func() {
		if index >= 0 && len(items) > 0 {
			out[index] = key + ": " + strings.Join(items, ",")
		}
		index, key, items = -1, "", nil
	}
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "-") {
			item := strings.TrimSpace(strings.TrimPrefix(trimmed, "-"))
			if index >= 0 && listValuedConfigKeys[key] && item != "" {
				items = append(items, strings.Trim(item, `"'`))
				continue
			}
		}
		lineKey, _, ok := splitConfigLine(line)
		if !ok {
			out = append(out, line)
			continue
		}
		flush()
		index, key = len(out), lineKey
		out = append(out, line)
	}
	flush()
	return out
}

// stripInlineList 去掉流式列表写法 `[a, b]` 的方括号。
func stripInlineList(value string) string {
	trimmed := strings.TrimSpace(value)
	if strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]") {
		return strings.TrimSpace(trimmed[1 : len(trimmed)-1])
	}
	return trimmed
}
