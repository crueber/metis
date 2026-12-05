package blob

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	"image/gif"
	"image/jpeg"
	"image/png"
	"io"
	"math"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"git.packden.us/crueber/metis/internal/ids"
)

const (
	DefaultMaxFileBytes     int64 = 25 * 1024 * 1024        // 25 MiB
	DefaultWorkspaceQuota   int64 = 10 * 1024 * 1024 * 1024 // 10 GiB
	MaxImagePixels          int64 = 40_000_000              // 40 MP
	MaxImageSide            int   = 8192                    // 8192 px
	sniffBufferSize               = 4096
	defaultJPEGReencodeQual       = 85
	blobFilePerm                  = 0o600
	blobDirPerm                   = 0o700
)

var (
	ErrFileTooLarge           = errors.New("file exceeds 25 MiB limit")
	ErrWorkspaceQuotaExceeded = errors.New("workspace 10 GiB storage quota exceeded")
	ErrUnsupportedMediaType   = errors.New("unsupported or disallowed media type")
	ErrMIMEMismatch           = errors.New("declared MIME type does not match detected content")
	ErrInvalidImage           = errors.New("invalid or oversized image")
	ErrInvalidSHA256          = errors.New("invalid sha256 digest")
	ErrBlobNotFound           = errors.New("blob not found")
)

var allowedMIMEs = map[string]bool{
	"image/png":       true,
	"image/jpeg":      true,
	"image/webp":      true,
	"image/gif":       true,
	"application/pdf": true,
	"text/plain":      true,
	"text/markdown":   true,
}

// StoredBlob describes a validated, sanitized, content-addressed blob persisted on disk.
type StoredBlob struct {
	SHA256     string
	StorageKey string
	MIME       string
	SizeBytes  int64
	Width      *int
	Height     *int
}

type shaLockEntry struct {
	mu   sync.Mutex
	refs int
}

// Store manages content-addressed blobs under <dataDir>/blobs/<aa>/<bb>/<sha256>.
type Store struct {
	dataDir        string
	blobsDir       string
	tmpDir         string
	backend        Backend
	maxFileBytes   int64
	workspaceQuota int64
	shaMu          sync.Mutex
	shaLocks       map[string]*shaLockEntry
}

func (s *Store) lockSHA(sha256Hex string) func() {
	norm := strings.ToLower(strings.TrimSpace(sha256Hex))
	if norm == "" {
		return func() {}
	}
	s.shaMu.Lock()
	if s.shaLocks == nil {
		s.shaLocks = make(map[string]*shaLockEntry)
	}
	entry, ok := s.shaLocks[norm]
	if !ok {
		entry = &shaLockEntry{}
		s.shaLocks[norm] = entry
	}
	entry.refs++
	s.shaMu.Unlock()

	entry.mu.Lock()
	return func() {
		entry.mu.Unlock()
		s.shaMu.Lock()
		entry.refs--
		if entry.refs <= 0 {
			delete(s.shaLocks, norm)
		}
		s.shaMu.Unlock()
	}
}

// NewStore initializes a content-addressed blob store rooted at dataDir.
func NewStore(dataDir string, maxFileBytes, workspaceQuota int64) (*Store, error) {
	if dataDir == "" {
		return nil, errors.New("dataDir is required")
	}
	blobsDir := filepath.Join(dataDir, "blobs")
	backend, err := NewLocalFSBackend(blobsDir)
	if err != nil {
		return nil, fmt.Errorf("init local blob backend: %w", err)
	}
	return NewStoreWithBackend(dataDir, backend, maxFileBytes, workspaceQuota)
}

// NewStoreWithBackend initializes a content-addressed blob store rooted at dataDir
// using the supplied Backend for object persistence and streaming.
func NewStoreWithBackend(dataDir string, backend Backend, maxFileBytes, workspaceQuota int64) (*Store, error) {
	if dataDir == "" {
		return nil, errors.New("dataDir is required")
	}
	if backend == nil {
		return nil, errors.New("backend is required")
	}
	if maxFileBytes <= 0 {
		maxFileBytes = DefaultMaxFileBytes
	}
	if workspaceQuota <= 0 {
		workspaceQuota = DefaultWorkspaceQuota
	}
	blobsDir := filepath.Join(dataDir, "blobs")
	tmpDir := filepath.Join(dataDir, "tmp")
	if err := os.MkdirAll(blobsDir, blobDirPerm); err != nil {
		return nil, fmt.Errorf("create blobs dir: %w", err)
	}
	if err := os.MkdirAll(tmpDir, blobDirPerm); err != nil {
		return nil, fmt.Errorf("create tmp dir: %w", err)
	}
	return &Store{
		dataDir:        dataDir,
		blobsDir:       blobsDir,
		tmpDir:         tmpDir,
		backend:        backend,
		maxFileBytes:   maxFileBytes,
		workspaceQuota: workspaceQuota,
	}, nil
}

// Backend returns the object storage backend used by this Store.
func (s *Store) Backend() Backend {
	return s.backend
}

// Ingest streams r through data/tmp, enforces size and workspace quota limits,
// sniffs magic bytes against declaredMIME (rejecting SVG/HTML with ErrUnsupportedMediaType),
// validates and re-encodes images to strip EXIF/GPS/ICC metadata, and atomically moves
// the final content-addressed file into data/blobs/<aa>/<bb>/<sha256>.
func (s *Store) Ingest(r io.Reader, declaredMIME string, currentWorkspaceUsageBytes int64) (StoredBlob, error) {
	return s.ingestWithCommit(r, declaredMIME, currentWorkspaceUsageBytes, nil)
}

func (s *Store) ingestWithCommit(r io.Reader, declaredMIME string, currentWorkspaceUsageBytes int64, onCommit func(StoredBlob, func() error) error) (StoredBlob, error) {
	if currentWorkspaceUsageBytes >= s.workspaceQuota {
		return StoredBlob{}, ErrWorkspaceQuotaExceeded
	}

	normDeclared, err := normalizeMIME(declaredMIME)
	if err != nil {
		return StoredBlob{}, ErrUnsupportedMediaType
	}
	if normDeclared != "" && !allowedMIMEs[normDeclared] {
		return StoredBlob{}, ErrUnsupportedMediaType
	}

	// Stream into a temporary file while counting bytes and hashing.
	tmpRawPath := filepath.Join(s.tmpDir, "upload-"+ids.New())
	// #nosec G304 -- temp upload path is the blob tmp dir plus a random IDs.New() name
	tmpFile, err := os.OpenFile(tmpRawPath, os.O_CREATE|os.O_EXCL|os.O_RDWR, blobFilePerm)
	if err != nil {
		return StoredBlob{}, fmt.Errorf("create temp upload file: %w", err)
	}
	cleanupRaw := true
	defer func() {
		_ = tmpFile.Close()
		if cleanupRaw {
			_ = os.Remove(tmpRawPath)
		}
	}()

	limited := io.LimitReader(r, s.maxFileBytes+1)
	rawSize, err := io.Copy(tmpFile, limited)
	if err != nil {
		return StoredBlob{}, fmt.Errorf("stream upload: %w", err)
	}
	if rawSize == 0 {
		return StoredBlob{}, ErrUnsupportedMediaType
	}
	if rawSize > s.maxFileBytes {
		return StoredBlob{}, ErrFileTooLarge
	}
	if currentWorkspaceUsageBytes+rawSize > s.workspaceQuota {
		return StoredBlob{}, ErrWorkspaceQuotaExceeded
	}

	if _, err := tmpFile.Seek(0, io.SeekStart); err != nil {
		return StoredBlob{}, fmt.Errorf("seek temp file: %w", err)
	}
	sniffBuf := make([]byte, sniffBufferSize)
	n, err := io.ReadFull(tmpFile, sniffBuf)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return StoredBlob{}, fmt.Errorf("read sniff header: %w", err)
	}
	head := sniffBuf[:n]

	finalMIME, err := detectAndVerifyMIME(head, normDeclared)
	if err != nil {
		return StoredBlob{}, err
	}

	commitWithLock := func(tmpPath string, sb StoredBlob) error {
		unlock := s.lockSHA(sb.SHA256)
		defer unlock()
		commit := func() error {
			return s.commitTempFileLocked(tmpPath, sb.SHA256)
		}
		if onCommit != nil {
			return onCommit(sb, commit)
		}
		return commit()
	}

	// Non-image types (PDF, text/plain, text/markdown) can move directly after fsync.
	if !strings.HasPrefix(finalMIME, "image/") {
		if _, err := tmpFile.Seek(0, io.SeekStart); err != nil {
			return StoredBlob{}, fmt.Errorf("rewind for hash: %w", err)
		}
		h := sha256.New()
		if _, err := io.Copy(h, tmpFile); err != nil {
			return StoredBlob{}, fmt.Errorf("hash blob: %w", err)
		}
		sum := hex.EncodeToString(h.Sum(nil))
		if err := tmpFile.Sync(); err != nil {
			return StoredBlob{}, fmt.Errorf("fsync temp file: %w", err)
		}
		_ = tmpFile.Close()
		sb := StoredBlob{
			SHA256:     sum,
			StorageKey: StorageKey(sum),
			MIME:       finalMIME,
			SizeBytes:  rawSize,
		}
		if err := commitWithLock(tmpRawPath, sb); err != nil {
			return StoredBlob{}, err
		}
		cleanupRaw = false
		return sb, nil
	}

	// Images: decode, check <= 40 MP and <= 8192 px/side, re-encode to strip EXIF/GPS/ICC.
	if _, err := tmpFile.Seek(0, io.SeekStart); err != nil {
		return StoredBlob{}, fmt.Errorf("seek image temp file: %w", err)
	}
	sanitizedBytes, width, height, err := sanitizeImage(tmpFile, finalMIME)
	if err != nil {
		return StoredBlob{}, err
	}
	sanitizedSize := int64(len(sanitizedBytes))
	if sanitizedSize > s.maxFileBytes {
		return StoredBlob{}, ErrFileTooLarge
	}
	if currentWorkspaceUsageBytes+sanitizedSize > s.workspaceQuota {
		return StoredBlob{}, ErrWorkspaceQuotaExceeded
	}

	sumArr := sha256.Sum256(sanitizedBytes)
	sum := hex.EncodeToString(sumArr[:])

	tmpSanPath := filepath.Join(s.tmpDir, "san-"+ids.New())
	// #nosec G304 -- temp sanitize path is the blob tmp dir plus a random IDs.New() name
	sanFile, err := os.OpenFile(tmpSanPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, blobFilePerm)
	if err != nil {
		return StoredBlob{}, fmt.Errorf("create sanitized temp file: %w", err)
	}
	cleanupSan := true
	defer func() {
		_ = sanFile.Close()
		if cleanupSan {
			_ = os.Remove(tmpSanPath)
		}
	}()

	if _, err := sanFile.Write(sanitizedBytes); err != nil {
		return StoredBlob{}, fmt.Errorf("write sanitized image: %w", err)
	}
	if err := sanFile.Sync(); err != nil {
		return StoredBlob{}, fmt.Errorf("fsync sanitized image: %w", err)
	}
	_ = sanFile.Close()

	sb := StoredBlob{
		SHA256:     sum,
		StorageKey: StorageKey(sum),
		MIME:       finalMIME,
		SizeBytes:  sanitizedSize,
		Width:      &width,
		Height:     &height,
	}
	if err := commitWithLock(tmpSanPath, sb); err != nil {
		return StoredBlob{}, err
	}
	cleanupSan = false

	return sb, nil
}

func (s *Store) commitTempFileLocked(tmpPath, sha256Hex string) error {
	key := StorageKey(sha256Hex)
	if key == "" {
		return ErrInvalidSHA256
	}
	if s.backend != nil {
		if _, isLocal := s.backend.(*LocalFSBackend); !isLocal {
			exists, err := s.backend.Exists(context.Background(), key)
			if err != nil {
				return err
			}
			if exists {
				_ = os.Remove(tmpPath)
				return nil
			}
			// #nosec G304 -- tmpPath is created by Ingest inside s.tmpDir
			f, err := os.Open(tmpPath)
			if err != nil {
				return err
			}
			_, putErr := s.backend.Put(context.Background(), key, f)
			_ = f.Close()
			if putErr != nil {
				return putErr
			}
			_ = os.Remove(tmpPath)
			return nil
		}
	}

	destPath, err := s.BlobPath(sha256Hex)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(destPath), blobDirPerm); err != nil {
		return fmt.Errorf("create blob shard dir: %w", err)
	}
	if _, err := os.Stat(destPath); err == nil {
		// Content-addressed file already exists; discard temp duplicate.
		_ = os.Remove(tmpPath)
		return nil
	}
	if err := os.Rename(tmpPath, destPath); err != nil {
		return fmt.Errorf("rename blob into store: %w", err)
	}
	return nil
}

// StorageKey returns "<aa>/<bb>/<sha256>" for a validated 64-char hex digest.
func StorageKey(sha256Hex string) string {
	norm := strings.ToLower(strings.TrimSpace(sha256Hex))
	if !IsValidSHA256(norm) {
		return ""
	}
	return norm[0:2] + "/" + norm[2:4] + "/" + norm
}

// IsValidSHA256 reports whether s is a 64-char lowercase/uppercase hex SHA-256 string.
func IsValidSHA256(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}

// BlobPath returns the safe filesystem path under data/blobs/<aa>/<bb>/<sha256>.
func (s *Store) BlobPath(sha256Hex string) (string, error) {
	norm := strings.ToLower(strings.TrimSpace(sha256Hex))
	if !IsValidSHA256(norm) {
		return "", ErrInvalidSHA256
	}
	return filepath.Join(s.blobsDir, norm[0:2], norm[2:4], norm), nil
}

// Open opens a stored blob by SHA-256 digest.
func (s *Store) Open(sha256Hex string) (*os.File, os.FileInfo, error) {
	p, err := s.BlobPath(sha256Hex)
	if err != nil {
		return nil, nil, err
	}
	// #nosec G304 -- p comes from BlobPath, which only emits paths under blobsDir for a validated SHA-256
	f, err := os.Open(p)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil, ErrBlobNotFound
		}
		return nil, nil, err
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, nil, err
	}
	return f, info, nil
}

// OpenStream opens a stored blob by SHA-256 digest via the configured Backend.
func (s *Store) OpenStream(ctx context.Context, sha256Hex string) (ReadSeekCloser, ObjectInfo, error) {
	key := StorageKey(sha256Hex)
	if key == "" {
		return nil, ObjectInfo{}, ErrInvalidSHA256
	}
	if s.backend != nil {
		return s.backend.Open(ctx, key)
	}
	f, info, err := s.Open(sha256Hex)
	if err != nil {
		return nil, ObjectInfo{}, err
	}
	return f, ObjectInfo{Size: info.Size(), ModTime: info.ModTime()}, nil
}

// Delete removes a blob file (and any cached image variants) by SHA-256 digest (used by 30-day GC).
func (s *Store) Delete(sha256Hex string) error {
	unlock := s.lockSHA(sha256Hex)
	defer unlock()
	return s.deleteLocked(sha256Hex)
}

func (s *Store) deleteLocked(sha256Hex string) error {
	key := StorageKey(sha256Hex)
	if key == "" {
		return ErrInvalidSHA256
	}
	if s.backend != nil {
		if err := s.backend.Delete(context.Background(), key); err != nil {
			return err
		}
		for _, size := range []string{"thumb", "preview"} {
			if vKey := VariantStorageKey(size, sha256Hex); vKey != "" {
				_ = s.backend.Delete(context.Background(), vKey)
			}
		}
		return nil
	}
	p, err := s.BlobPath(sha256Hex)
	if err != nil {
		return err
	}
	err = os.Remove(p)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

// ServingHeaders writes safe HTTP response headers for serving a stored blob via GET /f/{id}.
// PDF and text files are forced to attachment disposition; SVG/HTML are never served.
func ServingHeaders(w http.ResponseWriter, mimeType, filename, sha256Hex string) {
	normMIME, err := normalizeMIME(mimeType)
	if err != nil || !allowedMIMEs[normMIME] {
		normMIME = "application/octet-stream"
	}
	w.Header().Set("Content-Type", normMIME)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if sha256Hex != "" {
		w.Header().Set("ETag", fmt.Sprintf("%q", strings.ToLower(sha256Hex)))
	}
	w.Header().Set("Cache-Control", "private, max-age=3600")

	if !strings.HasPrefix(normMIME, "image/") {
		safeName := sanitizeFilename(filename)
		w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": safeName}))
	}
}

// HTTPErrorStatus maps blob errors to RFC7807-aligned HTTP status codes.
func HTTPErrorStatus(err error) int {
	switch {
	case errors.Is(err, ErrFileTooLarge), errors.Is(err, ErrWorkspaceQuotaExceeded):
		return http.StatusRequestEntityTooLarge // 413
	case errors.Is(err, ErrUnsupportedMediaType), errors.Is(err, ErrMIMEMismatch):
		return http.StatusUnsupportedMediaType // 415
	case errors.Is(err, ErrInvalidImage):
		return http.StatusUnprocessableEntity // 422
	case errors.Is(err, ErrBlobNotFound):
		return http.StatusNotFound // 404
	default:
		return http.StatusInternalServerError
	}
}

func normalizeMIME(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", nil
	}
	mediaType, _, err := mime.ParseMediaType(trimmed)
	if err != nil {
		return "", err
	}
	return strings.ToLower(mediaType), nil
}

func detectAndVerifyMIME(head []byte, declared string) (string, error) {
	// Explicit reject for SVG / HTML / XML active markup regardless of declared MIME.
	if looksLikeSVGOrHTML(head) {
		return "", ErrUnsupportedMediaType
	}

	sniffedRaw := http.DetectContentType(head)
	sniffed, err := normalizeMIME(sniffedRaw)
	if err != nil {
		return "", ErrUnsupportedMediaType
	}

	// Refine magic-byte checks for WebP and PDF.
	if isWebPMagic(head) {
		sniffed = "image/webp"
	} else if isPDFMagic(head) {
		sniffed = "application/pdf"
	}

	if sniffed == "text/html" || sniffed == "image/svg+xml" || sniffed == "text/xml" || sniffed == "application/xml" {
		return "", ErrUnsupportedMediaType
	}

	// If declared MIME is empty, accept sniffed MIME only if allowlisted.
	if declared == "" {
		if !allowedMIMEs[sniffed] {
			return "", ErrUnsupportedMediaType
		}
		return sniffed, nil
	}

	if !allowedMIMEs[declared] {
		return "", ErrUnsupportedMediaType
	}

	// Allow text/markdown when http.DetectContentType identifies plain UTF-8 text.
	if declared == "text/markdown" && sniffed == "text/plain" {
		return "text/markdown", nil
	}

	if declared != sniffed {
		return "", ErrMIMEMismatch
	}
	return declared, nil
}

func looksLikeSVGOrHTML(head []byte) bool {
	trimmed := strings.ToLower(strings.TrimSpace(string(bytes.TrimPrefix(head, []byte("\xef\xbb\xbf")))))
	if trimmed == "" {
		return false
	}
	markers := []string{
		"<svg", "<!doctype html", "<html", "<head", "<body", "<script",
		"<iframe", "<object", "<embed", "<!entity",
	}
	for _, m := range markers {
		if strings.Contains(trimmed, m) {
			return true
		}
	}
	if strings.HasPrefix(trimmed, "<?xml") && strings.Contains(trimmed, "svg") {
		return true
	}
	return false
}

func isWebPMagic(head []byte) bool {
	return len(head) >= 12 && string(head[0:4]) == "RIFF" && string(head[8:12]) == "WEBP"
}

func isPDFMagic(head []byte) bool {
	trimmed := bytes.TrimLeft(head, " \t\r\n")
	return bytes.HasPrefix(trimmed, []byte("%PDF-"))
}

func sanitizeImage(f *os.File, mimeType string) ([]byte, int, int, error) {
	if mimeType == "image/webp" {
		raw, err := io.ReadAll(f)
		if err != nil {
			return nil, 0, 0, ErrInvalidImage
		}
		return sanitizeWebP(raw)
	}

	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return nil, 0, 0, ErrInvalidImage
	}

	var cfg image.Config
	var err error
	switch mimeType {
	case "image/png":
		cfg, err = png.DecodeConfig(f)
	case "image/jpeg":
		cfg, err = jpeg.DecodeConfig(f)
	case "image/gif":
		cfg, err = gif.DecodeConfig(f)
	default:
		return nil, 0, 0, ErrUnsupportedMediaType
	}
	if err != nil {
		return nil, 0, 0, ErrInvalidImage
	}
	if err := checkImageBounds(cfg.Width, cfg.Height); err != nil {
		return nil, 0, 0, err
	}

	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return nil, 0, 0, ErrInvalidImage
	}

	var out bytes.Buffer
	switch mimeType {
	case "image/png":
		img, err := png.Decode(f)
		if err != nil {
			return nil, 0, 0, ErrInvalidImage
		}
		if err := (&png.Encoder{CompressionLevel: png.BestCompression}).Encode(&out, img); err != nil {
			return nil, 0, 0, ErrInvalidImage
		}
	case "image/jpeg":
		img, err := jpeg.Decode(f)
		if err != nil {
			return nil, 0, 0, ErrInvalidImage
		}
		if err := jpeg.Encode(&out, img, &jpeg.Options{Quality: defaultJPEGReencodeQual}); err != nil {
			return nil, 0, 0, ErrInvalidImage
		}
	case "image/gif":
		g, err := gif.DecodeAll(f)
		if err != nil || len(g.Image) == 0 {
			return nil, 0, 0, ErrInvalidImage
		}
		// Static GIF: re-encode first frame only.
		if err := gif.Encode(&out, g.Image[0], nil); err != nil {
			return nil, 0, 0, ErrInvalidImage
		}
	}

	return out.Bytes(), cfg.Width, cfg.Height, nil
}

func checkImageBounds(w, h int) error {
	if w <= 0 || h <= 0 || w > MaxImageSide || h > MaxImageSide {
		return ErrInvalidImage
	}
	if int64(w)*int64(h) > MaxImagePixels {
		return ErrInvalidImage
	}
	return nil
}

// sanitizeWebP validates a WebP RIFF container, checks dimensions (<= 8192px, <= 40MP),
// and strips EXIF/XMP/ICCP metadata chunks without external dependencies.
func sanitizeWebP(raw []byte) ([]byte, int, int, error) {
	if len(raw) < 20 || !isWebPMagic(raw) {
		return nil, 0, 0, ErrInvalidImage
	}
	riffSize := binary.LittleEndian.Uint32(raw[4:8])
	if int64(riffSize)+8 > int64(len(raw)) {
		return nil, 0, 0, ErrInvalidImage
	}

	var chunksBuf bytes.Buffer
	width, height := 0, 0
	pos := 12
	end := int(riffSize) + 8

	for pos+8 <= end {
		fourCC := string(raw[pos : pos+4])
		chunkSize := int(binary.LittleEndian.Uint32(raw[pos+4 : pos+8]))
		paddedSize := chunkSize + (chunkSize & 1)
		if pos+8+paddedSize > end {
			return nil, 0, 0, ErrInvalidImage
		}
		payload := raw[pos+8 : pos+8+chunkSize]

		switch fourCC {
		case "VP8 ":
			// Lossy VP8 keyframe dimensions sit at offset 6..9 when frame tag bit0 == 0 and start code 0x9d 0x01 0x2a matches.
			if len(payload) >= 10 && payload[3] == 0x9d && payload[4] == 0x01 && payload[5] == 0x2a {
				w := int(binary.LittleEndian.Uint16(payload[6:8])) & 0x3fff
				h := int(binary.LittleEndian.Uint16(payload[8:10])) & 0x3fff
				if width == 0 {
					width, height = w, h
				}
			}
			chunksBuf.Write(raw[pos : pos+8+paddedSize])
		case "VP8L":
			if len(payload) >= 5 && payload[0] == 0x2f {
				b := binary.LittleEndian.Uint32(payload[1:5])
				w := int(b&0x3fff) + 1
				h := int((b>>14)&0x3fff) + 1
				if width == 0 {
					width, height = w, h
				}
			}
			chunksBuf.Write(raw[pos : pos+8+paddedSize])
		case "VP8X":
			if len(payload) < 10 {
				return nil, 0, 0, ErrInvalidImage
			}
			w := int(uint32(payload[4])|uint32(payload[5])<<8|uint32(payload[6])<<16) + 1
			h := int(uint32(payload[7])|uint32(payload[8])<<8|uint32(payload[9])<<16) + 1
			width, height = w, h
			// Clear ICCP (0x20), EXIF (0x08), XMP (0x04), Animation (0x02) flags.
			cleanPayload := make([]byte, len(payload))
			copy(cleanPayload, payload)
			cleanPayload[0] &^= 0x20 | 0x08 | 0x04 | 0x02
			chunksBuf.WriteString("VP8X")
			chunkLen, ok := lengthToUint32(len(cleanPayload))
			if !ok {
				return nil, 0, 0, ErrInvalidImage
			}
			_ = binary.Write(&chunksBuf, binary.LittleEndian, chunkLen)
			chunksBuf.Write(cleanPayload)
			if len(cleanPayload)%2 == 1 {
				chunksBuf.WriteByte(0)
			}
		case "EXIF", "XMP ", "ICCP":
			// Strip metadata chunks.
		default:
			chunksBuf.Write(raw[pos : pos+8+paddedSize])
		}

		pos += 8 + paddedSize
	}

	if err := checkImageBounds(width, height); err != nil {
		return nil, 0, 0, err
	}

	var out bytes.Buffer
	out.WriteString("RIFF")
	riffLen, ok := lengthToUint32(4 + chunksBuf.Len())
	if !ok {
		return nil, 0, 0, ErrInvalidImage
	}
	_ = binary.Write(&out, binary.LittleEndian, riffLen)
	out.WriteString("WEBP")
	out.Write(chunksBuf.Bytes())
	return out.Bytes(), width, height, nil
}

// lengthToUint32 converts a byte count to the uint32 used by RIFF length fields,
// reporting false when the count would overflow the on-disk field.
func lengthToUint32(n int) (uint32, bool) {
	if n < 0 || int64(n) > math.MaxUint32 {
		return 0, false
	}
	return uint32(n), true
}

func sanitizeFilename(name string) string {
	base := filepath.Base(strings.TrimSpace(name))
	if base == "" || base == "." || base == "/" || base == ".." {
		return "download"
	}
	var b strings.Builder
	for _, r := range base {
		if r < 32 || r == '"' || r == '\\' || r == '/' {
			continue
		}
		b.WriteRune(r)
	}
	if b.Len() == 0 {
		return "download"
	}
	return b.String()
}
