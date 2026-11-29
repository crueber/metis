package auth

import (
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	SessionCookieName    = "__Host-metis_session"
	CSRFCookieName       = "__Host-metis_csrf"
	DevSessionCookieName = "metis_session"
	DevCSRFCookieName    = "metis_csrf"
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

// SessionCookieNameFor returns __Host-metis_session in secure contexts, or metis_session on dev HTTP loopback.
func SessionCookieNameFor(r *http.Request, baseURL string, dev bool) string {
	if ShouldUseSecureCookie(r, baseURL, dev) {
		return SessionCookieName
	}
	return DevSessionCookieName
}

// CSRFCookieNameFor returns __Host-metis_csrf in secure contexts, or metis_csrf on dev HTTP loopback.
func CSRFCookieNameFor(r *http.Request, baseURL string, dev bool) string {
	if ShouldUseSecureCookie(r, baseURL, dev) {
		return CSRFCookieName
	}
	return DevCSRFCookieName
}

// BuildSessionCookie creates a __Host-metis_session cookie with Secure, HttpOnly, SameSite=Lax, Path=/.
// When dev=true on loopback, Secure is relaxed and the non-__Host- name metis_session is used so browsers accept it over HTTP.
func BuildSessionCookie(r *http.Request, token string, maxAgeSeconds int, baseURL string, dev bool) *http.Cookie {
	secure := ShouldUseSecureCookie(r, baseURL, dev)
	name := SessionCookieName
	if !secure {
		name = DevSessionCookieName
	}
	// #nosec G124 -- Secure computed per request; HttpOnly and SameSite=Lax set explicitly
	return &http.Cookie{
		Name:     name,
		Value:    token,
		Path:     "/",
		MaxAge:   maxAgeSeconds,
		Secure:   secure,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	}
}

// ClearSessionCookie returns an expired session cookie matching BuildSessionCookie attributes.
func ClearSessionCookie(r *http.Request, baseURL string, dev bool) *http.Cookie {
	secure := ShouldUseSecureCookie(r, baseURL, dev)
	name := SessionCookieName
	if !secure {
		name = DevSessionCookieName
	}
	// #nosec G124 -- Secure computed per request; HttpOnly and SameSite=Lax set explicitly
	return &http.Cookie{
		Name:     name,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		Expires:  time.Unix(0, 0).UTC(),
		Secure:   secure,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	}
}

// BuildCSRFCookie creates the readable double-submit CSRF cookie (HttpOnly=false).
// Uses __Host-metis_csrf when Secure=true, or metis_csrf when dev=true on HTTP loopback.
func BuildCSRFCookie(r *http.Request, token string, maxAgeSeconds int, baseURL string, dev bool) *http.Cookie {
	secure := ShouldUseSecureCookie(r, baseURL, dev)
	name := CSRFCookieName
	if !secure {
		name = DevCSRFCookieName
	}
	// #nosec G124 -- JS-readable double-submit CSRF token; Secure computed, SameSite=Lax set
	return &http.Cookie{
		Name:     name,
		Value:    token,
		Path:     "/",
		MaxAge:   maxAgeSeconds,
		Secure:   secure,
		HttpOnly: false,
		SameSite: http.SameSiteLaxMode,
	}
}

// ClearCSRFCookie returns an expired CSRF cookie matching BuildCSRFCookie attributes.
func ClearCSRFCookie(r *http.Request, baseURL string, dev bool) *http.Cookie {
	secure := ShouldUseSecureCookie(r, baseURL, dev)
	name := CSRFCookieName
	if !secure {
		name = DevCSRFCookieName
	}
	// #nosec G124 -- JS-readable double-submit CSRF token; Secure computed, SameSite=Lax set
	return &http.Cookie{
		Name:     name,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		Expires:  time.Unix(0, 0).UTC(),
		Secure:   secure,
		HttpOnly: false,
		SameSite: http.SameSiteLaxMode,
	}
}
