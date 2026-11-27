package auth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

const (
	CSRFHeaderName    = "X-CSRF-Token"
	CSRFFormFieldName = "csrf_token"
	csrfNonceBytes    = 32
)

var (
	ErrCSRFMissing        = errors.New("csrf token missing")
	ErrCSRFMismatch       = errors.New("csrf token mismatch")
	ErrCSRFInvalidBinding = errors.New("csrf token session binding invalid")
	ErrOriginInvalid      = errors.New("request origin or referer does not match configured base URL")
)

// IsSafeMethod reports whether the HTTP method is read-only/safe per RFC 9110.
func IsSafeMethod(method string) bool {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodOptions, http.MethodTrace:
		return true
	default:
		return false
	}
}

// GenerateCSRFToken produces a 32-byte random token bound to sessionID with HMAC-SHA256.
func GenerateCSRFToken(secretKey []byte, sessionID string) (string, error) {
	if len(secretKey) == 0 {
		return "", errors.New("csrf secret key is required")
	}
	nonce := make([]byte, csrfNonceBytes)
	if _, err := rand.Read(nonce); err != nil {
		return "", fmt.Errorf("generate csrf nonce: %w", err)
	}
	nonceStr := base64.RawURLEncoding.EncodeToString(nonce)
	mac := computeCSRFMAC(secretKey, sessionID, nonceStr)
	return nonceStr + "." + mac, nil
}

// VerifyCSRFTokenBinding verifies that token is well-formed and HMAC-bound to sessionID.
func VerifyCSRFTokenBinding(secretKey []byte, sessionID, token string) bool {
	if len(secretKey) == 0 || token == "" {
		return false
	}
	nonceStr, macStr, ok := strings.Cut(token, ".")
	if !ok || nonceStr == "" || macStr == "" {
		return false
	}
	nonceBytes, err := base64.RawURLEncoding.DecodeString(nonceStr)
	if err != nil || len(nonceBytes) != csrfNonceBytes {
		return false
	}
	expectedMAC := computeCSRFMAC(secretKey, sessionID, nonceStr)
	return hmac.Equal([]byte(macStr), []byte(expectedMAC))
}

func computeCSRFMAC(secretKey []byte, sessionID, nonceStr string) string {
	m := hmac.New(sha256.New, secretKey)
	_, _ = m.Write([]byte("csrf:"))
	_, _ = m.Write([]byte(sessionID))
	_, _ = m.Write([]byte(":"))
	_, _ = m.Write([]byte(nonceStr))
	return base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}

// ValidateOrigin checks Origin (preferred) or Referer against baseURL (METIS_BASE_URL).
func ValidateOrigin(r *http.Request, baseURL string) error {
	expectedOrigin, err := canonicalOrigin(baseURL)
	if err != nil {
		return ErrOriginInvalid
	}

	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin != "" {
		if strings.EqualFold(origin, "null") {
			return ErrOriginInvalid
		}
		got, err := canonicalOrigin(origin)
		if err != nil || !strings.EqualFold(got, expectedOrigin) {
			return ErrOriginInvalid
		}
		return nil
	}

	referer := strings.TrimSpace(r.Header.Get("Referer"))
	if referer != "" {
		got, err := canonicalOrigin(referer)
		if err != nil || !strings.EqualFold(got, expectedOrigin) {
			return ErrOriginInvalid
		}
		return nil
	}

	return ErrOriginInvalid
}

func canonicalOrigin(rawURL string) (string, error) {
	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "", errors.New("invalid origin url")
	}
	scheme := strings.ToLower(u.Scheme)
	host := strings.ToLower(u.Host)
	if scheme == "http" && strings.HasSuffix(host, ":80") {
		host = strings.TrimSuffix(host, ":80")
	} else if scheme == "https" && strings.HasSuffix(host, ":443") {
		host = strings.TrimSuffix(host, ":443")
	}
	return scheme + "://" + host, nil
}

func isLoopbackRequestOrBase(r *http.Request, baseURL string) bool {
	if r != nil && IsLoopbackHost(r.Host) {
		return true
	}
	if baseURL != "" {
		if u, err := url.Parse(baseURL); err == nil && strings.EqualFold(u.Scheme, "http") && IsLoopbackHost(u.Host) {
			return true
		}
	}
	return false
}

// ValidateCSRF checks Origin/Referer and double-submit __Host-metis_csrf cookie against
// X-CSRF-Token header (or csrf_token form field for HTML form posts), plus HMAC session binding.
func ValidateCSRF(r *http.Request, secretKey []byte, sessionID, baseURL string) error {
	if IsSafeMethod(r.Method) {
		return nil
	}

	if err := ValidateOrigin(r, baseURL); err != nil {
		return err
	}

	cookie, err := r.Cookie(CSRFCookieName)
	if (err != nil || cookie.Value == "") && isLoopbackRequestOrBase(r, baseURL) {
		cookie, err = r.Cookie(DevCSRFCookieName)
	}
	if err != nil || cookie.Value == "" {
		return ErrCSRFMissing
	}

	submitted := strings.TrimSpace(r.Header.Get(CSRFHeaderName))
	if submitted == "" {
		ct := strings.ToLower(r.Header.Get("Content-Type"))
		if strings.HasPrefix(ct, "application/x-www-form-urlencoded") || strings.HasPrefix(ct, "multipart/form-data") {
			submitted = strings.TrimSpace(r.FormValue(CSRFFormFieldName))
		}
	}
	if submitted == "" {
		return ErrCSRFMissing
	}

	if subtle.ConstantTimeCompare([]byte(cookie.Value), []byte(submitted)) != 1 {
		return ErrCSRFMismatch
	}

	if !VerifyCSRFTokenBinding(secretKey, sessionID, cookie.Value) {
		return ErrCSRFInvalidBinding
	}

	return nil
}

// CSRFMiddleware enforces ValidateCSRF on unsafe requests, returning HTTP 403 on failure.
// Safe requests pass through. Standalone requests (IsStandalone principal) bypass cookie CSRF.
func CSRFMiddleware(secretKey []byte, baseURL string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if IsSafeMethod(r.Method) {
				next.ServeHTTP(w, r)
				return
			}
			p, ok := PrincipalFromContext(r.Context())
			if ok && p.IsStandalone {
				next.ServeHTTP(w, r)
				return
			}
			if err := ValidateCSRF(r, secretKey, p.SessionID, baseURL); err != nil {
				http.Error(w, "Forbidden", http.StatusForbidden)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}
