package updater

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
)

const (
	maxArchiveEntries    = 1024
	maxArchiveFileBytes  = 200 << 20 // 200 MiB per file
	maxArchiveTotalBytes = 512 << 20 // 512 MiB extracted total
)

// ApplyResult summarizes a verified, atomically installed update.
type ApplyResult struct {
	PreviousVersion string `json:"previous_version"`
	NewVersion      string `json:"new_version"`
	TargetPath      string `json:"target_path"`
	IsAppBundle     bool   `json:"is_app_bundle"`
	AssetName       string `json:"asset_name"`
	NeedsRestart    bool   `json:"needs_restart"`
	SwappedOldPath  string `json:"swapped_old_path,omitempty"`
}

// DetectInstallTarget resolves the target path to replace (e.g., Metis.app on macOS desktop or the executable itself).
func DetectInstallTarget(exePath, goos string, kind Kind) (targetPath string, isAppBundle bool, err error) {
	if strings.TrimSpace(exePath) == "" {
		exePath, err = os.Executable()
		if err != nil {
			return "", false, fmt.Errorf("updater: locate current executable: %w", err)
		}
	}
	resolved, err := filepath.EvalSymlinks(exePath)
	if err == nil && resolved != "" {
		exePath = resolved
	}
	cleanExe := filepath.Clean(exePath)
	if kind == KindDesktop && goos == "darwin" {
		macOSDir := filepath.Dir(cleanExe)
		contentsDir := filepath.Dir(macOSDir)
		bundleDir := filepath.Dir(contentsDir)
		if filepath.Base(macOSDir) == "MacOS" &&
			filepath.Base(contentsDir) == "Contents" &&
			strings.HasSuffix(strings.ToLower(filepath.Base(bundleDir)), ".app") {
			return bundleDir, true, nil
		}
	}
	return cleanExe, false, nil
}

// CheckWritable verifies that targetPath's parent directory can stage and atomically rename the update.
func CheckWritable(targetPath string) error {
	clean := filepath.Clean(targetPath)
	if _, err := os.Stat(clean); err != nil {
		return fmt.Errorf("updater: inspect target %s: %w", clean, err)
	}
	parent := filepath.Dir(clean)
	probe, err := os.CreateTemp(parent, ".metis-write-check-*")
	if err != nil {
		return fmt.Errorf("updater: install location %s is not writable (%w); re-run with appropriate permissions or update via your package manager", clean, err)
	}
	probeName := probe.Name()
	_ = probe.Close()
	_ = os.Remove(probeName)
	return nil
}

// CleanupStaleBackup removes leftover .bak/.old binaries from a previous update (notably on Windows after relaunch).
func CleanupStaleBackup(exePath string) {
	if strings.TrimSpace(exePath) == "" {
		var err error
		exePath, err = os.Executable()
		if err != nil {
			return
		}
	}
	cleanExe := filepath.Clean(exePath)
	for _, suffix := range []string{".bak", ".old"} {
		_ = os.Remove(cleanExe + suffix)
	}
	if runtime.GOOS == "darwin" {
		if target, isBundle, err := DetectInstallTarget(cleanExe, "darwin", KindDesktop); err == nil && isBundle {
			_ = os.RemoveAll(target + ".bak")
		}
	}
}

// Apply downloads, cryptographically verifies (Ed25519 + SHA-256), stages, and atomically installs info.
func Apply(ctx context.Context, opts Options, info ReleaseInfo, exePath string, allowDowngrade bool) (ApplyResult, error) {
	opts = normalizeOptions(opts)

	pub, _, err := ResolvePublicKey(opts.PubKeyOverride, opts.Getenv)
	if err != nil {
		return ApplyResult{}, err
	}

	cmp, err := CompareVersion(info.TagName, opts.CurrentVersion)
	if err != nil {
		return ApplyResult{}, err
	}
	if cmp == 0 && !allowDowngrade {
		return ApplyResult{}, fmt.Errorf("updater: already running version %s", info.TagName)
	}
	if cmp < 0 && !allowDowngrade {
		return ApplyResult{}, fmt.Errorf("updater: refusing downgrade from %s to %s without --allow-downgrade", opts.CurrentVersion, info.TagName)
	}

	targetPath, isBundle, err := DetectInstallTarget(exePath, opts.GOOS, opts.Kind)
	if err != nil {
		return ApplyResult{}, err
	}
	if err := CheckWritable(targetPath); err != nil {
		return ApplyResult{}, err
	}

	httpClient, extraHosts, err := clientAndExtraHosts(opts)
	if err != nil {
		return ApplyResult{}, err
	}
	for _, u := range []string{info.SumsURL, info.SigURL, info.AssetURL} {
		if err := validateExternalURL(u, opts.AllowLoopbackFor, extraHosts); err != nil {
			return ApplyResult{}, err
		}
	}

	sumsBytes, err := downloadBytes(ctx, httpClient, info.SumsURL, maxSumsBytes)
	if err != nil {
		return ApplyResult{}, fmt.Errorf("updater: download SHA256SUMS: %w", err)
	}
	sigBytes, err := downloadBytes(ctx, httpClient, info.SigURL, maxSigBytes)
	if err != nil {
		return ApplyResult{}, fmt.Errorf("updater: download SHA256SUMS.sig: %w", err)
	}
	if err := VerifyChecksumsSignature(sumsBytes, sigBytes, info.TagName, pub); err != nil {
		return ApplyResult{}, err
	}

	sums, err := ParseSHA256SUMS(sumsBytes)
	if err != nil {
		return ApplyResult{}, err
	}
	expectedDigest, ok := sums[info.AssetName]
	if !ok {
		return ApplyResult{}, fmt.Errorf("updater: asset %q is not listed in signed SHA256SUMS", info.AssetName)
	}

	parentDir := filepath.Dir(targetPath)
	stageDir, err := os.MkdirTemp(parentDir, ".metis-update-stage-*")
	if err != nil {
		return ApplyResult{}, fmt.Errorf("updater: create staging dir: %w", err)
	}
	defer func() { _ = os.RemoveAll(stageDir) }()

	archivePath := filepath.Join(stageDir, path.Base(info.AssetName))
	if err := downloadFileWithSHA256(ctx, httpClient, info.AssetURL, archivePath, maxAssetBytes, expectedDigest); err != nil {
		return ApplyResult{}, err
	}

	stagedPayload, err := prepareStagedPayload(stageDir, archivePath, info.AssetName, opts.Kind, opts.GOOS, isBundle, targetPath)
	if err != nil {
		return ApplyResult{}, err
	}

	swappedOld, err := atomicSwapTarget(targetPath, stagedPayload, opts.GOOS)
	if err != nil {
		return ApplyResult{}, err
	}

	return ApplyResult{
		PreviousVersion: opts.CurrentVersion,
		NewVersion:      info.TagName,
		TargetPath:      targetPath,
		IsAppBundle:     isBundle,
		AssetName:       info.AssetName,
		NeedsRestart:    true,
		SwappedOldPath:  swappedOld,
	}, nil
}

func downloadBytes(ctx context.Context, client *http.Client, targetURL string, maxBytes int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "metis-updater/1.0")
	resp, err := client.Do(req) // #nosec G704 -- URL validated against pinned GitHub/allowlist and SSRF dial check
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("response exceeds %d byte limit", maxBytes)
	}
	return data, nil
}

func downloadFileWithSHA256(ctx context.Context, client *http.Client, targetURL, destPath string, maxBytes int64, expectedHex string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "metis-updater/1.0")
	resp, err := client.Do(req) // #nosec G704 -- URL validated against pinned GitHub/allowlist and SSRF dial check
	if err != nil {
		return fmt.Errorf("updater: download artifact: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("updater: download artifact returned HTTP %d", resp.StatusCode)
	}

	f, err := os.OpenFile(destPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600) // #nosec G304 -- destPath is inside private stageDir
	if err != nil {
		return fmt.Errorf("updater: create staged file: %w", err)
	}
	h := sha256.New()
	n, copyErr := io.Copy(io.MultiWriter(f, h), io.LimitReader(resp.Body, maxBytes+1))
	closeErr := f.Close()
	if copyErr != nil {
		return fmt.Errorf("updater: stream artifact: %w", copyErr)
	}
	if closeErr != nil {
		return fmt.Errorf("updater: close staged file: %w", closeErr)
	}
	if n > maxBytes {
		return fmt.Errorf("updater: artifact exceeded %d byte limit", maxBytes)
	}
	gotHex := hex.EncodeToString(h.Sum(nil))
	if gotHex != strings.ToLower(strings.TrimSpace(expectedHex)) {
		return fmt.Errorf("updater: artifact SHA-256 mismatch: expected %s, got %s", expectedHex, gotHex)
	}
	return nil
}

func prepareStagedPayload(stageDir, archivePath, assetName string, kind Kind, goos string, isBundle bool, targetPath string) (string, error) {
	if !strings.HasSuffix(strings.ToLower(assetName), ".tar.gz") {
		if err := os.Chmod(archivePath, 0o755); err != nil { // #nosec G302 -- staged executable must be runnable
			return "", fmt.Errorf("updater: chmod staged binary: %w", err)
		}
		return archivePath, nil
	}

	extractDir := filepath.Join(stageDir, "extracted")
	if err := os.MkdirAll(extractDir, 0o700); err != nil {
		return "", fmt.Errorf("updater: create extract dir: %w", err)
	}
	if err := extractTarGzSafely(archivePath, extractDir); err != nil {
		return "", err
	}

	if isBundle {
		appDir, err := findExtractedAppBundle(extractDir)
		if err != nil {
			return "", err
		}
		// Preserve the installed bundle name (typically Metis.app) while replacing contents atomically.
		destBundle := filepath.Join(stageDir, filepath.Base(targetPath))
		if err := os.Rename(appDir, destBundle); err != nil {
			return "", fmt.Errorf("updater: stage app bundle: %w", err)
		}
		return destBundle, nil
	}

	ext := ""
	if goos == "windows" {
		ext = ".exe"
	}
	wantBin := "metis" + ext
	if kind == KindDesktop {
		wantBin = "metis-desktop" + ext
	}
	binPath, err := findExtractedBinary(extractDir, wantBin)
	if err != nil {
		return "", err
	}
	if err := os.Chmod(binPath, 0o755); err != nil { // #nosec G302 -- staged executable must be runnable
		return "", fmt.Errorf("updater: chmod staged binary: %w", err)
	}
	destBin := filepath.Join(stageDir, filepath.Base(targetPath))
	if err := os.Rename(binPath, destBin); err != nil {
		return "", fmt.Errorf("updater: stage binary: %w", err)
	}
	return destBin, nil
}

func extractTarGzSafely(tarGzPath, destDir string) error {
	cleanDest := filepath.Clean(destDir)
	f, err := os.Open(tarGzPath) // #nosec G304 -- tarGzPath is inside private stageDir
	if err != nil {
		return fmt.Errorf("updater: open archive: %w", err)
	}
	defer f.Close()

	gz, err := gzip.NewReader(f)
	if err != nil {
		return fmt.Errorf("updater: open gzip stream: %w", err)
	}
	defer gz.Close()

	tr := tar.NewReader(gz)
	var entries int
	var totalBytes int64

	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("updater: read tar entry: %w", err)
		}
		entries++
		if entries > maxArchiveEntries {
			return fmt.Errorf("updater: archive exceeds maximum entry count (%d)", maxArchiveEntries)
		}

		rel, err := cleanSafeTarRelPath(hdr.Name)
		if err != nil {
			return err
		}
		if rel == "." {
			continue
		}

		outPath := filepath.Join(cleanDest, filepath.FromSlash(rel))
		if !strings.HasPrefix(outPath, cleanDest+string(os.PathSeparator)) {
			return fmt.Errorf("updater: tar path escapes staging dir: %q", hdr.Name)
		}

		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(outPath, 0o755); err != nil { // #nosec G301 -- application bundle directory requires 0755
				return fmt.Errorf("updater: create dir %s: %w", rel, err)
			}
		case tar.TypeReg:
			if hdr.Size < 0 || hdr.Size > maxArchiveFileBytes {
				return fmt.Errorf("updater: tar entry %q has invalid size %d", hdr.Name, hdr.Size)
			}
			if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil { // #nosec G301 -- application bundle directory requires 0755
				return fmt.Errorf("updater: create parent dir for %s: %w", rel, err)
			}
			mode := os.FileMode(0o644)
			if hdr.Mode&0o111 != 0 {
				mode = 0o755
			}
			out, err := os.OpenFile(outPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode) // #nosec G304 -- outPath verified inside cleanDest
			if err != nil {
				return fmt.Errorf("updater: create extracted file %s: %w", rel, err)
			}
			n, copyErr := io.Copy(out, io.LimitReader(tr, maxArchiveFileBytes+1))
			closeErr := out.Close()
			if copyErr != nil {
				return fmt.Errorf("updater: extract %s: %w", rel, copyErr)
			}
			if closeErr != nil {
				return fmt.Errorf("updater: close %s: %w", rel, closeErr)
			}
			if n > maxArchiveFileBytes {
				return fmt.Errorf("updater: extracted file %s exceeds %d bytes", rel, maxArchiveFileBytes)
			}
			totalBytes += n
			if totalBytes > maxArchiveTotalBytes {
				return fmt.Errorf("updater: extracted archive exceeds %d byte total limit", maxArchiveTotalBytes)
			}
		case tar.TypeXHeader, tar.TypeXGlobalHeader:
			continue
		default:
			return fmt.Errorf("updater: disallowed tar entry type %q for %q", hdr.Typeflag, hdr.Name)
		}
	}
	return nil
}

func cleanSafeTarRelPath(name string) (string, error) {
	if strings.ContainsRune(name, '\x00') {
		return "", errors.New("updater: archive entry contains NUL byte")
	}
	slashed := strings.ReplaceAll(strings.TrimSpace(name), "\\", "/")
	if strings.HasPrefix(slashed, "/") {
		return "", fmt.Errorf("updater: archive entry %q has absolute path", name)
	}
	if len(slashed) >= 2 && slashed[1] == ':' {
		return "", fmt.Errorf("updater: archive entry %q has drive prefix", name)
	}
	clean := path.Clean(slashed)
	if clean == ".." || strings.HasPrefix(clean, "../") {
		return "", fmt.Errorf("updater: archive entry %q attempts path traversal", name)
	}
	return clean, nil
}

func findExtractedAppBundle(extractDir string) (string, error) {
	var found string
	err := filepath.WalkDir(extractDir, func(p string, d os.DirEntry, werr error) error {
		if werr != nil {
			return werr
		}
		if d.IsDir() && strings.HasSuffix(strings.ToLower(d.Name()), ".app") {
			exe := filepath.Join(p, "Contents", "MacOS", "metis-desktop")
			if st, serr := os.Stat(exe); serr == nil && !st.IsDir() && st.Size() > 0 {
				found = p
				return filepath.SkipAll
			}
		}
		return nil
	})
	if err != nil {
		return "", fmt.Errorf("updater: scan extracted bundle: %w", err)
	}
	if found == "" {
		return "", errors.New("updater: Metis.app bundle not found in archive")
	}
	return found, nil
}

func findExtractedBinary(extractDir, binName string) (string, error) {
	var found string
	err := filepath.WalkDir(extractDir, func(p string, d os.DirEntry, werr error) error {
		if werr != nil {
			return werr
		}
		if !d.IsDir() && d.Name() == binName {
			// Avoid picking up a nested macOS .app binary when replacing a standalone binary unless no top binary exists.
			if strings.Contains(filepath.ToSlash(p), ".app/Contents/MacOS/") {
				return nil
			}
			if info, serr := d.Info(); serr == nil && info.Size() > 0 {
				found = p
				return filepath.SkipAll
			}
		}
		return nil
	})
	if err != nil {
		return "", fmt.Errorf("updater: scan extracted archive: %w", err)
	}
	if found == "" {
		return "", fmt.Errorf("updater: binary %q not found in archive", binName)
	}
	return found, nil
}

func atomicSwapTarget(targetPath, stagedPath, goos string) (string, error) {
	backupSuffix := ".bak"
	if goos == "windows" {
		// Windows cannot unlink a running .exe, so move it aside as .old and clean up on next launch.
		backupSuffix = ".old"
	}
	bakPath := targetPath + backupSuffix
	_ = os.RemoveAll(bakPath)

	if err := os.Rename(targetPath, bakPath); err != nil {
		return "", fmt.Errorf("updater: move existing target to backup: %w", err)
	}
	if err := os.Rename(stagedPath, targetPath); err != nil {
		_ = os.Rename(bakPath, targetPath)
		return "", fmt.Errorf("updater: install staged update (rolled back): %w", err)
	}
	if goos == "windows" {
		if err := os.Remove(bakPath); err != nil {
			return bakPath, nil
		}
		return "", nil
	}
	_ = os.RemoveAll(bakPath)
	return "", nil
}
