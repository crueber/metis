package server

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sort"
	"testing"
	"time"

	"git.packden.us/crueber/metis/internal/ids"
)

// BenchmarkHTTPWorkspaceSearch100kACL verifies SC-2 / FR-076 over HTTP /api/v1/search
// with real per-page ACL evaluation across 100,000 blocks (mix of accessible teamspace
// pages and private/restricted pages denied to the querying member).
func BenchmarkHTTPWorkspaceSearch100kACL(b *testing.B) {
	env := newTestEnv(b, false, false)
	ctx := context.Background()
	base := "https://metis.example.com"

	alice, _, _ := loginTestUser(b, env, "bench-alice@acme.test", "Alice Bench", "CorrectHorseBattery1!")
	bob, bobCookies, _ := loginTestUser(b, env, "bench-bob@acme.test", "Bob Bench", "CorrectHorseBattery1!")

	ws, err := env.store.CreateWorkspace(ctx, "bench-acl-ws", "Bench ACL", alice.ID)
	if err != nil {
		b.Fatalf("CreateWorkspace: %v", err)
	}
	if _, err := env.store.Writer().ExecContext(ctx,
		`INSERT INTO membership (id, workspace_id, user_id, role, created_at, updated_at) VALUES (?, ?, ?, 'member', datetime('now'), datetime('now'));`,
		ids.New(), ws.ID, bob.ID); err != nil {
		b.Fatalf("insert bob membership: %v", err)
	}
	ts, err := env.store.CreateTeamspace(ctx, ws.ID, "eng", "Engineering", "sage", "", "viewer")
	if err != nil {
		b.Fatalf("CreateTeamspace: %v", err)
	}
	aliceMem, err := env.store.GetWorkspaceMembership(ctx, ws.ID, alice.ID)
	if err != nil {
		b.Fatalf("GetWorkspaceMembership: %v", err)
	}

	const numPages = 1000
	const blocksPerPage = 100 // 1,000 * 100 = 100,000 blocks
	nowStr := time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
	tx, err := env.store.Writer().BeginTx(ctx, nil)
	if err != nil {
		b.Fatalf("BeginTx: %v", err)
	}
	pStmt, err := tx.PrepareContext(ctx, `INSERT INTO page (id, workspace_id, teamspace_id, owner_member_id, kind, title, slug, depth, restricted, order_key, version, acl_epoch, created_by, updated_by, created_at, updated_at) VALUES (?, ?, ?, ?, 'doc', ?, ?, 0, ?, ?, 1, 1, ?, ?, ?, ?);`)
	if err != nil {
		b.Fatal(err)
	}
	pfStmt, err := tx.PrepareContext(ctx, `INSERT INTO page_fts (title, body, page_id, workspace_id) VALUES (?, ?, ?, ?);`)
	if err != nil {
		b.Fatal(err)
	}
	bStmt, err := tx.PrepareContext(ctx, `INSERT INTO block (id, workspace_id, page_id, depth, order_key, type, props, plain_text, version, created_by, updated_by, created_at, updated_at) VALUES (?, ?, ?, 0, ?, 'paragraph', '{"text":[]}', ?, 1, ?, ?, ?, ?);`)
	if err != nil {
		b.Fatal(err)
	}
	bfStmt, err := tx.PrepareContext(ctx, `INSERT INTO block_fts (block_id, page_id, workspace_id, title, body) VALUES (?, ?, ?, ?, ?);`)
	if err != nil {
		b.Fatal(err)
	}
	words := []string{"Architecture", "benchmark", "concurrency", "Milestone", "sqlite"}
	for pIdx := 0; pIdx < numPages; pIdx++ {
		pid := ids.New()
		title := fmt.Sprintf("Engineering Document %04d", pIdx)
		if pIdx%40 == 0 {
			title = fmt.Sprintf("Doc %04d %s", pIdx, words[(pIdx/40)%len(words)])
		}
		var tsID, ownerID any
		restricted := 0
		if pIdx%2 == 0 {
			// Half of pages are open teamspace pages visible to Bob
			tsID = ts.ID
		} else {
			// Half are Alice's private/restricted pages (denied to Bob via real ACL!)
			ownerID = aliceMem.ID
			if pIdx%4 == 3 {
				restricted = 1
			}
		}
		if _, err := pStmt.ExecContext(ctx, pid, ws.ID, tsID, ownerID, title, fmt.Sprintf("doc-%04d", pIdx), restricted, fmt.Sprintf("%06d", pIdx), alice.ID, alice.ID, nowStr, nowStr); err != nil {
			b.Fatal(err)
		}
		if _, err := pfStmt.ExecContext(ctx, title, "quarterly engineering roadmap", pid, ws.ID); err != nil {
			b.Fatal(err)
		}
		for bIdx := 0; bIdx < blocksPerPage; bIdx++ {
			bid := ids.New()
			var txt string
			switch {
			case pIdx%10 == 0 && bIdx == 5:
				txt = fmt.Sprintf("Architecture specification milestone review %d", pIdx)
			case pIdx%15 == 0 && bIdx == 10:
				txt = fmt.Sprintf("SQLite WAL concurrency lock note %d", pIdx)
			case pIdx%20 == 0 && bIdx == 42:
				txt = fmt.Sprintf("Latency target benchmark delta%d for search verification", pIdx)
			default:
				txt = fmt.Sprintf("Section %d paragraph %d general workspace content topic%d", bIdx, pIdx, (pIdx*100+bIdx)%97)
			}
			if _, err := bStmt.ExecContext(ctx, bid, ws.ID, pid, fmt.Sprintf("%06d", bIdx), txt, alice.ID, alice.ID, nowStr, nowStr); err != nil {
				b.Fatal(err)
			}
			if _, err := bfStmt.ExecContext(ctx, bid, pid, ws.ID, title, txt); err != nil {
				b.Fatal(err)
			}
		}
	}
	_ = pStmt.Close()
	_ = pfStmt.Close()
	_ = bStmt.Close()
	_ = bfStmt.Close()
	if err := tx.Commit(); err != nil {
		b.Fatalf("commit 100k ACL seed: %v", err)
	}

	// doSearch issues one HTTP search and returns the recorded response plus
	// the request duration. A 429 means the per-session search bucket is empty
	// (PolicySearch: 60/min); refill the injectable clock and retry so the
	// benchmark measures search latency rather than the rate limiter. The
	// throttled attempt's own duration is discarded.
	doSearch := func(q string) (*httptest.ResponseRecorder, time.Duration) {
		for {
			req := httptest.NewRequest(http.MethodGet, base+"/api/v1/search?workspace_id="+ws.ID+"&q="+q, nil)
			for _, c := range bobCookies {
				req.AddCookie(c)
			}
			rec := httptest.NewRecorder()
			t0 := time.Now()
			env.server.Handler().ServeHTTP(rec, req)
			elapsed := time.Since(t0)
			if rec.Code != http.StatusTooManyRequests {
				return rec, elapsed
			}
			env.advance(time.Minute)
		}
	}

	// Warm SQLite + ACL cache
	if rec, _ := doSearch("Architecture"); rec.Code != http.StatusOK {
		b.Fatalf("warm HTTP ACL search failed: %d %s", rec.Code, rec.Body.String())
	}

	durations := make([]time.Duration, 0, b.N)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		rec, elapsed := doSearch(words[i%len(words)])
		if rec.Code != http.StatusOK {
			b.Fatalf("HTTP ACL search failed: %d", rec.Code)
		}
		durations = append(durations, elapsed)
	}
	b.StopTimer()

	if len(durations) > 0 {
		sort.Slice(durations, func(i, j int) bool { return durations[i] < durations[j] })
		p95 := durations[int(float64(len(durations)-1)*0.95)]
		b.ReportMetric(float64(p95)/float64(time.Millisecond), "p95_ms")
	}
}
