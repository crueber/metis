package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"git.packden.us/crueber/metis/internal/updater"
)

func TestCLIUpdateCheckAndApply(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	pubB64 := base64.StdEncoding.EncodeToString(pub)

	newBin := []byte("#!/bin/sh\necho metis-updated-v9.9.9\n")
	binSum := sha256.Sum256(newBin)
	assetName := "metis-linux-amd64"
	sums := []byte(fmt.Sprintf("%s  %s\n", hex.EncodeToString(binSum[:]), assetName))
	msg, err := updater.BuildSigningMessage(sums, "v9.9.9")
	if err != nil {
		t.Fatalf("BuildSigningMessage: %v", err)
	}
	sig := []byte(base64.StdEncoding.EncodeToString(ed25519.Sign(priv, msg)) + "\n")

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/crueber/metis/releases/latest":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"tag_name":     "v9.9.9",
				"published_at": "2026-12-05T00:00:00Z",
				"html_url":     "https://github.com/crueber/metis/releases/tag/v9.9.9",
				"assets": []map[string]any{
					{"name": assetName, "size": len(newBin), "browser_download_url": srv.URL + "/dl/" + assetName},
					{"name": "SHA256SUMS", "size": len(sums), "browser_download_url": srv.URL + "/dl/SHA256SUMS"},
					{"name": "SHA256SUMS.sig", "size": len(sig), "browser_download_url": srv.URL + "/dl/SHA256SUMS.sig"},
				},
			})
		case "/dl/" + assetName:
			_, _ = w.Write(newBin)
		case "/dl/SHA256SUMS":
			_, _ = w.Write(sums)
		case "/dl/SHA256SUMS.sig":
			_, _ = w.Write(sig)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	exeDir := t.TempDir()
	exePath := filepath.Join(exeDir, "metis")
	if err := os.WriteFile(exePath, []byte("old-cli"), 0o755); err != nil {
		t.Fatal(err)
	}

	testOpts := updateRunnerOpts{
		apiBaseURL:       srv.URL,
		exePath:          exePath,
		goos:             "linux",
		goarch:           "amd64",
		allowLoopbackFor: true,
	}
	env := func(k string) string {
		if k == updater.PubKeyEnv {
			return pubB64
		}
		return ""
	}

	// --check JSON output without modifying binary
	var out, errBuf bytes.Buffer
	code := runUpdateWithOptions([]string{"--check", "--json"}, &out, &errBuf, env, testOpts)
	if code != 0 {
		t.Fatalf("update --check failed: code=%d stderr=%q", code, errBuf.String())
	}
	var info updater.ReleaseInfo
	if err := json.Unmarshal(out.Bytes(), &info); err != nil {
		t.Fatalf("decode --check JSON: %v (%s)", err, out.String())
	}
	if !info.UpdateAvailable || info.TagName != "v9.9.9" || !info.SigningKeyConfigured {
		t.Fatalf("unexpected check info: %+v", info)
	}
	if cur, _ := os.ReadFile(exePath); string(cur) != "old-cli" {
		t.Fatalf("update --check modified executable: %q", cur)
	}

	// Fail closed if public key is missing on apply
	prevDefault := updater.DefaultReleasePubKey
	updater.DefaultReleasePubKey = ""
	defer func() { updater.DefaultReleasePubKey = prevDefault }()

	out.Reset()
	errBuf.Reset()
	if code := runUpdateWithOptions([]string{"--yes"}, &out, &errBuf, emptyEnv, testOpts); code == 0 {
		t.Fatalf("expected apply without public key to fail closed, stdout=%q", out.String())
	}

	// Apply with --pubkey override succeeds and replaces binary
	out.Reset()
	errBuf.Reset()
	if code := runUpdateWithOptions([]string{"--yes", "--pubkey=" + pubB64}, &out, &errBuf, emptyEnv, testOpts); code != 0 {
		t.Fatalf("update apply failed: code=%d stderr=%q", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "Updated metis") || !strings.Contains(out.String(), "v9.9.9") {
		t.Fatalf("unexpected apply output: %q", out.String())
	}
	got, err := os.ReadFile(exePath)
	if err != nil || !bytes.Equal(got, newBin) {
		t.Fatalf("binary not updated: err=%v got=%q", err, got)
	}

	// Text --check output + already up-to-date + --json apply + positional arg validation
	out.Reset()
	errBuf.Reset()
	if code := runUpdateWithOptions([]string{"--check"}, &out, &errBuf, env, testOpts); code != 0 {
		t.Fatalf("update --check text failed: code=%d stderr=%q", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "Latest release:  v9.9.9") || !strings.Contains(out.String(), "Status:          update available") {
		t.Fatalf("unexpected text --check output: %q", out.String())
	}

	prevVersion := version
	version = "v9.9.9"
	defer func() { version = prevVersion }()

	out.Reset()
	errBuf.Reset()
	if code := runUpdateWithOptions([]string{"--json"}, &out, &errBuf, env, testOpts); code != 0 {
		t.Fatalf("already up to date --json failed: code=%d stderr=%q", code, errBuf.String())
	}
	if !strings.Contains(out.String(), `"updated": false`) {
		t.Fatalf("expected updated:false JSON, got %q", out.String())
	}

	out.Reset()
	errBuf.Reset()
	if code := runUpdateWithOptions([]string{}, &out, &errBuf, env, testOpts); code != 0 || !strings.Contains(out.String(), "already up to date") {
		t.Fatalf("expected already up to date text, code=%d out=%q err=%q", code, out.String(), errBuf.String())
	}

	out.Reset()
	errBuf.Reset()
	if code := runUpdateWithOptions([]string{"--allow-downgrade", "--json", "--pubkey=" + pubB64}, &out, &errBuf, emptyEnv, testOpts); code != 0 {
		t.Fatalf("update --allow-downgrade --json failed: code=%d stderr=%q", code, errBuf.String())
	}
	if !strings.Contains(out.String(), `"new_version": "v9.9.9"`) {
		t.Fatalf("unexpected --json apply output: %q", out.String())
	}

	out.Reset()
	errBuf.Reset()
	if code := runUpdateWithOptions([]string{"extra-arg"}, &out, &errBuf, emptyEnv, testOpts); code != 2 {
		t.Fatalf("expected exit 2 on unexpected positional arg, got %d", code)
	}
}

func TestCLIUpdateManagedExternallyFailsClosed(t *testing.T) {
	var outboundCalls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		outboundCalls++
		http.NotFound(w, r)
	}))
	defer srv.Close()

	testOpts := updateRunnerOpts{
		apiBaseURL:       srv.URL,
		allowLoopbackFor: true,
		managedBy:        updater.ManagedByMicrosoftStore,
	}

	var out, errBuf bytes.Buffer
	code := runUpdateWithOptions([]string{"--check"}, &out, &errBuf, emptyEnv, testOpts)
	if code != 1 {
		t.Fatalf("expected exit 1 in text mode, got %d (stdout=%q stderr=%q)", code, out.String(), errBuf.String())
	}
	if !strings.Contains(errBuf.String(), updater.ManagedByMicrosoftStore) {
		t.Fatalf("expected stderr to mention %q, got %q", updater.ManagedByMicrosoftStore, errBuf.String())
	}

	out.Reset()
	errBuf.Reset()
	code = runUpdateWithOptions([]string{"--json"}, &out, &errBuf, emptyEnv, testOpts)
	if code != 1 {
		t.Fatalf("expected exit 1 in json mode, got %d (stdout=%q stderr=%q)", code, out.String(), errBuf.String())
	}
	var payload map[string]string
	if err := json.Unmarshal(out.Bytes(), &payload); err != nil {
		t.Fatalf("decode JSON output: %v (%q)", err, out.String())
	}
	if payload["managed_by"] != updater.ManagedByMicrosoftStore {
		t.Fatalf("managed_by = %q, want %q", payload["managed_by"], updater.ManagedByMicrosoftStore)
	}
	if !strings.Contains(payload["error"], updater.ManagedByMicrosoftStore) {
		t.Fatalf("error = %q, expected %q mention", payload["error"], updater.ManagedByMicrosoftStore)
	}
	if outboundCalls != 0 {
		t.Fatalf("expected 0 outbound HTTP calls, got %d", outboundCalls)
	}
}
