package mailer

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"fmt"
	"log/slog"
	"math/big"
	"net"
	"net/smtp"
	"strings"
	"testing"
	"time"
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
	sm.TLSMode = TLSModeNone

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

func newTestSMTPTLSConfigs(t *testing.T) (serverCfg *tls.Config, clientCfg *tls.Config) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "127.0.0.1"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IPAddresses:           []net.IP{net.ParseIP("127.0.0.1")},
		DNSNames:              []string{"localhost"},
		IsCA:                  true,
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("create cert: %v", err)
	}
	cert := tls.Certificate{
		Certificate: [][]byte{der},
		PrivateKey:  key,
	}
	parsed, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatalf("parse cert: %v", err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(parsed)
	return &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12},
		&tls.Config{RootCAs: pool, ServerName: "127.0.0.1", MinVersion: tls.VersionTLS12}
}

type fakeSMTPDelivery struct {
	authMech string
	authUser string
	authPass string
	mailFrom string
	rcptTo   string
	data     string
}

func startAuthSMTPRelay(t *testing.T, implicitTLS, offerStartTLS bool, authMode string, srvTLS *tls.Config) (string, <-chan fakeSMTPDelivery) {
	t.Helper()
	var ln net.Listener
	var err error
	if implicitTLS {
		ln, err = tls.Listen("tcp", "127.0.0.1:0", srvTLS)
	} else {
		ln, err = net.Listen("tcp", "127.0.0.1:0")
	}
	if err != nil {
		t.Fatalf("listen auth smtp: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	deliveries := make(chan fakeSMTPDelivery, 4)

	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				r := bufio.NewReader(conn)
				_, _ = fmt.Fprint(conn, "220 fake.smtps ESMTP\r\n")
				var rec fakeSMTPDelivery
				isTLS := implicitTLS
				inData := false
				var dataBuf strings.Builder

				for {
					line, err := r.ReadString('\n')
					if err != nil {
						return
					}
					if inData {
						if line == ".\r\n" {
							inData = false
							rec.data = dataBuf.String()
							dataBuf.Reset()
							deliveries <- rec
							_, _ = fmt.Fprint(conn, "250 OK\r\n")
						} else {
							dataBuf.WriteString(line)
						}
						continue
					}
					trimmed := strings.TrimSpace(line)
					up := strings.ToUpper(trimmed)
					switch {
					case strings.HasPrefix(up, "EHLO"):
						lines := []string{"250-fake.smtps"}
						if offerStartTLS && !isTLS {
							lines = append(lines, "250-STARTTLS")
						}
						if isTLS {
							switch authMode {
							case "LOGIN":
								lines = append(lines, "250 AUTH LOGIN")
							default:
								lines = append(lines, "250 AUTH PLAIN")
							}
						} else {
							lines = append(lines, "250 PIPELINING")
						}
						for i, l := range lines {
							if i == len(lines)-1 && strings.HasPrefix(l, "250-") {
								l = "250 " + strings.TrimPrefix(l, "250-")
							}
							_, _ = fmt.Fprint(conn, l+"\r\n")
						}
					case up == "STARTTLS" && offerStartTLS && !isTLS:
						_, _ = fmt.Fprint(conn, "220 Ready to start TLS\r\n")
						tlsConn := tls.Server(conn, srvTLS)
						if err := tlsConn.Handshake(); err != nil {
							return
						}
						conn = tlsConn
						r = bufio.NewReader(conn)
						isTLS = true
					case strings.HasPrefix(up, "AUTH PLAIN ") && isTLS:
						rawB64 := strings.TrimSpace(trimmed[len("AUTH PLAIN "):])
						decoded, derr := base64.StdEncoding.DecodeString(rawB64)
						if derr != nil {
							_, _ = fmt.Fprint(conn, "535 invalid base64\r\n")
							continue
						}
						parts := strings.Split(string(decoded), "\x00")
						if len(parts) != 3 {
							_, _ = fmt.Fprint(conn, "535 invalid auth payload\r\n")
							continue
						}
						rec.authMech = "PLAIN"
						rec.authUser = parts[1]
						rec.authPass = parts[2]
						_, _ = fmt.Fprint(conn, "235 2.7.0 Authentication successful\r\n")
					case up == "AUTH LOGIN" && isTLS:
						_, _ = fmt.Fprint(conn, "334 VXNlcm5hbWU6\r\n")
						uLine, uErr := r.ReadString('\n')
						if uErr != nil {
							return
						}
						uBytes, _ := base64.StdEncoding.DecodeString(strings.TrimSpace(uLine))
						_, _ = fmt.Fprint(conn, "334 UGFzc3dvcmQ6\r\n")
						pLine, pErr := r.ReadString('\n')
						if pErr != nil {
							return
						}
						pBytes, _ := base64.StdEncoding.DecodeString(strings.TrimSpace(pLine))
						rec.authMech = "LOGIN"
						rec.authUser = string(uBytes)
						rec.authPass = string(pBytes)
						_, _ = fmt.Fprint(conn, "235 2.7.0 Authentication successful\r\n")
					case strings.HasPrefix(up, "MAIL FROM:"):
						rec.mailFrom = strings.TrimSpace(trimmed[len("MAIL FROM:"):])
						_, _ = fmt.Fprint(conn, "250 OK\r\n")
					case strings.HasPrefix(up, "RCPT TO:"):
						rec.rcptTo = strings.TrimSpace(trimmed[len("RCPT TO:"):])
						_, _ = fmt.Fprint(conn, "250 OK\r\n")
					case up == "DATA":
						inData = true
						_, _ = fmt.Fprint(conn, "354 End data\r\n")
					case up == "QUIT":
						_, _ = fmt.Fprint(conn, "221 Bye\r\n")
						return
					default:
						_, _ = fmt.Fprint(conn, "502 Unrecognized command\r\n")
					}
				}
			}(c)
		}
	}()
	return ln.Addr().String(), deliveries
}

func TestSMTPMailerImplicitTLSAndStartTLS(t *testing.T) {
	srvTLS, cliTLS := newTestSMTPTLSConfigs(t)

	// 1. Implicit TLS (SMTPS) + AUTH PLAIN + display-name From header
	addrImplicit, chImplicit := startAuthSMTPRelay(t, true, false, "PLAIN", srvTLS)
	m := NewSMTPMailer(addrImplicit, "Metis Notifications <noreply@metis.local>", "smtp-user", "smtp-secret")
	m.TLSMode = TLSModeImplicit
	m.TLSConfig = cliTLS
	if err := m.Send(context.Background(), Message{
		To:       "Alice <alice@example.org>",
		Subject:  "Invite",
		TextBody: "Welcome",
	}); err != nil {
		t.Fatalf("implicit TLS PLAIN send failed: %v", err)
	}
	got := <-chImplicit
	if got.authMech != "PLAIN" || got.authUser != "smtp-user" || got.authPass != "smtp-secret" {
		t.Fatalf("unexpected implicit TLS auth: %+v", got)
	}
	if got.mailFrom != "<noreply@metis.local>" || got.rcptTo != "<alice@example.org>" {
		t.Fatalf("expected bare envelope addresses, got from=%q to=%q", got.mailFrom, got.rcptTo)
	}

	// 2. Implicit TLS + AUTH LOGIN fallback
	addrLogin, chLogin := startAuthSMTPRelay(t, true, false, "LOGIN", srvTLS)
	ml := NewSMTPMailer(addrLogin, "noreply@metis.local", "login-user", "login-pass")
	ml.TLSMode = TLSModeImplicit
	ml.TLSConfig = cliTLS
	if err := ml.Send(context.Background(), Message{To: "bob@example.org", Subject: "Login", TextBody: "Hi"}); err != nil {
		t.Fatalf("implicit TLS LOGIN send failed: %v", err)
	}
	gotLogin := <-chLogin
	if gotLogin.authMech != "LOGIN" || gotLogin.authUser != "login-user" || gotLogin.authPass != "login-pass" {
		t.Fatalf("unexpected LOGIN auth: %+v", gotLogin)
	}

	// 3. Explicit STARTTLS upgrade + AUTH PLAIN
	addrStart, chStart := startAuthSMTPRelay(t, false, true, "PLAIN", srvTLS)
	ms := NewSMTPMailer(addrStart, "noreply@metis.local", "start-user", "start-pass")
	ms.TLSMode = TLSModeStartTLS
	ms.TLSConfig = cliTLS
	if err := ms.Send(context.Background(), Message{To: "carol@example.org", Subject: "StartTLS", TextBody: "Hello"}); err != nil {
		t.Fatalf("STARTTLS send failed: %v", err)
	}
	gotStart := <-chStart
	if gotStart.authMech != "PLAIN" || gotStart.authUser != "start-user" {
		t.Fatalf("unexpected STARTTLS auth: %+v", gotStart)
	}

	// 4. TLSModeAuto and TLSModeStartTLS both fail closed against a plaintext server without STARTTLS
	addrPlain, _ := startFakeSMTP(t)
	autoFail := NewSMTPMailer(addrPlain, "noreply@metis.local", "", "")
	autoFail.TLSMode = TLSModeAuto
	if err := autoFail.Send(context.Background(), Message{To: "u@example.org", Subject: "Fail", TextBody: "hi"}); err == nil {
		t.Fatal("expected TLSModeAuto to fail closed when server does not advertise STARTTLS")
	}
	strict := NewSMTPMailer(addrPlain, "noreply@metis.local", "", "")
	strict.TLSMode = TLSModeStartTLS
	if err := strict.Send(context.Background(), Message{To: "u@example.org", Subject: "Fail", TextBody: "hi"}); err == nil {
		t.Fatal("expected TLSModeStartTLS to fail when server does not advertise STARTTLS")
	}

	// 4b. TLSModeNone rejected for non-loopback relays (both constructor and Send)
	if _, err := NewFromConfigWithTLS("smtp", "smtp.example.com:25", "from@example.com", "", "", "none"); err == nil {
		t.Fatal("expected NewFromConfigWithTLS to reject smtp_tls=none for non-loopback host")
	}
	nonLoopbackNone := NewSMTPMailer("smtp.example.com:25", "from@example.com", "", "")
	nonLoopbackNone.TLSMode = TLSModeNone
	if err := nonLoopbackNone.Send(context.Background(), Message{To: "u@example.org", Subject: "Fail", TextBody: "hi"}); err == nil {
		t.Fatal("expected Send to reject TLSModeNone for non-loopback host")
	}
	if _, err := NewFromConfigWithTLS("smtp", "[::1]:1025", "from@example.com", "", "", "none"); err != nil {
		t.Fatalf("expected [::1] loopback to allow TLSModeNone, got %v", err)
	}
	if _, err := NewFromConfigWithTLS("smtp", "localhost:1025", "from@example.com", "", "", "none"); err != nil {
		t.Fatalf("expected localhost loopback to allow TLSModeNone, got %v", err)
	}

	// 5. TLSModeImplicit fails against a plain non-TLS listener
	impFail := NewSMTPMailer(addrPlain, "noreply@metis.local", "", "")
	impFail.TLSMode = TLSModeImplicit
	impFail.TLSConfig = cliTLS
	ctxShort, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := impFail.Send(ctxShort, Message{To: "u@example.org", Subject: "Fail", TextBody: "hi"}); err == nil {
		t.Fatal("expected TLSModeImplicit to fail against plain TCP SMTP listener")
	}
}

func TestNormalizeAndResolveTLSMode(t *testing.T) {
	cases := map[string]string{
		"":         TLSModeAuto,
		"AUTO":     TLSModeAuto,
		"implicit": TLSModeImplicit,
		"tls":      TLSModeImplicit,
		"smtps":    TLSModeImplicit,
		"starttls": TLSModeStartTLS,
		"none":     TLSModeNone,
		"plain":    TLSModeNone,
	}
	for in, want := range cases {
		got, err := NormalizeTLSMode(in)
		if err != nil || got != want {
			t.Fatalf("NormalizeTLSMode(%q) = (%q, %v), want (%q, nil)", in, got, err, want)
		}
	}
	if _, err := NormalizeTLSMode("bogus"); err == nil {
		t.Fatal("expected error for unknown TLS mode")
	}
	if _, err := NewFromConfigWithTLS("smtp", "smtp.example.com:465", "from@example.com", "", "", "bogus"); err == nil {
		t.Fatal("expected NewFromConfigWithTLS error for invalid TLS mode")
	}
	if got := resolveEffectiveTLSMode("465", TLSModeAuto); got != TLSModeImplicit {
		t.Fatalf("expected auto + port 465 to resolve to implicit, got %q", got)
	}
	if got := resolveEffectiveTLSMode("587", TLSModeAuto); got != TLSModeAuto {
		t.Fatalf("expected auto + port 587 to stay auto, got %q", got)
	}
	if got := resolveEffectiveTLSMode("465", "bogus"); got != TLSModeAuto {
		t.Fatalf("expected bogus mode fallback to auto, got %q", got)
	}
}

func TestSMTPMailerHelpersAndErrorPaths(t *testing.T) {
	for _, host := range []string{"localhost", "127.0.0.1", "::1", "[::1]"} {
		if !isLoopbackHost(host) {
			t.Fatalf("expected %q to be treated as loopback", host)
		}
	}
	if isLoopbackHost("smtp.example.com") {
		t.Fatal("expected smtp.example.com not to be loopback")
	}

	la := &loginAuth{username: "u", password: "p"}
	if _, _, err := la.Start(&smtp.ServerInfo{TLS: false, Name: "smtp.example.com"}); err == nil {
		t.Fatal("expected loginAuth to refuse non-TLS remote server")
	}
	if mech, _, err := la.Start(&smtp.ServerInfo{TLS: false, Name: "localhost"}); err != nil || mech != "LOGIN" {
		t.Fatalf("expected loginAuth on localhost to return LOGIN, got mech=%q err=%v", mech, err)
	}
	if resp, err := la.Next(nil, false); err != nil || resp != nil {
		t.Fatalf("expected nil, nil when more=false, got resp=%v err=%v", resp, err)
	}
	if _, err := la.Next([]byte("Unexpected:"), true); err == nil {
		t.Fatal("expected error for unexpected LOGIN challenge")
	}

	if got := envelopeAddress("not an email"); got != "not an email" {
		t.Fatalf("expected raw fallback from envelopeAddress, got %q", got)
	}
	if got := envelopeAddress("Metis <noreply@metis.local>"); got != "noreply@metis.local" {
		t.Fatalf("expected parsed address from envelopeAddress, got %q", got)
	}

	cfg := (&SMTPMailer{TLSConfig: &tls.Config{MinVersion: tls.VersionTLS10, InsecureSkipVerify: true}}).clientTLSConfig("smtp.example.com")
	if cfg.ServerName != "smtp.example.com" || cfg.MinVersion < tls.VersionTLS12 || cfg.InsecureSkipVerify {
		t.Fatalf("unexpected clientTLSConfig: server=%q min=%v skipVerify=%v", cfg.ServerName, cfg.MinVersion, cfg.InsecureSkipVerify)
	}

	if err := NewSMTPMailer("missing-port", "from@example.com", "", "").Send(context.Background(), Message{To: "u@example.com", TextBody: "hi"}); err == nil {
		t.Fatal("expected invalid address error when port is missing")
	}
	badTLS := NewSMTPMailer("127.0.0.1:25", "from@example.com", "", "")
	badTLS.TLSMode = "bogus"
	if err := badTLS.Send(context.Background(), Message{To: "u@example.com", TextBody: "hi"}); err == nil {
		t.Fatal("expected error for invalid TLSMode in Send")
	}
}
