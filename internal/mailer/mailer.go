package mailer

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"html"
	"log/slog"
	"net"
	"net/mail"
	"net/smtp"
	"regexp"
	"strings"
	"sync"
	"time"
)

const (
	// TLSModeAuto uses implicit TLS on port 465 and requires STARTTLS on other ports.
	TLSModeAuto = "auto"
	// TLSModeImplicit dials TLS directly on connect (SMTPS / RFC 8314 submission).
	TLSModeImplicit = "implicit"
	// TLSModeStartTLS connects over plain TCP and requires STARTTLS before auth/sending.
	TLSModeStartTLS = "starttls"
	// TLSModeNone disables TLS (allowed only for loopback relays such as localhost, 127.0.0.1, ::1).
	TLSModeNone = "none"

	defaultSMTPSendTimeout = 30 * time.Second
)

// NormalizeTLSMode validates and canonicalizes an SMTP TLS mode string.
func NormalizeTLSMode(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", TLSModeAuto:
		return TLSModeAuto, nil
	case TLSModeImplicit, "tls", "smtps":
		return TLSModeImplicit, nil
	case TLSModeStartTLS:
		return TLSModeStartTLS, nil
	case TLSModeNone, "plain":
		return TLSModeNone, nil
	default:
		return "", fmt.Errorf("invalid smtp tls mode %q (expected auto, implicit, starttls, or none)", raw)
	}
}

type Message struct {
	To       string
	Subject  string
	TextBody string
	HTMLBody string
}

type Mailer interface {
	Send(ctx context.Context, msg Message) error
}

// NewFromConfig constructs the configured Mailer implementation using TLSModeAuto.
func NewFromConfig(kind, smtpAddr, smtpFrom, smtpUser, smtpPass string) (Mailer, error) {
	return NewFromConfigWithTLS(kind, smtpAddr, smtpFrom, smtpUser, smtpPass, TLSModeAuto)
}

// NewFromConfigWithTLS constructs the configured Mailer implementation with an explicit SMTP TLS mode.
func NewFromConfigWithTLS(kind, smtpAddr, smtpFrom, smtpUser, smtpPass, smtpTLS string) (Mailer, error) {
	switch kind {
	case "smtp":
		if smtpAddr == "" || smtpFrom == "" {
			return nil, errors.New("smtp_addr and smtp_from are required for smtp mailer")
		}
		mode, err := NormalizeTLSMode(smtpTLS)
		if err != nil {
			return nil, err
		}
		if mode == TLSModeNone && !IsLoopbackAddr(smtpAddr) {
			return nil, fmt.Errorf("smtp_tls=none is only allowed for loopback hosts (got %q)", smtpAddr)
		}
		m := NewSMTPMailer(smtpAddr, smtpFrom, smtpUser, smtpPass)
		m.TLSMode = mode
		return m, nil
	case "console":
		return NewConsoleMailerNoCapture(), nil
	case "noop", "":
		return NewNoopMailer(), nil
	default:
		return nil, fmt.Errorf("unknown mailer type: %s", kind)
	}
}

// SMTPMailer implements Mailer using explicit net/smtp + crypto/tls transport
// supporting implicit TLS (port 465 / SMTPS), STARTTLS, and plain local relays.
type SMTPMailer struct {
	Addr      string
	From      string
	Username  string
	Password  string
	TLSMode   string
	TLSConfig *tls.Config
}

func NewSMTPMailer(addr, from, username, password string) *SMTPMailer {
	return &SMTPMailer{
		Addr:     addr,
		From:     from,
		Username: username,
		Password: password,
		TLSMode:  TLSModeAuto,
	}
}

func resolveEffectiveTLSMode(port, mode string) string {
	norm, err := NormalizeTLSMode(mode)
	if err != nil {
		return TLSModeAuto
	}
	if norm == TLSModeAuto && strings.TrimSpace(port) == "465" {
		return TLSModeImplicit
	}
	return norm
}

func (s *SMTPMailer) clientTLSConfig(host string) *tls.Config {
	var cfg *tls.Config
	if s.TLSConfig != nil {
		cfg = s.TLSConfig.Clone()
	} else {
		cfg = &tls.Config{MinVersion: tls.VersionTLS12}
	}
	// Always enforce certificate verification; never inherit InsecureSkipVerify from caller structs.
	cfg.InsecureSkipVerify = false
	if cfg.ServerName == "" {
		cfg.ServerName = host
	}
	if cfg.MinVersion < tls.VersionTLS12 {
		cfg.MinVersion = tls.VersionTLS12
	}
	return cfg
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

	return s.sendSMTP(ctx, s.Addr, from, to, []byte(sb.String()))
}

func (s *SMTPMailer) sendSMTP(ctx context.Context, addr, fromHeader, toHeader string, rawMsg []byte) error {
	host, port, err := net.SplitHostPort(strings.TrimSpace(addr))
	if err != nil {
		return fmt.Errorf("invalid smtp address %q: %w", addr, err)
	}
	mode, err := NormalizeTLSMode(s.TLSMode)
	if err != nil {
		return err
	}
	effMode := resolveEffectiveTLSMode(port, mode)
	if effMode == TLSModeNone && !isLoopbackHost(host) {
		return fmt.Errorf("smtp_tls=none is only allowed for loopback hosts (got %q)", host)
	}
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, defaultSMTPSendTimeout)
		defer cancel()
	}
	tlsCfg := s.clientTLSConfig(host)

	dialer := &net.Dialer{Timeout: 15 * time.Second}
	var conn net.Conn
	if effMode == TLSModeImplicit {
		conn, err = (&tls.Dialer{NetDialer: dialer, Config: tlsCfg}).DialContext(ctx, "tcp", addr)
	} else {
		conn, err = dialer.DialContext(ctx, "tcp", addr)
	}
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		return err
	}
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	}

	stopWatch := make(chan struct{})
	defer close(stopWatch)
	go func() {
		select {
		case <-ctx.Done():
			_ = conn.Close()
		case <-stopWatch:
		}
	}()

	client, err := smtp.NewClient(conn, host)
	if err != nil {
		_ = conn.Close()
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		return err
	}
	defer func() { _ = client.Close() }()

	if effMode != TLSModeImplicit && effMode != TLSModeNone {
		hasStartTLS, _ := client.Extension("STARTTLS")
		if !hasStartTLS {
			return errors.New("smtp server does not advertise STARTTLS")
		}
		if err := client.StartTLS(tlsCfg); err != nil {
			return fmt.Errorf("smtp starttls: %w", err)
		}
	}

	if s.Username != "" {
		auth := selectSMTPAuth(client, s.Username, s.Password, host)
		if err := client.Auth(auth); err != nil {
			return fmt.Errorf("smtp auth: %w", err)
		}
	}

	if err := client.Mail(envelopeAddress(fromHeader)); err != nil {
		return fmt.Errorf("smtp MAIL FROM: %w", err)
	}
	if err := client.Rcpt(envelopeAddress(toHeader)); err != nil {
		return fmt.Errorf("smtp RCPT TO: %w", err)
	}
	wc, err := client.Data()
	if err != nil {
		return fmt.Errorf("smtp DATA: %w", err)
	}
	if _, err := wc.Write(rawMsg); err != nil {
		_ = wc.Close()
		return fmt.Errorf("smtp write body: %w", err)
	}
	if err := wc.Close(); err != nil {
		return fmt.Errorf("smtp commit body: %w", err)
	}
	if err := client.Quit(); err != nil {
		return fmt.Errorf("smtp QUIT: %w", err)
	}
	return nil
}

func envelopeAddress(header string) string {
	if addr, err := mail.ParseAddress(header); err == nil && addr.Address != "" {
		return addr.Address
	}
	return strings.TrimSpace(header)
}

func selectSMTPAuth(client *smtp.Client, username, password, host string) smtp.Auth {
	if ok, mechs := client.Extension("AUTH"); ok {
		upper := " " + strings.ToUpper(mechs) + " "
		if strings.Contains(upper, " LOGIN ") && !strings.Contains(upper, " PLAIN ") {
			return &loginAuth{username: username, password: password}
		}
	}
	return smtp.PlainAuth("", username, password, host)
}

type loginAuth struct {
	username string
	password string
}

func (a *loginAuth) Start(server *smtp.ServerInfo) (string, []byte, error) {
	if !server.TLS && !isLoopbackHost(server.Name) {
		return "", nil, errors.New("unencrypted connection")
	}
	return "LOGIN", nil, nil
}

func (a *loginAuth) Next(fromServer []byte, more bool) ([]byte, error) {
	if !more {
		return nil, nil
	}
	prompt := strings.ToLower(strings.TrimSpace(string(fromServer)))
	switch {
	case strings.Contains(prompt, "username"):
		return []byte(a.username), nil
	case strings.Contains(prompt, "password"):
		return []byte(a.password), nil
	default:
		return nil, fmt.Errorf("unexpected SMTP LOGIN challenge: %q", string(fromServer))
	}
}

// IsLoopbackAddr reports whether an SMTP host or host:port points to a loopback host.
func IsLoopbackAddr(addr string) bool {
	trimmed := strings.TrimSpace(addr)
	if trimmed == "" {
		return false
	}
	host := trimmed
	if h, _, err := net.SplitHostPort(trimmed); err == nil {
		host = h
	}
	return isLoopbackHost(host)
}

func isLoopbackHost(host string) bool {
	h := strings.Trim(strings.ToLower(strings.TrimSpace(host)), "[]")
	if h == "localhost" {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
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
