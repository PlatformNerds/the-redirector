// Package auth provides authentication for the management API.
package auth

import (
	"errors"
	"net/netip"
	"strings"

	"github.com/valyala/fasthttp"
)

// Common errors
var (
	ErrUnauthorized     = errors.New("unauthorized")
	ErrInvalidToken     = errors.New("invalid token")
	ErrTokenExpired     = errors.New("token expired")
	ErrMissingAuth      = errors.New("missing authorization")
	ErrInvalidAPIKey    = errors.New("invalid API key")
	ErrPermissionDenied = errors.New("permission denied")
)

// Permission represents an API permission.
type Permission string

const (
	PermissionRead       Permission = "read"        // Read config, rules, versions and audit log
	PermissionWrite      Permission = "write"       // Push rules and roll back
	PermissionReload     Permission = "reload"      // Trigger reload
	PermissionAdmin      Permission = "admin"       // Full access
	PermissionStatsRead  Permission = "stats:read"  // Read stats and metrics
	PermissionStatsWrite Permission = "stats:write" // Enable/disable/reset stats
)

// Principal represents an authenticated entity.
type Principal struct {
	ID          string       // Unique identifier (API key name or JWT subject)
	Type        string       // "apikey", "jwt" or "ip"
	Permissions []Permission // Granted permissions
}

// HasPermission checks if the principal has the given permission.
func (p *Principal) HasPermission(perm Permission) bool {
	for _, granted := range p.Permissions {
		if granted == PermissionAdmin || granted == perm {
			return true
		}
		// Check hierarchical permissions
		if granted == PermissionWrite && (perm == PermissionRead || perm == PermissionReload) {
			return true
		}
		if granted == PermissionStatsWrite && perm == PermissionStatsRead {
			return true
		}
	}
	return false
}

// Authenticator validates credentials and returns a principal.
type Authenticator interface {
	// Authenticate validates the request and returns a principal.
	// Returns ErrUnauthorized if authentication fails.
	Authenticate(ctx *fasthttp.RequestCtx) (*Principal, error)

	// Name returns the authenticator name (for logging).
	Name() string
}

// Config holds authentication configuration.
type Config struct {
	Enabled  bool
	APIKeys  []APIKeyEntry
	JWT      *JWTConfig
	AllowIPs []netip.Prefix // full access without credentials
}

// APIKeyEntry represents a single API key configuration.
type APIKeyEntry struct {
	Name        string       `yaml:"name"`        // Descriptive name
	Key         string       `yaml:"key"`         // The API key value (use env var)
	Permissions []Permission `yaml:"permissions"` // Granted permissions
}

// JWTConfig holds JWT authentication configuration.
type JWTConfig struct {
	Enabled   bool   `yaml:"enabled"`
	Secret    string `yaml:"secret"`     // HMAC secret (use env var)
	PublicKey string `yaml:"public_key"` // RSA/ECDSA public key (PEM)
	Issuer    string `yaml:"issuer"`     // Expected issuer claim
	Audience  string `yaml:"audience"`   // Expected audience claim
}

// ExtractBearerToken extracts the token from Authorization header.
func ExtractBearerToken(ctx *fasthttp.RequestCtx) string {
	auth := string(ctx.Request.Header.Peek("Authorization"))
	if auth == "" {
		return ""
	}

	parts := strings.SplitN(auth, " ", 2)
	if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") {
		return ""
	}

	return strings.TrimSpace(parts[1])
}

// ExtractAPIKey extracts the API key from the X-API-Key header or the
// Authorization header (ApiKey scheme). Keys in the query string are not
// accepted, because URLs end up in logs.
func ExtractAPIKey(ctx *fasthttp.RequestCtx) string {
	if key := string(ctx.Request.Header.Peek("X-API-Key")); key != "" {
		return key
	}
	scheme, key, _ := strings.Cut(string(ctx.Request.Header.Peek("Authorization")), " ")
	if strings.EqualFold(scheme, "ApiKey") {
		return strings.TrimSpace(key)
	}
	return ""
}
