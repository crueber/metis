package server

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"git.packden.us/crueber/metis/internal/audit"
	"git.packden.us/crueber/metis/internal/auth"
	"git.packden.us/crueber/metis/internal/blob"
	"git.packden.us/crueber/metis/internal/config"
	"git.packden.us/crueber/metis/internal/ids"
	"git.packden.us/crueber/metis/internal/jobs"
	"git.packden.us/crueber/metis/internal/mailer"
	"git.packden.us/crueber/metis/internal/metrics"
	"git.packden.us/crueber/metis/internal/store"
	"git.packden.us/crueber/metis/internal/view"
)

func runUnit5BHTTPFullModelSuite(t *testing.T, env *testEnv) {
	t.Helper()
	ctx := context.Background()
	base := "https://metis.example.com"

	alice, aliceCookies, aliceCSRF := loginTestUser(t, env, "u5b-http-alice-"+ids.New()[:6]+"@example.com", "Alice", "StrongPass!1234")
	bob, bobCookies, bobCSRF := loginTestUser(t, env, "u5b-http-bob-"+ids.New()[:6]+"@example.com", "Bob", "StrongPass!1234")
	carol, carolCookies, _ := loginTestUser(t, env, "u5b-http-carol-"+ids.New()[:6]+"@example.com", "Carol", "StrongPass!1234")

	srcWS, err := env.store.CreateWorkspaceWithKind(ctx, "u5b-http-src-"+ids.New()[:6], "Source HTTP WS", alice.ID, "shared")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.store.UpsertWorkspaceMembership(ctx, srcWS.ID, bob.ID, "member", alice.ID, env.now); err != nil {
		t.Fatal(err)
	}
	if _, err := env.store.UpsertWorkspaceMembership(ctx, srcWS.ID, carol.ID, "member", alice.ID, env.now); err != nil {
		t.Fatal(err)
	}

	// Destination shared workspace has Bob (owner) and Carol (member), NOT Alice.
	dstWS, err := env.store.CreateWorkspaceWithKind(ctx, "u5b-http-dst-"+ids.New()[:6], "Dest HTTP WS", bob.ID, "shared")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.store.UpsertWorkspaceMembership(ctx, dstWS.ID, carol.ID, "member", bob.ID, env.now); err != nil {
		t.Fatal(err)
	}

	aliceMem, err := env.store.GetWorkspaceMembership(ctx, srcWS.ID, alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	bobMem, err := env.store.GetWorkspaceMembership(ctx, srcWS.ID, bob.ID)
	if err != nil {
		t.Fatal(err)
	}

	// 1. Private page owned by Alice (unmapped in dstWS) & private page owned by Bob (mapped in dstWS).
	alicePriv, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID:   srcWS.ID,
		OwnerMemberID: &aliceMem.ID,
		Title:         "Alice Private Vault",
		CreatedBy:     alice.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if alicePriv.OwnerMemberID == nil {
		t.Fatalf("expected Alice private owner set")
	}
	bobPriv, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID:   srcWS.ID,
		OwnerMemberID: &bobMem.ID,
		Title:         "Bob Private Plan",
		CreatedBy:     bob.ID,
	})
	if err != nil {
		t.Fatal(err)
	}

	// 2. Restricted page with ACLs for Alice (non-member in dstWS) and Carol (member in dstWS).
	restrPg, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: srcWS.ID,
		Title:       "Restricted Roadmap",
		Restricted:  true,
		CreatedBy:   alice.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.store.UpsertPageACL(ctx, srcWS.ID, restrPg.ID, alice.ID, "full", alice.ID, env.now); err != nil {
		t.Fatal(err)
	}
	if _, err := env.store.UpsertPageACL(ctx, srcWS.ID, restrPg.ID, carol.ID, "edit", alice.ID, env.now); err != nil {
		t.Fatal(err)
	}

	// 3. Archived page.
	archPg, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: srcWS.ID,
		Title:       "Archived Q1 Spec",
		CreatedBy:   bob.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.store.SetPageArchived(ctx, srcWS.ID, archPg.ID, true, bob.ID, env.now); err != nil {
		t.Fatal(err)
	}

	// 4. Collection + custom view + row + row_values + embedded database block on bobPriv.
	coll, _, err := env.server.dbViewSvc.CreateCollection(ctx, store.CreateCollectionInput{
		WorkspaceID: srcWS.ID,
		Name:        "Engineering Bugs",
		RowIDPrefix: "BUG",
		CreatedBy:   bob.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	props, err := env.store.ListProperties(ctx, srcWS.ID, coll.ID)
	if err != nil {
		t.Fatal(err)
	}
	var statusPropID string
	for _, pr := range props {
		if pr.Type == "status" {
			statusPropID = pr.ID
			break
		}
	}
	boardView, err := env.store.CreateView(ctx, srcWS.ID, coll.ID, "Kanban", "board", bob.ID)
	if err != nil {
		t.Fatal(err)
	}
	if statusPropID != "" {
		if _, err := env.store.UpdateViewConfig(ctx, srcWS.ID, boardView.ID, store.UpdateViewConfigInput{
			GroupByPropertyID: &statusPropID,
		}, env.now); err != nil {
			t.Fatal(err)
		}
	}
	row1, err := env.store.CreateCollectionRow(ctx, srcWS.ID, coll.ID, "Fix Link Rewriting", bob.ID, map[string]string{
		statusPropID: `"doing"`,
	}, env.now)
	if err != nil {
		t.Fatal(err)
	}

	// 5. Upload PNG file attached to bobPriv.
	pngRaw := makeValidPNGBytes(t)
	upRec := doMultipartUpload(env, base+"/api/v1/files", bobCookies, bobCSRF, "file", "arch.png", "image/png", pngRaw, map[string]string{"page_id": bobPriv.ID})
	if upRec.Code != http.StatusCreated {
		t.Fatalf("upload PNG: %d %s", upRec.Code, upRec.Body.String())
	}
	var upResp struct {
		File struct {
			ID string `json:"id"`
		} `json:"file"`
	}
	_ = json.Unmarshal(upRec.Body.Bytes(), &upResp)

	// 6. Add blocks on bobPriv: span link to restrPg, plugin link with /r/conn1/w/.../p/..., image block, and embedded database block.
	blkParaID := ids.New()
	opBody, _ := json.Marshal(map[string]any{
		"base_version": bobPriv.Version,
		"atomic":       true,
		"client_id":    "u5b-c1",
		"ops": []map[string]any{
			{
				"op_id":    ids.New(),
				"kind":     "insert_block",
				"block_id": blkParaID,
				"type":     "paragraph",
				"props": map[string]any{
					"text": []map[string]any{
						{"t": "text", "v": "See "},
						{"t": "link", "href": "/w/" + srcWS.Slug + "/p/" + restrPg.ID, "v": "Restricted Roadmap"},
					},
				},
			},
			{
				"op_id":    ids.New(),
				"kind":     "insert_block",
				"block_id": ids.New(),
				"type":     "whiteboard_plugin",
				"props": map[string]any{
					"href": "/r/conn-1/w/" + srcWS.Slug + "/p/" + restrPg.ID,
				},
			},
			{
				"op_id":    ids.New(),
				"kind":     "insert_block",
				"block_id": ids.New(),
				"type":     "image",
				"props":    map[string]any{"file_id": upResp.File.ID, "caption": "Diagram"},
			},
			{
				"op_id":    ids.New(),
				"kind":     "insert_block",
				"block_id": ids.New(),
				"type":     "database",
				"props":    map[string]any{"collection_id": coll.ID, "view_id": boardView.ID},
			},
		},
	})
	if rec := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/pages/"+bobPriv.ID+"/ops", bobCookies, bobCSRF, map[string]string{"Idempotency-Key": ids.New()}, opBody); rec.Code != http.StatusOK {
		t.Fatalf("insert blocks: %d %s", rec.Code, rec.Body.String())
	}

	// 7. Add thread + comment on bobPriv.
	if _, err := env.store.CreateThread(ctx, srcWS.ID, bobPriv.ID, &blkParaID, `{}`, `[{"t":"text","v":"Great diagram"}]`, "Great diagram", bob.ID, nil, env.now); err != nil {
		t.Fatal(err)
	}
	_ = aliceCookies
	_ = aliceCSRF

	// 8. Export srcWS ZIP and import into dstWS as Bob (owner of dstWS).
	recExp := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/workspaces/"+srcWS.ID+"/export", aliceCookies, aliceCSRF, nil, nil)
	if recExp.Code != http.StatusCreated {
		t.Fatalf("export srcWS: %d %s", recExp.Code, recExp.Body.String())
	}
	var expResp struct {
		DownloadURL string `json:"download_url"`
	}
	_ = json.Unmarshal(recExp.Body.Bytes(), &expResp)
	dlCookies := append(append([]*http.Cookie{}, aliceCookies...), recExp.Result().Cookies()...)
	recDL := doAuthedForm(env, http.MethodGet, base+expResp.DownloadURL, dlCookies, nil)
	if recDL.Code != http.StatusOK {
		t.Fatalf("download export zip: %d", recDL.Code)
	}
	zipBytes := recDL.Body.Bytes()

	srcSnap, err := env.store.ExportWorkspaceSnapshot(ctx, srcWS.ID)
	if err != nil {
		t.Fatal(err)
	}
	wantNonRow := 0
	for _, p := range srcSnap.Pages {
		if p.Kind != "row" {
			wantNonRow++
		}
	}

	recImp := doMultipartUpload(env, base+"/api/v1/workspaces/"+dstWS.ID+"/import", bobCookies, bobCSRF, "file", "export.zip", "application/zip", zipBytes, nil)
	if recImp.Code != http.StatusOK {
		t.Fatalf("import into dstWS: %d %s", recImp.Code, recImp.Body.String())
	}
	var impResp struct {
		ImportedPages       int                   `json:"imported_pages"`
		ImportedRows        int                   `json:"imported_rows"`
		ImportedCollections int                   `json:"imported_collections"`
		ImportedBlocks      int                   `json:"imported_blocks"`
		ImportedFiles       int                   `json:"imported_files"`
		ImportedThreads     int                   `json:"imported_threads"`
		ImportedComments    int                   `json:"imported_comments"`
		ImportedACLs        int                   `json:"imported_acls"`
		Warnings            []store.ImportWarning `json:"warnings"`
	}
	if err := json.Unmarshal(recImp.Body.Bytes(), &impResp); err != nil {
		t.Fatal(err)
	}
	if impResp.ImportedPages != wantNonRow || impResp.ImportedRows != 1 || impResp.ImportedCollections != len(srcSnap.Collections) ||
		impResp.ImportedBlocks != len(srcSnap.Blocks) || impResp.ImportedFiles != 1 ||
		impResp.ImportedThreads != 1 || impResp.ImportedComments != 1 || impResp.ImportedACLs != 1 {
		t.Fatalf("unexpected import counts: %+v (want pages=%d colls=%d blocks=%d)", impResp, wantNonRow, len(srcSnap.Collections), len(srcSnap.Blocks))
	}
	var sawOwnerWarn, sawACLWarn bool
	for _, w := range impResp.Warnings {
		if w.Code == "private_owner_unmapped" && w.UserID == alice.ID {
			sawOwnerWarn = true
		}
		if w.Code == "page_acl_user_unmapped" && w.UserID == alice.ID {
			sawACLWarn = true
		}
	}
	if !sawOwnerWarn || !sawACLWarn {
		t.Fatalf("expected structured warnings for unmapped owner & ACL grant, got %+v", impResp.Warnings)
	}

	// Verify imported pages in dstWS.
	dstSnap, err := env.store.ExportWorkspaceSnapshot(ctx, dstWS.ID)
	if err != nil {
		t.Fatal(err)
	}
	var impAlicePriv, impBobPriv, impRestr, impArch, impRow store.ExportPage
	for _, p := range dstSnap.Pages {
		switch p.Title {
		case "Alice Private Vault":
			impAlicePriv = p
		case "Bob Private Plan":
			impBobPriv = p
		case "Restricted Roadmap":
			impRestr = p
		case "Archived Q1 Spec":
			impArch = p
		case row1.Page.Title:
			impRow = p
		}
	}
	if impAlicePriv.ID == "" || impBobPriv.ID == "" || impRestr.ID == "" || impArch.ID == "" || impRow.ID == "" {
		t.Fatalf("missing imported pages in dstWS: alice=%s bob=%s restr=%s arch=%s row=%s",
			impAlicePriv.ID, impBobPriv.ID, impRestr.ID, impArch.ID, impRow.ID)
	}
	if !impAlicePriv.Restricted || impAlicePriv.OwnerMemberID != nil || impAlicePriv.GeneralRole != nil {
		t.Fatalf("Alice's unmapped private page MUST stay restricted=true with nil owner & general_role, got %+v", impAlicePriv)
	}
	// Carol (regular member) must get 403 on Alice's locked-down private page, and 200 on Restricted Roadmap (she kept her edit ACL).
	if rec := doAuthedForm(env, http.MethodGet, base+"/w/"+dstWS.Slug+"/p/"+impAlicePriv.ID, carolCookies, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for Carol on unmapped private page, got %d", rec.Code)
	}
	if rec := doAuthedForm(env, http.MethodGet, base+"/w/"+dstWS.Slug+"/p/"+impRestr.ID, carolCookies, nil); rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for Carol on remapped ACL page, got %d", rec.Code)
	}
	if impArch.ArchivedAt == nil {
		t.Fatalf("expected archived_at preserved on %s", impArch.ID)
	}
	sidebarPages, err := env.store.ListSidebarPages(ctx, dstWS.ID, bob.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, sp := range sidebarPages {
		if sp.ID == impArch.ID {
			t.Fatalf("archived imported page %s must not appear in sidebar", impArch.ID)
		}
	}

	// Verify blocks on impBobPriv: rewritten /w/{dst}/p/{impRestr.ID}, /r/conn-1/w/{dst}/p/{impRestr.ID}, remapped file_id, remapped collection_id & view_id.
	impBlocks, err := env.store.ListLiveBlocksByPage(ctx, impBobPriv.ID)
	if err != nil || len(impBlocks) != 4 {
		t.Fatalf("imported blocks = %d err=%v", len(impBlocks), err)
	}
	byType := make(map[string]store.Block, len(impBlocks))
	for _, b := range impBlocks {
		byType[b.Type] = b
	}
	wantHref := "/w/" + dstWS.Slug + "/p/" + impRestr.ID
	wantFedHref := "/r/conn-1/w/" + dstWS.Slug + "/p/" + impRestr.ID
	if !strings.Contains(byType["paragraph"].Props, wantHref) {
		t.Fatalf("expected rewritten span link %q in %s", wantHref, byType["paragraph"].Props)
	}
	if !strings.Contains(byType["whiteboard_plugin"].Props, wantFedHref) {
		t.Fatalf("expected rewritten federated link %q in %s", wantFedHref, byType["whiteboard_plugin"].Props)
	}
	var imgProps struct {
		FileID string `json:"file_id"`
	}
	if err := json.Unmarshal([]byte(byType["image"].Props), &imgProps); err != nil || imgProps.FileID == "" || imgProps.FileID == upResp.File.ID {
		t.Fatalf("expected remapped file_id in image block, got %s", byType["image"].Props)
	}
	if recF := doAuthedForm(env, http.MethodGet, base+"/f/"+imgProps.FileID, bobCookies, nil); recF.Code != http.StatusOK || !bytes.Equal(recF.Body.Bytes(), pngRaw) {
		t.Fatalf("expected imported file fetch 200 with PNG bytes, got code=%d len=%d", recF.Code, recF.Body.Len())
	}
	var dbProps struct {
		CollectionID string `json:"collection_id"`
		ViewID       string `json:"view_id"`
	}
	if err := json.Unmarshal([]byte(byType["database"].Props), &dbProps); err != nil || dbProps.CollectionID == "" || dbProps.CollectionID == coll.ID || dbProps.ViewID == "" || dbProps.ViewID == boardView.ID {
		t.Fatalf("expected remapped collection_id & view_id in database block, got %s", byType["database"].Props)
	}
	recRows := doAuthedForm(env, http.MethodGet, base+"/api/v1/collections/"+dbProps.CollectionID+"/rows", bobCookies, nil)
	if recRows.Code != http.StatusOK || !strings.Contains(recRows.Body.String(), "Fix Link Rewriting") || !strings.Contains(recRows.Body.String(), "doing") {
		t.Fatalf("expected imported collection row & value, got code=%d body=%s", recRows.Code, recRows.Body.String())
	}
	// Verify backlinks route returns impBobPriv for impRestr.
	recBL := doAuthedForm(env, http.MethodGet, base+"/w/"+dstWS.Slug+"/p/"+impRestr.ID+"/backlinks", bobCookies, nil)
	if recBL.Code != http.StatusOK || !strings.Contains(recBL.Body.String(), impBobPriv.ID) {
		t.Fatalf("expected backlink from %s on %s, got code=%d body=%s", impBobPriv.ID, impRestr.ID, recBL.Code, recBL.Body.String())
	}

	// Verify threads & comments route on impBobPriv.
	recCmt := doAuthedForm(env, http.MethodGet, base+"/w/"+dstWS.Slug+"/p/"+impBobPriv.ID+"/comments", bobCookies, nil)
	if recCmt.Code != http.StatusOK || !strings.Contains(recCmt.Body.String(), "Great diagram") {
		t.Fatalf("expected imported thread/comment, got code=%d body=%s", recCmt.Code, recCmt.Body.String())
	}

	// Verify zero file records with page_id IS NULL in dstWS.
	var nullFileCount int
	if err := env.store.Writer().QueryRowContext(ctx, `SELECT COUNT(*) FROM file WHERE workspace_id = ? AND page_id IS NULL;`, dstWS.ID).Scan(&nullFileCount); err != nil {
		t.Fatal(err)
	}
	if nullFileCount != 0 {
		t.Fatalf("expected 0 orphan files with page_id IS NULL, got %d", nullFileCount)
	}
}

func TestUnit5BHTTPFullModelExportImportRoundtrip(t *testing.T) {
	env := newTestEnv(t, false, false)
	runUnit5BHTTPFullModelSuite(t, env)
}

func TestUnit5BHTTPImportAtomicityAndOrphanMedia(t *testing.T) {
	env := newTestEnv(t, false, false)
	ctx := context.Background()
	base := "https://metis.example.com"

	owner, ownerCookies, ownerCSRF := loginTestUser(t, env, "u5b-atom-owner@example.com", "Atom Owner", "StrongPass!1234")
	ws, err := env.store.CreateWorkspaceWithKind(ctx, "u5b-atom-ws", "Atom WS", owner.ID, "shared")
	if err != nil {
		t.Fatal(err)
	}
	mem, err := env.store.GetWorkspaceMembership(ctx, ws.ID, owner.ID)
	if err != nil {
		t.Fatal(err)
	}

	pngRaw := makeValidPNGBytes(t)
	sum := sha256.Sum256(pngRaw)
	pngSHA := hex.EncodeToString(sum[:])

	// Build a ZIP containing 1 valid page + 1 valid file + 1 file with page_id=nil + 1 file referencing missing page.
	validPageID := ids.New()
	missingPageID := ids.New()
	orphanRaw := []byte("orphan-text-payload")
	orphanSum := sha256.Sum256(orphanRaw)
	orphanSHA := hex.EncodeToString(orphanSum[:])

	exp := store.WorkspaceExport{
		ExportedAt: env.now,
		Workspace:  store.ExportWorkspace{ID: ids.New(), Slug: "legacy-ws", Name: "Legacy WS"},
		Pages: []store.ExportPage{
			{ID: validPageID, Kind: "", Title: "Valid Imported Page", Slug: "valid-imported-page", OrderKey: "V", CreatedBy: owner.ID, CreatedAt: env.now, UpdatedAt: env.now},
		},
		Blocks: []store.ExportBlock{
			{ID: ids.New(), PageID: validPageID, Depth: 0, OrderKey: "V", Type: "paragraph", Props: `{"text":[{"t":"text","v":"Atomic test"}]}`, CreatedBy: owner.ID, CreatedAt: env.now, UpdatedAt: env.now},
		},
		Files: []store.ExportFileRef{
			{ID: ids.New(), PageID: &validPageID, UploaderID: owner.ID, Name: "valid.png", MIME: "image/png", SizeBytes: int64(len(pngRaw)), SHA256: pngSHA, CreatedAt: env.now},
			{ID: ids.New(), PageID: nil, UploaderID: owner.ID, Name: "nil-page.txt", MIME: "text/plain", SizeBytes: int64(len(orphanRaw)), SHA256: orphanSHA, CreatedAt: env.now},
			{ID: ids.New(), PageID: &missingPageID, UploaderID: owner.ID, Name: "missing-page.txt", MIME: "text/plain", SizeBytes: int64(len(orphanRaw)), SHA256: orphanSHA, CreatedAt: env.now},
		},
	}

	var zipBuf bytes.Buffer
	zw := zip.NewWriter(&zipBuf)
	jw, _ := zw.Create("workspace.json")
	_ = json.NewEncoder(jw).Encode(exp)
	bw1, _ := zw.Create("blobs/" + pngSHA)
	_, _ = bw1.Write(pngRaw)
	bw2, _ := zw.Create("blobs/" + orphanSHA)
	_, _ = bw2.Write(orphanRaw)
	_ = zw.Close()

	// 1. Mid-import failure via BeforeCommit hook rolls back DB AND cleans up newly ingested PNG blob.
	zr, err := zip.NewReader(bytes.NewReader(zipBuf.Bytes()), int64(zipBuf.Len()))
	if err != nil {
		t.Fatal(err)
	}
	blobEntries := make(map[string]*zip.File)
	for _, zf := range zr.File {
		if strings.HasPrefix(zf.Name, "blobs/") {
			blobEntries[strings.TrimPrefix(zf.Name, "blobs/")] = zf
		}
	}
	var beforePages int
	if err := env.store.Writer().QueryRowContext(ctx, `SELECT COUNT(*) FROM page WHERE workspace_id = ?;`, ws.ID).Scan(&beforePages); err != nil {
		t.Fatal(err)
	}
	sentinel := errors.New("boom mid-import")
	_, impErr := env.server.importWorkspaceExportWithHooks(ctx, ws, mem, owner.ID, &exp, blobEntries, 10<<20, func() error {
		return sentinel
	})
	if !errors.Is(impErr, sentinel) {
		t.Fatalf("expected sentinel error, got %v", impErr)
	}
	var afterRollbackPages, afterRollbackFiles int
	_ = env.store.Writer().QueryRowContext(ctx, `SELECT COUNT(*) FROM page WHERE workspace_id = ?;`, ws.ID).Scan(&afterRollbackPages)
	_ = env.store.Writer().QueryRowContext(ctx, `SELECT COUNT(*) FROM file WHERE workspace_id = ?;`, ws.ID).Scan(&afterRollbackFiles)
	if afterRollbackPages != beforePages || afterRollbackFiles != 0 {
		t.Fatalf("atomicity failure: pages=%d (want %d) files=%d (want 0)", afterRollbackPages, beforePages, afterRollbackFiles)
	}
	// Verify newly ingested blob was deleted from blob store.
	if _, _, berr := env.server.blobSvc.OpenStream(ctx, pngSHA); !errors.Is(berr, blob.ErrBlobNotFound) {
		var blobFileCount int
		_ = filepath.WalkDir(filepath.Join(env.store.DataDir(), "blobs"), func(_ string, d os.DirEntry, werr error) error {
			if werr == nil && d != nil && !d.IsDir() {
				blobFileCount++
			}
			return nil
		})
		if blobFileCount != 0 {
			t.Fatalf("expected 0 blobs on disk after rollback, found %d (berr=%v)", blobFileCount, berr)
		}
	}

	// 2. Real HTTP import of archive with orphan files skips page_id=nil and missing-page files.
	recImp := doMultipartUpload(env, base+"/api/v1/workspaces/"+ws.ID+"/import", ownerCookies, ownerCSRF, "file", "orphan.zip", "application/zip", zipBuf.Bytes(), nil)
	if recImp.Code != http.StatusOK {
		t.Fatalf("HTTP import got %d: %s", recImp.Code, recImp.Body.String())
	}
	var impResp struct {
		ImportedPages int                   `json:"imported_pages"`
		ImportedFiles int                   `json:"imported_files"`
		Warnings      []store.ImportWarning `json:"warnings"`
	}
	if err := json.Unmarshal(recImp.Body.Bytes(), &impResp); err != nil {
		t.Fatal(err)
	}
	if impResp.ImportedPages != 1 || impResp.ImportedFiles != 1 {
		t.Fatalf("expected 1 page and 1 valid file (orphans skipped), got %+v", impResp)
	}
	orphanWarns := 0
	for _, w := range impResp.Warnings {
		if w.Code == "orphaned_media_skipped" {
			orphanWarns++
		}
	}
	if orphanWarns != 2 {
		t.Fatalf("expected 2 orphaned_media_skipped warnings, got %+v", impResp.Warnings)
	}
	var nullCount int
	_ = env.store.Writer().QueryRowContext(ctx, `SELECT COUNT(*) FROM file WHERE workspace_id = ? AND page_id IS NULL;`, ws.ID).Scan(&nullCount)
	if nullCount != 0 {
		t.Fatalf("expected 0 files with page_id IS NULL, got %d", nullCount)
	}
	if _, _, berr := env.server.blobSvc.OpenStream(ctx, orphanSHA); !errors.Is(berr, blob.ErrBlobNotFound) {
		t.Fatalf("expected orphan blob %s NOT stored on disk, got err=%v", orphanSHA, berr)
	}
}

func TestUnit5BHTTPMovePageToWorkspaceLinksPublishAndWatches(t *testing.T) {
	env := newTestEnv(t, false, false)
	ctx := context.Background()
	base := "https://metis.example.com"

	alice, aliceCookies, aliceCSRF := loginTestUser(t, env, "u5b-mv-alice@example.com", "Alice", "StrongPass!1234")
	bob, bobCookies, bobCSRF := loginTestUser(t, env, "u5b-mv-bob@example.com", "Bob", "StrongPass!1234")
	carol, carolCookies, carolCSRF := loginTestUser(t, env, "u5b-mv-carol@example.com", "Carol", "StrongPass!1234")

	wsSrc, err := env.store.CreateWorkspaceWithKind(ctx, "mv-src", "Move Src", alice.ID, "shared")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.store.UpsertWorkspaceMembership(ctx, wsSrc.ID, bob.ID, "member", alice.ID, env.now); err != nil {
		t.Fatal(err)
	}
	if _, err := env.store.UpsertWorkspaceMembership(ctx, wsSrc.ID, carol.ID, "member", alice.ID, env.now); err != nil {
		t.Fatal(err)
	}

	// Destination has Bob (owner) and Carol (member), NOT Alice.
	wsDst, err := env.store.CreateWorkspaceWithKind(ctx, "mv-dst", "Move Dst", bob.ID, "shared")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.store.UpsertWorkspaceMembership(ctx, wsDst.ID, carol.ID, "member", bob.ID, env.now); err != nil {
		t.Fatal(err)
	}

	moveRoot, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: wsSrc.ID,
		Title:       "Published Root",
		CreatedBy:   alice.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.store.UpsertPageACL(ctx, wsSrc.ID, moveRoot.ID, bob.ID, "full", alice.ID, env.now); err != nil {
		t.Fatal(err)
	}
	moveChild, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID:  wsSrc.ID,
		ParentPageID: &moveRoot.ID,
		Title:        "Child Target",
		CreatedBy:    bob.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	unmovedDoc, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: wsSrc.ID,
		Title:       "Unmoved Doc",
		CreatedBy:   alice.ID,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Add span link on moveRoot -> moveChild and -> unmovedDoc.
	opBody, _ := json.Marshal(map[string]any{
		"base_version": moveRoot.Version,
		"atomic":       true,
		"client_id":    "mv-c1",
		"ops": []map[string]any{
			{
				"op_id":    ids.New(),
				"kind":     "insert_block",
				"block_id": ids.New(),
				"type":     "paragraph",
				"props": map[string]any{
					"text": []map[string]any{
						{"t": "link", "href": "/w/" + wsSrc.Slug + "/p/" + moveChild.ID, "v": "Child"},
						{"t": "text", "v": " / "},
						{"t": "link", "href": "/w/" + wsSrc.Slug + "/p/" + unmovedDoc.ID, "v": "Unmoved"},
					},
				},
			},
		},
	})
	if rec := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/pages/"+moveRoot.ID+"/ops", bobCookies, bobCSRF, map[string]string{"Idempotency-Key": ids.New()}, opBody); rec.Code != http.StatusOK {
		t.Fatalf("insert links: %d %s", rec.Code, rec.Body.String())
	}

	// Alice publishes moveRoot in wsSrc.
	recPub := doAuthedJSON(env, http.MethodPatch, base+"/api/v1/pages/"+moveRoot.ID+"/share", aliceCookies, aliceCSRF, map[string]any{
		"published": true,
	})
	if recPub.Code != http.StatusOK {
		t.Fatalf("publish moveRoot: %d %s", recPub.Code, recPub.Body.String())
	}
	var pubResp struct {
		Publish struct {
			Slug string `json:"slug"`
		} `json:"publish"`
	}
	_ = json.Unmarshal(recPub.Body.Bytes(), &pubResp)
	oldPubSlug := pubResp.Publish.Slug

	// Seed a colliding publish slug in wsDst to verify collision disambiguation + alias forwarding.
	dstDummy, err := env.store.CreatePage(ctx, store.CreatePageInput{WorkspaceID: wsDst.ID, Title: "Dummy", CreatedBy: bob.ID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.store.CreateShareLink(ctx, store.CreateShareLinkInput{
		WorkspaceID: wsDst.ID, PageID: &dstDummy.ID, Kind: "publish", Slug: oldPubSlug, Role: "view", CreatedBy: bob.ID, Now: env.now,
	}); err != nil {
		t.Fatal(err)
	}

	// Alice, Bob, and Carol all watch moveRoot. Then restrict moveRoot with Bob=full and Carol=none.
	for _, u := range []struct {
		cookies []*http.Cookie
		csrf    string
	}{
		{aliceCookies, aliceCSRF},
		{bobCookies, bobCSRF},
		{carolCookies, carolCSRF},
	} {
		if rec := doAuthedJSON(env, http.MethodPut, base+"/api/v1/pages/"+moveRoot.ID+"/watch", u.cookies, u.csrf, nil); rec.Code != http.StatusOK {
			t.Fatalf("watch page: %d %s", rec.Code, rec.Body.String())
		}
	}
	restrictTrue := true
	if _, err := env.store.UpdatePageShareSettings(ctx, wsSrc.ID, moveRoot.ID, nil, false, &restrictTrue, nil, env.now); err != nil {
		t.Fatal(err)
	}
	if _, err := env.store.UpsertPageACL(ctx, wsSrc.ID, moveRoot.ID, carol.ID, "none", alice.ID, env.now); err != nil {
		t.Fatal(err)
	}

	// Bob moves moveRoot to wsDst via HTTP PATCH.
	recMv := doAuthedJSON(env, http.MethodPatch, base+"/api/v1/pages/"+moveRoot.ID, bobCookies, bobCSRF, map[string]any{
		"workspace_id": wsDst.ID,
	})
	if recMv.Code != http.StatusOK {
		t.Fatalf("HTTP MovePageToWorkspace: %d %s", recMv.Code, recMv.Body.String())
	}

	// 1. Verify old /pub/mv-src/{oldPubSlug} returns 301 to /pub/mv-dst/{newSlug} (with zero cookies), and following it returns 200 OK!
	recOldPub := env.serve(httptest.NewRequest(http.MethodGet, base+"/pub/"+wsSrc.Slug+"/"+oldPubSlug, nil))
	if recOldPub.Code != http.StatusMovedPermanently {
		t.Fatalf("expected 301 from old /pub/%s/%s, got %d body=%s", wsSrc.Slug, oldPubSlug, recOldPub.Code, recOldPub.Body.String())
	}
	if len(recOldPub.Result().Cookies()) != 0 {
		t.Fatalf("old /pub/ redirect MUST NOT set cookies")
	}
	loc := recOldPub.Header().Get("Location")
	if !strings.HasPrefix(loc, "/pub/"+wsDst.Slug+"/") || loc == "/pub/"+wsDst.Slug+"/"+oldPubSlug {
		t.Fatalf("unexpected disambiguated redirect Location=%q", loc)
	}
	recNewPub := env.serve(httptest.NewRequest(http.MethodGet, base+loc, nil))
	if recNewPub.Code != http.StatusOK || len(recNewPub.Result().Cookies()) != 0 {
		t.Fatalf("expected 200 OK on redirected canonical %s with zero cookies, got %d", loc, recNewPub.Code)
	}
	if !strings.Contains(recNewPub.Body.String(), "/w/"+wsDst.Slug+"/p/"+moveChild.ID) {
		t.Fatalf("expected rewritten child link in published HTML, got %s", recNewPub.Body.String())
	}

	// 2. Verify intra-subtree backlink in wsDst and severed cross-boundary backlink in wsSrc.
	recBL := doAuthedForm(env, http.MethodGet, base+"/w/"+wsDst.Slug+"/p/"+moveChild.ID+"/backlinks", bobCookies, nil)
	if recBL.Code != http.StatusOK || !strings.Contains(recBL.Body.String(), moveRoot.ID) {
		t.Fatalf("expected backlink to moveRoot in wsDst, got %d %s", recBL.Code, recBL.Body.String())
	}
	recSrcBL := doAuthedForm(env, http.MethodGet, base+"/w/"+wsSrc.Slug+"/p/"+unmovedDoc.ID+"/backlinks", aliceCookies, nil)
	if recSrcBL.Code != http.StatusOK || strings.Contains(recSrcBL.Body.String(), moveRoot.ID) {
		t.Fatalf("expected cross-boundary backlink severed, got %d %s", recSrcBL.Code, recSrcBL.Body.String())
	}

	// 3. Verify watches: only Bob remains watching moveRoot!
	watchers, err := env.store.ListPageWatchers(ctx, wsDst.ID, moveRoot.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(watchers) != 1 || watchers[0] != bob.ID {
		t.Fatalf("expected only bob watching after move, got %v", watchers)
	}

	// 4. Unpublishing in wsDst invalidates BOTH canonical and forwarding alias -> 404!
	recUnpub := doAuthedJSON(env, http.MethodPatch, base+"/api/v1/pages/"+moveRoot.ID+"/share", bobCookies, bobCSRF, map[string]any{
		"published": false,
	})
	if recUnpub.Code != http.StatusOK {
		t.Fatalf("unpublish: %d %s", recUnpub.Code, recUnpub.Body.String())
	}
	if rec := env.serve(httptest.NewRequest(http.MethodGet, base+loc, nil)); rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 on unpublished canonical %s, got %d", loc, rec.Code)
	}
	if rec := env.serve(httptest.NewRequest(http.MethodGet, base+"/pub/"+wsSrc.Slug+"/"+oldPubSlug, nil)); rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 on unpublished forwarding alias, got %d", rec.Code)
	}
}

func TestUnit5BPGHTTPFullModelExportImport(t *testing.T) {
	baseDSN := strings.TrimSpace(os.Getenv("METIS_TEST_PG_DSN"))
	if baseDSN == "" {
		t.Skip("METIS_TEST_PG_DSN is not set")
	}

	ctx := context.Background()
	schemaName := "unit5b_http_" + strings.ToLower(strings.ReplaceAll(ids.New()[:8], "-", ""))

	adminStore, err := store.Open(ctx, "", baseDSN, store.Options{NoMigrate: true})
	if err != nil {
		t.Fatalf("open pg admin store: %v", err)
	}
	defer adminStore.Close()
	if _, err := adminStore.Writer().ExecContext(ctx, "DROP SCHEMA IF EXISTS "+schemaName+" CASCADE; CREATE SCHEMA "+schemaName+";"); err != nil {
		t.Fatalf("create schema: %v", err)
	}
	t.Cleanup(func() {
		_, _ = adminStore.Writer().ExecContext(context.Background(), "DROP SCHEMA IF EXISTS "+schemaName+" CASCADE;")
	})

	parsed, err := url.Parse(baseDSN)
	if err != nil {
		t.Fatal(err)
	}
	q := parsed.Query()
	q.Set("search_path", schemaName)
	parsed.RawQuery = q.Encode()
	pgDSN := parsed.String()

	st, err := store.Open(ctx, t.TempDir(), pgDSN, store.Options{NoLock: true})
	if err != nil {
		t.Fatalf("store.Open pg: %v", err)
	}
	defer st.Close()

	now := time.Now().UTC().Truncate(time.Second)
	nowFn := func() time.Time { return now }
	cfg := config.DefaultConfig()
	cfg.Mode = config.ModeServer
	cfg.DataDir = t.TempDir()
	cfg.DBURL = pgDSN
	cfg.BaseURL = "https://metis.example.com"
	cfg.SecretKey = "0123456789abcdef0123456789abcdef"
	cfg.Mailer = "console"

	authSvc := auth.NewService(st, auth.Config{
		SecretKey: []byte(cfg.SecretKey),
		BaseURL:   cfg.BaseURL,
		Now:       nowFn,
	})
	rend, err := view.NewRenderer("unit5b-pg-test")
	if err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.NewJSONHandler(&bytes.Buffer{}, &slog.HandlerOptions{Level: slog.LevelError}))
	cm := mailer.NewConsoleMailer()
	srv, err := New(Deps{
		Config:  cfg,
		Store:   st,
		Auth:    authSvc,
		Audit:   audit.NewService(st),
		View:    rend,
		Jobs:    jobs.NewPool(st, cm, jobs.Options{Clock: nowFn}),
		Mailer:  cm,
		Metrics: metrics.NewRegistry(),
		Logger:  logger,
		Build:   "unit5b-pg-test",
		Now:     nowFn,
	})
	if err != nil {
		t.Fatalf("New server: %v", err)
	}

	env := &testEnv{
		server: srv,
		store:  st,
		auth:   authSvc,
		now:    now,
	}
	_ = fmt.Sprintf("running unit5b pg http suite on %s", schemaName)
	runUnit5BHTTPFullModelSuite(t, env)
}
