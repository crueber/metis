package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"git.packden.us/crueber/metis/internal/ids"
)

func TestUpsertLeaseConditionalWriter(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()
	st, err := Open(ctx, tmpDir, filepath.Join(tmpDir, "lease-cond.db"), Options{NoLock: true})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	alice, ws, err := st.EnsureStandaloneOwner(ctx, "alice-cond@local", "hash", "Alice")
	if err != nil {
		t.Fatal(err)
	}
	bob, err := st.CreateUser(ctx, "bob-cond@local", "hash", "Bob", false)
	if err != nil {
		t.Fatal(err)
	}
	pg, err := st.CreatePage(ctx, CreatePageInput{WorkspaceID: ws.ID, Title: "Cond Lease", CreatedBy: alice.ID})
	if err != nil {
		t.Fatal(err)
	}
	blkID := ids.New()
	if err := st.WithTx(ctx, func(tx *sql.Tx) error {
		_, err := st.InsertBlockTx(ctx, tx, Block{
			ID: blkID, WorkspaceID: ws.ID, PageID: pg.ID, Depth: 0, OrderKey: "V",
			Type: "paragraph", Props: `{"text":[]}`, CreatedBy: alice.ID, UpdatedBy: alice.ID,
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	tab1 := "tab-1"
	tab2 := "tab-2"
	tabB := "tab-b"

	// Alice acquires on tab-1.
	if err := st.UpsertLease(ctx, LeaseRow{
		ID: ids.New(), WorkspaceID: ws.ID, PageID: pg.ID, BlockID: blkID, Field: "text",
		HolderID: alice.ID, ConnID: &tab1, ExpiresAt: now.Add(15 * time.Second), CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("Alice tab-1 UpsertLease: %v", err)
	}

	// Bob cannot overwrite Alice's live lease.
	if err := st.UpsertLease(ctx, LeaseRow{
		ID: ids.New(), WorkspaceID: ws.ID, PageID: pg.ID, BlockID: blkID, Field: "text",
		HolderID: bob.ID, ConnID: &tabB, ExpiresAt: now.Add(20 * time.Second), CreatedAt: now.Add(5 * time.Second), UpdatedAt: now.Add(5 * time.Second),
	}); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict for Bob overwriting live lease, got %v", err)
	}

	// Alice tab-2 cannot overwrite Alice tab-1's live lease.
	if err := st.UpsertLease(ctx, LeaseRow{
		ID: ids.New(), WorkspaceID: ws.ID, PageID: pg.ID, BlockID: blkID, Field: "text",
		HolderID: alice.ID, ConnID: &tab2, ExpiresAt: now.Add(20 * time.Second), CreatedAt: now.Add(5 * time.Second), UpdatedAt: now.Add(5 * time.Second),
	}); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict for Alice tab-2 overwriting tab-1, got %v", err)
	}

	// Alice tab-1 CAN renew her own lease.
	if err := st.UpsertLease(ctx, LeaseRow{
		ID: ids.New(), WorkspaceID: ws.ID, PageID: pg.ID, BlockID: blkID, Field: "text",
		HolderID: alice.ID, ConnID: &tab1, ExpiresAt: now.Add(25 * time.Second), CreatedAt: now, UpdatedAt: now.Add(10 * time.Second),
	}); err != nil {
		t.Fatalf("expected Alice tab-1 renewal to succeed, got %v", err)
	}

	// After expiry, Bob CAN acquire.
	afterExp := now.Add(30 * time.Second)
	if err := st.UpsertLease(ctx, LeaseRow{
		ID: ids.New(), WorkspaceID: ws.ID, PageID: pg.ID, BlockID: blkID, Field: "text",
		HolderID: bob.ID, ConnID: &tabB, ExpiresAt: afterExp.Add(15 * time.Second), CreatedAt: afterExp, UpdatedAt: afterExp,
	}); err != nil {
		t.Fatalf("expected Bob takeover after expiry to succeed, got %v", err)
	}
}

func TestPostgresAuthzQuotaAndLeasesBypassReaderReplica(t *testing.T) {
	ctx := context.Background()

	// 1. Deterministic mockPGDriver test with separate writer vs reader pools.
	var writerQueries, readerQueries []string
	var qMu sync.Mutex
	makeDriver := func(bucket *[]string) driver.Driver {
		state := &mockPGState{
			queryRows: func(query string, args []driver.NamedValue) ([]string, [][]driver.Value, error) {
				qMu.Lock()
				*bucket = append(*bucket, query)
				qMu.Unlock()
				return nil, nil, sql.ErrNoRows
			},
			execHandler: func(query string, args []driver.NamedValue) (driver.Result, error) {
				qMu.Lock()
				*bucket = append(*bucket, query)
				qMu.Unlock()
				return driver.RowsAffected(1), nil
			},
		}
		return &mockPGDriver{state: state}
	}
	wConn, err := newRebindConnector(makeDriver(&writerQueries), "postgres://writer", nil)
	if err != nil {
		t.Fatal(err)
	}
	rConn, err := newRebindConnector(makeDriver(&readerQueries), "postgres://reader", nil)
	if err != nil {
		t.Fatal(err)
	}
	wDB := sql.OpenDB(wConn)
	defer wDB.Close()
	rDB := sql.OpenDB(rConn)
	defer rDB.Close()

	st := &Store{
		writer:  wDB,
		reader:  rDB,
		dialect: DialectPostgres,
		noLock:  true,
	}

	now := time.Now().UTC()
	_, _ = st.GetWorkspaceMembership(ctx, "ws1", "u1")
	_ = st.IsSessionActive(ctx, "s1", "u1", now)
	_, _, _ = st.GetSessionAndUserByTokenHash(ctx, "th1")
	_, _ = st.ListPageACL(ctx, "ws1", "p1")
	_, _ = st.GetUserPageACL(ctx, "ws1", "p1", "u1")
	_, _ = st.GetFileByID(ctx, "ws1", "f1")
	_, _ = st.WorkspaceBlobUsageBytes(ctx, "ws1")
	_, _ = st.ListActiveLeases(ctx, "p1", now)
	_, _ = st.GetLease(ctx, "p1", "b1", "text")
	_, _ = st.GetJob(ctx, "j1")

	qMu.Lock()
	gotReader := len(readerQueries)
	gotWriter := len(writerQueries)
	qMu.Unlock()
	if gotReader != 0 {
		t.Fatalf("expected 0 queries on reader replica for authz/quota/lease/job reads, got %d: %v", gotReader, readerQueries)
	}
	if gotWriter != 10 {
		t.Fatalf("expected all 10 authz/quota/lease/job queries on writer pool, got %d", gotWriter)
	}

	// 2. Live PostgreSQL 17 verification with separate primary vs empty lagged ReadDBURL schema.
	baseDSN := strings.TrimSpace(os.Getenv("METIS_TEST_PG_DSN"))
	if baseDSN == "" {
		return
	}
	primarySchema := "u7_primary_" + strings.ToLower(ids.New()[:8])
	laggedSchema := "u7_lagged_" + strings.ToLower(ids.New()[:8])

	admin, err := Open(ctx, "", baseDSN, Options{NoMigrate: true})
	if err != nil {
		t.Fatalf("open pg admin: %v", err)
	}
	defer admin.Close()
	if _, err := admin.Writer().ExecContext(ctx, "CREATE SCHEMA "+primarySchema+"; CREATE SCHEMA "+laggedSchema+";"); err != nil {
		t.Fatalf("create schemas: %v", err)
	}
	t.Cleanup(func() {
		_, _ = admin.Writer().ExecContext(context.Background(), "DROP SCHEMA IF EXISTS "+primarySchema+" CASCADE; DROP SCHEMA IF EXISTS "+laggedSchema+" CASCADE;")
	})

	withSchema := func(schema string) string {
		u, _ := url.Parse(baseDSN)
		q := u.Query()
		q.Set("search_path", schema)
		u.RawQuery = q.Encode()
		return u.String()
	}

	// Initialize lagged schema first (empty tables, simulating lagging replica).
	lagInit, err := Open(ctx, "", withSchema(laggedSchema), Options{NoLock: true})
	if err != nil {
		t.Fatalf("init lagged schema: %v", err)
	}
	_ = lagInit.Close()

	liveSt, err := Open(ctx, t.TempDir(), withSchema(primarySchema), Options{NoLock: true, ReadDBURL: withSchema(laggedSchema)})
	if err != nil {
		t.Fatalf("open live PG primary+lagged store: %v", err)
	}
	defer liveSt.Close()

	u, ws, err := liveSt.EnsureStandaloneOwner(ctx, "pg-writer@local", "hash", "PG Owner")
	if err != nil {
		t.Fatal(err)
	}
	sess, err := liveSt.CreateSession(ctx, u.ID, "pg-tok-hash", &ws.ID, u.SessionVersion, nil, nil, now, now.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	pg, err := liveSt.CreatePage(ctx, CreatePageInput{WorkspaceID: ws.ID, Title: "PG Writer Page", CreatedBy: u.ID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := liveSt.UpsertPageACL(ctx, ws.ID, pg.ID, u.ID, "full", u.ID, now); err != nil {
		t.Fatal(err)
	}
	fRec, err := liveSt.CreateFileRecord(ctx, FileRecord{
		WorkspaceID: ws.ID, PageID: &pg.ID, UploaderID: u.ID,
		Name: "f.txt", MIME: "text/plain", SizeBytes: 42, SHA256: strings.Repeat("a", 64), StorageKey: "aa/aa/test", Status: "ready", CreatedAt: now,
	})
	if err != nil {
		t.Fatal(err)
	}
	blkID := ids.New()
	if err := liveSt.WithTx(ctx, func(tx *sql.Tx) error {
		_, err := liveSt.InsertBlockTx(ctx, tx, Block{
			ID: blkID, WorkspaceID: ws.ID, PageID: pg.ID, Depth: 0, OrderKey: "V",
			Type: "paragraph", Props: `{"text":[]}`, CreatedBy: u.ID, UpdatedBy: u.ID,
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := liveSt.UpsertLease(ctx, LeaseRow{
		ID: ids.New(), WorkspaceID: ws.ID, PageID: pg.ID, BlockID: blkID, Field: "text",
		HolderID: u.ID, ExpiresAt: now.Add(15 * time.Second), CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}

	// All reads below MUST succeed from primary writer even though lagged reader schema has 0 rows!
	if mem, err := liveSt.GetWorkspaceMembership(ctx, ws.ID, u.ID); err != nil || mem.UserID != u.ID {
		t.Fatalf("GetWorkspaceMembership hit lagged reader: %+v err=%v", mem, err)
	}
	if !liveSt.IsSessionActive(ctx, sess.ID, u.ID, now) {
		t.Fatal("IsSessionActive hit lagged reader")
	}
	if _, _, err := liveSt.GetSessionAndUserByTokenHash(ctx, "pg-tok-hash"); err != nil {
		t.Fatalf("GetSessionAndUserByTokenHash hit lagged reader: %v", err)
	}
	if grants, err := liveSt.ListPageACL(ctx, ws.ID, pg.ID); err != nil || len(grants) != 1 {
		t.Fatalf("ListPageACL hit lagged reader: len=%d err=%v", len(grants), err)
	}
	if _, err := liveSt.GetUserPageACL(ctx, ws.ID, pg.ID, u.ID); err != nil {
		t.Fatalf("GetUserPageACL hit lagged reader: %v", err)
	}
	if _, err := liveSt.GetFileByID(ctx, ws.ID, fRec.ID); err != nil {
		t.Fatalf("GetFileByID hit lagged reader: %v", err)
	}
	if usage, err := liveSt.WorkspaceBlobUsageBytes(ctx, ws.ID); err != nil || usage != 42 {
		t.Fatalf("WorkspaceBlobUsageBytes hit lagged reader: usage=%d err=%v", usage, err)
	}
	if leases, err := liveSt.ListActiveLeases(ctx, pg.ID, now); err != nil || len(leases) != 1 {
		t.Fatalf("ListActiveLeases hit lagged reader: len=%d err=%v", len(leases), err)
	}
}
