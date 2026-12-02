package server

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"git.packden.us/crueber/metis/internal/store"
	"golang.org/x/crypto/chacha20poly1305"
)

var (
	errRemoteSSRFBlocked = errors.New("federation: remote URL points to disallowed private or loopback network")
	errRemoteBadURL      = errors.New("federation: invalid remote server URL")
)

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
	trimmed := strings.TrimRight(strings.TrimSpace(raw), "/")
	u, err := url.Parse(trimmed)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return "", errRemoteBadURL
	}
	host := strings.TrimSpace(u.Hostname())
	if host == "" {
		return "", errRemoteBadURL
	}
	if u.Scheme == "http" && !allowPrivate && !isLoopbackHostName(host) {
		return "", fmt.Errorf("%w: https:// required for non-loopback hosts", errRemoteBadURL)
	}
	if !allowPrivate {
		if isDisallowedFederationHost(host) {
			return "", errRemoteSSRFBlocked
		}
		if lookupIP != nil {
			if ips, err := lookupIP(host); err == nil {
				for _, ip := range ips {
					if isPrivateOrSpecialIP(ip) {
						return "", errRemoteSSRFBlocked
					}
				}
			}
		}
	}
	return u.Scheme + "://" + u.Host + strings.TrimRight(u.Path, "/"), nil
}

func isLoopbackHostName(host string) bool {
	h := strings.Trim(strings.ToLower(host), "[]")
	if h == "localhost" || strings.HasSuffix(h, ".localhost") {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

func isDisallowedFederationHost(host string) bool {
	if isLoopbackHostName(host) {
		return true
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	if ip != nil {
		return isPrivateOrSpecialIP(ip)
	}
	return strings.EqualFold(host, "metadata.google.internal")
}

func isPrivateOrSpecialIP(ip net.IP) bool {
	if ip == nil {
		return true
	}
	return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified()
}

func federationHTTPClient() *http.Client {
	return &http.Client{
		Timeout: 15 * time.Second,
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

	form := url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {refreshTok},
		"client_id":     {rc.ClientID},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(rc.ServerURL, "/")+"/oauth/token", strings.NewReader(form.Encode()))
	if err != nil {
		return accessTok, nil
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, err := federationHTTPClient().Do(req)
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
