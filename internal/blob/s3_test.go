package blob

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"git.packden.us/crueber/metis/internal/ids"
	"git.packden.us/crueber/metis/internal/store"
)

type mockS3Object struct {
	data        []byte
	contentType string
	modTime     time.Time
}

type mockS3Server struct {
	t         *testing.T
	accessKey string
	secretKey string
	region    string
	bucket    string
	maxKeys   int

	mu       sync.Mutex
	objects  map[string]mockS3Object
	requests []string
}

func newMockS3Server(t *testing.T, bucket, accessKey, secretKey, region string) (*mockS3Server, *httptest.Server) {
	t.Helper()
	m := &mockS3Server{
		t:         t,
		accessKey: accessKey,
		secretKey: secretKey,
		region:    region,
		bucket:    bucket,
		objects:   make(map[string]mockS3Object),
	}
	srv := httptest.NewServer(http.HandlerFunc(m.serveHTTP))
	t.Cleanup(srv.Close)
	return m, srv
}

func (m *mockS3Server) serveHTTP(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, "read body failed", http.StatusBadRequest)
		return
	}
	if err := m.verifySigV4(r, body); err != nil {
		http.Error(w, "sigv4 verification failed: "+err.Error(), http.StatusForbidden)
		return
	}

	m.mu.Lock()
	m.requests = append(m.requests, r.Method+" "+r.URL.RequestURI())
	m.mu.Unlock()

	bucketPrefix := "/" + m.bucket
	if r.URL.Path == bucketPrefix && r.URL.Query().Get("list-type") == "2" {
		m.handleListV2(w, r)
		return
	}
	if !strings.HasPrefix(r.URL.Path, bucketPrefix+"/") {
		http.Error(w, "unknown bucket path: "+r.URL.Path, http.StatusNotFound)
		return
	}
	key := strings.TrimPrefix(r.URL.Path, bucketPrefix+"/")

	switch r.Method {
	case http.MethodPut:
		ct := strings.TrimSpace(r.Header.Get("Content-Type"))
		if ct == "" {
			ct = "application/octet-stream"
		}
		m.mu.Lock()
		m.objects[key] = mockS3Object{
			data:        append([]byte(nil), body...),
			contentType: ct,
			modTime:     time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC),
		}
		m.mu.Unlock()
		w.WriteHeader(http.StatusOK)
	case http.MethodGet:
		m.mu.Lock()
		obj, ok := m.objects[key]
		m.mu.Unlock()
		if !ok {
			http.NotFound(w, r)
			return
		}
		if obj.contentType != "" {
			w.Header().Set("Content-Type", obj.contentType)
		}
		w.Header().Set("Last-Modified", obj.modTime.UTC().Format(http.TimeFormat))
		w.Header().Set("Content-Length", strconv.Itoa(len(obj.data)))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(obj.data)
	case http.MethodHead:
		m.mu.Lock()
		obj, ok := m.objects[key]
		m.mu.Unlock()
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if obj.contentType != "" {
			w.Header().Set("Content-Type", obj.contentType)
		}
		w.Header().Set("Last-Modified", obj.modTime.UTC().Format(http.TimeFormat))
		w.Header().Set("Content-Length", strconv.Itoa(len(obj.data)))
		w.WriteHeader(http.StatusOK)
	case http.MethodDelete:
		m.mu.Lock()
		_, ok := m.objects[key]
		delete(m.objects, key)
		m.mu.Unlock()
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (m *mockS3Server) handleListV2(w http.ResponseWriter, r *http.Request) {
	prefix := r.URL.Query().Get("prefix")
	token := r.URL.Query().Get("continuation-token")

	m.mu.Lock()
	var matched []string
	for k := range m.objects {
		if prefix == "" || strings.HasPrefix(k, prefix) {
			matched = append(matched, k)
		}
	}
	m.mu.Unlock()
	sort.Strings(matched)

	start := 0
	if token != "" {
		idx, err := strconv.Atoi(token)
		if err == nil && idx >= 0 && idx <= len(matched) {
			start = idx
		}
	}
	end := len(matched)
	isTruncated := false
	nextToken := ""
	if m.maxKeys > 0 && start+m.maxKeys < len(matched) {
		end = start + m.maxKeys
		isTruncated = true
		nextToken = strconv.Itoa(end)
	}

	var res listBucketResult
	res.IsTruncated = isTruncated
	res.NextContinuationToken = nextToken
	for _, k := range matched[start:end] {
		res.Contents = append(res.Contents, struct {
			Key string `xml:"Key"`
		}{Key: k})
	}
	w.Header().Set("Content-Type", "application/xml")
	w.WriteHeader(http.StatusOK)
	_ = xml.NewEncoder(w).Encode(res)
}

func (m *mockS3Server) verifySigV4(r *http.Request, body []byte) error {
	auth := r.Header.Get("Authorization")
	q := r.URL.Query()
	if q.Get("X-Amz-Algorithm") != "" {
		if auth != "" {
			return fmt.Errorf("both Authorization header and presigned query parameters supplied")
		}
		return m.verifyPresignedSigV4(r, q)
	}
	if !strings.HasPrefix(auth, "AWS4-HMAC-SHA256 ") {
		return fmt.Errorf("missing AWS4-HMAC-SHA256 prefix: %q", auth)
	}
	amzDate := r.Header.Get("X-Amz-Date")
	if len(amzDate) < 8 {
		return fmt.Errorf("missing X-Amz-Date")
	}
	dateStamp := amzDate[:8]

	sum := sha256.Sum256(body)
	wantBodyHash := hex.EncodeToString(sum[:])
	gotBodyHash := r.Header.Get("X-Amz-Content-Sha256")
	if gotBodyHash != wantBodyHash {
		return fmt.Errorf("payload sha256 mismatch: got %q want %q", gotBodyHash, wantBodyHash)
	}

	fields := strings.Split(strings.TrimPrefix(auth, "AWS4-HMAC-SHA256 "), ",")
	kv := make(map[string]string, len(fields))
	for _, f := range fields {
		parts := strings.SplitN(strings.TrimSpace(f), "=", 2)
		if len(parts) == 2 {
			kv[parts[0]] = parts[1]
		}
	}
	wantScope := dateStamp + "/" + m.region + "/s3/aws4_request"
	wantCred := m.accessKey + "/" + wantScope
	if kv["Credential"] != wantCred {
		return fmt.Errorf("credential mismatch: got %q want %q", kv["Credential"], wantCred)
	}
	if kv["SignedHeaders"] != "host;x-amz-content-sha256;x-amz-date" {
		return fmt.Errorf("signed headers mismatch: %q", kv["SignedHeaders"])
	}

	canonicalHeaders := fmt.Sprintf("host:%s\nx-amz-content-sha256:%s\nx-amz-date:%s\n",
		r.Host, gotBodyHash, amzDate)
	canonicalRequest := strings.Join([]string{
		r.Method,
		encodeAWSPath(r.URL.Path),
		encodeCanonicalQuery(r.URL.Query()),
		canonicalHeaders,
		"host;x-amz-content-sha256;x-amz-date",
		gotBodyHash,
	}, "\n")
	crHash := sha256.Sum256([]byte(canonicalRequest))
	stringToSign := strings.Join([]string{
		"AWS4-HMAC-SHA256",
		amzDate,
		wantScope,
		hex.EncodeToString(crHash[:]),
	}, "\n")

	kDate := hmacSHA256([]byte("AWS4"+m.secretKey), dateStamp)
	kRegion := hmacSHA256(kDate, m.region)
	kService := hmacSHA256(kRegion, "s3")
	kSigning := hmacSHA256(kService, "aws4_request")
	wantSig := hex.EncodeToString(hmacSHA256(kSigning, stringToSign))
	if !hmac.Equal([]byte(kv["Signature"]), []byte(wantSig)) {
		return fmt.Errorf("signature mismatch: got %q want %q", kv["Signature"], wantSig)
	}
	return nil
}

func (m *mockS3Server) verifyPresignedSigV4(r *http.Request, q url.Values) error {
	if q.Get("X-Amz-Algorithm") != "AWS4-HMAC-SHA256" {
		return fmt.Errorf("bad X-Amz-Algorithm: %q", q.Get("X-Amz-Algorithm"))
	}
	amzDate := q.Get("X-Amz-Date")
	if len(amzDate) < 8 {
		return fmt.Errorf("missing X-Amz-Date")
	}
	dateStamp := amzDate[:8]
	wantScope := dateStamp + "/" + m.region + "/s3/aws4_request"
	wantCred := m.accessKey + "/" + wantScope
	if q.Get("X-Amz-Credential") != wantCred {
		return fmt.Errorf("presigned credential mismatch: got %q want %q", q.Get("X-Amz-Credential"), wantCred)
	}
	if q.Get("X-Amz-SignedHeaders") != "host" {
		return fmt.Errorf("presigned signed headers mismatch: %q", q.Get("X-Amz-SignedHeaders"))
	}
	sig := q.Get("X-Amz-Signature")
	if sig == "" {
		return fmt.Errorf("missing X-Amz-Signature")
	}
	unsignedQ := url.Values{}
	for k, vals := range q {
		if k == "X-Amz-Signature" {
			continue
		}
		unsignedQ[k] = append([]string(nil), vals...)
	}
	canonicalHeaders := fmt.Sprintf("host:%s\n", r.Host)
	canonicalRequest := strings.Join([]string{
		r.Method,
		encodeAWSPath(r.URL.Path),
		encodeCanonicalQuery(unsignedQ),
		canonicalHeaders,
		"host",
		unsignedPayloadSentinel,
	}, "\n")
	crHash := sha256.Sum256([]byte(canonicalRequest))
	stringToSign := strings.Join([]string{
		"AWS4-HMAC-SHA256",
		amzDate,
		wantScope,
		hex.EncodeToString(crHash[:]),
	}, "\n")
	kDate := hmacSHA256([]byte("AWS4"+m.secretKey), dateStamp)
	kRegion := hmacSHA256(kDate, m.region)
	kService := hmacSHA256(kRegion, "s3")
	kSigning := hmacSHA256(kService, "aws4_request")
	wantSig := hex.EncodeToString(hmacSHA256(kSigning, stringToSign))
	if !hmac.Equal([]byte(sig), []byte(wantSig)) {
		return fmt.Errorf("presigned signature mismatch: got %q want %q", sig, wantSig)
	}
	return nil
}

func TestS3ConfigValidation(t *testing.T) {
	cases := []struct {
		name string
		cfg  S3Config
	}{
		{name: "empty endpoint", cfg: S3Config{Bucket: "b", AccessKey: "a", SecretKey: "s"}},
		{name: "bad scheme", cfg: S3Config{Endpoint: "ftp://s3.local", Bucket: "b", AccessKey: "a", SecretKey: "s"}},
		{name: "missing host", cfg: S3Config{Endpoint: "https:///path", Bucket: "b", AccessKey: "a", SecretKey: "s"}},
		{name: "missing bucket", cfg: S3Config{Endpoint: "http://127.0.0.1:9000", AccessKey: "a", SecretKey: "s"}},
		{name: "missing access key", cfg: S3Config{Endpoint: "http://127.0.0.1:9000", Bucket: "b", SecretKey: "s"}},
		{name: "missing secret key", cfg: S3Config{Endpoint: "http://127.0.0.1:9000", Bucket: "b", AccessKey: "a"}},
		{name: "traversal prefix", cfg: S3Config{Endpoint: "http://127.0.0.1:9000", Bucket: "b", AccessKey: "a", SecretKey: "s", Prefix: "../escape"}},
	}
	for _, tc := range cases {
		if _, err := NewS3Backend(tc.cfg); err == nil {
			t.Fatalf("%s: expected error, got nil", tc.name)
		}
	}

	b, err := NewS3Backend(S3Config{
		Endpoint:  "https://s3.example.com/",
		Bucket:    "metis-blobs",
		AccessKey: "ak",
		SecretKey: "sk",
		PathStyle: true,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if b.region != "us-east-1" {
		t.Fatalf("default region = %q, want us-east-1", b.region)
	}
}

func TestS3BackendCRUDListAndErrors(t *testing.T) {
	mock, srv := newMockS3Server(t, "metis-blobs", "test-ak", "test-sk", "us-east-1")
	mock.maxKeys = 2

	b, err := NewS3Backend(S3Config{
		Endpoint:  srv.URL,
		Bucket:    "metis-blobs",
		Region:    "us-east-1",
		AccessKey: "test-ak",
		SecretKey: "test-sk",
		Prefix:    "/tenant/a/",
		PathStyle: true,
	})
	if err != nil {
		t.Fatalf("NewS3Backend: %v", err)
	}

	ctx := context.Background()
	keys := []string{
		"aa/bb/obj1",
		"aa/bb/obj2",
		"aa/cc/obj3",
		"variants/thumb/aa/bb/obj1",
	}
	for i, k := range keys {
		payload := []byte(fmt.Sprintf("payload-%d", i))
		n, perr := b.Put(ctx, k, bytes.NewReader(payload))
		if perr != nil {
			t.Fatalf("Put(%s): %v", k, perr)
		}
		if n != int64(len(payload)) {
			t.Fatalf("Put(%s) wrote %d, want %d", k, n, len(payload))
		}
	}

	// Verify prefix was applied in mock storage.
	mock.mu.Lock()
	_, hasPrefixed := mock.objects["tenant/a/aa/bb/obj1"]
	mock.mu.Unlock()
	if !hasPrefixed {
		t.Fatal("expected object to be stored with configured prefix")
	}

	// Exists & Stat
	ok, err := b.Exists(ctx, "aa/bb/obj1")
	if err != nil || !ok {
		t.Fatalf("Exists(obj1) = %v, %v", ok, err)
	}
	info, err := b.Stat(ctx, "aa/bb/obj1")
	if err != nil || info.Size != 9 || info.ModTime.IsZero() {
		t.Fatalf("Stat(obj1) = %+v, %v", info, err)
	}

	// Open + Seek (Range support)
	rc, oinfo, err := b.Open(ctx, "aa/bb/obj1")
	if err != nil {
		t.Fatalf("Open(obj1): %v", err)
	}
	if oinfo.Size != 9 {
		t.Fatalf("Open size = %d, want 9", oinfo.Size)
	}
	if _, err := rc.Seek(8, io.SeekStart); err != nil {
		t.Fatalf("Seek: %v", err)
	}
	tail, _ := io.ReadAll(rc)
	if string(tail) != "0" {
		t.Fatalf("tail after Seek(8) = %q, want %q", string(tail), "0")
	}
	_ = rc.Close()

	// List all with pagination (maxKeys=2 across 4 objects)
	listed, err := b.List(ctx, "")
	if err != nil {
		t.Fatalf("List(\"\"): %v", err)
	}
	if len(listed) != 4 || listed[0] != "aa/bb/obj1" || listed[3] != "variants/thumb/aa/bb/obj1" {
		t.Fatalf("List(\"\") = %v", listed)
	}
	listedVariants, err := b.List(ctx, "variants/")
	if err != nil {
		t.Fatalf("List(\"variants/\"): %v", err)
	}
	if len(listedVariants) != 1 || listedVariants[0] != "variants/thumb/aa/bb/obj1" {
		t.Fatalf("List(\"variants/\") = %v", listedVariants)
	}

	// Delete & 404 -> os.ErrNotExist + ErrBlobNotFound
	if err := b.Delete(ctx, "aa/bb/obj1"); err != nil {
		t.Fatalf("Delete(obj1): %v", err)
	}
	if err := b.Delete(ctx, "aa/bb/obj1"); err != nil {
		t.Fatalf("idempotent Delete(obj1): %v", err)
	}
	exists, err := b.Exists(ctx, "aa/bb/obj1")
	if err != nil || exists {
		t.Fatalf("Exists after delete = %v, %v", exists, err)
	}
	if _, _, err := b.Open(ctx, "aa/bb/obj1"); !errors.Is(err, os.ErrNotExist) || !errors.Is(err, ErrBlobNotFound) {
		t.Fatalf("Open missing expected os.ErrNotExist & ErrBlobNotFound, got %v", err)
	}
	if _, err := b.Stat(ctx, "aa/bb/obj1"); !errors.Is(err, os.ErrNotExist) || !errors.Is(err, ErrBlobNotFound) {
		t.Fatalf("Stat missing expected os.ErrNotExist & ErrBlobNotFound, got %v", err)
	}
}

func TestS3BackendLargePayloadSpooling(t *testing.T) {
	_, srv := newMockS3Server(t, "metis-blobs", "ak", "sk", "us-east-1")
	b, err := NewS3Backend(S3Config{
		Endpoint:  srv.URL,
		Bucket:    "metis-blobs",
		AccessKey: "ak",
		SecretKey: "sk",
		PathStyle: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	largeSize := int(s3InMemoryLimit) + 256*1024
	data := bytes.Repeat([]byte("M"), largeSize)
	copy(data[largeSize-4:], "TAIL")

	ctx := context.Background()
	n, err := b.Put(ctx, "big/blob", bytes.NewReader(data))
	if err != nil {
		t.Fatalf("Put large: %v", err)
	}
	if n != int64(largeSize) {
		t.Fatalf("Put large size = %d, want %d", n, largeSize)
	}

	rc, info, err := b.Open(ctx, "big/blob")
	if err != nil {
		t.Fatalf("Open large: %v", err)
	}
	if info.Size != int64(largeSize) {
		t.Fatalf("Open large info.Size = %d, want %d", info.Size, largeSize)
	}
	tf, ok := rc.(*tempFileReadSeekCloser)
	if !ok {
		t.Fatalf("expected tempFileReadSeekCloser for >4MiB payload, got %T", rc)
	}
	tmpPath := tf.path
	if _, err := rc.Seek(int64(largeSize-4), io.SeekStart); err != nil {
		t.Fatal(err)
	}
	gotTail, _ := io.ReadAll(rc)
	if string(gotTail) != "TAIL" {
		t.Fatalf("large tail = %q, want TAIL", string(gotTail))
	}
	if err := rc.Close(); err != nil {
		t.Fatalf("Close large: %v", err)
	}
	if _, err := os.Stat(tmpPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected spooled temp file %s to be removed on Close, got err=%v", tmpPath, err)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func TestS3BackendVirtualHostedStyle(t *testing.T) {
	var capturedHost string
	var capturedPath string
	var capturedAuth string

	b, err := NewS3Backend(S3Config{
		Endpoint:  "https://s3.example.com",
		Bucket:    "my-bucket",
		Region:    "eu-west-1",
		AccessKey: "ak",
		SecretKey: "sk",
		PathStyle: false,
		HTTPClient: &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				capturedHost = r.Host
				capturedPath = r.URL.Path
				capturedAuth = r.Header.Get("Authorization")
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       io.NopCloser(strings.NewReader("")),
					Header:     make(http.Header),
				}, nil
			}),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.Put(context.Background(), "aa/bb/key", strings.NewReader("hi")); err != nil {
		t.Fatal(err)
	}
	if capturedHost != "my-bucket.s3.example.com" {
		t.Fatalf("virtual-hosted Host = %q, want my-bucket.s3.example.com", capturedHost)
	}
	if capturedPath != "/aa/bb/key" {
		t.Fatalf("virtual-hosted Path = %q, want /aa/bb/key", capturedPath)
	}
	if !strings.Contains(capturedAuth, "Credential=ak/") || !strings.Contains(capturedAuth, "/eu-west-1/s3/aws4_request") {
		t.Fatalf("unexpected Authorization header: %q", capturedAuth)
	}
}

func TestS3BackendKeyTraversalRejected(t *testing.T) {
	_, srv := newMockS3Server(t, "metis-blobs", "ak", "sk", "us-east-1")
	b, err := NewS3Backend(S3Config{
		Endpoint:  srv.URL,
		Bucket:    "metis-blobs",
		AccessKey: "ak",
		SecretKey: "sk",
		PathStyle: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	badKeys := []string{
		"",
		"/leading",
		"../secret",
		"aa/../secret",
		"./dot",
		"aa/./bb",
		"aa\\bb",
		"aa\rbb",
		"aa\nbb",
		"aa\x00bb",
		"aa//bb",
	}
	for _, k := range badKeys {
		if _, err := b.Put(ctx, k, strings.NewReader("x")); !errors.Is(err, ErrInvalidStorageKey) {
			t.Fatalf("Put(%q) = %v, want ErrInvalidStorageKey", k, err)
		}
		if _, _, err := b.Open(ctx, k); !errors.Is(err, ErrInvalidStorageKey) {
			t.Fatalf("Open(%q) = %v, want ErrInvalidStorageKey", k, err)
		}
		if _, err := b.Stat(ctx, k); !errors.Is(err, ErrInvalidStorageKey) {
			t.Fatalf("Stat(%q) = %v, want ErrInvalidStorageKey", k, err)
		}
		if _, err := b.Exists(ctx, k); !errors.Is(err, ErrInvalidStorageKey) {
			t.Fatalf("Exists(%q) = %v, want ErrInvalidStorageKey", k, err)
		}
		if err := b.Delete(ctx, k); !errors.Is(err, ErrInvalidStorageKey) {
			t.Fatalf("Delete(%q) = %v, want ErrInvalidStorageKey", k, err)
		}
	}
	if _, err := b.List(ctx, "../escape"); !errors.Is(err, ErrInvalidStorageKey) {
		t.Fatalf("List(../escape) = %v, want ErrInvalidStorageKey", err)
	}
}

func TestS3BackendWithBlobServiceAndVariants(t *testing.T) {
	_, srv := newMockS3Server(t, "metis-blobs", "ak", "sk", "us-east-1")
	s3b, err := NewS3Backend(S3Config{
		Endpoint:  srv.URL,
		Bucket:    "metis-blobs",
		AccessKey: "ak",
		SecretKey: "sk",
		PathStyle: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	dir := t.TempDir()
	st, err := store.Open(ctx, dir, dir+"/metis.db", store.Options{NoLock: true})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	_, ws, err := st.EnsureStandaloneOwner(ctx, "owner@example.com", "", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	owner, err := st.GetUserByEmail(ctx, "owner@example.com")
	if err != nil {
		t.Fatal(err)
	}

	bs, err := NewStoreWithBackend(dir, s3b, DefaultMaxFileBytes, DefaultWorkspaceQuota)
	if err != nil {
		t.Fatal(err)
	}
	svc := NewService(st, bs, nil)

	img := image.NewRGBA(image.Rect(0, 0, 800, 600))
	img.Set(10, 10, color.RGBA{R: 255, G: 0, B: 0, A: 255})
	var pngBuf bytes.Buffer
	if err := png.Encode(&pngBuf, img); err != nil {
		t.Fatal(err)
	}

	rec, err := svc.Upload(ctx, UploadInput{
		WorkspaceID:  ws.ID,
		UploaderID:   owner.ID,
		Filename:     "chart-" + ids.New() + ".png",
		DeclaredMIME: "image/png",
		Body:         bytes.NewReader(pngBuf.Bytes()),
	})
	if err != nil {
		t.Fatalf("Upload: %v", err)
	}

	_, rc, _, mimeType, etag, err := svc.OpenVariant(ctx, ws.ID, rec.ID, "thumb")
	if err != nil {
		t.Fatalf("OpenVariant(thumb): %v", err)
	}
	_ = rc.Close()
	if mimeType != "image/png" || etag != VariantETag(rec.SHA256, "thumb") {
		t.Fatalf("unexpected variant metadata: mime=%q etag=%q", mimeType, etag)
	}

	variantKey := VariantStorageKey("thumb", rec.SHA256)
	ok, err := s3b.Exists(ctx, variantKey)
	if err != nil || !ok {
		t.Fatalf("expected variant %q to be persisted in S3 backend, ok=%v err=%v", variantKey, ok, err)
	}
}

func TestS3EnsureBucket(t *testing.T) {
	ctx := context.Background()

	t.Run("existing_bucket_head_200", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodHead || r.URL.Path != "/metis-blobs" {
				t.Fatalf("unexpected request: %s %s", r.Method, r.URL.Path)
			}
			w.WriteHeader(http.StatusOK)
		}))
		defer srv.Close()

		b, err := NewS3Backend(S3Config{
			Endpoint:  srv.URL,
			Bucket:    "metis-blobs",
			Region:    "us-east-1",
			AccessKey: "ak",
			SecretKey: "sk",
			PathStyle: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := b.EnsureBucket(ctx); err != nil {
			t.Fatalf("EnsureBucket existing failed: %v", err)
		}
	})

	t.Run("missing_bucket_head_404_put_200", func(t *testing.T) {
		var sawHead, sawPut bool
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/metis-blobs" {
				t.Fatalf("unexpected path: %s", r.URL.Path)
			}
			switch r.Method {
			case http.MethodHead:
				sawHead = true
				w.WriteHeader(http.StatusNotFound)
			case http.MethodPut:
				sawPut = true
				body, _ := io.ReadAll(r.Body)
				if !strings.Contains(string(body), "<LocationConstraint>us-west-2</LocationConstraint>") {
					t.Fatalf("expected LocationConstraint XML for non-us-east-1, got %q", string(body))
				}
				w.WriteHeader(http.StatusOK)
			default:
				t.Fatalf("unexpected method: %s", r.Method)
			}
		}))
		defer srv.Close()

		b, err := NewS3Backend(S3Config{
			Endpoint:  srv.URL,
			Bucket:    "metis-blobs",
			Region:    "us-west-2",
			AccessKey: "ak",
			SecretKey: "sk",
			PathStyle: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := b.EnsureBucket(ctx); err != nil {
			t.Fatalf("EnsureBucket create failed: %v", err)
		}
		if !sawHead || !sawPut {
			t.Fatalf("expected HEAD and PUT calls, got head=%v put=%v", sawHead, sawPut)
		}
	})

	t.Run("concurrent_create_409_bucket_already_owned", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.Method {
			case http.MethodHead:
				w.WriteHeader(http.StatusNotFound)
			case http.MethodPut:
				w.WriteHeader(http.StatusConflict)
				_, _ = io.WriteString(w, `<Error><Code>BucketAlreadyOwnedByYou</Code></Error>`)
			}
		}))
		defer srv.Close()

		b, err := NewS3Backend(S3Config{
			Endpoint:  srv.URL,
			Bucket:    "metis-blobs",
			Region:    "us-east-1",
			AccessKey: "ak",
			SecretKey: "sk",
			PathStyle: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := b.EnsureBucket(ctx); err != nil {
			t.Fatalf("EnsureBucket concurrent 409 failed: %v", err)
		}
	})

	t.Run("auth_failure_head_403", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, `<Error><Code>AccessDenied</Code></Error>`)
		}))
		defer srv.Close()

		b, err := NewS3Backend(S3Config{
			Endpoint:  srv.URL,
			Bucket:    "metis-blobs",
			Region:    "us-east-1",
			AccessKey: "ak",
			SecretKey: "sk",
			PathStyle: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := b.EnsureBucket(ctx); err == nil || !strings.Contains(err.Error(), "403") {
			t.Fatalf("expected 403 error, got %v", err)
		}
	})
}

type errAfterReader struct {
	head []byte
	err  error
	done bool
}

func (r *errAfterReader) Read(p []byte) (int, error) {
	if !r.done && len(r.head) > 0 {
		n := copy(p, r.head)
		r.head = r.head[n:]
		if len(r.head) == 0 {
			r.done = true
			return n, r.err
		}
		return n, nil
	}
	return 0, r.err
}

func (r *errAfterReader) Close() error { return nil }

func TestS3OpenShortReadErrors(t *testing.T) {
	ctx := context.Background()

	t.Run("small_object_unexpected_eof", func(t *testing.T) {
		b, err := NewS3Backend(S3Config{
			Endpoint:  "http://s3.local",
			Bucket:    "metis-blobs",
			AccessKey: "ak",
			SecretKey: "sk",
			PathStyle: true,
			HTTPClient: &http.Client{
				Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
					hdr := make(http.Header)
					hdr.Set("Content-Length", "1024")
					return &http.Response{
						StatusCode:    http.StatusOK,
						ContentLength: 1024,
						Header:        hdr,
						Body:          &errAfterReader{head: []byte("partial"), err: io.ErrUnexpectedEOF},
					}, nil
				}),
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := b.Open(ctx, "aa/bb/truncated"); !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Fatalf("Open truncated small object = %v, want io.ErrUnexpectedEOF", err)
		}
	})

	t.Run("small_object_eof_shorter_than_content_length", func(t *testing.T) {
		b, err := NewS3Backend(S3Config{
			Endpoint:  "http://s3.local",
			Bucket:    "metis-blobs",
			AccessKey: "ak",
			SecretKey: "sk",
			PathStyle: true,
			HTTPClient: &http.Client{
				Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
					hdr := make(http.Header)
					hdr.Set("Content-Length", "100")
					return &http.Response{
						StatusCode:    http.StatusOK,
						ContentLength: 100,
						Header:        hdr,
						Body:          io.NopCloser(strings.NewReader("only-10-by")),
					}, nil
				}),
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := b.Open(ctx, "aa/bb/short"); !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Fatalf("Open short-vs-Content-Length = %v, want io.ErrUnexpectedEOF", err)
		}
	})

	t.Run("large_object_truncated_after_spool_threshold", func(t *testing.T) {
		head := bytes.Repeat([]byte("A"), int(s3InMemoryLimit)+64)
		declared := int64(len(head)) + 4096
		b, err := NewS3Backend(S3Config{
			Endpoint:  "http://s3.local",
			Bucket:    "metis-blobs",
			AccessKey: "ak",
			SecretKey: "sk",
			PathStyle: true,
			HTTPClient: &http.Client{
				Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
					hdr := make(http.Header)
					hdr.Set("Content-Length", strconv.FormatInt(declared, 10))
					return &http.Response{
						StatusCode:    http.StatusOK,
						ContentLength: declared,
						Header:        hdr,
						Body:          io.NopCloser(bytes.NewReader(head)),
					}, nil
				}),
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := b.Open(ctx, "aa/bb/bigshort"); !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Fatalf("Open truncated large object = %v, want io.ErrUnexpectedEOF", err)
		}
	})

	t.Run("real_http_hijacked_connection_truncation", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hj, ok := w.(http.Hijacker)
			if !ok {
				t.Fatal("ResponseWriter does not support Hijacker")
			}
			conn, rw, err := hj.Hijack()
			if err != nil {
				t.Fatal(err)
			}
			_, _ = rw.WriteString("HTTP/1.1 200 OK\r\nContent-Length: 500\r\n\r\nhalf-body")
			_ = rw.Flush()
			_ = conn.Close()
		}))
		defer srv.Close()

		b, err := NewS3Backend(S3Config{
			Endpoint:  srv.URL,
			Bucket:    "metis-blobs",
			AccessKey: "ak",
			SecretKey: "sk",
			PathStyle: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := b.Open(ctx, "aa/bb/hijacked"); !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Fatalf("Open hijacked truncated HTTP = %v, want io.ErrUnexpectedEOF", err)
		}
	})
}

func TestS3PresignGetAndContentType(t *testing.T) {
	_, srv := newMockS3Server(t, "custom-bkt", "ak-1", "sk-1", "us-west-2")
	b, err := NewS3Backend(S3Config{
		Endpoint:  srv.URL,
		Bucket:    "custom-bkt",
		Region:    "us-west-2",
		AccessKey: "ak-1",
		SecretKey: "sk-1",
		Prefix:    "tenant-x",
		PathStyle: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	payload := []byte("presigned-hello")
	if _, err := b.PutWithContentType(ctx, "aa/bb/obj", bytes.NewReader(payload), "image/png"); err != nil {
		t.Fatal(err)
	}
	info, ct, err := b.StatWithContentType(ctx, "aa/bb/obj")
	if err != nil {
		t.Fatal(err)
	}
	if info.Size != int64(len(payload)) || ct != "image/png" {
		t.Fatalf("StatWithContentType = (%+v, %q)", info, ct)
	}

	u, err := b.PresignGet("aa/bb/obj", 60*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if u.EscapedPath() != "/custom-bkt/tenant-x/aa/bb/obj" {
		t.Fatalf("presigned path = %q, want /custom-bkt/tenant-x/aa/bb/obj", u.EscapedPath())
	}

	resp, err := http.Get(u.String())
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("presigned GET status %d: %s", resp.StatusCode, string(body))
	}
	got, _ := io.ReadAll(resp.Body)
	if !bytes.Equal(got, payload) {
		t.Fatalf("presigned GET body = %q, want %q", got, payload)
	}

	// Tampered signature must fail with 403.
	badURL := strings.Replace(u.String(), "X-Amz-Signature=", "X-Amz-Signature=deadbeef", 1)
	badResp, err := http.Get(badURL)
	if err != nil {
		t.Fatal(err)
	}
	_ = badResp.Body.Close()
	if badResp.StatusCode != http.StatusForbidden {
		t.Fatalf("tampered presigned GET status = %d, want 403", badResp.StatusCode)
	}
}
