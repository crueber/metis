package blob

import (
	"bytes"
	"context"
	"encoding/binary"
	"hash/crc32"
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
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"git.packden.us/crueber/metis/internal/store"
)

func makePNG(t *testing.T, w, h int, withTextChunk bool) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	img.Set(0, 0, color.RGBA{R: 194, G: 89, B: 52, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	raw := buf.Bytes()
	if !withTextChunk {
		return raw
	}
	// Inject a tEXt chunk with secret GPS coordinates before IEND
	iendIdx := bytes.LastIndex(raw, []byte("IEND"))
	if iendIdx < 4 {
		t.Fatal("invalid png")
	}
	payload := []byte("Comment\x00GPS: 37.7749,-122.4194 EXIF_SECRET")
	var chunk bytes.Buffer
	_ = binary.Write(&chunk, binary.BigEndian, uint32(len(payload)))
	chunkTypeAndData := append([]byte("tEXt"), payload...)
	chunk.Write(chunkTypeAndData)
	_ = binary.Write(&chunk, binary.BigEndian, crc32.ChecksumIEEE(chunkTypeAndData))
	var out bytes.Buffer
	out.Write(raw[:iendIdx-4])
	out.Write(chunk.Bytes())
	out.Write(raw[iendIdx-4:])
	return out.Bytes()
}

func makeJPEGWithAPP1(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	img.Set(0, 0, color.RGBA{R: 20, G: 40, B: 60, A: 255})
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 95}); err != nil {
		t.Fatal(err)
	}
	raw := buf.Bytes()
	// Insert APP1 EXIF marker right after SOI (FF D8)
	exifPayload := []byte("Exif\x00\x00GPS-LAT-LON-SECRET")
	var app1 bytes.Buffer
	app1.Write([]byte{0xFF, 0xE1})
	_ = binary.Write(&app1, binary.BigEndian, uint16(len(exifPayload)+2))
	app1.Write(exifPayload)
	var out bytes.Buffer
	out.Write(raw[:2])
	out.Write(app1.Bytes())
	out.Write(raw[2:])
	return out.Bytes()
}

func makeAnimatedGIF(t *testing.T, w, h int) []byte {
	t.Helper()
	pal := color.Palette{color.Black, color.White}
	f1 := image.NewPaletted(image.Rect(0, 0, w, h), pal)
	f2 := image.NewPaletted(image.Rect(0, 0, w, h), pal)
	f2.SetColorIndex(0, 0, 1)
	var buf bytes.Buffer
	if err := gif.EncodeAll(&buf, &gif.GIF{
		Image: []*image.Paletted{f1, f2},
		Delay: []int{10, 10},
	}); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func makeWebPWithEXIF(t *testing.T, w, h int) []byte {
	t.Helper()
	// Build a minimal VP8X + VP8L + EXIF WebP container
	var vp8x bytes.Buffer
	vp8x.WriteString("VP8X")
	_ = binary.Write(&vp8x, binary.LittleEndian, uint32(10))
	vp8x.WriteByte(0x08) // EXIF flag
	vp8x.Write([]byte{0, 0, 0})
	wMinus1 := uint32(w - 1)
	hMinus1 := uint32(h - 1)
	vp8x.Write([]byte{byte(wMinus1), byte(wMinus1 >> 8), byte(wMinus1 >> 16)})
	vp8x.Write([]byte{byte(hMinus1), byte(hMinus1 >> 8), byte(hMinus1 >> 16)})

	var vp8l bytes.Buffer
	vp8l.WriteString("VP8L")
	_ = binary.Write(&vp8l, binary.LittleEndian, uint32(5))
	vp8l.WriteByte(0x2f)
	packed := wMinus1 | (hMinus1 << 14)
	_ = binary.Write(&vp8l, binary.LittleEndian, packed)
	vp8l.WriteByte(0) // pad to even

	exifData := []byte("GPS_EXIF_SECRET!")
	var exifChunk bytes.Buffer
	exifChunk.WriteString("EXIF")
	_ = binary.Write(&exifChunk, binary.LittleEndian, uint32(len(exifData)))
	exifChunk.Write(exifData)

	var body bytes.Buffer
	body.Write(vp8x.Bytes())
	body.Write(vp8l.Bytes())
	body.Write(exifChunk.Bytes())

	var out bytes.Buffer
	out.WriteString("RIFF")
	_ = binary.Write(&out, binary.LittleEndian, uint32(4+body.Len()))
	out.WriteString("WEBP")
	out.Write(body.Bytes())
	return out.Bytes()
}

func TestBlobIngestMIMEValidationAndSecurity(t *testing.T) {
	dir := t.TempDir()
	bs, err := NewStore(dir, 1024*1024, 2*1024*1024)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}

	// 1. SVG & HTML rejected outright with 415 even if declared as text/plain or image/svg+xml
	for _, tc := range []struct {
		name     string
		body     string
		declared string
	}{
		{"svg_declared", `<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`, "image/svg+xml"},
		{"svg_masquerading_text", `<svg onload="alert(1)"></svg>`, "text/plain"},
		{"html_declared", `<!DOCTYPE html><html><script>alert(1)</script></html>`, "text/html"},
		{"html_masquerading_md", `<html><body><script>evil()</script></body></html>`, "text/markdown"},
	} {
		_, err := bs.Ingest(strings.NewReader(tc.body), tc.declared, 0)
		if HTTPErrorStatus(err) != http.StatusUnsupportedMediaType {
			t.Fatalf("%s: expected 415, got err=%v status=%d", tc.name, err, HTTPErrorStatus(err))
		}
	}

	// 2. Declared MIME vs sniffed MIME mismatch -> 415
	pngData := makePNG(t, 16, 16, false)
	if _, err := bs.Ingest(bytes.NewReader(pngData), "image/jpeg", 0); HTTPErrorStatus(err) != http.StatusUnsupportedMediaType {
		t.Fatalf("PNG declared as JPEG should return 415, got %v", err)
	}

	// 3. Size cap (413) & Workspace quota cap (413)
	oversize := bytes.Repeat([]byte("a"), 1024*1024+1)
	if _, err := bs.Ingest(bytes.NewReader(oversize), "text/plain", 0); HTTPErrorStatus(err) != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversize file should return 413, got %v", err)
	}
	if _, err := bs.Ingest(strings.NewReader("hello"), "text/plain", 2*1024*1024); HTTPErrorStatus(err) != http.StatusRequestEntityTooLarge {
		t.Fatalf("exceeded workspace quota should return 413, got %v", err)
	}

	// 4. Valid PDF + Markdown + Serving headers (attachment disposition & nosniff)
	pdfBytes := []byte("%PDF-1.7\n1 0 obj\n<<>>\nendobj\n")
	pdfBlob, err := bs.Ingest(bytes.NewReader(pdfBytes), "application/pdf", 0)
	if err != nil {
		t.Fatalf("Ingest PDF: %v", err)
	}
	expectedPath := filepath.Join(dir, "blobs", pdfBlob.SHA256[0:2], pdfBlob.SHA256[2:4], pdfBlob.SHA256)
	if _, err := os.Stat(expectedPath); err != nil {
		t.Fatalf("expected content-addressed path %s: %v", expectedPath, err)
	}

	rec := httptest.NewRecorder()
	ServingHeaders(rec, pdfBlob.MIME, "Q4<script>.pdf", pdfBlob.SHA256)
	if rec.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("missing nosniff header")
	}
	if !strings.HasPrefix(rec.Header().Get("Content-Disposition"), "attachment;") {
		t.Fatalf("PDF must serve with Content-Disposition: attachment, got %q", rec.Header().Get("Content-Disposition"))
	}

	mdBlob, err := bs.Ingest(strings.NewReader("# Metis Heading\n\nPlain markdown."), "text/markdown", 0)
	if err != nil || mdBlob.MIME != "text/markdown" {
		t.Fatalf("Ingest markdown failed: blob=%+v err=%v", mdBlob, err)
	}
}

func TestBlobImageReencodeStripsMetadataAndChecksBounds(t *testing.T) {
	dir := t.TempDir()
	bs, err := NewStore(dir, DefaultMaxFileBytes, DefaultWorkspaceQuota)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}

	// 1. JPEG EXIF stripped on re-encode
	jpgWithExif := makeJPEGWithAPP1(t, 32, 24)
	if !bytes.Contains(jpgWithExif, []byte("GPS-LAT-LON-SECRET")) {
		t.Fatal("test fixture missing EXIF")
	}
	jpgBlob, err := bs.Ingest(bytes.NewReader(jpgWithExif), "image/jpeg", 0)
	if err != nil {
		t.Fatalf("Ingest JPEG: %v", err)
	}
	f, _, err := bs.Open(jpgBlob.SHA256)
	if err != nil {
		t.Fatalf("Open JPEG: %v", err)
	}
	storedJPG, _ := os.ReadFile(f.Name())
	_ = f.Close()
	if bytes.Contains(storedJPG, []byte("GPS-LAT-LON-SECRET")) {
		t.Fatalf("EXIF secret survived JPEG re-encode!")
	}
	if *jpgBlob.Width != 32 || *jpgBlob.Height != 24 {
		t.Fatalf("unexpected JPEG dimensions: %dx%d", *jpgBlob.Width, *jpgBlob.Height)
	}

	// 2. GIF re-encoded to static first frame
	animGIF := makeAnimatedGIF(t, 10, 10)
	gifBlob, err := bs.Ingest(bytes.NewReader(animGIF), "image/gif", 0)
	if err != nil {
		t.Fatalf("Ingest GIF: %v", err)
	}
	gf, _, err := bs.Open(gifBlob.SHA256)
	if err != nil {
		t.Fatal(err)
	}
	decodedGIF, err := gif.DecodeAll(gf)
	_ = gf.Close()
	if err != nil || len(decodedGIF.Image) != 1 {
		t.Fatalf("expected static 1-frame GIF after re-encode, got frames=%d err=%v", len(decodedGIF.Image), err)
	}

	// 3. WebP strips EXIF chunk and checks dimensions
	webpBytes := makeWebPWithEXIF(t, 100, 80)
	webpBlob, err := bs.Ingest(bytes.NewReader(webpBytes), "image/webp", 0)
	if err != nil {
		t.Fatalf("Ingest WebP: %v", err)
	}
	wf, _, err := bs.Open(webpBlob.SHA256)
	if err != nil {
		t.Fatal(err)
	}
	storedWebP, _ := os.ReadFile(wf.Name())
	_ = wf.Close()
	if bytes.Contains(storedWebP, []byte("GPS_EXIF_SECRET")) {
		t.Fatalf("EXIF survived WebP sanitization!")
	}

	// 4. Oversized dimensions (>8192px/side or >40MP) rejected
	hugeWebP := makeWebPWithEXIF(t, 9000, 100)
	if _, err := bs.Ingest(bytes.NewReader(hugeWebP), "image/webp", 0); HTTPErrorStatus(err) != http.StatusUnprocessableEntity {
		t.Fatalf("oversized image (>8192px) should return 422, got err=%v", err)
	}
	over40MPWebP := makeWebPWithEXIF(t, 7000, 7000) // 49 MP
	if _, err := bs.Ingest(bytes.NewReader(over40MPWebP), "image/webp", 0); HTTPErrorStatus(err) != http.StatusUnprocessableEntity {
		t.Fatalf(">40 MP image should return 422, got err=%v", err)
	}

	// 5. Path traversal / invalid SHA256 rejected
	if _, _, err := bs.Open("../../etc/passwd"); err != ErrInvalidSHA256 {
		t.Fatalf("expected ErrInvalidSHA256 on traversal input, got %v", err)
	}

	// 6. Delete removes blob cleanly
	if err := bs.Delete(webpBlob.SHA256); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, _, err := bs.Open(webpBlob.SHA256); err != ErrBlobNotFound {
		t.Fatalf("expected ErrBlobNotFound after Delete, got %v", err)
	}
	if err := bs.Delete(webpBlob.SHA256); err != nil {
		t.Fatalf("Delete idempotent missing file: %v", err)
	}

	// 7. PNG tEXt chunk stripped & content-addressed deduplication works
	pngWithSecret := makePNG(t, 20, 12, true)
	if !bytes.Contains(pngWithSecret, []byte("EXIF_SECRET")) {
		t.Fatal("png fixture missing tEXt secret")
	}
	png1, err := bs.Ingest(bytes.NewReader(pngWithSecret), "image/png", 0)
	if err != nil {
		t.Fatalf("Ingest PNG with tEXt: %v", err)
	}
	pf, _, err := bs.Open(png1.SHA256)
	if err != nil {
		t.Fatal(err)
	}
	storedPNG, _ := os.ReadFile(pf.Name())
	_ = pf.Close()
	if bytes.Contains(storedPNG, []byte("EXIF_SECRET")) {
		t.Fatalf("PNG tEXt secret survived re-encode!")
	}
	// Re-ingesting identical clean PNG deduplicates cleanly
	png2, err := bs.Ingest(bytes.NewReader(storedPNG), "", 0)
	if err != nil || png2.SHA256 != png1.SHA256 {
		t.Fatalf("expected deduplicated SHA256 %s, got %s err=%v", png1.SHA256, png2.SHA256, err)
	}

	// 8. Lossy VP8 WebP chunk parsing + ServingHeaders image/unknown checks
	var vp8Payload bytes.Buffer
	vp8Payload.Write([]byte{0x10, 0x00, 0x00, 0x9d, 0x01, 0x2a})
	_ = binary.Write(&vp8Payload, binary.LittleEndian, uint16(64))
	_ = binary.Write(&vp8Payload, binary.LittleEndian, uint16(48))
	var vp8Chunk bytes.Buffer
	vp8Chunk.WriteString("VP8 ")
	_ = binary.Write(&vp8Chunk, binary.LittleEndian, uint32(vp8Payload.Len()))
	vp8Chunk.Write(vp8Payload.Bytes())
	var vp8WebP bytes.Buffer
	vp8WebP.WriteString("RIFF")
	_ = binary.Write(&vp8WebP, binary.LittleEndian, uint32(4+vp8Chunk.Len()))
	vp8WebP.WriteString("WEBP")
	vp8WebP.Write(vp8Chunk.Bytes())
	vp8Blob, err := bs.Ingest(bytes.NewReader(vp8WebP.Bytes()), "image/webp", 0)
	if err != nil || *vp8Blob.Width != 64 || *vp8Blob.Height != 48 {
		t.Fatalf("VP8 lossy WebP failed: blob=%+v err=%v", vp8Blob, err)
	}

	imgRec := httptest.NewRecorder()
	ServingHeaders(imgRec, "image/png", "photo.png", png1.SHA256)
	if imgRec.Header().Get("Content-Disposition") != "" {
		t.Fatalf("images should not force Content-Disposition: attachment")
	}
	badRec := httptest.NewRecorder()
	ServingHeaders(badRec, "text/html", "..", "")
	if badRec.Header().Get("Content-Type") != "application/octet-stream" || !strings.Contains(badRec.Header().Get("Content-Disposition"), "download") {
		t.Fatalf("disallowed ServingHeaders fallback failed: %+v", badRec.Header())
	}
}

type yieldingBackend struct {
	inner    Backend
	onExists func(key string)
	onDelete func(key string)
}

func (b *yieldingBackend) Put(ctx context.Context, key string, r io.Reader) (int64, error) {
	return b.inner.Put(ctx, key, r)
}

func (b *yieldingBackend) Open(ctx context.Context, key string) (ReadSeekCloser, ObjectInfo, error) {
	return b.inner.Open(ctx, key)
}

func (b *yieldingBackend) Delete(ctx context.Context, key string) error {
	if b.onDelete != nil {
		b.onDelete(key)
	}
	return b.inner.Delete(ctx, key)
}

func (b *yieldingBackend) Exists(ctx context.Context, key string) (bool, error) {
	if b.onExists != nil {
		b.onExists(key)
	}
	return b.inner.Exists(ctx, key)
}

func TestBlobGCAndDeleteConcurrentReuploadSameSHANeverLosesBlob(t *testing.T) {
	ctx := context.Background()
	stDir := t.TempDir()
	st, err := store.Open(ctx, stDir, filepath.Join(stDir, "metis.db"), store.Options{NoLock: true})
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	u, err := st.CreateUser(ctx, "gc-race@example.com", "hash", "GC Race", true)
	if err != nil {
		t.Fatal(err)
	}
	ws, err := st.CreateWorkspace(ctx, "gc-race-ws", "GC Race WS", u.ID)
	if err != nil {
		t.Fatal(err)
	}

	localBackend, err := NewLocalFSBackend(filepath.Join(t.TempDir(), "remote-objects"))
	if err != nil {
		t.Fatal(err)
	}
	backend := &yieldingBackend{
		inner: localBackend,
		onExists: func(string) {
			runtime.Gosched()
			time.Sleep(1 * time.Millisecond)
		},
		onDelete: func(string) {
			runtime.Gosched()
			time.Sleep(1 * time.Millisecond)
		},
	}
	bs, err := NewStoreWithBackend(t.TempDir(), backend, DefaultMaxFileBytes, DefaultWorkspaceQuota)
	if err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	svc := NewService(st, bs, func() time.Time { return now })
	payload := []byte("deterministic content-addressed payload for GC race regression test")

	// Part 1: GCOrphanedBlobs vs concurrent Upload with identical SHA-256.
	for i := 0; i < 12; i++ {
		oldRec, err := svc.Upload(ctx, UploadInput{
			WorkspaceID:  ws.ID,
			UploaderID:   u.ID,
			Filename:     "reupload.txt",
			DeclaredMIME: "text/plain",
			Body:         bytes.NewReader(payload),
		})
		if err != nil {
			t.Fatalf("iter %d initial upload: %v", i, err)
		}
		if err := st.SoftDeleteFile(ctx, ws.ID, oldRec.ID, now.Add(-31*24*time.Hour)); err != nil {
			t.Fatalf("iter %d soft delete: %v", i, err)
		}

		var (
			wg        sync.WaitGroup
			newRec    store.FileRecord
			uploadErr error
			gcErr     error
		)
		wg.Add(2)
		go func() {
			defer wg.Done()
			_, gcErr = svc.GCOrphanedBlobs(ctx)
		}()
		go func() {
			defer wg.Done()
			newRec, uploadErr = svc.Upload(ctx, UploadInput{
				WorkspaceID:  ws.ID,
				UploaderID:   u.ID,
				Filename:     "reupload.txt",
				DeclaredMIME: "text/plain",
				Body:         bytes.NewReader(payload),
			})
		}()
		wg.Wait()

		if gcErr != nil {
			t.Fatalf("iter %d GCOrphanedBlobs error: %v", i, gcErr)
		}
		if uploadErr != nil {
			t.Fatalf("iter %d Upload error: %v", i, uploadErr)
		}

		rc, _, oerr := svc.OpenStream(ctx, newRec.SHA256)
		if oerr != nil {
			t.Fatalf("iter %d blob lost after concurrent GC + Upload: %v", i, oerr)
		}
		got, _ := io.ReadAll(rc)
		_ = rc.Close()
		if !bytes.Equal(got, payload) {
			t.Fatalf("iter %d blob payload corrupted: got %q", i, string(got))
		}
		if err := st.SoftDeleteFile(ctx, ws.ID, newRec.ID, now); err != nil {
			t.Fatalf("iter %d cleanup soft delete: %v", i, err)
		}
		if _, err := st.HardDeleteExpiredFiles(ctx, now.Add(time.Second)); err != nil {
			t.Fatalf("iter %d cleanup hard delete: %v", i, err)
		}
	}

	// Part 2: DeleteUnreferencedBlob (after trash purge) vs concurrent Upload with identical SHA-256.
	for i := 0; i < 12; i++ {
		seedRec, err := svc.Upload(ctx, UploadInput{
			WorkspaceID:  ws.ID,
			UploaderID:   u.ID,
			Filename:     "purge-reupload.txt",
			DeclaredMIME: "text/plain",
			Body:         bytes.NewReader(payload),
		})
		if err != nil {
			t.Fatalf("purge iter %d initial upload: %v", i, err)
		}
		if err := st.SoftDeleteFile(ctx, ws.ID, seedRec.ID, now.Add(-35*24*time.Hour)); err != nil {
			t.Fatalf("purge iter %d soft delete: %v", i, err)
		}
		if _, err := st.HardDeleteExpiredFiles(ctx, now); err != nil {
			t.Fatalf("purge iter %d hard delete: %v", i, err)
		}

		var (
			wg        sync.WaitGroup
			newRec    store.FileRecord
			uploadErr error
			delErr    error
		)
		wg.Add(2)
		go func() {
			defer wg.Done()
			delErr = svc.DeleteUnreferencedBlob(ctx, seedRec.SHA256)
		}()
		go func() {
			defer wg.Done()
			newRec, uploadErr = svc.Upload(ctx, UploadInput{
				WorkspaceID:  ws.ID,
				UploaderID:   u.ID,
				Filename:     "purge-reupload.txt",
				DeclaredMIME: "text/plain",
				Body:         bytes.NewReader(payload),
			})
		}()
		wg.Wait()

		if delErr != nil {
			t.Fatalf("purge iter %d DeleteUnreferencedBlob error: %v", i, delErr)
		}
		if uploadErr != nil {
			t.Fatalf("purge iter %d Upload error: %v", i, uploadErr)
		}

		rc, _, oerr := svc.OpenStream(ctx, newRec.SHA256)
		if oerr != nil {
			t.Fatalf("purge iter %d blob lost after concurrent DeleteUnreferencedBlob + Upload: %v", i, oerr)
		}
		got, _ := io.ReadAll(rc)
		_ = rc.Close()
		if !bytes.Equal(got, payload) {
			t.Fatalf("purge iter %d blob payload corrupted: got %q", i, string(got))
		}
		if err := st.SoftDeleteFile(ctx, ws.ID, newRec.ID, now); err != nil {
			t.Fatalf("purge iter %d cleanup soft delete: %v", i, err)
		}
		if _, err := st.HardDeleteExpiredFiles(ctx, now.Add(time.Second)); err != nil {
			t.Fatalf("purge iter %d cleanup hard delete: %v", i, err)
		}
		_ = svc.DeleteUnreferencedBlob(ctx, newRec.SHA256)
	}
}
