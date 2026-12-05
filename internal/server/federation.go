package server

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"git.packden.us/crueber/metis/internal/store"
	"golang.org/x/crypto/chacha20poly1305"
)

var (
	errRemoteSSRFBlocked = errors.New("federation: remote URL points to disallowed private or loopback network")
	errRemoteBadURL      = errors.New("federation: invalid remote server URL")

	disallowedRemotePrefixes = []netip.Prefix{
		netip.MustParsePrefix("0.0.0.0/8"),       // "This" network (RFC 1122)
		netip.MustParsePrefix("100.64.0.0/10"),   // Shared Address Space / CGNAT (RFC 6598)
		netip.MustParsePrefix("192.0.0.0/24"),    // IETF Protocol Assignments (RFC 6890)
		netip.MustParsePrefix("192.0.2.0/24"),    // TEST-NET-1 (RFC 5737)
		netip.MustParsePrefix("192.88.99.0/24"),  // 6to4 Relay Anycast (RFC 7526)
		netip.MustParsePrefix("198.18.0.0/15"),   // Benchmarking (RFC 2544)
		netip.MustParsePrefix("198.51.100.0/24"), // TEST-NET-2 (RFC 5737)
		netip.MustParsePrefix("203.0.113.0/24"),  // TEST-NET-3 (RFC 5737)
		netip.MustParsePrefix("224.0.0.0/4"),     // Multicast (RFC 5771)
		netip.MustParsePrefix("240.0.0.0/4"),     // Reserved / Limited broadcast (RFC 1112)
		netip.MustParsePrefix("::/96"),           // Deprecated IPv4-compatible IPv6
		netip.MustParsePrefix("64:ff9b::/96"),    // NAT64 well-known prefix (RFC 6052)
		netip.MustParsePrefix("64:ff9b:1::/48"),  // NAT64 local-use prefix (RFC 8215)
		netip.MustParsePrefix("100::/64"),        // Discard-Only (RFC 6666)
		netip.MustParsePrefix("2001::/32"),       // Teredo (RFC 4380)
		netip.MustParsePrefix("2001:2::/48"),     // Benchmarking (RFC 5180)
		netip.MustParsePrefix("2001:10::/28"),    // ORCHID (RFC 4843)
		netip.MustParsePrefix("2001:20::/28"),    // ORCHIDv2 (RFC 7343)
		netip.MustParsePrefix("2001:db8::/32"),   // Documentation (RFC 3849)
		netip.MustParsePrefix("2002::/16"),       // 6to4 (RFC 3056)
		netip.MustParsePrefix("fc00::/7"),        // IPv6 ULA (RFC 4193)
		netip.MustParsePrefix("fe80::/10"),       // Link-local (RFC 4291)
		netip.MustParsePrefix("ff00::/8"),        // Multicast (RFC 4291)
	}
)

type validatedRemoteTarget struct {
	NormURL     string
	Scheme      string
	Host        string
	Port        string
	PinnedAddrs []netip.Addr
}

func remoteConnCipherKey(secret []byte) []byte {
	h := sha256.New()
	h.Write([]byte("metis:remote_conn:v1:"))
	h.Write(secret)
	return h.Sum(nil)
}

func sealRemoteToken(secret []byte, plaintext string) ([]byte, error) {
	if plaintext == "" {
		return nil, nil
	}
	aead, err := chacha20poly1305.NewX(remoteConnCipherKey(secret))
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, chacha20poly1305.NonceSizeX)
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	return aead.Seal(nonce, nonce, []byte(plaintext), nil), nil
}

func openRemoteToken(secret []byte, ciphertext []byte) (string, error) {
	if len(ciphertext) == 0 {
		return "", nil
	}
	if len(ciphertext) < chacha20poly1305.NonceSizeX {
		return "", errors.New("federation: malformed encrypted token")
	}
	aead, err := chacha20poly1305.NewX(remoteConnCipherKey(secret))
	if err != nil {
		return "", err
	}
	nonce := ciphertext[:chacha20poly1305.NonceSizeX]
	plain, err := aead.Open(nil, nonce, ciphertext[chacha20poly1305.NonceSizeX:], nil)
	if err != nil {
		return "", err
	}
	return string(plain), nil
}

func validateRemoteServerURL(raw string, allowPrivate bool) (string, error) {
	return validateRemoteServerURLWithLookup(raw, allowPrivate, net.LookupIP)
}

func validateRemoteServerURLWithLookup(raw string, allowPrivate bool, lookupIP func(string) ([]net.IP, error)) (string, error) {
	target, err := resolveAndValidateRemoteURLWithLookup(raw, allowPrivate, lookupIP)
	if err != nil {
		return "", err
	}
	return target.NormURL, nil
}

func resolveAndValidateRemoteURL(raw string, allowPrivate bool) (validatedRemoteTarget, error) {
	return resolveAndValidateRemoteURLWithLookup(raw, allowPrivate, net.LookupIP)
}

func resolveAndValidateRemoteURLWithLookup(raw string, allowPrivate bool, lookupIP func(string) ([]net.IP, error)) (validatedRemoteTarget, error) {
	trimmed := strings.TrimRight(strings.TrimSpace(raw), "/")
	u, err := url.Parse(trimmed)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return validatedRemoteTarget{}, errRemoteBadURL
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return validatedRemoteTarget{}, errRemoteBadURL
	}
	host := strings.TrimSpace(u.Hostname())
	if host == "" || strings.Contains(host, "%") {
		return validatedRemoteTarget{}, errRemoteBadURL
	}
	port := u.Port()
	if port != "" {
		p, perr := strconv.Atoi(port)
		if perr != nil || p < 1 || p > 65535 {
			return validatedRemoteTarget{}, errRemoteBadURL
		}
	} else if scheme == "https" {
		port = "443"
	} else {
		port = "80"
	}

	var pinned []netip.Addr
	strippedHost := strings.Trim(host, "[]")
	if ipAddr, perr := netip.ParseAddr(strippedHost); perr == nil {
		unmapped := ipAddr.Unmap()
		if !allowPrivate && isPrivateOrSpecialAddr(unmapped) {
			return validatedRemoteTarget{}, errRemoteSSRFBlocked
		}
		if scheme == "http" && (!allowPrivate || !isLoopbackOrPrivateAddr(unmapped)) {
			return validatedRemoteTarget{}, fmt.Errorf("%w: https:// required for non-private hosts", errRemoteBadURL)
		}
		pinned = []netip.Addr{unmapped}
	} else {
		if !allowPrivate && isDisallowedFederationHost(host) {
			return validatedRemoteTarget{}, errRemoteSSRFBlocked
		}
		if scheme == "http" && !allowPrivate {
			return validatedRemoteTarget{}, fmt.Errorf("%w: https:// required for non-private hosts", errRemoteBadURL)
		}
		if lookupIP == nil {
			return validatedRemoteTarget{}, fmt.Errorf("%w: DNS resolver unavailable", errRemoteBadURL)
		}
		ips, lerr := lookupIP(host)
		if lerr != nil || len(ips) == 0 {
			return validatedRemoteTarget{}, fmt.Errorf("%w: DNS resolution failed", errRemoteBadURL)
		}
		seen := make(map[netip.Addr]bool, len(ips))
		for _, ip := range ips {
			addr, ok := netip.AddrFromSlice(ip)
			if !ok || !addr.IsValid() {
				return validatedRemoteTarget{}, errRemoteSSRFBlocked
			}
			addr = addr.Unmap()
			if !allowPrivate && isPrivateOrSpecialAddr(addr) {
				return validatedRemoteTarget{}, errRemoteSSRFBlocked
			}
			if scheme == "http" && !isLoopbackOrPrivateAddr(addr) {
				return validatedRemoteTarget{}, fmt.Errorf("%w: https:// required for non-private hosts", errRemoteBadURL)
			}
			if !seen[addr] {
				seen[addr] = true
				pinned = append(pinned, addr)
			}
		}
		if len(pinned) == 0 {
			return validatedRemoteTarget{}, errRemoteBadURL
		}
	}

	normURL := scheme + "://" + u.Host + strings.TrimRight(u.Path, "/")
	return validatedRemoteTarget{
		NormURL:     normURL,
		Scheme:      scheme,
		Host:        strippedHost,
		Port:        port,
		PinnedAddrs: pinned,
	}, nil
}

func isLoopbackHostName(host string) bool {
	h := strings.Trim(strings.ToLower(host), "[]")
	if h == "localhost" || strings.HasSuffix(h, ".localhost") {
		return true
	}
	addr, err := netip.ParseAddr(h)
	return err == nil && addr.Unmap().IsLoopback()
}

func isDisallowedFederationHost(host string) bool {
	if isLoopbackHostName(host) {
		return true
	}
	h := strings.Trim(strings.ToLower(host), "[]")
	if addr, err := netip.ParseAddr(h); err == nil {
		return isPrivateOrSpecialAddr(addr)
	}
	return h == "metadata.google.internal" || strings.HasSuffix(h, ".internal")
}

func isLoopbackOrPrivateAddr(addr netip.Addr) bool {
	if !addr.IsValid() || addr.Zone() != "" {
		return false
	}
	addr = addr.Unmap()
	return addr.IsLoopback() || addr.IsPrivate()
}

func isPrivateOrSpecialAddr(addr netip.Addr) bool {
	if !addr.IsValid() || addr.Zone() != "" {
		return true
	}
	addr = addr.Unmap()
	if !addr.IsGlobalUnicast() ||
		addr.IsLoopback() ||
		addr.IsPrivate() ||
		addr.IsLinkLocalUnicast() ||
		addr.IsLinkLocalMulticast() ||
		addr.IsInterfaceLocalMulticast() ||
		addr.IsMulticast() ||
		addr.IsUnspecified() {
		return true
	}
	for _, pfx := range disallowedRemotePrefixes {
		if pfx.Contains(addr) {
			return true
		}
	}
	return false
}

const maxFederationTransportPool = 64

type federationTransportPool struct {
	mu      sync.Mutex
	entries map[string]*http.Transport
	order   []string
}

var sharedFederationTransports = &federationTransportPool{
	entries: make(map[string]*http.Transport),
}

func federationTransportKey(target validatedRemoteTarget, isWebSocket bool) string {
	ips := make([]string, len(target.PinnedAddrs))
	for i, ip := range target.PinnedAddrs {
		ips[i] = ip.String()
	}
	slices.Sort(ips)
	return strings.ToLower(target.Host) + ":" + target.Port + "|" + strings.Join(ips, ",") + "|" + strconv.FormatBool(isWebSocket)
}

func (p *federationTransportPool) get(target validatedRemoteTarget, isWebSocket bool) *http.Transport {
	key := federationTransportKey(target, isWebSocket)
	p.mu.Lock()
	if tr, ok := p.entries[key]; ok {
		p.mu.Unlock()
		return tr
	}
	var evicted *http.Transport
	if len(p.entries) >= maxFederationTransportPool && len(p.order) > 0 {
		oldest := p.order[0]
		p.order = p.order[1:]
		evicted = p.entries[oldest]
		delete(p.entries, oldest)
	}
	tr := newPinnedFederationTransport(target, isWebSocket)
	p.entries[key] = tr
	p.order = append(p.order, key)
	p.mu.Unlock()
	if evicted != nil {
		evicted.CloseIdleConnections()
	}
	return tr
}

func newPinnedFederationTransport(target validatedRemoteTarget, isWebSocket bool) *http.Transport {
	dialer := &net.Dialer{
		Timeout:   10 * time.Second,
		KeepAlive: 30 * time.Second,
	}
	tr := &http.Transport{
		Proxy: nil,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			reqHost, reqPort, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, errRemoteBadURL
			}
			if !strings.EqualFold(strings.Trim(reqHost, "[]"), target.Host) || reqPort != target.Port {
				return nil, errRemoteSSRFBlocked
			}
			var lastErr error
			for _, ip := range target.PinnedAddrs {
				conn, derr := dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), target.Port))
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
		MaxIdleConns:          16,
		MaxIdleConnsPerHost:   8,
		IdleConnTimeout:       30 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
		TLSClientConfig: &tls.Config{
			MinVersion: tls.VersionTLS12,
			ServerName: target.Host,
		},
	}
	if isWebSocket {
		tr.ForceAttemptHTTP2 = false
		tr.TLSNextProto = make(map[string]func(string, *tls.Conn) http.RoundTripper)
	} else {
		tr.ForceAttemptHTTP2 = true
		tr.ResponseHeaderTimeout = 30 * time.Second
	}
	return tr
}

func federationHTTPClientForTarget(target validatedRemoteTarget) *http.Client {
	return federationHTTPClientWithTimeout(target, 15*time.Second)
}

func federationTransferHTTPClientForTarget(target validatedRemoteTarget) *http.Client {
	return federationHTTPClientWithTimeout(target, 5*time.Minute)
}

func federationHTTPClientWithTimeout(target validatedRemoteTarget, timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout:   timeout,
		Transport: sharedFederationTransports.get(target, false),
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func federationWSHTTPClientForTarget(target validatedRemoteTarget) *http.Client {
	return &http.Client{
		Timeout:   0,
		Transport: sharedFederationTransports.get(target, true),
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func (s *Server) ensureValidRemoteToken(ctx context.Context, rc store.RemoteConnection) (string, error) {
	accessTok, err := openRemoteToken(s.secretKey, rc.AccessTokenEnc)
	if err != nil {
		return "", err
	}
	now := s.nowFn().UTC()
	if rc.ExpiresAt == nil || rc.ExpiresAt.After(now.Add(60*time.Second)) {
		return accessTok, nil
	}
	refreshTok, err := openRemoteToken(s.secretKey, rc.RefreshTokenEnc)
	if err != nil || refreshTok == "" {
		return accessTok, nil
	}

	target, err := resolveAndValidateRemoteURL(rc.ServerURL, s.deps.Config.FederationAllowPrivateNetwork)
	if err != nil {
		return accessTok, nil
	}
	form := url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {refreshTok},
		"client_id":     {rc.ClientID},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target.NormURL+"/oauth/token", strings.NewReader(form.Encode()))
	if err != nil {
		return accessTok, nil
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	client := federationHTTPClientForTarget(target)
	resp, err := client.Do(req)
	if err != nil {
		return accessTok, nil
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return accessTok, nil
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return accessTok, nil
	}
	var tokResp struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		ExpiresIn    int64  `json:"expires_in"`
	}
	if err := json.Unmarshal(raw, &tokResp); err != nil || tokResp.AccessToken == "" {
		return accessTok, nil
	}

	newAccEnc, err := sealRemoteToken(s.secretKey, tokResp.AccessToken)
	if err != nil {
		return accessTok, nil
	}
	newRefEnc := rc.RefreshTokenEnc
	if tokResp.RefreshToken != "" {
		if enc, e := sealRemoteToken(s.secretKey, tokResp.RefreshToken); e == nil {
			newRefEnc = enc
		}
	}
	var expPtr *time.Time
	if tokResp.ExpiresIn > 0 {
		exp := now.Add(time.Duration(tokResp.ExpiresIn) * time.Second)
		expPtr = &exp
	}
	_ = s.deps.Store.UpdateRemoteConnectionTokens(ctx, rc.UserID, rc.ID, newAccEnc, newRefEnc, expPtr)
	return tokResp.AccessToken, nil
}
