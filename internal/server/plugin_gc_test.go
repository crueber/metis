package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"git.packden.us/crueber/metis/internal/ids"
	"git.packden.us/crueber/metis/internal/store"
)

func TestPluginDuplicatePreservesSharedFilesOnDeleteAndGCSOnceUnreferenced(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t, false, false)
	base := "https://metis.example.com"

	owner, cookies, csrf := loginTestUser(t, env, "plug-gc@example.com", "Plugin GC Owner", "StrongPass!123")
	ws, err := env.store.CreateWorkspace(ctx, "plug-gc-ws", "Plugin GC WS", owner.ID)
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}
	pg, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: ws.ID,
		Kind:        "doc",
		Title:       "Plugin Duplicate GC Page",
		CreatedBy:   owner.ID,
	})
	if err != nil {
		t.Fatalf("CreatePage: %v", err)
	}

	uploadFile := func(name, mime string, body []byte) string {
		t.Helper()
		rec := doMultipartUpload(env, base+"/api/v1/files", cookies, csrf, "file", name, mime, body, map[string]string{"page_id": pg.ID})
		if rec.Code != http.StatusCreated && rec.Code != http.StatusOK {
			t.Fatalf("upload %s status=%d body=%s", name, rec.Code, rec.Body.String())
		}
		var out struct {
			File struct {
				ID string `json:"id"`
			} `json:"file"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || out.File.ID == "" {
			t.Fatalf("decode upload %s: err=%v body=%s", name, err, rec.Body.String())
		}
		return out.File.ID
	}

	wbPreviewID := uploadFile("wb-preview.png", "image/png", makeValidPNGBytes(t))
	pdfBytes := []byte("%PDF-1.4\n1 0 obj << /Type /Catalog /Pages 2 0 R >> endobj\n%%EOF\n")
	pdfFileID := uploadFile("spec.pdf", "application/pdf", pdfBytes)
	fileIDOnly := uploadFile("diagram-ref.png", "image/png", makeValidPNGBytes(t))

	wbCopy1 := ids.New()
	wbCopy2 := ids.New()
	pdfCopy1 := ids.New()
	pdfCopy2 := ids.New()
	fileOnlyCopy1 := ids.New()
	fileOnlyCopy2 := ids.New()

	wbProps := map[string]any{
		"_schema_version":  1,
		"_search_text":     "Architecture whiteboard",
		"_markdown":        "![Architecture whiteboard](/f/" + wbPreviewID + ")",
		"_preview_file_id": wbPreviewID,
		"_file_ids":        []string{wbPreviewID},
		"version":          1,
		"elements":         []any{},
	}
	pdfProps := map[string]any{
		"_schema_version": 1,
		"_search_text":    "spec.pdf",
		"_markdown":       "[spec.pdf](/f/" + pdfFileID + ")",
		"_file_ids":       []string{pdfFileID},
		"file_id":         pdfFileID,
		"name":            "spec.pdf",
		"size_bytes":      len(pdfBytes),
		"height":          520,
	}
	fileOnlyProps := map[string]any{
		"_schema_version": 1,
		"_markdown":       "Plugin file_id only",
		"file_id":         fileIDOnly,
	}

	postOps := func(baseVer int64, ops []map[string]any) int64 {
		t.Helper()
		raw, _ := json.Marshal(map[string]any{
			"base_version": baseVer,
			"atomic":       true,
			"ops":          ops,
		})
		rec := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/pages/"+pg.ID+"/ops", cookies, csrf, map[string]string{"Idempotency-Key": ids.New()}, raw)
		if rec.Code != http.StatusOK {
			t.Fatalf("POST /ops status=%d body=%s", rec.Code, rec.Body.String())
		}
		var res struct {
			PageVersion int64 `json:"page_version"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &res)
		return res.PageVersion
	}

	ver := postOps(int64(pg.Version), []map[string]any{
		{"op_id": ids.New(), "op": "insert", "client_block_id": wbCopy1, "type": "whiteboard", "props": wbProps},
		{"op_id": ids.New(), "op": "insert", "client_block_id": wbCopy2, "after_id": wbCopy1, "type": "whiteboard", "props": wbProps},
		{"op_id": ids.New(), "op": "insert", "client_block_id": pdfCopy1, "after_id": wbCopy2, "type": "pdf", "props": pdfProps},
		{"op_id": ids.New(), "op": "insert", "client_block_id": pdfCopy2, "after_id": pdfCopy1, "type": "pdf", "props": pdfProps},
		{"op_id": ids.New(), "op": "insert", "client_block_id": fileOnlyCopy1, "after_id": pdfCopy2, "type": "image", "props": map[string]any{"file_id": fileIDOnly, "alt": "shared"}},
		{"op_id": ids.New(), "op": "insert", "client_block_id": fileOnlyCopy2, "after_id": fileOnlyCopy1, "type": "diagram", "props": fileOnlyProps},
	})

	getFileCode := func(fid string) int {
		req := httptest.NewRequest(http.MethodGet, base+"/f/"+fid, nil)
		for _, c := range cookies {
			req.AddCookie(c)
		}
		return env.serve(req).Code
	}

	// Delete the first copy of each duplicated plugin block (and the image block sharing file_id with a plugin block).
	ver = postOps(ver, []map[string]any{
		{"op_id": ids.New(), "op": "delete", "block_id": wbCopy1},
		{"op_id": ids.New(), "op": "delete", "block_id": pdfCopy1},
		{"op_id": ids.New(), "op": "delete", "block_id": fileOnlyCopy1},
	})

	for _, fid := range []string{wbPreviewID, pdfFileID, fileIDOnly} {
		if code := getFileCode(fid); code != http.StatusOK {
			t.Fatalf("GET /f/%s after deleting first duplicate = %d, want 200", fid, code)
		}
		if _, err := env.store.GetFileByID(ctx, ws.ID, fid); err != nil {
			t.Fatalf("GetFileByID(%s) after deleting first duplicate = %v, want live record", fid, err)
		}
	}

	// Delete the remaining copy of the whiteboard and pdf plugin blocks -> their files must now be soft-deleted.
	_ = postOps(ver, []map[string]any{
		{"op_id": ids.New(), "op": "delete", "block_id": wbCopy2},
		{"op_id": ids.New(), "op": "delete", "block_id": pdfCopy2},
	})

	for _, fid := range []string{wbPreviewID, pdfFileID} {
		if code := getFileCode(fid); code != http.StatusNotFound {
			t.Fatalf("GET /f/%s after deleting last reference = %d, want 404", fid, code)
		}
		if _, err := env.store.GetFileByID(ctx, ws.ID, fid); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("GetFileByID(%s) after deleting last reference = %v, want ErrNotFound", fid, err)
		}
	}
}
