package auth

import (
	"context"
	"net/http"
)

type PrincipalKind string

const (
	PrincipalAnonymous PrincipalKind = "anonymous"
	PrincipalUser      PrincipalKind = "user"
	PrincipalShareLink PrincipalKind = "share_link"
)

// Principal represents the authenticated caller attached to a request context.
type Principal struct {
	Kind              PrincipalKind
	UserID            string
	Email             string
	DisplayName       string
	Role              string // global app_user role ('admin' or 'user')
	OIDCTier          string // OIDC instance tier ('metis_admin', 'metis_user', 'metis_guest')
	SessionID         string
	SessionVersion    int
	WorkspaceID       string
	WorkspaceRole     string // 'owner', 'admin', 'member', 'viewer'
	IsWorkspaceMember bool
	IsStandalone      bool
	IsBearer          bool
}

type principalCtxKey struct{}

// WithPrincipal attaches p to ctx.
func WithPrincipal(ctx context.Context, p Principal) context.Context {
	return context.WithValue(ctx, principalCtxKey{}, p)
}

// PrincipalFromContext retrieves the Principal from ctx, if present.
func PrincipalFromContext(ctx context.Context) (Principal, bool) {
	p, ok := ctx.Value(principalCtxKey{}).(Principal)
	return p, ok
}

// StandalonePrincipal constructs the auto-bootstrapped local Owner principal
// used in Wails v3 in-process standalone mode (zero TCP port, zero cookie dependency).
func StandalonePrincipal(userID, email, displayName, workspaceID string) Principal {
	if email == "" {
		email = "local@metis.local"
	}
	if displayName == "" {
		displayName = "Local Owner"
	}
	return Principal{
		Kind:              PrincipalUser,
		UserID:            userID,
		Email:             email,
		DisplayName:       displayName,
		Role:              "admin",
		OIDCTier:          "metis_admin",
		WorkspaceID:       workspaceID,
		WorkspaceRole:     "owner",
		IsWorkspaceMember: true,
		IsStandalone:      true,
	}
}

// StandaloneMiddleware injects the auto-bootstrapped local Owner principal into every request
// at the in-process transport boundary (Wails v3 AssetOptions.Handler), with zero cookie dependency.
func StandaloneMiddleware(localOwner Principal) func(http.Handler) http.Handler {
	localOwner.Kind = PrincipalUser
	localOwner.Role = "admin"
	localOwner.OIDCTier = "metis_admin"
	localOwner.WorkspaceRole = "owner"
	localOwner.IsWorkspaceMember = true
	localOwner.IsStandalone = true

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx := WithPrincipal(r.Context(), localOwner)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}
