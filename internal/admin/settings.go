package admin

import (
	"net/http"
	"strings"

	"freetier2api-plugin/cpasdk/pluginapi"
	"freetier2api-plugin/internal/core"
	"freetier2api-plugin/internal/notify"
	"freetier2api-plugin/internal/state"
	"freetier2api-plugin/internal/tasks"
)

type settingsUpdateRequest struct {
	AutoCheckin           *bool            `json:"auto_checkin"`
	AutoCheckinAt         string           `json:"auto_checkin_at"`
	AutoTasks             *bool            `json:"auto_tasks"`
	AutoRaccoonDailyGrant *bool            `json:"auto_raccoon_daily_grant"`
	TaskSchedules         map[string][]int `json:"task_schedules"`
	// TaskScheduleMinutes 是分钟级排程（当天分钟数 0-1439），优先于整点列表。
	TaskScheduleMinutes map[string][]int `json:"task_schedule_minutes"`

	// Deprecated: 兼容旧版页面/脚本的固定字段。
	CheckinHours   []int `json:"checkin_hours"`
	TravelHours    []int `json:"travel_hours"`
	ActivityHours  []int `json:"activity_hours"`
	KeepaliveHours []int `json:"keepalive_hours"`
	BlackcatHours  []int `json:"blackcat_hours"`

	// Notify 是控制台提交的通知配置。nil = 本次不修改通知设置；
	// Webhook URL 与 SMTP 密码提交掩码值表示沿用已保存的原值。
	Notify *notifySettingsRequest `json:"notify"`
}

type notifySettingsRequest struct {
	WebhookURL        string `json:"webhook_url"`
	WebhookType       string `json:"webhook_type"`
	TelegramChatID    string `json:"telegram_chat_id"`
	SMTPHost          string `json:"smtp_host"`
	SMTPPort          int    `json:"smtp_port"`
	SMTPUsername      string `json:"smtp_username"`
	SMTPPassword      string `json:"smtp_password"`
	SMTPPasswordClear bool   `json:"smtp_password_clear"`
	SMTPFrom          string `json:"smtp_from"`
	SMTPTo            string `json:"smtp_to"`
	SMTPTLS           string `json:"smtp_tls"`
	DailyReport       bool   `json:"daily_report"`
	Alerts            bool   `json:"alerts"`
	IncludeHistory    bool   `json:"include_history"`
	DedupMinutes      int    `json:"dedup_minutes"`
	TokenExpiryDays   int    `json:"token_expiry_days"`
}

func (s *Service) handleSettingsRequest(req pluginapi.ManagementRequest) pluginapi.ManagementResponse {
	body, errDecode := decodeRequest[settingsUpdateRequest](req.Body)
	if errDecode != nil {
		return BadJSONRequestResponse()
	}
	// 固定签到时刻在校验阶段就挡掉：它以前在 Mutate 内部静默忽略非法值，
	// 用户看到 200 以为存进去了，实际没生效。
	autoCheckinAt := strings.TrimSpace(body.AutoCheckinAt)
	if autoCheckinAt != "" {
		if _, _, errClock := ParseClock(autoCheckinAt); errClock != nil {
			return ErrorResponse(core.NewPluginError("auto_checkin_at_invalid",
				"固定签到时刻格式应为 HH:MM（24 小时制）", http.StatusBadRequest))
		}
	}
	var nextNotify *state.NotifySettings
	if body.Notify != nil {
		candidate, errNotify := s.validateNotifySettings(*body.Notify)
		if errNotify != nil {
			return ErrorResponse(core.NewPluginError("notify_settings_invalid", errNotify.Error(), http.StatusBadRequest))
		}
		nextNotify = candidate
	}
	changed := map[string]any{}
	s.deps.MutateState(func(current *state.State) {
		if body.AutoCheckin != nil {
			current.AutoCheckin = body.AutoCheckin
			changed["auto_checkin"] = *body.AutoCheckin
		}
		if autoCheckinAt != "" {
			current.AutoCheckinAt = autoCheckinAt
			changed["auto_checkin_at"] = autoCheckinAt
		}
		if body.AutoTasks != nil {
			current.AutoTasks = body.AutoTasks
			changed["auto_tasks"] = *body.AutoTasks
		}
		if body.AutoRaccoonDailyGrant != nil {
			current.AutoRaccoonDailyGrant = body.AutoRaccoonDailyGrant
			changed["auto_raccoon_daily_grant"] = *body.AutoRaccoonDailyGrant
		}
		if body.Notify != nil && nextNotify != nil {
			current.Notify = nextNotify
			changed["notify"] = true
		}
		if current.TaskSchedules == nil {
			current.TaskSchedules = map[string][]int{}
		}
		if current.TaskScheduleMinutes == nil {
			current.TaskScheduleMinutes = map[string][]int{}
		}
		for kind, hours := range body.TaskSchedules {
			kind = strings.TrimSpace(kind)
			if kind == "" {
				continue
			}
			if _, known := s.tasks.Catalog().SpecByKind(kind); !known {
				continue
			}
			current.TaskSchedules[kind] = tasks.NormalizeHours(hours)
			// 显式回到整点语义：不清掉分钟覆盖的话，用户「改成整点」不会生效
			// （分钟优先），表现为设置被吞掉。
			delete(current.TaskScheduleMinutes, kind)
			changed["task_schedules"] = current.TaskSchedules
		}
		for kind, minutes := range body.TaskScheduleMinutes {
			kind = strings.TrimSpace(kind)
			if kind == "" {
				continue
			}
			if _, known := s.tasks.Catalog().SpecByKind(kind); !known {
				continue
			}
			current.TaskScheduleMinutes[kind] = tasks.NormalizeMinutes(minutes)
			changed["task_schedule_minutes"] = current.TaskScheduleMinutes
		}
		for kind, hours := range map[string][]int{
			"checkin":   body.CheckinHours,
			"travel":    body.TravelHours,
			"activity":  body.ActivityHours,
			"keepalive": body.KeepaliveHours,
			"blackcat":  body.BlackcatHours,
		} {
			if hours != nil {
				current.TaskSchedules[kind] = tasks.NormalizeHours(hours)
				delete(current.TaskScheduleMinutes, kind)
				changed["task_schedules"] = current.TaskSchedules
			}
		}
	})
	if errReconfigure := s.deps.Reconfigure(); errReconfigure != nil {
		return ErrorResponse(errReconfigure)
	}
	s.tasks.Poke()
	return JSONResponse(http.StatusOK, map[string]any{
		"ok": true, "changed": changed, "settings": s.settingsView(),
	})
}

// settingsView 是 /status 的 settings 载荷：任务引擎的可读设置。
func (s *Service) settingsView() map[string]any {
	view := s.tasks.EffectiveSettings()
	view["notify"] = s.notifySettingsView()
	return view
}

// notifySettingsView 返回脱敏后的通知配置视图（回显给控制台）。
func (s *Service) notifySettingsView() map[string]any {
	effective := s.tasks.NotifyConfig()
	return map[string]any{
		"webhook_url":              notify.MaskURL(effective.WebhookURL),
		"webhook_configured":       effective.WebhookURL != "",
		"webhook_type":             effective.WebhookType,
		"telegram_chat_id":         effective.TelegramChatID,
		"smtp_host":                effective.SMTPHost,
		"smtp_port":                effective.SMTPPort,
		"smtp_username":            effective.SMTPUsername,
		"smtp_password":            notify.MaskPassword(effective.SMTPPassword),
		"smtp_password_configured": effective.SMTPPassword != "",
		"smtp_from":                effective.SMTPFrom,
		"smtp_to":                  effective.SMTPTo,
		"smtp_tls":                 effective.SMTPTLS,
		"daily_report":             effective.DailyReport,
		"alerts":                   effective.Alerts,
		"include_history":          effective.IncludeHistory,
		"dedup_minutes":            effective.DedupMinutes,
		"token_expiry_days":        effective.TokenExpiryDays,
	}
}

// validateNotifySettings 把控制台提交的通知设置与已保存值合并、校验，
// 掩码值不覆盖已保存的密码/URL 原文。
func (s *Service) validateNotifySettings(input notifySettingsRequest) (*state.NotifySettings, error) {
	previous := s.tasks.NotifyConfig()
	next := state.NotifySettings{
		WebhookURL:      strings.TrimSpace(input.WebhookURL),
		WebhookType:     strings.TrimSpace(input.WebhookType),
		TelegramChatID:  strings.TrimSpace(input.TelegramChatID),
		SMTPHost:        strings.TrimSpace(input.SMTPHost),
		SMTPPort:        input.SMTPPort,
		SMTPUsername:    strings.TrimSpace(input.SMTPUsername),
		SMTPPassword:    input.SMTPPassword,
		SMTPFrom:        strings.TrimSpace(input.SMTPFrom),
		SMTPTo:          strings.TrimSpace(input.SMTPTo),
		SMTPTLS:         strings.TrimSpace(input.SMTPTLS),
		DailyReport:     input.DailyReport,
		Alerts:          input.Alerts,
		IncludeHistory:  input.IncludeHistory,
		DedupMinutes:    input.DedupMinutes,
		TokenExpiryDays: input.TokenExpiryDays,
	}
	// 回显的掩码值不能当作新密码/新 URL 写回。
	if next.WebhookURL != "" && next.WebhookURL == notify.MaskURL(previous.WebhookURL) {
		next.WebhookURL = previous.WebhookURL
	}
	// SMTP 密码留空表示「保持不变」，避免页面每次保存都把已存密码清空；
	// 需要真正清空时必须显式传 smtp_password_clear。
	switch {
	case input.SMTPPasswordClear:
		next.SMTPPassword = ""
	case next.SMTPPassword == "":
		next.SMTPPassword = previous.SMTPPassword
	case next.SMTPPassword == notify.MaskPassword(previous.SMTPPassword):
		next.SMTPPassword = previous.SMTPPassword
	}
	probe := notify.Config{
		WebhookURL:      next.WebhookURL,
		WebhookType:     next.WebhookType,
		TelegramChatID:  next.TelegramChatID,
		SMTPHost:        next.SMTPHost,
		SMTPPort:        next.SMTPPort,
		SMTPUsername:    next.SMTPUsername,
		SMTPPassword:    next.SMTPPassword,
		SMTPFrom:        next.SMTPFrom,
		SMTPTo:          next.SMTPTo,
		SMTPTLS:         next.SMTPTLS,
		DailyReport:     next.DailyReport,
		Alerts:          next.Alerts,
		IncludeHistory:  next.IncludeHistory,
		DedupMinutes:    next.DedupMinutes,
		TokenExpiryDays: next.TokenExpiryDays,
	}
	if errValidate := probe.Validate(); errValidate != nil {
		return nil, errValidate
	}
	normalized := probe.Normalize()
	next.WebhookType = normalized.WebhookType
	next.SMTPPort = normalized.SMTPPort
	next.SMTPTLS = normalized.SMTPTLS
	next.DedupMinutes = normalized.DedupMinutes
	next.TokenExpiryDays = normalized.TokenExpiryDays
	return &next, nil
}
