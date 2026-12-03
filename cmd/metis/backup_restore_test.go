package main

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"git.packden.us/crueber/metis/internal/store"
)

func TestCLIEncryptedBackupAndRestoreDecryptFlags(t *testing.T) {
	tmp := t.TempDir()
	srcData := filepath.Join(tmp, "src")
	backupDir := filepath.Join(tmp, "backups")
	restoreDir := filepath.Join(tmp, "restored")
	if err := os.MkdirAll(filepath.Join(srcData, "blobs", "ab"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcData, "blobs", "ab", "sample.bin"), []byte("encrypted-drill-blob\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	const encKey = "metis-test-backup-encryption-key-32bytes!!"
	envMap := map[string]string{
		"METIS_BACKUP_ENCRYPTION_KEY": encKey,
	}
	getenv := func(k string) string { return envMap[k] }

	// 1) Migrate source DB
	var out, errBuf bytes.Buffer
	if code := run([]string{"migrate", "--data-dir", srcData}, &out, &errBuf, getenv); code != 0 {
		t.Fatalf("migrate failed (%d): %s", code, errBuf.String())
	}

	// 2) Create encrypted backup via CLI using METIS_BACKUP_ENCRYPTION_KEY + --encrypt
	out.Reset()
	errBuf.Reset()
	if code := run([]string{"backup", "--data-dir", srcData, "--dest", backupDir, "--encrypt"}, &out, &errBuf, getenv); code != 0 {
		t.Fatalf("backup --encrypt failed (%d): %s", code, errBuf.String())
	}
	var manifest store.BackupManifest
	if err := json.Unmarshal(out.Bytes(), &manifest); err != nil {
		t.Fatalf("parse backup manifest: %v (%s)", err, out.String())
	}
	if !manifest.Encrypted || manifest.Cipher != "xchacha20poly1305" || manifest.EncryptedFile == "" || manifest.EncryptedSHA256 == "" || manifest.KeyID == "" {
		t.Fatalf("expected encrypted manifest fields including key_id, got %+v", manifest)
	}
	encPath := filepath.Join(backupDir, manifest.EncryptedFile)
	if _, err := os.Stat(encPath); err != nil {
		t.Fatalf("encrypted snapshot missing at %s: %v", encPath, err)
	}
	// Plaintext intermediate .db must be deleted after --encrypt.
	plainPath := filepath.Join(backupDir, manifest.DBFile)
	if _, err := os.Stat(plainPath); !os.IsNotExist(err) {
		t.Fatalf("plaintext intermediate snapshot %s must be removed after --encrypt (err=%v)", plainPath, err)
	}

	// 3) Restoring encrypted snapshot WITHOUT key must fail closed (exit 2)
	out.Reset()
	errBuf.Reset()
	noEnv := func(string) string { return "" }
	if code := run([]string{"restore", "--db", encPath, "--decrypt", "--target", restoreDir}, &out, &errBuf, noEnv); code == 0 {
		t.Fatalf("expected restore without key to fail, got exit 0")
	}

	// 4) Restoring with ONLY METIS_SECRET_KEY (no backup key) must fail closed (exit 2)
	onlySecretEnv := func(k string) string {
		if k == "METIS_SECRET_KEY" {
			return encKey
		}
		return ""
	}
	out.Reset()
	errBuf.Reset()
	if code := run([]string{"restore", "--db", encPath, "--decrypt", "--target", restoreDir}, &out, &errBuf, onlySecretEnv); code == 0 {
		t.Fatalf("expected restore with only METIS_SECRET_KEY to fail closed, got exit 0")
	}

	// 5) Restoring with --decrypt --key-file (including trailing newline) succeeds and verifies integrity/checksums/FTS5/audit chain
	keyFile := filepath.Join(tmp, "backup.key")
	if err := os.WriteFile(keyFile, []byte(encKey+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	errBuf.Reset()
	if code := run([]string{"restore", "--db", encPath, "--decrypt", "--key-file", keyFile, "--blobs", filepath.Join(srcData, "blobs"), "--target", restoreDir}, &out, &errBuf, noEnv); code != 0 {
		t.Fatalf("restore --decrypt --key-file failed (%d): %s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "restored and verified") {
		t.Fatalf("unexpected restore stdout: %s", out.String())
	}
	if gotBlob, err := os.ReadFile(filepath.Join(restoreDir, "blobs", "ab", "sample.bin")); err != nil || string(gotBlob) != "encrypted-drill-blob\n" {
		t.Fatalf("restored blob mismatch: got=%q err=%v", string(gotBlob), err)
	}
}

func TestCLIBackupHardeningKeySourcesNoFallbackAndNoSuffixDecrypt(t *testing.T) {
	tmp := t.TempDir()
	srcData := filepath.Join(tmp, "src")
	var out, errBuf bytes.Buffer
	noEnv := func(string) string { return "" }

	if code := run([]string{"migrate", "--data-dir", srcData}, &out, &errBuf, noEnv); code != 0 {
		t.Fatalf("migrate failed (%d): %s", code, errBuf.String())
	}

	// 1. backup --encrypt without ANY backup key (and without <DataDir>/secret.key) MUST fail closed (never fabricate ephemeral key).
	out.Reset()
	errBuf.Reset()
	failDir := filepath.Join(tmp, "bk-fail-empty")
	if code := run([]string{"backup", "--data-dir", srcData, "--dest", failDir, "--encrypt"}, &out, &errBuf, noEnv); code != 2 {
		t.Fatalf("expected backup --encrypt without key to exit 2, got %d (out=%q err=%q)", code, out.String(), errBuf.String())
	}
	if _, err := os.Stat(failDir); !os.IsNotExist(err) {
		t.Fatalf("failed backup --encrypt must not leave snapshots in %s", failDir)
	}

	// 2. backup --encrypt with ONLY METIS_SECRET_KEY MUST fail closed (never fall back to session/CSRF signing secret).
	out.Reset()
	errBuf.Reset()
	onlySecretEnv := func(k string) string {
		if k == "METIS_SECRET_KEY" {
			return "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
		}
		return ""
	}
	if code := run([]string{"backup", "--data-dir", srcData, "--dest", filepath.Join(tmp, "bk-fail-secret"), "--encrypt"}, &out, &errBuf, onlySecretEnv); code != 2 {
		t.Fatalf("expected backup --encrypt with only METIS_SECRET_KEY to exit 2, got %d (out=%q err=%q)", code, out.String(), errBuf.String())
	}

	// 3. --key-env works on backup --encrypt, and --decrypt works on a renamed archive without .enc suffix.
	rawKey := make([]byte, 32)
	if _, err := rand.Read(rawKey); err != nil {
		t.Fatal(err)
	}
	hexKey := hex.EncodeToString(rawKey)
	customEnv := func(k string) string {
		if k == "CUSTOM_DRILL_KEY" {
			return "  " + hexKey + "\n"
		}
		return ""
	}
	bkKeyEnvDir := filepath.Join(tmp, "bk-keyenv")
	out.Reset()
	errBuf.Reset()
	if code := run([]string{"backup", "--data-dir", srcData, "--dest", bkKeyEnvDir, "--encrypt", "--key-env", "CUSTOM_DRILL_KEY"}, &out, &errBuf, customEnv); code != 0 {
		t.Fatalf("backup --encrypt --key-env failed (%d): %s", code, errBuf.String())
	}
	var manifest store.BackupManifest
	if err := json.Unmarshal(out.Bytes(), &manifest); err != nil {
		t.Fatalf("parse manifest: %v", err)
	}
	encBytes, err := os.ReadFile(filepath.Join(bkKeyEnvDir, manifest.EncryptedFile))
	if err != nil {
		t.Fatal(err)
	}
	manBytes, err := os.ReadFile(filepath.Join(bkKeyEnvDir, manifest.ManifestFile))
	if err != nil {
		t.Fatal(err)
	}
	renamedDir := filepath.Join(tmp, "renamed-no-ext")
	if err := os.MkdirAll(renamedDir, 0o700); err != nil {
		t.Fatal(err)
	}
	renamedArchive := filepath.Join(renamedDir, "offsite-copy.bin")
	if err := os.WriteFile(renamedArchive, encBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(renamedDir, "offsite-copy.manifest.json"), manBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	out.Reset()
	errBuf.Reset()
	if code := run([]string{"restore", "--db", renamedArchive, "--decrypt", "--key-env", "CUSTOM_DRILL_KEY", "--target", filepath.Join(tmp, "restored-no-ext")}, &out, &errBuf, customEnv); code != 0 {
		t.Fatalf("restore --decrypt without .enc suffix failed (%d): %s", code, errBuf.String())
	}

	// 4. Standalone <DataDir>/secret.key handling: when durable <DataDir>/secret.key exists,
	// standalone backup --encrypt uses it and restore --decrypt --key-file <DataDir>/secret.key succeeds.
	standaloneKeyBytes := make([]byte, 32)
	if _, err := rand.Read(standaloneKeyBytes); err != nil {
		t.Fatal(err)
	}
	standaloneKey := hex.EncodeToString(standaloneKeyBytes)
	secretKeyPath := filepath.Join(srcData, "secret.key")
	if err := os.WriteFile(secretKeyPath, []byte(standaloneKey+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	bkStandaloneDir := filepath.Join(tmp, "bk-standalone")
	out.Reset()
	errBuf.Reset()
	if code := run([]string{"backup", "--data-dir", srcData, "--dest", bkStandaloneDir, "--encrypt"}, &out, &errBuf, noEnv); code != 0 {
		t.Fatalf("standalone backup --encrypt with existing secret.key failed (%d): %s", code, errBuf.String())
	}
	var stManifest store.BackupManifest
	if err := json.Unmarshal(out.Bytes(), &stManifest); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	errBuf.Reset()
	if code := run([]string{
		"restore",
		"--db", filepath.Join(bkStandaloneDir, stManifest.EncryptedFile),
		"--decrypt",
		"--key-file", secretKeyPath,
		"--target", filepath.Join(tmp, "restored-standalone"),
	}, &out, &errBuf, noEnv); code != 0 {
		t.Fatalf("restore standalone encrypted backup failed (%d): %s", code, errBuf.String())
	}
}
