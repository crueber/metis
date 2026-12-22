package server

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"html"
	"io"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"git.packden.us/crueber/metis/internal/acl"
	"git.packden.us/crueber/metis/internal/auth"
	"git.packden.us/crueber/metis/internal/oidc"
)

const (
	maxBookmarkURLLen        = 2048
	maxBookmarkBodyBytes     = 2 << 20 // 2 MiB body cap per 08 §5.5
	maxBookmarkHeadScanBytes = 64 << 10
	bookmarkFetchTimeout     = 5 * time.Second
	maxBookmarkTitleRunes    = 200
	maxBookmarkDescRunes     = 400
	maxBookmarkSiteNameRunes = 80
	bookmarkUserAgent        = "Metis-Bookmark-Unfurl/1.0"
)

var (
	errBookmarkBadURL       = errors.New("bookmark: invalid URL")
	errBookmarkUnfurlFailed = errors.New("bookmark: metadata fetch failed")

	// Package-private hooks used only by unit tests; never exposed as config flags.
	bookmarkLookupIP    func(ctx context.Context, host string) ([]net.IP, error)
	bookmarkBaseDialCtx func(ctx context.Context, network, addr string) (net.Conn, error)
)

type bookmarkUnfurlResponse struct {
	URL         string `json:"url"`
	Title       string `json:"title"`
	Description string `json:"description"`
	SiteName    string `json:"site_name"`
	Unfurled    bool   `json:"unfurled"`
}

func (s *Server) handleAPIBookmarkUnfurl(w http.ResponseWriter, r *http.Request) {
	if !s.requireCSRF(w, r) {
		return
	}
	p, _ := auth.PrincipalFromContext(r.Context())
	if !p.IsStandalone {
		caller, err := s.deps.Store.GetUserByID(r.Context(), p.UserID)
		if err != nil {
			writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to verify caller permissions.", true, nil)
			return
		}
		isInstanceAdmin := caller.OIDCIssuer != nil && caller.OIDCTier == oidc.TierAdmin && caller.IsInstanceAdmin
		if (caller.OIDCTier == oidc.TierGuest || p.OIDCTier == oidc.TierGuest) && !isInstanceAdmin {
			writeProblem(w, r, http.StatusForbidden, "forbidden", "Forbidden", "Guests cannot unfurl external bookmarks.", false, nil)
			return
		}
		if !isInstanceAdmin {
			workspaces, err := s.deps.Store.ListUserWorkspaces(r.Context(), p.UserID)
			if err != nil {
				writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to verify workspace membership.", true, nil)
				return
			}
			hasMemberRole := false
			for _, ws := range workspaces {
				mem, merr := s.deps.Store.GetWorkspaceMembership(r.Context(), ws.ID, p.UserID)
				if merr == nil && mem.Role != string(acl.RoleGuest) {
					hasMemberRole = true
					break
				}
			}
			if !hasMemberRole {
				writeProblem(w, r, http.StatusForbidden, "forbidden", "Forbidden", "Workspace membership required to unfurl bookmarks.", false, nil)
				return
			}
		}
	}

	rateKey := p.UserID
	if rateKey == "" {
		rateKey = p.SessionID
	}
	if allowed, retryAfter := s.deps.Auth.Limiter().Allow(auth.PolicySearch, rateKey); !allowed {
		s.writeRateLimited(w, r, retryAfter, "error", nil)
		return
	}

	raw, ok := s.readLimitedJSON(w, r)
	if !ok {
		return
	}
	var body struct {
		URL string `json:"url"`
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		writeProblem(w, r, http.StatusUnprocessableEntity, "validation_failed", "Validation Failed", "A valid http or https URL is required.", false, []FieldError{{Field: "url", Code: "required"}})
		return
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		writeProblem(w, r, http.StatusBadRequest, "bad_request", "Bad Request", "Invalid JSON payload.", false, nil)
		return
	}

	parsedURL, fieldCode, msg := parseBookmarkURL(body.URL)
	if fieldCode != "" {
		writeProblem(w, r, http.StatusUnprocessableEntity, "validation_failed", "Validation Failed", msg, false, []FieldError{{Field: "url", Code: fieldCode}})
		return
	}

	res := unfurlBookmark(r.Context(), parsedURL)
	writeJSON(w, http.StatusOK, res)
}

func parseBookmarkURL(raw string) (*url.URL, string, string) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, "required", "A valid http or https URL is required."
	}
	if len(trimmed) > maxBookmarkURLLen {
		return nil, "max_length", "Bookmark URL must be 2048 characters or fewer."
	}
	for _, r := range trimmed {
		if r < 0x20 || r == 0x7f || unicode.IsSpace(r) {
			return nil, "invalid", "Bookmark URL must not contain whitespace or control characters."
		}
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return nil, "invalid", "Bookmark URL is malformed."
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return nil, "invalid", "Bookmark URL must use http or https."
	}
	if u.User != nil {
		return nil, "invalid", "Bookmark URL must not include userinfo."
	}
	host := strings.TrimSpace(u.Hostname())
	if host == "" || strings.Contains(host, "%") || strings.Contains(host, "\\") {
		return nil, "invalid", "Bookmark URL must include a valid hostname."
	}
	if port := u.Port(); port != "" {
		p, perr := strconv.Atoi(port)
		if perr != nil || p < 1 || p > 65535 {
			return nil, "invalid", "Bookmark URL port is invalid."
		}
	}
	u.Scheme = scheme
	return u, "", ""
}

func bookmarkFallback(normURL, host string) bookmarkUnfurlResponse {
	return bookmarkUnfurlResponse{
		URL:         normURL,
		Title:       trimRunes(host, maxBookmarkTitleRunes),
		Description: "",
		SiteName:    trimRunes(host, maxBookmarkSiteNameRunes),
		Unfurled:    false,
	}
}

func isDisallowedBookmarkHost(host string) bool {
	h := strings.TrimSuffix(strings.Trim(strings.ToLower(host), "[]"), ".")
	if h == "" {
		return true
	}
	return isDisallowedFederationHost(h)
}

// resolveBookmarkTarget validates the destination host and resolves DNS once,
// unconditionally blocking loopback, private, link-local, metadata, multicast,
// unspecified, ULA, CGNAT, and reserved addresses (08 §5.5).
func resolveBookmarkTarget(ctx context.Context, u *url.URL, lookup func(context.Context, string) ([]net.IP, error)) (validatedRemoteTarget, error) {
	if u == nil {
		return validatedRemoteTarget{}, errBookmarkBadURL
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return validatedRemoteTarget{}, errBookmarkBadURL
	}
	strippedHost := strings.Trim(strings.TrimSpace(u.Hostname()), "[]")
	if strippedHost == "" || strings.Contains(strippedHost, "%") {
		return validatedRemoteTarget{}, errBookmarkBadURL
	}
	port := u.Port()
	if port == "" {
		if scheme == "https" {
			port = "443"
		} else {
			port = "80"
		}
	}

	var pinned []netip.Addr
	if ipAddr, err := netip.ParseAddr(strippedHost); err == nil {
		unmapped := ipAddr.Unmap()
		if isPrivateOrSpecialAddr(unmapped) {
			return validatedRemoteTarget{}, errRemoteSSRFBlocked
		}
		pinned = []netip.Addr{unmapped}
	} else {
		if isDisallowedBookmarkHost(strippedHost) {
			return validatedRemoteTarget{}, errRemoteSSRFBlocked
		}
		if lookup == nil {
			lookup = func(lctx context.Context, host string) ([]net.IP, error) {
				return net.DefaultResolver.LookupIP(lctx, "ip", host)
			}
		}
		ips, lerr := lookup(ctx, strippedHost)
		if lerr != nil || len(ips) == 0 {
			return validatedRemoteTarget{}, errBookmarkUnfurlFailed
		}
		seen := make(map[netip.Addr]bool, len(ips))
		for _, ip := range ips {
			addr, ok := netip.AddrFromSlice(ip)
			if !ok || !addr.IsValid() {
				return validatedRemoteTarget{}, errRemoteSSRFBlocked
			}
			addr = addr.Unmap()
			if isPrivateOrSpecialAddr(addr) {
				return validatedRemoteTarget{}, errRemoteSSRFBlocked
			}
			if !seen[addr] {
				seen[addr] = true
				pinned = append(pinned, addr)
			}
		}
		if len(pinned) == 0 {
			return validatedRemoteTarget{}, errBookmarkUnfurlFailed
		}
	}

	return validatedRemoteTarget{
		NormURL:     u.String(),
		Scheme:      scheme,
		Host:        strippedHost,
		Port:        port,
		PinnedAddrs: pinned,
	}, nil
}

func newBookmarkHTTPClient(target validatedRemoteTarget, baseDial func(context.Context, string, string) (net.Conn, error)) *http.Client {
	if baseDial == nil {
		dialer := &net.Dialer{
			Timeout: bookmarkFetchTimeout,
		}
		baseDial = dialer.DialContext
	}
	tr := &http.Transport{
		Proxy:             nil,
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			reqHost, reqPort, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, errBookmarkBadURL
			}
			if !strings.EqualFold(strings.Trim(reqHost, "[]"), target.Host) || reqPort != target.Port {
				return nil, errRemoteSSRFBlocked
			}
			var lastErr error
			for _, ip := range target.PinnedAddrs {
				conn, derr := baseDial(ctx, network, net.JoinHostPort(ip.String(), target.Port))
				if derr == nil {
					return conn, nil
				}
				lastErr = derr
			}
			if lastErr != nil {
				return nil, lastErr
			}
			return nil, errRemoteSSRFBlocked
		},
		TLSHandshakeTimeout:   bookmarkFetchTimeout,
		ResponseHeaderTimeout: bookmarkFetchTimeout,
		ExpectContinueTimeout: 1 * time.Second,
		TLSClientConfig: &tls.Config{
			MinVersion: tls.VersionTLS12,
			ServerName: target.Host,
		},
	}
	return &http.Client{
		Timeout:   bookmarkFetchTimeout,
		Transport: tr,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func unfurlBookmark(parentCtx context.Context, u *url.URL) bookmarkUnfurlResponse {
	normURL := u.String()
	host := u.Hostname()
	fallback := bookmarkFallback(normURL, host)

	ctx, cancel := context.WithTimeout(parentCtx, bookmarkFetchTimeout)
	defer cancel()

	target, err := resolveBookmarkTarget(ctx, u, bookmarkLookupIP)
	if err != nil {
		return fallback
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target.NormURL, nil)
	if err != nil {
		return fallback
	}
	req.Header.Set("Accept", "text/html,application/xhtml+xml")
	req.Header.Set("User-Agent", bookmarkUserAgent)

	client := newBookmarkHTTPClient(target, bookmarkBaseDialCtx)
	resp, err := client.Do(req)
	if err != nil {
		return fallback
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fallback
	}
	if !isHTMLContentType(resp.Header.Get("Content-Type")) {
		return fallback
	}

	bodyBytes, err := io.ReadAll(io.LimitReader(resp.Body, maxBookmarkBodyBytes))
	if err != nil && len(bodyBytes) == 0 {
		return fallback
	}

	title, desc, siteName := extractBookmarkMetadata(bodyBytes, host)
	return bookmarkUnfurlResponse{
		URL:         normURL,
		Title:       title,
		Description: desc,
		SiteName:    siteName,
		Unfurled:    true,
	}
}

func isHTMLContentType(raw string) bool {
	if strings.TrimSpace(raw) == "" {
		return false
	}
	mediaType, _, err := mime.ParseMediaType(raw)
	if err != nil {
		low := strings.ToLower(strings.TrimSpace(raw))
		return strings.HasPrefix(low, "text/html") || strings.HasPrefix(low, "application/xhtml+xml")
	}
	return mediaType == "text/html" || mediaType == "application/xhtml+xml"
}

func extractBookmarkMetadata(body []byte, host string) (title, description, siteName string) {
	if len(body) > maxBookmarkHeadScanBytes {
		body = body[:maxBookmarkHeadScanBytes]
	}
	head := extractHeadSlice(body)

	var (
		ogTitle  string
		titleTag string
		ogDesc   string
		metaDesc string
		ogSite   string
	)

	i := 0
	for i < len(head) {
		lt := bytes.IndexByte(head[i:], '<')
		if lt < 0 {
			break
		}
		i += lt
		if i+4 <= len(head) && bytes.Equal(head[i:i+4], []byte("<!--")) {
			endComment := bytes.Index(head[i+4:], []byte("-->"))
			if endComment < 0 {
				break
			}
			i = i + 4 + endComment + 3
			continue
		}
		tagEnd := findTagEnd(head, i+1)
		if tagEnd < 0 {
			break
		}
		tagContent := string(head[i+1 : tagEnd])
		i = tagEnd + 1

		name, rest := splitTagName(tagContent)
		switch name {
		case "/head", "body":
			i = len(head)
		case "script", "style":
			closeIdx := bookmarkIndexFold(head[i:], "</"+name)
			if closeIdx < 0 {
				i = len(head)
				continue
			}
			closeEnd := findTagEnd(head, i+closeIdx+len(name)+2)
			if closeEnd >= 0 {
				i = closeEnd + 1
			} else {
				i = len(head)
			}
		case "title":
			if titleTag != "" {
				continue
			}
			closeIdx := bookmarkIndexFold(head[i:], "</title")
			if closeIdx < 0 {
				continue
			}
			titleTag = string(head[i : i+closeIdx])
			closeEnd := findTagEnd(head, i+closeIdx+7)
			if closeEnd >= 0 {
				i = closeEnd + 1
			} else {
				i += closeIdx + 7
			}
		case "meta":
			attrs := parseHTMLAttrs(rest)
			key := strings.ToLower(strings.TrimSpace(attrs["property"]))
			if key == "" {
				key = strings.ToLower(strings.TrimSpace(attrs["name"]))
			}
			val := attrs["content"]
			switch key {
			case "og:title":
				if ogTitle == "" {
					ogTitle = val
				}
			case "og:description":
				if ogDesc == "" {
					ogDesc = val
				}
			case "description":
				if metaDesc == "" {
					metaDesc = val
				}
			case "og:site_name":
				if ogSite == "" {
					ogSite = val
				}
			}
		}
	}

	title = cleanMetaText(ogTitle, maxBookmarkTitleRunes)
	if title == "" {
		title = cleanMetaText(titleTag, maxBookmarkTitleRunes)
	}
	if title == "" {
		title = trimRunes(host, maxBookmarkTitleRunes)
	}

	description = cleanMetaText(ogDesc, maxBookmarkDescRunes)
	if description == "" {
		description = cleanMetaText(metaDesc, maxBookmarkDescRunes)
	}

	siteName = cleanMetaText(ogSite, maxBookmarkSiteNameRunes)
	if siteName == "" {
		siteName = trimRunes(host, maxBookmarkSiteNameRunes)
	}
	return title, description, siteName
}

func extractHeadSlice(doc []byte) []byte {
	start := bookmarkIndexFold(doc, "<head")
	if start >= 0 {
		gt := findTagEnd(doc, start+5)
		if gt >= 0 && gt+1 < len(doc) {
			rest := doc[gt+1:]
			if end := bookmarkIndexFold(rest, "</head"); end >= 0 {
				return rest[:end]
			}
			return rest
		}
	}
	return doc
}

func bookmarkIndexFold(haystack []byte, needleLower string) int {
	if len(needleLower) == 0 || len(haystack) < len(needleLower) {
		return -1
	}
	n := len(needleLower)
	for i := 0; i <= len(haystack)-n; i++ {
		if haystack[i]|0x20 != needleLower[0]|0x20 {
			continue
		}
		match := true
		for j := 0; j < n; j++ {
			b := haystack[i+j]
			if b >= 'A' && b <= 'Z' {
				b += 'a' - 'A'
			}
			if b != needleLower[j] {
				match = false
				break
			}
		}
		if match {
			return i
		}
	}
	return -1
}

func findTagEnd(s []byte, start int) int {
	var quote byte
	for i := start; i < len(s); i++ {
		c := s[i]
		if quote != 0 {
			if c == quote {
				quote = 0
			}
			continue
		}
		if c == '"' || c == '\'' {
			quote = c
			continue
		}
		if c == '>' {
			return i
		}
	}
	return -1
}

func splitTagName(content string) (string, string) {
	s := strings.TrimSpace(content)
	if s == "" {
		return "", ""
	}
	end := 0
	for end < len(s) && s[end] != ' ' && s[end] != '\t' && s[end] != '\n' && s[end] != '\r' && s[end] != '/' {
		end++
	}
	return strings.ToLower(s[:end]), s[end:]
}

func parseHTMLAttrs(s string) map[string]string {
	attrs := make(map[string]string)
	i := 0
	n := len(s)
	for i < n {
		for i < n && isBookmarkHTMLSpaceOrSlash(s[i]) {
			i++
		}
		if i >= n {
			break
		}
		nameStart := i
		for i < n && !isBookmarkHTMLSpaceOrSlash(s[i]) && s[i] != '=' {
			i++
		}
		name := strings.ToLower(s[nameStart:i])
		if name == "" {
			i++
			continue
		}
		for i < n && isBookmarkHTMLSpace(s[i]) {
			i++
		}
		if i >= n || s[i] != '=' {
			attrs[name] = ""
			continue
		}
		i++ // skip '='
		for i < n && isBookmarkHTMLSpace(s[i]) {
			i++
		}
		if i >= n {
			attrs[name] = ""
			break
		}
		var val string
		if s[i] == '"' || s[i] == '\'' {
			q := s[i]
			i++
			valStart := i
			for i < n && s[i] != q {
				i++
			}
			val = s[valStart:i]
			if i < n {
				i++
			}
		} else {
			valStart := i
			for i < n && !isBookmarkHTMLSpace(s[i]) {
				i++
			}
			val = s[valStart:i]
		}
		if _, exists := attrs[name]; !exists {
			attrs[name] = val
		}
	}
	return attrs
}

func isBookmarkHTMLSpace(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\r' || b == '\f'
}

func isBookmarkHTMLSpaceOrSlash(b byte) bool {
	return isBookmarkHTMLSpace(b) || b == '/'
}

func cleanMetaText(raw string, maxRunes int) string {
	if raw == "" {
		return ""
	}
	collapsed := strings.Join(strings.Fields(html.UnescapeString(raw)), " ")
	return trimRunes(collapsed, maxRunes)
}

func trimRunes(s string, maxRunes int) string {
	if maxRunes <= 0 || utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	count := 0
	for idx := range s {
		if count == maxRunes {
			return strings.TrimSpace(s[:idx])
		}
		count++
	}
	return s
}
