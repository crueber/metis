package server

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"git.packden.us/crueber/metis/internal/block"
	"git.packden.us/crueber/metis/internal/dbview"
	"git.packden.us/crueber/metis/internal/ids"
	"git.packden.us/crueber/metis/internal/page"
	"git.packden.us/crueber/metis/internal/store"
)

func makeTestPNGBytes(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 4, 4))
	img.Set(1, 1, color.RGBA{R: 35, G: 78, B: 112, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("png.Encode: %v", err)
	}
	return buf.Bytes()
}

func makeZipBytes(t *testing.T, entries map[string][]byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, data := range entries {
		fw, err := zw.Create(name)
		if err != nil {
			t.Fatalf("zip create %s: %v", name, err)
		}
		if _, err := fw.Write(data); err != nil {
			t.Fatalf("zip write %s: %v", name, err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("zip close: %v", err)
	}
	return buf.Bytes()
}

func TestExternalImportNotionAndObsidianZIP(t *testing.T) {
	env := newTestEnv(t, false, false)
	ctx := context.Background()
	base := "https://metis.example.com"

	owner, ownerCookies, ownerCSRF := loginTestUser(t, env, "ext-owner@acme.test", "Owner Ext", "StrongPassExt1!")
	member, memberCookies, memberCSRF := loginTestUser(t, env, "ext-member@acme.test", "Member Ext", "StrongPassExt2!")

	ws, err := env.store.CreateWorkspace(ctx, "ext-ws", "External Import WS", owner.ID)
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}
	if _, err := env.store.Writer().ExecContext(ctx,
		`INSERT INTO membership (id, workspace_id, user_id, role, created_at, updated_at) VALUES (?, ?, ?, 'member', datetime('now'), datetime('now'));`,
		ids.New(), ws.ID, member.ID); err != nil {
		t.Fatalf("insert member: %v", err)
	}

	pngBytes := makeTestPNGBytes(t)
	parentUUID := "0123456789abcdef0123456789abcdef"
	childUUID := "fedcba9876543210fedcba9876543210"
	dbUUID := "aaaa1111bbbb2222cccc3333dddd4444"

	notionZip := makeZipBytes(t, map[string][]byte{
		"__MACOSX/._junk": []byte("junk"),
		"Handbook " + parentUUID + ".md": []byte(
			"# Engineering Handbook\n\nSee [Onboarding](Handbook%20" + parentUUID + "/Onboarding%20" + childUUID + ".md) and [Missing](NoSuch%2011111111111111111111111111111111.md).\n\n![Logo](Handbook%20" + parentUUID + "/logo.png)\n\n![Unsafe](Handbook%20" + parentUUID + "/evil.svg)\n",
		),
		"Handbook " + parentUUID + "/Onboarding " + childUUID + ".md": []byte(
			"Welcome aboard! Check [Roadmap](Roadmap%20" + dbUUID + ".csv).\n",
		),
		"Handbook " + parentUUID + "/Roadmap " + dbUUID + ".csv": []byte(
			"Title,Status,Points\nLaunch v1,Done,5\nImport Docs,Todo,3\n",
		),
		"Handbook " + parentUUID + "/logo.png": pngBytes,
		"Handbook " + parentUUID + "/evil.svg": []byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`),
	})

	// Non-admin member forbidden -> 403.
	if recForbid := doMultipartUpload(env, base+"/api/v1/workspaces/"+ws.ID+"/import/notion", memberCookies, memberCSRF, "file", "notion.zip", "application/zip", notionZip, nil); recForbid.Code != http.StatusForbidden {
		t.Fatalf("non-admin notion import got %d, want 403: %s", recForbid.Code, recForbid.Body.String())
	}

	// Path traversal rejected -> 422.
	badZip := makeZipBytes(t, map[string][]byte{
		"../escape.md": []byte("# Escape\n"),
	})
	if recBad := doMultipartUpload(env, base+"/api/v1/workspaces/"+ws.ID+"/import/notion", ownerCookies, ownerCSRF, "file", "bad.zip", "application/zip", badZip, nil); recBad.Code != http.StatusUnprocessableEntity {
		t.Fatalf("traversal zip got %d, want 422: %s", recBad.Code, recBad.Body.String())
	}

	// Dry-run preview must not mutate DB.
	pagesBefore, err := env.store.ListSidebarPages(ctx, ws.ID, owner.ID)
	if err != nil {
		t.Fatalf("ListSidebarPages before dry_run: %v", err)
	}
	recDry := doMultipartUpload(env, base+"/api/v1/workspaces/"+ws.ID+"/import/notion?dry_run=1", ownerCookies, ownerCSRF, "file", "notion.zip", "application/zip", notionZip, nil)
	if recDry.Code != http.StatusOK {
		t.Fatalf("notion dry_run got %d: %s", recDry.Code, recDry.Body.String())
	}
	var dryOut struct {
		Preview         bool                   `json:"preview"`
		Source          string                 `json:"source"`
		Pages           []extImportPreviewPage `json:"pages"`
		Databases       []extImportPreviewDB   `json:"databases"`
		MediaCount      int                    `json:"media_count"`
		ResolvedLinks   int                    `json:"resolved_links"`
		UnresolvedLinks int                    `json:"unresolved_links"`
	}
	if err := json.Unmarshal(recDry.Body.Bytes(), &dryOut); err != nil {
		t.Fatalf("decode dry_run: %v", err)
	}
	if !dryOut.Preview || dryOut.Source != "notion" || len(dryOut.Pages) != 2 || len(dryOut.Databases) != 1 || dryOut.MediaCount != 2 || dryOut.ResolvedLinks != 2 || dryOut.UnresolvedLinks != 1 {
		t.Fatalf("unexpected dry_run summary: %+v", dryOut)
	}
	if pagesAfter, err := env.store.ListSidebarPages(ctx, ws.ID, owner.ID); err != nil || len(pagesAfter) != len(pagesBefore) {
		t.Fatalf("dry_run mutated workspace pages: before=%d after=%d err=%v", len(pagesBefore), len(pagesAfter), err)
	}

	// Full Notion import.
	recImp := doMultipartUpload(env, base+"/api/v1/workspaces/"+ws.ID+"/import/notion", ownerCookies, ownerCSRF, "file", "notion.zip", "application/zip", notionZip, nil)
	if recImp.Code != http.StatusOK {
		t.Fatalf("notion import got %d: %s", recImp.Code, recImp.Body.String())
	}
	var impOut struct {
		Preview           bool                  `json:"preview"`
		Source            string                `json:"source"`
		ImportedPages     int                   `json:"imported_pages"`
		ImportedDatabases int                   `json:"imported_databases"`
		ImportedRows      int                   `json:"imported_rows"`
		ImportedBlocks    int                   `json:"imported_blocks"`
		ImportedFiles     int                   `json:"imported_files"`
		ResolvedLinks     int                   `json:"resolved_links"`
		UnresolvedLinks   int                   `json:"unresolved_links"`
		Warnings          []store.ImportWarning `json:"warnings"`
	}
	if err := json.Unmarshal(recImp.Body.Bytes(), &impOut); err != nil {
		t.Fatalf("decode notion import: %v", err)
	}
	if impOut.Preview || impOut.Source != "notion" || impOut.ImportedPages != 2 || impOut.ImportedDatabases != 1 || impOut.ImportedRows != 2 || impOut.ImportedFiles != 1 || impOut.ResolvedLinks != 2 || impOut.UnresolvedLinks != 1 || len(impOut.Warnings) == 0 {
		t.Fatalf("unexpected notion import summary: %+v", impOut)
	}

	pagesAfter, err := env.store.ListSidebarPages(ctx, ws.ID, owner.ID)
	if err != nil {
		t.Fatalf("ListSidebarPages: %v", err)
	}
	byTitle := make(map[string]store.Page, len(pagesAfter))
	for _, pg := range pagesAfter {
		byTitle[pg.Title] = pg
	}
	handbookPg, okH := byTitle["Engineering Handbook"]
	onboardingPg, okO := byTitle["Onboarding"]
	roadmapPg, okR := byTitle["Roadmap"]
	if !okH || !okO || !okR {
		t.Fatalf("expected stripped Notion pages in %+v", byTitle)
	}
	if onboardingPg.ParentPageID == nil || *onboardingPg.ParentPageID != handbookPg.ID {
		t.Fatalf("Onboarding parent = %v, want %s", onboardingPg.ParentPageID, handbookPg.ID)
	}
	if roadmapPg.ParentPageID == nil || *roadmapPg.ParentPageID != handbookPg.ID || roadmapPg.Kind != "collection" {
		t.Fatalf("Roadmap parent/kind mismatch: %+v", roadmapPg)
	}

	// Obsidian/Markdown import with virtual folder, index note, wikilinks, and ![[embeds]].
	mdZip := makeZipBytes(t, map[string][]byte{
		".obsidian/app.json": []byte(`{"strictLineBreaks":false}`),
		"Vault/Area.md":      []byte("# Area Index\n\nLink to [[Deep Note|My Deep Note]].\n\n![[shot.png]]\n"),
		"Vault/Area/Deep Note.md": []byte(
			"Back to [[Area]].\n",
		),
		"Vault/assets/shot.png": pngBytes,
	})
	recMD := doMultipartUpload(env, base+"/api/v1/workspaces/"+ws.ID+"/import/markdown", ownerCookies, ownerCSRF, "file", "obsidian.zip", "application/zip", mdZip, nil)
	if recMD.Code != http.StatusOK {
		t.Fatalf("markdown import got %d: %s", recMD.Code, recMD.Body.String())
	}
	var mdOut struct {
		Source        string `json:"source"`
		ImportedPages int    `json:"imported_pages"`
		ImportedFiles int    `json:"imported_files"`
		ResolvedLinks int    `json:"resolved_links"`
	}
	if err := json.Unmarshal(recMD.Body.Bytes(), &mdOut); err != nil {
		t.Fatalf("decode markdown import: %v", err)
	}
	// Virtual folder "Vault" + "Area Index" + "Deep Note" = 3 pages.
	if mdOut.Source != "markdown" || mdOut.ImportedPages != 3 || mdOut.ImportedFiles != 1 || mdOut.ResolvedLinks != 2 {
		t.Fatalf("unexpected markdown import summary: %+v", mdOut)
	}
}

func TestSinglePageAndSubtreeExportFormatsAndACLPruning(t *testing.T) {
	env := newTestEnv(t, false, false)
	ctx := context.Background()
	base := "https://metis.example.com"

	owner, ownerCookies, ownerCSRF := loginTestUser(t, env, "exp-owner@acme.test", "Owner Exp", "StrongPassExp1!")
	viewer, viewerCookies, _ := loginTestUser(t, env, "exp-viewer@acme.test", "Viewer Exp", "StrongPassExp2!")
	outsider, outsiderCookies, _ := loginTestUser(t, env, "exp-outsider@acme.test", "Outsider Exp", "StrongPassExp3!")
	_ = outsider

	ws, err := env.store.CreateWorkspaceWithKind(ctx, "exp-ws", "Export WS", owner.ID, "shared")
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}
	if _, err := env.store.Writer().ExecContext(ctx,
		`INSERT INTO membership (id, workspace_id, user_id, role, created_at, updated_at) VALUES (?, ?, ?, 'member', datetime('now'), datetime('now'));`,
		ids.New(), ws.ID, viewer.ID); err != nil {
		t.Fatalf("insert member: %v", err)
	}

	// Create embedded database + accessible/restricted pages + image file.
	collRes, err := env.server.dbViewSvc.ImportCollectionCSV(ctx, dbview.ImportCSVInput{
		WorkspaceID: ws.ID,
		Title:       "Metrics DB",
		ActorID:     owner.ID,
		CSVData:     []byte("Name,Score\nAlpha,10\nBeta,20\n"),
	})
	if err != nil {
		t.Fatalf("ImportCollectionCSV: %v", err)
	}

	rootPg, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: ws.ID,
		Title:       "Release <Plan> & Notes",
		CreatedBy:   owner.ID,
	})
	if err != nil {
		t.Fatalf("CreatePage root: %v", err)
	}
	publicChild, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID:  ws.ID,
		ParentPageID: &rootPg.ID,
		Title:        "Public Child",
		CreatedBy:    owner.ID,
	})
	if err != nil {
		t.Fatalf("CreatePage publicChild: %v", err)
	}
	secretChild, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID:  ws.ID,
		ParentPageID: &rootPg.ID,
		Title:        "Secret Child",
		Restricted:   true,
		CreatedBy:    owner.ID,
	})
	if err != nil {
		t.Fatalf("CreatePage secretChild: %v", err)
	}
	secretGrandchild, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID:  ws.ID,
		ParentPageID: &secretChild.ID,
		Title:        "Secret Grandchild",
		CreatedBy:    owner.ID,
	})
	if err != nil {
		t.Fatalf("CreatePage secretGrandchild: %v", err)
	}
	_ = secretGrandchild

	pngBytes := makeTestPNGBytes(t)
	storedImg, err := env.server.blobSvc.Store().Ingest(bytes.NewReader(pngBytes), "image/png", 0)
	if err != nil {
		t.Fatalf("Ingest PNG: %v", err)
	}
	imgFileRec, err := env.store.CreateFileRecord(ctx, store.FileRecord{
		ID:          ids.New(),
		WorkspaceID: ws.ID,
		PageID:      &rootPg.ID,
		UploaderID:  owner.ID,
		Name:        "arch.png",
		MIME:        storedImg.MIME,
		SizeBytes:   storedImg.SizeBytes,
		SHA256:      storedImg.SHA256,
		StorageKey:  storedImg.StorageKey,
		Width:       storedImg.Width,
		Height:      storedImg.Height,
		Status:      "ready",
		CreatedAt:   time.Now().UTC(),
	})
	if err != nil {
		t.Fatalf("CreateFileRecord: %v", err)
	}

	mkProps := func(v any) json.RawMessage {
		b, _ := json.Marshal(v)
		return b
	}
	if _, err := env.server.pageSvc.ApplyBatch(ctx, page.BatchRequest{
		WorkspaceID: ws.ID,
		PageID:      rootPg.ID,
		ActorID:     owner.ID,
		BaseVersion: int64(rootPg.Version),
		Ops: []page.Op{
			{OpID: ids.New(), Kind: "insert", ClientBlockID: ids.New(), Type: block.TypeHeading, Props: mkProps(block.HeadingProps{Level: 2, Text: []block.Span{{T: block.SpanText, V: "Overview"}}, PropsSchemaVersion: 1})},
			{OpID: ids.New(), Kind: "insert", ClientBlockID: ids.New(), Type: block.TypeParagraph, Props: mkProps(block.ParagraphProps{Text: []block.Span{{T: block.SpanText, V: `<script>xss()</script> body`}}, PropsSchemaVersion: 1})},
			{OpID: ids.New(), Kind: "insert", ClientBlockID: ids.New(), Type: block.TypeEquation, Props: mkProps(block.EquationProps{Expression: `\frac{a}{b}`, PropsSchemaVersion: 1})},
			{OpID: ids.New(), Kind: "insert", ClientBlockID: ids.New(), Type: block.TypeImage, Props: mkProps(block.ImageProps{FileID: imgFileRec.ID, Alt: "Arch diagram", PropsSchemaVersion: 1})},
			{OpID: ids.New(), Kind: "insert", ClientBlockID: ids.New(), Type: block.TypeDatabase, Props: mkProps(block.DatabaseProps{CollectionID: collRes.Collection.ID, PropsSchemaVersion: 1})},
		},
	}); err != nil {
		t.Fatalf("ApplyBatch rootPg: %v", err)
	}
	if _, err := env.server.pageSvc.ApplyBatch(ctx, page.BatchRequest{
		WorkspaceID: ws.ID,
		PageID:      publicChild.ID,
		ActorID:     owner.ID,
		BaseVersion: int64(publicChild.Version),
		Ops: []page.Op{
			{OpID: ids.New(), Kind: "insert", ClientBlockID: ids.New(), Type: block.TypeParagraph, Props: mkProps(block.ParagraphProps{Text: []block.Span{{T: block.SpanText, V: "Child note content"}}, PropsSchemaVersion: 1})},
		},
	}); err != nil {
		t.Fatalf("ApplyBatch publicChild: %v", err)
	}

	// Unsupported format -> 422.
	if recBadFmt := doAuthedReq(env, http.MethodGet, base+"/api/v1/pages/"+rootPg.ID+"/export?format=pdf", ownerCookies, ownerCSRF, ""); recBadFmt.Code != http.StatusUnprocessableEntity {
		t.Fatalf("unsupported format got %d, want 422", recBadFmt.Code)
	}

	// Non-member -> 404.
	if recOut := doAuthedReq(env, http.MethodGet, base+"/api/v1/pages/"+rootPg.ID+"/export?format=md", outsiderCookies, "", ""); recOut.Code != http.StatusNotFound {
		t.Fatalf("outsider export got %d, want 404", recOut.Code)
	}

	// Single-page Markdown export.
	recMD := doAuthedReq(env, http.MethodGet, base+"/api/v1/pages/"+rootPg.ID+"/export?format=md", viewerCookies, "", "")
	if recMD.Code != http.StatusOK {
		t.Fatalf("md export got %d: %s", recMD.Code, recMD.Body.String())
	}
	if ct := recMD.Header().Get("Content-Type"); !strings.Contains(ct, "text/markdown") {
		t.Fatalf("unexpected md Content-Type: %q", ct)
	}
	mdBody := recMD.Body.String()
	for _, want := range []string{"# Release <Plan> & Notes", "## Overview", `\frac{a}{b}`, "| Alpha | 10 |"} {
		if !strings.Contains(mdBody, want) {
			t.Fatalf("md export missing %q:\n%s", want, mdBody)
		}
	}

	// Single-page HTML export (self-contained, auto-escaped, zero <script>).
	recHTML := doAuthedReq(env, http.MethodGet, base+"/api/v1/pages/"+rootPg.ID+"/export?format=html", viewerCookies, "", "")
	if recHTML.Code != http.StatusOK {
		t.Fatalf("html export got %d: %s", recHTML.Code, recHTML.Body.String())
	}
	htmlBody := recHTML.Body.String()
	if strings.Contains(strings.ToLower(htmlBody), "<script") {
		t.Fatalf("html export contains raw <script> tag:\n%s", htmlBody)
	}
	for _, want := range []string{"<!doctype html>", "Release &lt;Plan&gt; &amp; Notes", "&lt;script&gt;xss()&lt;/script&gt;", "m-expr", "<td>Alpha</td>"} {
		if !strings.Contains(htmlBody, want) {
			t.Fatalf("html export missing %q:\n%s", want, htmlBody)
		}
	}

	// Subtree ZIP export as viewer: must include Public Child + assets/*.png, and prune Secret Child + Secret Grandchild!
	recZip := doAuthedReq(env, http.MethodGet, base+"/api/v1/pages/"+rootPg.ID+"/export?format=md&include_subpages=1", viewerCookies, "", "")
	if recZip.Code != http.StatusOK {
		t.Fatalf("subtree zip export got %d: %s", recZip.Code, recZip.Body.String())
	}
	if ct := recZip.Header().Get("Content-Type"); ct != "application/zip" {
		t.Fatalf("unexpected zip Content-Type: %q", ct)
	}
	zr, err := zip.NewReader(bytes.NewReader(recZip.Body.Bytes()), int64(recZip.Body.Len()))
	if err != nil {
		t.Fatalf("zip.NewReader: %v", err)
	}
	var entryNames []string
	var rootMDInZip string
	hasPNGAsset := false
	for _, f := range zr.File {
		entryNames = append(entryNames, f.Name)
		if strings.HasPrefix(f.Name, "assets/") && strings.HasSuffix(f.Name, ".png") {
			hasPNGAsset = true
		}
		if strings.HasPrefix(f.Name, "pages/") && strings.Count(f.Name, "/") == 1 && strings.HasSuffix(f.Name, ".md") {
			rc, _ := f.Open()
			b, _ := io.ReadAll(rc)
			_ = rc.Close()
			rootMDInZip = string(b)
		}
	}
	joinedNames := strings.Join(entryNames, "\n")
	if !hasPNGAsset || !strings.Contains(joinedNames, "public-child.md") {
		t.Fatalf("expected public-child.md and assets/*.png in zip, got:\n%s", joinedNames)
	}
	if strings.Contains(joinedNames, "secret") {
		t.Fatalf("restricted subtree leaked into zip export:\n%s", joinedNames)
	}
	if !strings.Contains(rootMDInZip, "../assets/") {
		t.Fatalf("expected relative ../assets/ link in subtree markdown, got:\n%s", rootMDInZip)
	}
}

func TestPageTemplatesCRUDInstantiationAndPublicDuplicate(t *testing.T) {
	env := newTestEnv(t, false, false)
	ctx := context.Background()
	base := "https://metis.example.com"

	owner, ownerCookies, ownerCSRF := loginTestUser(t, env, "tpl-owner@acme.test", "Owner Tpl", "StrongPassTpl1!")
	memberA, memberACookies, memberACSRF := loginTestUser(t, env, "tpl-a@acme.test", "Member A", "StrongPassTpl2!")
	memberB, memberBCookies, memberBCSRF := loginTestUser(t, env, "tpl-b@acme.test", "Member B", "StrongPassTpl3!")
	guest, guestCookies, guestCSRF := loginTestUser(t, env, "tpl-guest@acme.test", "Guest User", "StrongPassTpl4!")

	ws, err := env.store.CreateWorkspaceWithKind(ctx, "tpl-ws", "Templates WS", owner.ID, "shared")
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}
	for _, m := range []struct {
		uid  string
		role string
	}{
		{memberA.ID, "member"},
		{memberB.ID, "member"},
		{guest.ID, "guest"},
	} {
		if _, err := env.store.Writer().ExecContext(ctx,
			`INSERT INTO membership (id, workspace_id, user_id, role, created_at, updated_at) VALUES (?, ?, ?, ?, datetime('now'), datetime('now'));`,
			ids.New(), ws.ID, m.uid, m.role); err != nil {
			t.Fatalf("insert membership %s: %v", m.uid, err)
		}
	}

	// Source page with nested toggle -> child paragraph.
	iconStr := "📋"
	srcPg, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: ws.ID,
		Title:       "Sprint Template Source",
		Icon:        &iconStr,
		CreatedBy:   memberA.ID,
	})
	if err != nil {
		t.Fatalf("CreatePage srcPg: %v", err)
	}
	toggleID := ids.New()
	childParaID := ids.New()
	mkProps := func(v any) json.RawMessage {
		b, _ := json.Marshal(v)
		return b
	}
	if _, err := env.server.pageSvc.ApplyBatch(ctx, page.BatchRequest{
		WorkspaceID: ws.ID,
		PageID:      srcPg.ID,
		ActorID:     memberA.ID,
		BaseVersion: int64(srcPg.Version),
		Ops: []page.Op{
			{OpID: ids.New(), Kind: "insert", ClientBlockID: toggleID, Type: block.TypeToggle, Props: mkProps(block.ToggleProps{Text: []block.Span{{T: block.SpanText, V: "Checklist"}}, Open: true, PropsSchemaVersion: 1})},
			{OpID: ids.New(), Kind: "insert", ClientBlockID: childParaID, ParentID: &toggleID, Type: block.TypeParagraph, Props: mkProps(block.ParagraphProps{Text: []block.Span{{T: block.SpanText, V: "Nested step"}}, PropsSchemaVersion: 1})},
		},
	}); err != nil {
		t.Fatalf("ApplyBatch srcPg: %v", err)
	}

	// Guest cannot create template -> 403.
	if recGuest := doAuthedJSON(env, http.MethodPost, base+"/api/v1/workspaces/"+ws.ID+"/templates", guestCookies, guestCSRF, map[string]any{
		"name": "Guest Tpl",
	}); recGuest.Code != http.StatusForbidden {
		t.Fatalf("guest template create got %d, want 403", recGuest.Code)
	}

	// Member A creates template from source_page_id.
	recCreate := doAuthedJSON(env, http.MethodPost, base+"/api/v1/workspaces/"+ws.ID+"/templates", memberACookies, memberACSRF, map[string]any{
		"name":           "Sprint Plan",
		"description":    "Standard sprint kickoff",
		"source_page_id": srcPg.ID,
	})
	if recCreate.Code != http.StatusCreated {
		t.Fatalf("template create got %d: %s", recCreate.Code, recCreate.Body.String())
	}
	var createOut struct {
		Template pageTemplateDTO `json:"template"`
	}
	if err := json.Unmarshal(recCreate.Body.Bytes(), &createOut); err != nil {
		t.Fatalf("decode template create: %v", err)
	}
	tplID := createOut.Template.ID
	if tplID == "" || createOut.Template.Icon == nil || *createOut.Template.Icon != "📋" || len(createOut.Template.Blocks) != 2 {
		t.Fatalf("unexpected created template: %+v", createOut.Template)
	}

	// List templates -> 200.
	recList := doAuthedReq(env, http.MethodGet, base+"/api/v1/workspaces/"+ws.ID+"/templates", memberBCookies, "", "")
	if recList.Code != http.StatusOK || !strings.Contains(recList.Body.String(), tplID) {
		t.Fatalf("list templates got %d: %s", recList.Code, recList.Body.String())
	}

	// Non-creator non-admin Member B cannot update or delete -> 403.
	if recPatchB := doAuthedJSON(env, http.MethodPatch, base+"/api/v1/workspaces/"+ws.ID+"/templates/"+tplID, memberBCookies, memberBCSRF, map[string]any{
		"name": "Hijacked",
	}); recPatchB.Code != http.StatusForbidden {
		t.Fatalf("non-creator template patch got %d, want 403", recPatchB.Code)
	}
	if recDelB := doAuthedReq(env, http.MethodDelete, base+"/api/v1/workspaces/"+ws.ID+"/templates/"+tplID, memberBCookies, memberBCSRF, ""); recDelB.Code != http.StatusForbidden {
		t.Fatalf("non-creator template delete got %d, want 403", recDelB.Code)
	}

	// Creator Member A updates template -> 200.
	recPatchA := doAuthedJSON(env, http.MethodPatch, base+"/api/v1/workspaces/"+ws.ID+"/templates/"+tplID, memberACookies, memberACSRF, map[string]any{
		"name": "Sprint Plan v2",
	})
	if recPatchA.Code != http.StatusOK || !strings.Contains(recPatchA.Body.String(), "Sprint Plan v2") {
		t.Fatalf("creator template patch got %d: %s", recPatchA.Code, recPatchA.Body.String())
	}

	// Instantiate template via POST /api/v1/pages with template_id.
	recPage := doAuthedJSON(env, http.MethodPost, base+"/api/v1/pages", memberBCookies, memberBCSRF, map[string]any{
		"workspace_id": ws.ID,
		"template_id":  tplID,
	})
	if recPage.Code != http.StatusCreated {
		t.Fatalf("create page from template got %d: %s", recPage.Code, recPage.Body.String())
	}
	var pageOut struct {
		Page struct {
			ID    string `json:"id"`
			Title string `json:"title"`
		} `json:"page"`
	}
	if err := json.Unmarshal(recPage.Body.Bytes(), &pageOut); err != nil {
		t.Fatalf("decode pageOut: %v", err)
	}
	if pageOut.Page.Title != "Sprint Plan v2" {
		t.Fatalf("expected instantiated title 'Sprint Plan v2', got %q", pageOut.Page.Title)
	}
	instBlocks, err := env.store.ListLiveBlocksByPage(ctx, pageOut.Page.ID)
	if err != nil || len(instBlocks) != 2 {
		t.Fatalf("expected 2 instantiated blocks with remapped IDs, got %d err=%v", len(instBlocks), err)
	}
	if instBlocks[0].ID == toggleID || instBlocks[1].ID == childParaID || instBlocks[1].ParentBlockID == nil || *instBlocks[1].ParentBlockID != instBlocks[0].ID {
		t.Fatalf("expected remapped nested block hierarchy, got %+v", instBlocks)
	}

	// Unknown template_id -> 404.
	if recMiss := doAuthedJSON(env, http.MethodPost, base+"/api/v1/pages", memberBCookies, memberBCSRF, map[string]any{
		"workspace_id": ws.ID,
		"template_id":  ids.New(),
	}); recMiss.Code != http.StatusNotFound {
		t.Fatalf("unknown template_id got %d, want 404", recMiss.Code)
	}

	// Public duplicate flow: disabled vs enabled.
	if _, err := env.store.CreateShareLink(ctx, store.CreateShareLinkInput{
		WorkspaceID:    ws.ID,
		PageID:         &srcPg.ID,
		Kind:           "publish",
		Slug:           "no-dup-pub",
		Role:           "view",
		AllowDuplicate: false,
		CreatedBy:      owner.ID,
		Now:            time.Now().UTC(),
	}); err != nil {
		t.Fatalf("CreateShareLink no-dup: %v", err)
	}
	if recNoDup := doAuthedJSON(env, http.MethodPost, base+"/api/v1/pub/duplicate", memberBCookies, memberBCSRF, map[string]any{
		"ws":   ws.Slug,
		"slug": "no-dup-pub",
	}); recNoDup.Code != http.StatusForbidden {
		t.Fatalf("public duplicate when AllowDuplicate=false got %d, want 403", recNoDup.Code)
	}

	pubPg, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: ws.ID,
		Title:       "Public Starter",
		CreatedBy:   owner.ID,
	})
	if err != nil {
		t.Fatalf("CreatePage pubPg: %v", err)
	}
	if _, err := env.server.pageSvc.ApplyBatch(ctx, page.BatchRequest{
		WorkspaceID: ws.ID,
		PageID:      pubPg.ID,
		ActorID:     owner.ID,
		BaseVersion: int64(pubPg.Version),
		Ops: []page.Op{
			{OpID: ids.New(), Kind: "insert", ClientBlockID: ids.New(), Type: block.TypeParagraph, Props: mkProps(block.ParagraphProps{Text: []block.Span{{T: block.SpanText, V: "Public starter body"}}, PropsSchemaVersion: 1})},
		},
	}); err != nil {
		t.Fatalf("ApplyBatch pubPg: %v", err)
	}
	if _, err := env.store.CreateShareLink(ctx, store.CreateShareLinkInput{
		WorkspaceID:    ws.ID,
		PageID:         &pubPg.ID,
		Kind:           "publish",
		Slug:           "starter-pub",
		Role:           "view",
		AllowDuplicate: true,
		CreatedBy:      owner.ID,
		Now:            time.Now().UTC(),
	}); err != nil {
		t.Fatalf("CreateShareLink starter-pub: %v", err)
	}

	// Provision memberB's private workspace + test default target_workspace_id -> private workspace.
	privWS, err := env.store.CreateWorkspaceWithKind(ctx, "priv-memberb", "Personal", memberB.ID, "private")
	if err != nil {
		t.Fatalf("CreateWorkspaceWithKind: %v", err)
	}

	// Guest cannot duplicate -> 403.
	if recGuestDup := doAuthedJSON(env, http.MethodPost, base+"/api/v1/pub/duplicate", guestCookies, guestCSRF, map[string]any{
		"ws":                  ws.Slug,
		"slug":                "starter-pub",
		"target_workspace_id": ws.ID,
	}); recGuestDup.Code != http.StatusForbidden {
		t.Fatalf("guest public duplicate got %d, want 403", recGuestDup.Code)
	}

	recDup := doAuthedJSON(env, http.MethodPost, base+"/api/v1/pub/duplicate", memberBCookies, memberBCSRF, map[string]any{
		"ws":   ws.Slug,
		"slug": "starter-pub",
	})
	if recDup.Code != http.StatusCreated {
		t.Fatalf("public duplicate got %d: %s", recDup.Code, recDup.Body.String())
	}
	var dupOut struct {
		WorkspaceSlug string `json:"workspace_slug"`
		RedirectURL   string `json:"redirect_url"`
		Page          struct {
			ID    string `json:"id"`
			Title string `json:"title"`
		} `json:"page"`
	}
	if err := json.Unmarshal(recDup.Body.Bytes(), &dupOut); err != nil {
		t.Fatalf("decode pub duplicate: %v", err)
	}
	if dupOut.WorkspaceSlug != privWS.Slug || dupOut.Page.Title != "Public Starter" || !strings.HasPrefix(dupOut.RedirectURL, "/w/"+privWS.Slug+"/p/") {
		t.Fatalf("unexpected public duplicate response: %+v", dupOut)
	}
	clonedBlocks, err := env.store.ListLiveBlocksByPage(ctx, dupOut.Page.ID)
	if err != nil || len(clonedBlocks) != 1 || clonedBlocks[0].PlainText != "Public starter body" {
		t.Fatalf("expected cloned block in private workspace, got %+v err=%v", clonedBlocks, err)
	}

	// Workspace owner (admin) can delete Member A's template -> 204.
	if recDelOwner := doAuthedReq(env, http.MethodDelete, base+"/api/v1/workspaces/"+ws.ID+"/templates/"+tplID, ownerCookies, ownerCSRF, ""); recDelOwner.Code != http.StatusNoContent {
		t.Fatalf("owner template delete got %d, want 204: %s", recDelOwner.Code, recDelOwner.Body.String())
	}
}

func TestImportOrderingDetailsDepthRateLimitAndHTMLExportFidelity(t *testing.T) {
	env := newTestEnv(t, false, false)
	ctx := context.Background()
	base := "https://metis.example.com"

	owner, ownerCookies, ownerCSRF := loginTestUser(t, env, "impexp-owner@acme.test", "ImpExp Owner", "StrongPassImpExp1!")
	ws, err := env.store.CreateWorkspace(ctx, "impexp-ws", "Import Export WS", owner.ID)
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}

	deepDetails := strings.Repeat("<details><summary>Level</summary>\n", 7) +
		"Deepest body text\n" +
		strings.Repeat("</details>\n", 7)

	mdContent := "---\ntitle: Release Notes\n---\n\n" +
		"# release notes\n\n" +
		"First paragraph.\n\n" +
		"Second paragraph.\n\n" +
		"Third paragraph.\n\n" +
		"<details>\n<summary>Outer toggle</summary>\n\nOuter body text.\n\n" +
		"<details>\n<summary>Inner toggle</summary>\n\nInner body text.\n\n</details>\n</details>\n\n" +
		deepDetails

	mdZip := makeZipBytes(t, map[string][]byte{
		"Notes.md": []byte(mdContent),
	})

	// B33: ?dry_run=1 must use PolicySearch (Burst 20), NOT PolicyUploads (Burst 5).
	// Run 7 consecutive dry-runs: all 7 must succeed (would fail at #6 if using PolicyUploads)
	// AND must not consume PolicyUploads tokens.
	var dryResp struct {
		OK       bool                  `json:"ok"`
		Warnings []store.ImportWarning `json:"warnings"`
	}
	for i := 0; i < 7; i++ {
		recDry := doMultipartUpload(env, base+"/api/v1/workspaces/"+ws.ID+"/import/markdown?dry_run=1", ownerCookies, ownerCSRF, "file", "notes.zip", "application/zip", mdZip, nil)
		if recDry.Code != http.StatusOK {
			t.Fatalf("dry_run #%d got %d, want 200 (PolicySearch): %s", i+1, recDry.Code, recDry.Body.String())
		}
		if i == 0 {
			if err := json.Unmarshal(recDry.Body.Bytes(), &dryResp); err != nil {
				t.Fatalf("decode dry_run response: %v", err)
			}
		}
	}
	foundDepthWarn := false
	for _, w := range dryResp.Warnings {
		if w.Code == "toggle_depth_exceeded" || strings.Contains(w.Message, "toggle_depth_exceeded") {
			foundDepthWarn = true
			break
		}
	}
	if !foundDepthWarn {
		t.Fatalf("expected toggle_depth_exceeded dry-run warning, got %v", dryResp.Warnings)
	}

	// B1 + B27: Real import preserves top-to-bottom order, strips frontmatter-matching H1,
	// and converts <details> into TypeToggle blocks with nested children.
	recImp := doMultipartUpload(env, base+"/api/v1/workspaces/"+ws.ID+"/import/markdown", ownerCookies, ownerCSRF, "file", "notes.zip", "application/zip", mdZip, nil)
	if recImp.Code != http.StatusOK {
		t.Fatalf("actual markdown import got %d, want 200: %s", recImp.Code, recImp.Body.String())
	}
	var impOut struct {
		FirstPageID string `json:"first_page_id"`
	}
	if err := json.Unmarshal(recImp.Body.Bytes(), &impOut); err != nil || impOut.FirstPageID == "" {
		t.Fatalf("unexpected import output: %s err=%v", recImp.Body.String(), err)
	}
	blocks, err := env.store.ListLiveBlocksByPage(ctx, impOut.FirstPageID)
	if err != nil {
		t.Fatalf("ListLiveBlocksByPage: %v", err)
	}
	var topTexts []string
	var toggleParentIDs = map[string]bool{}
	var sawNestedToggleChild bool
	for _, b := range blocks {
		if b.ParentBlockID == nil {
			topTexts = append(topTexts, b.PlainText)
		}
		if b.Type == block.TypeToggle {
			toggleParentIDs[b.ID] = true
		}
	}
	for _, b := range blocks {
		if b.ParentBlockID != nil && toggleParentIDs[*b.ParentBlockID] && strings.Contains(b.PlainText, "Inner") {
			sawNestedToggleChild = true
		}
	}
	if len(topTexts) < 4 {
		t.Fatalf("expected at least 4 top-level blocks, got %v", topTexts)
	}
	if topTexts[0] != "First paragraph." || topTexts[1] != "Second paragraph." || topTexts[2] != "Third paragraph." {
		t.Fatalf("expected frontmatter-matching H1 stripped & top-to-bottom order [First, Second, Third], got %v", topTexts)
	}
	if !sawNestedToggleChild {
		t.Fatalf("expected nested toggle child under TypeToggle block, got %+v", blocks)
	}

	// B7 + Section 5 #3: Single-page standalone HTML export with inline PNG, >2MiB oversized attachment,
	// diagram preview, pdf plugin card, and span color classes.
	expPage, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: ws.ID,
		Title:       "Rich Export Fidelity",
		CreatedBy:   owner.ID,
	})
	if err != nil {
		t.Fatalf("CreatePage expPage: %v", err)
	}

	ingestTestFile := func(name, mime string, data []byte) string {
		t.Helper()
		stored, err := env.server.blobSvc.Store().Ingest(bytes.NewReader(data), mime, 0)
		if err != nil {
			t.Fatalf("Ingest %s: %v", name, err)
		}
		fid := ids.New()
		if _, err := env.store.CreateFileRecord(ctx, store.FileRecord{
			ID:          fid,
			WorkspaceID: ws.ID,
			PageID:      &expPage.ID,
			UploaderID:  owner.ID,
			Name:        name,
			MIME:        stored.MIME,
			SizeBytes:   stored.SizeBytes,
			SHA256:      stored.SHA256,
			StorageKey:  stored.StorageKey,
			Width:       stored.Width,
			Height:      stored.Height,
			Status:      "ready",
			CreatedAt:   time.Now().UTC(),
		}); err != nil {
			t.Fatalf("CreateFileRecord %s: %v", name, err)
		}
		return fid
	}

	smallPNG := makeTestPNGBytes(t)
	smallFileID := ingestTestFile("small.png", "image/png", smallPNG)

	// Build a genuine >2 MiB PNG after sanitizeImage re-encoding using deterministic pseudo-random RGBA pixels.
	bigImg := image.NewNRGBA(image.Rect(0, 0, 1200, 1200))
	var prng uint32 = 0x12345678
	for i := 0; i < len(bigImg.Pix); i += 4 {
		prng = prng*1664525 + 1013904223
		bigImg.Pix[i] = byte(prng)
		bigImg.Pix[i+1] = byte(prng >> 8)
		bigImg.Pix[i+2] = byte(prng >> 16)
		bigImg.Pix[i+3] = 255
	}
	var bigBuf bytes.Buffer
	if err := png.Encode(&bigBuf, bigImg); err != nil {
		t.Fatalf("encode big PNG: %v", err)
	}
	if bigBuf.Len() <= 2<<20 {
		t.Fatalf("big PNG unexpectedly small: %d", bigBuf.Len())
	}
	bigFileID := ingestTestFile("oversized.png", "image/png", bigBuf.Bytes())
	bigRecCheck, err := env.store.GetFileByID(ctx, ws.ID, bigFileID)
	if err != nil {
		t.Fatalf("GetFileByID bigFileID: %v", err)
	}
	if bigRecCheck.SizeBytes <= 2<<20 {
		t.Fatalf("ingested big PNG SizeBytes unexpectedly small: %d", bigRecCheck.SizeBytes)
	}

	pdfFileID := ingestTestFile("manual.pdf", "application/pdf", []byte("%PDF-1.4\n%test\n"))

	falseVal := false
	mkProps := func(v any) json.RawMessage {
		b, _ := json.Marshal(v)
		return b
	}
	if _, err := env.server.pageSvc.ApplyBatch(ctx, page.BatchRequest{
		WorkspaceID: ws.ID,
		PageID:      expPage.ID,
		ActorID:     owner.ID,
		BaseVersion: int64(expPage.Version),
		Ops: []page.Op{
			{
				OpID: ids.New(), Kind: "insert", ClientBlockID: ids.New(), Prepend: &falseVal,
				Type:  block.TypeParagraph,
				Props: mkProps(block.ParagraphProps{Text: []block.Span{{T: block.SpanText, V: "Alert text", Color: "red", BG: "yellow"}}, PropsSchemaVersion: 1}),
			},
			{
				OpID: ids.New(), Kind: "insert", ClientBlockID: ids.New(), Prepend: &falseVal,
				Type:  block.TypeImage,
				Props: mkProps(block.ImageProps{FileID: smallFileID, Caption: "Small diagram", PropsSchemaVersion: 1}),
			},
			{
				OpID: ids.New(), Kind: "insert", ClientBlockID: ids.New(), Prepend: &falseVal,
				Type:  block.TypeImage,
				Props: mkProps(block.ImageProps{FileID: bigFileID, Caption: "Huge bitmap", PropsSchemaVersion: 1}),
			},
			{
				OpID: ids.New(), Kind: "insert", ClientBlockID: ids.New(), Prepend: &falseVal,
				Type:  "diagram",
				Props: mkProps(map[string]any{"kind": "mermaid", "source": "graph LR; A-->B;", "file_id": smallFileID, "caption": "Flow diagram"}),
			},
			{
				OpID: ids.New(), Kind: "insert", ClientBlockID: ids.New(), Prepend: &falseVal,
				Type:  "pdf",
				Props: mkProps(map[string]any{"file_id": pdfFileID, "name": "manual.pdf"}),
			},
		},
	}); err != nil {
		t.Fatalf("ApplyBatch expPage: %v", err)
	}

	recHTML := doAuthedReq(env, http.MethodGet, base+"/api/v1/pages/"+expPage.ID+"/export?format=html", ownerCookies, "", "")
	if recHTML.Code != http.StatusOK {
		t.Fatalf("html export got %d, want 200: %s", recHTML.Code, recHTML.Body.String())
	}
	if warnHdr := recHTML.Header().Get("X-Metis-Export-Warning"); warnHdr == "" {
		t.Fatalf("expected X-Metis-Export-Warning header for oversized/non-inline attachments")
	}
	htmlBody := recHTML.Body.String()
	for _, want := range []string{
		`data:image/png;base64,`,
		`class="export-attachment"`,
		`oversized.png`,
		`manual.pdf`,
		`txt-red`,
		`bg-yellow`,
		`<figure class="export-figure">`,
		`Flow diagram`,
	} {
		if !strings.Contains(htmlBody, want) {
			t.Errorf("exported HTML missing %q", want)
		}
	}
}
