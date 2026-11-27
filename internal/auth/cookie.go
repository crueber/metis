package auth

import (
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	SessionCookieName = "__Host-metis_session"
	CSRFCookieName    = "__Host-metis_csrf"
)

// IsLoopbackHost reports whether host (with optional port) refers to loopback.
func IsLoopbackHost(host string) bool {
	if host == "" {
		return false
	}
	h := host
	if parsedHost, _, err := net.SplitHostPort(host); err == nil {
		h = parsedHost
	}
	h = strings.TrimPrefix(h, "[")
	h = strings.TrimSuffix(h, "]")
	if strings.EqualFold(h, "localhost") {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

// ShouldUseSecureCookie returns true in all cases except when dev=true AND the request/baseURL is loopback.
func ShouldUseSecureCookie(r *http.Request, baseURL string, dev bool) bool {
	if !dev {
		return true
	}
	if r != nil && IsLoopbackHost(r.Host) {
		return false
	}
	if baseURL != "" {
		if u, err := url.Parse(baseURL); err == nil && IsLoopbackHost(u.Host) {
			return false
		}
	}
	return true
}

// BuildSessionCookie creates a __Host-metis_session cookie with Secure, HttpOnly, SameSite=Lax, Path=/.
// Secure is relaxed ONLY when dev=true on loopback.
func BuildSessionCookie(r *http.Request, token string, maxAgeSeconds int, baseURL string, dev bool) *http.Cookie {
	return &http.Cookie{
		Name:     SessionCookieName,
		Value:    token,
		Path:     "/",
		MaxAge:   maxAgeSeconds,
		Secure:   ShouldUseSecureCookie(r, baseURL, dev),
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	}
}

// ClearSessionCookie returns an expired __Host-metis_session cookie to clear the client's session.
func ClearSessionCookie(r *http.Request, baseURL string, dev bool) *http.Cookie {
	return &http.Cookie{
		Name:     SessionCookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		Expires:  time.Unix(0, 0).UTC(),
		Secure:   ShouldUseSecureCookie(r, baseURL, dev),
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	}
}

// BuildCSRFCookie creates the readable double-submit __Host-metis_csrf cookie (HttpOnly=false).
func BuildCSRFCookie(r *http.Request, token string, maxAgeSeconds int, baseURL string, dev bool) *http.Cookie {
	return &http.Cookie{
		Name:     CSRFCookieName,
		Value:    token,
		Path:     "/",
		MaxAge:   maxAgeSeconds,
		Secure:   ShouldUseSecureCookie(r, baseURL, dev),
		HttpOnly: false,
		SameSite: http.SameSiteLaxMode,
	}
}

// ClearCSRFCookie returns an expired __Host-metis_csrf cookie.
func ClearCSRFCookie(r *http.Request, baseURL string, dev bool) *http.Cookie {
	return &http.Cookie{
		Name:     CSRFCookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		Expires:  time.Unix(0, 0).UTC(),
		Secure:   ShouldUseSecureCookie(r, baseURL, dev),
		HttpOnly: false,
		SameSite: http.SameSiteLaxMode,
	}
}
