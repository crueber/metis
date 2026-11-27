package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"git.packden.us/crueber/metis/internal/realtime"
)

func TestResolveDataDir(t *testing.T) {
	t.Run("override via METIS_DATA_DIR", func(t *testing.T) {
		got, err := resolveDataDir(
			func(k string) string {
				if k == "METIS_DATA_DIR" {
					return "/custom/metis-data"
				}
				return ""
			},
			func() (string, error) {
				t.Fatal("userConfigDir should not be called when METIS_DATA_DIR is set")
				return "", nil
			},
		)
		if err != nil {
			t.Fatalf("resolveDataDir: %v", err)
		}
		if got != "/custom/metis-data" {
			t.Fatalf("got %q, want /custom/metis-data", got)
		}
	})

	t.Run("defaults to UserConfigDir/Metis", func(t *testing.T) {
		got, err := resolveDataDir(
			func(string) string { return "" },
			func() (string, error) { return "/Users/test/Library/Application Support", nil },
		)
		if err != nil {
			t.Fatalf("resolveDataDir: %v", err)
		}
		want := filepath.Join("/Users/test/Library/Application Support", "Metis")
		if got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	})

	t.Run("propagates UserConfigDir error", func(t *testing.T) {
		_, err := resolveDataDir(
			func(string) string { return "" },
			func() (string, error) { return "", errors.New("no config dir") },
		)
		if err == nil {
			t.Fatal("expected error, got nil")
		}
	})
}

func TestDesktopZeroPortInProcessAssetHandler(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()

	standaloneApp, err := newDesktopStandaloneApp(ctx, dataDir, "test-ver", "test-sha")
	if err != nil {
		t.Fatalf("newDesktopStandaloneApp: %v", err)
	}
	defer func() {
		if err := standaloneApp.Close(ctx); err != nil {
			t.Fatalf("standaloneApp.Close: %v", err)
		}
	}()

	if standaloneApp.OwnerPrincipal() == nil {
		t.Fatal("expected bootstrapped standalone OwnerPrincipal")
	}
	if standaloneApp.OwnerWorkspace() == nil {
		t.Fatal("expected bootstrapped standalone OwnerWorkspace")
	}
	if err := standaloneApp.Run(ctx); err == nil {
		t.Fatal("expected standalone App.Run to refuse binding TCP listeners")
	}

	opts := newWailsOptions(standaloneApp)
	if opts.Assets.Handler == nil {
		t.Fatal("expected Wails AssetOptions.Handler to be wired")
	}

	winOpts := mainWindowOptions()
	if winOpts.Title != "Metis" || winOpts.Width != 1280 || winOpts.Height != 800 || winOpts.MinWidth != 360 || winOpts.MinHeight != 540 || winOpts.URL != "/" {
		t.Fatalf("unexpected window options: %+v", winOpts)
	}

	// Verify /healthz in-process over wails:// without opening any TCP port
	healthReq := httptest.NewRequest(http.MethodGet, "wails://wails/healthz", nil)
	healthRec := httptest.NewRecorder()
	opts.Assets.Handler.ServeHTTP(healthRec, healthReq)
	if healthRec.Code != http.StatusOK {
		t.Fatalf("GET /healthz status = %d, want 200", healthRec.Code)
	}
	if strings.TrimSpace(healthRec.Body.String()) != "ok" {
		t.Fatalf("GET /healthz body = %q, want ok", healthRec.Body.String())
	}

	// Verify GET / succeeds in-process as the bootstrapped local Owner without login/cookies
	rootReq := httptest.NewRequest(http.MethodGet, "wails://wails/", nil)
	rootRec := httptest.NewRecorder()
	opts.Assets.Handler.ServeHTTP(rootRec, rootReq)
	if rootRec.Code >= http.StatusBadRequest {
		t.Fatalf("GET / status = %d, want < 400 (body=%q)", rootRec.Code, rootRec.Body.String())
	}

	// Verify in-process op mutation emits "metis:realtime" to the local Wails sink with zero TCP ports
	type emittedEvent struct {
		name    string
		payload realtime.Frame
	}
	var mu sync.Mutex
	var events []emittedEvent
	unsub := standaloneApp.RegisterLocalRealtimeSink(func(ev string, payload any) {
		frame, ok := payload.(realtime.Frame)
		if !ok {
			return
		}
		mu.Lock()
		events = append(events, emittedEvent{name: ev, payload: frame})
		mu.Unlock()
	})
	defer unsub()

	ws := standaloneApp.OwnerWorkspace()
	owner := standaloneApp.OwnerPrincipal()
	pages, err := standaloneApp.Store().ListSidebarPages(ctx, ws.ID, owner.UserID)
	if err != nil || len(pages) == 0 {
		t.Fatalf("expected bootstrapped page, got %d err=%v", len(pages), err)
	}
	pageID := pages[0].ID

	opsBody, _ := json.Marshal(map[string]any{
		"base_version": pages[0].Version,
		"atomic":       true,
		"ops": []map[string]any{
			{
				"op_id":    "0193f0c4-7a2e-7c31-9d0a-2b6f5e8a1c01",
				"kind":     "insert_block",
				"block_id": "0193f0c4-7a2e-7c31-9d0a-2b6f5e8a1c02",
				"type":     "paragraph",
				"props": map[string]any{
					"text": []map[string]any{{"t": "text", "v": "Desktop in-process realtime check"}},
				},
			},
		},
	})
	opsReq := httptest.NewRequest(http.MethodPost, "wails://wails/api/v1/pages/"+pageID+"/ops", bytes.NewReader(opsBody))
	opsReq.Header.Set("Content-Type", "application/json")
	opsReq.Header.Set("Idempotency-Key", "0193f0c4-7a2e-7c31-9d0a-2b6f5e8a1c99")
	opsRec := httptest.NewRecorder()
	opts.Assets.Handler.ServeHTTP(opsRec, opsReq)
	if opsRec.Code != http.StatusOK {
		t.Fatalf("POST /ops status = %d, want 200 (body=%s)", opsRec.Code, opsRec.Body.String())
	}

	mu.Lock()
	defer mu.Unlock()
	foundRealtime := false
	for _, ev := range events {
		if ev.name == "metis:realtime" && ev.payload.Type == realtime.FrameInv && ev.payload.Topic == "page:"+pageID {
			foundRealtime = true
			break
		}
	}
	if !foundRealtime {
		t.Fatalf("expected metis:realtime inv frame for page:%s, got events: %+v", pageID, events)
	}
}
