package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"git.packden.us/crueber/metis/internal/ids"
)

func TestPageCoverValidationAndStoreOps(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()
	st, err := Open(ctx, tmpDir, filepath.Join(tmpDir, "metis.db"), Options{NoLock: true})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	now := time.Now().UTC().Truncate(time.Second)
	u, ws, err := st.EnsureStandaloneOwner(ctx, "cover@metis.local", "", "Cover Owner")
	if err != nil {
		t.Fatal(err)
	}

	// 1. Validate allowlists and focal_y clamping.
	for _, bad := range []PageCover{
		{Kind: "external", Value: "https://evil.example/a.png"},
		{Kind: "color", Value: "neon"},
		{Kind: "pattern", Value: "checkerboard"},
		{Kind: "image", FileID: "not-a-uuid"},
	} {
		if _, _, err := NormalizePageCover(bad); err == nil {
			t.Errorf("expected NormalizePageCover(%+v) error", bad)
		}
	}

	normColor, c1, err := NormalizePageCover(PageCover{Kind: "color", Value: "PRUSSIAN"})
	if err != nil || c1.Value != "prussian" || c1.IsLight() {
		t.Fatalf("unexpected color normalize: norm=%q c=%+v err=%v", normColor, c1, err)
	}
	_, patLight, err := NormalizePageCover(PageCover{Kind: "pattern", Value: "topo"})
	if err != nil || !patLight.IsLight() {
		t.Fatalf("expected light pattern for topo, got %+v err=%v", patLight, err)
	}
	_, imgClamp, err := NormalizePageCover(PageCover{Kind: "image", FileID: ids.New(), FocalY: 145})
	if err != nil || imgClamp.FocalY != 100 || imgClamp.IsLight() {
		t.Fatalf("expected clamped image focal_y=100, got %+v err=%v", imgClamp, err)
	}

	// 2. Create page, update cover, clear cover, duplicate non-image vs image cover.
	pg, err := st.CreatePage(ctx, CreatePageInput{
		WorkspaceID: ws.ID,
		Title:       "Covered Page",
		CreatedBy:   u.ID,
	})
	if err != nil {
		t.Fatal(err)
	}

	patJSON, _, err := NormalizePageCover(PageCover{Kind: "pattern", Value: "blueprint"})
	if err != nil {
		t.Fatal(err)
	}
	updated, err := st.UpdatePageCover(ctx, ws.ID, pg.ID, &patJSON, u.ID, now)
	if err != nil || updated.Cover == nil || *updated.Cover != patJSON {
		t.Fatalf("UpdatePageCover(pattern) = (%+v, %v)", updated, err)
	}

	// Reload from DB confirms cover persisted across scanPage.
	reloaded, err := st.GetPageByID(ctx, ws.ID, pg.ID)
	if err != nil || reloaded.Cover == nil || *reloaded.Cover != patJSON {
		t.Fatalf("GetPageByID cover mismatch: %+v err=%v", reloaded.Cover, err)
	}

	// Duplicate copies pattern cover cleanly.
	dupPat, err := st.DuplicatePage(ctx, DuplicatePageInput{
		WorkspaceID:  ws.ID,
		SourcePageID: pg.ID,
		Title:        "Dup Pattern",
		ActorID:      u.ID,
		Now:          now,
	})
	if err != nil || dupPat.Cover == nil || *dupPat.Cover != patJSON {
		t.Fatalf("DuplicatePage pattern cover mismatch: %+v err=%v", dupPat.Cover, err)
	}

	// Duplicate skips image cover (never dangling foreign page's file_id).
	imgJSON, _, _ := NormalizePageCover(PageCover{Kind: "image", FileID: ids.New(), FocalY: 40})
	if _, err := st.UpdatePageCover(ctx, ws.ID, pg.ID, &imgJSON, u.ID, now); err != nil {
		t.Fatal(err)
	}
	dupImg, err := st.DuplicatePage(ctx, DuplicatePageInput{
		WorkspaceID:  ws.ID,
		SourcePageID: pg.ID,
		Title:        "Dup Image",
		ActorID:      u.ID,
		Now:          now,
	})
	if err != nil || dupImg.Cover != nil {
		t.Fatalf("DuplicatePage must not copy foreign image file reference, got %+v err=%v", dupImg.Cover, err)
	}

	// Subtree export preserves cover and import remaps image file ID.
	exp, err := st.ExportPageSubtreeSnapshot(ctx, ExportPageSubtreeInput{
		WorkspaceID:     ws.ID,
		RootPageID:      pg.ID,
		IncludeSubpages: true,
	})
	if err != nil || len(exp.Pages) != 1 || exp.Pages[0].Cover == nil || *exp.Pages[0].Cover != imgJSON {
		t.Fatalf("ExportPageSubtreeSnapshot cover mismatch: %+v err=%v", exp.Pages, err)
	}

	ws2, err := st.CreateWorkspaceWithKind(ctx, "cover-dst", "Cover Dst", u.ID, "shared")
	if err != nil {
		t.Fatal(err)
	}
	newFileID := ids.New()
	remappedJSON, _, _ := NormalizePageCover(PageCover{Kind: "image", FileID: newFileID, FocalY: 40})
	newPageID := ids.New()
	_, err = st.ImportWorkspaceSnapshotTx(ctx, ImportWorkspaceInput{
		WorkspaceID: ws2.ID,
		ActorID:     u.ID,
		Export:      &exp,
		PageIDMap:   map[string]string{pg.ID: newPageID},
		PageCovers:  map[string]*string{pg.ID: &remappedJSON},
		Now:         now,
	})
	if err != nil {
		t.Fatal(err)
	}
	imported, err := st.GetPageByID(ctx, ws2.ID, newPageID)
	if err != nil || imported.Cover == nil || *imported.Cover != remappedJSON {
		t.Fatalf("ImportWorkspaceSnapshotTx cover remap mismatch: %+v err=%v", imported.Cover, err)
	}

	// Clearing cover sets nil.
	cleared, err := st.UpdatePageCover(ctx, ws.ID, pg.ID, nil, u.ID, now)
	if err != nil || cleared.Cover != nil {
		t.Fatalf("expected cleared nil cover, got %+v err=%v", cleared.Cover, err)
	}
}
