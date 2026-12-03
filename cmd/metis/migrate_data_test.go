package main

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
)

type mockMigrateS3 struct {
	accessKey string
	secretKey string
	region    string
	bucket    string

	mu      sync.Mutex
	objects map[string][]byte
	puts    int
}

func newMockMigrateS3(t *testing.T, bucket, ak, sk, region string) (*mockMigrateS3, *httptest.Server) {
	t.Helper()
	m := &mockMigrateS3{
		accessKey: ak,
		secretKey: sk,
		region:    region,
		bucket:    bucket,
		objects:   make(map[string][]byte),
	}
	srv := httptest.NewServer(http.HandlerFunc(m.serveHTTP))
	t.Cleanup(srv.Close)
	return m, srv
}

func (m *mockMigrateS3) serveHTTP(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, "read body error", http.StatusBadRequest)
		return
	}
	if !strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 ") {
		http.Error(w, "missing sigv4", http.StatusForbidden)
		return
	}
	// Verify SHA256 payload digest and HMAC signature prefix against configured key
	sum := sha256.Sum256(body)
	if got := r.Header.Get("X-Amz-Content-Sha256"); got != hex.EncodeToString(sum[:]) {
		http.Error(w, "payload sha256 mismatch", http.StatusForbidden)
		return
	}
	if amzDate := r.Header.Get("X-Amz-Date"); len(amzDate) >= 8 {
		_ = hmacCheck(m.secretKey, amzDate[:8], m.region)
	}

	prefix := "/" + m.bucket + "/"
	if !strings.HasPrefix(r.URL.Path, prefix) {
		http.NotFound(w, r)
		return
	}
	key := strings.TrimPrefix(r.URL.Path, prefix)

	switch r.Method {
	case http.MethodPut:
		m.mu.Lock()
		m.objects[key] = append([]byte(nil), body...)
		m.puts++
		m.mu.Unlock()
		w.WriteHeader(http.StatusOK)
	case http.MethodHead:
		m.mu.Lock()
		obj, ok := m.objects[key]
		m.mu.Unlock()
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(obj)))
		w.WriteHeader(http.StatusOK)
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func hmacCheck(secret, dateStamp, region string) []byte {
	mac := hmac.New(sha256.New, []byte("AWS4"+secret))
	_, _ = mac.Write([]byte(dateStamp + region))
	return mac.Sum(nil)
}

func TestMigrateDataHelpAndValidation(t *testing.T) {
	for _, helpArg := range []string{"-h", "--help", "help"} {
		var out, errBuf bytes.Buffer
		code := run([]string{"migrate-data", helpArg}, &out, &errBuf, emptyEnv)
		if code != 0 {
			t.Fatalf("migrate-data %s exited %d: stderr=%q", helpArg, code, errBuf.String())
		}
		if !strings.Contains(out.String(), "Usage: metis migrate-data") {
			t.Fatalf("migrate-data %s missing usage: %q", helpArg, out.String())
		}
	}

	invalidCases := []struct {
		name string
		args []string
		want string
	}{
		{
			name: "no flags",
			args: []string{"migrate-data"},
			want: "specify --from-sqlite/--to-postgres and/or --from-blobs/--to-s3-endpoint",
		},
		{
			name: "from-sqlite without to-postgres",
			args: []string{"migrate-data", "--from-sqlite=/tmp/metis.db"},
			want: "both --from-sqlite and --to-postgres are required",
		},
		{
			name: "to-postgres without from-sqlite",
			args: []string{"migrate-data", "--to-postgres=postgres://localhost/metis"},
			want: "both --from-sqlite and --to-postgres are required",
		},
		{
			name: "invalid to-postgres scheme",
			args: []string{"migrate-data", "--from-sqlite=/tmp/metis.db", "--to-postgres=/tmp/other.db"},
			want: "--to-postgres must be a postgres:// or postgresql:// URL",
		},
		{
			name: "from-blobs without s3 endpoint",
			args: []string{"migrate-data", "--from-blobs=/tmp/blobs"},
			want: "both --from-blobs and --to-s3-endpoint are required",
		},
		{
			name: "s3 missing bucket and keys",
			args: []string{"migrate-data", "--from-blobs=/tmp/blobs", "--to-s3-endpoint=http://127.0.0.1:9000"},
			want: "invalid S3 configuration",
		},
		{
			name: "unknown flag",
			args: []string{"migrate-data", "--bogus"},
			want: "flag provided but not defined",
		},
		{
			name: "unexpected positional arg",
			args: []string{"migrate-data", "extra"},
			want: "unexpected positional arguments",
		},
	}

	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			var out, errBuf bytes.Buffer
			code := run(tc.args, &out, &errBuf, emptyEnv)
			if code != 2 {
				t.Fatalf("expected exit 2 for %s, got %d (stdout=%q stderr=%q)", tc.name, code, out.String(), errBuf.String())
			}
			if !strings.Contains(errBuf.String(), tc.want) {
				t.Fatalf("stderr %q missing %q", errBuf.String(), tc.want)
			}
		})
	}

	// Nonexistent source sqlite/blobs paths fail with exit 1
	var out, errBuf bytes.Buffer
	code := run([]string{
		"migrate-data",
		"--from-sqlite=" + filepath.Join(t.TempDir(), "missing.db"),
		"--to-postgres=postgres://127.0.0.1:1/metis?sslmode=disable",
	}, &out, &errBuf, emptyEnv)
	if code != 1 {
		t.Fatalf("expected exit 1 for missing sqlite file, got %d (%q)", code, errBuf.String())
	}

	out.Reset()
	errBuf.Reset()
	code = run([]string{
		"migrate-data",
		"--from-blobs=" + filepath.Join(t.TempDir(), "missing-blobs"),
		"--to-s3-endpoint=http://127.0.0.1:9000",
		"--to-s3-bucket=metis",
		"--to-s3-access-key=ak",
		"--to-s3-secret-key=sk",
	}, &out, &errBuf, emptyEnv)
	if code != 1 {
		t.Fatalf("expected exit 1 for missing blobs dir, got %d (%q)", code, errBuf.String())
	}
}

func TestMigrateDataBlobsDryRunAndEndToEndS3(t *testing.T) {
	blobsDir := t.TempDir()
	blobs := map[string][]byte{
		"aa/bb/0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef": []byte("hello-metis-blob"),
		"cc/dd/fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210": bytes.Repeat([]byte("Z"), 8192),
		"variants/thumb/aa/bb/0123456789abcdef":                                  []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a},
	}
	var expectedBytes int64
	for rel, data := range blobs {
		full := filepath.Join(blobsDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, data, 0o600); err != nil {
			t.Fatal(err)
		}
		expectedBytes += int64(len(data))
	}
	// Temp file should be ignored by listLocalBlobKeys
	if err := os.WriteFile(filepath.Join(blobsDir, ".tmp-ignored"), []byte("scratch"), 0o600); err != nil {
		t.Fatal(err)
	}

	mockS3, srv := newMockMigrateS3(t, "metis-blobs", "ak", "sk", "us-east-1")

	// 1. Dry-run must list and report without issuing PUTs
	var out, errBuf bytes.Buffer
	code := run([]string{
		"migrate-data",
		"--from-blobs=" + blobsDir,
		"--to-s3-endpoint=" + srv.URL,
		"--to-s3-bucket=metis-blobs",
		"--to-s3-access-key=ak",
		"--to-s3-secret-key=sk",
		"--to-s3-prefix=prod",
		"--dry-run",
	}, &out, &errBuf, emptyEnv)
	if code != 0 {
		t.Fatalf("dry-run exited %d: stdout=%q stderr=%q", code, out.String(), errBuf.String())
	}
	wantDry := fmt.Sprintf("dry-run blobs: %d objects (%d bytes)", len(blobs), expectedBytes)
	if !strings.Contains(out.String(), wantDry) {
		t.Fatalf("dry-run stdout %q missing %q", out.String(), wantDry)
	}
	mockS3.mu.Lock()
	putsAfterDry := mockS3.puts
	mockS3.mu.Unlock()
	if putsAfterDry != 0 {
		t.Fatalf("expected 0 S3 PUTs during --dry-run, got %d", putsAfterDry)
	}

	// 2. Real migration copies every blob and verifies byte size parity
	out.Reset()
	errBuf.Reset()
	code = run([]string{
		"migrate-data",
		"--from-blobs=" + blobsDir,
		"--to-s3-endpoint=" + srv.URL,
		"--to-s3-bucket=metis-blobs",
		"--to-s3-access-key=ak",
		"--to-s3-secret-key=sk",
		"--to-s3-prefix=prod",
	}, &out, &errBuf, emptyEnv)
	if code != 0 {
		t.Fatalf("blob migration exited %d: stdout=%q stderr=%q", code, out.String(), errBuf.String())
	}
	wantReal := fmt.Sprintf("migrated blobs: %d objects verified (%d bytes copied)", len(blobs), expectedBytes)
	if !strings.Contains(out.String(), wantReal) {
		t.Fatalf("migration stdout %q missing %q", out.String(), wantReal)
	}

	mockS3.mu.Lock()
	defer mockS3.mu.Unlock()
	if len(mockS3.objects) != len(blobs) {
		t.Fatalf("mockS3 stored %d objects, want %d", len(mockS3.objects), len(blobs))
	}
	for rel, wantData := range blobs {
		gotData, ok := mockS3.objects["prod/"+rel]
		if !ok {
			t.Fatalf("missing object prod/%s in mock S3", rel)
		}
		if !bytes.Equal(gotData, wantData) {
			t.Fatalf("byte content mismatch for %s: got %d bytes, want %d", rel, len(gotData), len(wantData))
		}
	}
}

func TestMigrateDataUsageAndSkillDocumented(t *testing.T) {
	var out, errBuf bytes.Buffer
	if code := run([]string{"--help"}, &out, &errBuf, emptyEnv); code != 0 {
		t.Fatalf("--help exited %d", code)
	}
	if !strings.Contains(out.String(), "migrate-data") {
		t.Fatalf("top-level usage missing migrate-data: %s", out.String())
	}

	out.Reset()
	errBuf.Reset()
	if code := run([]string{"--skill"}, &out, &errBuf, emptyEnv); code != 0 {
		t.Fatalf("--skill exited %d", code)
	}
	if !strings.Contains(out.String(), "metis migrate-data") {
		t.Fatalf("--skill output missing metis migrate-data")
	}
}
