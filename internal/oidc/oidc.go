// Package oidc provides Passage-first OpenID Connect discovery, PKCE
// authorization URL construction, token exchange/verification, and OIDC group
// to Metis instance-tier resolution for hosted servers and desktop clients.
package oidc

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	gooidc "github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
)

const (
	// TierAdmin identifies an OIDC principal belonging to the metis_admin group.
	TierAdmin = "metis_admin"
	// TierUser identifies an OIDC principal belonging to the metis_user group.
	TierUser = "metis_user"
	// TierGuest identifies an OIDC principal belonging to the metis_guest group.
	TierGuest = "metis_guest"

	// DefaultGroupsClaim is the default claim name inspected in ID tokens and
	// userinfo payloads (matching github.com/crueber/passage defaults).
	DefaultGroupsClaim = "groups"
)

var (
	// DefaultScopes are requested during OIDC authorization. Passage includes
	// groups and roles claims with standard openid/profile/email scopes.
	DefaultScopes = []string{gooidc.ScopeOpenID, "profile", "email"}

	// ErrInvalidConfig indicates missing or malformed OIDC configuration.
	ErrInvalidConfig = errors.New("oidc: invalid configuration")
	// ErrInvalidNonce indicates an ID token nonce mismatch.
	ErrInvalidNonce = errors.New("oidc: ID token nonce mismatch")
	// ErrNoMetisGroup indicates the authenticated identity carries no
	// configured metis_admin, metis_user, or metis_guest group.
	ErrNoMetisGroup = errors.New("oidc: identity lacks a configured metis group")
)

// Config configures a Metis OIDC relying party client.
type Config struct {
	Issuer       string
	ClientID     string
	ClientSecret string
	RedirectURL  string
	Scopes       []string
	GroupsClaim  string
	AdminGroup   string
	UserGroup    string
	GuestGroup   string
	HTTPClient   *http.Client
}

// Identity holds verified claims and resolved Metis instance tier for an OIDC login.
type Identity struct {
	Issuer        string
	Subject       string
	Email         string
	EmailVerified bool
	Name          string
	Groups        []string
	Tier          string
}

func (c Config) normalized() Config {
	out := c
	out.Issuer = strings.TrimRight(strings.TrimSpace(c.Issuer), "/")
	out.ClientID = strings.TrimSpace(c.ClientID)
	out.ClientSecret = strings.TrimSpace(c.ClientSecret)
	out.RedirectURL = strings.TrimSpace(c.RedirectURL)
	if len(out.Scopes) == 0 {
		out.Scopes = slices.Clone(DefaultScopes)
	}
	if strings.TrimSpace(out.GroupsClaim) == "" {
		out.GroupsClaim = DefaultGroupsClaim
	}
	if strings.TrimSpace(out.AdminGroup) == "" {
		out.AdminGroup = TierAdmin
	}
	if strings.TrimSpace(out.UserGroup) == "" {
		out.UserGroup = TierUser
	}
	if strings.TrimSpace(out.GuestGroup) == "" {
		out.GuestGroup = TierGuest
	}
	return out
}

// Validate checks required OIDC relying party fields.
func (c Config) Validate() error {
	n := c.normalized()
	if n.Issuer == "" || n.ClientID == "" || n.RedirectURL == "" {
		return fmt.Errorf("%w: issuer, client ID, and redirect URL are required", ErrInvalidConfig)
	}
	return nil
}

// ResolveTier resolves the highest-privilege Metis tier from raw OIDC group
// claims. It fails closed, returning ("", false) when no configured group matches.
func (c Config) ResolveTier(groups []string) (string, bool) {
	n := c.normalized()
	hasAdmin := false
	hasUser := false
	hasGuest := false
	for _, g := range groups {
		trimmed := strings.TrimSpace(g)
		switch trimmed {
		case n.AdminGroup:
			hasAdmin = true
		case n.UserGroup:
			hasUser = true
		case n.GuestGroup:
			hasGuest = true
		}
	}
	switch {
	case hasAdmin:
		return TierAdmin, true
	case hasUser:
		return TierUser, true
	case hasGuest:
		return TierGuest, true
	default:
		return "", false
	}
}

// Provider wraps OIDC discovery, ID token verification, and PKCE authorization.
type Provider struct {
	cfg       Config
	oidcProv  *gooidc.Provider
	oauth2Cfg oauth2.Config
	verifier  *gooidc.IDTokenVerifier
}

// NewProvider discovers OIDC metadata at cfg.Issuer and constructs a Provider.
func NewProvider(ctx context.Context, cfg Config) (*Provider, error) {
	norm := cfg.normalized()
	if err := norm.Validate(); err != nil {
		return nil, err
	}
	if norm.HTTPClient != nil {
		ctx = gooidc.ClientContext(ctx, norm.HTTPClient)
	}
	prov, err := gooidc.NewProvider(ctx, norm.Issuer)
	if err != nil {
		return nil, fmt.Errorf("oidc discovery (%s): %w", norm.Issuer, err)
	}
	return &Provider{
		cfg:      norm,
		oidcProv: prov,
		oauth2Cfg: oauth2.Config{
			ClientID:     norm.ClientID,
			ClientSecret: norm.ClientSecret,
			Endpoint:     prov.Endpoint(),
			RedirectURL:  norm.RedirectURL,
			Scopes:       norm.Scopes,
		},
		verifier: prov.Verifier(&gooidc.Config{ClientID: norm.ClientID}),
	}, nil
}

// GeneratePKCE creates a cryptographically random PKCE verifier and S256 challenge.
func GeneratePKCE() (verifier, challenge string, err error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", "", fmt.Errorf("generate pkce: %w", err)
	}
	verifier = base64.RawURLEncoding.EncodeToString(buf)
	sum := sha256.Sum256([]byte(verifier))
	challenge = base64.RawURLEncoding.EncodeToString(sum[:])
	return verifier, challenge, nil
}

// RandomToken returns a 32-byte URL-safe random token suitable for OIDC state or nonce.
func RandomToken() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generate token: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

// AuthCodeURL constructs an authorization URL enforcing PKCE S256 and nonce.
func (p *Provider) AuthCodeURL(state, nonce, codeChallenge string) string {
	opts := []oauth2.AuthCodeOption{
		oauth2.SetAuthURLParam("code_challenge", codeChallenge),
		oauth2.SetAuthURLParam("code_challenge_method", "S256"),
	}
	if nonce != "" {
		opts = append(opts, gooidc.Nonce(nonce))
	}
	return p.oauth2Cfg.AuthCodeURL(state, opts...)
}

// ExchangeAndVerify exchanges an authorization code using PKCE, verifies the
// ID token signature and nonce, falls back to /oauth/userinfo when groups are
// absent from the ID token, and resolves the principal's Metis tier.
func (p *Provider) ExchangeAndVerify(ctx context.Context, code, codeVerifier, expectedNonce string) (Identity, error) {
	if p.cfg.HTTPClient != nil {
		ctx = gooidc.ClientContext(ctx, p.cfg.HTTPClient)
	}
	var opts []oauth2.AuthCodeOption
	if codeVerifier != "" {
		opts = append(opts, oauth2.VerifierOption(codeVerifier))
	}
	tok, err := p.oauth2Cfg.Exchange(ctx, code, opts...)
	if err != nil {
		return Identity{}, fmt.Errorf("oidc token exchange: %w", err)
	}
	rawIDToken, ok := tok.Extra("id_token").(string)
	if !ok || strings.TrimSpace(rawIDToken) == "" {
		return Identity{}, errors.New("oidc: token response missing id_token")
	}
	idToken, err := p.verifier.Verify(ctx, rawIDToken)
	if err != nil {
		return Identity{}, fmt.Errorf("oidc verify id_token: %w", err)
	}

	var claims map[string]any
	if err := idToken.Claims(&claims); err != nil {
		return Identity{}, fmt.Errorf("oidc decode claims: %w", err)
	}
	if expectedNonce != "" {
		gotNonce, _ := claims["nonce"].(string)
		if gotNonce != expectedNonce {
			return Identity{}, ErrInvalidNonce
		}
	}

	groups, hasGroups := extractStringSlice(claims, p.cfg.GroupsClaim)
	_, hasEmailVerified := claims["email_verified"]
	if !hasGroups || !hasEmailVerified {
		ui, err := p.oidcProv.UserInfo(ctx, oauth2.StaticTokenSource(tok))
		if err == nil {
			var uiClaims map[string]any
			if err := ui.Claims(&uiClaims); err == nil {
				mergeMissingClaims(claims, uiClaims)
				groups, _ = extractStringSlice(claims, p.cfg.GroupsClaim)
			}
		}
	}

	tier, ok := p.cfg.ResolveTier(groups)
	if !ok {
		return Identity{}, ErrNoMetisGroup
	}

	ident := Identity{
		Issuer:        idToken.Issuer,
		Subject:       idToken.Subject,
		Email:         claimString(claims, "email"),
		EmailVerified: claimBool(claims, "email_verified"),
		Name:          firstNonEmpty(claimString(claims, "name"), claimString(claims, "preferred_username"), claimString(claims, "email"), idToken.Subject),
		Groups:        groups,
		Tier:          tier,
	}
	return ident, nil
}

func extractStringSlice(claims map[string]any, key string) ([]string, bool) {
	raw, exists := claims[key]
	if !exists || raw == nil {
		return nil, false
	}
	switch v := raw.(type) {
	case []string:
		return slices.Clone(v), true
	case []any:
		out := make([]string, 0, len(v))
		for _, item := range v {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
		return out, true
	default:
		// Re-marshal fallback for custom numeric/json decoders.
		b, err := json.Marshal(v)
		if err != nil {
			return nil, false
		}
		var out []string
		if err := json.Unmarshal(b, &out); err != nil {
			return nil, false
		}
		return out, true
	}
}

func mergeMissingClaims(dst, src map[string]any) {
	for k, v := range src {
		if _, exists := dst[k]; !exists {
			dst[k] = v
		}
	}
}

func claimString(claims map[string]any, key string) string {
	s, _ := claims[key].(string)
	return strings.TrimSpace(s)
}

func claimBool(claims map[string]any, key string) bool {
	b, _ := claims[key].(bool)
	return b
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}
