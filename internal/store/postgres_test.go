package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"database/sql/driver"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"git.packden.us/crueber/metis/internal/ids"
)

type recordedSQL struct {
	op    string
	query string
	args  int
}

type mockPGState struct {
	mu          sync.Mutex
	queries     []recordedSQL
	queryRows   func(query string, args []driver.NamedValue) ([]string, [][]driver.Value, error)
	execHandler func(query string, args []driver.NamedValue) (driver.Result, error)
	pingErr     error
}

func (m *mockPGState) record(op, query string, argc int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.queries = append(m.queries, recordedSQL{op: op, query: query, args: argc})
}

func (m *mockPGState) snapshot() []recordedSQL {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]recordedSQL, len(m.queries))
	copy(out, m.queries)
	return out
}

type mockPGDriver struct {
	state  *mockPGState
	legacy bool
}

func (d *mockPGDriver) Open(name string) (driver.Conn, error) {
	if d.legacy {
		return &mockLegacyConn{state: d.state}, nil
	}
	return &mockPGConn{state: d.state}, nil
}

type mockPGConn struct {
	state *mockPGState
}

func (c *mockPGConn) Prepare(query string) (driver.Stmt, error) {
	c.state.record("prepare", query, 0)
	return &mockPGStmt{state: c.state, query: query}, nil
}

func (c *mockPGConn) PrepareContext(_ context.Context, query string) (driver.Stmt, error) {
	c.state.record("prepare_ctx", query, 0)
	return &mockPGStmt{state: c.state, query: query}, nil
}

func (c *mockPGConn) Close() error { return nil }

func (c *mockPGConn) Begin() (driver.Tx, error) { return &mockPGTx{}, nil }

func (c *mockPGConn) BeginTx(_ context.Context, _ driver.TxOptions) (driver.Tx, error) {
	return &mockPGTx{}, nil
}

func (c *mockPGConn) Ping(_ context.Context) error { return c.state.pingErr }

func (c *mockPGConn) ResetSession(_ context.Context) error { return nil }

func (c *mockPGConn) IsValid() bool { return true }

func (c *mockPGConn) CheckNamedValue(_ *driver.NamedValue) error { return nil }

func (c *mockPGConn) QueryContext(_ context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	c.state.record("query_ctx", query, len(args))
	if c.state.queryRows != nil {
		cols, rows, err := c.state.queryRows(query, args)
		if err != nil {
			return nil, err
		}
		return &mockPGRows{cols: cols, data: rows}, nil
	}
	return &mockPGRows{cols: []string{"val"}, data: [][]driver.Value{{"ok"}}}, nil
}

func (c *mockPGConn) ExecContext(_ context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	c.state.record("exec_ctx", query, len(args))
	if c.state.execHandler != nil {
		return c.state.execHandler(query, args)
	}
	return driver.RowsAffected(1), nil
}

type mockPGStmt struct {
	state *mockPGState
	query string
}

func (s *mockPGStmt) Close() error  { return nil }
func (s *mockPGStmt) NumInput() int { return -1 }

func (s *mockPGStmt) Exec(args []driver.Value) (driver.Result, error) {
	s.state.record("stmt_exec", s.query, len(args))
	return driver.RowsAffected(1), nil
}

func (s *mockPGStmt) Query(args []driver.Value) (driver.Rows, error) {
	s.state.record("stmt_query", s.query, len(args))
	return &mockPGRows{cols: []string{"val"}, data: [][]driver.Value{{"ok"}}}, nil
}

func (s *mockPGStmt) ExecContext(_ context.Context, args []driver.NamedValue) (driver.Result, error) {
	s.state.record("stmt_exec_ctx", s.query, len(args))
	if s.state.execHandler != nil {
		return s.state.execHandler(s.query, args)
	}
	return driver.RowsAffected(1), nil
}

func (s *mockPGStmt) QueryContext(_ context.Context, args []driver.NamedValue) (driver.Rows, error) {
	s.state.record("stmt_query_ctx", s.query, len(args))
	if s.state.queryRows != nil {
		cols, rows, err := s.state.queryRows(s.query, args)
		if err != nil {
			return nil, err
		}
		return &mockPGRows{cols: cols, data: rows}, nil
	}
	return &mockPGRows{cols: []string{"val"}, data: [][]driver.Value{{"ok"}}}, nil
}

func (s *mockPGStmt) CheckNamedValue(_ *driver.NamedValue) error { return nil }

// mockLegacyConn exercises fallback paths for drivers without Context/Validator interfaces.
type mockLegacyConn struct {
	state *mockPGState
}

func (c *mockLegacyConn) Prepare(query string) (driver.Stmt, error) {
	c.state.record("legacy_prepare", query, 0)
	return &mockLegacyStmt{state: c.state, query: query}, nil
}
func (c *mockLegacyConn) Close() error              { return nil }
func (c *mockLegacyConn) Begin() (driver.Tx, error) { return &mockPGTx{}, nil }

type mockLegacyStmt struct {
	state *mockPGState
	query string
}

func (s *mockLegacyStmt) Close() error  { return nil }
func (s *mockLegacyStmt) NumInput() int { return -1 }
func (s *mockLegacyStmt) Exec(args []driver.Value) (driver.Result, error) {
	s.state.record("legacy_exec", s.query, len(args))
	return driver.RowsAffected(1), nil
}
func (s *mockLegacyStmt) Query(args []driver.Value) (driver.Rows, error) {
	s.state.record("legacy_query", s.query, len(args))
	return &mockPGRows{cols: []string{"val"}, data: [][]driver.Value{{"legacy"}}}, nil
}

type mockPGTx struct{}

func (t *mockPGTx) Commit() error   { return nil }
func (t *mockPGTx) Rollback() error { return nil }

type mockPGRows struct {
	cols []string
	data [][]driver.Value
	idx  int
}

func (r *mockPGRows) Columns() []string { return r.cols }
func (r *mockPGRows) Close() error      { return nil }
func (r *mockPGRows) Next(dest []driver.Value) error {
	if r.idx >= len(r.data) {
		return io.EOF
	}
	copy(dest, r.data[r.idx])
	r.idx++
	return nil
}

func TestRebindConnectorAndStorePostgresHelpers(t *testing.T) {
	state := &mockPGState{}
	var counter atomic.Int64
	conn, err := newRebindConnector(&mockPGDriver{state: state}, "postgres://mock", &counter)
	if err != nil {
		t.Fatalf("newRebindConnector: %v", err)
	}
	if conn.Driver() == nil {
		t.Fatal("expected Driver() to be non-nil")
	}

	db := sql.OpenDB(conn)
	defer db.Close()

	ctx := context.Background()
	var got string
	if err := db.QueryRowContext(ctx, "SELECT 'keep ?' AS literal FROM page WHERE workspace_id = ? AND slug = ?", "ws-1", "home").Scan(&got); err != nil {
		t.Fatalf("QueryRowContext: %v", err)
	}
	if got != "ok" {
		t.Fatalf("got %q, want ok", got)
	}

	if _, err := db.ExecContext(ctx, "UPDATE page SET title = ? WHERE id = ? -- keep ?", "Title", "p-1"); err != nil {
		t.Fatalf("ExecContext: %v", err)
	}

	stmt, err := db.PrepareContext(ctx, "SELECT id FROM block WHERE page_id = ? AND deleted_at IS NULL AND depth <= ?")
	if err != nil {
		t.Fatalf("PrepareContext: %v", err)
	}
	rows, err := stmt.QueryContext(ctx, "p-1", 2)
	if err != nil {
		t.Fatalf("stmt.QueryContext: %v", err)
	}
	_ = rows.Close()
	if _, err := stmt.ExecContext(ctx, "p-1", 2); err != nil {
		t.Fatalf("stmt.ExecContext: %v", err)
	}
	_ = stmt.Close()

	if counter.Load() != 4 {
		t.Fatalf("queryCount = %d, want 4", counter.Load())
	}

	recorded := state.snapshot()
	wantQueries := []struct {
		op    string
		query string
	}{
		{"query_ctx", "SELECT 'keep ?' AS literal FROM page WHERE workspace_id = $1 AND slug = $2"},
		{"exec_ctx", "UPDATE page SET title = $1 WHERE id = $2 -- keep ?"},
		{"prepare_ctx", "SELECT id FROM block WHERE page_id = $1 AND deleted_at IS NULL AND depth <= $2"},
		{"stmt_query_ctx", "SELECT id FROM block WHERE page_id = $1 AND deleted_at IS NULL AND depth <= $2"},
		{"stmt_exec_ctx", "SELECT id FROM block WHERE page_id = $1 AND deleted_at IS NULL AND depth <= $2"},
	}
	if len(recorded) != len(wantQueries) {
		t.Fatalf("recorded %d operations, want %d: %+v", len(recorded), len(wantQueries), recorded)
	}
	for i, w := range wantQueries {
		if recorded[i].op != w.op || recorded[i].query != w.query {
			t.Errorf("op[%d] = (%s, %q), want (%s, %q)", i, recorded[i].op, recorded[i].query, w.op, w.query)
		}
	}

	// Verify Store helpers when dialect is DialectPostgres
	st := &Store{
		writer:  db,
		reader:  db,
		dbPath:  "postgres://mock",
		dialect: DialectPostgres,
		noLock:  true,
	}
	if !st.isPostgres() {
		t.Fatal("expected st.isPostgres() == true")
	}
	if err := st.VerifyFTS5(ctx); err != nil {
		t.Fatalf("VerifyFTS5 on mock postgres: %v", err)
	}
	if err := st.CheckpointWAL(ctx); err != nil {
		t.Fatalf("CheckpointWAL on mock postgres: %v", err)
	}

	// Verify legacy driver fallback works too
	legacyState := &mockPGState{}
	var legacyCounter atomic.Int64
	legacyConn, err := newRebindConnector(&mockPGDriver{state: legacyState, legacy: true}, "postgres://legacy", &legacyCounter)
	if err != nil {
		t.Fatalf("newRebindConnector legacy: %v", err)
	}
	legacyDB := sql.OpenDB(legacyConn)
	defer legacyDB.Close()

	var legacyVal string
	if err := legacyDB.QueryRowContext(ctx, "SELECT ? FROM dual WHERE a = ?", 1, 2).Scan(&legacyVal); err != nil {
		t.Fatalf("legacy QueryRowContext: %v", err)
	}
	if legacyVal != "legacy" {
		t.Fatalf("legacyVal = %q, want legacy", legacyVal)
	}
	if _, err := legacyDB.ExecContext(ctx, "DELETE FROM dual WHERE id = ?", "x"); err != nil {
		t.Fatalf("legacy ExecContext: %v", err)
	}
	if legacyCounter.Load() != 2 {
		t.Fatalf("legacyCounter = %d, want 2", legacyCounter.Load())
	}
	lRec := legacyState.snapshot()
	if len(lRec) < 2 || lRec[0].query != "SELECT $1 FROM dual WHERE a = $2" {
		t.Fatalf("unexpected legacy recorded queries: %+v", lRec)
	}

	// Constructor & openPostgres error validation
	if _, err := newRebindConnector(nil, "postgres://mock", nil); err == nil {
		t.Fatal("expected error for nil driver")
	}
	if _, err := openPostgres(ctx, "   ", Options{}); err == nil {
		t.Fatal("expected error for empty postgres DSN")
	}
}

func TestEmbeddedPostgresMigrationsAndMigratePostgres(t *testing.T) {
	pgFiles, err := loadEmbeddedMigrations(".pg.sql")
	if err != nil {
		t.Fatalf("loadEmbeddedMigrations(.pg.sql): %v", err)
	}
	sqliteFiles, err := loadEmbeddedMigrations(".sqlite.sql")
	if err != nil {
		t.Fatalf("loadEmbeddedMigrations(.sqlite.sql): %v", err)
	}

	if len(pgFiles) < 7 {
		t.Fatalf("expected >= 7 .pg.sql migrations, got %d", len(pgFiles))
	}
	if len(pgFiles) != len(sqliteFiles) {
		t.Fatalf("migration pair count mismatch: pg=%d sqlite=%d", len(pgFiles), len(sqliteFiles))
	}

	for i := range pgFiles {
		if pgFiles[i].version != sqliteFiles[i].version {
			t.Errorf("version mismatch at index %d: pg=%d sqlite=%d", i, pgFiles[i].version, sqliteFiles[i].version)
		}
		if i > 0 && pgFiles[i].version <= pgFiles[i-1].version {
			t.Errorf("migrations not strictly ordered at index %d: %d <= %d", i, pgFiles[i].version, pgFiles[i-1].version)
		}
		if strings.TrimSpace(pgFiles[i].content) == "" {
			t.Errorf("migration %s has empty content", pgFiles[i].name)
		}
		if len(pgFiles[i].checksum) != 64 {
			t.Errorf("migration %s has invalid sha256 checksum length %d", pgFiles[i].name, len(pgFiles[i].checksum))
		}
	}

	// Simulate fresh migratePostgres + idempotent re-run + checksum mismatch against mock driver
	toInt64 := func(v any) int64 {
		switch x := v.(type) {
		case int64:
			return x
		case int:
			return int64(x)
		default:
			return -1
		}
	}
	applied := make(map[int64]string)
	var mu sync.Mutex
	state := &mockPGState{
		queryRows: func(query string, args []driver.NamedValue) ([]string, [][]driver.Value, error) {
			if strings.Contains(query, "FROM schema_migration WHERE version") && len(args) == 1 {
				ver := toInt64(args[0].Value)
				mu.Lock()
				sum, ok := applied[ver]
				mu.Unlock()
				if !ok {
					return []string{"checksum"}, nil, nil
				}
				return []string{"checksum"}, [][]driver.Value{{sum}}, nil
			}
			return []string{"val"}, [][]driver.Value{{"ok"}}, nil
		},
		execHandler: func(query string, args []driver.NamedValue) (driver.Result, error) {
			if strings.Contains(query, "INSERT INTO schema_migration") && len(args) == 3 {
				ver := toInt64(args[0].Value)
				sum, _ := args[2].Value.(string)
				mu.Lock()
				applied[ver] = sum
				mu.Unlock()
			}
			return driver.RowsAffected(1), nil
		},
	}

	conn, err := newRebindConnector(&mockPGDriver{state: state}, "postgres://mock", nil)
	if err != nil {
		t.Fatal(err)
	}
	db := sql.OpenDB(conn)
	defer db.Close()

	ctx := context.Background()
	if err := migratePostgres(ctx, db); err != nil {
		t.Fatalf("first migratePostgres: %v", err)
	}
	if len(applied) != len(pgFiles) {
		t.Fatalf("applied %d migrations, want %d", len(applied), len(pgFiles))
	}
	// Ensure no SQLite-only PRAGMA or VACUUM INTO statements were issued
	for _, rec := range state.snapshot() {
		upper := strings.ToUpper(rec.query)
		if strings.Contains(upper, "VACUUM INTO") || strings.Contains(upper, "PRAGMA ") {
			t.Fatalf("unexpected SQLite statement in migratePostgres: %s", rec.query)
		}
	}

	// Re-running must be a no-op
	if err := migratePostgres(ctx, db); err != nil {
		t.Fatalf("idempotent migratePostgres: %v", err)
	}

	// Checksum mismatch must fail closed
	mu.Lock()
	applied[int64(pgFiles[0].version)] = "tampered-checksum"
	mu.Unlock()
	if err := migratePostgres(ctx, db); err == nil || !strings.Contains(err.Error(), "checksum mismatch") {
		t.Fatalf("expected checksum mismatch error, got: %v", err)
	}
}

func TestPostgresLiveConformance(t *testing.T) {
	dsn := strings.TrimSpace(os.Getenv("METIS_TEST_PG_DSN"))
	if dsn == "" {
		t.Skip("METIS_TEST_PG_DSN is not set")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	var randBuf [12]byte
	if _, err := rand.Read(randBuf[:]); err != nil {
		t.Fatalf("crypto/rand.Read: %v", err)
	}
	schemaName := "test_conf_" + hex.EncodeToString(randBuf[:6])
	uniqueSuffix := hex.EncodeToString(randBuf[6:])

	adminSt, err := Open(ctx, "", dsn, Options{})
	if err != nil {
		t.Fatalf("Open(postgres admin): %v", err)
	}
	defer func() { _ = adminSt.Close() }()

	if _, err := adminSt.Writer().ExecContext(ctx, fmt.Sprintf("CREATE SCHEMA %s;", schemaName)); err != nil {
		t.Fatalf("create isolated schema %s: %v", schemaName, err)
	}
	// Register schema cleanup BEFORE defer st.Close() (Go defers are LIFO, so st closes first).
	defer func() {
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cleanCancel()
		_, _ = adminSt.Writer().ExecContext(cleanCtx, fmt.Sprintf("DROP SCHEMA IF EXISTS %s CASCADE;", schemaName))
	}()

	parsed, err := url.Parse(dsn)
	if err != nil {
		t.Fatalf("parse METIS_TEST_PG_DSN: %v", err)
	}
	q := parsed.Query()
	q.Set("search_path", schemaName)
	parsed.RawQuery = q.Encode()

	st, err := Open(ctx, "", parsed.String(), Options{})
	if err != nil {
		t.Fatalf("Open(postgres isolated): %v", err)
	}
	defer st.Close()

	if !st.isPostgres() {
		t.Fatal("expected st.isPostgres() to be true")
	}
	if err := st.VerifyFTS5(ctx); err != nil {
		t.Fatalf("VerifyFTS5: %v", err)
	}
	if err := st.VerifyMigrationChecksums(ctx); err != nil {
		t.Fatalf("VerifyMigrationChecksums: %v", err)
	}

	// Seed isolated records in a dedicated workspace using parameterized queries via rebindConnector
	now := time.Now().UTC()
	userID := ids.New()
	wsID := ids.New()
	wsSlug := "pg-conf-" + uniqueSuffix
	memID := ids.New()
	pageID := ids.New()
	sourcePageID := ids.New()
	blockID := ids.New()
	threadID := ids.New()
	commentID := ids.New()
	leaseID := ids.New()
	aclID := ids.New()
	shareID := ids.New()
	notifID := ids.New()
	linkID := ids.New()

	email := "pg-" + uniqueSuffix + "@example.com"
	if _, err := st.Writer().ExecContext(ctx, `
		INSERT INTO app_user (id, email, display_name, email_verified_at, is_instance_admin, oidc_tier, created_at)
		VALUES (?, ?, 'PG Tester', ?, true, 'metis_user', ?);`,
		userID, email, now, now); err != nil {
		t.Fatalf("insert app_user: %v", err)
	}

	if _, err := st.Writer().ExecContext(ctx, `
		INSERT INTO workspace (id, slug, name, kind, owner_user_id, created_at, updated_at)
		VALUES (?, ?, 'PG Conformance', 'shared', ?, ?, ?);`,
		wsID, wsSlug, userID, now, now); err != nil {
		t.Fatalf("insert workspace: %v", err)
	}
	if _, err := st.Writer().ExecContext(ctx, `
		INSERT INTO membership (id, workspace_id, user_id, role, created_at, updated_at)
		VALUES (?, ?, ?, 'owner', ?, ?);`,
		memID, wsID, userID, now, now); err != nil {
		t.Fatalf("insert membership: %v", err)
	}
	if _, err := st.Writer().ExecContext(ctx, `
		INSERT INTO page (id, workspace_id, kind, title, slug, depth, order_key, created_by, updated_by, created_at, updated_at)
		VALUES (?, ?, 'doc', 'PostgreSQL Architecture Guide', 'pg-arch-guide', 0, 'V', ?, ?, ?, ?);`,
		pageID, wsID, userID, userID, now, now); err != nil {
		t.Fatalf("insert target page: %v", err)
	}
	if _, err := st.Writer().ExecContext(ctx, `
		INSERT INTO page (id, workspace_id, kind, title, slug, depth, order_key, created_by, updated_by, created_at, updated_at)
		VALUES (?, ?, 'doc', 'Source Notes', 'source-notes', 0, 'W', ?, ?, ?, ?);`,
		sourcePageID, wsID, userID, userID, now, now); err != nil {
		t.Fatalf("insert source page: %v", err)
	}
	if _, err := st.Writer().ExecContext(ctx, `
		INSERT INTO block (id, workspace_id, page_id, depth, order_key, type, props, plain_text, created_by, updated_by, created_at, updated_at)
		VALUES (?, ?, ?, 0, 'V', 'paragraph', '{}', 'Distributed tsvector search conformance payload', ?, ?, ?, ?);`,
		blockID, wsID, pageID, userID, userID, now, now); err != nil {
		t.Fatalf("insert block: %v", err)
	}
	if _, err := st.Writer().ExecContext(ctx, `
		INSERT INTO page_link (id, workspace_id, source_page_id, target_page_id, block_id, created_at)
		VALUES (?, ?, ?, ?, ?, ?);`,
		linkID, wsID, sourcePageID, pageID, blockID, now); err != nil {
		t.Fatalf("insert page_link: %v", err)
	}
	if _, err := st.Writer().ExecContext(ctx, `
		INSERT INTO user_page_state (user_id, page_id, workspace_id, last_opened_at, favorited_at)
		VALUES (?, ?, ?, ?, ?);`,
		userID, pageID, wsID, now, now); err != nil {
		t.Fatalf("insert user_page_state: %v", err)
	}
	if _, err := st.Writer().ExecContext(ctx, `
		INSERT INTO notification (id, workspace_id, user_id, type, page_id, created_at)
		VALUES (?, ?, ?, 'mention', ?, ?);`,
		notifID, wsID, userID, pageID, now); err != nil {
		t.Fatalf("insert notification: %v", err)
	}
	if _, err := st.Writer().ExecContext(ctx, `
		INSERT INTO thread (id, workspace_id, page_id, block_id, anchor, status, created_by, created_at, updated_at)
		VALUES (?, ?, ?, ?, '{}', 'open', ?, ?, ?);`,
		threadID, wsID, pageID, blockID, userID, now, now); err != nil {
		t.Fatalf("insert thread: %v", err)
	}
	if _, err := st.Writer().ExecContext(ctx, `
		INSERT INTO comment (id, workspace_id, thread_id, page_id, author_id, body, body_text, created_at)
		VALUES (?, ?, ?, ?, ?, '[]', 'Looks solid on pgx', ?);`,
		commentID, wsID, threadID, pageID, userID, now); err != nil {
		t.Fatalf("insert comment: %v", err)
	}
	if _, err := st.Writer().ExecContext(ctx, `
		INSERT INTO page_acl (id, workspace_id, page_id, user_id, role, created_by, created_at, updated_at)
		VALUES (?, ?, ?, ?, 'edit', ?, ?, ?);`,
		aclID, wsID, pageID, userID, userID, now, now); err != nil {
		t.Fatalf("insert page_acl: %v", err)
	}
	if _, err := st.Writer().ExecContext(ctx, `
		INSERT INTO share_link (id, workspace_id, page_id, kind, slug, role, allow_index, created_by, created_at)
		VALUES (?, ?, ?, 'publish', ?, 'view', false, ?, ?);`,
		shareID, wsID, pageID, "pub-"+uniqueSuffix, userID, now); err != nil {
		t.Fatalf("insert share_link: %v", err)
	}
	if _, err := st.Writer().ExecContext(ctx, `
		INSERT INTO lease (id, workspace_id, page_id, block_id, field, holder_id, expires_at, created_at, updated_at)
		VALUES (?, ?, ?, ?, 'text', ?, ?, ?, ?);`,
		leaseID, wsID, pageID, blockID, userID, now.Add(5*time.Minute), now, now); err != nil {
		t.Fatalf("insert lease: %v", err)
	}

	// Reindex and query tsvector FTS
	if err := st.ReindexWorkspaceSearch(ctx, wsID); err != nil {
		t.Fatalf("ReindexWorkspaceSearch: %v", err)
	}
	titleRes, err := st.SearchWorkspaceFTS(ctx, SearchQuery{
		WorkspaceID: wsID,
		Query:       "Architecture",
		TitleOnly:   true,
	})
	if err != nil || len(titleRes.Hits) == 0 || titleRes.Hits[0].PageID != pageID {
		t.Fatalf("title SearchWorkspaceFTS failed: res=%+v err=%v", titleRes, err)
	}
	bodyRes, err := st.SearchWorkspaceFTS(ctx, SearchQuery{
		WorkspaceID: wsID,
		Query:       "tsvector conformance",
	})
	if err != nil || len(bodyRes.Hits) == 0 || bodyRes.Hits[0].PageID != pageID {
		t.Fatalf("body SearchWorkspaceFTS failed: res=%+v err=%v", bodyRes, err)
	}

	// Backlinks
	backlinks, err := st.ListBacklinks(ctx, wsID, pageID)
	if err != nil || len(backlinks) != 1 || backlinks[0].SourcePageID != sourcePageID {
		t.Fatalf("ListBacklinks failed: backlinks=%+v err=%v", backlinks, err)
	}

	// ResolveWorkspaceBundle
	wsBundle, err := st.ResolveWorkspaceBundle(ctx, userID, wsSlug)
	if err != nil {
		t.Fatalf("ResolveWorkspaceBundle: %v", err)
	}
	if wsBundle.Workspace.ID != wsID || wsBundle.Membership.ID != memID || len(wsBundle.SidebarPages) != 2 {
		t.Fatalf("unexpected ResolveWorkspaceBundle: %+v", wsBundle)
	}
	if wsBundle.ACLSnapshot.PageGrants[pageID] != "edit" {
		t.Fatalf("expected page_acl grant 'edit', got %+v", wsBundle.ACLSnapshot.PageGrants)
	}

	// LoadPageRenderBundle
	renderBundle, err := st.LoadPageRenderBundle(ctx, wsID, userID, pageID, 50, true, now)
	if err != nil {
		t.Fatalf("LoadPageRenderBundle: %v", err)
	}
	if len(renderBundle.Blocks) != 1 || renderBundle.TotalBlocks != 1 ||
		len(renderBundle.FavoriteIDs) != 1 || len(renderBundle.RecentStates) != 1 ||
		renderBundle.UnreadCount != 1 || len(renderBundle.Threads) != 1 ||
		len(renderBundle.Comments) != 1 || len(renderBundle.Backlinks) != 1 ||
		len(renderBundle.PageACLs) != 1 || len(renderBundle.ShareLinks) != 1 ||
		len(renderBundle.Members) != 1 || len(renderBundle.Leases) != 1 {
		t.Fatalf("incomplete LoadPageRenderBundle: %+v", renderBundle)
	}

	if err := errors.New("unreachable"); st.QueryCount() == 0 && err != nil {
		t.Fatal("expected st.QueryCount() > 0")
	}
}

func TestPostgresReadReplicaPoolAndClose(t *testing.T) {
	ctx := context.Background()
	writeState := &mockPGState{}
	readState := &mockPGState{}

	// 1. Distinct writer & reader DSNs produce separate pools closed cleanly.
	writeDrv := &mockPGDriver{state: writeState}
	readDrv := &mockPGDriver{state: readState}

	st, err := openPostgresWithDriver(ctx, writeDrv, "postgres://writer/metis", Options{NoMigrate: true})
	if err != nil {
		t.Fatalf("openPostgresWithDriver writer: %v", err)
	}
	if st.Reader() != st.Writer() {
		t.Fatalf("expected Reader() == Writer() when ReadDBURL is empty")
	}
	_ = st.Close()

	// Exercise separate ReadDBURL through openPostgresWithDriver by opening with a shared mock driver
	// that records each ping/query across both DSNs.
	sharedState := &mockPGState{}
	sharedDrv := &mockPGDriver{state: sharedState}
	stSplit, err := openPostgresWithDriver(ctx, sharedDrv, "postgres://writer/metis", Options{
		ReadDBURL: "postgres://reader/metis",
		NoMigrate: true,
	})
	if err != nil {
		t.Fatalf("openPostgresWithDriver split: %v", err)
	}
	if stSplit.Reader() == nil || stSplit.Writer() == nil {
		t.Fatal("expected non-nil Reader() and Writer()")
	}
	if stSplit.Reader() == stSplit.Writer() {
		t.Fatal("expected distinct Reader() and Writer() pools when ReadDBURL is set")
	}

	var pingVal string
	if err := stSplit.Reader().QueryRowContext(ctx, "SELECT ?", "ok").Scan(&pingVal); err != nil {
		t.Fatalf("Reader query: %v", err)
	}
	if err := stSplit.Close(); err != nil {
		t.Fatalf("Close split store: %v", err)
	}
	// Verify read pool open returns error when ping fails.
	readState.pingErr = errors.New("replica unreachable")
	if _, err := openPostgresPool(ctx, readDrv, "postgres://bad-reader/metis", &atomic.Int64{}, 5, 2); err == nil {
		t.Fatal("expected openPostgresPool error when ping fails")
	}
}
