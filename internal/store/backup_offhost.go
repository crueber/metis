package store

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"golang.org/x/crypto/chacha20poly1305"
	"golang.org/x/crypto/hkdf"
)

const (
	backupEncMagicV1 = "METISENC1"
	backupEncMagicV2 = "METISENC2"
	backupEncKIDSize = 8
)

// RetentionPolicy defines tiered snapshot retention (defaults: 48 quarter-hourly, 14 daily, 8 weekly, 12 monthly).
type RetentionPolicy struct {
	QuarterHourly int
	Daily         int
	Weekly        int
	Monthly       int
}

var DefaultRetentionPolicy = RetentionPolicy{
	QuarterHourly: 48,
	Daily:         14,
	Weekly:        8,
	Monthly:       12,
}

type backupSnapshotEntry struct {
	base  string
	ts    time.Time
	files []string
}

func parseBackupBaseAndTime(name string) (base string, ts time.Time, ok bool) {
	trimmed := name
	for _, ext := range []string{".manifest.json", ".json", ".age", ".enc", ".db"} {
		if strings.HasSuffix(trimmed, ext) {
			trimmed = strings.TrimSuffix(trimmed, ext)
			break
		}
	}
	// Strip secondary .db if file was .db.age or .db.enc
	trimmed = strings.TrimSuffix(trimmed, ".db")

	var rawTS string
	switch {
	case strings.HasPrefix(trimmed, "metis-backup-"):
		rawTS = strings.TrimPrefix(trimmed, "metis-backup-")
	case strings.HasPrefix(trimmed, "metis-"):
		rawTS = strings.TrimPrefix(trimmed, "metis-")
	default:
		return "", time.Time{}, false
	}
	if len(rawTS) < len("20060102T150405Z") {
		return "", time.Time{}, false
	}
	// Support optional -NNN collision suffix after Z
	zIdx := strings.IndexByte(rawTS, 'Z')
	if zIdx < 0 {
		return "", time.Time{}, false
	}
	parsed, err := time.Parse("20060102T150405Z", rawTS[:zIdx+1])
	if err != nil {
		return "", time.Time{}, false
	}
	return trimmed, parsed.UTC(), true
}

// PruneBackups applies tiered 48/14/8/12 snapshot retention to destDir, deleting unretained
// snapshots and all their sidecar files (.db, .db.enc, .db.age, .manifest.json, .json).
// Returns the number of snapshots removed.
func PruneBackups(destDir string, policy RetentionPolicy) int {
	entries, err := os.ReadDir(destDir)
	if err != nil {
		return 0
	}

	byBase := make(map[string]*backupSnapshotEntry)
	for _, e := range entries {
		if e.IsDir() || e.Name() == "manifest.json" {
			continue
		}
		base, ts, ok := parseBackupBaseAndTime(e.Name())
		if !ok {
			continue
		}
		snap, exists := byBase[base]
		if !exists {
			snap = &backupSnapshotEntry{base: base, ts: ts}
			byBase[base] = snap
		}
		snap.files = append(snap.files, e.Name())
	}

	if len(byBase) == 0 {
		return 0
	}

	snaps := make([]*backupSnapshotEntry, 0, len(byBase))
	for _, s := range byBase {
		snaps = append(snaps, s)
	}
	// Sort newest first; break ties lexicographically descending by base name.
	sort.Slice(snaps, func(i, j int) bool {
		if !snaps[i].ts.Equal(snaps[j].ts) {
			return snaps[i].ts.After(snaps[j].ts)
		}
		return snaps[i].base > snaps[j].base
	})

	keep := make(map[string]bool)

	// Tier 1: Most recent N quarter-hourly snapshots (default 48)
	for i := 0; i < len(snaps) && i < policy.QuarterHourly; i++ {
		keep[snaps[i].base] = true
	}

	// Tier 2: Most recent snapshot per calendar day for the last Daily days (default 14)
	if policy.Daily > 0 {
		seenDays := make(map[string]bool)
		for _, s := range snaps {
			dayKey := s.ts.Format("2006-01-02")
			if seenDays[dayKey] {
				continue
			}
			if len(seenDays) >= policy.Daily {
				break
			}
			seenDays[dayKey] = true
			keep[s.base] = true
		}
	}

	// Tier 3: Most recent snapshot per ISO week for the last Weekly weeks (default 8)
	if policy.Weekly > 0 {
		seenWeeks := make(map[string]bool)
		for _, s := range snaps {
			yr, wk := s.ts.ISOWeek()
			wkKey := fmt.Sprintf("%04d-W%02d", yr, wk)
			if seenWeeks[wkKey] {
				continue
			}
			if len(seenWeeks) >= policy.Weekly {
				break
			}
			seenWeeks[wkKey] = true
			keep[s.base] = true
		}
	}

	// Tier 4: Most recent snapshot per calendar month for the last Monthly months (default 12)
	if policy.Monthly > 0 {
		seenMonths := make(map[string]bool)
		for _, s := range snaps {
			moKey := s.ts.Format("2006-01")
			if seenMonths[moKey] {
				continue
			}
			if len(seenMonths) >= policy.Monthly {
				break
			}
			seenMonths[moKey] = true
			keep[s.base] = true
		}
	}

	removed := 0
	for _, s := range snaps {
		if keep[s.base] {
			continue
		}
		for _, f := range s.files {
			_ = os.Remove(filepath.Join(destDir, f))
		}
		removed++
	}
	return removed
}

func normalizeBackupKeyMaterial(secret string) ([]byte, string, error) {
	trimmed := strings.TrimSpace(secret)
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
	if !hasSufficientBackupKeyEntropy(decoded) {
		return nil, "", errors.New("backup encryption key has insufficient entropy (must not be repeated/trivial bytes)")
	}
	return decoded, trimmed, nil
}

func hasSufficientBackupKeyEntropy(b []byte) bool {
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

func deriveBackupAEADKeyWithKID(secret string) (aeadKey []byte, kid []byte, keyIDHex string, err error) {
	ikm, _, err := normalizeBackupKeyMaterial(secret)
	if err != nil {
		return nil, nil, "", err
	}
	rKey := hkdf.New(sha256.New, ikm, []byte("metis-backup-v2"), []byte("xchacha20poly1305"))
	aeadKey = make([]byte, chacha20poly1305.KeySize)
	if _, err := io.ReadFull(rKey, aeadKey); err != nil {
		return nil, nil, "", err
	}
	rKID := hkdf.New(sha256.New, ikm, []byte("metis-backup-v2"), []byte("key-id"))
	kid = make([]byte, backupEncKIDSize)
	if _, err := io.ReadFull(rKID, kid); err != nil {
		return nil, nil, "", err
	}
	return aeadKey, kid, hex.EncodeToString(kid), nil
}

func deriveBackupAEADKeyV1(secret string) ([]byte, error) {
	trimmed := strings.TrimSpace(secret)
	if trimmed == "" {
		return nil, errors.New("backup encryption key is required")
	}
	r := hkdf.New(sha256.New, []byte(trimmed), []byte("metis-backup-v1"), []byte("xchacha20poly1305"))
	key := make([]byte, chacha20poly1305.KeySize)
	if _, err := io.ReadFull(r, key); err != nil {
		return nil, err
	}
	return key, nil
}

type manifestAADPayload struct {
	DBFile    string              `json:"db_file"`
	Timestamp time.Time           `json:"timestamp"`
	SHA256    string              `json:"sha256"`
	SizeBytes int64               `json:"size_bytes"`
	Blobs     []BlobManifestEntry `json:"blobs,omitempty"`
}

func canonicalManifestAAD(m BackupManifest) ([]byte, error) {
	blobs := make([]BlobManifestEntry, len(m.Blobs))
	copy(blobs, m.Blobs)
	for i := range blobs {
		blobs[i].SHA256 = strings.ToLower(strings.TrimSpace(blobs[i].SHA256))
		blobs[i].RelPath = filepath.ToSlash(blobs[i].RelPath)
	}
	sort.Slice(blobs, func(i, j int) bool {
		return blobs[i].RelPath < blobs[j].RelPath
	})
	payload := manifestAADPayload{
		DBFile:    m.DBFile,
		Timestamp: m.Timestamp.UTC(),
		SHA256:    strings.ToLower(strings.TrimSpace(m.SHA256)),
		SizeBytes: m.SizeBytes,
		Blobs:     blobs,
	}
	return json.Marshal(payload)
}

func resolveBackupManifestForAAD(filePath string, manifest *BackupManifest) (*BackupManifest, error) {
	if manifest != nil && strings.TrimSpace(manifest.SHA256) != "" {
		return manifest, nil
	}
	candidates := []string{SnapshotManifestPath(filePath)}
	if ext := filepath.Ext(filePath); ext != "" {
		alt := strings.TrimSuffix(filePath, ext) + ".manifest.json"
		if alt != candidates[0] {
			candidates = append(candidates, alt)
		}
	}
	for _, cand := range candidates {
		// #nosec G304 -- cand is derived from the operator backup path
		mb, err := os.ReadFile(cand)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return nil, fmt.Errorf("read backup manifest %s: %w", cand, err)
		}
		var parsed BackupManifest
		if err := json.Unmarshal(mb, &parsed); err != nil {
			return nil, fmt.Errorf("corrupt backup manifest %s: %w", cand, err)
		}
		if strings.TrimSpace(parsed.SHA256) == "" {
			return nil, fmt.Errorf("corrupt backup manifest %s: missing sha256", cand)
		}
		return &parsed, nil
	}
	return nil, nil
}

// EncryptBackupFile encrypts srcPath using the `age` CLI when ageRecipient is set and `age` is on PATH,
// or built-in XChaCha20-Poly1305 AEAD (from golang.org/x/crypto) otherwise.
func EncryptBackupFile(ctx context.Context, srcPath, backupKey, ageRecipient string) (outPath, cipherName, sha256Hex string, err error) {
	return EncryptBackupFileWithManifest(ctx, srcPath, backupKey, ageRecipient, nil)
}

// EncryptBackupFileWithManifest encrypts srcPath, binding the full snapshot manifest (when present)
// into the AEAD AAD and recording the derived key fingerprint (KeyID) on manifest.
func EncryptBackupFileWithManifest(ctx context.Context, srcPath, backupKey, ageRecipient string, manifest *BackupManifest) (outPath, cipherName, sha256Hex string, err error) {
	ageRecipient = strings.TrimSpace(ageRecipient)
	if ageRecipient != "" {
		if ageBin, lerr := exec.LookPath("age"); lerr == nil {
			outPath = srcPath + ".age"
			// #nosec G204 -- ageBin comes from exec.LookPath("age"); arguments are operator config, no shell
			cmd := exec.CommandContext(ctx, ageBin, "-r", ageRecipient, "-o", outPath, srcPath)
			if out, cerr := cmd.CombinedOutput(); cerr != nil {
				return "", "", "", fmt.Errorf("age encrypt failed: %w (%s)", cerr, strings.TrimSpace(string(out)))
			}
			_ = os.Chmod(outPath, 0600)
			sum, _, herr := hashAndSyncFile(outPath)
			if herr != nil {
				return "", "", "", herr
			}
			return outPath, "age", sum, nil
		}
		if strings.TrimSpace(backupKey) == "" {
			return "", "", "", errors.New("METIS_BACKUP_AGE_RECIPIENT set but age CLI not found and no fallback backup key configured")
		}
	}

	key, kid, keyIDHex, err := deriveBackupAEADKeyWithKID(backupKey)
	if err != nil {
		return "", "", "", err
	}
	aead, err := chacha20poly1305.NewX(key)
	if err != nil {
		return "", "", "", err
	}

	aadManifest, err := resolveBackupManifestForAAD(srcPath, manifest)
	if err != nil {
		return "", "", "", err
	}
	var aad []byte
	if aadManifest != nil {
		aad, err = canonicalManifestAAD(*aadManifest)
		if err != nil {
			return "", "", "", fmt.Errorf("encode backup manifest AAD: %w", err)
		}
	} else {
		aad = []byte(filepath.Base(srcPath))
	}
	if manifest != nil {
		manifest.KeyID = keyIDHex
	}

	// #nosec G304 -- srcPath is the local backup snapshot selected by the operator
	plaintext, err := os.ReadFile(srcPath)
	if err != nil {
		return "", "", "", err
	}
	nonce := make([]byte, chacha20poly1305.NonceSizeX)
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", "", "", err
	}
	ciphertext := aead.Seal(nil, nonce, plaintext, aad)

	outPath = srcPath + ".enc"
	var buf bytes.Buffer
	buf.Grow(len(backupEncMagicV2) + len(kid) + len(nonce) + len(ciphertext))
	buf.WriteString(backupEncMagicV2)
	buf.Write(kid)
	buf.Write(nonce)
	buf.Write(ciphertext)

	if err := os.WriteFile(outPath, buf.Bytes(), 0600); err != nil {
		return "", "", "", err
	}
	sum, _, err := hashAndSyncFile(outPath)
	if err != nil {
		return "", "", "", err
	}
	return outPath, "xchacha20poly1305", sum, nil
}

// DecryptBackupFile decrypts an encrypted .age or .enc backup archive to dstPath.
func DecryptBackupFile(ctx context.Context, srcPath, dstPath, backupKey, ageIdentityFile string) error {
	return DecryptBackupFileWithManifest(ctx, srcPath, dstPath, backupKey, ageIdentityFile, nil)
}

// DecryptBackupFileWithManifest decrypts an encrypted backup archive to dstPath, verifying
// key fingerprint (when METISENC2) and authenticating the bound snapshot manifest in AEAD AAD.
func DecryptBackupFileWithManifest(ctx context.Context, srcPath, dstPath, backupKey, ageIdentityFile string, manifest *BackupManifest) error {
	// #nosec G304 -- srcPath is the encrypted backup archive selected by the operator
	raw, err := os.ReadFile(srcPath)
	if err != nil {
		return err
	}
	isAge := strings.HasSuffix(srcPath, ".age") ||
		(manifest != nil && manifest.Cipher == "age") ||
		bytes.HasPrefix(raw, []byte("age-encryption.org/"))
	if isAge {
		ageBin, err := exec.LookPath("age")
		if err != nil {
			return fmt.Errorf("age CLI required to decrypt %s: %w", filepath.Base(srcPath), err)
		}
		if strings.TrimSpace(ageIdentityFile) == "" {
			return errors.New("age identity file is required to decrypt .age backup")
		}
		// #nosec G204 -- ageBin comes from exec.LookPath("age"); arguments are operator config, no shell
		cmd := exec.CommandContext(ctx, ageBin, "-d", "-i", ageIdentityFile, "-o", dstPath, srcPath)
		if out, cerr := cmd.CombinedOutput(); cerr != nil {
			return fmt.Errorf("age decrypt failed: %w (%s)", cerr, strings.TrimSpace(string(out)))
		}
		return os.Chmod(dstPath, 0600)
	}

	if bytes.HasPrefix(raw, []byte(backupEncMagicV2)) {
		minLen := len(backupEncMagicV2) + backupEncKIDSize + chacha20poly1305.NonceSizeX + chacha20poly1305.Overhead
		if len(raw) < minLen {
			return errors.New("invalid encrypted backup header")
		}
		key, gotKID, gotKeyIDHex, err := deriveBackupAEADKeyWithKID(backupKey)
		if err != nil {
			return err
		}
		kidStart := len(backupEncMagicV2)
		kidEnd := kidStart + backupEncKIDSize
		fileKID := raw[kidStart:kidEnd]
		if subtle.ConstantTimeCompare(fileKID, gotKID) != 1 {
			return fmt.Errorf("backup decryption failed: wrong key (archive key_id=%s, provided key_id=%s)", hex.EncodeToString(fileKID), gotKeyIDHex)
		}
		aead, err := chacha20poly1305.NewX(key)
		if err != nil {
			return err
		}
		nonceStart := kidEnd
		nonceEnd := nonceStart + chacha20poly1305.NonceSizeX
		nonce := raw[nonceStart:nonceEnd]
		ciphertext := raw[nonceEnd:]

		aadManifest, err := resolveBackupManifestForAAD(srcPath, manifest)
		if err != nil {
			return err
		}
		var aad []byte
		if aadManifest != nil {
			aad, err = canonicalManifestAAD(*aadManifest)
			if err != nil {
				return fmt.Errorf("encode backup manifest AAD: %w", err)
			}
		} else {
			aad = []byte(strings.TrimSuffix(filepath.Base(srcPath), ".enc"))
		}

		plaintext, err := aead.Open(nil, nonce, ciphertext, aad)
		if err != nil {
			return fmt.Errorf("backup decryption/authentication failed: %w", err)
		}
		// #nosec G703 -- dstPath is the operator-supplied restore destination, not request input
		return os.WriteFile(dstPath, plaintext, 0600)
	}

	if bytes.HasPrefix(raw, []byte(backupEncMagicV1)) {
		minLen := len(backupEncMagicV1) + chacha20poly1305.NonceSizeX + chacha20poly1305.Overhead
		if len(raw) < minLen {
			return errors.New("invalid encrypted backup header")
		}
		key, err := deriveBackupAEADKeyV1(backupKey)
		if err != nil {
			return err
		}
		aead, err := chacha20poly1305.NewX(key)
		if err != nil {
			return err
		}
		nonceStart := len(backupEncMagicV1)
		nonceEnd := nonceStart + chacha20poly1305.NonceSizeX
		nonce := raw[nonceStart:nonceEnd]
		ciphertext := raw[nonceEnd:]
		aad := []byte(strings.TrimSuffix(filepath.Base(srcPath), ".enc"))
		plaintext, err := aead.Open(nil, nonce, ciphertext, aad)
		if err != nil {
			return fmt.Errorf("backup decryption/authentication failed: %w", err)
		}
		// #nosec G703 -- dstPath is the operator-supplied restore destination, not request input
		return os.WriteFile(dstPath, plaintext, 0600)
	}

	return errors.New("invalid encrypted backup header")
}

// ShipBackupOffhost encrypts localDBPath and ships the encrypted artifact + per-snapshot manifest
// to target (supporting file:// / local directory paths and http(s):// PUT endpoints).
func ShipBackupOffhost(ctx context.Context, localDBPath string, manifest *BackupManifest, target, backupKey, ageRecipient string, now time.Time) error {
	target = strings.TrimSpace(target)
	if target == "" {
		return nil
	}

	encPath, cipherName, encSum, err := EncryptBackupFileWithManifest(ctx, localDBPath, backupKey, ageRecipient, manifest)
	if err != nil {
		return fmt.Errorf("encrypt backup for off-host shipping: %w", err)
	}

	manifest.Encrypted = true
	manifest.Cipher = cipherName
	manifest.EncryptedFile = filepath.Base(encPath)
	manifest.EncryptedSHA256 = encSum
	manifest.OffhostTarget = sanitizeBackupTargetForManifest(target)

	snapManifestPath := SnapshotManifestPath(localDBPath)
	if err := writeBackupManifestFiles(filepath.Dir(localDBPath), snapManifestPath, *manifest); err != nil {
		return err
	}

	// Route based on target scheme
	if strings.HasPrefix(target, "http://") || strings.HasPrefix(target, "https://") {
		baseURL := strings.TrimRight(target, "/")
		if err := httpPutFile(ctx, baseURL+"/"+url.PathEscape(filepath.Base(encPath)), encPath, "application/octet-stream"); err != nil {
			return err
		}
		if err := httpPutFile(ctx, baseURL+"/"+url.PathEscape(filepath.Base(snapManifestPath)), snapManifestPath, "application/json"); err != nil {
			return err
		}
		return nil
	}

	dstDir := target
	if strings.HasPrefix(target, "file://") {
		u, err := url.Parse(target)
		if err != nil {
			return fmt.Errorf("invalid file:// backup target: %w", err)
		}
		dstDir = u.Path
	}
	if err := os.MkdirAll(dstDir, 0700); err != nil {
		return fmt.Errorf("create off-host backup dir: %w", err)
	}
	if err := copyAndSyncFile(encPath, filepath.Join(dstDir, filepath.Base(encPath)), 0600); err != nil {
		return fmt.Errorf("ship encrypted backup: %w", err)
	}
	if err := copyAndSyncFile(snapManifestPath, filepath.Join(dstDir, filepath.Base(snapManifestPath)), 0600); err != nil {
		return fmt.Errorf("ship backup manifest: %w", err)
	}
	PruneBackups(dstDir, DefaultRetentionPolicy)
	return nil
}

func sanitizeBackupTargetForManifest(target string) string {
	if u, err := url.Parse(target); err == nil && u.Scheme != "" {
		u.User = nil
		u.RawQuery = ""
		return u.String()
	}
	return target
}

func httpPutFile(ctx context.Context, dstURL, srcPath, contentType string) error {
	// #nosec G304 -- srcPath is the local backup artifact staged for off-host upload
	f, err := os.Open(srcPath)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, dstURL, f)
	if err != nil {
		return err
	}
	req.ContentLength = info.Size()
	req.Header.Set("Content-Type", contentType)

	client := &http.Client{Timeout: 2 * time.Minute}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("off-host PUT %s failed: %w", dstURL, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("off-host PUT %s returned HTTP %d: %s", dstURL, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return nil
}
