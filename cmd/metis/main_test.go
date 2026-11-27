package main

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"git.packden.us/crueber/metis/internal/store"
)

func TestCLICommands(t *testing.T) {
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "metis.db")
	env := func(k string) string {
		switch k {
		case "METIS_SECRET_KEY":
			return "0123456789abcdef0123456789abcdef"
		default:
			return ""
		}
	}

	var out, errBuf bytes.Buffer

	// version
	if code := run([]string{"version"}, &out, &errBuf, env); code != 0 || !strings.Contains(out.String(), "metis ") {
		t.Fatalf("version failed: code=%d out=%q err=%q", code, out.String(), errBuf.String())
	}

	// unknown command -> exit 2
	out.Reset()
	errBuf.Reset()
	if code := run([]string{"unknown-cmd"}, &out, &errBuf, env); code != 2 {
		t.Fatalf("expected exit 2 for unknown subcommand, got %d", code)
	}

	// migrate
	out.Reset()
	errBuf.Reset()
	if code := run([]string{"migrate", "--data-dir=" + tmpDir, "--db-url=" + dbPath}, &out, &errBuf, env); code != 0 {
		t.Fatalf("migrate failed: code=%d out=%q err=%q", code, out.String(), errBuf.String())
	}

	// user create
	out.Reset()
	errBuf.Reset()
	if code := run([]string{
		"user", "create",
		"--data-dir=" + tmpDir,
		"--db-url=" + dbPath,
		"--email=alice@example.com",
		"--name=Alice",
		"--password=Correct-Horse-Battery-Staple-99!",
		"--admin",
		"--workspace=acme",
	}, &out, &errBuf, env); code != 0 {
		t.Fatalf("user create failed: code=%d out=%q err=%q", code, out.String(), errBuf.String())
	}
	if !strings.Contains(out.String(), "email=alice@example.com") {
		t.Errorf("unexpected user create output: %q", out.String())
	}

	// doctor --verify (redacted config + verification)
	out.Reset()
	errBuf.Reset()
	if code := run([]string{"doctor", "--verify", "--data-dir=" + tmpDir, "--db-url=" + dbPath}, &out, &errBuf, env); code != 0 {
		t.Fatalf("doctor --verify failed: code=%d out=%q err=%q", code, out.String(), errBuf.String())
	}
	if !strings.Contains(out.String(), "secret_key=[REDACTED]") || strings.Contains(out.String(), "0123456789abcdef0123456789abcdef") {
		t.Errorf("secret not redacted in doctor output: %s", out.String())
	}
	if !strings.Contains(out.String(), `"integrity_ok": true`) || !strings.Contains(out.String(), `"audit_chain_ok": true`) {
		t.Errorf("doctor verify output missing expected OK flags: %s", out.String())
	}

	// backup + restore
	backupDir := filepath.Join(tmpDir, "bk")
	out.Reset()
	errBuf.Reset()
	if code := run([]string{"backup", "--dest=" + backupDir, "--data-dir=" + tmpDir, "--db-url=" + dbPath}, &out, &errBuf, env); code != 0 {
		t.Fatalf("backup failed: code=%d out=%q err=%q", code, out.String(), errBuf.String())
	}
	var manifest store.BackupManifest
	if err := json.Unmarshal(out.Bytes(), &manifest); err != nil {
		t.Fatalf("failed to parse backup manifest: %v (%s)", err, out.String())
	}

	restoreDir := filepath.Join(tmpDir, "restored")
	out.Reset()
	errBuf.Reset()
	if code := run([]string{"restore", "--db=" + filepath.Join(backupDir, manifest.DBFile), "--target=" + restoreDir}, &out, &errBuf, env); code != 0 {
		t.Fatalf("restore failed: code=%d out=%q err=%q", code, out.String(), errBuf.String())
	}
}
