package blob

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type memObject struct {
	data    []byte
	modTime time.Time
}

type memSeekReader struct {
	*bytes.Reader
}

func (m memSeekReader) Close() error { return nil }

type memoryBackend struct {
	mu      sync.Mutex
	objects map[string]memObject
	puts    int
	opens   int
	deletes int
}

func newMemoryBackend() *memoryBackend {
	return &memoryBackend{objects: make(map[string]memObject)}
}

func (m *memoryBackend) Put(ctx context.Context, key string, r io.Reader) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if _, err := cleanKey(key); err != nil {
		return 0, err
	}
	b, err := io.ReadAll(r)
	if err != nil {
		return 0, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.puts++
	m.objects[key] = memObject{data: b, modTime: time.Unix(1700000000, 0).UTC()}
	return int64(len(b)), nil
}

func (m *memoryBackend) Open(ctx context.Context, key string) (ReadSeekCloser, ObjectInfo, error) {
	if err := ctx.Err(); err != nil {
		return nil, ObjectInfo{}, err
	}
	if _, err := cleanKey(key); err != nil {
		return nil, ObjectInfo{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.opens++
	obj, ok := m.objects[key]
	if !ok {
		return nil, ObjectInfo{}, ErrBlobNotFound
	}
	return memSeekReader{bytes.NewReader(obj.data)}, ObjectInfo{
		Size:    int64(len(obj.data)),
		ModTime: obj.modTime,
	}, nil
}

func (m *memoryBackend) Delete(ctx context.Context, key string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if _, err := cleanKey(key); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.deletes++
	delete(m.objects, key)
	return nil
}

func (m *memoryBackend) Exists(ctx context.Context, key string) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if _, err := cleanKey(key); err != nil {
		return false, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	_, ok := m.objects[key]
	return ok, nil
}

func makeAlphaPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			a := uint8(255)
			if x < w/2 {
				a = 128
			}
			img.SetNRGBA(x, y, color.NRGBA{R: 30, G: 140, B: 220, A: a})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func makeStaticGIF(t *testing.T, w, h int, transparent bool) []byte {
	t.Helper()
	c0 := color.RGBA{R: 10, G: 20, B: 30, A: 255}
	if transparent {
		c0 = color.RGBA{R: 0, G: 0, B: 0, A: 0}
	}
	pal := color.Palette{c0, color.RGBA{R: 200, G: 80, B: 40, A: 255}}
	img := image.NewPaletted(image.Rect(0, 0, w, h), pal)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			if x >= w/2 {
				img.SetColorIndex(x, y, 1)
			}
		}
	}
	var buf bytes.Buffer
	if err := gif.Encode(&buf, img, nil); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestLocalFSBackendOperationsPermissionsAndTraversal(t *testing.T) {
	ctx := context.Background()
	if _, err := NewLocalFSBackend("   "); err == nil {
		t.Fatal("expected error for empty rootDir")
	}

	root := t.TempDir()
	b, err := NewLocalFSBackend(filepath.Join(root, "objects"))
	if err != nil {
		t.Fatalf("NewLocalFSBackend: %v", err)
	}

	key := "ab/cd/test-object"
	payload := []byte("hello metis object backend")
	n, err := b.Put(ctx, key, bytes.NewReader(payload))
	if err != nil {
		t.Fatalf("Put: %v", err)
	}
	if n != int64(len(payload)) {
		t.Fatalf("Put wrote %d bytes, want %d", n, len(payload))
	}

	// Verify 0700 dirs and 0600 file permissions, plus no leftover .tmp files.
	fullPath := filepath.Join(b.RootDir(), filepath.FromSlash(key))
	fInfo, err := os.Stat(fullPath)
	if err != nil {
		t.Fatalf("Stat stored file: %v", err)
	}
	if perm := fInfo.Mode().Perm(); perm != 0o600 {
		t.Fatalf("file perm = %o, want 0600", perm)
	}
	dInfo, err := os.Stat(filepath.Dir(fullPath))
	if err != nil {
		t.Fatalf("Stat parent dir: %v", err)
	}
	if perm := dInfo.Mode().Perm(); perm != 0o700 {
		t.Fatalf("dir perm = %o, want 0700", perm)
	}
	entries, err := os.ReadDir(filepath.Dir(fullPath))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".tmp-") {
			t.Fatalf("unexpected leftover temp file %q", e.Name())
		}
	}

	// Exists & Open & Seek
	ok, err := b.Exists(ctx, key)
	if err != nil || !ok {
		t.Fatalf("Exists = (%v, %v), want (true, nil)", ok, err)
	}
	rc, objInfo, err := b.Open(ctx, key)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if objInfo.Size != int64(len(payload)) || objInfo.ModTime.IsZero() {
		t.Fatalf("unexpected ObjectInfo: %+v", objInfo)
	}
	if _, err := rc.Seek(6, io.SeekStart); err != nil {
		t.Fatalf("Seek: %v", err)
	}
	tail, err := io.ReadAll(rc)
	_ = rc.Close()
	if err != nil || string(tail) != "metis object backend" {
		t.Fatalf("Read after Seek = %q, err=%v", string(tail), err)
	}

	// Atomic overwrite
	updated := []byte("replaced payload")
	if _, err := b.Put(ctx, key, bytes.NewReader(updated)); err != nil {
		t.Fatalf("overwrite Put: %v", err)
	}
	rc2, _, err := b.Open(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	got2, _ := io.ReadAll(rc2)
	_ = rc2.Close()
	if string(got2) != string(updated) {
		t.Fatalf("overwrite content = %q, want %q", string(got2), string(updated))
	}

	// Delete & idempotent Delete & missing Open/Exists
	if err := b.Delete(ctx, key); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if err := b.Delete(ctx, key); err != nil {
		t.Fatalf("idempotent Delete: %v", err)
	}
	if ok, err := b.Exists(ctx, key); err != nil || ok {
		t.Fatalf("Exists after Delete = (%v, %v), want (false, nil)", ok, err)
	}
	if _, _, err := b.Open(ctx, key); !errors.Is(err, ErrBlobNotFound) {
		t.Fatalf("Open missing = %v, want ErrBlobNotFound", err)
	}

	// Opening a directory key fails cleanly.
	if _, _, err := b.Open(ctx, "ab/cd"); !errors.Is(err, ErrInvalidStorageKey) {
		t.Fatalf("Open dir = %v, want ErrInvalidStorageKey", err)
	}

	// Traversal / invalid key rejections across all methods.
	badKeys := []string{
		"",
		"/",
		"/etc/passwd",
		"../secret",
		"ab/../cd",
		"ab//cd",
		"ab/.",
		"ab\\cd",
		"ab\x00cd",
		"ab/",
	}
	for _, bad := range badKeys {
		if _, err := b.Put(ctx, bad, strings.NewReader("x")); !errors.Is(err, ErrInvalidStorageKey) {
			t.Fatalf("Put(%q) = %v, want ErrInvalidStorageKey", bad, err)
		}
		if _, _, err := b.Open(ctx, bad); !errors.Is(err, ErrInvalidStorageKey) {
			t.Fatalf("Open(%q) = %v, want ErrInvalidStorageKey", bad, err)
		}
		if err := b.Delete(ctx, bad); !errors.Is(err, ErrInvalidStorageKey) {
			t.Fatalf("Delete(%q) = %v, want ErrInvalidStorageKey", bad, err)
		}
		if _, err := b.Exists(ctx, bad); !errors.Is(err, ErrInvalidStorageKey) {
			t.Fatalf("Exists(%q) = %v, want ErrInvalidStorageKey", bad, err)
		}
	}

	// Nil reader and canceled context checks.
	if _, err := b.Put(ctx, "valid/key", nil); err == nil {
		t.Fatal("expected error on nil reader")
	}
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := b.Put(cctx, "valid/key", strings.NewReader("x")); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled Put = %v, want context.Canceled", err)
	}
	if _, _, err := b.Open(cctx, "valid/key"); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled Open = %v, want context.Canceled", err)
	}
	if err := b.Delete(cctx, "valid/key"); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled Delete = %v, want context.Canceled", err)
	}
	if _, err := b.Exists(cctx, "valid/key"); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled Exists = %v, want context.Canceled", err)
	}
}

func TestStoreWithCustomBackend(t *testing.T) {
	ctx := context.Background()
	mem := newMemoryBackend()
	bs, err := NewStoreWithBackend(t.TempDir(), mem, DefaultMaxFileBytes, DefaultWorkspaceQuota)
	if err != nil {
		t.Fatalf("NewStoreWithBackend: %v", err)
	}
	if bs.Backend() != mem {
		t.Fatal("Store.Backend did not return injected backend")
	}

	b1, err := bs.Ingest(strings.NewReader("custom backend text"), "text/plain", 0)
	if err != nil {
		t.Fatalf("Ingest: %v", err)
	}
	// Duplicate ingest skips second Put via Exists check.
	b2, err := bs.Ingest(strings.NewReader("custom backend text"), "text/plain", 0)
	if err != nil || b2.SHA256 != b1.SHA256 {
		t.Fatalf("duplicate Ingest failed: %+v err=%v", b2, err)
	}
	if mem.puts != 1 {
		t.Fatalf("expected 1 backend Put after deduplicated ingest, got %d", mem.puts)
	}

	rc, info, err := bs.OpenStream(ctx, b1.SHA256)
	if err != nil {
		t.Fatalf("OpenStream: %v", err)
	}
	got, _ := io.ReadAll(rc)
	_ = rc.Close()
	if string(got) != "custom backend text" || info.Size != int64(len(got)) {
		t.Fatalf("OpenStream mismatch: %q size=%d", string(got), info.Size)
	}

	if err := bs.Delete(b1.SHA256); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, _, err := bs.OpenStream(ctx, b1.SHA256); !errors.Is(err, ErrBlobNotFound) {
		t.Fatalf("OpenStream after Delete = %v, want ErrBlobNotFound", err)
	}
}

func TestGenerateImageVariantCases(t *testing.T) {
	// 1. Large landscape JPEG with APP1 EXIF -> thumb (400x200) & preview (1280x640), EXIF stripped.
	jpgBig := makeJPEGWithAPP1(t, 2400, 1200)
	thumbBytes, thumbMIME, err := GenerateImageVariant(bytes.NewReader(jpgBig), "image/jpeg", VariantThumbMaxEdge)
	if err != nil {
		t.Fatalf("GenerateImageVariant thumb JPEG: %v", err)
	}
	if thumbMIME != "image/jpeg" {
		t.Fatalf("thumb MIME = %q, want image/jpeg", thumbMIME)
	}
	if bytes.Contains(thumbBytes, []byte("GPS-LAT-LON-SECRET")) {
		t.Fatal("EXIF survived JPEG variant generation")
	}
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(thumbBytes))
	if err != nil || cfg.Width != 400 || cfg.Height != 200 {
		t.Fatalf("thumb JPEG dims = %dx%d err=%v, want 400x200", cfg.Width, cfg.Height, err)
	}

	prevBytes, prevMIME, err := GenerateImageVariant(bytes.NewReader(jpgBig), "image/jpeg", VariantPreviewMaxEdge)
	if err != nil {
		t.Fatalf("GenerateImageVariant preview JPEG: %v", err)
	}
	if prevMIME != "image/jpeg" {
		t.Fatalf("preview MIME = %q, want image/jpeg", prevMIME)
	}
	pcfg, err := jpeg.DecodeConfig(bytes.NewReader(prevBytes))
	if err != nil || pcfg.Width != 1280 || pcfg.Height != 640 {
		t.Fatalf("preview JPEG dims = %dx%d err=%v, want 1280x640", pcfg.Width, pcfg.Height, err)
	}

	// 2. Portrait PNG with tEXt secret -> PNG thumb (200x400), tEXt stripped.
	pngPortrait := makePNG(t, 800, 1600, true)
	pThumb, pMIME, err := GenerateImageVariant(bytes.NewReader(pngPortrait), "image/png", VariantThumbMaxEdge)
	if err != nil {
		t.Fatalf("GenerateImageVariant portrait PNG: %v", err)
	}
	if pMIME != "image/png" {
		t.Fatalf("portrait PNG variant MIME = %q, want image/png", pMIME)
	}
	if bytes.Contains(pThumb, []byte("EXIF_SECRET")) {
		t.Fatal("PNG tEXt secret survived variant generation")
	}
	pngCfg, err := png.DecodeConfig(bytes.NewReader(pThumb))
	if err != nil || pngCfg.Width != 200 || pngCfg.Height != 400 {
		t.Fatalf("portrait PNG dims = %dx%d err=%v, want 200x400", pngCfg.Width, pngCfg.Height, err)
	}

	// 3. PNG with alpha transparency preserves alpha channel.
	alphaPNG := makeAlphaPNG(t, 800, 800)
	aThumb, aMIME, err := GenerateImageVariant(bytes.NewReader(alphaPNG), "image/png", VariantThumbMaxEdge)
	if err != nil {
		t.Fatalf("GenerateImageVariant alpha PNG: %v", err)
	}
	if aMIME != "image/png" {
		t.Fatalf("alpha PNG MIME = %q, want image/png", aMIME)
	}
	decodedAlpha, err := png.Decode(bytes.NewReader(aThumb))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, alpha := decodedAlpha.At(10, 10).RGBA(); alpha == 0xffff {
		t.Fatalf("expected translucent alpha on left side, got opaque alpha=%d", alpha)
	}

	// 3b. Opaque PNG encodes as compact JPEG variant instead of 32-bit PNG.
	opaqueImg := image.NewNRGBA(image.Rect(0, 0, 1200, 600))
	for y := 0; y < 600; y++ {
		for x := 0; x < 1200; x++ {
			opaqueImg.SetNRGBA(x, y, color.NRGBA{
				R: uint8((x * 255) / 1200),
				G: uint8((y * 255) / 600),
				B: uint8(((x*x + y*y) >> 10) & 0xff),
				A: 255,
			})
		}
	}
	var opaqueBuf bytes.Buffer
	if err := png.Encode(&opaqueBuf, opaqueImg); err != nil {
		t.Fatal(err)
	}
	oThumb, oMIME, err := GenerateImageVariant(bytes.NewReader(opaqueBuf.Bytes()), "image/png", VariantThumbMaxEdge)
	if err != nil {
		t.Fatalf("GenerateImageVariant opaque PNG: %v", err)
	}
	if oMIME != "image/jpeg" {
		t.Fatalf("opaque PNG variant MIME = %q, want image/jpeg", oMIME)
	}
	ocfg, err := jpeg.DecodeConfig(bytes.NewReader(oThumb))
	if err != nil || ocfg.Width != 400 || ocfg.Height != 200 {
		t.Fatalf("opaque PNG thumb dims = %dx%d err=%v, want 400x200", ocfg.Width, ocfg.Height, err)
	}
	if len(oThumb) >= opaqueBuf.Len() {
		t.Fatalf("expected opaque PNG JPEG variant (%d B) smaller than original PNG (%d B)", len(oThumb), opaqueBuf.Len())
	}

	// 4. Static GIF: opaque -> JPEG, transparent -> PNG; animated GIF -> ErrVariantNotNeeded.
	opaqueGIF := makeStaticGIF(t, 800, 600, false)
	gThumb, gMIME, err := GenerateImageVariant(bytes.NewReader(opaqueGIF), "image/gif", VariantThumbMaxEdge)
	if err != nil || gMIME != "image/jpeg" {
		t.Fatalf("opaque GIF variant = (%q, %v), want (image/jpeg, nil)", gMIME, err)
	}
	gcfg, err := jpeg.DecodeConfig(bytes.NewReader(gThumb))
	if err != nil || gcfg.Width != 400 || gcfg.Height != 300 {
		t.Fatalf("opaque GIF dims = %dx%d err=%v, want 400x300", gcfg.Width, gcfg.Height, err)
	}

	transGIF := makeStaticGIF(t, 800, 600, true)
	gtThumb, gtMIME, err := GenerateImageVariant(bytes.NewReader(transGIF), "image/gif", VariantThumbMaxEdge)
	if err != nil || gtMIME != "image/png" {
		t.Fatalf("transparent GIF variant = (%q, %v), want (image/png, nil)", gtMIME, err)
	}
	gtcfg, err := png.DecodeConfig(bytes.NewReader(gtThumb))
	if err != nil || gtcfg.Width != 400 || gtcfg.Height != 300 {
		t.Fatalf("transparent GIF dims = %dx%d err=%v, want 400x300", gtcfg.Width, gtcfg.Height, err)
	}

	animGIF := makeAnimatedGIF(t, 800, 600)
	if _, _, err := GenerateImageVariant(bytes.NewReader(animGIF), "image/gif", VariantThumbMaxEdge); !errors.Is(err, ErrVariantNotNeeded) {
		t.Fatalf("animated GIF = %v, want ErrVariantNotNeeded", err)
	}

	// 5. No upscaling when <= maxEdge (including exact match).
	smallPNG := makePNG(t, 320, 240, false)
	if _, _, err := GenerateImageVariant(bytes.NewReader(smallPNG), "image/png", VariantThumbMaxEdge); !errors.Is(err, ErrVariantNotNeeded) {
		t.Fatalf("small PNG = %v, want ErrVariantNotNeeded", err)
	}
	exactPNG := makePNG(t, 400, 400, false)
	if _, _, err := GenerateImageVariant(bytes.NewReader(exactPNG), "image/png", VariantThumbMaxEdge); !errors.Is(err, ErrVariantNotNeeded) {
		t.Fatalf("exact PNG = %v, want ErrVariantNotNeeded", err)
	}

	// 6. Non-image MIME & invalid inputs & WebP fallback signal.
	if _, _, err := GenerateImageVariant(strings.NewReader("%PDF-1.7"), "application/pdf", VariantThumbMaxEdge); !errors.Is(err, ErrUnsupportedMediaType) {
		t.Fatalf("PDF = %v, want ErrUnsupportedMediaType", err)
	}
	if _, _, err := GenerateImageVariant(nil, "image/png", VariantThumbMaxEdge); !errors.Is(err, ErrInvalidImage) {
		t.Fatalf("nil reader = %v, want ErrInvalidImage", err)
	}
	if _, _, err := GenerateImageVariant(bytes.NewReader(smallPNG), "image/png", 0); !errors.Is(err, ErrInvalidImage) {
		t.Fatalf("zero maxEdge = %v, want ErrInvalidImage", err)
	}
	webp := makeWebPWithEXIF(t, 1200, 800)
	if _, _, err := GenerateImageVariant(bytes.NewReader(webp), "image/webp", VariantThumbMaxEdge); !errors.Is(err, image.ErrFormat) {
		t.Fatalf("WebP = %v, want image.ErrFormat", err)
	}
}

func TestOpenVariantCachingAndHTTPServing(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	bs, err := NewStore(t.TempDir(), DefaultMaxFileBytes, DefaultWorkspaceQuota)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	svc := NewService(st, bs, func() time.Time { return now })

	u, err := st.CreateUser(ctx, "variants@example.com", "hash", "Variant User", true)
	if err != nil {
		t.Fatal(err)
	}
	ws, err := st.CreateWorkspace(ctx, "var-ws", "Variant WS", u.ID)
	if err != nil {
		t.Fatal(err)
	}

	// Upload large JPEG (2000x1000), small PNG (200x150), large WebP (1000x800), and PDF.
	bigJPG := makeJPEGWithAPP1(t, 2000, 1000)
	recJPG, err := svc.Upload(ctx, UploadInput{
		WorkspaceID:  ws.ID,
		UploaderID:   u.ID,
		Filename:     "photo.jpg",
		DeclaredMIME: "image/jpeg",
		Body:         bytes.NewReader(bigJPG),
	})
	if err != nil {
		t.Fatalf("Upload JPEG: %v", err)
	}

	smallPNG := makePNG(t, 200, 150, false)
	recSmallPNG, err := svc.Upload(ctx, UploadInput{
		WorkspaceID:  ws.ID,
		UploaderID:   u.ID,
		Filename:     "icon.png",
		DeclaredMIME: "image/png",
		Body:         bytes.NewReader(smallPNG),
	})
	if err != nil {
		t.Fatalf("Upload small PNG: %v", err)
	}

	bigWebP := makeWebPWithEXIF(t, 1000, 800)
	recWebP, err := svc.Upload(ctx, UploadInput{
		WorkspaceID:  ws.ID,
		UploaderID:   u.ID,
		Filename:     "graphic.webp",
		DeclaredMIME: "image/webp",
		Body:         bytes.NewReader(bigWebP),
	})
	if err != nil {
		t.Fatalf("Upload WebP: %v", err)
	}

	recPDF, err := svc.Upload(ctx, UploadInput{
		WorkspaceID:  ws.ID,
		UploaderID:   u.ID,
		Filename:     "doc.pdf",
		DeclaredMIME: "application/pdf",
		Body:         strings.NewReader("%PDF-1.7\n1 0 obj\n<<>>\nendobj\n"),
	})
	if err != nil {
		t.Fatalf("Upload PDF: %v", err)
	}

	// 1. Empty / unknown size serves original with original ETag.
	for _, size := range []string{"", "unknown"} {
		_, rc, _, servedMIME, etag, err := svc.OpenVariant(ctx, ws.ID, recJPG.ID, size)
		if err != nil {
			t.Fatalf("OpenVariant(%q): %v", size, err)
		}
		origBytes, _ := io.ReadAll(rc)
		_ = rc.Close()
		if servedMIME != "image/jpeg" || etag != recJPG.SHA256 {
			t.Fatalf("OpenVariant(%q) mime=%q etag=%q", size, servedMIME, etag)
		}
		cfg, err := jpeg.DecodeConfig(bytes.NewReader(origBytes))
		if err != nil || cfg.Width != 2000 || cfg.Height != 1000 {
			t.Fatalf("expected original 2000x1000, got %dx%d err=%v", cfg.Width, cfg.Height, err)
		}
	}

	// 2. ?size=thumb generates & caches variant under variants/thumb/<aa>/<bb>/<sha256>.
	thumbKey := VariantStorageKey("thumb", recJPG.SHA256)
	if exists, err := bs.Backend().Exists(ctx, thumbKey); err != nil || exists {
		t.Fatalf("expected uncached variant before first request, exists=%v err=%v", exists, err)
	}
	_, rcThumb1, _, mimeThumb1, etagThumb1, err := svc.OpenVariant(ctx, ws.ID, recJPG.ID, "thumb")
	if err != nil {
		t.Fatalf("OpenVariant thumb 1: %v", err)
	}
	thumbBytes1, _ := io.ReadAll(rcThumb1)
	_ = rcThumb1.Close()
	if mimeThumb1 != "image/jpeg" || etagThumb1 != recJPG.SHA256+"-thumb" {
		t.Fatalf("unexpected thumb metadata: mime=%q etag=%q", mimeThumb1, etagThumb1)
	}
	if exists, err := bs.Backend().Exists(ctx, thumbKey); err != nil || !exists {
		t.Fatalf("expected cached variant %q after first request, exists=%v err=%v", thumbKey, exists, err)
	}

	// Second call serves from cache (verify even if original blob file is removed!).
	origPath, err := bs.BlobPath(recJPG.SHA256)
	if err != nil {
		t.Fatal(err)
	}
	origCopy, err := os.ReadFile(origPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(origPath); err != nil {
		t.Fatal(err)
	}
	_, rcThumb2, _, mimeThumb2, etagThumb2, err := svc.OpenVariant(ctx, ws.ID, recJPG.ID, "thumb")
	if err != nil {
		t.Fatalf("OpenVariant thumb cache hit: %v", err)
	}
	thumbBytes2, _ := io.ReadAll(rcThumb2)
	_ = rcThumb2.Close()
	if mimeThumb2 != "image/jpeg" || etagThumb2 != recJPG.SHA256+"-thumb" || !bytes.Equal(thumbBytes1, thumbBytes2) {
		t.Fatal("cached thumb response did not match initial generated thumb")
	}
	if err := os.WriteFile(origPath, origCopy, blobFilePerm); err != nil {
		t.Fatal(err)
	}

	// 3. Small PNG, WebP, and PDF fall back cleanly to original.
	_, rcSmall, _, smallMIME, smallETag, err := svc.OpenVariant(ctx, ws.ID, recSmallPNG.ID, "thumb")
	if err != nil {
		t.Fatalf("OpenVariant small PNG: %v", err)
	}
	_ = rcSmall.Close()
	if smallMIME != "image/png" || smallETag != recSmallPNG.SHA256 {
		t.Fatalf("small PNG should serve original: mime=%q etag=%q", smallMIME, smallETag)
	}
	if exists, _ := bs.Backend().Exists(ctx, VariantStorageKey("thumb", recSmallPNG.SHA256)); exists {
		t.Fatal("small PNG should not create cached variant")
	}

	_, rcWebP, _, webpMIME, webpETag, err := svc.OpenVariant(ctx, ws.ID, recWebP.ID, "thumb")
	if err != nil {
		t.Fatalf("OpenVariant WebP: %v", err)
	}
	_ = rcWebP.Close()
	if webpMIME != "image/webp" || webpETag != recWebP.SHA256 {
		t.Fatalf("WebP should fall back to original: mime=%q etag=%q", webpMIME, webpETag)
	}

	_, rcPDF, _, pdfMIME, pdfETag, err := svc.OpenVariant(ctx, ws.ID, recPDF.ID, "thumb")
	if err != nil {
		t.Fatalf("OpenVariant PDF: %v", err)
	}
	_ = rcPDF.Close()
	if pdfMIME != "application/pdf" || pdfETag != recPDF.SHA256 {
		t.Fatalf("PDF should serve original: mime=%q etag=%q", pdfMIME, pdfETag)
	}

	// 4. HTTP GET /f/{id}?size=thumb|preview simulation with http.ServeContent + ETag 304.
	mux := http.NewServeMux()
	mux.HandleFunc("GET /f/{fileID}", func(w http.ResponseWriter, r *http.Request) {
		rec, rc, modTime, servedMIME, etag, err := svc.OpenVariant(r.Context(), ws.ID, r.PathValue("fileID"), r.URL.Query().Get("size"))
		if err != nil {
			http.Error(w, err.Error(), HTTPErrorStatus(err))
			return
		}
		defer rc.Close()
		ServingHeaders(w, servedMIME, rec.Name, etag)
		http.ServeContent(w, r, rec.Name, modTime, rc)
	})

	reqThumb := httptest.NewRequest(http.MethodGet, "/f/"+recJPG.ID+"?size=thumb", nil)
	resThumb := httptest.NewRecorder()
	mux.ServeHTTP(resThumb, reqThumb)
	if resThumb.Code != http.StatusOK {
		t.Fatalf("GET /f/{id}?size=thumb status = %d", resThumb.Code)
	}
	if gotETag := resThumb.Header().Get("ETag"); gotETag != `"`+recJPG.SHA256+`-thumb"` {
		t.Fatalf("thumb ETag = %q", gotETag)
	}
	if resThumb.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatal("missing nosniff header on variant")
	}
	tcfg, err := jpeg.DecodeConfig(resThumb.Body)
	if err != nil || tcfg.Width != 400 || tcfg.Height != 200 {
		t.Fatalf("HTTP thumb dims = %dx%d err=%v, want 400x200", tcfg.Width, tcfg.Height, err)
	}

	// If-None-Match returns 304 Not Modified.
	req304 := httptest.NewRequest(http.MethodGet, "/f/"+recJPG.ID+"?size=thumb", nil)
	req304.Header.Set("If-None-Match", `"`+recJPG.SHA256+`-thumb"`)
	res304 := httptest.NewRecorder()
	mux.ServeHTTP(res304, req304)
	if res304.Code != http.StatusNotModified {
		t.Fatalf("If-None-Match status = %d, want 304", res304.Code)
	}

	// ?size=preview returns 1280x640.
	reqPrev := httptest.NewRequest(http.MethodGet, "/f/"+recJPG.ID+"?size=preview", nil)
	resPrev := httptest.NewRecorder()
	mux.ServeHTTP(resPrev, reqPrev)
	if resPrev.Code != http.StatusOK {
		t.Fatalf("GET /f/{id}?size=preview status = %d", resPrev.Code)
	}
	if gotETag := resPrev.Header().Get("ETag"); gotETag != `"`+recJPG.SHA256+`-preview"` {
		t.Fatalf("preview ETag = %q", gotETag)
	}
	pcfg, err := jpeg.DecodeConfig(resPrev.Body)
	if err != nil || pcfg.Width != 1280 || pcfg.Height != 640 {
		t.Fatalf("HTTP preview dims = %dx%d err=%v, want 1280x640", pcfg.Width, pcfg.Height, err)
	}

	// PDF with ?size=thumb preserves attachment Content-Disposition.
	reqPDF := httptest.NewRequest(http.MethodGet, "/f/"+recPDF.ID+"?size=thumb", nil)
	resPDF := httptest.NewRecorder()
	mux.ServeHTTP(resPDF, reqPDF)
	if resPDF.Code != http.StatusOK || !strings.HasPrefix(resPDF.Header().Get("Content-Disposition"), "attachment;") {
		t.Fatalf("PDF variant response code=%d cd=%q", resPDF.Code, resPDF.Header().Get("Content-Disposition"))
	}

	// Store.Delete removes original blob AND cached variants.
	if err := bs.Delete(recJPG.SHA256); err != nil {
		t.Fatalf("Store.Delete: %v", err)
	}
	if exists, _ := bs.Backend().Exists(ctx, VariantStorageKey("thumb", recJPG.SHA256)); exists {
		t.Fatal("expected thumb variant deleted with blob")
	}
	if exists, _ := bs.Backend().Exists(ctx, VariantStorageKey("preview", recJPG.SHA256)); exists {
		t.Fatal("expected preview variant deleted with blob")
	}

	// Soft-deleted file returns ErrBlobNotFound from OpenVariant.
	if err := svc.SoftDelete(ctx, ws.ID, recJPG.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, _, _, _, err := svc.OpenVariant(ctx, ws.ID, recJPG.ID, "thumb"); !errors.Is(err, ErrBlobNotFound) {
		t.Fatalf("OpenVariant after SoftDelete = %v, want ErrBlobNotFound", err)
	}
}

func TestOpenVariantFallsBackWhenVariantLargerThanOriginal(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	bs, err := NewStore(t.TempDir(), DefaultMaxFileBytes, DefaultWorkspaceQuota)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	svc := NewService(st, bs, func() time.Time { return now })

	u, err := st.CreateUser(ctx, "fallback@example.com", "hash", "Fallback User", true)
	if err != nil {
		t.Fatal(err)
	}
	ws, err := st.CreateWorkspace(ctx, "fallback-ws", "Fallback WS", u.ID)
	if err != nil {
		t.Fatal(err)
	}

	// Build a 401x401 1-bit paletted PNG with a fine transparent/opaque checkerboard.
	// Indexed PNG compresses very tightly, while bilinear downscaling to 400x400 NRGBA
	// creates blended 32-bit pixels whose PNG encoding is much larger than the original.
	pal := color.Palette{
		color.NRGBA{R: 0, G: 0, B: 0, A: 0},
		color.NRGBA{R: 220, G: 60, B: 40, A: 255},
	}
	pImg := image.NewPaletted(image.Rect(0, 0, 401, 401), pal)
	for y := 0; y < 401; y++ {
		for x := 0; x < 401; x++ {
			if (x+y)%2 == 0 {
				pImg.SetColorIndex(x, y, 1)
			}
		}
	}
	var rawBuf bytes.Buffer
	if err := (&png.Encoder{CompressionLevel: png.BestCompression}).Encode(&rawBuf, pImg); err != nil {
		t.Fatal(err)
	}

	rec, err := svc.Upload(ctx, UploadInput{
		WorkspaceID:  ws.ID,
		UploaderID:   u.ID,
		Filename:     "pattern.png",
		DeclaredMIME: "image/png",
		Body:         bytes.NewReader(rawBuf.Bytes()),
	})
	if err != nil {
		t.Fatalf("Upload: %v", err)
	}

	// Sanity check that GenerateImageVariant actually produces a larger variant for this input.
	origRC, origInfo, err := bs.OpenStream(ctx, rec.SHA256)
	if err != nil {
		t.Fatal(err)
	}
	origBytes, _ := io.ReadAll(origRC)
	_ = origRC.Close()
	genBytes, _, genErr := GenerateImageVariant(bytes.NewReader(origBytes), rec.MIME, VariantThumbMaxEdge)
	if genErr != nil {
		t.Fatalf("GenerateImageVariant: %v", genErr)
	}
	if int64(len(genBytes)) < origInfo.Size {
		t.Fatalf("expected generated variant (%d B) >= original (%d B) for test setup", len(genBytes), origInfo.Size)
	}

	// OpenVariant must fall back to the original blob and NOT cache a larger variant.
	_, rc, _, servedMIME, etag, err := svc.OpenVariant(ctx, ws.ID, rec.ID, "thumb")
	if err != nil {
		t.Fatalf("OpenVariant(thumb): %v", err)
	}
	gotBytes, _ := io.ReadAll(rc)
	_ = rc.Close()

	if servedMIME != rec.MIME || etag != rec.SHA256 {
		t.Fatalf("expected original fallback metadata mime=%q etag=%q, got mime=%q etag=%q", rec.MIME, rec.SHA256, servedMIME, etag)
	}
	if !bytes.Equal(gotBytes, origBytes) {
		t.Fatalf("expected OpenVariant fallback to return exact original bytes (%d B), got %d B", len(origBytes), len(gotBytes))
	}
	if exists, err := bs.Backend().Exists(ctx, VariantStorageKey("thumb", rec.SHA256)); err != nil || exists {
		t.Fatalf("expected no larger variant cached, exists=%v err=%v", exists, err)
	}
}
