package main

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"git.packden.us/crueber/metis/internal/app"
)

var remoteRealtimeBackoff = []time.Duration{
	1 * time.Second,
	2 * time.Second,
	4 * time.Second,
	8 * time.Second,
	15 * time.Second,
}

type desktopRemoteRealtimeBridge struct {
	dialFn func(ctx context.Context, connID, workspaceID string, since int64) (*websocket.Conn, error)
	emit   func(event string, payload any)

	lifecycleMu sync.Mutex
	mu          sync.Mutex
	closed      bool
	connID      string
	workspaceID string
	topics      []string
	since       int64
	epoch       string
	cancel      context.CancelFunc
	done        chan struct{}
	ws          *websocket.Conn
	subRetry    *time.Timer
	writeMu     sync.Mutex
}

func newDesktopRemoteRealtimeBridge(standaloneApp *app.App, emit func(event string, payload any)) *desktopRemoteRealtimeBridge {
	var dialFn func(ctx context.Context, connID, workspaceID string, since int64) (*websocket.Conn, error)
	if standaloneApp != nil {
		dialFn = standaloneApp.DialRemoteWS
	}
	return &desktopRemoteRealtimeBridge{
		dialFn: dialFn,
		emit:   emit,
	}
}

func normalizeRealtimeTopics(topics []string) []string {
	seen := make(map[string]bool, len(topics))
	out := make([]string, 0, len(topics))
	for _, t := range topics {
		t = strings.TrimSpace(t)
		if t == "" || seen[t] {
			continue
		}
		seen[t] = true
		out = append(out, t)
	}
	return out
}

func (b *desktopRemoteRealtimeBridge) stopActive() {
	b.mu.Lock()
	cancel := b.cancel
	ws := b.ws
	done := b.done
	if b.subRetry != nil {
		b.subRetry.Stop()
		b.subRetry = nil
	}
	b.connID = ""
	b.workspaceID = ""
	b.topics = nil
	b.since = 0
	b.epoch = ""
	b.cancel = nil
	b.ws = nil
	b.done = nil
	b.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if ws != nil {
		_ = ws.Close(websocket.StatusNormalClosure, "")
	}
	if done != nil {
		<-done
	}
}

func (b *desktopRemoteRealtimeBridge) Subscribe(connID, workspaceID string, topics []string, since int64, epoch string) {
	if b == nil {
		return
	}
	connID = strings.TrimSpace(connID)
	workspaceID = strings.TrimSpace(workspaceID)
	cleanTopics := normalizeRealtimeTopics(topics)
	if since < 0 {
		since = 0
	}
	epoch = strings.TrimSpace(epoch)

	b.lifecycleMu.Lock()
	defer b.lifecycleMu.Unlock()

	b.mu.Lock()
	if b.closed || b.dialFn == nil {
		b.mu.Unlock()
		return
	}
	b.mu.Unlock()

	if connID == "" || len(cleanTopics) == 0 {
		b.stopActive()
		return
	}

	b.mu.Lock()
	if b.connID == connID && b.workspaceID == workspaceID && b.cancel != nil {
		b.topics = cleanTopics
		if since > b.since {
			b.since = since
		}
		if epoch != "" {
			b.epoch = epoch
		}
		ws := b.ws
		curSince := b.since
		curEpoch := b.epoch
		topicsCopy := append([]string(nil), b.topics...)
		b.mu.Unlock()
		if ws != nil {
			b.sendSubFrame(ws, topicsCopy, curSince, curEpoch)
		}
		return
	}
	b.mu.Unlock()

	b.stopActive()

	loopCtx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})

	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		cancel()
		close(done)
		return
	}
	b.connID = connID
	b.workspaceID = workspaceID
	b.topics = cleanTopics
	b.since = since
	b.epoch = epoch
	b.cancel = cancel
	b.done = done
	b.mu.Unlock()

	go b.runLoop(loopCtx, done, connID, workspaceID)
}

func (b *desktopRemoteRealtimeBridge) Send(connID string, frame map[string]any) {
	if b == nil || len(frame) == 0 {
		return
	}
	connID = strings.TrimSpace(connID)
	if connID == "" {
		return
	}
	b.mu.Lock()
	if b.closed || b.connID != connID || b.ws == nil {
		b.mu.Unlock()
		return
	}
	ws := b.ws
	b.mu.Unlock()

	b.writeJSON(ws, frame)
}

func (b *desktopRemoteRealtimeBridge) Close() {
	if b == nil {
		return
	}
	b.lifecycleMu.Lock()
	defer b.lifecycleMu.Unlock()

	b.mu.Lock()
	b.closed = true
	b.mu.Unlock()

	b.stopActive()
}

func (b *desktopRemoteRealtimeBridge) sendSubFrame(ws *websocket.Conn, topics []string, since int64, epoch string) {
	if ws == nil || len(topics) == 0 {
		return
	}
	payload := map[string]any{
		"type":   "sub",
		"topics": topics,
		"since":  since,
	}
	if epoch != "" {
		payload["epoch"] = epoch
	}
	b.writeJSON(ws, payload)
}

func (b *desktopRemoteRealtimeBridge) writeJSON(ws *websocket.Conn, payload any) {
	raw, err := json.Marshal(payload)
	if err != nil || ws == nil {
		return
	}
	b.writeMu.Lock()
	defer b.writeMu.Unlock()
	wctx, wcancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer wcancel()
	_ = ws.Write(wctx, websocket.MessageText, raw)
}

func (b *desktopRemoteRealtimeBridge) runLoop(ctx context.Context, done chan struct{}, connID, workspaceID string) {
	defer close(done)

	attempt := 0
	for {
		if ctx.Err() != nil {
			return
		}

		b.mu.Lock()
		since := b.since
		b.mu.Unlock()

		dialCtx, dialCancel := context.WithTimeout(ctx, 15*time.Second)
		wsConn, err := b.dialFn(dialCtx, connID, workspaceID, since)
		dialCancel()
		if err != nil {
			if !b.sleepBackoff(ctx, attempt) {
				return
			}
			attempt++
			continue
		}

		attempt = 0
		b.mu.Lock()
		if ctx.Err() != nil || b.closed {
			b.mu.Unlock()
			_ = wsConn.Close(websocket.StatusNormalClosure, "")
			return
		}
		b.ws = wsConn
		b.mu.Unlock()

		for {
			if ctx.Err() != nil {
				break
			}
			msgType, payload, rerr := wsConn.Read(ctx)
			if rerr != nil {
				break
			}
			if msgType != websocket.MessageText {
				continue
			}
			var frame map[string]any
			if err := json.Unmarshal(payload, &frame); err != nil || frame == nil {
				continue
			}

			var subTopics []string
			var subSince int64
			var subEpoch string
			sendSubNow := false
			retrySub := false

			b.mu.Lock()
			typ, _ := frame["type"].(string)
			code, _ := frame["code"].(string)
			if typ == "hello" {
				if len(b.topics) > 0 {
					sendSubNow = true
					subTopics = append([]string(nil), b.topics...)
					subSince = b.since
					subEpoch = b.epoch
				}
				if ep, ok := frame["epoch"].(string); ok && ep != "" {
					b.epoch = ep
				}
			} else {
				if typ != "subscribed" {
					if seq, ok := frame["seq"].(float64); ok && int64(seq) > b.since {
						b.since = int64(seq)
					}
				}
				if ep, ok := frame["epoch"].(string); ok && ep != "" {
					b.epoch = ep
				}
				if typ == "subscribed" && b.subRetry != nil {
					b.subRetry.Stop()
					b.subRetry = nil
				} else if typ == "error" && code == "rate_limited" && len(b.topics) > 0 {
					retrySub = true
				}
			}
			b.mu.Unlock()

			if sendSubNow {
				b.sendSubFrame(wsConn, subTopics, subSince, subEpoch)
			} else if retrySub {
				b.scheduleSubRetry(ctx, wsConn)
			}
			if b.emit != nil {
				b.emit("metis:remote-realtime", map[string]any{
					"conn_id": connID,
					"frame":   frame,
				})
			}
		}

		b.mu.Lock()
		if b.ws == wsConn {
			b.ws = nil
		}
		b.mu.Unlock()
		_ = wsConn.Close(websocket.StatusNormalClosure, "")

		if !b.sleepBackoff(ctx, attempt) {
			return
		}
		attempt++
	}
}

func (b *desktopRemoteRealtimeBridge) scheduleSubRetry(ctx context.Context, targetWS *websocket.Conn) {
	b.mu.Lock()
	if b.closed || b.ws != targetWS || ctx.Err() != nil {
		b.mu.Unlock()
		return
	}
	if b.subRetry != nil {
		b.subRetry.Stop()
	}
	b.subRetry = time.AfterFunc(2100*time.Millisecond, func() {
		if ctx.Err() != nil {
			return
		}
		b.mu.Lock()
		if b.closed || b.ws != targetWS || len(b.topics) == 0 {
			b.mu.Unlock()
			return
		}
		topicsCopy := append([]string(nil), b.topics...)
		since := b.since
		epoch := b.epoch
		b.mu.Unlock()
		b.sendSubFrame(targetWS, topicsCopy, since, epoch)
	})
	b.mu.Unlock()
}

func (b *desktopRemoteRealtimeBridge) sleepBackoff(ctx context.Context, attempt int) bool {
	if ctx.Err() != nil {
		return false
	}
	idx := attempt
	if idx >= len(remoteRealtimeBackoff) {
		idx = len(remoteRealtimeBackoff) - 1
	}
	t := time.NewTimer(remoteRealtimeBackoff[idx])
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

func desktopRealtimeHTTPHandler(bridge *desktopRemoteRealtimeBridge, verifyCSRF func(string) bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if !verifyDesktopSameOriginAndCSRF(r, verifyCSRF) {
			http.Error(w, "forbidden: invalid origin or csrf token", http.StatusForbidden)
			return
		}
		if bridge == nil {
			writeDesktopProblem(w, http.StatusServiceUnavailable, "Service Unavailable", "Desktop realtime bridge is unavailable.")
			return
		}

		switch r.URL.Path {
		case "/_desktop/realtime/sub":
			var body struct {
				ConnID      string   `json:"conn_id"`
				WorkspaceID string   `json:"workspace_id"`
				Topics      []string `json:"topics"`
				Since       int64    `json:"since"`
				Epoch       string   `json:"epoch"`
			}
			if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16*1024)).Decode(&body); err != nil {
				writeDesktopProblem(w, http.StatusBadRequest, "Bad Request", "Invalid JSON payload.")
				return
			}
			bridge.Subscribe(body.ConnID, body.WorkspaceID, body.Topics, body.Since, body.Epoch)
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.Header().Set("Cache-Control", "no-store")
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})

		case "/_desktop/realtime/send":
			var body struct {
				ConnID string         `json:"conn_id"`
				Frame  map[string]any `json:"frame"`
			}
			if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8*1024)).Decode(&body); err != nil {
				writeDesktopProblem(w, http.StatusBadRequest, "Bad Request", "Invalid JSON payload.")
				return
			}
			bridge.Send(body.ConnID, body.Frame)
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.Header().Set("Cache-Control", "no-store")
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})

		default:
			http.NotFound(w, r)
		}
	}
}
