package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"git.packden.us/crueber/metis/internal/app"
	"git.packden.us/crueber/metis/internal/ids"
	"git.packden.us/crueber/metis/internal/server"
)

const desktopOAuthTTL = 5 * time.Minute

type desktopOAuthRemote struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	ServerURL string `json:"server_url"`
}

type desktopOAuthStatus struct {
	FlowID       string              `json:"flow_id"`
	Status       string              `json:"status"` // pending | connected | error | cancelled
	AuthorizeURL string              `json:"authorize_url,omitempty"`
	Error        string              `json:"error,omitempty"`
	Remote       *desktopOAuthRemote `json:"remote,omitempty"`
}

// desktopOAuthCoordinator manages ephemeral loopback OAuth 2.1 PKCE connections for
// the zero-port desktop app. No TCP listener is bound unless a user explicitly starts
// an OAuth connection, and the listener shuts down immediately on completion, cancel, or timeout.
type desktopOAuthCoordinator struct {
	app     *app.App
	openURL func(string) error

	mu       sync.Mutex
	activeID string
	activeLn net.Listener
	activeSV *http.Server
	timer    *time.Timer
	flows    map[string]*desktopOAuthStatus
	closed   bool
}

func newDesktopOAuthCoordinator(standaloneApp *app.App, openURL func(string) error) *desktopOAuthCoordinator {
	return &desktopOAuthCoordinator{
		app:     standaloneApp,
		openURL: openURL,
		flows:   make(map[string]*desktopOAuthStatus),
	}
}

func (c *desktopOAuthCoordinator) Start(ctx context.Context, name, serverURL string) (desktopOAuthStatus, error) {
	if c == nil || c.app == nil || c.app.Server() == nil {
		return desktopOAuthStatus{}, &server.RemoteOAuthError{
			Status: http.StatusServiceUnavailable,
			Code:   "unavailable",
			Title:  "Service Unavailable",
			Detail: "Desktop application server is unavailable.",
		}
	}
	if c.openURL == nil {
		return desktopOAuthStatus{}, &server.RemoteOAuthError{
			Status: http.StatusServiceUnavailable,
			Code:   "unavailable",
			Title:  "Service Unavailable",
			Detail: "System browser launcher is unavailable.",
		}
	}
	owner := c.app.OwnerPrincipal()
	if owner == nil || owner.UserID == "" {
		return desktopOAuthStatus{}, &server.RemoteOAuthError{
			Status: http.StatusInternalServerError,
			Code:   "internal",
			Title:  "Internal Server Error",
			Detail: "Standalone owner identity is missing.",
		}
	}

	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return desktopOAuthStatus{}, errors.New("oauth coordinator closed")
	}
	c.stopActiveLocked("cancelled", "Cancelled by new connection attempt.")
	c.mu.Unlock()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return desktopOAuthStatus{}, fmt.Errorf("bind loopback callback listener: %w", err)
	}
	tcpAddr, ok := ln.Addr().(*net.TCPAddr)
	if !ok {
		_ = ln.Close()
		return desktopOAuthStatus{}, errors.New("unexpected callback listener address type")
	}
	callbackURL := fmt.Sprintf("http://127.0.0.1:%d/oauth/callback", tcpAddr.Port)

	flow, err := c.app.Server().StartRemoteOAuthFlow(ctx, name, serverURL, callbackURL)
	if err != nil {
		_ = ln.Close()
		return desktopOAuthStatus{}, err
	}

	flowID := ids.New()
	st := &desktopOAuthStatus{
		FlowID:       flowID,
		Status:       "pending",
		AuthorizeURL: flow.AuthorizeURL,
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /oauth/callback", func(w http.ResponseWriter, r *http.Request) {
		if errParam := strings.TrimSpace(r.URL.Query().Get("error")); errParam != "" {
			msg := strings.TrimSpace(r.URL.Query().Get("error_description"))
			if msg == "" {
				msg = "Remote sign-in failed (" + errParam + ")."
			}
			c.finishFlow(flowID, "error", msg, nil)
			writeDesktopOAuthCallbackHTML(w, http.StatusBadRequest, false, flow.Name, msg)
			return
		}

		code := strings.TrimSpace(r.URL.Query().Get("code"))
		state := strings.TrimSpace(r.URL.Query().Get("state"))
		rc, cerr := c.app.Server().CompleteRemoteOAuthFlow(r.Context(), owner.UserID, owner.WorkspaceID, flow, code, state)
		if cerr != nil {
			msg := cerr.Error()
			c.finishFlow(flowID, "error", msg, nil)
			writeDesktopOAuthCallbackHTML(w, http.StatusBadGateway, false, flow.Name, msg)
			return
		}

		c.finishFlow(flowID, "connected", "", &desktopOAuthRemote{
			ID:        rc.ID,
			Name:      rc.Name,
			ServerURL: rc.ServerURL,
		})
		writeDesktopOAuthCallbackHTML(w, http.StatusOK, true, rc.Name, "")
	})

	srv := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}

	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		_ = ln.Close()
		return desktopOAuthStatus{}, errors.New("oauth coordinator closed")
	}
	if len(c.flows) > 64 {
		for k, v := range c.flows {
			if v.Status != "pending" {
				delete(c.flows, k)
			}
		}
	}
	c.flows[flowID] = st
	c.activeID = flowID
	c.activeLn = ln
	c.activeSV = srv
	c.timer = time.AfterFunc(desktopOAuthTTL, func() {
		c.finishFlow(flowID, "error", "Sign-in timed out. Please try connecting again.", nil)
	})
	snapshot := cloneDesktopOAuthStatus(st)
	c.mu.Unlock()

	go func() {
		_ = srv.Serve(ln)
	}()

	if err := c.openURL(flow.AuthorizeURL); err != nil {
		c.finishFlow(flowID, "error", "Unable to open system browser for sign-in.", nil)
		return desktopOAuthStatus{}, fmt.Errorf("open browser for OAuth: %w", err)
	}
	return snapshot, nil
}

func (c *desktopOAuthCoordinator) Status(flowID string) (desktopOAuthStatus, bool) {
	if c == nil || flowID == "" {
		return desktopOAuthStatus{}, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	st, ok := c.flows[flowID]
	if !ok {
		return desktopOAuthStatus{}, false
	}
	return cloneDesktopOAuthStatus(st), true
}

func (c *desktopOAuthCoordinator) Cancel(flowID string) bool {
	if c == nil || flowID == "" {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	st, ok := c.flows[flowID]
	if !ok {
		return false
	}
	if st.Status == "pending" {
		st.Status = "cancelled"
	}
	if c.activeID == flowID {
		c.stopListenerLocked()
	}
	return true
}

func (c *desktopOAuthCoordinator) Close() {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.closed = true
	c.stopActiveLocked("cancelled", "Desktop app closed.")
	c.mu.Unlock()
}

func (c *desktopOAuthCoordinator) finishFlow(flowID, status, errMsg string, remote *desktopOAuthRemote) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if st, ok := c.flows[flowID]; ok && st.Status == "pending" {
		st.Status = status
		st.Error = errMsg
		st.Remote = remote
	}
	if c.activeID == flowID {
		c.stopListenerLocked()
	}
}

func (c *desktopOAuthCoordinator) stopActiveLocked(status, reason string) {
	if c.activeID != "" {
		if prev, ok := c.flows[c.activeID]; ok && prev.Status == "pending" {
			prev.Status = status
			if reason != "" && prev.Error == "" {
				prev.Error = reason
			}
		}
	}
	c.stopListenerLocked()
}

func (c *desktopOAuthCoordinator) stopListenerLocked() {
	if c.timer != nil {
		c.timer.Stop()
		c.timer = nil
	}
	ln := c.activeLn
	sv := c.activeSV
	c.activeID = ""
	c.activeLn = nil
	c.activeSV = nil
	if ln != nil {
		_ = ln.Close()
	}
	if sv != nil {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			_ = sv.Shutdown(ctx)
		}()
	}
}

func cloneDesktopOAuthStatus(st *desktopOAuthStatus) desktopOAuthStatus {
	out := *st
	if st.Remote != nil {
		cp := *st.Remote
		out.Remote = &cp
	}
	return out
}

func writeDesktopOAuthCallbackHTML(w http.ResponseWriter, statusCode int, success bool, serverName, errDetail string) {
	title := "Connection Failed"
	heading := "Unable to connect to hosted Metis"
	body := html.EscapeString(errDetail)
	if body == "" {
		body = "Please return to Metis and try connecting again."
	}
	if success {
		title = "Connected — Metis"
		escapedName := html.EscapeString(strings.TrimSpace(serverName))
		if escapedName == "" {
			heading = "Connected to hosted Metis"
		} else {
			heading = "Connected to " + escapedName
		}
		body = "Your desktop app is now linked. You can close this browser tab and return to Metis."
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'")
	w.WriteHeader(statusCode)
	_, _ = fmt.Fprintf(w, `<!DOCTYPE html>
<html lang="en">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <title>%s</title>
  <style>
    body { font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", sans-serif; background: #141210; color: #f7f3ec; display: grid; place-items: center; min-height: 100vh; margin: 0; padding: 24px; }
    main { max-width: 440px; width: 100%%; background: #1e1a17; border: 1px solid #352f29; border-radius: 12px; padding: 28px; box-sizing: border-box; }
    h1 { margin: 0 0 12px; font-size: 20px; line-height: 1.3; }
    p { margin: 0; color: #cec7bc; font-size: 14px; line-height: 1.5; }
  </style>
</head>
<body>
  <main>
    <h1>%s</h1>
    <p>%s</p>
  </main>
</body>
</html>`, html.EscapeString(title), heading, body)
}

func desktopOAuthHTTPHandler(oauthCoord *desktopOAuthCoordinator, verifyCSRF func(string) bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/_desktop/remotes/oauth/start":
			if r.Method != http.MethodPost {
				http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
				return
			}
			if !verifyDesktopSameOriginAndCSRF(r, verifyCSRF) {
				http.Error(w, "forbidden: invalid origin or csrf token", http.StatusForbidden)
				return
			}
			if oauthCoord == nil {
				writeDesktopProblem(w, http.StatusServiceUnavailable, "Service Unavailable", "Desktop OAuth bridge is unavailable.")
				return
			}
			var body struct {
				Name      string `json:"name"`
				ServerURL string `json:"server_url"`
			}
			if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16*1024)).Decode(&body); err != nil {
				writeDesktopProblem(w, http.StatusBadRequest, "Bad Request", "Invalid JSON payload.")
				return
			}
			st, err := oauthCoord.Start(r.Context(), body.Name, body.ServerURL)
			if err != nil {
				var roErr *server.RemoteOAuthError
				if errors.As(err, &roErr) {
					writeDesktopProblem(w, roErr.Status, roErr.Title, roErr.Detail)
					return
				}
				writeDesktopProblem(w, http.StatusBadGateway, "Bad Gateway", err.Error())
				return
			}
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.Header().Set("Cache-Control", "no-store")
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(st)

		case "/_desktop/remotes/oauth/status":
			if r.Method != http.MethodGet {
				http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
				return
			}
			if !verifyDesktopSameOriginOnly(r) {
				http.Error(w, "forbidden: invalid origin", http.StatusForbidden)
				return
			}
			if oauthCoord == nil {
				writeDesktopProblem(w, http.StatusServiceUnavailable, "Service Unavailable", "Desktop OAuth bridge is unavailable.")
				return
			}
			flowID := strings.TrimSpace(r.URL.Query().Get("id"))
			st, ok := oauthCoord.Status(flowID)
			if !ok {
				writeDesktopProblem(w, http.StatusNotFound, "Not Found", "OAuth connection flow not found.")
				return
			}
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.Header().Set("Cache-Control", "no-store")
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(st)

		case "/_desktop/remotes/oauth/cancel":
			if r.Method != http.MethodPost {
				http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
				return
			}
			if !verifyDesktopSameOriginAndCSRF(r, verifyCSRF) {
				http.Error(w, "forbidden: invalid origin or csrf token", http.StatusForbidden)
				return
			}
			if oauthCoord == nil {
				writeDesktopProblem(w, http.StatusServiceUnavailable, "Service Unavailable", "Desktop OAuth bridge is unavailable.")
				return
			}
			var body struct {
				FlowID string `json:"flow_id"`
			}
			if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4*1024)).Decode(&body); err != nil {
				writeDesktopProblem(w, http.StatusBadRequest, "Bad Request", "Invalid JSON payload.")
				return
			}
			cancelled := oauthCoord.Cancel(strings.TrimSpace(body.FlowID))
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.Header().Set("Cache-Control", "no-store")
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(map[string]any{"cancelled": cancelled})
		}
	}
}

func writeDesktopProblem(w http.ResponseWriter, status int, title, detail string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"status": status,
		"title":  title,
		"detail": detail,
	})
}
