package store

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"git.packden.us/crueber/metis/internal/ids"
)

func openSitesTemplatesTestStore(t *testing.T) *Store {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	st, err := Open(ctx, dir, filepath.Join(dir, "metis.db"), Options{NoLock: true})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func TestSitesTemplatesMigrationAndDoctor(t *testing.T) {
	ctx := context.Background()
	st := openSitesTemplatesTestStore(t)

	report, err := st.DoctorVerify(ctx)
	if err != nil {
		t.Fatalf("DoctorVerify: %v", err)
	}
	if !report.IntegrityOK || !report.ChecksumsOK || !report.SchemaOK || !report.FTS5OK || !report.AuditChainOK {
		t.Fatalf("unexpected DoctorVerify failure: %+v", report)
	}
	if _, ok := report.TableCounts["page_template"]; !ok {
		t.Fatalf("DoctorVerify TableCounts missing page_template")
	}

	migs, err := loadEmbeddedMigrations(".pg.sql")
	if err != nil {
		t.Fatalf("loadEmbeddedMigrations(.pg.sql): %v", err)
	}
	var pg0017 string
	for _, m := range migs {
		if m.version == 17 {
			pg0017 = strings.ToLower(m.content)
		}
	}
	if pg0017 == "" {
		t.Fatal("missing 0017 .pg.sql migration")
	}
	for _, want := range []string{
		"create table if not exists page_template",
		"page_template_ws_idx",
		"include_subpages boolean not null default false",
		"custom_slug boolean not null default false",
		"allow_duplicate boolean not null default false",
		"share_link_sitemap_idx",
		"timestamptz not null",
	} {
		if !strings.Contains(pg0017, want) {
			t.Errorf("0017 .pg.sql missing %q", want)
		}
	}
}

func TestPageTemplateCRUD(t *testing.T) {
	ctx := context.Background()
	st := openSitesTemplatesTestStore(t)

	owner, ws, err := st.EnsureStandaloneOwner(ctx, "tpl-owner@local.metis", "hash", "Template Owner")
	if err != nil {
		t.Fatalf("EnsureStandaloneOwner: %v", err)
	}

	t0 := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
	icon1 := "doc"
	cover1, _, err := NormalizePageCover(PageCover{Kind: "color", Value: "prussian"})
	if err != nil {
		t.Fatalf("NormalizePageCover: %v", err)
	}
	blocks1 := `[{"type":"heading_1","props":{"text":[{"t":"text","v":"RFC Template"}]}}]`

	if _, err := st.CreatePageTemplate(ctx, CreatePageTemplateInput{
		WorkspaceID: ws.ID,
		Name:        "Bad JSON",
		BlocksJSON:  "{not-json",
		CreatedBy:   owner.ID,
		Now:         t0,
	}); err == nil {
		t.Fatal("expected error for invalid blocks_json")
	}

	tpl1, err := st.CreatePageTemplate(ctx, CreatePageTemplateInput{
		WorkspaceID: ws.ID,
		Name:        "Engineering RFC",
		Description: "Standard technical proposal",
		Icon:        &icon1,
		Cover:       &cover1,
		BlocksJSON:  blocks1,
		CreatedBy:   owner.ID,
		Now:         t0,
	})
	if err != nil {
		t.Fatalf("CreatePageTemplate(1): %v", err)
	}
	if tpl1.Name != "Engineering RFC" || tpl1.Description != "Standard technical proposal" ||
		tpl1.Icon == nil || *tpl1.Icon != icon1 || tpl1.Cover == nil || *tpl1.Cover != cover1 ||
		tpl1.BlocksJSON != blocks1 {
		t.Fatalf("unexpected tpl1: %+v", tpl1)
	}

	tpl2, err := st.CreatePageTemplate(ctx, CreatePageTemplateInput{
		WorkspaceID: ws.ID,
		Name:        "Meeting Notes",
		CreatedBy:   owner.ID,
		Now:         t0.Add(time.Minute),
	})
	if err != nil {
		t.Fatalf("CreatePageTemplate(2): %v", err)
	}
	if tpl2.BlocksJSON != "[]" {
		t.Fatalf("expected default empty blocks_json '[]', got %q", tpl2.BlocksJSON)
	}

	got1, err := st.GetPageTemplateByID(ctx, ws.ID, tpl1.ID)
	if err != nil {
		t.Fatalf("GetPageTemplateByID: %v", err)
	}
	if got1.ID != tpl1.ID || got1.Name != tpl1.Name || got1.Cover == nil || *got1.Cover != cover1 {
		t.Fatalf("GetPageTemplateByID mismatch: %+v", got1)
	}

	list, err := st.ListPageTemplates(ctx, ws.ID)
	if err != nil {
		t.Fatalf("ListPageTemplates: %v", err)
	}
	if len(list) != 2 || list[0].ID != tpl2.ID || list[1].ID != tpl1.ID {
		t.Fatalf("expected newest updated first [tpl2, tpl1], got %+v", list)
	}

	newName := "Engineering RFC v2"
	newDesc := "Updated RFC structure"
	newBlocks := `[{"type":"paragraph","props":{"text":[{"t":"text","v":"Context"}]}}]`
	updated1, err := st.UpdatePageTemplate(ctx, ws.ID, tpl1.ID, UpdatePageTemplateInput{
		Name:        &newName,
		Description: &newDesc,
		ClearIcon:   true,
		ClearCover:  true,
		BlocksJSON:  &newBlocks,
		Now:         t0.Add(2 * time.Minute),
	})
	if err != nil {
		t.Fatalf("UpdatePageTemplate: %v", err)
	}
	if updated1.Name != newName || updated1.Description != newDesc ||
		updated1.Icon != nil || updated1.Cover != nil || updated1.BlocksJSON != newBlocks {
		t.Fatalf("unexpected updated1: %+v", updated1)
	}

	listAfterUpdate, err := st.ListPageTemplates(ctx, ws.ID)
	if err != nil {
		t.Fatalf("ListPageTemplates after update: %v", err)
	}
	if len(listAfterUpdate) != 2 || listAfterUpdate[0].ID != tpl1.ID || listAfterUpdate[1].ID != tpl2.ID {
		t.Fatalf("expected updated tpl1 first, got %+v", listAfterUpdate)
	}

	if err := st.DeletePageTemplate(ctx, ws.ID, tpl2.ID); err != nil {
		t.Fatalf("DeletePageTemplate: %v", err)
	}
	if _, err := st.GetPageTemplateByID(ctx, ws.ID, tpl2.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound after delete, got %v", err)
	}
	if err := st.DeletePageTemplate(ctx, ws.ID, tpl2.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound on second delete, got %v", err)
	}
}

func TestShareLinkSiteFlagsRenderBundleAndSitemap(t *testing.T) {
	ctx := context.Background()
	st := openSitesTemplatesTestStore(t)

	owner, wsAlpha, err := st.EnsureStandaloneOwner(ctx, "site-owner@local.metis", "hash", "Site Owner")
	if err != nil {
		t.Fatalf("EnsureStandaloneOwner: %v", err)
	}
	wsBeta, err := st.CreateWorkspaceWithKind(ctx, "beta-docs", "Beta Docs", owner.ID, "shared")
	if err != nil {
		t.Fatalf("CreateWorkspaceWithKind(beta): %v", err)
	}
	wsTrashed, err := st.CreateWorkspaceWithKind(ctx, "aaa-trashed", "Trashed WS", owner.ID, "shared")
	if err != nil {
		t.Fatalf("CreateWorkspaceWithKind(trashed): %v", err)
	}

	now := time.Now().UTC().Truncate(time.Millisecond)
	future := now.Add(24 * time.Hour)
	past := now.Add(-1 * time.Hour)

	pgAlpha, err := st.CreatePage(ctx, CreatePageInput{WorkspaceID: wsAlpha.ID, Title: "Alpha Guide", CreatedBy: owner.ID})
	if err != nil {
		t.Fatalf("CreatePage(alpha): %v", err)
	}
	pgAlphaNoIndex, err := st.CreatePage(ctx, CreatePageInput{WorkspaceID: wsAlpha.ID, Title: "Private Index Off", CreatedBy: owner.ID})
	if err != nil {
		t.Fatalf("CreatePage(noindex): %v", err)
	}
	pgBeta, err := st.CreatePage(ctx, CreatePageInput{WorkspaceID: wsBeta.ID, Title: "Beta Handbook", CreatedBy: owner.ID})
	if err != nil {
		t.Fatalf("CreatePage(beta): %v", err)
	}
	pgBetaExpired, err := st.CreatePage(ctx, CreatePageInput{WorkspaceID: wsBeta.ID, Title: "Expired Site", CreatedBy: owner.ID})
	if err != nil {
		t.Fatalf("CreatePage(expired): %v", err)
	}
	pgBetaRevoked, err := st.CreatePage(ctx, CreatePageInput{WorkspaceID: wsBeta.ID, Title: "Revoked Site", CreatedBy: owner.ID})
	if err != nil {
		t.Fatalf("CreatePage(revoked): %v", err)
	}
	pgBetaDeleted, err := st.CreatePage(ctx, CreatePageInput{WorkspaceID: wsBeta.ID, Title: "Deleted Page", CreatedBy: owner.ID})
	if err != nil {
		t.Fatalf("CreatePage(deleted): %v", err)
	}
	pgTrashedWS, err := st.CreatePage(ctx, CreatePageInput{WorkspaceID: wsTrashed.ID, Title: "Trashed WS Page", CreatedBy: owner.ID})
	if err != nil {
		t.Fatalf("CreatePage(trashed ws): %v", err)
	}

	// Create published link with all three new flags set.
	slAlpha, err := st.CreateShareLink(ctx, CreateShareLinkInput{
		WorkspaceID:     wsAlpha.ID,
		PageID:          &pgAlpha.ID,
		Kind:            "publish",
		Slug:            "guide",
		Role:            "view",
		AllowIndex:      true,
		IncludeSubpages: true,
		CustomSlug:      true,
		AllowDuplicate:  true,
		ExpiresAt:       &future,
		CreatedBy:       owner.ID,
		Now:             now,
	})
	if err != nil {
		t.Fatalf("CreateShareLink(alpha): %v", err)
	}
	if !slAlpha.AllowIndex || !slAlpha.IncludeSubpages || !slAlpha.CustomSlug || !slAlpha.AllowDuplicate {
		t.Fatalf("expected created share link flags true, got %+v", slAlpha)
	}

	// Verify persistence via GetShareLinkByID, GetPublishedPageByWorkspaceAndSlug, and LoadPageRenderBundle.
	reloadedSL, err := st.GetShareLinkByID(ctx, wsAlpha.ID, slAlpha.ID)
	if err != nil {
		t.Fatalf("GetShareLinkByID: %v", err)
	}
	if !reloadedSL.IncludeSubpages || !reloadedSL.CustomSlug || !reloadedSL.AllowDuplicate {
		t.Fatalf("GetShareLinkByID flags mismatch: %+v", reloadedSL)
	}
	pubSL, _, err := st.GetPublishedPageByWorkspaceAndSlug(ctx, wsAlpha.Slug, "guide", now)
	if err != nil {
		t.Fatalf("GetPublishedPageByWorkspaceAndSlug: %v", err)
	}
	if !pubSL.IncludeSubpages || !pubSL.CustomSlug || !pubSL.AllowDuplicate {
		t.Fatalf("GetPublishedPageByWorkspaceAndSlug flags mismatch: %+v", pubSL)
	}
	bundle, err := st.LoadPageRenderBundle(ctx, wsAlpha.ID, owner.ID, pgAlpha.ID, 50, true, now)
	if err != nil {
		t.Fatalf("LoadPageRenderBundle: %v", err)
	}
	if len(bundle.ShareLinks) != 1 || !bundle.ShareLinks[0].IncludeSubpages || !bundle.ShareLinks[0].CustomSlug || !bundle.ShareLinks[0].AllowDuplicate {
		t.Fatalf("LoadPageRenderBundle ShareLinks flags mismatch: %+v", bundle.ShareLinks)
	}

	// Verify update via UpdatePublishedShareLinkOptions + collision check + reactivation preservation.
	fVal := false
	tVal := true
	newSlug := "guide-custom"
	updatedSL, err := st.UpdatePublishedShareLinkOptions(ctx, wsAlpha.ID, slAlpha.ID, UpdatePublishedShareLinkOptionsInput{
		IncludeSubpages: &fVal,
		CustomSlug:      &tVal,
		AllowDuplicate:  &fVal,
		Slug:            &newSlug,
		Now:             now.Add(time.Second),
	})
	if err != nil {
		t.Fatalf("UpdatePublishedShareLinkOptions: %v", err)
	}
	if updatedSL.Slug != newSlug || updatedSL.IncludeSubpages || !updatedSL.CustomSlug || updatedSL.AllowDuplicate {
		t.Fatalf("UpdatePublishedShareLinkOptions mismatch: %+v", updatedSL)
	}

	if err := st.RevokeShareLink(ctx, wsAlpha.ID, slAlpha.ID, now.Add(2*time.Second)); err != nil {
		t.Fatalf("RevokeShareLink: %v", err)
	}
	reactivated, err := st.ReactivatePublishedShareLink(ctx, wsAlpha.ID, pgAlpha.ID, true, now.Add(3*time.Second))
	if err != nil {
		t.Fatalf("ReactivatePublishedShareLink: %v", err)
	}
	if !reactivated.CustomSlug || reactivated.IncludeSubpages || reactivated.AllowDuplicate || !reactivated.AllowIndex {
		t.Fatalf("ReactivatePublishedShareLink did not preserve publish flags: %+v", reactivated)
	}

	// Additional links for sitemap filtering & deterministic ordering.
	if _, err := st.CreateShareLink(ctx, CreateShareLinkInput{
		WorkspaceID: wsAlpha.ID, PageID: &pgAlphaNoIndex.ID, Kind: "publish", Slug: "no-index",
		AllowIndex: false, CreatedBy: owner.ID, Now: now,
	}); err != nil {
		t.Fatalf("CreateShareLink(noindex): %v", err)
	}
	if _, err := st.CreateShareLink(ctx, CreateShareLinkInput{
		WorkspaceID: wsAlpha.ID, PageID: &pgAlpha.ID, Kind: "page", Slug: "secret-page-link",
		TokenHash: ptrString("tok-hash-1"), AllowIndex: true, CreatedBy: owner.ID, Now: now,
	}); err != nil {
		t.Fatalf("CreateShareLink(kind=page): %v", err)
	}
	slBeta, err := st.CreateShareLink(ctx, CreateShareLinkInput{
		WorkspaceID: wsBeta.ID, PageID: &pgBeta.ID, Kind: "publish", Slug: "handbook",
		AllowIndex: true, IncludeSubpages: true, CreatedBy: owner.ID, Now: now,
	})
	if err != nil {
		t.Fatalf("CreateShareLink(beta): %v", err)
	}
	// Slug collision rejection on UpdatePublishedShareLinkOptions.
	if _, err := st.CreateShareLink(ctx, CreateShareLinkInput{
		WorkspaceID: wsBeta.ID, PageID: &pgBetaExpired.ID, Kind: "publish", Slug: "expired-site",
		AllowIndex: true, ExpiresAt: &past, CreatedBy: owner.ID, Now: now,
	}); err != nil {
		t.Fatalf("CreateShareLink(expired): %v", err)
	}
	takenSlug := "expired-site"
	if _, err := st.UpdatePublishedShareLinkOptions(ctx, wsBeta.ID, slBeta.ID, UpdatePublishedShareLinkOptionsInput{
		Slug: &takenSlug,
		Now:  now,
	}); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict on duplicate publish slug, got %v", err)
	}

	slRevoked, err := st.CreateShareLink(ctx, CreateShareLinkInput{
		WorkspaceID: wsBeta.ID, PageID: &pgBetaRevoked.ID, Kind: "publish", Slug: "revoked-site",
		AllowIndex: true, CreatedBy: owner.ID, Now: now,
	})
	if err != nil {
		t.Fatalf("CreateShareLink(revoked): %v", err)
	}
	if err := st.RevokeShareLink(ctx, wsBeta.ID, slRevoked.ID, now); err != nil {
		t.Fatalf("RevokeShareLink(beta): %v", err)
	}
	if _, err := st.CreateShareLink(ctx, CreateShareLinkInput{
		WorkspaceID: wsBeta.ID, PageID: &pgBetaDeleted.ID, Kind: "publish", Slug: "deleted-page",
		AllowIndex: true, CreatedBy: owner.ID, Now: now,
	}); err != nil {
		t.Fatalf("CreateShareLink(deleted page): %v", err)
	}
	if err := st.DeletePageSoft(ctx, wsBeta.ID, pgBetaDeleted.ID, owner.ID, now); err != nil {
		t.Fatalf("DeletePageSoft: %v", err)
	}
	if _, err := st.CreateShareLink(ctx, CreateShareLinkInput{
		WorkspaceID: wsTrashed.ID, PageID: &pgTrashedWS.ID, Kind: "publish", Slug: "trashed-ws-page",
		AllowIndex: true, CreatedBy: owner.ID, Now: now,
	}); err != nil {
		t.Fatalf("CreateShareLink(trashed ws): %v", err)
	}
	if _, err := st.Writer().ExecContext(ctx, `UPDATE workspace SET deleted_at = ? WHERE id = ?;`, formatTime(now), wsTrashed.ID); err != nil {
		t.Fatalf("soft-delete workspace: %v", err)
	}

	entries, err := st.ListIndexablePublishedPages(ctx)
	if err != nil {
		t.Fatalf("ListIndexablePublishedPages: %v", err)
	}
	if len(entries) != 2 {
		t.Fatalf("expected 2 indexable published pages, got %d: %+v", len(entries), entries)
	}
	// Ordered by w.slug ASC, sl.slug ASC, sl.id ASC ("beta-docs" < wsAlpha.Slug).
	if entries[0].WorkspaceID != wsBeta.ID || entries[0].WorkspaceSlug != "beta-docs" ||
		entries[0].PageID != pgBeta.ID || entries[0].PageTitle != "Beta Handbook" ||
		entries[0].ShareLink.Slug != "handbook" || !entries[0].ShareLink.IncludeSubpages {
		t.Fatalf("unexpected first sitemap entry: %+v", entries[0])
	}
	if entries[1].WorkspaceID != wsAlpha.ID || entries[1].WorkspaceSlug != wsAlpha.Slug ||
		entries[1].PageID != pgAlpha.ID || entries[1].PageTitle != "Alpha Guide" ||
		entries[1].ShareLink.Slug != "guide-custom" || !entries[1].ShareLink.CustomSlug ||
		entries[1].PageUpdatedAt.IsZero() {
		t.Fatalf("unexpected second sitemap entry: %+v", entries[1])
	}
}

func TestPageTemplateExportImportAndContentFingerprint(t *testing.T) {
	ctx := context.Background()
	st := openSitesTemplatesTestStore(t)

	owner, wsSrc, err := st.EnsureStandaloneOwner(ctx, "exp-owner@local.metis", "hash", "Export Owner")
	if err != nil {
		t.Fatalf("EnsureStandaloneOwner: %v", err)
	}
	wsDst, err := st.CreateWorkspaceWithKind(ctx, "dst-templates", "Dest Templates", owner.ID, "shared")
	if err != nil {
		t.Fatalf("CreateWorkspaceWithKind: %v", err)
	}

	fpBefore, err := st.ContentFingerprint(ctx)
	if err != nil {
		t.Fatalf("ContentFingerprint(before): %v", err)
	}

	t0 := time.Date(2026, 7, 1, 12, 0, 0, 0, time.UTC)
	icon := "sparkles"
	cover, _, err := NormalizePageCover(PageCover{Kind: "pattern", Value: "topo"})
	if err != nil {
		t.Fatalf("NormalizePageCover: %v", err)
	}
	tpl, err := st.CreatePageTemplate(ctx, CreatePageTemplateInput{
		WorkspaceID: wsSrc.ID,
		Name:        "Weekly Sync",
		Description: "Agenda and action items",
		Icon:        &icon,
		Cover:       &cover,
		BlocksJSON:  `[{"type":"paragraph","props":{"text":[{"t":"text","v":"Agenda"}]}}]`,
		CreatedBy:   owner.ID,
		Now:         t0,
	})
	if err != nil {
		t.Fatalf("CreatePageTemplate: %v", err)
	}

	fpAfterCreate, err := st.ContentFingerprint(ctx)
	if err != nil {
		t.Fatalf("ContentFingerprint(after create): %v", err)
	}
	if fpAfterCreate == fpBefore {
		t.Fatal("expected ContentFingerprint to change after CreatePageTemplate")
	}

	// Snapshot export includes page_templates.
	snap, err := st.ExportWorkspaceSnapshot(ctx, wsSrc.ID)
	if err != nil {
		t.Fatalf("ExportWorkspaceSnapshot: %v", err)
	}
	if len(snap.PageTemplates) != 1 || snap.PageTemplates[0].ID != tpl.ID || snap.PageTemplates[0].Name != "Weekly Sync" {
		t.Fatalf("unexpected exported PageTemplates: %+v", snap.PageTemplates)
	}

	// Streamed export includes valid JSON page_templates array.
	var streamedBuf bytes.Buffer
	if _, _, err := st.StreamWorkspaceExportJSON(ctx, wsSrc.ID, &streamedBuf, 1000); err != nil {
		t.Fatalf("StreamWorkspaceExportJSON: %v", err)
	}
	if !json.Valid(streamedBuf.Bytes()) {
		t.Fatalf("streamed workspace export is not valid JSON")
	}
	var decodedSnap WorkspaceExport
	if err := json.Unmarshal(streamedBuf.Bytes(), &decodedSnap); err != nil {
		t.Fatalf("unmarshal streamed WorkspaceExport: %v", err)
	}
	if len(decodedSnap.PageTemplates) != 1 || decodedSnap.PageTemplates[0].Name != "Weekly Sync" ||
		decodedSnap.PageTemplates[0].BlocksJSON != tpl.BlocksJSON {
		t.Fatalf("unexpected streamed PageTemplates: %+v", decodedSnap.PageTemplates)
	}

	// Import snapshot into wsDst imports page_templates cleanly with new IDs.
	impRes, err := st.ImportWorkspaceSnapshotTx(ctx, ImportWorkspaceInput{
		WorkspaceID: wsDst.ID,
		ActorID:     owner.ID,
		Export:      &snap,
		PageIDMap:   map[string]string{},
		Now:         t0.Add(time.Minute),
	})
	if err != nil {
		t.Fatalf("ImportWorkspaceSnapshotTx: %v", err)
	}
	if impRes.ImportedPageTemplates != 1 {
		t.Fatalf("expected ImportedPageTemplates=1, got %d", impRes.ImportedPageTemplates)
	}

	dstTpls, err := st.ListPageTemplates(ctx, wsDst.ID)
	if err != nil {
		t.Fatalf("ListPageTemplates(dst): %v", err)
	}
	if len(dstTpls) != 1 {
		t.Fatalf("expected 1 imported page template, got %d", len(dstTpls))
	}
	if dstTpls[0].ID == tpl.ID || !ids.IsValid(dstTpls[0].ID) ||
		dstTpls[0].WorkspaceID != wsDst.ID ||
		dstTpls[0].Name != tpl.Name ||
		dstTpls[0].Description != tpl.Description ||
		dstTpls[0].Icon == nil || *dstTpls[0].Icon != icon ||
		dstTpls[0].Cover == nil || *dstTpls[0].Cover != cover ||
		dstTpls[0].BlocksJSON != tpl.BlocksJSON {
		t.Fatalf("imported page template mismatch: %+v", dstTpls[0])
	}

	// Update and Delete page_template alter ContentFingerprint.
	newDesc := "Updated agenda"
	if _, err := st.UpdatePageTemplate(ctx, wsSrc.ID, tpl.ID, UpdatePageTemplateInput{
		Description: &newDesc,
		Now:         t0.Add(2 * time.Minute),
	}); err != nil {
		t.Fatalf("UpdatePageTemplate: %v", err)
	}
	fpAfterUpdate, err := st.ContentFingerprint(ctx)
	if err != nil {
		t.Fatalf("ContentFingerprint(after update): %v", err)
	}
	if fpAfterUpdate == fpAfterCreate {
		t.Fatal("expected ContentFingerprint to change after UpdatePageTemplate")
	}

	if err := st.DeletePageTemplate(ctx, wsSrc.ID, tpl.ID); err != nil {
		t.Fatalf("DeletePageTemplate: %v", err)
	}
	fpAfterDelete, err := st.ContentFingerprint(ctx)
	if err != nil {
		t.Fatalf("ContentFingerprint(after delete): %v", err)
	}
	if fpAfterDelete == fpAfterUpdate {
		t.Fatal("expected ContentFingerprint to change after DeletePageTemplate")
	}
}

func ptrString(s string) *string { return &s }
