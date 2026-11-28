package mailer

import (
	"bytes"
	"context"
	"log/slog"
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
}
