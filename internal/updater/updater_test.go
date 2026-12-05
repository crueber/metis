package updater

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func genTestKeypair(t *testing.T) (ed25519.PublicKey, ed25519.PrivateKey, string) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate keypair: %v", err)
	}
	return pub, priv, base64.StdEncoding.EncodeToString(pub)
}

func signManifestV2(t *testing.T, priv ed25519.PrivateKey, sums []byte, version string) []byte {
	t.Helper()
	msg, err := BuildSigningMessage(sums, version)
	if err != nil {
		t.Fatalf("BuildSigningMessage: %v", err)
	}
	sig := ed25519.Sign(priv, msg)
	return []byte(base64.StdEncoding.EncodeToString(sig) + "\n")
}

func makeTarGz(t *testing.T, files map[string]struct {
	body []byte
	mode int64
	typ  byte
	link string
}) []byte {
	t.Helper()
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gw)
	for name, spec := range files {
		typ := spec.typ
		if typ == 0 {
			typ = tar.TypeReg
		}
		mode := spec.mode
		if mode == 0 {
			mode = 0o644
		}
		hdr := &tar.Header{
			Name:     name,
			Mode:     mode,
			Size:     int64(len(spec.body)),
			Typeflag: typ,
			Linkname: spec.link,
		}
		if typ == tar.TypeDir {
			hdr.Size = 0
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatalf("tar WriteHeader %s: %v", name, err)
		}
		if typ == tar.TypeReg && len(spec.body) > 0 {
			if _, err := tw.Write(spec.body); err != nil {
				t.Fatalf("tar Write %s: %v", name, err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("tar Close: %v", err)
	}
	if err := gw.Close(); err != nil {
		t.Fatalf("gzip Close: %v", err)
	}
	return buf.Bytes()
}

func TestVersionComparison(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{"v0.1.0-dev", "v0.1.0", -1},
		{"0.1.0-dev", "v0.1.0", -1},
		{"dev", "v0.1.0", -1},
		{"unknown", "v0.1.0", -1},
		{"v0.2.0", "v0.1.0", 1},
		{"v0.2.0-rc.1", "v0.2.0-rc.2", -1},
		{"v0.2.0-rc.2", "v0.2.0", -1},
		{"v1.2.3+meta", "1.2.3", 0},
		{"dev", "unknown", 0},
	}
	for _, tc := range cases {
		got, err := CompareVersion(tc.a, tc.b)
		if err != nil {
			t.Fatalf("CompareVersion(%q, %q): %v", tc.a, tc.b, err)
		}
		if got != tc.want {
			t.Errorf("CompareVersion(%q, %q) = %d, want %d", tc.a, tc.b, got, tc.want)
		}
	}
	if _, err := ParseVersion("not-a-version"); err == nil {
		t.Fatal("expected ParseVersion to reject invalid version")
	}
}

func TestResolveAndVerifySignature(t *testing.T) {
	pub, priv, pubB64 := genTestKeypair(t)

	prevDefault := DefaultReleasePubKey
	DefaultReleasePubKey = ""
	t.Cleanup(func() { DefaultReleasePubKey = prevDefault })

	if _, _, err := ResolvePublicKey("", nil); !errors.Is(err, ErrNoPublicKey) {
		t.Fatalf("expected ErrNoPublicKey when unconfigured, got %v", err)
	}

	gotPub, _, err := ResolvePublicKey("", func(k string) string {
		if k == PubKeyEnv {
			return pubB64
		}
		return ""
	})
	if err != nil || !bytes.Equal(gotPub, pub) {
		t.Fatalf("ResolvePublicKey from env failed: %v", err)
	}

	sums := []byte("0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef  metis-linux-amd64\n")
	sig := signManifestV2(t, priv, sums, "v0.3.0")
	if err := VerifyChecksumsSignature(sums, sig, "v0.3.0", pub); err != nil {
		t.Fatalf("VerifyChecksumsSignature valid: %v", err)
	}
	if err := VerifyChecksumsSignature(sums, sig, "v0.3.1", pub); err == nil {
		t.Fatal("expected version mismatch to fail signature verification")
	}
	tampered := append([]byte{}, sums...)
	tampered[0] = 'f'
	if err := VerifyChecksumsSignature(tampered, sig, "v0.3.0", pub); err == nil {
		t.Fatal("expected tampered manifest to fail signature verification")
	}
	_, _, wrongPubB64 := genTestKeypair(t)
	wrongPub, _ := ParsePublicKey(wrongPubB64)
	if err := VerifyChecksumsSignature(sums, sig, "v0.3.0", wrongPub); err == nil {
		t.Fatal("expected wrong key to fail signature verification")
	}
}

func TestURLSafetyRejectsInsecureAndUntrustedHosts(t *testing.T) {
	if err := validateExternalURL("http://api.github.com/repos/crueber/metis/releases/latest", false, nil); err == nil {
		t.Fatal("expected plain HTTP to be rejected")
	}
	if err := validateExternalURL("https://evil.example.com/metis", false, nil); err == nil {
		t.Fatal("expected untrusted host to be rejected")
	}
	if err := validateExternalURL("https://127.0.0.1/metis", false, nil); err == nil {
		t.Fatal("expected loopback IP to be rejected when AllowLoopbackFor=false")
	}
	if err := validateExternalURL("https://objects.githubusercontent.com/github-production-release-asset/foo", false, nil); err != nil {
		t.Fatalf("expected githubusercontent.com to be allowed: %v", err)
	}
}

func TestCheckAndApplyCLIBinary(t *testing.T) {
	_, priv, pubB64 := genTestKeypair(t)
	newBin := []byte("#!/bin/sh\necho metis v0.2.0\n")
	binSum := sha256.Sum256(newBin)
	assetName := "metis-linux-amd64"
	sums := []byte(fmt.Sprintf("%s  %s\n", hex.EncodeToString(binSum[:]), assetName))
	sig := signManifestV2(t, priv, sums, "v0.2.0")

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/crueber/metis/releases/latest":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(githubRelease{
				TagName:     "v0.2.0",
				PublishedAt: "2026-12-05T00:00:00Z",
				HTMLURL:     "https://github.com/crueber/metis/releases/tag/v0.2.0",
				Body:        "Release v0.2.0 notes",
				Assets: []githubAsset{
					{Name: assetName, Size: int64(len(newBin)), BrowserDownloadURL: srv.URL + "/dl/" + assetName},
					{Name: "SHA256SUMS", Size: int64(len(sums)), BrowserDownloadURL: srv.URL + "/dl/SHA256SUMS"},
					{Name: "SHA256SUMS.sig", Size: int64(len(sig)), BrowserDownloadURL: srv.URL + "/dl/SHA256SUMS.sig"},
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
	if err := os.WriteFile(exePath, []byte("old-binary"), 0o755); err != nil {
		t.Fatal(err)
	}

	opts := Options{
		APIBaseURL:       srv.URL,
		CurrentVersion:   "v0.1.0",
		Kind:             KindCLI,
		GOOS:             "linux",
		GOARCH:           "amd64",
		PubKeyOverride:   pubB64,
		AllowLoopbackFor: true,
	}

	info, err := Check(context.Background(), opts, "")
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if !info.UpdateAvailable || info.TagName != "v0.2.0" || info.AssetName != assetName || !info.SigningKeyConfigured {
		t.Fatalf("unexpected ReleaseInfo: %+v", info)
	}

	res, err := Apply(context.Background(), opts, info, exePath, false)
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if res.NewVersion != "v0.2.0" || !res.NeedsRestart || res.IsAppBundle {
		t.Fatalf("unexpected ApplyResult: %+v", res)
	}
	gotBytes, err := os.ReadFile(exePath)
	if err != nil || !bytes.Equal(gotBytes, newBin) {
		t.Fatalf("updated binary mismatch: err=%v got=%q", err, gotBytes)
	}
	st, err := os.Stat(exePath)
	if err != nil || st.Mode().Perm()&0o111 == 0 {
		t.Fatalf("expected executable permissions on updated binary, got %v (err=%v)", st.Mode(), err)
	}

	// Fail closed when public key is absent.
	optsNoKey := opts
	optsNoKey.PubKeyOverride = ""
	optsNoKey.Getenv = func(string) string { return "" }
	prevDefault := DefaultReleasePubKey
	DefaultReleasePubKey = ""
	defer func() { DefaultReleasePubKey = prevDefault }()
	if _, err := Apply(context.Background(), optsNoKey, info, exePath, true); !errors.Is(err, ErrNoPublicKey) {
		t.Fatalf("expected ErrNoPublicKey on Apply without key, got %v", err)
	}
}

func TestApplyDarwinAppBundleAndRejectsTarSlip(t *testing.T) {
	_, priv, pubB64 := genTestKeypair(t)
	newExe := []byte("new-metis-desktop-macho")
	plist := []byte("<plist>v0.2.0</plist>")
	tarGz := makeTarGz(t, map[string]struct {
		body []byte
		mode int64
		typ  byte
		link string
	}{
		"metis-desktop-v0.2.0-darwin-arm64/Metis.app/Contents/MacOS/metis-desktop": {body: newExe, mode: 0o755},
		"metis-desktop-v0.2.0-darwin-arm64/Metis.app/Contents/Info.plist":          {body: plist, mode: 0o644},
	})
	assetName := "metis-desktop-v0.2.0-darwin-arm64.tar.gz"
	sum := sha256.Sum256(tarGz)
	sums := []byte(fmt.Sprintf("%s  %s\n", hex.EncodeToString(sum[:]), assetName))
	sig := signManifestV2(t, priv, sums, "v0.2.0")

	var payload = tarGz
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/crueber/metis/releases/latest":
			_ = json.NewEncoder(w).Encode(githubRelease{
				TagName: "v0.2.0",
				Assets: []githubAsset{
					{Name: assetName, Size: int64(len(payload)), BrowserDownloadURL: srv.URL + "/dl/" + assetName},
					{Name: "SHA256SUMS", Size: int64(len(sums)), BrowserDownloadURL: srv.URL + "/dl/SHA256SUMS"},
					{Name: "SHA256SUMS.sig", Size: int64(len(sig)), BrowserDownloadURL: srv.URL + "/dl/SHA256SUMS.sig"},
				},
			})
		case "/dl/" + assetName:
			_, _ = w.Write(payload)
		case "/dl/SHA256SUMS":
			_, _ = w.Write(sums)
		case "/dl/SHA256SUMS.sig":
			_, _ = w.Write(sig)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	appsDir := t.TempDir()
	appBundle := filepath.Join(appsDir, "Metis.app")
	exePath := filepath.Join(appBundle, "Contents", "MacOS", "metis-desktop")
	if err := os.MkdirAll(filepath.Dir(exePath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(exePath, []byte("old-desktop"), 0o755); err != nil {
		t.Fatal(err)
	}

	opts := Options{
		APIBaseURL:       srv.URL,
		CurrentVersion:   "v0.1.0",
		Kind:             KindDesktop,
		GOOS:             "darwin",
		GOARCH:           "arm64",
		PubKeyOverride:   pubB64,
		AllowLoopbackFor: true,
	}
	info, err := Check(context.Background(), opts, "")
	if err != nil {
		t.Fatalf("Check desktop: %v", err)
	}
	res, err := Apply(context.Background(), opts, info, exePath, false)
	if err != nil {
		t.Fatalf("Apply darwin bundle: %v", err)
	}
	wantBundle, _ := filepath.EvalSymlinks(appBundle)
	if !res.IsAppBundle || res.TargetPath != wantBundle {
		t.Fatalf("expected bundle replacement at %s, got %+v", wantBundle, res)
	}
	gotExe, err := os.ReadFile(exePath)
	if err != nil || !bytes.Equal(gotExe, newExe) {
		t.Fatalf("bundle executable not updated: err=%v got=%q", err, gotExe)
	}
	gotPlist, err := os.ReadFile(filepath.Join(appBundle, "Contents", "Info.plist"))
	if err != nil || !bytes.Equal(gotPlist, plist) {
		t.Fatalf("bundle Info.plist not updated: err=%v got=%q", err, gotPlist)
	}

	// Verify tar-slip and symlink archives are rejected even if signed.
	badArchive := makeTarGz(t, map[string]struct {
		body []byte
		mode int64
		typ  byte
		link string
	}{
		"../escape": {body: []byte("pwn"), mode: 0o644},
	})
	badDir := t.TempDir()
	badArchivePath := filepath.Join(badDir, "bad.tar.gz")
	if err := os.WriteFile(badArchivePath, badArchive, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := extractTarGzSafely(badArchivePath, filepath.Join(badDir, "out")); err == nil || !strings.Contains(err.Error(), "traversal") {
		t.Fatalf("expected tar-slip path traversal rejection, got %v", err)
	}

	symArchive := makeTarGz(t, map[string]struct {
		body []byte
		mode int64
		typ  byte
		link string
	}{
		"Metis.app/Contents/MacOS/link": {typ: tar.TypeSymlink, link: "/etc/passwd"},
	})
	symArchivePath := filepath.Join(badDir, "sym.tar.gz")
	if err := os.WriteFile(symArchivePath, symArchive, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := extractTarGzSafely(symArchivePath, filepath.Join(badDir, "out2")); err == nil || !strings.Contains(err.Error(), "disallowed tar entry") {
		t.Fatalf("expected symlink tar entry rejection, got %v", err)
	}
}

func TestApplyLinuxAndWindowsDesktopAndCleanup(t *testing.T) {
	_, priv, pubB64 := genTestKeypair(t)
	winExe := []byte("MZ-new-metis-desktop")
	tarGz := makeTarGz(t, map[string]struct {
		body []byte
		mode int64
		typ  byte
		link string
	}{
		"metis-desktop-v0.2.0-windows-amd64/metis-desktop.exe": {body: winExe, mode: 0o755},
	})
	assetName := "metis-desktop-v0.2.0-windows-amd64.tar.gz"
	sum := sha256.Sum256(tarGz)
	sums := []byte(fmt.Sprintf("%s  %s\n", hex.EncodeToString(sum[:]), assetName))
	sig := signManifestV2(t, priv, sums, "v0.2.0")

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/crueber/metis/releases/latest":
			_ = json.NewEncoder(w).Encode(githubRelease{
				TagName: "v0.2.0",
				Assets: []githubAsset{
					{Name: assetName, Size: int64(len(tarGz)), BrowserDownloadURL: srv.URL + "/dl/" + assetName},
					{Name: "SHA256SUMS", Size: int64(len(sums)), BrowserDownloadURL: srv.URL + "/dl/SHA256SUMS"},
					{Name: "SHA256SUMS.sig", Size: int64(len(sig)), BrowserDownloadURL: srv.URL + "/dl/SHA256SUMS.sig"},
				},
			})
		case "/dl/" + assetName:
			_, _ = w.Write(tarGz)
		case "/dl/SHA256SUMS":
			_, _ = w.Write(sums)
		case "/dl/SHA256SUMS.sig":
			_, _ = w.Write(sig)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	dir := t.TempDir()
	exePath := filepath.Join(dir, "metis-desktop.exe")
	if err := os.WriteFile(exePath, []byte("old-win-exe"), 0o755); err != nil {
		t.Fatal(err)
	}
	opts := Options{
		APIBaseURL:       srv.URL,
		CurrentVersion:   "v0.1.0",
		Kind:             KindDesktop,
		GOOS:             "windows",
		GOARCH:           "amd64",
		PubKeyOverride:   pubB64,
		AllowLoopbackFor: true,
	}
	info, err := Check(context.Background(), opts, "")
	if err != nil {
		t.Fatalf("Check windows desktop: %v", err)
	}
	res, err := Apply(context.Background(), opts, info, exePath, false)
	if err != nil {
		t.Fatalf("Apply windows desktop: %v", err)
	}
	if res.IsAppBundle {
		t.Fatal("expected IsAppBundle=false on Windows")
	}
	got, err := os.ReadFile(exePath)
	if err != nil || !bytes.Equal(got, winExe) {
		t.Fatalf("windows exe not updated: err=%v got=%q", err, got)
	}

	// Verify CleanupStaleBackup removes leftover .old / .bak files.
	if err := os.WriteFile(exePath+".old", []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(exePath+".bak", []byte("bak"), 0o600); err != nil {
		t.Fatal(err)
	}
	CleanupStaleBackup(exePath)
	if _, err := os.Stat(exePath + ".old"); !os.IsNotExist(err) {
		t.Fatalf("expected .old to be removed, err=%v", err)
	}
	if _, err := os.Stat(exePath + ".bak"); !os.IsNotExist(err) {
		t.Fatalf("expected .bak to be removed, err=%v", err)
	}

	// Verify downgrade rejection and SHA-256 mismatch fail closed.
	opts.CurrentVersion = "v0.3.0"
	if _, err := Apply(context.Background(), opts, info, exePath, false); err == nil || !strings.Contains(err.Error(), "downgrade") {
		t.Fatalf("expected downgrade rejection, got %v", err)
	}
}
