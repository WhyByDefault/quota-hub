package notify

import (
	"context"
	"fmt"
	"strings"
	"time"

	"freetier2api-plugin/internal/logger"
)

// Channel 是一个具体的通知发送通道。
type Channel interface {
	Send(ctx context.Context, msg Message) error
}

// Dispatcher 把消息投递到已配置的通道（Webhook / SMTP）。
//
// 失败隔离：任一通道失败只记日志并继续尝试其它通道（降级）；每个通道在
// 失败时重试一次。全部失败才返回错误，由调用方决定记日志并忽略。
type Dispatcher struct {
	webhook    Channel
	smtp       Channel
	attempts   int
	retryDelay time.Duration
	// secrets 是配置里的敏感原文，用于给底层错误信息兜底脱敏后再写日志。
	secrets []string
}

// NewDispatcher 按配置构造分发器；未配置任何通道时返回 nil。
func NewDispatcher(cfg Config) *Dispatcher {
	normalized := cfg.Normalize()
	if !normalized.Configured() {
		return nil
	}
	dispatcher := &Dispatcher{attempts: 2, retryDelay: 150 * time.Millisecond, secrets: normalized.Secrets()}
	if sender := NewWebhookSender(normalized); sender != nil {
		dispatcher.webhook = sender
	}
	if sender := NewSMTPSender(normalized); sender != nil {
		dispatcher.smtp = sender
	}
	return dispatcher
}

// WithRetry 返回调整了重试次数与间隔的副本（测试/调用方按需使用）。
func (d *Dispatcher) WithRetry(attempts int, delay time.Duration) *Dispatcher {
	if d == nil {
		return nil
	}
	copied := *d
	if attempts < 1 {
		attempts = 1
	}
	copied.attempts = attempts
	copied.retryDelay = delay
	return &copied
}

// Configured 报告是否至少配置了一个通道。
func (d *Dispatcher) Configured() bool {
	return d != nil && (d.webhook != nil || d.smtp != nil)
}

type namedChannel struct {
	name    string
	channel Channel
}

// Send 投递一条消息。至少一个通道成功即视为成功；全部失败返回合并错误。
func (d *Dispatcher) Send(ctx context.Context, msg Message) error {
	if !d.Configured() {
		return fmt.Errorf("notification channels are not configured")
	}
	channels := make([]namedChannel, 0, 2)
	if d.webhook != nil {
		channels = append(channels, namedChannel{name: "webhook", channel: d.webhook})
	}
	if d.smtp != nil {
		channels = append(channels, namedChannel{name: "smtp", channel: d.smtp})
	}
	var failures []string
	delivered := 0
	for _, item := range channels {
		if errSend := d.sendWithRetry(ctx, item.channel, msg); errSend != nil {
			logger.Error("通知：%s 发送失败：%s", item.name, Truncate(Scrub(errSend.Error(), d.secrets...), 300))
			failures = append(failures, item.name+": "+Scrub(errSend.Error(), d.secrets...))
			continue
		}
		delivered++
	}
	if delivered > 0 {
		if len(failures) > 0 {
			logger.Info("通知：已通过其余通道降级送达（失败通道=%d）", len(failures))
		}
		return nil
	}
	return fmt.Errorf("all notification channels failed: %s", strings.Join(failures, "; "))
}

func (d *Dispatcher) sendWithRetry(ctx context.Context, channel Channel, msg Message) error {
	attempts := d.attempts
	if attempts < 1 {
		attempts = 1
	}
	var lastErr error
	for attempt := 0; attempt < attempts; attempt++ {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		lastErr = channel.Send(ctx, msg)
		if lastErr == nil {
			return nil
		}
		if attempt+1 < attempts && d.retryDelay > 0 {
			timer := time.NewTimer(d.retryDelay)
			select {
			case <-ctx.Done():
				timer.Stop()
				return ctx.Err()
			case <-timer.C:
			}
		}
	}
	return lastErr
}
