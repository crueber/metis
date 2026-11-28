package mailer

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"html"
	"log/slog"
	"net/smtp"
	"regexp"
	"strings"
	"sync"
)

type Message struct {
	To       string
	Subject  string
	TextBody string
	HTMLBody string
}

type Mailer interface {
	Send(ctx context.Context, msg Message) error
}

// NewFromConfig constructs the configured Mailer implementation.
func NewFromConfig(kind, smtpAddr, smtpFrom, smtpUser, smtpPass string) (Mailer, error) {
	switch kind {
	case "smtp":
		if smtpAddr == "" || smtpFrom == "" {
			return nil, errors.New("smtp_addr and smtp_from are required for smtp mailer")
		}
		return NewSMTPMailer(smtpAddr, smtpFrom, smtpUser, smtpPass), nil
	case "console":
		return NewConsoleMailerNoCapture(), nil
	case "noop", "":
		return NewNoopMailer(), nil
	default:
		return nil, fmt.Errorf("unknown mailer type: %s", kind)
	}
}

// SMTPMailer implements Mailer using standard net/smtp.
type SMTPMailer struct {
	Addr     string
	From     string
	Username string
	Password string
}

func NewSMTPMailer(addr, from, username, password string) *SMTPMailer {
	return &SMTPMailer{
		Addr:     addr,
		From:     from,
		Username: username,
		Password: password,
	}
}

func (s *SMTPMailer) Send(ctx context.Context, msg Message) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if s.Addr == "" || s.From == "" {
		return errors.New("smtp addr and from are required")
	}
	to := sanitizeHeader(msg.To)
	if to == "" {
		return errors.New("recipient address is required")
	}
	from := sanitizeHeader(s.From)
	subject := sanitizeHeader(msg.Subject)

	var auth smtp.Auth
	if s.Username != "" {
		host := s.Addr
		if idx := strings.Index(host, ":"); idx != -1 {
			host = host[:idx]
		}
		auth = smtp.PlainAuth("", s.Username, s.Password, host)
	}

	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("From: %s\r\n", from))
	sb.WriteString(fmt.Sprintf("To: %s\r\n", to))
	sb.WriteString(fmt.Sprintf("Subject: %s\r\n", subject))
	sb.WriteString("MIME-Version: 1.0\r\n")

	if msg.HTMLBody != "" && msg.TextBody != "" {
		boundary := randomBoundary()
		sb.WriteString(fmt.Sprintf("Content-Type: multipart/alternative; boundary=\"%s\"\r\n\r\n", boundary))
		sb.WriteString(fmt.Sprintf("--%s\r\n", boundary))
		sb.WriteString("Content-Type: text/plain; charset=UTF-8\r\n\r\n")
		sb.WriteString(msg.TextBody + "\r\n")
		sb.WriteString(fmt.Sprintf("--%s\r\n", boundary))
		sb.WriteString("Content-Type: text/html; charset=UTF-8\r\n\r\n")
		sb.WriteString(msg.HTMLBody + "\r\n")
		sb.WriteString(fmt.Sprintf("--%s--\r\n", boundary))
	} else if msg.HTMLBody != "" {
		sb.WriteString("Content-Type: text/html; charset=UTF-8\r\n\r\n")
		sb.WriteString(msg.HTMLBody)
	} else {
		sb.WriteString("Content-Type: text/plain; charset=UTF-8\r\n\r\n")
		sb.WriteString(msg.TextBody)
	}

	errChan := make(chan error, 1)
	go func() {
		errChan <- smtp.SendMail(s.Addr, auth, from, []string{to}, []byte(sb.String()))
	}()

	select {
	case <-ctx.Done():
		return ctx.Err()
	case err := <-errChan:
		return err
	}
}

var (
	reSecretURLToken = regexp.MustCompile(`https?://[^\s"'<>]+`)
	reTokenParam     = regexp.MustCompile(`(?i)(token|ticket|secret|key|code)=[^\s&"'<>]+`)
)

// RedactEmailPreview strips URLs and token parameters so console logs never leak verification/reset/invite tokens.
func RedactEmailPreview(s string) string {
	redacted := reSecretURLToken.ReplaceAllString(s, "[REDACTED_URL]")
	redacted = reTokenParam.ReplaceAllString(redacted, "$1=[REDACTED]")
	return redacted
}

// ConsoleMailer logs redacted structured email summaries.
// Runtime instances created via NewFromConfig do not retain messages in memory;
// NewConsoleMailer retains messages for in-process test assertions only.
type ConsoleMailer struct {
	mu       sync.Mutex
	capture  bool
	Messages []Message
}

func NewConsoleMailer() *ConsoleMailer {
	return &ConsoleMailer{capture: true}
}

func NewConsoleMailerNoCapture() *ConsoleMailer {
	return &ConsoleMailer{capture: false}
}

func (c *ConsoleMailer) Send(ctx context.Context, msg Message) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if c.capture {
		c.mu.Lock()
		c.Messages = append(c.Messages, msg)
		c.mu.Unlock()
	}

	slog.Info("CONSOLE_MAILER: sent email",
		"to", msg.To,
		"subject", msg.Subject,
		"body_redacted", RedactEmailPreview(msg.TextBody),
	)
	return nil
}

func (c *ConsoleMailer) GetCaptured() []Message {
	c.mu.Lock()
	defer c.mu.Unlock()
	res := make([]Message, len(c.Messages))
	copy(res, c.Messages)
	return res
}

// NoopMailer does nothing (for standalone mode).
type NoopMailer struct{}

func NewNoopMailer() *NoopMailer {
	return &NoopMailer{}
}

func (n *NoopMailer) Send(ctx context.Context, msg Message) error {
	return ctx.Err()
}

// Transactional template builders (verification, password reset, invite).

func BuildVerificationEmail(to, displayName, verifyURL string) Message {
	subject := "Verify your Metis account"
	text := fmt.Sprintf("Hi %s,\n\nPlease verify your Metis account by visiting the following link:\n\n%s\n\nIf you did not request this, please ignore this email.\n", displayName, verifyURL)
	htmlBody := fmt.Sprintf(
		"<p>Hi %s,</p><p>Please verify your Metis account by clicking the link below:</p><p><a href=\"%s\">Verify Email</a></p><p>If you did not request this, please ignore this email.</p>",
		html.EscapeString(displayName),
		html.EscapeString(verifyURL),
	)
	return Message{
		To:       sanitizeHeader(to),
		Subject:  subject,
		TextBody: text,
		HTMLBody: htmlBody,
	}
}

func BuildPasswordResetEmail(to, displayName, resetURL string) Message {
	subject := "Reset your Metis password"
	text := fmt.Sprintf("Hi %s,\n\nYou requested a password reset for your Metis account. Visit the following link to reset your password:\n\n%s\n\nIf you did not request this, please ignore this email.\n", displayName, resetURL)
	htmlBody := fmt.Sprintf(
		"<p>Hi %s,</p><p>You requested a password reset for your Metis account. Click the link below to reset your password:</p><p><a href=\"%s\">Reset Password</a></p><p>If you did not request this, please ignore this email.</p>",
		html.EscapeString(displayName),
		html.EscapeString(resetURL),
	)
	return Message{
		To:       sanitizeHeader(to),
		Subject:  subject,
		TextBody: text,
		HTMLBody: htmlBody,
	}
}

func BuildInviteEmail(to, inviterName, workspaceName, inviteURL string) Message {
	subject := sanitizeHeader(fmt.Sprintf("You've been invited to join %s on Metis", workspaceName))
	text := fmt.Sprintf("Hi,\n\n%s has invited you to join workspace %q on Metis.\n\nAccept your invite here:\n\n%s\n", inviterName, workspaceName, inviteURL)
	htmlBody := fmt.Sprintf(
		"<p>Hi,</p><p><strong>%s</strong> has invited you to join workspace <strong>%s</strong> on Metis.</p><p><a href=\"%s\">Accept Invitation</a></p>",
		html.EscapeString(inviterName),
		html.EscapeString(workspaceName),
		html.EscapeString(inviteURL),
	)
	return Message{
		To:       sanitizeHeader(to),
		Subject:  subject,
		TextBody: text,
		HTMLBody: htmlBody,
	}
}

func sanitizeHeader(v string) string {
	v = strings.ReplaceAll(v, "\r", "")
	v = strings.ReplaceAll(v, "\n", "")
	return strings.TrimSpace(v)
}

func randomBoundary() string {
	b := make([]byte, 12)
	_, _ = rand.Read(b)
	return "metis_alt_" + hex.EncodeToString(b)
}
