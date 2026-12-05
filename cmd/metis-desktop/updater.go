package main

import (
	"encoding/json"
	"net/http"
	"time"

	"git.packden.us/crueber/metis/internal/app"
	"git.packden.us/crueber/metis/internal/server"
	"git.packden.us/crueber/metis/internal/updater"
)

func configureDesktopUpdater(standaloneApp *app.App, buildVersion string) {
	if standaloneApp == nil || standaloneApp.Server() == nil {
		return
	}
	standaloneApp.Server().SetUpdaterConfig(server.UpdaterConfig{
		Kind:           updater.KindDesktop,
		CurrentVersion: buildVersion,
	})
}

func desktopUpdaterMiddleware(next http.Handler, quitApp func(), verifyCSRF func(string) bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/_desktop/updates/quit" {
			next.ServeHTTP(w, r)
			return
		}
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if !verifyDesktopSameOriginAndCSRF(r, verifyCSRF) {
			http.Error(w, "forbidden: invalid origin or csrf token", http.StatusForbidden)
			return
		}
		if quitApp == nil {
			http.Error(w, "desktop quit unavailable", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(map[string]any{"quitting": true})
		go func() {
			time.Sleep(100 * time.Millisecond)
			quitApp()
		}()
	})
}
