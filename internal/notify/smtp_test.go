package notify

import (
	"bufio"
	"context"
	"encoding/base64"
	"net"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeSMTP 是一个最小 SMTP 服务端，记录收件人、正文与命令序列。
type fakeSMTP struct {
	listener net.Listener
	mu       sync.Mutex
	commands []string
	body     string
	rcpts    []string
	starttls bool
	wg       sync.WaitGroup
}

func startFakeSMTP(t *testing.T, advertiseStartTLS bool) *fakeSMTP {
	t.Helper()
	listener, errListen := net.Listen("tcp", "127.0.0.1:0")
	if errListen != nil {
		t.Fatalf("listen: %v", errListen)
	}
	server := &fakeSMTP{listener: listener, starttls: advertiseStartTLS}
	server.wg.Add(1)
	go server.serve(t)
	t.Cleanup(func() {
		_ = listener.Close()
		server.wg.Wait()
	})
	return server
}

func (s *fakeSMTP) serve(t *testing.T) {
	defer s.wg.Done()
	for {
		conn, errAccept := s.listener.Accept()
		if errAccept != nil {
			return
		}
		s.handle(conn)
	}
}

func (s *fakeSMTP) handle(conn net.Conn) {
	defer func() { _ = conn.Close() }()
	reader := bufio.NewReader(conn)
	writer := bufio.NewWriter(conn)
	writeLine := func(line string) {
		_, _ = writer.WriteString(line + "\r\n")
		_ = writer.Flush()
	}
	writeLine("220 fake.smtp.test ESMTP")
	for {
		line, errRead := reader.ReadString('\n')
		if errRead != nil {
			return
		}
		trimmed := strings.TrimRight(line, "\r\n")
		s.mu.Lock()
		s.commands = append(s.commands, trimmed)
		s.mu.Unlock()
		upper := strings.ToUpper(trimmed)
		switch {
		case strings.HasPrefix(upper, "EHLO"), strings.HasPrefix(upper, "HELO"):
			writeLine("250-fake.smtp.test")
			writeLine("250-AUTH PLAIN")
			if s.starttls {
				writeLine("250-STARTTLS")
			}
			writeLine("250 OK")
		case strings.HasPrefix(upper, "AUTH PLAIN"):
			writeLine("235 Authentication successful")
		case strings.HasPrefix(upper, "MAIL FROM"):
			writeLine("250 OK")
		case strings.HasPrefix(upper, "RCPT TO"):
			s.mu.Lock()
			s.rcpts = append(s.rcpts, trimmed)
			s.mu.Unlock()
			writeLine("250 OK")
		case upper == "DATA":
			writeLine("354 End data with <CR><LF>.<CR><LF>")
			var data strings.Builder
			for {
				lineData, errData := reader.ReadString('\n')
				if errData != nil {
					return
				}
				if strings.TrimRight(lineData, "\r\n") == "." {
					break
				}
				data.WriteString(lineData)
			}
			s.mu.Lock()
			s.body = data.String()
			s.mu.Unlock()
			writeLine("250 OK: queued")
		case upper == "QUIT":
			writeLine("221 Bye")
			return
		default:
			writeLine("250 OK")
		}
	}
}

func (s *fakeSMTP) snapshot() (commands []string, rcpts []string, body string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.commands...), append([]string(nil), s.rcpts...), s.body
}

func TestSMTPSenderSendsPlainMessage(t *testing.T) {
	server := startFakeSMTP(t, false)
	host, port, _ := net.SplitHostPort(server.listener.Addr().String())
	// 无加密连接不带用户名（带用户名会被拒绝，见下一个用例）。
	cfg := Config{
		SMTPHost: host, SMTPPort: mustAtoi(t, port), SMTPTLS: TLSNone,
		SMTPFrom: "bot@example.com", SMTPTo: "a@example.com,b@example.com",
	}.Normalize()
	sender := NewSMTPSender(cfg)
	if sender == nil {
		t.Fatal("已配置 SMTP 应构造发送器")
	}
	msg := Message{Title: "quota-hub 日报", Body: "成功 2 失败 0", Timestamp: time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)}
	if err := sender.Send(context.Background(), msg); err != nil {
		t.Fatalf("Send: %v", err)
	}
	commands, rcpts, body := server.snapshot()
	if len(rcpts) != 2 {
		t.Fatalf("rcpts = %#v", rcpts)
	}
	joined := strings.Join(commands, "\n")
	if strings.Contains(joined, "AUTH") {
		t.Fatalf("未配置用户名不应执行 SMTP AUTH: %s", joined)
	}
	// 解出 base64 正文验证内容。
	parts := strings.SplitN(body, "\r\n\r\n", 2)
	if len(parts) != 2 {
		t.Fatalf("邮件缺少头/体分隔: %q", body)
	}
	encoded := strings.NewReplacer("\r\n", "", "\n", "").Replace(parts[1])
	decoded, errDecode := base64.StdEncoding.DecodeString(encoded)
	if errDecode != nil {
		t.Fatalf("解码邮件正文: %v", errDecode)
	}
	if !strings.Contains(string(decoded), "成功 2 失败 0") {
		t.Fatalf("邮件正文 = %q", string(decoded))
	}
	if !strings.Contains(parts[0], "Subject:") || !strings.Contains(parts[0], "=?utf-8?") {
		t.Fatalf("主题应按 RFC 2047 编码: %s", parts[0])
	}
}

func TestSMTPSenderRequiresStartTLS(t *testing.T) {
	server := startFakeSMTP(t, false)
	host, port, _ := net.SplitHostPort(server.listener.Addr().String())
	cfg := Config{
		SMTPHost: host, SMTPPort: mustAtoi(t, port), SMTPTLS: TLSStartTLS,
		SMTPFrom: "bot@example.com", SMTPTo: "a@example.com",
	}.Normalize()
	err := NewSMTPSender(cfg).Send(context.Background(), Message{Title: "t"})
	if err == nil || !strings.Contains(err.Error(), "STARTTLS") {
		t.Fatalf("服务器不支持 STARTTLS 时应报错，实际 %v", err)
	}
}

func TestSMTPSenderRejectsPlaintextPassword(t *testing.T) {
	server := startFakeSMTP(t, false)
	host, port, _ := net.SplitHostPort(server.listener.Addr().String())
	cfg := Config{
		SMTPHost: host, SMTPPort: mustAtoi(t, port), SMTPTLS: TLSNone,
		SMTPUsername: "bot@example.com", SMTPPassword: "app-password",
		SMTPFrom: "bot@example.com", SMTPTo: "a@example.com",
	}.Normalize()
	err := NewSMTPSender(cfg).Send(context.Background(), Message{Title: "t"})
	if err == nil {
		t.Fatal("tls:none 且带用户名时应拒绝明文发送密码")
	}
	if !strings.Contains(err.Error(), "plaintext") && !strings.Contains(err.Error(), "unencrypted") {
		t.Fatalf("错误应明确说明明文密码风险: %v", err)
	}
	if strings.Contains(err.Error(), "app-password") {
		t.Fatalf("错误信息泄露密码: %v", err)
	}
	commands, _, _ := server.snapshot()
	if len(commands) != 0 {
		t.Fatalf("拒绝时不应发起 SMTP 会话: %v", commands)
	}
}

func TestSMTPSenderErrorsDoNotLeakPassword(t *testing.T) {
	cfg := Config{
		// 连不上的端口：给出确定失败。
		SMTPHost: "127.0.0.1", SMTPPort: 1, SMTPTLS: TLSStartTLS,
		SMTPUsername: "u", SMTPPassword: "SUPER-SECRET-PASSWORD",
		SMTPFrom: "bot@example.com", SMTPTo: "a@example.com",
	}.Normalize()
	err := NewSMTPSender(cfg).Send(context.Background(), Message{Title: "t"})
	if err == nil {
		t.Fatal("连接失败应返回错误")
	}
	if strings.Contains(err.Error(), "SUPER-SECRET-PASSWORD") {
		t.Fatalf("错误信息泄露密码: %v", err)
	}
}

func TestNewSMTPSenderUnconfigured(t *testing.T) {
	if NewSMTPSender(Config{}) != nil {
		t.Fatal("未配置 SMTP 时应返回 nil")
	}
	// 只填了主机没有收件人：不算配置。
	if NewSMTPSender(Config{SMTPHost: "smtp.example.com"}) != nil {
		t.Fatal("缺少收件人时不应视为已配置")
	}
}

func mustAtoi(t *testing.T, raw string) int {
	t.Helper()
	port := 0
	for _, ch := range raw {
		port = port*10 + int(ch-'0')
	}
	return port
}
