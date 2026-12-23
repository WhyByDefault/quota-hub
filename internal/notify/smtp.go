package notify

import (
	"context"
	"crypto/tls"
	"encoding/base64"
	"fmt"
	"mime"
	"net"
	"net/mail"
	"net/smtp"
	"strconv"
	"strings"
	"time"

	"freetier2api-plugin/internal/logger"
)

// smtpTimeout 是 SMTP 连接/发送的超时上限。
const smtpTimeout = 15 * time.Second

// SMTPSender 通过 SMTP 发送纯文本邮件。
type SMTPSender struct {
	cfg Config
	// dial 允许测试替换网络连接（默认 net.Dialer）。
	dial func(ctx context.Context, network, address string, implicitTLS bool) (net.Conn, error)
}

// NewSMTPSender 构造邮件发送器；未配置 SMTP 时返回 nil。
func NewSMTPSender(cfg Config) *SMTPSender {
	normalized := cfg.Normalize()
	if !normalized.SMTPConfigured() {
		return nil
	}
	sender := &SMTPSender{cfg: normalized}
	sender.dial = defaultSMTPDial
	return sender
}

func defaultSMTPDial(ctx context.Context, network, address string, implicitTLS bool) (net.Conn, error) {
	dialer := &net.Dialer{Timeout: smtpTimeout}
	if implicitTLS {
		tlsDialer := &tls.Dialer{NetDialer: dialer, Config: &tls.Config{ServerName: smtpServerName(address)}}
		return tlsDialer.DialContext(ctx, network, address)
	}
	return dialer.DialContext(ctx, network, address)
}

func smtpServerName(address string) string {
	host, _, errSplit := net.SplitHostPort(address)
	if errSplit != nil {
		return address
	}
	return host
}

// Send 发送一条邮件消息。
func (s *SMTPSender) Send(ctx context.Context, msg Message) error {
	if s == nil || !s.cfg.SMTPConfigured() {
		return fmt.Errorf("smtp is not configured")
	}
	if s.cfg.SMTPTLS == TLSNone && strings.TrimSpace(s.cfg.SMTPUsername) != "" {
		return fmt.Errorf("refusing to send SMTP password over unencrypted connection (notify_smtp_tls: none with username); use starttls or ssl")
	}
	recipients, errRecipients := ParseRecipients(s.cfg.SMTPTo)
	if errRecipients != nil {
		return fmt.Errorf("smtp recipients: %w", errRecipients)
	}
	from := s.cfg.SMTPFrom
	if strings.TrimSpace(from) == "" {
		from = s.cfg.SMTPUsername
	}
	if strings.TrimSpace(from) == "" {
		return fmt.Errorf("smtp sender address is empty")
	}
	raw, errBuild := buildMailMessage(from, recipients, msg)
	if errBuild != nil {
		return errBuild
	}
	address := net.JoinHostPort(s.cfg.SMTPHost, strconv.Itoa(s.cfg.SMTPPort))
	conn, errDial := s.dial(ctx, "tcp", address, s.cfg.SMTPTLS == TLSImplicit)
	if errDial != nil {
		return fmt.Errorf("smtp connect %s: %s", address, Scrub(errDial.Error(), s.cfg.SMTPPassword))
	}
	defer func() { _ = conn.Close() }()
	if deadline, okDeadline := ctx.Deadline(); okDeadline {
		_ = conn.SetDeadline(deadline)
	} else {
		_ = conn.SetDeadline(time.Now().Add(smtpTimeout))
	}
	// net/smtp.NewClient 依赖 conn 满足 textproto 的读写与 Close；*tls.Conn 与
	// *net.TCPConn 都满足。
	client, errClient := smtp.NewClient(conn, s.cfg.SMTPHost)
	if errClient != nil {
		return fmt.Errorf("smtp handshake: %s", Scrub(errClient.Error(), s.cfg.SMTPPassword))
	}
	defer func() { _ = client.Close() }()

	if s.cfg.SMTPTLS == TLSStartTLS {
		if okTLS, _ := client.Extension("STARTTLS"); !okTLS {
			return fmt.Errorf("smtp server does not support STARTTLS (set notify_smtp_tls: ssl or none)")
		}
		if errStart := client.StartTLS(&tls.Config{ServerName: s.cfg.SMTPHost}); errStart != nil {
			return fmt.Errorf("smtp STARTTLS failed: %s", Scrub(errStart.Error(), s.cfg.SMTPPassword))
		}
	}
	if strings.TrimSpace(s.cfg.SMTPUsername) != "" {
		auth := smtp.PlainAuth("", s.cfg.SMTPUsername, s.cfg.SMTPPassword, s.cfg.SMTPHost)
		if errAuth := client.Auth(auth); errAuth != nil {
			return fmt.Errorf("smtp auth failed: %s", Scrub(errAuth.Error(), s.cfg.SMTPPassword))
		}
	}
	if errMail := client.Mail(from); errMail != nil {
		return fmt.Errorf("smtp MAIL FROM failed: %s", Scrub(errMail.Error(), s.cfg.SMTPPassword))
	}
	for _, recipient := range recipients {
		if errRcpt := client.Rcpt(recipient); errRcpt != nil {
			return fmt.Errorf("smtp RCPT TO failed: %s", Scrub(errRcpt.Error(), s.cfg.SMTPPassword))
		}
	}
	writer, errData := client.Data()
	if errData != nil {
		return fmt.Errorf("smtp DATA failed: %s", Scrub(errData.Error(), s.cfg.SMTPPassword))
	}
	if _, errWrite := writer.Write(raw); errWrite != nil {
		_ = writer.Close()
		return fmt.Errorf("smtp write failed: %s", Scrub(errWrite.Error(), s.cfg.SMTPPassword))
	}
	if errClose := writer.Close(); errClose != nil {
		return fmt.Errorf("smtp finish failed: %s", Scrub(errClose.Error(), s.cfg.SMTPPassword))
	}
	if errQuit := client.Quit(); errQuit != nil {
		return fmt.Errorf("smtp quit failed: %s", Scrub(errQuit.Error(), s.cfg.SMTPPassword))
	}
	logger.Debug("通知：邮件已发送（收件人=%d，字节=%d）", len(recipients), len(raw))
	return nil
}

// buildMailMessage 组装纯文本 MIME 邮件（主题按 RFC 2047 编码）。
func buildMailMessage(from string, recipients []string, msg Message) ([]byte, error) {
	fromAddr, errFrom := mail.ParseAddress(from)
	if errFrom != nil {
		return nil, fmt.Errorf("smtp sender address is invalid")
	}
	subject := mime.QEncoding.Encode("utf-8", msg.Subject())
	headers := []string{
		"From: " + fromAddr.String(),
		"To: " + strings.Join(recipients, ", "),
		"Subject: " + subject,
		"Date: " + msg.Timestamp.Format(time.RFC1123Z),
		"MIME-Version: 1.0",
		`Content-Type: text/plain; charset=utf-8`,
		"Content-Transfer-Encoding: base64",
	}
	body := base64.StdEncoding.EncodeToString([]byte(msg.TextContent()))
	var out strings.Builder
	for _, header := range headers {
		out.WriteString(header)
		out.WriteString("\r\n")
	}
	out.WriteString("\r\n")
	// base64 按 76 列折行，符合 RFC 2045。
	for index := 0; index < len(body); index += 76 {
		end := index + 76
		if end > len(body) {
			end = len(body)
		}
		out.WriteString(body[index:end])
		out.WriteString("\r\n")
	}
	return []byte(out.String()), nil
}
