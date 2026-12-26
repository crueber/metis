package server

import (
	"encoding/json"
	"net/http"
	"strings"
)

const problemBaseURI = "https://metis.example/errors/"

// FieldError describes a field-level validation or conflict error in a Problem response.
type FieldError struct {
	Field   string `json:"field"`
	Code    string `json:"code"`
	Message string `json:"message,omitempty"`
}

// Problem implements the RFC 7807 error envelope specified in 07 §6.1.
type Problem struct {
	Type      string       `json:"type"`
	Title     string       `json:"title"`
	Status    int          `json:"status"`
	Code      string       `json:"code"`
	Detail    string       `json:"detail,omitempty"`
	RequestID string       `json:"request_id"`
	Retryable bool         `json:"retryable"`
	Errors    []FieldError `json:"errors,omitempty"`
}

func wantsJSON(r *http.Request) bool {
	ct := strings.ToLower(r.Header.Get("Content-Type"))
	if strings.HasPrefix(ct, "application/json") || strings.HasPrefix(ct, "application/problem+json") {
		return true
	}
	accept := strings.ToLower(r.Header.Get("Accept"))
	if strings.Contains(accept, "application/json") || strings.Contains(accept, "application/problem+json") {
		return !strings.Contains(accept, "text/html")
	}
	if strings.HasPrefix(ct, "application/x-www-form-urlencoded") || strings.HasPrefix(ct, "multipart/form-data") {
		return false
	}
	if strings.HasPrefix(r.URL.Path, "/api/") {
		return true
	}
	return false
}

func writeProblem(w http.ResponseWriter, r *http.Request, status int, code, title, detail string, retryable bool, fieldErrs []FieldError) {
	reqID := RequestIDFromContext(r.Context())
	if reqID == "" {
		reqID = w.Header().Get("X-Request-Id")
	}
	if code == "" {
		code = "internal"
	}
	p := Problem{
		Type:      problemBaseURI + code,
		Title:     title,
		Status:    status,
		Code:      code,
		Detail:    detail,
		RequestID: reqID,
		Retryable: retryable,
		Errors:    fieldErrs,
	}
	w.Header().Set("Content-Type", "application/problem+json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(p)
}
