package mailer

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"net"
	"strings"
	"testing"
)

func TestConsoleAndNoopMailer(t *testing.T) {
	ctx := context.Background()

	var logBuf bytes.Buffer
	origLogger := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logBuf, nil)))
	defer slog.SetDefault(origLogger)

	cm := NewConsoleMailer()
	msg := BuildVerificationEmail("test@example.com", "Alice", "https://metis.local/verify?token=123")
	if err := cm.Send(ctx, msg); err != nil {
		t.Fatalf("unexpected error from ConsoleMailer: %v", err)
	}

	captured := cm.GetCaptured()
	if len(captured) != 1 || captured[0].To != "test@example.com" {
		t.Errorf("expected captured message to match, got %v", captured)
	}
	if strings.Contains(logBuf.String(), "token=123") || !strings.Contains(logBuf.String(), "[REDACTED_URL]") {
		t.Errorf("expected ConsoleMailer log output to redact token URLs, got %q", logBuf.String())
	}

	nm := NewNoopMailer()
	if err := nm.Send(ctx, msg); err != nil {
		t.Fatalf("unexpected error from NoopMailer: %v", err)
	}
}

func TestTransactionalTemplatesEscapeHTMLAndHeaders(t *testing.T) {
	verify := BuildVerificationEmail("alice@example.com\r\nBcc: evil@attacker.test", "<script>alert(1)</script>", "https://metis.local/verify?t=1&x=\"2\"")
	if strings.Contains(verify.To, "\r") || strings.Contains(verify.To, "\n") {
		t.Errorf("header injection not stripped in To: %q", verify.To)
	}
	if strings.Contains(verify.HTMLBody, "<script>") {
		t.Errorf("HTML not escaped in verification email: %s", verify.HTMLBody)
	}

	reset := BuildPasswordResetEmail("bob@example.com", "Bob <b>", "https://metis.local/reset?t=abc")
	if !strings.Contains(reset.HTMLBody, "Bob &lt;b&gt;") {
		t.Errorf("expected escaped display name in reset email: %s", reset.HTMLBody)
	}

	invite := BuildInviteEmail("carol@example.com", "Alice", "Acme <Corp>\r\n", "https://metis.local/invite?t=xyz")
	if strings.Contains(invite.Subject, "\r") || strings.Contains(invite.Subject, "\n") {
		t.Errorf("newline not stripped in invite subject: %q", invite.Subject)
	}
	if !strings.Contains(invite.HTMLBody, "Acme &lt;Corp&gt;") {
		t.Errorf("expected escaped workspace name in invite email: %s", invite.HTMLBody)
	}
}

func TestNewFromConfigAndSMTPValidation(t *testing.T) {
	if _, err := NewFromConfig("smtp", "", "from@example.com", "", ""); err == nil {
		t.Error("expected error for missing smtp addr")
	}
	if _, err := NewFromConfig("unknown", "", "", "", ""); err == nil {
		t.Error("expected error for unknown mailer")
	}
	m, err := NewFromConfig("console", "", "", "", "")
	if err != nil || m == nil {
		t.Fatalf("expected console mailer, got err=%v", err)
	}
	sm := NewSMTPMailer("127.0.0.1:0", "from@example.com", "", "")
	if err := sm.Send(context.Background(), Message{To: ""}); err == nil {
		t.Error("expected error for empty recipient")
	}
	if err := NewSMTPMailer("", "", "", "").Send(context.Background(), Message{To: "a@b.c"}); err == nil {
		t.Error("expected error for empty smtp addr/from")
	}
	if m, err := NewFromConfig("noop", "", "", "", ""); err != nil || m == nil {
		t.Fatalf("expected noop mailer, got err=%v", err)
	}
	if m, err := NewFromConfig("smtp", "127.0.0.1:2525", "from@example.com", "", ""); err != nil || m == nil {
		t.Fatalf("expected smtp mailer, got err=%v", err)
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if err := sm.Send(canceled, Message{To: "a@b.c"}); err == nil {
		t.Error("expected context canceled error from SMTPMailer")
	}
	if err := NewConsoleMailerNoCapture().Send(canceled, Message{To: "a@b.c"}); err == nil {
		t.Error("expected context canceled error from ConsoleMailer")
	}
	if err := NewConsoleMailerNoCapture().Send(context.Background(), Message{To: "a@b.c", Subject: "Hi", TextBody: "token=secret123"}); err != nil {
		t.Fatalf("ConsoleMailerNoCapture send: %v", err)
	}
}

func startFakeSMTP(t *testing.T) (string, <-chan string) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen fake smtp: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	gotCh := make(chan string, 4)
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				r := bufio.NewReader(c)
				_, _ = fmt.Fprint(c, "220 fake.smtp ESMTP\r\n")
				var dataBuf strings.Builder
				inData := false
				for {
					line, err := r.ReadString('\n')
					if err != nil {
						return
					}
					if inData {
						if line == ".\r\n" {
							inData = false
							gotCh <- dataBuf.String()
							dataBuf.Reset()
							_, _ = fmt.Fprint(c, "250 OK\r\n")
						} else {
							dataBuf.WriteString(line)
						}
						continue
					}
					up := strings.ToUpper(strings.TrimSpace(line))
					switch {
					case strings.HasPrefix(up, "EHLO"), strings.HasPrefix(up, "HELO"):
						_, _ = fmt.Fprint(c, "250-fake.smtp\r\n250 OK\r\n")
					case strings.HasPrefix(up, "MAIL FROM:"), strings.HasPrefix(up, "RCPT TO:"):
						_, _ = fmt.Fprint(c, "250 OK\r\n")
					case up == "DATA":
						inData = true
						_, _ = fmt.Fprint(c, "354 End data with <CR><LF>.<CR><LF>\r\n")
					case up == "QUIT":
						_, _ = fmt.Fprint(c, "221 Bye\r\n")
						return
					default:
						_, _ = fmt.Fprint(c, "250 OK\r\n")
					}
				}
			}(conn)
		}
	}()
	return ln.Addr().String(), gotCh
}

func TestSMTPMailerDeliveryVariants(t *testing.T) {
	addr, gotCh := startFakeSMTP(t)
	sm := NewSMTPMailer(addr, "noreply@metis.local", "", "")

	// Multipart text + HTML
	if err := sm.Send(context.Background(), Message{To: "u@metis.local", Subject: "Multi", TextBody: "plain", HTMLBody: "<p>html</p>"}); err != nil {
		t.Fatalf("multipart send: %v", err)
	}
	raw1 := <-gotCh
	if !strings.Contains(raw1, "multipart/alternative") || !strings.Contains(raw1, "<p>html</p>") {
		t.Fatalf("unexpected multipart payload: %s", raw1)
	}

	// HTML only
	if err := sm.Send(context.Background(), Message{To: "u@metis.local", Subject: "HTML", HTMLBody: "<b>only</b>"}); err != nil {
		t.Fatalf("html-only send: %v", err)
	}
	raw2 := <-gotCh
	if !strings.Contains(raw2, "text/html") {
		t.Fatalf("unexpected html-only payload: %s", raw2)
	}

	// Plain text only
	if err := sm.Send(context.Background(), Message{To: "u@metis.local", Subject: "Text", TextBody: "just text"}); err != nil {
		t.Fatalf("text-only send: %v", err)
	}
	raw3 := <-gotCh
	if !strings.Contains(raw3, "text/plain") {
		t.Fatalf("unexpected text-only payload: %s", raw3)
	}
}
