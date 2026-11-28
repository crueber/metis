package main

import (
	"bytes"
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
	if !manifest.Encrypted || manifest.Cipher != "xchacha20poly1305" || manifest.EncryptedFile == "" || manifest.EncryptedSHA256 == "" {
		t.Fatalf("expected encrypted manifest fields, got %+v", manifest)
	}
	encPath := filepath.Join(backupDir, manifest.EncryptedFile)
	if _, err := os.Stat(encPath); err != nil {
		t.Fatalf("encrypted snapshot missing at %s: %v", encPath, err)
	}

	// 3) Restoring encrypted snapshot WITHOUT key must fail closed (exit 2)
	out.Reset()
	errBuf.Reset()
	noEnv := func(string) string { return "" }
	if code := run([]string{"restore", "--db", encPath, "--decrypt", "--target", restoreDir}, &out, &errBuf, noEnv); code == 0 {
		t.Fatalf("expected restore without key to fail, got exit 0")
	}

	// 4) Restoring with --decrypt --key-file succeeds and verifies integrity/checksums/FTS5/audit chain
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
