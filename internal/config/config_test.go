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
	if _, err := Load(nil, func(k string) string {
		switch k {
		case "METIS_SMTP_TLS":
			return "none"
		case "METIS_SMTP_ADDR":
			return "smtp.example.com:25"
		default:
			return ""
		}
	}, "nonexistent.env"); err == nil {
		t.Fatal("expected error for METIS_SMTP_TLS=none on non-loopback smtp_addr")
	}
	for _, lb := range []string{"localhost:1025", "127.0.0.1:1025", "[::1]:1025"} {
		if _, err := Load(nil, func(k string) string {
			switch k {
			case "METIS_SMTP_TLS":
				return "none"
			case "METIS_SMTP_ADDR":
				return lb
			default:
				return ""
			}
		}, "nonexistent.env"); err != nil {
			t.Fatalf("expected loopback %q to allow METIS_SMTP_TLS=none, got %v", lb, err)
		}
	}
}

func TestBlobS3AndAccelConfig(t *testing.T) {
	cfg, err := Load(nil, func(k string) string {
		switch k {
		case "METIS_BLOB_BACKEND":
			return "s3"
		case "METIS_BLOB_S3_ENDPOINT":
			return "https://rustfs.internal:9000"
		case "METIS_BLOB_S3_BUCKET":
			return "metis-blobs"
		case "METIS_BLOB_S3_REGION":
			return "eu-central-1"
		case "METIS_BLOB_S3_ACCESS_KEY":
			return "access-key-secret"
		case "METIS_BLOB_S3_SECRET_KEY":
			return "secret-key-supersecret"
		case "METIS_BLOB_S3_PREFIX":
			return "prod"
		case "METIS_BLOB_S3_PATH_STYLE":
			return "false"
		case "METIS_BLOB_ACCEL_HEADER":
			return "X-Accel-Redirect"
		case "METIS_BLOB_ACCEL_PREFIX":
			return "/_internal_blobs"
		default:
			return ""
		}
	}, "nonexistent.env")
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	if cfg.BlobBackend != "s3" ||
		cfg.BlobS3Endpoint != "https://rustfs.internal:9000" ||
		cfg.BlobS3Bucket != "metis-blobs" ||
		cfg.BlobS3Region != "eu-central-1" ||
		cfg.BlobS3Prefix != "prod" ||
		cfg.BlobS3PathStyle != false ||
		cfg.BlobAccelHeader != "X-Accel-Redirect" ||
		cfg.BlobAccelPrefix != "/_internal_blobs" {
		t.Fatalf("unexpected blob config: %+v", cfg)
	}

	red := cfg.Redacted()
	if red["blob_s3_access_key"] != "[REDACTED]" {
		t.Fatalf("expected blob_s3_access_key redacted, got %q", red["blob_s3_access_key"])
	}
	if red["blob_s3_secret_key"] != "[REDACTED]" {
		t.Fatalf("expected blob_s3_secret_key redacted, got %q", red["blob_s3_secret_key"])
	}
	if red["blob_s3_bucket"] != "metis-blobs" || red["blob_accel_header"] != "X-Accel-Redirect" {
		t.Fatalf("unexpected redacted blob summary: %v", red)
	}

	// Validation error cases
	badEnvs := []map[string]string{
		{"METIS_BLOB_BACKEND": "gcs"},
		{"METIS_BLOB_BACKEND": "s3"},
		{"METIS_BLOB_BACKEND": "s3", "METIS_BLOB_S3_ENDPOINT": "ftp://bad", "METIS_BLOB_S3_BUCKET": "b", "METIS_BLOB_S3_ACCESS_KEY": "ak", "METIS_BLOB_S3_SECRET_KEY": "sk"},
		{"METIS_BLOB_BACKEND": "s3", "METIS_BLOB_S3_ENDPOINT": "http://127.0.0.1:9000", "METIS_BLOB_S3_ACCESS_KEY": "ak", "METIS_BLOB_S3_SECRET_KEY": "sk"},
		{"METIS_BLOB_BACKEND": "s3", "METIS_BLOB_S3_ENDPOINT": "http://127.0.0.1:9000", "METIS_BLOB_S3_BUCKET": "b", "METIS_BLOB_S3_ACCESS_KEY": "ak"},
		{"METIS_BLOB_ACCEL_HEADER": "X Bad\r\nHeader", "METIS_BLOB_ACCEL_PREFIX": "/_internal"},
		{"METIS_BLOB_ACCEL_HEADER": "X-Accel-Redirect", "METIS_BLOB_ACCEL_PREFIX": "no-leading-slash"},
		{"METIS_BLOB_S3_PATH_STYLE": "maybe"},
	}
	for i, envMap := range badEnvs {
		if _, err := Load(nil, func(k string) string { return envMap[k] }, "nonexistent.env"); err == nil {
			t.Fatalf("case %d: expected validation error for %v", i, envMap)
		}
	}
}

func TestValkeyConfigAndRedaction(t *testing.T) {
	cfg, err := Load(nil, func(k string) string {
		switch k {
		case "METIS_VALKEY_ADDR":
			return "valkey.internal:6379"
		case "METIS_VALKEY_PASSWORD":
			return "valkey-secret-pw"
		case "METIS_VALKEY_DB":
			return "2"
		case "METIS_VALKEY_TLS":
			return "true"
		default:
			return ""
		}
	}, "nonexistent.env")
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	if cfg.ValkeyAddr != "valkey.internal:6379" ||
		cfg.ValkeyPassword != "valkey-secret-pw" ||
		cfg.ValkeyDB != 2 ||
		!cfg.ValkeyTLS {
		t.Fatalf("unexpected Valkey config: %+v", cfg)
	}

	red := cfg.Redacted()
	if red["valkey_password"] != "[REDACTED]" {
		t.Fatalf("expected valkey_password redacted, got %q", red["valkey_password"])
	}
	if red["valkey_addr"] != "valkey.internal:6379" || red["valkey_db"] != "2" || red["valkey_tls"] != "true" {
		t.Fatalf("unexpected redacted valkey fields: %v", red)
	}

	// Flag override precedence.
	cfgFlag, err := Load([]string{"--valkey-addr=127.0.0.1:6380", "--valkey-db=5", "--valkey-tls=false"}, func(k string) string {
		if k == "METIS_VALKEY_ADDR" {
			return "valkey.internal:6379"
		}
		return ""
	}, "nonexistent.env")
	if err != nil {
		t.Fatalf("Load with flags failed: %v", err)
	}
	if cfgFlag.ValkeyAddr != "127.0.0.1:6380" || cfgFlag.ValkeyDB != 5 || cfgFlag.ValkeyTLS {
		t.Fatalf("unexpected flag override valkey config: %+v", cfgFlag)
	}

	// Validation error cases.
	for _, envMap := range []map[string]string{
		{"METIS_VALKEY_DB": "-1"},
		{"METIS_VALKEY_DB": "not-an-int"},
		{"METIS_VALKEY_TLS": "not-a-bool"},
	} {
		if _, err := Load(nil, func(k string) string { return envMap[k] }, "nonexistent.env"); err == nil {
			t.Fatalf("expected error for %v", envMap)
		}
	}
}

func TestDBReadReplicaConfigAndRedaction(t *testing.T) {
	cfg, err := Load(nil, func(k string) string {
		switch k {
		case "METIS_DB_URL":
			return "postgres://metis:writerpw@pg-primary:5432/metis"
		case "METIS_DB_READ_URL":
			return "postgresql://reader:replicapw@pg-replica:5432/metis?sslmode=require"
		default:
			return ""
		}
	}, "nonexistent.env")
	if err != nil {
		t.Fatalf("Load valid postgres read replica failed: %v", err)
	}
	red := cfg.Redacted()
	if strings.Contains(red["db_read_url"], "replicapw") || !strings.Contains(red["db_read_url"], "pg-replica:5432") {
		t.Fatalf("expected db_read_url password redacted while keeping host, got %q", red["db_read_url"])
	}

	// Reject read-replica URL without postgres primary DBURL.
	if _, err := Load(nil, func(k string) string {
		if k == "METIS_DB_READ_URL" {
			return "postgres://reader:pw@pg-replica:5432/metis"
		}
		return ""
	}, "nonexistent.env"); err == nil {
		t.Fatal("expected error when METIS_DB_READ_URL is set alongside SQLite METIS_DB_URL")
	}

	// Reject non-postgres METIS_DB_READ_URL scheme.
	if _, err := Load(nil, func(k string) string {
		switch k {
		case "METIS_DB_URL":
			return "postgres://metis:pw@pg-primary:5432/metis"
		case "METIS_DB_READ_URL":
			return "sqlite:///tmp/read.db"
		default:
			return ""
		}
	}, "nonexistent.env"); err == nil {
		t.Fatal("expected error for non-postgres METIS_DB_READ_URL scheme")
	}
}
