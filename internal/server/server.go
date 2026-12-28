// Package server implements the redirect server and its management API.
package server

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"reflect"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"github.com/rs/zerolog/log"
	"github.com/valyala/fasthttp"
	"github.com/valyala/fasthttp/fasthttpadaptor"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"github.com/PlatformNerds/the-redirector/internal/auth"
	"github.com/PlatformNerds/the-redirector/internal/config"
	"github.com/PlatformNerds/the-redirector/internal/metrics"
	"github.com/PlatformNerds/the-redirector/internal/ratelimit"
	"github.com/PlatformNerds/the-redirector/internal/router"
	"github.com/PlatformNerds/the-redirector/internal/stats"
	"github.com/PlatformNerds/the-redirector/internal/tracing"
	"github.com/PlatformNerds/the-redirector/internal/versioning"
)

const (
	// maxPushBytes limits the body of a pushed config.
	maxPushBytes = 16 << 20
	// shutdownTimeout is how long open requests get to finish after draining.
	shutdownTimeout = 10 * time.Second
)

// state is everything derived from one config. It is never modified after it
// is published, so a request always sees a consistent set.
type state struct {
	cfg     *config.Config
	router  *router.Router
	auth    *auth.Middleware
	limiter *ratelimit.Limiter // nil when rate limiting is off
	proxies []netip.Prefix
}

// Server handles HTTP requests and redirects.
type Server struct {
	configPath string
	buildInfo  metrics.BuildInfo
	startTime  time.Time
	startCfg   *config.Config // settings that only apply at startup

	state   atomic.Pointer[state]
	applyMu sync.Mutex // serializes reload, push and rollback

	draining atomic.Bool

	stats           *stats.Collector
	metrics         *metrics.Metrics
	versionStore    *versioning.Store
	auditLog        *versioning.AuditLog
	tracingProvider *tracing.Provider
	promHandler     fasthttp.RequestHandler
}

// Option configures optional server parameters.
type Option func(*Server)

// WithBuildInfo sets version metadata for the build_info Prometheus metric.
func WithBuildInfo(version, commit, buildTime string) Option {
	return func(s *Server) {
		s.buildInfo = metrics.BuildInfo{Version: version, Commit: commit, BuildTime: buildTime}
	}
}

// New creates a server for a validated config. configPath is what a reload
// reads again.
func New(cfg *config.Config, configPath string, opts ...Option) (*Server, error) {
	registry := prometheus.NewRegistry()
	s := &Server{
		configPath:   configPath,
		startTime:    time.Now(),
		startCfg:     cfg,
		stats:        newStats(cfg.Stats),
		metrics:      metrics.NewWithRuntimeMetrics(registry),
		versionStore: versioning.NewStore(10),
		auditLog:     versioning.NewAuditLog(1000),
		promHandler: fasthttpadaptor.NewFastHTTPHandler(
			promhttp.HandlerFor(registry, promhttp.HandlerOpts{EnableOpenMetrics: true}),
		),
	}
	for _, opt := range opts {
		opt(s)
	}
	s.metrics.RegisterBuildInfo(registry, s.buildInfo)

	var err error
	if s.tracingProvider, err = newTracing(cfg.Tracing, s.buildInfo.Version); err != nil {
		return nil, fmt.Errorf("creating tracing provider: %w", err)
	}
	if _, err := s.apply(cfg, change{event: versioning.AuditEventConfigLoaded, configSource: configPath, actor: "system", origin: "startup"}); err != nil {
		return nil, err
	}
	if !cfg.Auth.IsEnabled() && !cfg.Server.ManagementIsLoopback() {
		log.Warn().Msg("SECURITY: insecure_management is set; anyone who can reach the management port controls this server")
	}
	return s, nil
}

// change describes why a config is being applied.
type change struct {
	event        versioning.AuditEventType
	configSource string // where the config came from
	actor        string
	origin       string // address or trigger of the request
}

// apply publishes cfg and records a new version, unless nothing changed. The
// caller holds applyMu, except during New.
func (s *Server) apply(cfg *config.Config, c change) (*versioning.ConfigVersion, error) {
	prev := s.state.Load()
	next, err := s.buildState(cfg, prev)
	if err != nil {
		return nil, err
	}
	s.state.Store(next)
	if prev != nil && prev.limiter != nil && prev.limiter != next.limiter {
		prev.limiter.Close()
	}

	if prev != nil {
		s.forgetRemoved(prev.cfg.Rules, cfg.Rules)
	}

	version := s.versionStore.Current()
	if prev == nil || version == nil || version.Hash != versioning.Hash(cfg) || !reflect.DeepEqual(prev.cfg.Auth, cfg.Auth) {
		version = s.versionStore.Add(cfg, c.configSource)
		s.auditLog.LogConfigChange(c.event, version, c.actor, c.origin)
	}
	s.metrics.ConfigRulesCount.Set(float64(len(cfg.Rules)))
	s.metrics.ConfigLastReloadTime.SetToCurrentTime()
	s.metrics.SetConfigInfo(cfg.Version, version.Hash, c.configSource)

	log.Info().
		Str("event", string(c.event)).
		Str("actor", c.actor).
		Int("rules", len(cfg.Rules)).
		Int("version", version.Version).
		Str("hash", version.Hash).
		Msg("Configuration applied")
	return version, nil
}

// forgetRemoved drops metrics and statistics of rules that are gone. A request
// that is in progress can bring one back, which is harmless.
func (s *Server) forgetRemoved(old, current []config.Rule) {
	type key struct {
		id        string
		matchType config.MatchType
	}
	types := make(map[key]bool, len(current))
	ids := make(map[string]bool, len(current))
	for i := range current {
		types[key{current[i].ID, current[i].Match.Type}] = true
		ids[current[i].ID] = true
	}
	for i := range old {
		rule := &old[i]
		if !types[key{rule.ID, rule.Match.Type}] {
			s.metrics.ForgetRule(rule.ID, string(rule.Match.Type))
		}
		if !ids[rule.ID] {
			s.stats.Forget(rule.ID)
		}
	}
}

func (s *Server) buildState(cfg *config.Config, prev *state) (*state, error) {
	r, err := router.New(cfg.Rules)
	if err != nil {
		return nil, fmt.Errorf("creating router: %w", err)
	}
	authMiddleware, err := newAuth(cfg.Auth)
	if err != nil {
		return nil, fmt.Errorf("configuring auth: %w", err)
	}
	proxies, err := config.ParsePrefixes(cfg.Server.TrustedProxies)
	if err != nil {
		return nil, fmt.Errorf("server.trusted_proxies: %w", err)
	}
	next := &state{cfg: cfg, router: r, auth: authMiddleware, proxies: proxies}

	// Keep the limiter, and with it each client's used allowance, when its
	// settings did not change.
	if prev != nil && reflect.DeepEqual(prev.cfg.RateLimit, cfg.RateLimit) && reflect.DeepEqual(prev.proxies, proxies) {
		next.limiter = prev.limiter
	} else if next.limiter, err = s.newLimiter(cfg.RateLimit, proxies); err != nil {
		return nil, err
	}
	return next, nil
}

func (s *Server) newLimiter(cfg *config.RateLimitConfig, proxies []netip.Prefix) (*ratelimit.Limiter, error) {
	if cfg == nil || !cfg.Enabled {
		return nil, nil
	}
	exempt, err := config.ParsePrefixes(cfg.ExemptIPs)
	if err != nil {
		return nil, fmt.Errorf("rate_limit.exempt_ips: %w", err)
	}
	rl := &ratelimit.Config{
		Enabled:         true,
		GlobalRPS:       cfg.GlobalRPS,
		GlobalBurst:     cfg.GlobalBurst,
		PerIPRPS:        cfg.PerIPRPS,
		PerIPBurst:      cfg.PerIPBurst,
		CleanupInterval: cfg.CleanupInterval,
		IPTTL:           cfg.IPTTL,
		TrustedProxies:  proxies,
		ExemptIPs:       exempt,
		OnLimited:       s.metrics.RecordRateLimited,
	}
	for _, pl := range cfg.PathLimits {
		rl.PathLimits = append(rl.PathLimits, ratelimit.PathLimit(pl))
	}
	return ratelimit.New(rl), nil
}

func newAuth(cfg *config.AuthConfig) (*auth.Middleware, error) {
	if !cfg.IsEnabled() {
		return nil, nil
	}
	allow, err := config.ParsePrefixes(cfg.AllowIPs)
	if err != nil {
		return nil, fmt.Errorf("allow_ips: %w", err)
	}
	out := &auth.Config{Enabled: true, AllowIPs: allow}
	for _, key := range cfg.APIKeys {
		entry := auth.APIKeyEntry{Name: key.Name, Key: key.Key}
		for _, p := range key.Permissions {
			entry.Permissions = append(entry.Permissions, auth.Permission(p))
		}
		out.APIKeys = append(out.APIKeys, entry)
	}
	if cfg.JWT != nil {
		jwt := auth.JWTConfig(*cfg.JWT)
		out.JWT = &jwt
	}
	return auth.NewMiddleware(out)
}

func newStats(cfg *config.StatsConfig) *stats.Collector {
	out := stats.DefaultConfig()
	if cfg != nil {
		out.Enabled = cfg.Enabled
		if cfg.BufferSize > 0 {
			out.BufferSize = cfg.BufferSize
		}
		if cfg.SamplingRate > 0 {
			out.SamplingRate = cfg.SamplingRate
		}
	}
	return stats.NewCollector(out)
}

func newTracing(cfg *config.TracingConfig, version string) (*tracing.Provider, error) {
	if cfg == nil || !cfg.Enabled {
		return tracing.NewProvider(context.Background(), nil)
	}
	return tracing.NewProvider(context.Background(), &tracing.Config{
		Enabled:        true,
		Endpoint:       cfg.Endpoint,
		ServiceName:    cfg.ServiceName,
		ServiceVersion: version,
		Environment:    cfg.Environment,
		SamplingRate:   cfg.SamplingRate,
		Insecure:       cfg.Insecure,
	})
}

// ReloadConfig reads the local configuration again. If it is invalid, the
// running configuration stays in place.
func (s *Server) ReloadConfig(path string) error {
	_, err := s.reload(path, "system", "reload")
	return err
}

func (s *Server) reload(path, actor, origin string) (*versioning.ConfigVersion, error) {
	s.applyMu.Lock()
	defer s.applyMu.Unlock()

	start := time.Now()
	_, span := s.tracingProvider.StartConfigReloadSpan(context.Background(), path)
	defer span.End()

	version, err := func() (*versioning.ConfigVersion, error) {
		cfg, err := config.LoadDirectory(path)
		if err != nil {
			return nil, fmt.Errorf("loading config: %w", err)
		}
		// The management listener keeps the address it was started with.
		if !cfg.Auth.IsEnabled() && !cfg.Server.InsecureManagement && !s.startCfg.Server.ManagementIsLoopback() {
			return nil, errors.New("refusing to turn auth off while the management API listens on a non-loopback address")
		}
		s.warnIfRestartNeeded(cfg)
		return s.apply(cfg, change{event: versioning.AuditEventConfigReloaded, configSource: path, actor: actor, origin: origin})
	}()
	s.metrics.RecordConfigReload(err == nil, len(s.state.Load().cfg.Rules), time.Since(start).Seconds())
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "config reload failed")
		return nil, err
	}
	tracing.RecordConfigReload(span, version.Version, version.RulesCount, time.Since(start))
	return version, nil
}

// warnIfRestartNeeded points out changed settings that a reload cannot apply.
func (s *Server) warnIfRestartNeeded(cfg *config.Config) {
	startup := func(c *config.Config) []any {
		server := c.Server
		limit := server.ConnectionsPerIP()
		server.MaxConnectionsPerIP = &limit
		server.TrustedProxies, server.InsecureManagement, server.RequireRules = nil, false, false // applied on reload
		return []any{server, c.Stats, c.Tracing, c.Logging}
	}
	if !reflect.DeepEqual(startup(cfg), startup(s.startCfg)) {
		log.Warn().Msg("Changes to server, stats, tracing or logging settings take effect after a restart")
	}
}

// replaceRules applies rules from a push or a rollback. Auth, server and all
// other settings stay as they are in the local config.
func (s *Server) replaceRules(from *config.Config, c change) (version *versioning.ConfigVersion, changed bool, err error) {
	s.applyMu.Lock()
	defer s.applyMu.Unlock()

	current := s.state.Load().cfg
	next := *current
	next.Version, next.Defaults, next.Rules = from.Version, from.Defaults, from.Rules
	if versioning.Hash(&next) == versioning.Hash(current) {
		return s.versionStore.Current(), false, nil
	}
	version, err = s.apply(&next, c)
	return version, err == nil, err
}

// Start serves requests until ctx is canceled, then drains and shuts down.
func (s *Server) Start(ctx context.Context) error {
	cfg := s.startCfg.Server
	type listener struct {
		name, addr string
		server     *fasthttp.Server
	}
	listeners := []listener{
		{"redirect", net.JoinHostPort("", strconv.Itoa(cfg.Port)), &fasthttp.Server{
			Handler:            s.servePublic,
			Name:               headerValueApp,
			ReadTimeout:        cfg.ReadTimeout,
			WriteTimeout:       cfg.WriteTimeout,
			IdleTimeout:        cfg.IdleTimeout,
			Concurrency:        cfg.MaxConnections,
			MaxConnsPerIP:      cfg.ConnectionsPerIP(),
			MaxRequestsPerConn: 10000,
			CloseOnShutdown:    true,
		}},
		{"management", net.JoinHostPort(cfg.ManagementAddress, strconv.Itoa(cfg.ManagementPort)), &fasthttp.Server{
			Handler:            s.handleManagement,
			Name:               headerValueApp + "-mgmt",
			ReadTimeout:        10 * time.Second,
			WriteTimeout:       10 * time.Second,
			MaxRequestBodySize: maxPushBytes,
			CloseOnShutdown:    true,
		}},
	}
	if cfg.HealthAddress != "" {
		listeners = append(listeners, listener{"health", cfg.HealthAddress, &fasthttp.Server{
			Handler:         s.handleHealthOnly,
			Name:            headerValueApp + "-health",
			ReadTimeout:     5 * time.Second,
			WriteTimeout:    5 * time.Second,
			CloseOnShutdown: true,
		}})
	}

	errChan := make(chan error, len(listeners))
	for _, l := range listeners {
		ln, err := new(net.ListenConfig).Listen(context.Background(), "tcp", l.addr)
		if err != nil {
			return fmt.Errorf("%s server: %w", l.name, err)
		}
		defer ln.Close()
		log.Info().Str("server", l.name).Stringer("addr", ln.Addr()).Msg("Listening")
		go func() {
			if err := l.server.Serve(ln); err != nil {
				errChan <- fmt.Errorf("%s server: %w", l.name, err)
			}
		}()
	}

	select {
	case err := <-errChan:
		return err
	case <-ctx.Done():
	}

	// Report not-ready first, so that load balancers stop sending requests
	// before the listeners close.
	s.draining.Store(true)
	if cfg.DrainDelay != nil && *cfg.DrainDelay > 0 {
		log.Info().Dur("delay_ms", *cfg.DrainDelay).Msg("Draining before shutdown")
		time.Sleep(*cfg.DrainDelay)
	}
	log.Info().Msg("Shutting down servers")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	for _, l := range listeners {
		if err := l.server.ShutdownWithContext(shutdownCtx); err != nil {
			log.Warn().Err(err).Str("server", l.name).Msg("Requests were still open at shutdown")
		}
	}
	if err := s.tracingProvider.Shutdown(shutdownCtx); err != nil {
		log.Error().Err(err).Msg("Failed to shut down tracing provider")
	}
	if limiter := s.state.Load().limiter; limiter != nil {
		limiter.Close()
	}
	return nil
}

// spanFor starts a request span, or returns nil when tracing is off.
func (s *Server) spanFor(method, path, host string) trace.Span {
	if !s.tracingProvider.IsEnabled() {
		return nil
	}
	_, span := s.tracingProvider.StartRequestSpan(context.Background(), method, path, host)
	return span
}

// Config returns the configuration in effect. It must not be modified.
func (s *Server) Config() *config.Config { return s.state.Load().cfg }
