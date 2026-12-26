package main

import (
	"bytes"
	"context"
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

func TestCLIBackupOnlineLockHeldIncludeBlobsAndOIDCRebind(t *testing.T) {
	tmp := t.TempDir()
	srcData := filepath.Join(tmp, "src-live")
	noEnv := func(string) string { return "" }
	var out, errBuf bytes.Buffer

	if code := run([]string{"migrate", "--data-dir", srcData}, &out, &errBuf, noEnv); code != 0 {
		t.Fatalf("migrate failed (%d): %s", code, errBuf.String())
	}
	if err := os.MkdirAll(filepath.Join(srcData, "blobs", "cd"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcData, "blobs", "cd", "live.png"), []byte("live-png-bytes"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Hold the live data directory lock while running `metis backup`.
	liveStore, err := store.Open(context.Background(), srcData, filepath.Join(srcData, "metis.db"), store.Options{})
	if err != nil {
		t.Fatalf("open live store: %v", err)
	}
	liveClosed := false
	defer func() {
		if !liveClosed {
			_ = liveStore.Close()
		}
	}()

	// 1. Online backup WITHOUT --include-blobs keeps stdout valid JSON and writes warning only to stderr.
	bkDBOnly := filepath.Join(tmp, "bk-db-only")
	out.Reset()
	errBuf.Reset()
	if code := run([]string{"backup", "--data-dir", srcData, "--dest", bkDBOnly}, &out, &errBuf, noEnv); code != 0 {
		t.Fatalf("online backup without --include-blobs failed (%d): %s", code, errBuf.String())
	}
	var mDBOnly store.BackupManifest
	if err := json.Unmarshal(out.Bytes(), &mDBOnly); err != nil {
		t.Fatalf("stdout must be clean JSON without warning text: %v (stdout=%q stderr=%q)", err, out.String(), errBuf.String())
	}
	if _, err := os.Stat(filepath.Join(bkDBOnly, "blobs")); !os.IsNotExist(err) {
		t.Fatalf("expected no blobs dir copied without --include-blobs, stat err=%v", err)
	}
	if !strings.Contains(errBuf.String(), "--include-blobs") {
		t.Fatalf("expected omitted-blobs warning on stderr, got %q", errBuf.String())
	}

	// 2. Online backup WITH --include-blobs copies blobs cleanly without warning on stderr.
	bkFull := filepath.Join(tmp, "bk-full")
	out.Reset()
	errBuf.Reset()
	if code := run([]string{"backup", "--data-dir", srcData, "--dest", bkFull, "--include-blobs"}, &out, &errBuf, noEnv); code != 0 {
		t.Fatalf("online backup --include-blobs failed (%d): %s", code, errBuf.String())
	}
	var mFull store.BackupManifest
	if err := json.Unmarshal(out.Bytes(), &mFull); err != nil {
		t.Fatalf("parse backup --include-blobs manifest: %v (%s)", err, out.String())
	}
	if len(mFull.Blobs) != 1 || filepath.ToSlash(mFull.Blobs[0].RelPath) != "cd/live.png" {
		t.Fatalf("expected cd/live.png in manifest.Blobs, got %+v", mFull.Blobs)
	}
	if strings.Contains(errBuf.String(), "--include-blobs") {
		t.Fatalf("unexpected omitted-blobs warning when --include-blobs set: %q", errBuf.String())
	}

	_ = liveStore.Close()
	liveClosed = true

	// 3. Restore using backed up blobs dir.
	restoreDir := filepath.Join(tmp, "restored-live")
	out.Reset()
	errBuf.Reset()
	if code := run([]string{"restore", "--db", filepath.Join(bkFull, mFull.DBFile), "--blobs", filepath.Join(bkFull, "blobs"), "--target", restoreDir}, &out, &errBuf, noEnv); code != 0 {
		t.Fatalf("restore --blobs failed (%d): %s", code, errBuf.String())
	}
	if got, err := os.ReadFile(filepath.Join(restoreDir, "blobs", "cd", "live.png")); err != nil || string(got) != "live-png-bytes" {
		t.Fatalf("restored blob mismatch: %q err=%v", string(got), err)
	}

	// 4. metis user rebind-oidc updates (issuer, subject) and records an audited event.
	oidcData := filepath.Join(tmp, "oidc-rebind")
	out.Reset()
	errBuf.Reset()
	if code := run([]string{"migrate", "--data-dir", oidcData}, &out, &errBuf, noEnv); code != 0 {
		t.Fatalf("migrate oidcData failed (%d): %s", code, errBuf.String())
	}
	ctx := context.Background()
	st, err := store.Open(ctx, oidcData, filepath.Join(oidcData, "metis.db"), store.Options{})
	if err != nil {
		t.Fatalf("open oidc store: %v", err)
	}
	if _, err := st.UpsertOIDCUser(ctx, store.UpsertOIDCUserInput{
		Issuer:        "https://idp.old.example",
		Subject:       "sub-old-1",
		Email:         "rebind@acme.test",
		EmailVerified: true,
		DisplayName:   "Rebind Alice",
		Tier:          "metis_user",
	}); err != nil {
		t.Fatalf("UpsertOIDCUser: %v", err)
	}
	_ = st.Close()

	out.Reset()
	errBuf.Reset()
	if code := run([]string{
		"user", "rebind-oidc",
		"--data-dir", oidcData,
		"--email", "rebind@acme.test",
		"--issuer", "https://idp.new.example",
		"--subject", "sub-new-2",
	}, &out, &errBuf, noEnv); code != 0 {
		t.Fatalf("metis user rebind-oidc failed (%d): %s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "rebound OIDC identity") {
		t.Fatalf("unexpected rebind-oidc stdout: %q", out.String())
	}

	stAfter, err := store.Open(ctx, oidcData, filepath.Join(oidcData, "metis.db"), store.Options{})
	if err != nil {
		t.Fatalf("reopen oidc store: %v", err)
	}
	defer stAfter.Close()
	if _, err := stAfter.GetUserByOIDC(ctx, "https://idp.old.example", "sub-old-1"); err == nil {
		t.Fatal("old OIDC (issuer, subject) should no longer resolve")
	}
	rebound, err := stAfter.GetUserByOIDC(ctx, "https://idp.new.example", "sub-new-2")
	if err != nil || rebound.Email != "rebind@acme.test" {
		t.Fatalf("GetUserByOIDC after rebind failed: %+v err=%v", rebound, err)
	}
	if ok, verr := stAfter.VerifyAuditChain(ctx); verr != nil || !ok {
		t.Fatalf("VerifyAuditChain after rebind-oidc failed: ok=%v err=%v", ok, verr)
	}
	var actionCount int
	if err := stAfter.Reader().QueryRowContext(ctx, `SELECT COUNT(*) FROM audit_event WHERE action = 'user_rebind_oidc';`).Scan(&actionCount); err != nil || actionCount != 1 {
		t.Fatalf("expected 1 user_rebind_oidc audit_event, got count=%d err=%v", actionCount, err)
	}
}

func TestCLIBackupJSONAndRestoreFromDir(t *testing.T) {
	tmp := t.TempDir()
	srcData := filepath.Join(tmp, "src")
	noEnv := func(string) string { return "" }
	var out, errBuf bytes.Buffer

	if code := run([]string{"migrate", "--data-dir", srcData}, &out, &errBuf, noEnv); code != 0 {
		t.Fatalf("migrate failed (%d): %s", code, errBuf.String())
	}
	if err := os.MkdirAll(filepath.Join(srcData, "blobs", "ef"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcData, "blobs", "ef", "doc.txt"), []byte("from-dir-blob\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// 1. backup --json --include-blobs succeeds and emits valid BackupManifest JSON.
	bkDir := filepath.Join(tmp, "bk-json")
	out.Reset()
	errBuf.Reset()
	if code := run([]string{"backup", "--data-dir", srcData, "--dest", bkDir, "--include-blobs", "--json"}, &out, &errBuf, noEnv); code != 0 {
		t.Fatalf("backup --json failed (%d): %s", code, errBuf.String())
	}
	var manifest store.BackupManifest
	if err := json.Unmarshal(out.Bytes(), &manifest); err != nil {
		t.Fatalf("parse backup --json stdout: %v (%q)", err, out.String())
	}
	if manifest.DBFile == "" {
		t.Fatalf("expected non-empty DBFile in manifest: %+v", manifest)
	}

	// 2. restore --from-dir restores snapshot + auto-detected blobs dir.
	restoredPlain := filepath.Join(tmp, "restored-from-dir")
	out.Reset()
	errBuf.Reset()
	if code := run([]string{"restore", "--from-dir", bkDir, "--target", restoredPlain}, &out, &errBuf, noEnv); code != 0 {
		t.Fatalf("restore --from-dir failed (%d): %s", code, errBuf.String())
	}
	if got, err := os.ReadFile(filepath.Join(restoredPlain, "blobs", "ef", "doc.txt")); err != nil || string(got) != "from-dir-blob\n" {
		t.Fatalf("restored blob mismatch: %q err=%v", string(got), err)
	}

	// 3. Reject specifying both --from-dir and --db (exit 2).
	out.Reset()
	errBuf.Reset()
	if code := run([]string{"restore", "--from-dir", bkDir, "--db", filepath.Join(bkDir, manifest.DBFile), "--target", filepath.Join(tmp, "restored-both")}, &out, &errBuf, noEnv); code != 2 {
		t.Fatalf("expected exit 2 when both --from-dir and --db passed, got %d (err=%q)", code, errBuf.String())
	}

	// 4. Reject path traversal in manifest.json snapshot filename.
	travDir := filepath.Join(tmp, "bk-traversal")
	if err := os.MkdirAll(travDir, 0o700); err != nil {
		t.Fatal(err)
	}
	badMan, _ := json.Marshal(store.BackupManifest{DBFile: "../escape.db"})
	if err := os.WriteFile(filepath.Join(travDir, "manifest.json"), badMan, 0o600); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	errBuf.Reset()
	if code := run([]string{"restore", "--from-dir", travDir, "--target", filepath.Join(tmp, "restored-trav")}, &out, &errBuf, noEnv); code == 0 {
		t.Fatalf("expected path traversal manifest to fail, got exit 0")
	}
	if !strings.Contains(errBuf.String(), "invalid snapshot filename") {
		t.Fatalf("expected invalid snapshot filename error, got %q", errBuf.String())
	}

	// 5. Encrypted backup + restore --from-dir auto-detects manifest.Encrypted.
	const encKey = "metis-fromdir-encryption-key-32-bytes!!!"
	encEnv := func(k string) string {
		if k == "METIS_BACKUP_ENCRYPTION_KEY" {
			return encKey
		}
		return ""
	}
	bkEncDir := filepath.Join(tmp, "bk-enc-fromdir")
	out.Reset()
	errBuf.Reset()
	if code := run([]string{"backup", "--data-dir", srcData, "--dest", bkEncDir, "--encrypt", "--json"}, &out, &errBuf, encEnv); code != 0 {
		t.Fatalf("encrypted backup --json failed (%d): %s", code, errBuf.String())
	}
	out.Reset()
	errBuf.Reset()
	if code := run([]string{"restore", "--from-dir", bkEncDir, "--target", filepath.Join(tmp, "restored-enc-fail")}, &out, &errBuf, noEnv); code != 2 {
		t.Fatalf("expected encrypted --from-dir without key to exit 2, got %d (err=%q)", code, errBuf.String())
	}
	out.Reset()
	errBuf.Reset()
	if code := run([]string{"restore", "--from-dir", bkEncDir, "--target", filepath.Join(tmp, "restored-enc-ok")}, &out, &errBuf, encEnv); code != 0 {
		t.Fatalf("encrypted restore --from-dir failed (%d): %s", code, errBuf.String())
	}
}
