package tasks

// 本文件定义任务引擎需要的最小配置面。
//
// 刻意不复用管理层的 PluginConfig：任务引擎必须与传输层解耦（仓库的分层
// 守卫禁止 tasks → admin）。这里只声明引擎真正读到的字段，由组合根把
// 全局配置投影进来——引擎因此可以在没有管理接口的宿主里单测。

import "freetier2api-plugin/internal/notify"

// Config 是任务引擎的运行期配置。
type Config struct {
	// EnabledRealms 是启用的域（cn / global）。
	EnabledRealms []string
	// AutoCheckin 报告是否每日自动签到。
	AutoCheckin bool
	// AutoCheckinAt 是自动签到时间（HH:MM）。
	AutoCheckinAt string
	// AutoTasks 报告是否每日自动跑任务闭环。
	AutoTasks bool
	// AutoRaccoonDailyGrant 报告是否启用小浣熊「每日积分」任务。
	AutoRaccoonDailyGrant bool
	// Notify 是签到日报与异常告警的通知配置（Webhook / SMTP）。
	Notify notify.Config
}
