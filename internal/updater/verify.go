package updater

import (
	"bufio"
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"strings"
)

const (
	// PubKeyEnv overrides the embedded release signing public key for update verification.
	PubKeyEnv = "METIS_UPDATE_PUBKEY"
	// ReleasePubKeyEnv is the standard release verification public key environment variable.
	ReleasePubKeyEnv = "RELEASE_SIGNING_PUBKEY"
)

// DefaultReleasePubKey is the base64-encoded 32-byte Ed25519 release signing public key.
// Release builds inject it via -ldflags "-X git.packden.us/crueber/metis/internal/updater.DefaultReleasePubKey=<base64>".
// When empty, verification fails closed unless METIS_UPDATE_PUBKEY, RELEASE_SIGNING_PUBKEY, or an explicit override is provided.
var DefaultReleasePubKey = ""

// ErrNoPublicKey indicates no Ed25519 public key was embedded or configured.
var ErrNoPublicKey = errors.New("updater: no release signing public key configured (verification failed closed)")

// ResolvePublicKey resolves the Ed25519 public key in precedence order:
// explicit override > METIS_UPDATE_PUBKEY > RELEASE_SIGNING_PUBKEY > DefaultReleasePubKey.
func ResolvePublicKey(override string, getenv func(string) string) (ed25519.PublicKey, string, error) {
	candidates := []string{strings.TrimSpace(override)}
	if getenv != nil {
		candidates = append(candidates,
			strings.TrimSpace(getenv(PubKeyEnv)),
			strings.TrimSpace(getenv(ReleasePubKeyEnv)),
		)
	}
	candidates = append(candidates, strings.TrimSpace(DefaultReleasePubKey))

	for _, encoded := range candidates {
		if encoded == "" {
			continue
		}
		pub, err := ParsePublicKey(encoded)
		if err != nil {
			return nil, "", err
		}
		return pub, encoded, nil
	}
	return nil, "", ErrNoPublicKey
}

// ParsePublicKey decodes a base64-encoded 32-byte Ed25519 public key.
func ParsePublicKey(encoded string) (ed25519.PublicKey, error) {
	trimmed := strings.TrimSpace(encoded)
	if trimmed == "" {
		return nil, ErrNoPublicKey
	}
	raw, err := base64.StdEncoding.DecodeString(trimmed)
	if err != nil {
		return nil, fmt.Errorf("updater: invalid base64 public key: %w", err)
	}
	if len(raw) != ed25519.PublicKeySize {
		return nil, fmt.Errorf("updater: public key must decode to %d bytes, got %d", ed25519.PublicKeySize, len(raw))
	}
	return ed25519.PublicKey(raw), nil
}

// BuildSigningMessage constructs the domain-separated metis-release-v2 payload matching scripts/sign_release.go.
func BuildSigningMessage(sums []byte, version string) ([]byte, error) {
	v := strings.TrimSpace(version)
	if v == "" {
		return nil, errors.New("updater: release version is required for signature verification")
	}
	if strings.ContainsAny(v, "\r\n\x00") {
		return nil, fmt.Errorf("updater: release version %q contains invalid control characters", v)
	}
	sum := sha256.Sum256(sums)
	header := fmt.Sprintf("metis-release-v2\nversion=%s\nsha256=%x\n", v, sum)
	out := make([]byte, len(header)+len(sums))
	copy(out, header)
	copy(out[len(header):], sums)
	return out, nil
}

// VerifyChecksumsSignature verifies SHA256SUMS.sig against SHA256SUMS bound to the exact release tag.
func VerifyChecksumsSignature(sums, sigBytes []byte, version string, pub ed25519.PublicKey) error {
	if len(pub) != ed25519.PublicKeySize {
		return ErrNoPublicKey
	}
	if len(sums) == 0 {
		return errors.New("updater: empty SHA256SUMS manifest")
	}
	sig, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(sigBytes)))
	if err != nil {
		return fmt.Errorf("updater: invalid SHA256SUMS.sig base64: %w", err)
	}
	if len(sig) != ed25519.SignatureSize {
		return fmt.Errorf("updater: SHA256SUMS.sig must decode to %d bytes, got %d", ed25519.SignatureSize, len(sig))
	}
	payload, err := BuildSigningMessage(sums, version)
	if err != nil {
		return err
	}
	if !ed25519.Verify(pub, payload, sig) {
		return fmt.Errorf("updater: SHA256SUMS.sig verification failed for %s (wrong key, version mismatch, or tampered manifest)", version)
	}
	return nil
}

// ParseSHA256SUMS parses standard sha256sum output ("<64-hex>  <filename>" or "<64-hex> *<filename>").
func ParseSHA256SUMS(data []byte) (map[string]string, error) {
	entries := make(map[string]string)
	scanner := bufio.NewScanner(bytes.NewReader(data))
	scanner.Buffer(make([]byte, 0, 4096), 256*1024)
	lineNo := 0
	for scanner.Scan() {
		lineNo++
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			return nil, fmt.Errorf("updater: malformed SHA256SUMS line %d", lineNo)
		}
		digest := strings.ToLower(fields[0])
		if len(digest) != 64 {
			return nil, fmt.Errorf("updater: invalid SHA-256 digest length on line %d", lineNo)
		}
		if _, err := hex.DecodeString(digest); err != nil {
			return nil, fmt.Errorf("updater: invalid SHA-256 hex digest on line %d: %w", lineNo, err)
		}
		// Preserve filename after digest and delimiter ("  " or " *").
		idx := strings.Index(line, fields[0])
		rest := strings.TrimSpace(line[idx+len(fields[0]):])
		rest = strings.TrimPrefix(rest, "*")
		rest = strings.TrimPrefix(rest, "./")
		name := path.Base(strings.ReplaceAll(rest, "\\", "/"))
		if name == "" || name == "." || name == ".." || strings.ContainsRune(name, '\x00') {
			return nil, fmt.Errorf("updater: invalid artifact name on SHA256SUMS line %d", lineNo)
		}
		if prev, exists := entries[name]; exists && prev != digest {
			return nil, fmt.Errorf("updater: conflicting checksum entries for %q", name)
		}
		entries[name] = digest
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("updater: read SHA256SUMS: %w", err)
	}
	if len(entries) == 0 {
		return nil, errors.New("updater: SHA256SUMS contains no entries")
	}
	return entries, nil
}

// VerifyFileSHA256 verifies that the file at filePath has the exact expected lowercase SHA-256 hex digest.
func VerifyFileSHA256(filePath, expectedHex string) error {
	expectedHex = strings.ToLower(strings.TrimSpace(expectedHex))
	if len(expectedHex) != 64 {
		return fmt.Errorf("updater: invalid expected sha256 %q", expectedHex)
	}
	f, err := os.Open(filePath) // #nosec G304 -- filePath is staged inside updater's private temp dir
	if err != nil {
		return fmt.Errorf("updater: open staged artifact: %w", err)
	}
	defer f.Close()

	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return fmt.Errorf("updater: hash staged artifact: %w", err)
	}
	gotHex := hex.EncodeToString(h.Sum(nil))
	if subtle.ConstantTimeCompare([]byte(gotHex), []byte(expectedHex)) != 1 {
		return fmt.Errorf("updater: SHA-256 mismatch: expected %s, got %s", expectedHex, gotHex)
	}
	return nil
}
