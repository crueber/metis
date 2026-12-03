package server

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sort"
	"testing"
	"time"

	"git.packden.us/crueber/metis/internal/store"
)

// BenchmarkWindowedSidebarRender500Pages measures SSR GET latency on a 500-page
// workspace (> DefaultSidebarInlineLimit) with windowed sidebar resolution active.
func BenchmarkWindowedSidebarRender500Pages(b *testing.B) {
	env := newTestEnv(b, false, false)
	ctx := context.Background()
	base := "https://metis.example.com"

	alice, cookies, _ := loginTestUser(b, env, "bench-scale-alice@acme.test", "Alice Scale", "CorrectHorseBattery1!")
	ws, err := env.store.CreateWorkspace(ctx, "bench-scale-500", "Bench Scale 500", alice.ID)
	if err != nil {
		b.Fatalf("CreateWorkspace: %v", err)
	}

	const totalPages = 500
	var rootID string
	var targetPageID string
	for i := 0; i < totalPages; i++ {
		in := store.CreatePageInput{
			WorkspaceID: ws.ID,
			Title:       fmt.Sprintf("Scale Sidebar Page %04d", i),
			CreatedBy:   alice.ID,
		}
		if i > 0 && i%5 != 0 && rootID != "" {
			parent := rootID
			in.ParentPageID = &parent
		}
		pg, err := env.store.CreatePage(ctx, in)
		if err != nil {
			b.Fatalf("CreatePage %d: %v", i, err)
		}
		if i%5 == 0 {
			rootID = pg.ID
		}
		if i == totalPages-1 {
			targetPageID = pg.ID
		}
	}

	renderOnce := func() (*httptest.ResponseRecorder, time.Duration) {
		for {
			req := httptest.NewRequest(http.MethodGet, base+"/w/"+ws.Slug+"/p/"+targetPageID, nil)
			for _, c := range cookies {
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

	if rec, _ := renderOnce(); rec.Code != http.StatusOK {
		b.Fatalf("warm SSR 500-page render failed: %d", rec.Code)
	}

	durations := make([]time.Duration, 0, b.N)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		rec, elapsed := renderOnce()
		if rec.Code != http.StatusOK {
			b.Fatalf("SSR 500-page render failed: %d", rec.Code)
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

// BenchmarkVisitTrackerCoalesce10k measures memory-bounded coalescing of 10,000-user
// recent page visits off the GET hot path.
func BenchmarkVisitTrackerCoalesce10k(b *testing.B) {
	vt := newVisitTracker(func(context.Context, []store.PageVisit) error {
		return nil
	}, nil)
	vt.maxBatch = 0 // Disable background auto-flush so microbenchmark measures pure O(1) coalescing.

	const users = 10000
	const pages = 250
	visits := make([]store.PageVisit, users)
	now := time.Now().UTC()
	for i := 0; i < users; i++ {
		visits[i] = store.PageVisit{
			WorkspaceID: "ws-scale",
			PageID:      fmt.Sprintf("page-%03d", i%pages),
			UserID:      fmt.Sprintf("user-%05d", i),
			VisitedAt:   now.Add(time.Duration(i) * time.Millisecond),
		}
	}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		vt.Record(visits[i%users])
	}
	b.StopTimer()
}
