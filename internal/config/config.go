package config

import (
	"bufio"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

type Mode string

const (
	ModeStandalone Mode = "standalone"
	ModeServer     Mode = "server"
)

type Config struct {
	Mode                          Mode          `json:"mode"`
	BaseURL                       string        `json:"base_url"`
	DataDir                       string        `json:"data_dir"`
	DBURL                         string        `json:"db_url"`
	DBReadURL                     string        `json:"-"`
	DBKey                         string        `json:"db_key"`
	Addr                          string        `json:"addr"`
	AdminAddr                     string        `json:"admin_addr"`
	TrustProxy                    bool          `json:"trust_proxy"`
	TrustedProxyCIDRs             string        `json:"trusted_proxy_cidrs"`
	LogLevel                      string        `json:"log_level"`
	MaxUploadBytes                int64         `json:"max_upload_bytes"`
	WorkspaceQuotaBytes           int64         `json:"workspace_quota_bytes"`
	SessionIdle                   time.Duration `json:"session_idle"`
	SessionAbsolute               time.Duration `json:"session_absolute"`
	SecretKey                     string        `json:"secret_key"`
	SMTPAddr                      string        `json:"smtp_addr"`
	SMTPFrom                      string        `json:"smtp_from"`
	SMTPUsername                  string        `json:"smtp_username"`
	SMTPPassword                  string        `json:"smtp_password"`
	SMTPTLS                       string        `json:"smtp_tls"` // auto, implicit, starttls, none
	Mailer                        string        `json:"mailer"`   // smtp, console, noop
	ClamAVAddr                    string        `json:"clamav_addr"`
	BackupTarget                  string        `json:"backup_target"`
	BackupEncryptionKey           string        `json:"-"`
	BackupAgeRecipient            string        `json:"backup_age_recipient"`
	OIDCIssuer                    string        `json:"oidc_issuer"`
	OIDCClientID                  string        `json:"oidc_client_id"`
	OIDCClientSecret              string        `json:"-"`
	OIDCScopes                    string        `json:"oidc_scopes"`
	OIDCGroupsClaim               string        `json:"oidc_groups_claim"`
	OIDCGroupAdmin                string        `json:"oidc_group_admin"`
	OIDCGroupUser                 string        `json:"oidc_group_user"`
	OIDCGroupGuest                string        `json:"oidc_group_guest"`
	FederationAllowPrivateNetwork bool          `json:"federation_allow_private_network"`
	BlobBackend                   string        `json:"blob_backend"`
	BlobS3Endpoint                string        `json:"blob_s3_endpoint"`
	BlobS3Bucket                  string        `json:"blob_s3_bucket"`
	BlobS3Region                  string        `json:"blob_s3_region"`
	BlobS3AccessKey               string        `json:"-"`
	BlobS3SecretKey               string        `json:"-"`
	BlobS3Prefix                  string        `json:"blob_s3_prefix"`
	BlobS3PathStyle               bool          `json:"blob_s3_path_style"`
	BlobAccelHeader               string        `json:"blob_accel_header"`
	BlobAccelPrefix               string        `json:"blob_accel_prefix"`
	ValkeyAddr                    string        `json:"valkey_addr"`
	ValkeyPassword                string        `json:"-"`
	ValkeyDB                      int           `json:"valkey_db"`
	ValkeyTLS                     bool          `json:"valkey_tls"`
	Dev                           bool          `json:"dev"`
}

// DefaultConfig returns baseline default configuration.
func DefaultConfig() Config {
	home, _ := os.UserHomeDir()
	if home == "" {
		home = "."
	}
	defaultDataDir := filepath.Join(home, ".metis")
	return Config{
		Mode:                          ModeStandalone,
		DataDir:                       defaultDataDir,
		DBURL:                         filepath.Join(defaultDataDir, "metis.db"),
		Addr:                          "127.0.0.1:8080",
		AdminAddr:                     "127.0.0.1:9090",
		TrustProxy:                    false,
		TrustedProxyCIDRs:             "127.0.0.1/32,::1/128,10.0.0.0/8,172.16.0.0/12,192.168.0.0/16",
		LogLevel:                      "info",
		MaxUploadBytes:                25 * 1024 * 1024,        // 25 MiB
		WorkspaceQuotaBytes:           10 * 1024 * 1024 * 1024, // 10 GiB
		SessionIdle:                   168 * time.Hour,         // 7 days
		SessionAbsolute:               720 * time.Hour,         // 30 days
		SMTPTLS:                       "auto",
		Mailer:                        "",
		OIDCScopes:                    "openid profile email",
		OIDCGroupsClaim:               "groups",
		OIDCGroupAdmin:                "metis_admin",
		OIDCGroupUser:                 "metis_user",
		OIDCGroupGuest:                "metis_guest",
		FederationAllowPrivateNetwork: false,
		BlobBackend:                   "local",
		BlobS3Region:                  "us-east-1",
		BlobS3PathStyle:               true,
		Dev:                           false,
	}
}

var validEnvKeys = map[string]bool{
	"METIS_MODE":                             true,
	"METIS_BASE_URL":                         true,
	"METIS_DATA_DIR":                         true,
	"METIS_DB_URL":                           true,
	"METIS_DB_READ_URL":                      true,
	"METIS_DB_KEY":                           true,
	"METIS_ADDR":                             true,
	"METIS_ADMIN_ADDR":                       true,
	"METIS_TRUST_PROXY":                      true,
	"METIS_TRUSTED_PROXY_CIDRS":              true,
	"METIS_LOG_LEVEL":                        true,
	"METIS_MAX_UPLOAD_BYTES":                 true,
	"METIS_WORKSPACE_QUOTA_BYTES":            true,
	"METIS_SESSION_IDLE":                     true,
	"METIS_SESSION_ABSOLUTE":                 true,
	"METIS_SECRET_KEY":                       true,
	"METIS_SMTP_ADDR":                        true,
	"METIS_SMTP_FROM":                        true,
	"METIS_SMTP_USERNAME":                    true,
	"METIS_SMTP_PASSWORD":                    true,
	"METIS_SMTP_TLS":                         true,
	"METIS_MAILER":                           true,
	"METIS_CLAMAV_ADDR":                      true,
	"METIS_BACKUP_TARGET":                    true,
	"METIS_BACKUP_KEY":                       true,
	"METIS_BACKUP_ENCRYPTION_KEY":            true,
	"METIS_BACKUP_AGE_RECIPIENT":             true,
	"METIS_OIDC_ISSUER":                      true,
	"METIS_OIDC_CLIENT_ID":                   true,
	"METIS_OIDC_CLIENT_SECRET":               true,
	"METIS_OIDC_SCOPES":                      true,
	"METIS_OIDC_GROUPS_CLAIM":                true,
	"METIS_OIDC_GROUP_ADMIN":                 true,
	"METIS_OIDC_GROUP_USER":                  true,
	"METIS_OIDC_GROUP_GUEST":                 true,
	"METIS_FEDERATION_ALLOW_PRIVATE_NETWORK": true,
	"METIS_BLOB_BACKEND":                     true,
	"METIS_BLOB_S3_ENDPOINT":                 true,
	"METIS_BLOB_S3_BUCKET":                   true,
	"METIS_BLOB_S3_REGION":                   true,
	"METIS_BLOB_S3_ACCESS_KEY":               true,
	"METIS_BLOB_S3_SECRET_KEY":               true,
	"METIS_BLOB_S3_PREFIX":                   true,
	"METIS_BLOB_S3_PATH_STYLE":               true,
	"METIS_BLOB_ACCEL_HEADER":                true,
	"METIS_BLOB_ACCEL_PREFIX":                true,
	"METIS_VALKEY_ADDR":                      true,
	"METIS_VALKEY_PASSWORD":                  true,
	"METIS_VALKEY_DB":                        true,
	"METIS_VALKEY_TLS":                       true,
	"METIS_DEV":                              true,
}

// Load loads configuration enforcing precedence: flag > env > metis.env > default.
// It rejects unknown keys in metis.env.
func Load(args []string, getenv func(string) string, envFilePath string) (Config, error) {
	cfg := DefaultConfig()

	if getenv == nil {
		getenv = os.Getenv
	}

	flagValues, err := parseFlags(args)
	if err != nil {
		return cfg, err
	}

	if envFilePath == "" {
		if fp, ok := flagValues["config"]; ok && fp != "" {
			envFilePath = fp
		} else {
			envFilePath = "metis.env"
		}
	}

	envFileValues := make(map[string]string)
	if fileExists(envFilePath) {
		// #nosec G304 -- env file path comes from the operator --config flag or the metis.env default
		f, err := os.Open(envFilePath)
		if err != nil {
			return cfg, fmt.Errorf("failed to open env file %s: %w", envFilePath, err)
		}
		defer f.Close()

		scanner := bufio.NewScanner(f)
		lineNo := 0
		for scanner.Scan() {
			lineNo++
			line := strings.TrimSpace(scanner.Text())
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			parts := strings.SplitN(line, "=", 2)
			if len(parts) != 2 {
				return cfg, fmt.Errorf("invalid line %d in %s: missing '='", lineNo, envFilePath)
			}
			k := strings.TrimSpace(parts[0])
			v := strings.TrimSpace(parts[1])
			if (strings.HasPrefix(v, `"`) && strings.HasSuffix(v, `"`)) || (strings.HasPrefix(v, `'`) && strings.HasSuffix(v, `'`)) {
				if len(v) >= 2 {
					v = v[1 : len(v)-1]
				}
			}
			if !validEnvKeys[k] {
				return cfg, fmt.Errorf("unknown key in %s: %s", envFilePath, k)
			}
			envFileValues[k] = v
		}
		if err := scanner.Err(); err != nil {
			return cfg, fmt.Errorf("error reading %s: %w", envFilePath, err)
		}
	}

	resolveRaw := func(flagKey, envKey string) (string, bool) {
		if val, ok := flagValues[flagKey]; ok && val != "" {
			return val, true
		}
		if val := getenv(envKey); val != "" {
			return val, true
		}
		if val, ok := envFileValues[envKey]; ok && val != "" {
			return val, true
		}
		return "", false
	}

	resolveString := func(flagKey string, target *string, envKey string) {
		if val, ok := resolveRaw(flagKey, envKey); ok {
			*target = val
		}
	}

	resolveBool := func(flagKey string, target *bool, envKey string) error {
		val, ok := resolveRaw(flagKey, envKey)
		if !ok {
			return nil
		}
		parsed, err := parseBool(val)
		if err != nil {
			return fmt.Errorf("invalid boolean for %s: %w", envKey, err)
		}
		*target = parsed
		return nil
	}

	resolveInt64 := func(flagKey string, target *int64, envKey string) error {
		val, ok := resolveRaw(flagKey, envKey)
		if !ok {
			return nil
		}
		parsed, err := strconv.ParseInt(val, 10, 64)
		if err != nil {
			return fmt.Errorf("invalid integer for %s: %w", envKey, err)
		}
		*target = parsed
		return nil
	}

	resolveDuration := func(flagKey string, target *time.Duration, envKey string) error {
		val, ok := resolveRaw(flagKey, envKey)
		if !ok {
			return nil
		}
		parsed, err := time.ParseDuration(val)
		if err != nil {
			return fmt.Errorf("invalid duration for %s: %w", envKey, err)
		}
		*target = parsed
		return nil
	}

	var modeStr string
	resolveString("mode", &modeStr, "METIS_MODE")
	if modeStr != "" {
		cfg.Mode = Mode(modeStr)
	}

	resolveString("base-url", &cfg.BaseURL, "METIS_BASE_URL")
	resolveString("data-dir", &cfg.DataDir, "METIS_DATA_DIR")
	resolveString("db-url", &cfg.DBURL, "METIS_DB_URL")
	resolveString("db-read-url", &cfg.DBReadURL, "METIS_DB_READ_URL")
	resolveString("db-key", &cfg.DBKey, "METIS_DB_KEY")
	resolveString("addr", &cfg.Addr, "METIS_ADDR")
	resolveString("admin-addr", &cfg.AdminAddr, "METIS_ADMIN_ADDR")
	if err := resolveBool("trust-proxy", &cfg.TrustProxy, "METIS_TRUST_PROXY"); err != nil {
		return cfg, err
	}
	resolveString("log-level", &cfg.LogLevel, "METIS_LOG_LEVEL")
	resolveString("trusted-proxy-cidrs", &cfg.TrustedProxyCIDRs, "METIS_TRUSTED_PROXY_CIDRS")
	if err := resolveInt64("max-upload-bytes", &cfg.MaxUploadBytes, "METIS_MAX_UPLOAD_BYTES"); err != nil {
		return cfg, err
	}
	if err := resolveInt64("workspace-quota-bytes", &cfg.WorkspaceQuotaBytes, "METIS_WORKSPACE_QUOTA_BYTES"); err != nil {
		return cfg, err
	}
	if err := resolveDuration("session-idle", &cfg.SessionIdle, "METIS_SESSION_IDLE"); err != nil {
		return cfg, err
	}
	if err := resolveDuration("session-absolute", &cfg.SessionAbsolute, "METIS_SESSION_ABSOLUTE"); err != nil {
		return cfg, err
	}
	resolveString("secret-key", &cfg.SecretKey, "METIS_SECRET_KEY")
	resolveString("smtp-addr", &cfg.SMTPAddr, "METIS_SMTP_ADDR")
	resolveString("smtp-from", &cfg.SMTPFrom, "METIS_SMTP_FROM")
	resolveString("smtp-username", &cfg.SMTPUsername, "METIS_SMTP_USERNAME")
	resolveString("smtp-password", &cfg.SMTPPassword, "METIS_SMTP_PASSWORD")
	resolveString("smtp-tls", &cfg.SMTPTLS, "METIS_SMTP_TLS")
	resolveString("mailer", &cfg.Mailer, "METIS_MAILER")
	resolveString("clamav-addr", &cfg.ClamAVAddr, "METIS_CLAMAV_ADDR")
	resolveString("backup-target", &cfg.BackupTarget, "METIS_BACKUP_TARGET")
	resolveString("backup-encryption-key", &cfg.BackupEncryptionKey, "METIS_BACKUP_ENCRYPTION_KEY")
	if strings.TrimSpace(cfg.BackupEncryptionKey) == "" {
		resolveString("backup-key", &cfg.BackupEncryptionKey, "METIS_BACKUP_KEY")
	}
	resolveString("backup-age-recipient", &cfg.BackupAgeRecipient, "METIS_BACKUP_AGE_RECIPIENT")
	resolveString("oidc-issuer", &cfg.OIDCIssuer, "METIS_OIDC_ISSUER")
	resolveString("oidc-client-id", &cfg.OIDCClientID, "METIS_OIDC_CLIENT_ID")
	resolveString("oidc-client-secret", &cfg.OIDCClientSecret, "METIS_OIDC_CLIENT_SECRET")
	resolveString("oidc-scopes", &cfg.OIDCScopes, "METIS_OIDC_SCOPES")
	resolveString("oidc-groups-claim", &cfg.OIDCGroupsClaim, "METIS_OIDC_GROUPS_CLAIM")
	resolveString("oidc-group-admin", &cfg.OIDCGroupAdmin, "METIS_OIDC_GROUP_ADMIN")
	resolveString("oidc-group-user", &cfg.OIDCGroupUser, "METIS_OIDC_GROUP_USER")
	resolveString("oidc-group-guest", &cfg.OIDCGroupGuest, "METIS_OIDC_GROUP_GUEST")
	if err := resolveBool("federation-allow-private-network", &cfg.FederationAllowPrivateNetwork, "METIS_FEDERATION_ALLOW_PRIVATE_NETWORK"); err != nil {
		return cfg, err
	}
	resolveString("blob-backend", &cfg.BlobBackend, "METIS_BLOB_BACKEND")
	resolveString("blob-s3-endpoint", &cfg.BlobS3Endpoint, "METIS_BLOB_S3_ENDPOINT")
	resolveString("blob-s3-bucket", &cfg.BlobS3Bucket, "METIS_BLOB_S3_BUCKET")
	resolveString("blob-s3-region", &cfg.BlobS3Region, "METIS_BLOB_S3_REGION")
	resolveString("blob-s3-access-key", &cfg.BlobS3AccessKey, "METIS_BLOB_S3_ACCESS_KEY")
	resolveString("blob-s3-secret-key", &cfg.BlobS3SecretKey, "METIS_BLOB_S3_SECRET_KEY") //gitleaks:allow
	resolveString("blob-s3-prefix", &cfg.BlobS3Prefix, "METIS_BLOB_S3_PREFIX")
	if err := resolveBool("blob-s3-path-style", &cfg.BlobS3PathStyle, "METIS_BLOB_S3_PATH_STYLE"); err != nil {
		return cfg, err
	}
	resolveString("blob-accel-header", &cfg.BlobAccelHeader, "METIS_BLOB_ACCEL_HEADER")
	resolveString("blob-accel-prefix", &cfg.BlobAccelPrefix, "METIS_BLOB_ACCEL_PREFIX")
	resolveString("valkey-addr", &cfg.ValkeyAddr, "METIS_VALKEY_ADDR")
	resolveString("valkey-password", &cfg.ValkeyPassword, "METIS_VALKEY_PASSWORD")
	if rawValkeyDB, ok := resolveRaw("valkey-db", "METIS_VALKEY_DB"); ok {
		parsed, perr := strconv.Atoi(strings.TrimSpace(rawValkeyDB))
		if perr != nil {
			return cfg, fmt.Errorf("invalid integer for METIS_VALKEY_DB: %w", perr)
		}
		cfg.ValkeyDB = parsed
	}
	if err := resolveBool("valkey-tls", &cfg.ValkeyTLS, "METIS_VALKEY_TLS"); err != nil {
		return cfg, err
	}
	if err := resolveBool("dev", &cfg.Dev, "METIS_DEV"); err != nil {
		return cfg, err
	}

	// Adjust DBURL if DataDir changed and DBURL wasn't explicitly set.
	if _, dbExplicit := resolveRaw("db-url", "METIS_DB_URL"); !dbExplicit && cfg.DataDir != "" {
		cfg.DBURL = filepath.Join(cfg.DataDir, "metis.db")
	}

	return cfg, cfg.Validate()
}

// DBPath returns the filesystem path for SQLite DBURL values (supporting optional "sqlite:" prefix).
func (c Config) DBPath() string {
	trimmed := strings.TrimSpace(c.DBURL)
	lower := strings.ToLower(trimmed)
	if strings.HasPrefix(lower, "postgres://") || strings.HasPrefix(lower, "postgresql://") {
		return trimmed
	}
	p := strings.TrimPrefix(trimmed, "sqlite:")
	if idx := strings.IndexByte(p, '?'); idx != -1 {
		p = p[:idx]
	}
	return p
}

// Validate checks configuration invariants for standalone and server modes.
func (c *Config) Validate() error {
	if c.Mode != ModeStandalone && c.Mode != ModeServer {
		return fmt.Errorf("invalid mode: %s (must be standalone or server)", c.Mode)
	}

	switch strings.ToLower(c.LogLevel) {
	case "", "debug", "info", "warn", "error":
		if c.LogLevel == "" {
			c.LogLevel = "info"
		}
	default:
		return fmt.Errorf("invalid log_level: %s", c.LogLevel)
	}

	if err := validateSMTPTLS(c.SMTPTLS, c.SMTPAddr); err != nil {
		return err
	}
	if err := c.validateBlobConfig(); err != nil {
		return err
	}
	if err := c.validateDBReadURL(); err != nil {
		return err
	}
	if c.ValkeyDB < 0 {
		return fmt.Errorf("invalid valkey_db: %d (must be >= 0)", c.ValkeyDB)
	}
	c.BackupEncryptionKey = strings.TrimSpace(c.BackupEncryptionKey)
	if c.BackupEncryptionKey != "" {
		if err := ValidateBackupKey(c.BackupEncryptionKey); err != nil {
			return err
		}
	}

	if c.Mode == ModeStandalone {
		if c.SecretKey == "" {
			b := make([]byte, 32)
			_, _ = rand.Read(b)
			c.SecretKey = hex.EncodeToString(b)
		}
		if c.Mailer == "" {
			c.Mailer = "noop"
		}
		if c.DataDir == "" {
			home, _ := os.UserHomeDir()
			if home == "" {
				home = "."
			}
			c.DataDir = filepath.Join(home, ".metis")
		}
		if c.DBURL == "" {
			c.DBURL = filepath.Join(c.DataDir, "metis.db")
		}
		return validateMailerName(c.Mailer)
	}

	// Server mode defaults and validation
	if c.Mailer == "" {
		if c.Dev {
			c.Mailer = "console"
		} else {
			c.Mailer = "smtp"
		}
	}
	if err := validateMailerName(c.Mailer); err != nil {
		return err
	}

	if !c.Dev {
		if c.BaseURL == "" {
			return errors.New("base_url is required in server mode")
		}
		u, err := url.Parse(c.BaseURL)
		if err != nil || u.Scheme == "" || u.Host == "" {
			return fmt.Errorf("invalid base_url: %q", c.BaseURL)
		}
		if c.DataDir == "" {
			return errors.New("data_dir is required in server mode")
		}
		if c.DBURL == "" {
			return errors.New("db_url is required in server mode")
		}
		if len(c.SecretKey) < 32 {
			return errors.New("secret_key must be at least 32 bytes in server mode")
		}
		if c.Mailer != "smtp" {
			return fmt.Errorf("mailer %q is not allowed in production server mode (METIS_DEV=0); configure smtp or enable METIS_DEV=1 for local development", c.Mailer)
		}
		if c.SMTPAddr == "" || c.SMTPFrom == "" {
			return errors.New("smtp_addr and smtp_from are required when mailer is smtp")
		}
		if strings.TrimSpace(c.OIDCIssuer) == "" || strings.TrimSpace(c.OIDCClientID) == "" {
			return errors.New("oidc_issuer and oidc_client_id are required in production server mode")
		}
		ou, err := url.Parse(strings.TrimSpace(c.OIDCIssuer))
		if err != nil || (ou.Scheme != "http" && ou.Scheme != "https") || ou.Host == "" {
			return fmt.Errorf("invalid oidc_issuer: %q", c.OIDCIssuer)
		}
	} else {
		if c.SecretKey == "" {
			b := make([]byte, 32)
			_, _ = rand.Read(b)
			c.SecretKey = hex.EncodeToString(b)
		}
	}

	return nil
}

func validateMailerName(m string) error {
	switch m {
	case "smtp", "console", "noop":
		return nil
	default:
		return fmt.Errorf("invalid mailer: %s (must be smtp, console, or noop)", m)
	}
}

func validateSMTPTLS(v, smtpAddr string) error {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "", "auto", "implicit", "tls", "smtps", "starttls":
		return nil
	case "none", "plain":
		if strings.TrimSpace(smtpAddr) != "" && !isLoopbackSMTPAddr(smtpAddr) {
			return fmt.Errorf("invalid smtp_tls=%q for non-loopback smtp_addr %q (none is allowed only for localhost, 127.0.0.1, or ::1)", v, smtpAddr)
		}
		return nil
	default:
		return fmt.Errorf("invalid smtp_tls: %s (must be auto, implicit, starttls, or none)", v)
	}
}

func isLoopbackSMTPAddr(addr string) bool {
	trimmed := strings.TrimSpace(addr)
	if trimmed == "" {
		return false
	}
	host := trimmed
	if h, _, err := net.SplitHostPort(trimmed); err == nil {
		host = h
	}
	h := strings.Trim(strings.ToLower(strings.TrimSpace(host)), "[]")
	if h == "localhost" {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

func (c *Config) validateBlobConfig() error {
	backend := strings.ToLower(strings.TrimSpace(c.BlobBackend))
	if backend == "" {
		backend = "local"
	}
	c.BlobBackend = backend

	if strings.TrimSpace(c.BlobS3Region) == "" {
		c.BlobS3Region = "us-east-1"
	}

	switch backend {
	case "local":
	case "s3":
		rawEP := strings.TrimSpace(c.BlobS3Endpoint)
		u, err := url.Parse(rawEP)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return fmt.Errorf("invalid blob_s3_endpoint: %q", c.BlobS3Endpoint)
		}
		if strings.TrimSpace(c.BlobS3Bucket) == "" {
			return errors.New("blob_s3_bucket is required when blob_backend is s3")
		}
		if strings.TrimSpace(c.BlobS3AccessKey) == "" || c.BlobS3SecretKey == "" {
			return errors.New("blob_s3_access_key and blob_s3_secret_key are required when blob_backend is s3")
		}
	default:
		return fmt.Errorf("invalid blob_backend: %s (must be local or s3)", c.BlobBackend)
	}

	if strings.ContainsAny(c.BlobAccelHeader, "\r\n \t:") {
		return fmt.Errorf("invalid blob_accel_header: %q", c.BlobAccelHeader)
	}
	c.BlobAccelHeader = strings.TrimSpace(c.BlobAccelHeader)
	c.BlobAccelPrefix = strings.TrimSpace(c.BlobAccelPrefix)
	if strings.ContainsAny(c.BlobAccelPrefix, "\r\n \t") {
		return fmt.Errorf("invalid blob_accel_prefix: %q", c.BlobAccelPrefix)
	}
	if c.BlobAccelHeader != "" {
		if !strings.HasPrefix(c.BlobAccelPrefix, "/") {
			return errors.New("blob_accel_prefix must start with '/' when blob_accel_header is set")
		}
	}
	return nil
}

func isPostgresURL(raw string) bool {
	lower := strings.ToLower(strings.TrimSpace(raw))
	return strings.HasPrefix(lower, "postgres://") || strings.HasPrefix(lower, "postgresql://")
}

func (c *Config) validateDBReadURL() error {
	c.DBReadURL = strings.TrimSpace(c.DBReadURL)
	if c.DBReadURL == "" {
		return nil
	}
	if !isPostgresURL(c.DBReadURL) {
		return fmt.Errorf("invalid db_read_url: must use postgres:// or postgresql:// scheme")
	}
	if !isPostgresURL(c.DBURL) {
		return errors.New("db_read_url requires db_url to use postgres:// or postgresql://")
	}
	return nil
}

// Redacted returns a copy of the configuration with sensitive values masked.
func (c Config) Redacted() map[string]string {
	dbURLRedacted := redactDBURL(c.DBURL)
	dbReadURLRedacted := redactDBURL(c.DBReadURL)

	secretMask := ""
	if c.SecretKey != "" {
		secretMask = "[REDACTED]"
	}
	smtpPassMask := ""
	if c.SMTPPassword != "" {
		smtpPassMask = "[REDACTED]"
	}
	dbKeyMask := ""
	if c.DBKey != "" {
		dbKeyMask = "[REDACTED]"
	}

	backupEncKeyMask := ""
	if c.BackupEncryptionKey != "" {
		backupEncKeyMask = "[REDACTED]"
	}
	oidcSecretMask := ""
	if c.OIDCClientSecret != "" {
		oidcSecretMask = "[REDACTED]"
	}
	blobS3AccessMask := ""
	if c.BlobS3AccessKey != "" {
		blobS3AccessMask = "[REDACTED]"
	}
	blobS3SecretMask := ""
	if c.BlobS3SecretKey != "" {
		blobS3SecretMask = "[REDACTED]"
	}
	valkeyPassMask := ""
	if c.ValkeyPassword != "" {
		valkeyPassMask = "[REDACTED]"
	}

	return map[string]string{
		"mode":                             string(c.Mode),
		"base_url":                         c.BaseURL,
		"data_dir":                         c.DataDir,
		"db_url":                           dbURLRedacted,
		"db_read_url":                      dbReadURLRedacted,
		"db_key":                           dbKeyMask,
		"addr":                             c.Addr,
		"admin_addr":                       c.AdminAddr,
		"trust_proxy":                      fmt.Sprintf("%t", c.TrustProxy),
		"log_level":                        c.LogLevel,
		"max_upload_bytes":                 fmt.Sprintf("%d", c.MaxUploadBytes),
		"workspace_quota_bytes":            fmt.Sprintf("%d", c.WorkspaceQuotaBytes),
		"session_idle":                     c.SessionIdle.String(),
		"session_absolute":                 c.SessionAbsolute.String(),
		"secret_key":                       secretMask,
		"smtp_addr":                        c.SMTPAddr,
		"smtp_from":                        c.SMTPFrom,
		"smtp_username":                    c.SMTPUsername,
		"smtp_password":                    smtpPassMask,
		"smtp_tls":                         c.SMTPTLS,
		"mailer":                           c.Mailer,
		"clamav_addr":                      c.ClamAVAddr,
		"backup_target":                    c.BackupTarget,
		"backup_encryption_key":            backupEncKeyMask,
		"backup_age_recipient":             c.BackupAgeRecipient,
		"oidc_issuer":                      c.OIDCIssuer,
		"oidc_client_id":                   c.OIDCClientID,
		"oidc_client_secret":               oidcSecretMask,
		"oidc_scopes":                      c.OIDCScopes,
		"oidc_groups_claim":                c.OIDCGroupsClaim,
		"oidc_group_admin":                 c.OIDCGroupAdmin,
		"oidc_group_user":                  c.OIDCGroupUser,
		"oidc_group_guest":                 c.OIDCGroupGuest,
		"federation_allow_private_network": fmt.Sprintf("%t", c.FederationAllowPrivateNetwork),
		"blob_backend":                     c.BlobBackend,
		"blob_s3_endpoint":                 c.BlobS3Endpoint,
		"blob_s3_bucket":                   c.BlobS3Bucket,
		"blob_s3_region":                   c.BlobS3Region,
		"blob_s3_access_key":               blobS3AccessMask,
		"blob_s3_secret_key":               blobS3SecretMask, //gitleaks:allow
		"blob_s3_prefix":                   c.BlobS3Prefix,
		"blob_s3_path_style":               fmt.Sprintf("%t", c.BlobS3PathStyle),
		"blob_accel_header":                c.BlobAccelHeader,
		"blob_accel_prefix":                c.BlobAccelPrefix,
		"valkey_addr":                      c.ValkeyAddr,
		"valkey_password":                  valkeyPassMask,
		"valkey_db":                        fmt.Sprintf("%d", c.ValkeyDB),
		"valkey_tls":                       fmt.Sprintf("%t", c.ValkeyTLS),
		"dev":                              fmt.Sprintf("%t", c.Dev),
	}
}

func redactDBURL(raw string) string {
	if raw == "" {
		return ""
	}
	if strings.Contains(raw, "://") {
		if u, err := url.Parse(raw); err == nil && u.User != nil {
			if _, hasPass := u.User.Password(); hasPass {
				u.User = url.UserPassword(u.User.Username(), "REDACTED")
				return u.String()
			}
		}
	}
	if strings.Contains(raw, "password=") {
		parts := strings.Split(raw, " ")
		for i, p := range parts {
			if strings.HasPrefix(p, "password=") {
				parts[i] = "password=REDACTED"
			}
		}
		return strings.Join(parts, " ")
	}
	return raw
}

func parseBool(s string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "1", "true", "yes", "on":
		return true, nil
	case "0", "false", "no", "off":
		return false, nil
	default:
		return false, fmt.Errorf("unexpected value %q", s)
	}
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

func parseFlags(args []string) (map[string]string, error) {
	res := make(map[string]string)
	for i := 0; i < len(args); i++ {
		arg := args[i]
		var name string
		if strings.HasPrefix(arg, "--") {
			name = arg[2:]
		} else if strings.HasPrefix(arg, "-") && len(arg) > 1 {
			name = arg[1:]
		} else {
			continue
		}
		if strings.Contains(name, "=") {
			parts := strings.SplitN(name, "=", 2)
			res[parts[0]] = parts[1]
		} else if i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
			res[name] = args[i+1]
			i++
		} else {
			res[name] = "true"
		}
	}
	return res, nil
}

// NormalizeBackupKey trims leading/trailing whitespace once and validates that the
// backup encryption key decodes to 32 bytes (64 hex chars or 43/44 base64 chars) or
// is at least 32 non-trivial bytes with sufficient distinct-byte entropy.
func NormalizeBackupKey(raw string) ([]byte, string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, "", errors.New("backup encryption key is required")
	}
	var decoded []byte
	switch {
	case len(trimmed) == 64:
		if b, err := hex.DecodeString(trimmed); err == nil && len(b) == 32 {
			decoded = b
		}
	case len(trimmed) == 43 || len(trimmed) == 44:
		for _, enc := range []*base64.Encoding{
			base64.StdEncoding,
			base64.RawStdEncoding,
			base64.URLEncoding,
			base64.RawURLEncoding,
		} {
			if b, err := enc.DecodeString(trimmed); err == nil && len(b) == 32 {
				decoded = b
				break
			}
		}
	}
	if decoded == nil {
		if len(trimmed) < 32 {
			return nil, "", errors.New("backup encryption key must decode to 32 bytes (64 hex or 44 base64 chars) or be at least 32 bytes")
		}
		decoded = []byte(trimmed)
	}
	if !hasSufficientKeyEntropy(decoded) {
		return nil, "", errors.New("backup encryption key has insufficient entropy (must not be repeated/trivial bytes)")
	}
	return decoded, trimmed, nil
}

// ValidateBackupKey reports whether raw is a valid, non-trivial backup encryption key.
func ValidateBackupKey(raw string) error {
	_, _, err := NormalizeBackupKey(raw)
	return err
}

func hasSufficientKeyEntropy(b []byte) bool {
	var seen [256]bool
	distinct := 0
	for _, v := range b {
		if !seen[v] {
			seen[v] = true
			distinct++
			if distinct >= 8 {
				return true
			}
		}
	}
	return false
}
