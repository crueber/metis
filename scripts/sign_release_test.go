package main

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// envValue pulls "KEY=value" out of key generator output.
func envValue(t *testing.T, output, key string) string {
	t.Helper()
	for _, line := range strings.Split(output, "\n") {
		name, value, ok := strings.Cut(line, "=")
		if ok && name == key {
			return value
		}
	}
	t.Fatalf("output does not contain %s:\n%s", key, output)
	return ""
}

func getenvFrom(values map[string]string) func(string) string {
	return func(key string) string { return values[key] }
}

// writeChecksums writes a small stand-in for dist/SHA256SUMS.
func writeChecksums(t *testing.T, dir, body string) string {
	t.Helper()
	path := filepath.Join(dir, "SHA256SUMS")
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
	return path
}

func TestGenerateSignVerifyRoundTrip(t *testing.T) {
	var out, errOut bytes.Buffer
	if err := run([]string{"-genkey"}, &out, &errOut, getenvFrom(nil)); err != nil {
		t.Fatalf("genkey: %v", err)
	}

	seedB64 := envValue(t, out.String(), KeyEnv)
	pubB64 := envValue(t, out.String(), PubKeyEnv)
	seed, err := base64.StdEncoding.DecodeString(seedB64)
	if err != nil || len(seed) != ed25519.SeedSize {
		t.Fatalf("seed = %q (err %v), want %d base64 bytes", seedB64, err, ed25519.SeedSize)
	}
	pub, err := base64.StdEncoding.DecodeString(pubB64)
	if err != nil || len(pub) != ed25519.PublicKeySize {
		t.Fatalf("public key = %q (err %v), want %d base64 bytes", pubB64, err, ed25519.PublicKeySize)
	}
	if got := ed25519.NewKeyFromSeed(seed).Public().(ed25519.PublicKey); !bytes.Equal(got, pub) {
		t.Fatal("generated public key does not match the seed")
	}

	sums := writeChecksums(t, t.TempDir(), "abc123  metis-linux-amd64\n")
	env := map[string]string{KeyEnv: seedB64}

	out.Reset()
	if err := run([]string{"-sign", sums}, &out, &errOut, getenvFrom(env)); err != nil {
		t.Fatalf("sign: %v", err)
	}
	signedPub := envValue(t, out.String(), PubKeyEnv)
	if signedPub != pubB64 {
		t.Fatalf("-sign reported public key %q, want %q", signedPub, pubB64)
	}

	rawSig, err := os.ReadFile(sums + ".sig")
	if err != nil {
		t.Fatalf("read signature: %v", err)
	}
	sig, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(rawSig)))
	if err != nil || len(sig) != ed25519.SignatureSize {
		t.Fatalf("signature = %q (err %v), want %d base64 bytes", rawSig, err, ed25519.SignatureSize)
	}

	// Verification with the explicit public key, the public-key env, and the derived key.
	for name, args := range map[string][]string{
		"flag":    {"-verify", sums, sums + ".sig", "-pubkey", pubB64},
		"env":     {"-verify", sums, sums + ".sig"},
		"derived": {"-verify", sums, sums + ".sig"},
	} {
		values := map[string]string{KeyEnv: seedB64}
		if name != "derived" {
			values[PubKeyEnv] = pubB64
		}
		out.Reset()
		if err := run(args, &out, &errOut, getenvFrom(values)); err != nil {
			t.Fatalf("verify (%s): %v", name, err)
		}
	}
}

func TestVerifyRejectsTamperedFile(t *testing.T) {
	var out, errOut bytes.Buffer
	if err := run([]string{"-genkey"}, &out, &errOut, getenvFrom(nil)); err != nil {
		t.Fatalf("genkey: %v", err)
	}
	seedB64 := envValue(t, out.String(), KeyEnv)
	pubB64 := envValue(t, out.String(), PubKeyEnv)

	dir := t.TempDir()
	sums := writeChecksums(t, dir, "abc123  metis-linux-amd64\n")
	env := map[string]string{KeyEnv: seedB64}
	if err := run([]string{"-sign", sums}, &out, &errOut, getenvFrom(env)); err != nil {
		t.Fatalf("sign: %v", err)
	}

	if err := os.WriteFile(sums, []byte("abc123  metis-linux-amd64\ntampered  metis-darwin-arm64\n"), 0o644); err != nil {
		t.Fatalf("tamper: %v", err)
	}
	err := run([]string{"-verify", sums, sums + ".sig"}, &out, &errOut, getenvFrom(map[string]string{PubKeyEnv: pubB64}))
	if err == nil {
		t.Fatal("verify accepted a file modified after signing")
	}
	if !strings.Contains(err.Error(), "does not verify") {
		t.Fatalf("error = %v, want a signature mismatch", err)
	}
}

func TestPrivateKeyLengths(t *testing.T) {
	valid := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{0x11}, ed25519.SeedSize))
	raw64 := base64.StdEncoding.EncodeToString(valid)
	if _, err := parsePrivateKey(raw64); err != nil {
		t.Fatalf("64-byte private key rejected: %v", err)
	}
	if _, err := parsePrivateKey(base64.StdEncoding.EncodeToString(valid.Seed())); err != nil {
		t.Fatalf("32-byte seed rejected: %v", err)
	}

	for name, encoded := range map[string]string{
		"too short": base64.StdEncoding.EncodeToString(make([]byte, ed25519.SeedSize-1)),
		"too long":  base64.StdEncoding.EncodeToString(make([]byte, ed25519.PrivateKeySize+1)),
		"empty":     "",
		"not b64":   "not base64 %%%",
	} {
		if _, err := parsePrivateKey(encoded); err == nil {
			t.Fatalf("%s key (%d encoded bytes) was accepted", name, len(encoded))
		}
	}

	// -sign must fail closed on a bad key instead of writing an unsigned release.
	sums := writeChecksums(t, t.TempDir(), "abc123  metis-linux-amd64\n")
	badKey := base64.StdEncoding.EncodeToString(make([]byte, 31))
	var out, errOut bytes.Buffer
	if err := run([]string{"-sign", sums}, &out, &errOut, getenvFrom(map[string]string{KeyEnv: badKey})); err == nil {
		t.Fatal("-sign accepted a 31-byte key")
	}
	if _, err := os.Stat(sums + ".sig"); !os.IsNotExist(err) {
		t.Fatalf("bad key still wrote a signature file (stat err %v)", err)
	}
}

func TestPublicKeyLengths(t *testing.T) {
	for _, size := range []int{ed25519.PublicKeySize - 1, ed25519.PublicKeySize + 1, 0} {
		if _, err := parsePublicKey(base64.StdEncoding.EncodeToString(make([]byte, size))); err == nil {
			t.Fatalf("%d-byte public key was accepted", size)
		}
	}
	if _, err := parsePublicKey("!!!"); err == nil {
		t.Fatal("invalid base64 public key was accepted")
	}
}

func TestRunRequiresExactlyOneMode(t *testing.T) {
	var out, errOut bytes.Buffer
	if err := run(nil, &out, &errOut, getenvFrom(nil)); err == nil {
		t.Fatal("run with no mode succeeded")
	}
	if err := run([]string{"-genkey", "-verify", "a", "b"}, &out, &errOut, getenvFrom(nil)); err == nil {
		t.Fatal("run with two modes succeeded")
	}
}
