package config

import (
	"encoding/base64"
	"encoding/hex"
	"strings"
	"testing"
)

func TestBackupKeyNormalizationValidationAndNonFallback(t *testing.T) {
	rawKey := make([]byte, 32)
	for i := range rawKey {
		rawKey[i] = byte(i + 1)
	}
	hexKey := hex.EncodeToString(rawKey)
	b64Key := base64.StdEncoding.EncodeToString(rawKey)

	// 1. METIS_BACKUP_KEY is accepted and whitespace/newlines are normalized once.
	cfgHex, err := Load(nil, func(k string) string {
		if k == "METIS_BACKUP_KEY" {
			return "  " + hexKey + "\n"
		}
		return ""
	}, "nonexistent.env")
	if err != nil {
		t.Fatalf("Load with hex METIS_BACKUP_KEY failed: %v", err)
	}
	if cfgHex.BackupEncryptionKey != hexKey {
		t.Fatalf("BackupEncryptionKey not normalized: got %q, want %q", cfgHex.BackupEncryptionKey, hexKey)
	}

	// 2. Base64 32-byte key accepted via METIS_BACKUP_ENCRYPTION_KEY.
	cfgB64, err := Load(nil, func(k string) string {
		if k == "METIS_BACKUP_ENCRYPTION_KEY" {
			return b64Key + "\r\n"
		}
		return ""
	}, "nonexistent.env")
	if err != nil {
		t.Fatalf("Load with base64 METIS_BACKUP_ENCRYPTION_KEY failed: %v", err)
	}
	if cfgB64.BackupEncryptionKey != b64Key {
		t.Fatalf("BackupEncryptionKey base64 not normalized: got %q, want %q", cfgB64.BackupEncryptionKey, b64Key)
	}

	// 3. METIS_SECRET_KEY never silently populates BackupEncryptionKey.
	cfgOnlySecret, err := Load(nil, func(k string) string {
		if k == "METIS_SECRET_KEY" {
			return hexKey
		}
		return ""
	}, "nonexistent.env")
	if err != nil {
		t.Fatalf("Load with METIS_SECRET_KEY failed: %v", err)
	}
	if cfgOnlySecret.BackupEncryptionKey != "" {
		t.Fatalf("BackupEncryptionKey must not fall back to SecretKey, got %q", cfgOnlySecret.BackupEncryptionKey)
	}

	// 4. Short or low-entropy keys fail validation.
	for _, bad := range []string{
		"short-key",
		strings.Repeat("a", 32),
		strings.Repeat("00", 32),
		strings.Repeat("ab", 16),
	} {
		if _, err := Load(nil, func(k string) string {
			if k == "METIS_BACKUP_KEY" {
				return bad
			}
			return ""
		}, "nonexistent.env"); err == nil {
			t.Fatalf("expected invalid/low-entropy backup key %q to fail validation", bad)
		}
	}
}
