package server

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"git.packden.us/crueber/metis/internal/audit"
	"git.packden.us/crueber/metis/internal/auth"
	"git.packden.us/crueber/metis/internal/blob"
	"git.packden.us/crueber/metis/internal/config"
	"git.packden.us/crueber/metis/internal/jobs"
	"git.packden.us/crueber/metis/internal/mailer"
	"git.packden.us/crueber/metis/internal/realtime"
	"git.packden.us/crueber/metis/internal/store"
	"git.packden.us/crueber/metis/internal/view"
)

func TestHTTPWorkspaceExportIncludesRemoteBackendMediaAndFailsWhenMissing(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	st, err := store.Open(ctx, dataDir, filepath.Join(dataDir, "metis.db"), store.Options{NoLock: true})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	nowFn := func() time.Time { return time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC) }
	sharedBackend := newSharedMemBlobBackend()
	cfg := config.DefaultConfig()
	cfg.Mode = config.ModeServer
	cfg.DataDir = dataDir
	cfg.DBURL = filepath.Join(dataDir, "metis.db")
	cfg.BaseURL = "https://metis.example.com"
	cfg.SecretKey = "0123456789abcdef0123456789abcdef"
	cfg.Mailer = "console"
	cfg.BlobBackend = "s3"

	authSvc := auth.NewService(st, auth.Config{SecretKey: []byte(cfg.SecretKey), BaseURL: cfg.BaseURL, Now: nowFn})
	bs, err := blob.NewStoreWithBackend(dataDir, sharedBackend, cfg.MaxUploadBytes, cfg.WorkspaceQuotaBytes)
	if err != nil {
		t.Fatal(err)
	}
	blobSvc := blob.NewService(st, bs, nowFn)
	rend, err := view.NewRenderer("test")
	if err != nil {
		t.Fatal(err)
	}
	hub := realtime.NewHub(realtime.HubOptions{Broker: realtime.NewInProcessBroker(), Now: nowFn})
	defer hub.Close()

	srv, err := New(Deps{
		Config: cfg,
		Store:  st,
		Auth:   authSvc,
		Audit:  audit.NewService(st),
		View:   rend,
		Jobs:   jobs.NewPool(st, mailer.NewConsoleMailer(), jobs.Options{}),
		Mailer: mailer.NewConsoleMailer(),
		Blob:   blobSvc,
		Hub:    hub,
		Now:    nowFn,
	})
	if err != nil {
		t.Fatal(err)
	}
	env := &testEnv{store: st, auth: authSvc, server: srv}
	base := "https://metis.example.com"

	owner, cookies, csrf := loginTestUser(t, env, "s3-export-owner@example.com", "S3 Owner", "strong-s3-export-pass-123")
	ws, err := st.CreateWorkspace(ctx, "s3-export-ws", "S3 Export WS", owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	pg, err := st.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: ws.ID,
		Title:       "Remote Media Page",
		CreatedBy:   owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}

	upRec := doMultipartUpload(env, base+"/api/v1/files", cookies, csrf, "file", "diagram.png", "image/png", makeValidPNGBytes(t), map[string]string{"page_id": pg.ID})
	if upRec.Code != http.StatusCreated {
		t.Fatalf("upload PNG failed: %d %s", upRec.Code, upRec.Body.String())
	}
	var upResp struct {
		File struct {
			ID string `json:"id"`
		} `json:"file"`
	}
	if err := json.Unmarshal(upRec.Body.Bytes(), &upResp); err != nil {
		t.Fatal(err)
	}
	fileRec, err := st.GetFileByID(ctx, ws.ID, upResp.File.ID)
	if err != nil || fileRec.SHA256 == "" {
		t.Fatalf("GetFileByID(%s): rec=%+v err=%v", upResp.File.ID, fileRec, err)
	}

	// Confirm local data/blobs/ is completely empty (object resides only in remote backend).
	localEntries, err := os.ReadDir(filepath.Join(dataDir, "blobs"))
	if err != nil {
		t.Fatal(err)
	}
	if len(localEntries) != 0 {
		t.Fatalf("expected empty local blobs dir, found %d entries", len(localEntries))
	}

	recCreate := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/workspaces/"+ws.ID+"/export", cookies, csrf, nil, nil)
	if recCreate.Code != http.StatusCreated {
		t.Fatalf("create export failed: %d %s", recCreate.Code, recCreate.Body.String())
	}
	var expResp struct {
		DownloadURL string `json:"download_url"`
	}
	_ = json.Unmarshal(recCreate.Body.Bytes(), &expResp)

	dlCookies := append(append([]*http.Cookie{}, cookies...), recCreate.Result().Cookies()...)
	recDL := doAuthedForm(env, http.MethodGet, base+expResp.DownloadURL, dlCookies, nil)
	if recDL.Code != http.StatusOK {
		t.Fatalf("download export failed: %d %s", recDL.Code, recDL.Body.String())
	}

	zr, err := zip.NewReader(bytes.NewReader(recDL.Body.Bytes()), int64(recDL.Body.Len()))
	if err != nil {
		t.Fatalf("open export zip: %v", err)
	}
	wantEntry := "blobs/" + fileRec.SHA256
	var gotBlob []byte
	for _, zf := range zr.File {
		if zf.Name == wantEntry {
			rc, oerr := zf.Open()
			if oerr != nil {
				t.Fatal(oerr)
			}
			gotBlob, _ = io.ReadAll(rc)
			_ = rc.Close()
		}
	}
	if len(gotBlob) == 0 {
		t.Fatalf("expected export ZIP to contain remote backend blob %s", wantEntry)
	}

	// Delete the underlying remote object -> export MUST fail loudly instead of returning 201 with zero media.
	if err := sharedBackend.Delete(ctx, blob.StorageKey(fileRec.SHA256)); err != nil {
		t.Fatal(err)
	}
	recFail := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/workspaces/"+ws.ID+"/export", cookies, csrf, nil, nil)
	if recFail.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500 when referenced remote blob cannot be read, got %d body=%s", recFail.Code, recFail.Body.String())
	}
}
