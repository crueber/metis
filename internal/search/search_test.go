package search

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"git.packden.us/crueber/metis/internal/ids"
	"git.packden.us/crueber/metis/internal/store"
)

func TestSearchFiltersACLAndHighlighting(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()
	st, err := store.Open(ctx, tmpDir, filepath.Join(tmpDir, "metis.db"), store.Options{NoLock: true})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	alice, err := st.CreateUser(ctx, "alice@acme.test", "hash", "Alice", false)
	if err != nil {
		t.Fatal(err)
	}
	bob, err := st.CreateUser(ctx, "bob@acme.test", "hash", "Bob", false)
	if err != nil {
		t.Fatal(err)
	}
	ws, err := st.CreateWorkspace(ctx, "acme", "Acme", alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	eng, err := st.CreateTeamspace(ctx, ws.ID, "engineering", "Engineering", "#2D6A4F", "", "editor")
	if err != nil {
		t.Fatal(err)
	}

	pubPage, err := st.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: ws.ID, TeamspaceID: &eng.ID, Title: "Q4 Architecture Spec", CreatedBy: alice.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	privPage, err := st.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: ws.ID, Title: "Private Architecture Secret", CreatedBy: bob.ID,
	})
	if err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC()
	if err := st.WithTx(ctx, func(tx *sql.Tx) error {
		b1 := ids.New()
		if _, err := st.InsertBlockTx(ctx, tx, store.Block{
			ID: b1, WorkspaceID: ws.ID, PageID: pubPage.ID, Depth: 0, OrderKey: "V",
			Type: "paragraph", Props: `{"text":[{"t":"text","v":"Fractional orderkey benchmark"}]}`,
			PlainText: "Fractional orderkey benchmark", Version: 1, CreatedBy: alice.ID, UpdatedBy: alice.ID, CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			return err
		}
		if err := st.UpsertBlockFTSTx(ctx, tx, ws.ID, pubPage.ID, b1, pubPage.Title, "Fractional orderkey benchmark"); err != nil {
			return err
		}
		if err := st.RebuildPageFTSBodyTx(ctx, tx, ws.ID, pubPage.ID); err != nil {
			return err
		}

		b2 := ids.New()
		if _, err := st.InsertBlockTx(ctx, tx, store.Block{
			ID: b2, WorkspaceID: ws.ID, PageID: privPage.ID, Depth: 0, OrderKey: "V",
			Type: "paragraph", Props: `{"text":[{"t":"text","v":"Secret fractional orderkey"}]}`,
			PlainText: "Secret fractional orderkey", Version: 1, CreatedBy: bob.ID, UpdatedBy: bob.ID, CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			return err
		}
		if err := st.UpsertBlockFTSTx(ctx, tx, ws.ID, privPage.ID, b2, privPage.Title, "Secret fractional orderkey"); err != nil {
			return err
		}
		return st.RebuildPageFTSBodyTx(ctx, tx, ws.ID, privPage.ID)
	}); err != nil {
		t.Fatal(err)
	}

	svc := NewService(st)
	canViewAlice := func(pid string) bool { return pid != privPage.ID }

	// FR-074: private page never leaks when caller lacks view access.
	res, err := svc.Search(ctx, Query{WorkspaceID: ws.ID, Q: "Architecture"}, canViewAlice)
	if err != nil {
		t.Fatalf("Search failed: %v", err)
	}
	if len(res.Hits) != 1 || res.Hits[0].PageID != pubPage.ID {
		t.Fatalf("expected only pubPage, got %+v", res.Hits)
	}
	if !strings.Contains(res.Hits[0].Snippet, "<mark>") {
		t.Errorf("expected <mark> in snippet: %q", res.Hits[0].Snippet)
	}

	// Nil canView fails closed.
	nilRes, err := svc.Search(ctx, Query{WorkspaceID: ws.ID, Q: "Architecture"}, nil)
	if err != nil || len(nilRes.Hits) != 0 {
		t.Fatalf("expected 0 hits on nil canView, got %+v err=%v", nilRes, err)
	}

	// Combined chips: in:engineering + by:alice + sinceDays:30 + titleOnly:false.
	chipRes, err := svc.Search(ctx, Query{
		WorkspaceID:   ws.ID,
		Q:             "orderkey",
		TeamspaceSlug: "engineering",
		AuthorID:      alice.ID,
		SinceDays:     30,
	}, canViewAlice)
	if err != nil || len(chipRes.Hits) != 1 || chipRes.Hits[0].PageID != pubPage.ID {
		t.Fatalf("combined chip search failed: %+v err=%v", chipRes, err)
	}

	// TitleOnly excludes body-only terms.
	titleOnly, err := svc.Search(ctx, Query{
		WorkspaceID: ws.ID,
		Q:           "orderkey",
		TitleOnly:   true,
	}, canViewAlice)
	if err != nil || len(titleOnly.Hits) != 0 {
		t.Fatalf("expected 0 hits for TitleOnly on body term, got %+v err=%v", titleOnly, err)
	}

	// RecentPages honors canView.
	_ = st.RecordPageVisit(ctx, alice.ID, ws.ID, pubPage.ID, now)
	_ = st.RecordPageVisit(ctx, alice.ID, ws.ID, privPage.ID, now.Add(time.Second))
	recents, err := svc.RecentPages(ctx, alice.ID, ws.ID, 6, canViewAlice)
	if err != nil || len(recents) != 1 || recents[0].ID != pubPage.ID {
		t.Fatalf("RecentPages mismatch: %+v err=%v", recents, err)
	}

	// Reindex + HighlightQueryTerms escaping check.
	if err := svc.ReindexWorkspace(ctx, ws.ID); err != nil {
		t.Fatalf("ReindexWorkspace failed: %v", err)
	}
	hl := HighlightQueryTerms(`<b>Bench</b> benchmark`, "bench")
	if hl != `&lt;b&gt;<mark>Bench</mark>&lt;/b&gt; <mark>bench</mark>mark` {
		t.Errorf("HighlightQueryTerms = %q", hl)
	}
}
