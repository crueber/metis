package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"git.packden.us/crueber/metis/internal/app"
	"git.packden.us/crueber/metis/internal/server"
	"git.packden.us/crueber/metis/internal/updater"
)

const restartFromPIDEnv = "METIS_RESTART_FROM_PID"

func resolveMSIXWebviewDataPath(userCacheDir func() (string, error), dataDir string) string {
	if userCacheDir != nil {
		if cacheDir, err := userCacheDir(); err == nil {
			if trimmed := strings.TrimSpace(cacheDir); trimmed != "" {
				return filepath.Join(trimmed, "Metis", "WebView2")
			}
		}
	}
	return filepath.Join(dataDir, "WebView2")
}

func configureDesktopUpdater(standaloneApp *app.App, buildVersion string) {
	if standaloneApp == nil || standaloneApp.Server() == nil {
		return
	}
	var statePath string
	if dataDir := strings.TrimSpace(standaloneApp.Config().DataDir); dataDir != "" {
		statePath = filepath.Join(dataDir, "updater_state.json")
	}
	managedBy := updater.ManagedByForProcess()
	standaloneApp.Server().SetUpdaterConfig(server.UpdaterConfig{
		Kind:           updater.KindDesktop,
		CurrentVersion: buildVersion,
		StatePath:      statePath,
		CanRestart:     managedBy == "",
		ManagedBy:      managedBy,
	})
}

type desktopRestartCoordinator struct {
	mu       sync.Mutex
	armed    bool
	target   string
	isBundle bool
	once     sync.Once
	relaunch func(targetPath string, isBundle bool) error
}

func newDesktopRestartCoordinator(relaunch func(targetPath string, isBundle bool) error) *desktopRestartCoordinator {
	return &desktopRestartCoordinator{relaunch: relaunch}
}

func (c *desktopRestartCoordinator) Arm(targetPath string, isBundle bool) {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.armed = true
	c.target = targetPath
	c.isBundle = isBundle
	c.mu.Unlock()
}

func (c *desktopRestartCoordinator) Execute() {
	if c == nil {
		return
	}
	c.mu.Lock()
	armed := c.armed
	target := c.target
	isBundle := c.isBundle
	c.mu.Unlock()
	if !armed || target == "" {
		return
	}
	c.once.Do(func() {
		if c.relaunch != nil {
			if err := c.relaunch(target, isBundle); err != nil {
				fmt.Fprintf(os.Stderr, "metis-desktop relaunch error: %v\n", err)
			}
		}
	})
}

func childRestartEnv(pid int) []string {
	prefix := restartFromPIDEnv + "="
	base := os.Environ()
	out := make([]string, 0, len(base)+1)
	for _, entry := range base {
		if strings.HasPrefix(entry, prefix) {
			continue
		}
		out = append(out, entry)
	}
	out = append(out, prefix+strconv.Itoa(pid))
	return out
}

func filterRestartArgs(args []string) []string {
	if len(args) == 0 {
		return nil
	}
	out := make([]string, 0, len(args))
	for _, a := range args {
		if strings.TrimSpace(a) == "" || strings.HasPrefix(a, "-psn_") {
			continue
		}
		out = append(out, a)
	}
	return out
}

func desktopUpdaterMiddleware(next http.Handler, quitApp func(), restartFn func(targetPath string, isBundle bool), verifyCSRF func(string) bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/_desktop/updates/quit":
			if managedBy := updater.ManagedByForProcess(); managedBy != "" {
				http.Error(w, fmt.Sprintf("forbidden: updates are managed by %s", managedBy), http.StatusForbidden)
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
		case "/_desktop/updates/restart":
			if managedBy := updater.ManagedByForProcess(); managedBy != "" {
				http.Error(w, fmt.Sprintf("forbidden: updates are managed by %s", managedBy), http.StatusForbidden)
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
			if restartFn == nil || quitApp == nil {
				http.Error(w, "desktop restart unavailable", http.StatusServiceUnavailable)
				return
			}
			targetPath, isBundle, err := updater.DetectInstallTarget("", runtime.GOOS, updater.KindDesktop)
			if err != nil {
				http.Error(w, "unable to determine desktop install target", http.StatusInternalServerError)
				return
			}
			restartFn(targetPath, isBundle)
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(map[string]any{"restarting": true})
			go func() {
				time.Sleep(100 * time.Millisecond)
				quitApp()
			}()
		default:
			next.ServeHTTP(w, r)
		}
	})
}

func startDesktopUpdateScheduler(ctx context.Context, standaloneApp *app.App, emitEvent func(string, any), initialDelay, tickInterval time.Duration) {
	if standaloneApp == nil || standaloneApp.Server() == nil {
		return
	}
	if updater.ManagedByForProcess() != "" {
		return
	}
	if os.Getenv("METIS_DISABLE_AUTO_UPDATE_CHECK") == "1" {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if initialDelay > 0 {
		timer := time.NewTimer(initialDelay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}

	runOnce := func() {
		status, shouldNotify, err := standaloneApp.Server().RunDailyUpdateCheck(ctx)
		if err == nil && shouldNotify && emitEvent != nil {
			emitEvent("metis:update-available", status)
		}
	}
	runOnce()

	if tickInterval <= 0 {
		tickInterval = 1 * time.Hour
	}
	ticker := time.NewTicker(tickInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			runOnce()
		}
	}
}
