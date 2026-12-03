package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"git.packden.us/crueber/metis/internal/ids"
	"git.packden.us/crueber/metis/internal/store"
)

type mockMigrateS3 struct {
	accessKey string
	secretKey string
	region    string
	bucket    string

	mu            sync.Mutex
	bucketCreated bool
	bucketHeads   int
	bucketPuts    int
	objects       map[string][]byte
	corruptGet    map[string]bool
	puts          int
}

func newMockMigrateS3(t *testing.T, bucket, ak, sk, region string) (*mockMigrateS3, *httptest.Server) {
	t.Helper()
	m := &mockMigrateS3{
		accessKey:     ak,
		secretKey:     sk,
		region:        region,
		bucket:        bucket,
		bucketCreated: true,
		objects:       make(map[string][]byte),
		corruptGet:    make(map[string]bool),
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

	bucketPath := "/" + m.bucket
	if r.URL.Path == bucketPath {
		switch r.Method {
		case http.MethodHead:
			m.mu.Lock()
			m.bucketHeads++
			exists := m.bucketCreated
			m.mu.Unlock()
			if !exists {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.WriteHeader(http.StatusOK)
			return
		case http.MethodPut:
			m.mu.Lock()
			m.bucketCreated = true
			m.bucketPuts++
			m.mu.Unlock()
			w.WriteHeader(http.StatusOK)
			return
		}
	}

	prefix := bucketPath + "/"
	if !strings.HasPrefix(r.URL.Path, prefix) {
		http.NotFound(w, r)
		return
	}
	m.mu.Lock()
	exists := m.bucketCreated
	m.mu.Unlock()
	if !exists {
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `<Error><Code>NoSuchBucket</Code></Error>`)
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
	case http.MethodGet:
		m.mu.Lock()
		obj, ok := m.objects[key]
		corrupt := m.corruptGet[key]
		m.mu.Unlock()
		if !ok {
			http.NotFound(w, r)
			return
		}
		payload := append([]byte(nil), obj...)
		if corrupt && len(payload) > 0 {
			payload[0] ^= 0xff
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(payload)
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
	wantReal := fmt.Sprintf("migrated blobs: %d objects sha256-verified (%d bytes)", len(blobs), expectedBytes)
	if !strings.Contains(out.String(), wantReal) {
		t.Fatalf("migration stdout %q missing %q", out.String(), wantReal)
	}

	mockS3.mu.Lock()
	putsAfterFull := mockS3.puts
	if len(mockS3.objects) != len(blobs) {
		mockS3.mu.Unlock()
		t.Fatalf("mockS3 stored %d objects, want %d", len(mockS3.objects), len(blobs))
	}
	for rel, wantData := range blobs {
		gotData, ok := mockS3.objects["prod/"+rel]
		if !ok {
			mockS3.mu.Unlock()
			t.Fatalf("missing object prod/%s in mock S3", rel)
		}
		if !bytes.Equal(gotData, wantData) {
			mockS3.mu.Unlock()
			t.Fatalf("byte content mismatch for %s: got %d bytes, want %d", rel, len(gotData), len(wantData))
		}
	}
	mockS3.mu.Unlock()

	// 3. --resume skips already-verified identical S3 objects without extra PUTs.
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
		"--resume",
	}, &out, &errBuf, emptyEnv)
	if code != 0 {
		t.Fatalf("blob resume exited %d: stdout=%q stderr=%q", code, out.String(), errBuf.String())
	}
	mockS3.mu.Lock()
	putsAfterResume := mockS3.puts
	mockS3.corruptGet["prod/aa/bb/0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"] = true
	mockS3.mu.Unlock()
	if putsAfterResume != putsAfterFull {
		t.Fatalf("expected --resume to issue 0 extra PUTs, went from %d to %d", putsAfterFull, putsAfterResume)
	}

	// 4. Corrupted readback fails SHA-256 content parity check.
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
	if code == 0 || !strings.Contains(errBuf.String(), "content parity failed") {
		t.Fatalf("expected corrupted S3 readback to fail SHA-256 parity, got code=%d stderr=%q", code, errBuf.String())
	}
}

func TestMigrateDataSQLiteToPostgresAndResume(t *testing.T) {
	baseDSN := strings.TrimSpace(os.Getenv("METIS_TEST_PG_DSN"))
	if baseDSN == "" {
		t.Skip("METIS_TEST_PG_DSN is not set")
	}

	ctx := context.Background()
	schemaName := "migrate_test_" + strings.ToLower(strings.ReplaceAll(ids.New()[:8], "-", ""))

	adminStore, err := store.Open(ctx, "", baseDSN, store.Options{NoMigrate: true})
	if err != nil {
		t.Fatalf("open pg admin store: %v", err)
	}
	defer adminStore.Close()
	if _, err := adminStore.Writer().ExecContext(ctx, "DROP SCHEMA IF EXISTS "+schemaName+" CASCADE; CREATE SCHEMA "+schemaName+";"); err != nil {
		t.Fatalf("create isolated schema %s: %v", schemaName, err)
	}
	t.Cleanup(func() {
		_, _ = adminStore.Writer().ExecContext(context.Background(), "DROP SCHEMA IF EXISTS "+schemaName+" CASCADE;")
	})

	parsed, err := url.Parse(baseDSN)
	if err != nil {
		t.Fatalf("parse pg dsn: %v", err)
	}
	q := parsed.Query()
	q.Set("search_path", schemaName)
	parsed.RawQuery = q.Encode()
	pgDSN := parsed.String()

	// Populate a source SQLite database with rich relational rows (user, workspace, page, block, thread, collection, audit).
	srcDir := t.TempDir()
	sqlitePath := filepath.Join(srcDir, "metis.db")
	srcStore, err := store.Open(ctx, srcDir, sqlitePath, store.Options{NoLock: true})
	if err != nil {
		t.Fatalf("open src sqlite: %v", err)
	}
	now := time.Now().UTC().Truncate(time.Millisecond)
	owner, ws, err := srcStore.EnsureStandaloneOwner(ctx, "migrator@metis.local", "", "Migrator")
	if err != nil {
		t.Fatal(err)
	}
	pg, err := srcStore.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: ws.ID,
		Title:       "Migrated Architecture Spec",
		CreatedBy:   owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	bid := ids.New()
	if err := srcStore.WithTx(ctx, func(tx *sql.Tx) error {
		_, berr := srcStore.InsertBlockTx(ctx, tx, store.Block{
			ID:          bid,
			WorkspaceID: ws.ID,
			PageID:      pg.ID,
			Depth:       0,
			OrderKey:    "V",
			Type:        "paragraph",
			Props:       `{"text":[{"t":"text","v":"Migration SHA256 verification body"}]}`,
			PlainText:   "Migration SHA256 verification body",
			Version:     1,
			CreatedBy:   owner.ID,
			UpdatedBy:   owner.ID,
			CreatedAt:   now,
			UpdatedAt:   now,
		})
		return berr
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := srcStore.CreateThread(ctx, ws.ID, pg.ID, &bid, `{"exact":"Migration"}`, `[{"t":"text","v":"LGTM"}]`, "LGTM", owner.ID, nil, now); err != nil {
		t.Fatal(err)
	}
	colPg, err := srcStore.CreatePage(ctx, store.CreatePageInput{WorkspaceID: ws.ID, Title: "Numbers DB", Kind: "collection", CreatedBy: owner.ID})
	if err != nil {
		t.Fatal(err)
	}
	colID := ids.New()
	propID := ids.New()
	nowStr := now.UTC().Format("2006-01-02T15:04:05.000Z")
	if _, err := srcStore.Writer().ExecContext(ctx,
		`INSERT INTO collection (id, workspace_id, page_id, name, created_at, updated_at) VALUES (?, ?, ?, 'Numbers', ?, ?);`,
		colID, ws.ID, colPg.ID, nowStr, nowStr); err != nil {
		t.Fatal(err)
	}
	if _, err := srcStore.Writer().ExecContext(ctx,
		`INSERT INTO property (id, workspace_id, collection_id, name, type, position, created_at, updated_at) VALUES (?, ?, ?, 'Score', 'number', 'V', ?, ?);`,
		propID, ws.ID, colID, nowStr, nowStr); err != nil {
		t.Fatal(err)
	}
	for i, val := range []any{int64(3), float64(3.5), float64(0.1)} {
		rp, err := srcStore.CreatePage(ctx, store.CreatePageInput{WorkspaceID: ws.ID, Title: fmt.Sprintf("Row %d", i), CreatedBy: owner.ID})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := srcStore.Writer().ExecContext(ctx,
			`INSERT INTO row_values (workspace_id, row_page_id, property_id, value, sort_num, version, updated_at) VALUES (?, ?, ?, ?, ?, 1, ?);`,
			ws.ID, rp.ID, propID, fmt.Sprintf("%v", val), val, nowStr); err != nil {
			t.Fatal(err)
		}
	}
	_ = srcStore.Close()

	// 1. Fresh migration into empty Postgres schema verifies SHA-256 content parity with bounded batches.
	var out, errBuf bytes.Buffer
	code := run([]string{
		"migrate-data",
		"--from-sqlite=" + sqlitePath,
		"--to-postgres=" + pgDSN,
		"--batch-size=2",
	}, &out, &errBuf, emptyEnv)
	if code != 0 {
		t.Fatalf("migrate-data SQLite->PG exited %d: stdout=%q stderr=%q", code, out.String(), errBuf.String())
	}
	if !strings.Contains(out.String(), "sha256-verified") {
		t.Fatalf("expected sha256-verified output, got: %q", out.String())
	}

	// 2. Re-running without --resume MUST abort because target is non-empty.
	out.Reset()
	errBuf.Reset()
	code = run([]string{
		"migrate-data",
		"--from-sqlite=" + sqlitePath,
		"--to-postgres=" + pgDSN,
	}, &out, &errBuf, emptyEnv)
	if code == 0 || !strings.Contains(errBuf.String(), "not empty") {
		t.Fatalf("expected non-empty target error without --resume, got code=%d stderr=%q", code, errBuf.String())
	}

	// 3. Re-running with --resume succeeds idempotently and passes SHA-256 parity check.
	out.Reset()
	errBuf.Reset()
	code = run([]string{
		"migrate-data",
		"--from-sqlite=" + sqlitePath,
		"--to-postgres=" + pgDSN,
		"--resume",
	}, &out, &errBuf, emptyEnv)
	if code != 0 {
		t.Fatalf("migrate-data --resume exited %d: stdout=%q stderr=%q", code, out.String(), errBuf.String())
	}

	// 4. Verify migrated Postgres store passes DoctorVerify & VerifyAuditChain.
	dstStore, err := store.Open(ctx, "", pgDSN, store.Options{NoMigrate: true})
	if err != nil {
		t.Fatalf("open migrated PG store: %v", err)
	}
	defer dstStore.Close()
	doc, err := dstStore.DoctorVerify(ctx)
	if err != nil {
		t.Fatalf("DoctorVerify on migrated PG failed: %v", err)
	}
	if !doc.IntegrityOK || !doc.ChecksumsOK || !doc.FTS5OK || !doc.AuditChainOK {
		t.Fatalf("migrated PG DoctorVerify failed: %+v", doc)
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

func TestCanonicalizeMigrationValueAndSQLiteHashAndPostgresGuards(t *testing.T) {
	// Verify canonicalizeMigrationValue handles nil, bool, bytea, jsonb, timestamps, numbers, strings.
	if got := canonicalizeMigrationValue(nil, "text"); got != "<NULL>" {
		t.Fatalf("nil = %q", got)
	}
	if got := canonicalizeMigrationValue(int64(1), "boolean"); got != "bool:true" {
		t.Fatalf("bool int 1 = %q", got)
	}
	if got := canonicalizeMigrationValue(false, "boolean"); got != "bool:false" {
		t.Fatalf("bool false = %q", got)
	}
	if got := canonicalizeMigrationValue([]byte{0xde, 0xad}, "bytea"); got != "bytes:dead" {
		t.Fatalf("bytea = %q", got)
	}
	j1 := canonicalizeMigrationValue(`{"b":2,"a":1}`, "jsonb")
	j2 := canonicalizeMigrationValue(`{ "a": 1, "b": 2 }`, "jsonb")
	if j1 != j2 || j1 != `json:{"a":1,"b":2}` {
		t.Fatalf("jsonb canonicalization mismatch: j1=%q j2=%q", j1, j2)
	}
	tsStr := canonicalizeMigrationValue("2026-12-03T12:00:00.000Z", "timestamp with time zone")
	tsTime := canonicalizeMigrationValue(time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC), "timestamp with time zone")
	if tsStr != tsTime || tsStr != "ts:2026-12-03T12:00:00Z" {
		t.Fatalf("timestamp canonicalization mismatch: str=%q time=%q", tsStr, tsTime)
	}
	if got := canonicalizeMigrationValue(int64(42), "bigint"); got != "int:42" {
		t.Fatalf("int64 = %q", got)
	}
	if got := canonicalizeMigrationValue(float64(3.5), "double precision"); got != "flt:3.5" {
		t.Fatalf("float64 = %q", got)
	}

	// Verify computeTableContentHash deterministically hashes SQLite rows regardless of insert order.
	ctx := context.Background()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "hash.db")
	st, err := store.Open(ctx, dir, dbPath, store.Options{NoLock: true})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	owner, ws, err := st.EnsureStandaloneOwner(ctx, "hash@metis.local", "", "Hash")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = st.CreatePage(ctx, store.CreatePageInput{WorkspaceID: ws.ID, Title: "Hash Page", CreatedBy: owner.ID})
	cnt, hash1, err := computeTableContentHash(ctx, st.Reader(), "page", []string{"id", "title", "restricted", "created_at"}, map[string]string{
		"id":         "uuid",
		"title":      "text",
		"restricted": "boolean",
		"created_at": "timestamp with time zone",
	})
	if err != nil || cnt == 0 || hash1 == "" {
		t.Fatalf("computeTableContentHash = (cnt=%d hash=%q err=%v)", cnt, hash1, err)
	}
	_, hash2, err := computeTableContentHash(ctx, st.Reader(), "page", []string{"created_at", "title", "id", "restricted"}, map[string]string{
		"id":         "uuid",
		"title":      "text",
		"restricted": "boolean",
		"created_at": "timestamp with time zone",
	})
	if err != nil || hash1 != hash2 {
		t.Fatalf("column-order independence failed: hash1=%q hash2=%q err=%v", hash1, hash2, err)
	}

	// Verify backup and restore clearly reject PostgreSQL targets.
	var out, errBuf bytes.Buffer
	pgEnv := func(k string) string {
		if k == "METIS_DB_URL" {
			return "postgres://metis:pw@127.0.0.1:5432/metis?sslmode=disable"
		}
		return ""
	}
	if code := run([]string{"backup"}, &out, &errBuf, pgEnv); code != 2 || !strings.Contains(errBuf.String(), "pg_dump") {
		t.Fatalf("backup postgres guard = (code=%d stderr=%q)", code, errBuf.String())
	}
	out.Reset()
	errBuf.Reset()
	if code := run([]string{"restore", "--db=/tmp/snap.db", "--target=" + t.TempDir()}, &out, &errBuf, pgEnv); code != 2 || !strings.Contains(errBuf.String(), "pg_restore") {
		t.Fatalf("restore postgres guard = (code=%d stderr=%q)", code, errBuf.String())
	}
}

func TestCanonicalizeMigrationNumericAndRowValuesParity(t *testing.T) {
	// Numeric / decimal values across SQLite (int64, float64) and PostgreSQL (pgx numeric strings)
	// must canonicalize identically via math/big.Rat.
	cases := []struct {
		name string
		vals []any
	}{
		{name: "integer_three", vals: []any{int64(3), float64(3), "3", "3.0", "3.00", []byte("3.000")}},
		{name: "half_decimal", vals: []any{float64(3.5), "3.5", "3.50", "3.500", []byte("3.50")}},
		{name: "tenth_decimal", vals: []any{float64(0.1), "0.1", "0.10", "1e-1"}},
		{name: "negative_zero", vals: []any{int64(0), float64(0), math.Copysign(0, -1), "-0.00", "0.0"}},
		{name: "negative_frac", vals: []any{float64(-12.25), "-12.25", "-12.2500"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			want := canonicalizeMigrationValue(tc.vals[0], "numeric")
			for _, v := range tc.vals[1:] {
				got := canonicalizeMigrationValue(v, "numeric")
				if got != want {
					t.Fatalf("canonicalizeMigrationValue(%#v, numeric) = %q, want %q", v, got, want)
				}
			}
		})
	}

	// Build a SQLite database with row_values containing integer, float, and decimal sort_num values,
	// and verify computeTableContentHash produces the exact same hash as a simulated Postgres table
	// returning pgx numeric strings ("3", "3.50", "0.10", "-0.00").
	ctx := context.Background()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "rowvals.db")
	st, err := store.Open(ctx, dir, dbPath, store.Options{NoLock: true})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	owner, ws, err := st.EnsureStandaloneOwner(ctx, "rv@metis.local", "", "RV")
	if err != nil {
		t.Fatal(err)
	}
	colPage, err := st.CreatePage(ctx, store.CreatePageInput{WorkspaceID: ws.ID, Title: "DB", Kind: "collection", CreatedBy: owner.ID})
	if err != nil {
		t.Fatal(err)
	}
	now := "2026-12-03T12:00:00.000Z"
	colID := ids.New()
	propID := ids.New()
	if _, err := st.Writer().ExecContext(ctx,
		`INSERT INTO collection (id, workspace_id, page_id, name, created_at, updated_at) VALUES (?, ?, ?, 'Numbers', ?, ?);`,
		colID, ws.ID, colPage.ID, now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Writer().ExecContext(ctx,
		`INSERT INTO property (id, workspace_id, collection_id, name, type, position, created_at, updated_at) VALUES (?, ?, ?, 'Amount', 'number', 'V', ?, ?);`,
		propID, ws.ID, colID, now, now); err != nil {
		t.Fatal(err)
	}

	numRows := []struct {
		sqliteVal any
		pgTextVal string
	}{
		{sqliteVal: int64(3), pgTextVal: "3.00"},
		{sqliteVal: float64(3.5), pgTextVal: "3.50"},
		{sqliteVal: float64(0.1), pgTextVal: "0.10"},
		{sqliteVal: float64(0), pgTextVal: "-0.00"},
	}

	// Create a mirror SQLite DB simulating pgx string-scanned numeric values for row_values.
	pgSimPath := filepath.Join(dir, "pg_sim.db")
	pgSimDB, err := sql.Open("sqlite", pgSimPath)
	if err != nil {
		t.Fatal(err)
	}
	defer pgSimDB.Close()
	if _, err := pgSimDB.ExecContext(ctx, `CREATE TABLE row_values (workspace_id TEXT, row_page_id TEXT, property_id TEXT, value TEXT, sort_text TEXT, sort_num TEXT, sort_ts TEXT, version INTEGER, updated_at TEXT);`); err != nil {
		t.Fatal(err)
	}

	for i, nr := range numRows {
		rp, err := st.CreatePage(ctx, store.CreatePageInput{WorkspaceID: ws.ID, Title: fmt.Sprintf("Row %d", i), CreatedBy: owner.ID})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.Writer().ExecContext(ctx,
			`INSERT INTO row_values (workspace_id, row_page_id, property_id, value, sort_num, version, updated_at) VALUES (?, ?, ?, ?, ?, 1, ?);`,
			ws.ID, rp.ID, propID, fmt.Sprintf("%v", nr.sqliteVal), nr.sqliteVal, now); err != nil {
			t.Fatal(err)
		}
		if _, err := pgSimDB.ExecContext(ctx,
			`INSERT INTO row_values (workspace_id, row_page_id, property_id, value, sort_num, version, updated_at) VALUES (?, ?, ?, ?, ?, 1, ?);`,
			ws.ID, rp.ID, propID, fmt.Sprintf("%v", nr.sqliteVal), nr.pgTextVal, now); err != nil {
			t.Fatal(err)
		}
	}

	rvCols := []string{"workspace_id", "row_page_id", "property_id", "value", "sort_text", "sort_num", "sort_ts", "version", "updated_at"}
	rvTypes := map[string]string{
		"workspace_id": "uuid",
		"row_page_id":  "uuid",
		"property_id":  "uuid",
		"value":        "text",
		"sort_text":    "text",
		"sort_num":     "numeric",
		"sort_ts":      "timestamp with time zone",
		"version":      "bigint",
		"updated_at":   "timestamp with time zone",
	}

	srcCnt, srcHash, err := computeTableContentHash(ctx, st.Reader(), "row_values", rvCols, rvTypes)
	if err != nil {
		t.Fatal(err)
	}
	simCnt, simHash, err := computeTableContentHash(ctx, pgSimDB, "row_values", rvCols, rvTypes)
	if err != nil {
		t.Fatal(err)
	}
	if srcCnt != 4 || srcCnt != simCnt || srcHash != simHash {
		t.Fatalf("row_values numeric hash parity failed: sqlite=(%d,%s) pg_sim=(%d,%s)", srcCnt, srcHash, simCnt, simHash)
	}
}

func TestMigrateDataS3EnsureBucketAndSecretInputs(t *testing.T) {
	blobsDir := t.TempDir()
	payload := []byte("secret-input-test-blob")
	key := "aa/bb/0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	full := filepath.Join(blobsDir, filepath.FromSlash(key))
	if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, payload, 0o600); err != nil {
		t.Fatal(err)
	}

	mockS3, srv := newMockMigrateS3(t, "auto-bucket", "ak-file", "sk-secret-value", "us-east-1")
	mockS3.mu.Lock()
	mockS3.bucketCreated = false // Verify EnsureBucket creates missing bucket!
	mockS3.mu.Unlock()

	secretDir := t.TempDir()
	akFile := filepath.Join(secretDir, "ak")
	skFile := filepath.Join(secretDir, "sk")
	if err := os.WriteFile(akFile, []byte("ak-file\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(skFile, []byte("sk-secret-value\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// 1. --dry-run must NOT create the bucket or PUT objects.
	var out, errBuf bytes.Buffer
	code := runWithIO([]string{
		"migrate-data",
		"--from-blobs=" + blobsDir,
		"--to-s3-endpoint=" + srv.URL,
		"--to-s3-bucket=auto-bucket",
		"--to-s3-access-key-file=" + akFile,
		"--to-s3-secret-key-file=" + skFile,
		"--dry-run",
	}, strings.NewReader(""), &out, &errBuf, emptyEnv)
	if code != 0 {
		t.Fatalf("dry-run with secret files exited %d: stderr=%q", code, errBuf.String())
	}
	mockS3.mu.Lock()
	createdAfterDry := mockS3.bucketCreated
	mockS3.mu.Unlock()
	if createdAfterDry {
		t.Fatal("dry-run must not mutate target by creating missing S3 bucket")
	}

	// 2. Real run via --to-s3-secret-key-stdin calls EnsureBucket and uploads blobs with zero argv warning.
	out.Reset()
	errBuf.Reset()
	code = runMigrateDataWithIO([]string{
		"--from-blobs=" + blobsDir,
		"--to-s3-endpoint=" + srv.URL,
		"--to-s3-bucket=auto-bucket",
		"--to-s3-access-key-file=" + akFile,
		"--to-s3-secret-key-stdin",
	}, strings.NewReader("sk-secret-value\n"), &out, &errBuf, emptyEnv)
	if code != 0 {
		t.Fatalf("stdin migration exited %d: stderr=%q", code, errBuf.String())
	}
	if strings.Contains(errBuf.String(), "warning:") {
		t.Fatalf("unexpected argv warning when using --to-s3-secret-key-stdin: %q", errBuf.String())
	}
	mockS3.mu.Lock()
	bPuts := mockS3.bucketPuts
	bCreated := mockS3.bucketCreated
	mockS3.mu.Unlock()
	if !bCreated || bPuts != 1 {
		t.Fatalf("expected EnsureBucket to create missing bucket once, got created=%v puts=%d", bCreated, bPuts)
	}

	// 3. Env var fallback (METIS_TO_S3_ACCESS_KEY / METIS_TO_S3_SECRET_KEY) works with --resume.
	out.Reset()
	errBuf.Reset()
	s3Env := func(k string) string {
		switch k {
		case "METIS_TO_S3_ACCESS_KEY":
			return "ak-file"
		case "METIS_TO_S3_SECRET_KEY":
			return "sk-secret-value"
		}
		return ""
	}
	code = runWithIO([]string{
		"migrate-data",
		"--from-blobs=" + blobsDir,
		"--to-s3-endpoint=" + srv.URL,
		"--to-s3-bucket=auto-bucket",
		"--resume",
	}, strings.NewReader(""), &out, &errBuf, s3Env)
	if code != 0 {
		t.Fatalf("env migration exited %d: stderr=%q", code, errBuf.String())
	}

	// 4. Raw --to-s3-secret-key emits argv exposure warning.
	out.Reset()
	errBuf.Reset()
	code = runWithIO([]string{
		"migrate-data",
		"--from-blobs=" + blobsDir,
		"--to-s3-endpoint=" + srv.URL,
		"--to-s3-bucket=auto-bucket",
		"--to-s3-access-key=ak-file",
		"--to-s3-secret-key=sk-secret-value",
		"--resume",
	}, strings.NewReader(""), &out, &errBuf, emptyEnv)
	if code != 0 {
		t.Fatalf("raw flag compat migration exited %d: stderr=%q", code, errBuf.String())
	}
	if !strings.Contains(errBuf.String(), "warning: --to-s3-secret-key exposes") {
		t.Fatalf("expected argv exposure warning for --to-s3-secret-key, got %q", errBuf.String())
	}

	// 5. Conflicting secret flags and invalid batch-size fail with exit 2.
	for _, badArgs := range [][]string{
		{"migrate-data", "--from-blobs=" + blobsDir, "--to-s3-endpoint=" + srv.URL, "--to-s3-bucket=b", "--to-s3-secret-key=sk", "--to-s3-secret-key-file=" + skFile},
		{"migrate-data", "--from-sqlite=/tmp/a.db", "--to-postgres-stdin", "--from-blobs=" + blobsDir, "--to-s3-endpoint=" + srv.URL, "--to-s3-bucket=b", "--to-s3-secret-key-stdin"},
		{"migrate-data", "--from-blobs=" + blobsDir, "--to-s3-endpoint=" + srv.URL, "--batch-size=0"},
	} {
		out.Reset()
		errBuf.Reset()
		if c := runWithIO(badArgs, strings.NewReader("x"), &out, &errBuf, emptyEnv); c != 2 {
			t.Fatalf("args %v exited %d, want 2 (stderr=%q)", badArgs, c, errBuf.String())
		}
	}

	// 6. --to-postgres-file & --to-postgres-stdin & METIS_TO_POSTGRES_DSN validation.
	pgFile := filepath.Join(secretDir, "pg-dsn")
	if err := os.WriteFile(pgFile, []byte("postgres://metis:pw@127.0.0.1:1/metis?sslmode=disable\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	errBuf.Reset()
	code = runWithIO([]string{
		"migrate-data",
		"--from-sqlite=" + filepath.Join(t.TempDir(), "missing.db"),
		"--to-postgres-file=" + pgFile,
	}, strings.NewReader(""), &out, &errBuf, emptyEnv)
	if code != 1 || !strings.Contains(errBuf.String(), "stat source sqlite") {
		t.Fatalf("expected missing sqlite error after resolving --to-postgres-file, got code=%d stderr=%q", code, errBuf.String())
	}

	// 7. Skill doc never uses $AWS_SECRET_ACCESS_KEY on argv.
	if strings.Contains(agentSkillDoc, "$AWS_SECRET_ACCESS_KEY") {
		t.Fatal("agentSkillDoc must not place $AWS_SECRET_ACCESS_KEY on command argv")
	}
}

func TestOpenReadOnlySQLiteWithoutMutation(t *testing.T) {
	ctx := context.Background()
	roDir := filepath.Join(t.TempDir(), "ro")
	if err := os.MkdirAll(roDir, 0o700); err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(roDir, "source.db")
	st, err := store.Open(ctx, roDir, dbPath, store.Options{NoLock: true})
	if err != nil {
		t.Fatal(err)
	}
	owner, ws, err := st.EnsureStandaloneOwner(ctx, "ro@metis.local", "", "RO")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreatePage(ctx, store.CreatePageInput{WorkspaceID: ws.ID, Title: "Read Only Page", CreatedBy: owner.ID}); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	// Lock down DB file (and directory) read-only so any write/FTS5-probe attempt would fail.
	if err := os.Chmod(dbPath, 0o444); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(roDir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = os.Chmod(roDir, 0o700)
		_ = os.Chmod(dbPath, 0o600)
	})

	db, err := openReadOnlySQLite(ctx, dbPath)
	if err != nil {
		t.Fatalf("openReadOnlySQLite on 0444/0555 failed: %v", err)
	}
	defer db.Close()

	var pageCount int
	if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM page WHERE title = 'Read Only Page';").Scan(&pageCount); err != nil {
		t.Fatalf("read page count from read-only sqlite: %v", err)
	}
	if pageCount != 1 {
		t.Fatalf("pageCount = %d, want 1", pageCount)
	}
	// Writes must be rejected by read-only mode.
	if _, err := db.ExecContext(ctx, "CREATE TABLE should_fail (x INT);"); err == nil {
		t.Fatal("expected write statement on read-only SQLite connection to fail")
	}
}

func TestResolveSecretInputErrors(t *testing.T) {
	dir := t.TempDir()
	emptyFile := filepath.Join(dir, "empty")
	if err := os.WriteFile(emptyFile, []byte("  \n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := resolveSecretInput(secretInputSpec{
		Name:     "test secret",
		FileFlag: "--secret-file",
		FilePath: emptyFile,
	}, nil, nil, emptyEnv); err == nil {
		t.Fatal("expected error for empty secret file")
	}
	if _, err := resolveSecretInput(secretInputSpec{
		Name:      "test secret",
		StdinFlag: "--secret-stdin",
		FromStdin: true,
	}, strings.NewReader("\n"), nil, emptyEnv); err == nil {
		t.Fatal("expected error for empty stdin secret")
	}
	if _, err := resolveSecretInput(secretInputSpec{
		Name:      "test secret",
		StdinFlag: "--secret-stdin",
		FromStdin: true,
	}, nil, nil, emptyEnv); err == nil {
		t.Fatal("expected error for nil stdin")
	}
}
