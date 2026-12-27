package config

import (
	"errors"
	"fmt"
	"maps"
	"net"
	"net/netip"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/rs/zerolog"
	"golang.org/x/net/http/httpguts"
)

// Config represents the complete redirector configuration.
type Config struct {
	Version   string           `yaml:"version"`
	Server    ServerConfig     `yaml:"server"`
	Defaults  DefaultConfig    `yaml:"defaults"`
	Stats     *StatsConfig     `yaml:"stats"`
	Auth      *AuthConfig      `yaml:"auth"`
	Tracing   *TracingConfig   `yaml:"tracing"`
	RateLimit *RateLimitConfig `yaml:"rate_limit"`
	Logging   *LoggingConfig   `yaml:"logging"`
	Rules     []Rule           `yaml:"rules"`

	// RulesInclude lists CSV or YAML rule files, relative to the file that
	// names them. Local config only.
	RulesInclude []string `yaml:"rules_include"`
	// ExpandEnv set to false disables ${VAR} expansion in the file it is in.
	ExpandEnv *bool `yaml:"expand_env"`
}

// LoggingConfig configures log output.
type LoggingConfig struct {
	Level  string         `yaml:"level"`  // debug, info, warn, error (default: info)
	Format string         `yaml:"format"` // json or console (default: json)
	File   *LogFileConfig `yaml:"file"`
}

// LogFileConfig configures an additional, rotated log file.
type LogFileConfig struct {
	Path       string `yaml:"path"`
	MaxSizeMB  int    `yaml:"max_size_mb"`
	MaxBackups int    `yaml:"max_backups"`
	MaxAgeDays int    `yaml:"max_age_days"`
	Compress   *bool  `yaml:"compress"`
}

// RateLimitConfig configures rate limiting. A negative RPS disables that limit.
type RateLimitConfig struct {
	Enabled         bool              `yaml:"enabled"`
	GlobalRPS       float64           `yaml:"global_rps"`       // Global requests per second
	GlobalBurst     int               `yaml:"global_burst"`     // Global burst size
	PerIPRPS        float64           `yaml:"per_ip_rps"`       // Per-IP requests per second
	PerIPBurst      int               `yaml:"per_ip_burst"`     // Per-IP burst size
	PathLimits      []PathLimitConfig `yaml:"path_limits"`      // Path-specific limits
	ExemptIPs       []string          `yaml:"exempt_ips"`       // IPs that bypass rate limiting
	CleanupInterval time.Duration     `yaml:"cleanup_interval"` // How often idle clients are forgotten
	IPTTL           time.Duration     `yaml:"ip_ttl"`           // Idle time after which a client is forgotten

	// TrustProxy was removed; Validate explains the replacement.
	TrustProxy bool `yaml:"trust_proxy"`
}

// PathLimitConfig configures rate limiting for a specific path.
type PathLimitConfig struct {
	Path  string  `yaml:"path"`  // Path or prefix (with *)
	RPS   float64 `yaml:"rps"`   // Requests per second
	Burst int     `yaml:"burst"` // Burst size
}

// TracingConfig configures OpenTelemetry tracing.
type TracingConfig struct {
	Enabled      bool    `yaml:"enabled"`
	Endpoint     string  `yaml:"endpoint"`      // OTLP endpoint (e.g., "localhost:4317")
	ServiceName  string  `yaml:"service_name"`  // Service name (default: "the-redirector")
	Environment  string  `yaml:"environment"`   // Deployment environment
	SamplingRate float64 `yaml:"sampling_rate"` // Sampling rate (0.0-1.0, default: 1.0)
	Insecure     bool    `yaml:"insecure"`      // Use insecure connection (no TLS)
}

// AuthConfig configures management API authentication.
type AuthConfig struct {
	Enabled  bool           `yaml:"enabled"`
	APIKeys  []APIKeyConfig `yaml:"api_keys"`
	JWT      *JWTConfig     `yaml:"jwt"`
	AllowIPs []string       `yaml:"allow_ips"`

	// PublicMetrics serves /metrics without credentials.
	PublicMetrics bool `yaml:"public_metrics"`
}

// APIKeyConfig represents a single API key.
type APIKeyConfig struct {
	Name        string   `yaml:"name"`
	Key         string   `yaml:"key"`
	Permissions []string `yaml:"permissions"`
}

// JWTConfig configures JWT authentication.
type JWTConfig struct {
	Enabled   bool   `yaml:"enabled"`
	Secret    string `yaml:"secret"`
	PublicKey string `yaml:"public_key"`
	Issuer    string `yaml:"issuer"`
	Audience  string `yaml:"audience"`
}

// StatsConfig configures the statistics collector.
type StatsConfig struct {
	Enabled      bool    `yaml:"enabled"`
	BufferSize   int     `yaml:"buffer_size"`
	SamplingRate float64 `yaml:"sampling_rate"`
}

// ServerConfig contains HTTP server settings.
type ServerConfig struct {
	Port int `yaml:"port"`

	// ManagementAddress is the IP the management API binds to. The default is
	// loopback. Any other address requires auth, or InsecureManagement.
	ManagementAddress  string `yaml:"management_address"`
	ManagementPort     int    `yaml:"management_port"`
	InsecureManagement bool   `yaml:"insecure_management"`

	// HealthAddress optionally serves only /health and /ready, without auth,
	// on a separate "host:port" for orchestrator probes.
	HealthAddress string `yaml:"health_address"`

	// EnablePprof exposes /debug/pprof and /debug/vars on the management API.
	EnablePprof bool `yaml:"enable_pprof"`

	// TrustedProxies are the proxies whose X-Forwarded-For entries are believed.
	TrustedProxies []string `yaml:"trusted_proxies"`

	ReadTimeout    time.Duration `yaml:"read_timeout"`
	WriteTimeout   time.Duration `yaml:"write_timeout"`
	IdleTimeout    time.Duration `yaml:"idle_timeout"`
	MaxConnections int           `yaml:"max_connections"` // 0 uses the server library's default

	// MaxConnectionsPerIP limits the connections of one address; 0 is no
	// limit. See ConnectionsPerIP for the default.
	MaxConnectionsPerIP *int `yaml:"max_connections_per_ip"`

	// RequireRules lets /ready report 503 while there are no rules.
	RequireRules bool `yaml:"require_rules"`

	// DrainDelay is how long /ready reports 503 before connections are closed
	// on shutdown.
	DrainDelay *time.Duration `yaml:"drain_delay"`
}

// DefaultConfig contains default values for redirects.
type DefaultConfig struct {
	StatusCode    int               `yaml:"status_code"`
	PreserveQuery bool              `yaml:"preserve_query"`
	Headers       map[string]string `yaml:"headers"`
}

// Rule represents a single redirect rule. In YAML it is either a mapping or a
// short-form string such as "/old -> https://new.example [302]".
type Rule struct {
	ID       string   `yaml:"id"`
	Match    Match    `yaml:"match"`
	Redirect Redirect `yaml:"redirect"`
	Priority int      `yaml:"priority,omitempty"`

	generatedID   bool // ID was derived, so it may be renamed to stay unique
	compiledRegex *regexp.Regexp
	dest          *destination
}

// Match defines how to match incoming requests.
type Match struct {
	Type    MatchType `yaml:"type"`
	Path    string    `yaml:"path,omitempty"`
	Pattern string    `yaml:"pattern,omitempty"`
	Host    string    `yaml:"host,omitempty"`

	// Conditions is not implemented; Validate rejects it.
	Conditions map[string]string `yaml:"conditions,omitempty"`
}

// MatchType defines the type of matching.
type MatchType string

const (
	MatchTypeExact  MatchType = "exact"
	MatchTypePrefix MatchType = "prefix"
	MatchTypeRegex  MatchType = "regex"
	MatchTypeGlob   MatchType = "glob"
)

// Response defines the response behavior. Supports any HTTP status code.
// For redirects (3xx), use Location field. For other statuses, use Body.
type Response struct {
	Status        int               `yaml:"status"`                   // Any HTTP status (301, 302, 404, 503, etc.)
	Location      string            `yaml:"location,omitempty"`       // Redirect destination (for 3xx)
	To            string            `yaml:"to,omitempty"`             // Alias for Location (backwards compat)
	Body          string            `yaml:"body,omitempty"`           // Response body (for non-redirects)
	PreservePath  bool              `yaml:"preserve_path,omitempty"`  // Append matched path to destination
	PreserveQuery *bool             `yaml:"preserve_query,omitempty"` // Forward query string
	Headers       map[string]string `yaml:"headers,omitempty"`        // Custom response headers
}

// Redirect is an alias for Response for backwards compatibility.
type Redirect = Response

// GetLocation returns the redirect destination, checking both Location and To fields.
func (r *Response) GetLocation() string {
	if r.Location != "" {
		return r.Location
	}
	return r.To
}

// IsRedirect returns true if the status code is a redirect (3xx).
func (r *Response) IsRedirect() bool {
	return r.Status >= 300 && r.Status < 400
}

// applyDefaults sets default values for missing configuration.
func (c *Config) applyDefaults() {
	setDefault(&c.Server.Port, 8080)
	setDefault(&c.Server.ManagementPort, 8081)
	setDefault(&c.Server.ManagementAddress, "127.0.0.1")
	setDefault(&c.Server.ReadTimeout, 5*time.Second)
	setDefault(&c.Server.WriteTimeout, 5*time.Second)
	setDefault(&c.Server.IdleTimeout, 120*time.Second)
	if c.Server.DrainDelay == nil {
		d := 5 * time.Second
		c.Server.DrainDelay = &d
	}
	setDefault(&c.Defaults.StatusCode, 301)

	if c.Tracing != nil {
		setDefault(&c.Tracing.SamplingRate, 1)
	}
	if rl := c.RateLimit; rl != nil {
		setDefault(&rl.GlobalRPS, 10000)
		setDefault(&rl.PerIPRPS, 100)
		setDefault(&rl.GlobalBurst, defaultBurst(rl.GlobalRPS))
		setDefault(&rl.PerIPBurst, defaultBurst(rl.PerIPRPS))
		setDefault(&rl.CleanupInterval, 5*time.Minute)
		setDefault(&rl.IPTTL, 10*time.Minute)
		for i := range rl.PathLimits {
			setDefault(&rl.PathLimits[i].Burst, defaultBurst(rl.PathLimits[i].RPS))
		}
	}

	c.assignRuleIDs()
	for i := range c.Rules {
		rule := &c.Rules[i]
		setDefault(&rule.Match.Type, MatchTypeExact)
		setDefault(&rule.Redirect.Status, c.Defaults.StatusCode)
		if rule.Redirect.PreserveQuery == nil {
			rule.Redirect.PreserveQuery = &c.Defaults.PreserveQuery
		}
		if len(c.Defaults.Headers) > 0 {
			headers := maps.Clone(c.Defaults.Headers)
			maps.Copy(headers, rule.Redirect.Headers)
			rule.Redirect.Headers = headers
		}
	}
}

func setDefault[T comparable](field *T, value T) {
	var zero T
	if *field == zero {
		*field = value
	}
}

// defaultBurst allows two seconds' worth of traffic.
func defaultBurst(rps float64) int {
	return max(1, int(rps*2))
}

// assignRuleIDs names rules without an explicit ID. Generated names get a
// numeric suffix when they collide; explicit duplicates are left for Validate.
func (c *Config) assignRuleIDs() {
	used := make(map[string]bool, len(c.Rules))
	for i := range c.Rules {
		if r := &c.Rules[i]; r.ID != "" && !r.generatedID {
			used[r.ID] = true
		}
	}
	for i := range c.Rules {
		r := &c.Rules[i]
		if r.ID != "" && !r.generatedID {
			continue
		}
		base := r.ID
		if base == "" {
			base = fmt.Sprintf("rule-%d", i+1)
		}
		r.ID = base
		for n := 2; used[r.ID]; n++ {
			r.ID = fmt.Sprintf("%s-%d", base, n)
		}
		used[r.ID] = true
		r.generatedID = false
	}
}

// Validate checks the configuration for errors and compiles patterns and
// destinations.
func (c *Config) Validate() error {
	if err := c.validateSettings(); err != nil {
		return err
	}
	// An explicit "rules: []" is allowed: a redirector can start empty and
	// receive its rules from redirector-sync.
	if c.Rules == nil {
		return errors.New("no rules defined (write \"rules: []\" to start without any)")
	}

	seenIDs := make(map[string]bool, len(c.Rules))
	for i := range c.Rules {
		rule := &c.Rules[i]
		if seenIDs[rule.ID] {
			return fmt.Errorf("duplicate rule ID: %s", rule.ID)
		}
		seenIDs[rule.ID] = true
		if err := rule.validate(); err != nil {
			return fmt.Errorf("rule %s: %w", rule.ID, err)
		}
	}
	return nil
}

func (r *Rule) validate() error {
	if r.Redirect.Status < 200 || r.Redirect.Status >= 600 {
		return fmt.Errorf("invalid HTTP status %d", r.Redirect.Status)
	}
	if len(r.Match.Conditions) > 0 {
		return errors.New("match.conditions is not supported; remove it (it never had any effect)")
	}
	for name, value := range r.Redirect.Headers {
		if !httpguts.ValidHeaderFieldName(name) || !httpguts.ValidHeaderFieldValue(value) {
			return fmt.Errorf("invalid header %q", name)
		}
	}

	if h := r.Match.Host; h != "" && (NormalizeHost(h) == "" || strings.ContainsAny(h, "/*$?#@") || strings.ContainsFunc(h, unicode.IsSpace)) {
		return fmt.Errorf("match.host: %q is not a host name; wildcards, schemes and paths are not supported", h)
	}

	switch r.Match.Type {
	case MatchTypeExact, MatchTypePrefix:
		if r.Match.Path == "" {
			return fmt.Errorf("path is required for %s match", r.Match.Type)
		}
		if r.Match.Path[0] != '/' {
			return fmt.Errorf(`path %q must start with "/"; it would never match (a host goes in match.host)`, r.Match.Path)
		}
	case MatchTypeRegex, MatchTypeGlob:
		if r.Match.Pattern == "" {
			return fmt.Errorf("pattern is required for %s match", r.Match.Type)
		}
		pattern := r.Match.Pattern
		if r.Match.Type == MatchTypeGlob {
			pattern = globToRegex(pattern)
		}
		regex, err := regexp.Compile(pattern)
		if err != nil {
			return fmt.Errorf("invalid %s pattern: %w", r.Match.Type, err)
		}
		r.compiledRegex = regex
	default:
		return fmt.Errorf("unknown match type: %s", r.Match.Type)
	}

	if r.Redirect.IsRedirect() {
		if r.Redirect.GetLocation() == "" {
			return fmt.Errorf("redirect status %d requires 'to' or 'location'", r.Redirect.Status)
		}
		dest, err := r.parseDestination()
		if err != nil {
			return err
		}
		r.dest = dest
	}
	return nil
}

// permissions are the values accepted in api_keys[].permissions.
var permissions = []string{"read", "write", "reload", "admin", "stats:read", "stats:write"}

func (c *Config) validateSettings() error {
	s := c.Server
	for name, port := range map[string]int{"port": s.Port, "management_port": s.ManagementPort} {
		if port < 0 || port > 65535 {
			return fmt.Errorf("server.%s: invalid port %d", name, port)
		}
	}
	if s.MaxConnections < 0 || s.ConnectionsPerIP() < 0 || s.ReadTimeout < 0 || s.WriteTimeout < 0 || s.IdleTimeout < 0 || (s.DrainDelay != nil && *s.DrainDelay < 0) {
		return errors.New("server: timeouts, delays and max_connections must not be negative")
	}
	if s.ManagementAddress != "" { // empty only in configs built in code
		if _, err := netip.ParseAddr(s.ManagementAddress); err != nil && s.ManagementAddress != "localhost" {
			return fmt.Errorf("server.management_address: %q is not an IP address", s.ManagementAddress)
		}
		if !s.ManagementIsLoopback() && !c.Auth.IsEnabled() && !s.InsecureManagement {
			return fmt.Errorf("server.management_address: %s exposes the management API without auth; enable auth, use a loopback address, or set server.insecure_management: true to accept the risk", s.ManagementAddress)
		}
	}
	if s.HealthAddress != "" {
		if _, _, err := net.SplitHostPort(s.HealthAddress); err != nil {
			return fmt.Errorf("server.health_address: %w", err)
		}
	}
	if _, err := ParsePrefixes(s.TrustedProxies); err != nil {
		return fmt.Errorf("server.trusted_proxies: %w", err)
	}

	if rl := c.RateLimit; rl != nil {
		if rl.TrustProxy {
			return errors.New("rate_limit.trust_proxy was removed because it let clients forge their address; list your proxies in server.trusted_proxies instead")
		}
		if _, err := ParsePrefixes(rl.ExemptIPs); err != nil {
			return fmt.Errorf("rate_limit.exempt_ips: %w", err)
		}
		for _, pl := range rl.PathLimits {
			if pl.Path == "" || pl.RPS <= 0 {
				return fmt.Errorf("rate_limit.path_limits: %q needs a path and a positive rps", pl.Path)
			}
		}
	}

	if a := c.Auth; a.IsEnabled() {
		if len(a.APIKeys) == 0 && len(a.AllowIPs) == 0 && (a.JWT == nil || !a.JWT.Enabled) {
			return errors.New("auth is enabled but has no api_keys, jwt or allow_ips")
		}
		if _, err := ParsePrefixes(a.AllowIPs); err != nil {
			return fmt.Errorf("auth.allow_ips: %w", err)
		}
		for _, k := range a.APIKeys {
			if err := checkSecret(k.Key); err != nil {
				return fmt.Errorf("auth.api_keys: key %q %w", k.Name, err)
			}
			for _, p := range k.Permissions {
				if !slices.Contains(permissions, p) {
					return fmt.Errorf("auth.api_keys: key %q has unknown permission %q", k.Name, p)
				}
			}
		}
		if a.JWT != nil && a.JWT.Enabled && a.JWT.PublicKey == "" {
			if err := checkSecret(a.JWT.Secret); err != nil {
				return fmt.Errorf("auth.jwt.secret %w", err)
			}
		}
	}

	if l := c.Logging; l != nil {
		if _, err := zerolog.ParseLevel(l.Level); err != nil {
			return fmt.Errorf("logging.level: unknown level %q", l.Level)
		}
		if l.Format != "" && l.Format != "json" && l.Format != "console" {
			return fmt.Errorf("logging.format: unknown format %q (use json or console)", l.Format)
		}
	}
	return nil
}

// ConnectionsPerIP returns the limit of connections per address. There is no
// default limit with trusted proxies, which connect for all visitors.
func (s ServerConfig) ConnectionsPerIP() int {
	switch {
	case s.MaxConnectionsPerIP != nil:
		return *s.MaxConnectionsPerIP
	case len(s.TrustedProxies) > 0:
		return 0
	}
	return 1000
}

// ManagementIsLoopback reports whether only local processes can reach the
// management API.
func (s ServerConfig) ManagementIsLoopback() bool {
	if s.ManagementAddress == "localhost" {
		return true
	}
	ip, err := netip.ParseAddr(s.ManagementAddress)
	return err == nil && ip.IsLoopback()
}

// IsEnabled reports whether auth is configured and on. It accepts nil.
func (a *AuthConfig) IsEnabled() bool { return a != nil && a.Enabled }

func checkSecret(s string) error {
	switch {
	case strings.TrimSpace(s) == "":
		return errors.New("is empty")
	case strings.Contains(s, "${"):
		return errors.New("contains an unexpanded ${...} placeholder")
	}
	return nil
}

// ParsePrefixes parses a list of IP addresses and CIDR ranges.
func ParsePrefixes(list []string) ([]netip.Prefix, error) {
	out := make([]netip.Prefix, 0, len(list))
	for _, s := range list {
		if p, err := netip.ParsePrefix(s); err == nil {
			out = append(out, p.Masked())
			continue
		}
		ip, err := netip.ParseAddr(s)
		if err != nil {
			return nil, fmt.Errorf("%q is not an IP address or CIDR range", s)
		}
		out = append(out, netip.PrefixFrom(ip, ip.BitLen()))
	}
	return out, nil
}

// globToRegex converts a glob pattern to a regular expression.
func globToRegex(glob string) string {
	var result strings.Builder
	result.WriteString("^")

	i := 0
	for i < len(glob) {
		switch glob[i] {
		case '*':
			if i+1 < len(glob) && glob[i+1] == '*' {
				// ** matches any path segments
				result.WriteString(".*")
				i += 2
				// Skip trailing slash after **
				if i < len(glob) && glob[i] == '/' {
					i++
				}
			} else {
				// * matches single path segment (no slashes)
				result.WriteString("[^/]*")
				i++
			}
		case '?':
			result.WriteString("[^/]")
			i++
		case '.', '+', '^', '$', '(', ')', '{', '}', '[', ']', '|', '\\':
			result.WriteString("\\")
			result.WriteByte(glob[i])
			i++
		default:
			result.WriteByte(glob[i])
			i++
		}
	}

	result.WriteString("$")
	return result.String()
}

// CompiledRegex returns the compiled regex for regex/glob match types.
func (r *Rule) CompiledRegex() *regexp.Regexp {
	return r.compiledRegex
}
