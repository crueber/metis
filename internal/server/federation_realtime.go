package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/coder/websocket"

	"git.packden.us/crueber/metis/internal/auth"
	"git.packden.us/crueber/metis/internal/realtime"
	"git.packden.us/crueber/metis/internal/store"
)

const remoteWSReadLimit = 64 * 1024

// DialRemoteWSForUser opens an authenticated WebSocket connection to a remote federated
// Metis server on behalf of userID by minting a single-use upstream /api/v1/ws-ticket
// and upgrading /api/v1/ws with the metis.v1 subprotocol.
func (s *Server) DialRemoteWSForUser(ctx context.Context, userID, connID, workspaceID string, since int64) (*websocket.Conn, error) {
	if s == nil || s.deps.Store == nil {
		return nil, errors.New("server store unavailable")
	}
	rc, err := s.deps.Store.GetRemoteConnection(ctx, userID, strings.TrimSpace(connID))
	if err != nil {
		return nil, err
	}
	target, err := resolveAndValidateRemoteURL(rc.ServerURL, s.deps.Config.FederationAllowPrivateNetwork)
	if err != nil {
		return nil, err
	}
	normBase := target.NormURL
	tok, err := s.ensureValidRemoteToken(ctx, rc)
	if err != nil || tok == "" {
		return nil, errors.New("missing or invalid remote credentials")
	}

	origin := realtime.NormalizeOrigin(normBase)
	if origin == "" {
		origin = normBase
	}

	var ticketReqBody []byte
	if wsID := strings.TrimSpace(workspaceID); wsID != "" {
		ticketReqBody, _ = json.Marshal(map[string]string{"workspace_id": wsID})
	} else {
		ticketReqBody = []byte("{}")
	}

	// #nosec G704 -- normBase is validated by validateRemoteServerURL
	tReq, err := http.NewRequestWithContext(ctx, http.MethodPost, normBase+"/api/v1/ws-ticket", bytes.NewReader(ticketReqBody))
	if err != nil {
		return nil, fmt.Errorf("build remote ws-ticket request: %w", err)
	}
	tReq.Header.Set("Authorization", "Bearer "+tok)
	tReq.Header.Set("Origin", origin)
	tReq.Header.Set("Content-Type", "application/json")
	tReq.Header.Set("Accept", "application/json")

	// #nosec G704 -- normBase is validated by resolveAndValidateRemoteURL and redirects are disabled
	httpClient := federationHTTPClientForTarget(target)
	tResp, err := httpClient.Do(tReq)
	if err != nil {
		return nil, fmt.Errorf("request remote ws-ticket: %w", err)
	}
	defer tResp.Body.Close()

	rawTicketBody, err := io.ReadAll(io.LimitReader(tResp.Body, 64*1024))
	if err != nil {
		return nil, fmt.Errorf("read remote ws-ticket response: %w", err)
	}
	if tResp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("remote ws-ticket failed with HTTP %d", tResp.StatusCode)
	}
	var ticketPayload struct {
		Ticket string `json:"ticket"`
	}
	if err := json.Unmarshal(rawTicketBody, &ticketPayload); err != nil || ticketPayload.Ticket == "" {
		return nil, errors.New("remote ws-ticket response missing ticket")
	}

	wsBase := normBase
	switch {
	case strings.HasPrefix(wsBase, "https://"):
		wsBase = "wss://" + strings.TrimPrefix(wsBase, "https://")
	case strings.HasPrefix(wsBase, "http://"):
		wsBase = "ws://" + strings.TrimPrefix(wsBase, "http://")
	default:
		return nil, errRemoteBadURL
	}
	if since < 0 {
		since = 0
	}
	wsURL := wsBase + "/api/v1/ws?ticket=" + url.QueryEscape(ticketPayload.Ticket) + "&since=" + strconv.FormatInt(since, 10)

	wsConn, resp, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		Subprotocols:    []string{realtime.Subprotocol},
		HTTPHeader:      http.Header{"Origin": []string{origin}},
		HTTPClient:      federationWSHTTPClientForTarget(target),
		CompressionMode: websocket.CompressionContextTakeover,
	})
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	if err != nil {
		return nil, fmt.Errorf("dial remote ws: %w", err)
	}
	if wsConn.Subprotocol() != realtime.Subprotocol {
		_ = wsConn.Close(websocket.StatusPolicyViolation, "missing metis.v1 subprotocol")
		return nil, errors.New("remote server did not negotiate metis.v1 subprotocol")
	}
	wsConn.SetReadLimit(remoteWSReadLimit)
	return wsConn, nil
}

func (s *Server) isRemoteWSOriginAllowed(r *http.Request, origin string) bool {
	if origin == "" {
		return s.deps.Config.BaseURL == ""
	}
	norm := realtime.NormalizeOrigin(origin)
	if norm == "" {
		return false
	}
	if base := realtime.NormalizeOrigin(s.effectiveBaseURL(r)); base != "" && norm == base {
		return true
	}
	if r.Host != "" {
		hostLower := strings.ToLower(r.Host)
		if norm == "https://"+hostLower || norm == "http://"+hostLower {
			return true
		}
	}
	return false
}

func offersWSSubprotocol(headerVal, want string) bool {
	for _, p := range strings.Split(headerVal, ",") {
		if strings.TrimSpace(p) == want {
			return true
		}
	}
	return false
}

func (s *Server) handleRemoteWSProxy(w http.ResponseWriter, r *http.Request, p auth.Principal, connID string) {
	if !s.isRemoteWSOriginAllowed(r, strings.TrimSpace(r.Header.Get("Origin"))) {
		http.Error(w, "origin not allowed", http.StatusForbidden)
		return
	}
	if !offersWSSubprotocol(r.Header.Get("Sec-WebSocket-Protocol"), realtime.Subprotocol) {
		http.Error(w, "missing required subprotocol metis.v1", http.StatusBadRequest)
		return
	}

	wsID := strings.TrimSpace(r.URL.Query().Get("workspace_id"))
	var since int64
	if rawSince := strings.TrimSpace(r.URL.Query().Get("since")); rawSince != "" {
		if parsed, err := strconv.ParseInt(rawSince, 10, 64); err == nil && parsed > 0 {
			since = parsed
		}
	}

	dialCtx, dialCancel := context.WithTimeout(r.Context(), 15*time.Second)
	upConn, err := s.DialRemoteWSForUser(dialCtx, p.UserID, connID, wsID, since)
	dialCancel()
	if err != nil {
		switch {
		case errors.Is(err, store.ErrNotFound):
			s.writeErrorResponse(w, r, http.StatusNotFound, "not_found", "Not Found", "Remote connection not found.", false)
		case errors.Is(err, errRemoteSSRFBlocked):
			s.writeErrorResponse(w, r, http.StatusForbidden, "forbidden", "Forbidden", "Remote server URL rejected by SSRF policy.", false)
		case errors.Is(err, errRemoteBadURL):
			s.writeErrorResponse(w, r, http.StatusBadRequest, "bad_request", "Bad Request", "Invalid remote server URL.", false)
		default:
			s.writeErrorResponse(w, r, http.StatusBadGateway, "bad_gateway", "Bad Gateway", "Unable to establish remote realtime stream.", true)
		}
		return
	}

	downConn, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		Subprotocols:       []string{realtime.Subprotocol},
		CompressionMode:    websocket.CompressionContextTakeover,
		InsecureSkipVerify: true, // Origin explicitly verified by isRemoteWSOriginAllowed above
	})
	if err != nil {
		_ = upConn.Close(websocket.StatusGoingAway, "downstream accept failed")
		return
	}
	if downConn.Subprotocol() != realtime.Subprotocol {
		_ = downConn.Close(websocket.StatusPolicyViolation, "missing metis.v1 subprotocol")
		_ = upConn.Close(websocket.StatusNormalClosure, "")
		return
	}
	downConn.SetReadLimit(remoteWSReadLimit)

	pumpCtx, cancel := context.WithCancel(context.Background())
	defer cancel()

	pingDone := make(chan struct{})
	go func() {
		defer close(pingDone)
		ticker := time.NewTicker(realtime.DefaultHeartbeat)
		defer ticker.Stop()
		missed := 0
		for {
			select {
			case <-pumpCtx.Done():
				return
			case <-ticker.C:
				pctx, pcancel := context.WithTimeout(pumpCtx, realtime.DefaultWriteTimeout)
				perr := downConn.Ping(pctx)
				pcancel()
				if perr != nil {
					missed++
					if missed >= 2 {
						cancel()
						return
					}
				} else {
					missed = 0
				}
			}
		}
	}()

	errCh := make(chan struct{}, 2)
	pump := func(dst, src *websocket.Conn) {
		defer func() {
			cancel()
			errCh <- struct{}{}
		}()
		for {
			msgType, payload, rerr := src.Read(pumpCtx)
			if rerr != nil {
				return
			}
			wctx, wcancel := context.WithTimeout(pumpCtx, 10*time.Second)
			werr := dst.Write(wctx, msgType, payload)
			wcancel()
			if werr != nil {
				return
			}
		}
	}

	go pump(upConn, downConn)
	go pump(downConn, upConn)

	<-errCh
	cancel()
	_ = upConn.Close(websocket.StatusNormalClosure, "")
	_ = downConn.Close(websocket.StatusNormalClosure, "")
	<-errCh
	<-pingDone
}
