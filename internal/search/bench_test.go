package search

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"testing"
	"time"

	"git.packden.us/crueber/metis/internal/ids"
	"git.packden.us/crueber/metis/internal/store"
)

func seed100kBlocksCorpus(tb testing.TB) (*store.Store, *Service, string) {
	tb.Helper()
	ctx := context.Background()
	tmpDir := tb.TempDir()
	st, err := store.Open(ctx, tmpDir, filepath.Join(tmpDir, "bench.db"), store.Options{NoLock: true})
	if err != nil {
		tb.Fatalf("store.Open: %v", err)
	}
	tb.Cleanup(func() { _ = st.Close() })

	user, err := st.CreateUser(ctx, "bench@acme.test", "hash", "Bench", false)
	if err != nil {
		tb.Fatal(err)
	}
	ws, err := st.CreateWorkspace(ctx, "bench", "Bench WS", user.ID)
	if err != nil {
		tb.Fatal(err)
	}

	const numPages = 1000
	const blocksPerPage = 100 // 1000 * 100 = 100,000 blocks
	nowStr := time.Now().UTC().Format("2006-01-02T15:04:05.000Z")

	if err := st.WithTx(ctx, func(tx *sql.Tx) error {
		pageStmt, err := tx.PrepareContext(ctx, `INSERT INTO page (
			id, workspace_id, kind, title, slug, depth, restricted, order_key, version, acl_epoch, created_by, updated_by, created_at, updated_at
		) VALUES (?, ?, 'doc', ?, ?, 0, 0, ?, 1, 1, ?, ?, ?, ?);`)
		if err != nil {
			return err
		}
		defer pageStmt.Close()

		pageFTSStmt, err := tx.PrepareContext(ctx, `INSERT INTO page_fts (page_id, workspace_id, title, body) VALUES (?, ?, ?, ?);`)
		if err != nil {
			return err
		}
		defer pageFTSStmt.Close()

		blockStmt, err := tx.PrepareContext(ctx, `INSERT INTO block (
			id, workspace_id, page_id, depth, order_key, type, props, plain_text, version, created_by, updated_by, created_at, updated_at
		) VALUES (?, ?, ?, 0, ?, 'paragraph', '{}', ?, 1, ?, ?, ?, ?);`)
		if err != nil {
			return err
		}
		defer blockStmt.Close()

		blockFTSStmt, err := tx.PrepareContext(ctx, `INSERT INTO block_fts (block_id, page_id, workspace_id, title, body) VALUES (?, ?, ?, ?, ?);`)
		if err != nil {
			return err
		}
		defer blockFTSStmt.Close()

		for p := 0; p < numPages; p++ {
			pid := ids.New()
			title := fmt.Sprintf("Engineering Document %04d", p)
			if p%50 == 0 {
				title = fmt.Sprintf("Architecture Spec Milestone %04d", p)
			}
			slug := fmt.Sprintf("doc-%04d", p)
			okey := fmt.Sprintf("%04d", p+1)
			if _, err := pageStmt.ExecContext(ctx, pid, ws.ID, title, slug, okey, user.ID, user.ID, nowStr, nowStr); err != nil {
				return err
			}
			if _, err := pageFTSStmt.ExecContext(ctx, pid, ws.ID, title, "quarterly engineering roadmap"); err != nil {
				return err
			}

			for b := 0; b < blocksPerPage; b++ {
				bid := ids.New()
				bokey := fmt.Sprintf("%04d", b+1)
				var pt string
				switch {
				case p%20 == 0 && b == 42:
					pt = fmt.Sprintf("Latency target benchmark delta%d for search verification", p)
				case p%15 == 0 && b == 10:
					pt = fmt.Sprintf("SQLite WAL concurrency lock note %d", p)
				case p%10 == 0 && b == 5:
					pt = fmt.Sprintf("Architecture specification milestone review %d", p)
				default:
					pt = fmt.Sprintf("Section %d paragraph %d general workspace content topic%d", b, p, (p*100+b)%97)
				}
				if _, err := blockStmt.ExecContext(ctx, bid, ws.ID, pid, bokey, pt, user.ID, user.ID, nowStr, nowStr); err != nil {
					return err
				}
				if _, err := blockFTSStmt.ExecContext(ctx, bid, pid, ws.ID, title, pt); err != nil {
					return err
				}
			}
		}
		return nil
	}); err != nil {
		tb.Fatalf("seed 100k blocks failed: %v", err)
	}

	return st, NewService(st), ws.ID
}

// BenchmarkSearch100k verifies SC-2 / FR-076: FTS5 search p95 <= 30ms across 100,000 blocks.
func BenchmarkSearch100k(b *testing.B) {
	_, svc, wsID := seed100kBlocksCorpus(b)
	ctx := context.Background()
	canView := func(string) bool { return true }
	terms := []string{"Architecture", "benchmark", "concurrency", "Milestone", "sqlite"}

	// Warm SQLite page cache once.
	if _, err := svc.Search(ctx, Query{WorkspaceID: wsID, Q: "Architecture"}, canView); err != nil {
		b.Fatal(err)
	}

	durations := make([]time.Duration, 0, b.N)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		t0 := time.Now()
		res, err := svc.Search(ctx, Query{WorkspaceID: wsID, Q: terms[i%len(terms)]}, canView)
		elapsed := time.Since(t0)
		if err != nil {
			b.Fatal(err)
		}
		if len(res.Hits) == 0 {
			b.Fatalf("expected non-zero hits for %q", terms[i%len(terms)])
		}
		durations = append(durations, elapsed)
	}
	b.StopTimer()

	if len(durations) > 0 {
		sort.Slice(durations, func(i, j int) bool { return durations[i] < durations[j] })
		p95Idx := int(float64(len(durations)-1) * 0.95)
		p95 := durations[p95Idx]
		p95ms := float64(p95) / float64(time.Millisecond)
		b.ReportMetric(p95ms, "p95_ms")
		if p95 > 30*time.Millisecond {
			b.Fatalf("SC-2 budget exceeded: p95=%v > 30ms", p95)
		}
	}
}

func TestSearch100kBudget(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping 100k-block corpus test in -short mode")
	}
	if raceDetectorEnabled {
		t.Skip("skipping 100k wall-clock latency budget under -race instrumentation")
	}
	if os.Getenv("CI") != "" {
		t.Skip("shared CI runners are not a reference host; the 30ms p95 budget is enforced by the nightly BenchmarkSearch100k")
	}
	_, svc, wsID := seed100kBlocksCorpus(t)
	ctx := context.Background()
	canView := func(string) bool { return true }
	terms := []string{"delta200", "delta400", "Architecture", "benchmark", "concurrency"}

	// Warm SQLite page cache once.
	if _, err := svc.Search(ctx, Query{WorkspaceID: wsID, Q: "Architecture"}, canView); err != nil {
		t.Fatal(err)
	}

	const runs = 20
	durations := make([]time.Duration, runs)
	for i := 0; i < runs; i++ {
		t0 := time.Now()
		res, err := svc.Search(ctx, Query{WorkspaceID: wsID, Q: terms[i%len(terms)]}, canView)
		durations[i] = time.Since(t0)
		if err != nil || len(res.Hits) == 0 {
			t.Fatalf("search failed for %q: hits=%d err=%v", terms[i%len(terms)], len(res.Hits), err)
		}
	}
	sort.Slice(durations, func(i, j int) bool { return durations[i] < durations[j] })
	p95Idx := (runs - 1) * 95 / 100
	p95 := durations[p95Idx]
	if p95 > 30*time.Millisecond {
		t.Fatalf("SC-2 budget exceeded: p95=%v > 30ms", p95)
	}
}
