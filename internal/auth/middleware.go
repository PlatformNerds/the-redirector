package auth

import (
	"errors"
	"net/netip"

	"github.com/rs/zerolog/log"
	"github.com/valyala/fasthttp"
)

// Middleware authenticates management API requests.
type Middleware struct {
	config         *Config
	authenticators []Authenticator
}

// NewMiddleware creates a new authentication middleware.
func NewMiddleware(config *Config) (*Middleware, error) {
	m := &Middleware{config: config}
	if !config.Enabled {
		return m, nil
	}
	if len(config.APIKeys) > 0 {
		m.authenticators = append(m.authenticators, NewAPIKeyAuthenticator(config.APIKeys))
	}
	if config.JWT != nil && config.JWT.Enabled {
		jwtAuth, err := NewJWTAuthenticator(config.JWT)
		if err != nil {
			return nil, err
		}
		m.authenticators = append(m.authenticators, jwtAuth)
		if config.JWT.Issuer == "" || config.JWT.Audience == "" {
			log.Warn().Msg("JWT auth without both issuer and audience accepts tokens that were issued for other services")
		}
	}
	if len(m.authenticators) == 0 && len(config.AllowIPs) == 0 {
		return nil, errors.New("auth is enabled but no api_keys, jwt or allow_ips are configured")
	}
	for _, p := range config.AllowIPs {
		log.Warn().Stringer("cidr", p).Msg("SECURITY: this address range has full management access without credentials")
	}
	return m, nil
}

// Authenticate identifies the caller. Addresses in allow_ips are matched
// against the connection itself, never against forwarded headers.
func (m *Middleware) Authenticate(ctx *fasthttp.RequestCtx) (*Principal, error) {
	if ip, ok := netip.AddrFromSlice(ctx.RemoteIP()); ok {
		ip = ip.Unmap()
		for _, p := range m.config.AllowIPs {
			if p.Contains(ip) {
				return &Principal{ID: "ip:" + ip.String(), Type: "ip", Permissions: []Permission{PermissionAdmin}}, nil
			}
		}
	}

	result := ErrMissingAuth
	for _, a := range m.authenticators {
		principal, err := a.Authenticate(ctx)
		if err == nil {
			return principal, nil
		}
		if !errors.Is(err, ErrMissingAuth) {
			result = err
		}
	}
	return nil, result
}

// Challenge returns the WWW-Authenticate header value for a 401 response.
func (m *Middleware) Challenge() string {
	challenge := ""
	for _, a := range m.authenticators {
		scheme := "Bearer"
		if a.Name() == "apikey" {
			scheme = "ApiKey"
		}
		if challenge != "" {
			challenge += ", "
		}
		challenge += scheme + ` realm="management"`
	}
	return challenge
}

// IsEnabled returns whether authentication is enabled.
func (m *Middleware) IsEnabled() bool {
	return m != nil && m.config.Enabled
}
