package tasks

// 本文件把签到日报与异常告警接到任务引擎上：
//   - 配置来自 tasks.Config.Notify（config.yaml）或 state.Notify（控制台覆盖）；
//   - 未配置任何通道时全部短路，不产生外发请求、不额外查询额度；
//   - 发送在后台执行，失败只记日志（重试与降级由 notify.Dispatcher 负责），
//     绝不影响签到/任务主流程；
//   - 告警按通知去重窗口合并，状态记在 state.NotifySent。

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"freetier2api-plugin/internal/auth"
	"freetier2api-plugin/internal/core"
	"freetier2api-plugin/internal/logger"
	"freetier2api-plugin/internal/notify"
	"freetier2api-plugin/internal/state"
)

// notificationTimeout 是单条通知外发（组装 + 发送）的兜底超时。
const notificationTimeout = 30 * time.Second

// statusLabel 把内部状态映射成中文展示标签。
func checkinOutcomeLabel(status string) string {
	switch status {
	case checkinStatusSuccess:
		return "成功"
	case checkinStatusAlready:
		return "已签到"
	case checkinStatusError:
		return "失败"
	default:
		return status
	}
}

// effectiveNotifyConfig 合并 config.yaml 与 state.json 的通知配置。
//
// state.Notify 非 nil 时整组覆盖 YAML（包括空字符串 = 未配置），这样用户在
// 控制台清空 Webhook 就能真正停用，而不会悄悄回落到配置文件里的旧地址。
func (s *Service) effectiveNotifyConfig() notify.Config {
	base := s.deps.Config().Notify
	if snapshot := s.deps.State(); snapshot.Notify != nil {
		settings := snapshot.Notify
		base = notify.Config{
			WebhookURL:      settings.WebhookURL,
			WebhookType:     settings.WebhookType,
			TelegramChatID:  settings.TelegramChatID,
			SMTPHost:        settings.SMTPHost,
			SMTPPort:        settings.SMTPPort,
			SMTPUsername:    settings.SMTPUsername,
			SMTPPassword:    settings.SMTPPassword,
			SMTPFrom:        settings.SMTPFrom,
			SMTPTo:          settings.SMTPTo,
			SMTPTLS:         settings.SMTPTLS,
			DailyReport:     settings.DailyReport,
			Alerts:          settings.Alerts,
			IncludeHistory:  settings.IncludeHistory,
			DedupMinutes:    settings.DedupMinutes,
			TokenExpiryDays: settings.TokenExpiryDays,
		}
	}
	return base.Normalize()
}

// NotifyConfig 返回生效的通知配置（供管理端读取/合并时保持同一份逻辑）。
func (s *Service) NotifyConfig() notify.Config { return s.effectiveNotifyConfig() }

// NotifyHealthTransition 投递已由健康状态机去重的事件。全部通道最终失败时，
// 状态变化仍然成立，同一次故障不会因后续流量再次触发发送。
func (s *Service) NotifyHealthTransition(title, id, reason string) {
	s.NotifyTransition(title, id+"\n"+reason)
}

// NotifyTransition 后台投递调用方已去重的状态事件。
func (s *Service) NotifyTransition(title, body string) {
	cfg := s.effectiveNotifyConfig()
	if !cfg.Alerts || !cfg.Configured() {
		return
	}
	s.dispatchNotify(cfg, notify.Message{
		Kind: notify.KindAlert, Title: title, Body: notify.Scrub(body, cfg.Secrets()...),
	}, nil)
}

// notifyAllowedAt 判断去重键的最近发送时刻在窗口内是否仍阻止发送。
//
// window <= 0 表示「同一键只发一次」（靠键本身带日期/状态区分）。
func notifyAllowedAt(raw string, now time.Time, window time.Duration) bool {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return true
	}
	last, errParse := time.Parse(time.RFC3339, raw)
	if errParse != nil {
		return true
	}
	if window <= 0 {
		return false
	}
	return !now.Before(last.Add(window))
}

// claimNotify 原子占用去重键：在状态锁内检查窗口并写入发送时刻，
// 并发调用只有一个能成功，返回写入的时间戳（空串表示未占用）。
// 发送失败时由调用方 releaseNotify 回滚，让同一窗口内仍可重发。
func (s *Service) claimNotify(key string, window time.Duration) string {
	now := s.deps.Now()
	stamp := now.Format(time.RFC3339)
	cutoff := now.Add(-14 * 24 * time.Hour)
	claimed := ""
	s.deps.MutateState(func(current *state.State) {
		if current.NotifySent == nil {
			current.NotifySent = map[string]string{}
		}
		for existing, raw := range current.NotifySent {
			parsed, errParse := time.Parse(time.RFC3339, raw)
			if errParse == nil && parsed.Before(cutoff) {
				delete(current.NotifySent, existing)
			}
		}
		if !notifyAllowedAt(current.NotifySent[key], now, window) {
			return
		}
		current.NotifySent[key] = stamp
		claimed = stamp
	})
	return claimed
}

// releaseNotify 删除去重键，供发送失败后回滚占用。
//
// 只删除本次占用写入的时刻：若失败期间别的调用已成功占用同一键（例如
// 再次触发并已写入更新的时间戳），不能误删它。
func (s *Service) releaseNotify(key string, stamp string) {
	s.deps.MutateState(func(current *state.State) {
		if current.NotifySent[key] == stamp {
			delete(current.NotifySent, key)
		}
	})
}

// dispatchNotify 异步投递一条通知。失败由 Dispatcher 记录日志并重试/降级，
// 调用方不等待也不失败；onFailure 在全部通道最终失败后回调（用于回滚去重标记）。
func (s *Service) dispatchNotify(cfg notify.Config, msg notify.Message, onFailure func()) {
	dispatcher := notify.NewDispatcher(cfg)
	if dispatcher == nil {
		if onFailure != nil {
			onFailure()
		}
		return
	}
	if msg.Timestamp.IsZero() {
		msg.Timestamp = s.deps.Now()
	}
	secrets := cfg.Secrets()
	s.trackJob(func(ctx context.Context) {
		jobCtx, cancel := context.WithTimeout(ctx, notificationTimeout)
		defer cancel()
		if errSend := dispatcher.Send(jobCtx, msg); errSend != nil {
			logger.Error("通知：发送失败：%s", notify.Truncate(notify.Scrub(errSend.Error(), secrets...), 300))
			if onFailure != nil {
				onFailure()
			}
		}
	})
}

// sendAlert 在告警开关打开且未命中窗口去重时投递一条异常告警。
func (s *Service) sendAlert(key, title, body string) {
	cfg := s.effectiveNotifyConfig()
	if !cfg.Configured() || !cfg.Alerts {
		return
	}
	s.sendAlertWindowed(cfg, key, title, body, cfg.DedupWindow())
}

// sendAlertWindowed 是带显式去重窗口的告警投递。
// window <= 0 表示同一键只提醒一次（例如 Token 过期告警按天换键）。
func (s *Service) sendAlertWindowed(cfg notify.Config, key, title, body string, window time.Duration) {
	stamp := s.claimNotify(key, window)
	if stamp == "" {
		return
	}
	secrets := cfg.Secrets()
	text := notify.Scrub(strings.TrimSpace(title+"\n"+body), secrets...)
	s.dispatchNotify(cfg, notify.Message{
		Kind:      notify.KindAlert,
		Title:     notify.Scrub(title, secrets...),
		Body:      strings.TrimSpace(body),
		Text:      notify.Truncate(text, 3900),
		Timestamp: s.deps.Now(),
	}, func() { s.releaseNotify(key, stamp) })
}

// alertCheckinFailure 在签到失败时告警（同一账号在去重窗口内只报一次）。
func (s *Service) alertCheckinFailure(vendor core.Vendor, credential *core.Credential, reason string) {
	if vendor == nil || credential == nil {
		return
	}
	uid := credential.FileIDValue()
	label := core.FirstNonEmpty(credential.LabelValue(), uid)
	key := fmt.Sprintf("checkin_failure:%s:%s", vendor.ID(), uid)
	title := fmt.Sprintf("[quota-hub 告警] 签到失败 - %s", label)
	body := fmt.Sprintf("时间：%s\n供应商：%s\n账号：%s\n原因：%s",
		s.deps.Now().Format("2006-01-02 15:04:05"), vendor.ID(), label, notify.Truncate(strings.TrimSpace(reason), 300))
	s.sendAlert(key, title, body)
}

// isNoCheckinActivity 识别「无可用签到活动」类结果。
//
// 各供应商文案略有差异（无签到活动 / 暂无签到活动 / 未找到每日签到活动 /
// 签到活动未开启 / 活动已结束），统一按关键字识别。
func isNoCheckinActivity(message string) bool {
	text := strings.TrimSpace(message)
	if text == "" || !strings.Contains(text, "签到活动") {
		if strings.Contains(text, "无签到活动") {
			return true
		}
		return false
	}
	for _, marker := range []string{"无签到活动", "暂无", "未找到", "未开启", "已结束", "已下线", "未开放", "不支持"} {
		if strings.Contains(text, marker) {
			return true
		}
	}
	return false
}

// alertNoCheckinActivity 在「无可用签到活动」时告警。
func (s *Service) alertNoCheckinActivity(vendor core.Vendor, credential *core.Credential, message string) {
	if vendor == nil || credential == nil {
		return
	}
	uid := credential.FileIDValue()
	label := core.FirstNonEmpty(credential.LabelValue(), uid)
	key := fmt.Sprintf("no_checkin_activity:%s:%s", vendor.ID(), uid)
	title := fmt.Sprintf("[quota-hub 告警] 无可用签到活动 - %s", label)
	body := fmt.Sprintf("时间：%s\n供应商：%s\n账号：%s\n说明：%s",
		s.deps.Now().Format("2006-01-02 15:04:05"), vendor.ID(), label, notify.Truncate(strings.TrimSpace(message), 300))
	s.sendAlert(key, title, body)
}

// alertRateLimited 在账号进入 429 冷却时告警。
func (s *Service) alertRateLimited(uid, detail string, until time.Time) {
	key := fmt.Sprintf("rate_limited:%s", uid)
	title := fmt.Sprintf("[quota-hub 告警] 429 冷却 - %s", uid)
	body := fmt.Sprintf("时间：%s\n账号：%s\n冷却至：%s\n原因：%s",
		s.deps.Now().Format("2006-01-02 15:04:05"), uid, until.Format("2006-01-02 15:04:05"),
		notify.Truncate(strings.TrimSpace(detail), 300))
	s.sendAlert(key, title, body)
}

// checkTokenExpiry 在 Token 即将过期（或已过期）时告警。
//
// 只在凭证自带过期时刻（ExpiresAt > 0）时判定；未知过期时刻的账号跳过。
func (s *Service) checkTokenExpiry(account *accountContext) {
	if account == nil || account.credential == nil || account.vendor == nil {
		return
	}
	cfg := s.effectiveNotifyConfig()
	if !cfg.Configured() || !cfg.Alerts {
		return
	}
	expiresAt := account.credential.ExpiresAtValue()
	if expiresAt <= 0 {
		return
	}
	now := s.deps.Now()
	expiry := time.Unix(expiresAt, 0).In(checkinZone)
	if expiry.After(now.Add(cfg.TokenExpiryWindow())) {
		return
	}
	uid := account.credential.FileIDValue()
	label := account.label()
	// 预警窗口内每天最多提醒一次：键里带当天日期且窗口为 0
	// （否则用户把 dedup_minutes 调小后同一天仍会在窗口过后重复提醒）。
	key := fmt.Sprintf("token_expiry:%s:%s:%s", account.vendor.ID(), uid, s.todayString())
	title := fmt.Sprintf("[quota-hub 告警] Token 即将过期 - %s", label)
	stateText := "即将过期"
	if !expiry.After(now) {
		stateText = "已过期"
	}
	body := fmt.Sprintf("时间：%s\n供应商：%s\n账号：%s\n过期时间：%s（%s）",
		now.Format("2006-01-02 15:04:05"), account.vendor.ID(), label,
		expiry.Format("2006-01-02 15:04:05"), stateText)
	s.sendAlertWindowed(cfg, key, title, body, 0)
}

// checkinOutcome 是一次批量签到里单个账号的结果摘要。
type checkinOutcome struct {
	Label   string
	Vendor  string
	UID     string
	Status  string
	Message string
	Credit  int64
	Energy  int64
	// NotRecorded 报告本次没领到（窗口未开启 / 领取被拒 / 无活动）。
	NotRecorded bool
	// account 保留原始上下文，供日报异步查询剩余额度。
	account *accountContext
}

// sendDailyReport 组装并发送签到日报。
func (s *Service) sendDailyReport(ctx context.Context, outcomes []checkinOutcome) {
	cfg := s.effectiveNotifyConfig()
	if !cfg.Configured() || !cfg.DailyReport || len(outcomes) == 0 {
		return
	}
	today := s.todayString()
	key := "daily_report:" + today
	dispatcher := notify.NewDispatcher(cfg)
	if dispatcher == nil {
		return
	}
	// 日报内容需要在后台查询各账号剩余额度（可能较慢），先原子占用去重键，
	// 避免多个排程点并发重复推送同一份日报；发送全部失败时回滚，当天仍可重发。
	stamp := s.claimNotify(key, 0)
	if stamp == "" {
		return
	}

	success, already, failed, notRecorded := 0, 0, 0, 0
	for _, item := range outcomes {
		switch {
		case item.NotRecorded:
			notRecorded++
		case item.Status == checkinStatusSuccess:
			success++
		case item.Status == checkinStatusAlready:
			already++
		default:
			failed++
		}
	}

	snapshot := s.deps.State()
	var history map[string][]state.CheckinHistoryEntry
	if cfg.IncludeHistory {
		history = snapshot.CheckinHistory
	}

	secrets := cfg.Secrets()
	s.trackJob(func(jobCtx context.Context) {
		runCtx, cancel := context.WithTimeout(jobCtx, notificationTimeout)
		defer cancel()

		var body strings.Builder
		fmt.Fprintf(&body, "日期：%s\n", today)
		fmt.Fprintf(&body, "成功 %d · 已签到 %d · 失败 %d · 未完成 %d\n",
			success+already, already, failed, notRecorded)
		if failed > 0 || notRecorded > 0 {
			body.WriteString("\n异常 / 未完成：\n")
			for _, item := range outcomes {
				if item.Status == checkinStatusSuccess || item.Status == checkinStatusAlready {
					continue
				}
				reason := strings.TrimSpace(item.Message)
				if reason == "" {
					reason = checkinOutcomeLabel(item.Status)
				}
				fmt.Fprintf(&body, "- %s（%s）：%s\n", item.Label, item.Vendor, notify.Truncate(reason, 200))
			}
		}
		body.WriteString("\n账号明细：\n")
		for _, item := range outcomes {
			line := fmt.Sprintf("- %s（%s）：%s", item.Label, item.Vendor, checkinOutcomeLabel(item.Status))
			if item.Credit > 0 {
				line += fmt.Sprintf(" +%d 积分", item.Credit)
			}
			if item.Energy > 0 {
				line += fmt.Sprintf(" +%d 能量", item.Energy)
			}
			if brief := s.quotaBrief(runCtx, item.account); brief != "" {
				line += " · 剩余额度：" + brief
			}
			if cfg.IncludeHistory {
				if entries := history[state.CheckinHistoryKey(item.Vendor, item.UID)]; len(entries) > 0 {
					line += " · 今日记录 " + summarizeCheckinHistory(entries)
				}
			}
			body.WriteString(line + "\n")
		}
		text := notify.Scrub(strings.TrimSpace(body.String()), secrets...)
		msg := notify.Message{
			Kind:      notify.KindDailyReport,
			Title:     fmt.Sprintf("quota-hub 签到日报 %s", today),
			Body:      text,
			Text:      notify.Truncate("quota-hub 签到日报 "+today+"\n"+text, 3900),
			Timestamp: s.deps.Now(),
		}
		if errSend := dispatcher.Send(runCtx, msg); errSend != nil {
			logger.Error("通知：日报发送失败：%s", notify.Truncate(notify.Scrub(errSend.Error(), secrets...), 300))
			s.releaseNotify(key, stamp)
		}
	})
}

// summarizeCheckinHistory 把某账号当天的历史压缩成一行摘要。
func summarizeCheckinHistory(entries []state.CheckinHistoryEntry) string {
	counts := map[string]int{}
	for _, entry := range entries {
		counts[entry.Status]++
	}
	return fmt.Sprintf("%d 次（成功 %d / 已签 %d / 失败 %d）",
		len(entries), counts[checkinStatusSuccess], counts[checkinStatusAlready], counts[checkinStatusError])
}

// quotaBrief 尽力查询并格式化账号剩余额度；不支持或失败时返回空串。
func (s *Service) quotaBrief(ctx context.Context, account *accountContext) string {
	if account == nil || account.vendor == nil || account.credential == nil || ctx.Err() != nil {
		return ""
	}
	provider, okProvider := core.As[core.QuotaProvider](account.vendor)
	if !okProvider {
		return ""
	}
	queryCtx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	observe := s.accountObservation(account)
	response, errQuery := provider.Quota(queryCtx, account.credential)
	if observe != nil {
		observe(response, errQuery)
	}
	if errQuery != nil || response == nil {
		return ""
	}
	totals, sample := auth.ObserveQuota(response, s.deps.Now())
	if !sample.ObservedAt.IsZero() && account.credential.FileIDValue() != "" {
		s.deps.MutateState(func(current *state.State) {
			current.RecordQuota(account.vendor.ID(), account.credential.FileIDValue(), sample)
		})
	}
	summary := strings.TrimSpace(auth.Summary(response))
	if summary != "" {
		return summary
	}
	switch {
	case totals.Unlimited:
		return "无限"
	case totals.HasTotal:
		return fmt.Sprintf("剩余 %d / 总额 %d", totals.Remaining, totals.Total)
	default:
		return fmt.Sprintf("剩余 %d", totals.Remaining)
	}
}

// checkinOutcomesSorted 按账号标签排序，让日报输出稳定可读。
func sortOutcomes(outcomes []checkinOutcome) {
	sort.SliceStable(outcomes, func(i, j int) bool {
		if outcomes[i].Vendor != outcomes[j].Vendor {
			return outcomes[i].Vendor < outcomes[j].Vendor
		}
		return outcomes[i].Label < outcomes[j].Label
	})
}
