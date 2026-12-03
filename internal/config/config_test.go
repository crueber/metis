package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDefaultAndStandaloneConfig(t *testing.T) {
	cfg, err := Load(nil, func(string) string { return "" }, "nonexistent.env")
	if err != nil {
		t.Fatalf("unexpected error loading default config: %v", err)
	}

	if cfg.Mode != ModeStandalone {
		t.Errorf("expected standalone mode by default, got %s", cfg.Mode)
	}
	if cfg.SecretKey == "" {
		t.Error("expected standalone mode to auto-generate secret key")
	}
	if cfg.Mailer != "noop" {
		t.Errorf("expected noop mailer in standalone mode, got %s", cfg.Mailer)
	}
	if cfg.Addr != "127.0.0.1:8080" || cfg.AdminAddr != "127.0.0.1:9090" {
		t.Errorf("unexpected default addrs: %s / %s", cfg.Addr, cfg.AdminAddr)
	}
}

func TestPrecedenceFlagEnvFileDefault(t *testing.T) {
	tmpDir := t.TempDir()
	envPath := filepath.Join(tmpDir, "metis.env")

	validEnv := strings.Join([]string{
		"METIS_MODE=server",
		"METIS_BASE_URL=https://file.example.com",
		"METIS_DATA_DIR=" + tmpDir,
		"METIS_DB_URL=sqlite:" + filepath.Join(tmpDir, "metis.db"),
		"METIS_SECRET_KEY=0123456789abcdef0123456789abcdef",
		"METIS_MAILER=smtp",
		"METIS_SMTP_ADDR=smtp.file.local:587",
		"METIS_SMTP_FROM=file@example.com",
		"METIS_OIDC_ISSUER=https://passage.file.local",
		"METIS_OIDC_CLIENT_ID=metis-file",
	}, "\n") + "\n"
	if err := os.WriteFile(envPath, []byte(validEnv), 0644); err != nil {
		t.Fatal(err)
	}

	// Env overrides file
	envMap := map[string]string{
		"METIS_BASE_URL": "https://env.example.com",
	}
	cfg, err := Load(nil, func(k string) string { return envMap[k] }, envPath)
	if err != nil {
		t.Fatalf("unexpected error loading config: %v", err)
	}
	if cfg.BaseURL != "https://env.example.com" {
		t.Errorf("expected env to override file, got %s", cfg.BaseURL)
	}
	if cfg.DBPath() != filepath.Join(tmpDir, "metis.db") {
		t.Errorf("unexpected DBPath: %s", cfg.DBPath())
	}

	// Flag overrides env and file
	args := []string{"--base-url=https://flag.example.com"}
	cfg, err = Load(args, func(k string) string { return envMap[k] }, envPath)
	if err != nil {
		t.Fatalf("unexpected error loading config with flag: %v", err)
	}
	if cfg.BaseURL != "https://flag.example.com" {
		t.Errorf("expected flag to override env, got %s", cfg.BaseURL)
	}
}

func TestUnknownKeyInEnvFileRejected(t *testing.T) {
	tmpDir := t.TempDir()
	envPath := filepath.Join(tmpDir, "metis.env")

	if err := os.WriteFile(envPath, []byte("METIS_UNKNOWN_KEY=foo\n"), 0644); err != nil {
		t.Fatal(err)
	}

	if _, err := Load(nil, func(string) string { return "" }, envPath); err == nil {
		t.Error("expected error for unknown key in metis.env, got nil")
	}
}

func TestServerModeValidation(t *testing.T) {
	tmpDir := t.TempDir()

	// Missing base_url in prod server mode
	cfg := Config{
		Mode:      ModeServer,
		DataDir:   tmpDir,
		DBURL:     "sqlite.db",
		SecretKey: "0123456789abcdef0123456789abcdef",
		Mailer:    "console",
		Dev:       false,
	}
	if err := cfg.Validate(); err == nil {
		t.Error("expected validation error for missing base_url in server mode")
	}

	// Short secret key
	cfg = Config{
		Mode:      ModeServer,
		BaseURL:   "https://metis.example.com",
		DataDir:   tmpDir,
		DBURL:     "sqlite.db",
		SecretKey: "too-short",
		Mailer:    "console",
		Dev:       false,
	}
	if err := cfg.Validate(); err == nil {
		t.Error("expected validation error for short secret_key")
	}

	// Default prod server mailer is smtp and requires SMTPAddr & SMTPFrom
	cfg = Config{
		Mode:      ModeServer,
		BaseURL:   "https://metis.example.com",
		DataDir:   tmpDir,
		DBURL:     "sqlite.db",
		SecretKey: "0123456789abcdef0123456789abcdef",
		Dev:       false,
	}
	if err := cfg.Validate(); err == nil {
		t.Error("expected validation error for missing SMTP settings when mailer defaults to smtp")
	}

	// Valid prod server with SMTP + OIDC
	cfg.SMTPAddr = "smtp.example.com:587"
	cfg.SMTPFrom = "noreply@example.com"
	if err := cfg.Validate(); err == nil {
		t.Error("expected validation error for missing oidc_issuer/oidc_client_id in prod server mode")
	}
	cfg.OIDCIssuer = "not a url"
	cfg.OIDCClientID = "metis-prod"
	if err := cfg.Validate(); err == nil {
		t.Error("expected validation error for invalid oidc_issuer")
	}
	cfg.OIDCIssuer = "https://passage.example.com"
	if err := cfg.Validate(); err != nil {
		t.Errorf("expected valid prod server config, got %v", err)
	}
}

func TestRedacted(t *testing.T) {
	cfg := Config{
		Mode:         ModeServer,
		BaseURL:      "https://metis.example.com",
		DBURL:        "postgres://metis:supersecret@db.internal:5432/metis",
		DBKey:        "dbkey-123",
		SecretKey:    "0123456789abcdef0123456789abcdef",
		SMTPPassword: "smtp-password",
	}
	red := cfg.Redacted()
	if red["secret_key"] != "[REDACTED]" {
		t.Errorf("expected redacted secret_key, got %q", red["secret_key"])
	}
	if red["smtp_password"] != "[REDACTED]" {
		t.Errorf("expected redacted smtp_password, got %q", red["smtp_password"])
	}
	if red["db_key"] != "[REDACTED]" {
		t.Errorf("expected redacted db_key, got %q", red["db_key"])
	}
	if strings.Contains(red["db_url"], "supersecret") {
		t.Errorf("expected db_url password to be redacted, got %q", red["db_url"])
	}
}

func TestOIDCAndFederationConfig(t *testing.T) {
	cfg, err := Load(nil, func(k string) string {
		switch k {
		case "METIS_OIDC_ISSUER":
			return "https://passage.example.org"
		case "METIS_OIDC_CLIENT_ID":
			return "metis-app"
		case "METIS_OIDC_CLIENT_SECRET":
			return "super-secret-oidc"
		case "METIS_FEDERATION_ALLOW_PRIVATE_NETWORK":
			return "true"
		default:
			return ""
		}
	}, "nonexistent.env")
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	if cfg.OIDCIssuer != "https://passage.example.org" || cfg.OIDCClientID != "metis-app" {
		t.Fatalf("unexpected OIDC config: %+v", cfg)
	}
	if cfg.OIDCScopes != "openid profile email" || cfg.OIDCGroupsClaim != "groups" ||
		cfg.OIDCGroupAdmin != "metis_admin" || cfg.OIDCGroupUser != "metis_user" || cfg.OIDCGroupGuest != "metis_guest" {
		t.Fatalf("unexpected OIDC defaults: %+v", cfg)
	}
	if !cfg.FederationAllowPrivateNetwork {
		t.Fatal("expected FederationAllowPrivateNetwork=true")
	}

	red := cfg.Redacted()
	if red["oidc_client_secret"] != "[REDACTED]" {
		t.Fatalf("expected oidc_client_secret redacted, got %q", red["oidc_client_secret"])
	}
	if red["oidc_issuer"] != "https://passage.example.org" {
		t.Fatalf("unexpected redacted oidc_issuer: %q", red["oidc_issuer"])
	}

	if _, err := Load(nil, func(k string) string {
		if k == "METIS_FEDERATION_ALLOW_PRIVATE_NETWORK" {
			return "not-a-bool"
		}
		return ""
	}, "nonexistent.env"); err == nil {
		t.Fatal("expected error for invalid METIS_FEDERATION_ALLOW_PRIVATE_NETWORK")
	}
}

func TestSMTPTLSConfig(t *testing.T) {
	for _, mode := range []string{"auto", "implicit", "starttls", "none"} {
		cfg, err := Load(nil, func(k string) string {
			if k == "METIS_SMTP_TLS" {
				return mode
			}
			return ""
		}, "nonexistent.env")
		if err != nil {
			t.Fatalf("Load with METIS_SMTP_TLS=%q failed: %v", mode, err)
		}
		if cfg.SMTPTLS != mode {
			t.Fatalf("SMTPTLS = %q, want %q", cfg.SMTPTLS, mode)
		}
		if red := cfg.Redacted(); red["smtp_tls"] != mode {
			t.Fatalf("Redacted()[smtp_tls] = %q, want %q", red["smtp_tls"], mode)
		}
	}
	if _, err := Load(nil, func(k string) string {
		if k == "METIS_SMTP_TLS" {
			return "invalid-mode"
		}
		return ""
	}, "nonexistent.env"); err == nil {
		t.Fatal("expected error for invalid METIS_SMTP_TLS")
	}
}
