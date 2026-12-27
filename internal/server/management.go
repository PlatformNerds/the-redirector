package server

import (
	"encoding/json"
	"expvar"
	"fmt"
	"net/http"
	"net/http/pprof"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/rs/zerolog/log"
	"github.com/valyala/fasthttp"
	"github.com/valyala/fasthttp/fasthttpadaptor"

	"github.com/PlatformNerds/the-redirector/internal/auth"
	"github.com/PlatformNerds/the-redirector/internal/config"
	"github.com/PlatformNerds/the-redirector/internal/versioning"
)

// endpoint is one management API operation. A path ending in "/" matches
// everything below it.
type endpoint struct {
	method  string
	path    string
	perm    auth.Permission
	handler func(*Server, *fasthttp.RequestCtx)
}

var endpoints = []endpoint{
	{"GET", "/metrics", auth.PermissionStatsRead, (*Server).handleMetrics},

	{"GET", "/api/v1/config", auth.PermissionRead, (*Server).handleConfig},
	{"POST", "/api/v1/config", auth.PermissionWrite, (*Server).handlePush},
	{"GET", "/api/v1/rules", auth.PermissionRead, (*Server).handleRules},
	{"POST", "/api/v1/reload", auth.PermissionReload, (*Server).handleReload},
	{"GET", "/api/v1/versions", auth.PermissionRead, (*Server).handleVersions},
	{"GET", "/api/v1/versions/current", auth.PermissionRead, (*Server).handleCurrentVersion},
	{"POST", "/api/v1/rollback", auth.PermissionWrite, (*Server).handleRollback},
	{"GET", "/api/v1/audit", auth.PermissionRead, (*Server).handleAudit},

	{"GET", "/stats", auth.PermissionStatsRead, (*Server).handleStats},
	{"GET", "/stats/live", auth.PermissionStatsRead, (*Server).handleStatsLive},
	{"GET", "/stats/rule/", auth.PermissionStatsRead, (*Server).handleStatsRule},
	{"POST", "/stats/enable", auth.PermissionStatsWrite, (*Server).handleStatsEnable},
	{"POST", "/stats/disable", auth.PermissionStatsWrite, (*Server).handleStatsDisable},
	{"POST", "/stats/reset", auth.PermissionStatsWrite, (*Server).handleStatsReset},

	{"GET", "/debug/config", auth.PermissionAdmin, (*Server).handleDebugConfig},
	{"GET", "/debug/rules", auth.PermissionAdmin, (*Server).handleDebugRules},
	{"GET", "/debug/runtime", auth.PermissionAdmin, (*Server).handleDebugRuntime},
}

// profilingEndpoints are served only when server.enable_pprof is set.
var profilingEndpoints = []endpoint{
	{"GET", "/debug/vars", auth.PermissionAdmin, adapt(expvar.Handler())},
	{"GET", "/debug/pprof/cmdline", auth.PermissionAdmin, adapt(http.HandlerFunc(pprof.Cmdline))},
	{"GET", "/debug/pprof/profile", auth.PermissionAdmin, adapt(http.HandlerFunc(pprof.Profile))},
	{"GET", "/debug/pprof/symbol", auth.PermissionAdmin, adapt(http.HandlerFunc(pprof.Symbol))},
	{"GET", "/debug/pprof/trace", auth.PermissionAdmin, adapt(http.HandlerFunc(pprof.Trace))},
	{"GET", "/debug/pprof/", auth.PermissionAdmin, adapt(http.HandlerFunc(pprof.Index))},
}

func adapt(h http.Handler) func(*Server, *fasthttp.RequestCtx) {
	handler := fasthttpadaptor.NewFastHTTPHandler(h)
	return func(_ *Server, ctx *fasthttp.RequestCtx) { handler(ctx) }
}

// find returns the endpoint for a request. If only the method is wrong, it
// returns an endpoint for the path and ok is false.
func find(list []endpoint, method, path string) (found *endpoint, ok bool) {
	if method == "HEAD" {
		method = "GET"
	}
	for i := range list {
		e := &list[i]
		if e.path == path || (strings.HasSuffix(e.path, "/") && strings.HasPrefix(path, e.path)) {
			if e.method == method {
				return e, true
			}
			if found == nil {
				found = e
			}
		}
	}
	return found, false
}

// handleManagement authenticates, authorizes and dispatches API requests.
func (s *Server) handleManagement(ctx *fasthttp.RequestCtx) {
	path, method := string(ctx.Path()), string(ctx.Method())

	// Probes carry no credentials.
	if path == "/health" || path == "/ready" {
		s.handleHealthOnly(ctx)
		return
	}

	found, ok := find(endpoints, method, path)
	if found == nil && s.startCfg.Server.EnablePprof {
		found, ok = find(profilingEndpoints, method, path)
	}
	if found == nil {
		writeError(ctx, fasthttp.StatusNotFound, "not found")
		return
	}

	st := s.state.Load()
	if !st.auth.IsEnabled() && !config.IsLoopbackHost(string(ctx.Request.Header.Host())) &&
		(!st.cfg.Server.InsecureManagement || s.startCfg.Server.ManagementIsLoopback()) {
		// Without credentials, a web page could use DNS rebinding to get here.
		writeError(ctx, fasthttp.StatusForbidden, "without auth, the Host has to be localhost or a loopback address")
		return
	}
	public := path == "/metrics" && st.cfg.Auth != nil && st.cfg.Auth.PublicMetrics
	if !public && !authorize(ctx, st.auth, found.perm) {
		return
	}
	if !ok {
		ctx.Response.Header.Set(fasthttp.HeaderAllow, found.method)
		writeError(ctx, fasthttp.StatusMethodNotAllowed, "method not allowed, use "+found.method)
		return
	}
	// Browsers add Origin to cross-site POSTs. No API client needs it, so
	// refusing it keeps web pages from driving an unauthenticated API.
	if found.method == "POST" && len(ctx.Request.Header.Peek(fasthttp.HeaderOrigin)) > 0 {
		writeError(ctx, fasthttp.StatusForbidden, "requests from browsers are not accepted")
		return
	}
	found.handler(s, ctx)
}

// authorize checks credentials and permission. It sends the error response
// and returns false if the request may not proceed.
func authorize(ctx *fasthttp.RequestCtx, m *auth.Middleware, perm auth.Permission) bool {
	if !m.IsEnabled() {
		return true
	}
	principal, err := m.Authenticate(ctx)
	if err != nil {
		log.Debug().Err(err).Str("path", string(ctx.Path())).Msg("Authentication failed")
		if challenge := m.Challenge(); challenge != "" {
			ctx.Response.Header.Set(fasthttp.HeaderWWWAuthenticate, challenge)
		}
		writeError(ctx, fasthttp.StatusUnauthorized, "authentication required")
		return false
	}
	if !principal.HasPermission(perm) {
		writeError(ctx, fasthttp.StatusForbidden, "permission denied: "+string(perm))
		return false
	}
	ctx.SetUserValue("principal", principal)
	return true
}

func actor(ctx *fasthttp.RequestCtx) string {
	if p, ok := ctx.UserValue("principal").(*auth.Principal); ok {
		return p.ID
	}
	return "anonymous"
}

func writeJSON(ctx *fasthttp.RequestCtx, status int, v any) {
	data, err := json.Marshal(v)
	if err != nil {
		log.Error().Err(err).Msg("Failed to encode response")
		status, data = fasthttp.StatusInternalServerError, []byte(`{"error":"internal error"}`)
	}
	ctx.SetStatusCode(status)
	ctx.SetContentType("application/json")
	ctx.SetBody(data)
}

func writeError(ctx *fasthttp.RequestCtx, status int, message string) {
	writeJSON(ctx, status, map[string]string{"error": message})
}

// Health

// handleHealthOnly serves the probe endpoints and nothing else.
func (s *Server) handleHealthOnly(ctx *fasthttp.RequestCtx) {
	switch string(ctx.Path()) {
	case "/health":
		writeJSON(ctx, fasthttp.StatusOK, map[string]string{"status": "healthy"})
	case "/ready":
		if s.draining.Load() {
			writeJSON(ctx, fasthttp.StatusServiceUnavailable, map[string]string{"status": "draining"})
			return
		}
		if cfg := s.Config(); cfg.Server.RequireRules && len(cfg.Rules) == 0 {
			writeJSON(ctx, fasthttp.StatusServiceUnavailable, map[string]string{"status": "no rules"})
			return
		}
		writeJSON(ctx, fasthttp.StatusOK, map[string]string{"status": "ready"})
	default:
		writeError(ctx, fasthttp.StatusNotFound, "not found")
	}
}

func (s *Server) handleMetrics(ctx *fasthttp.RequestCtx) { s.promHandler(ctx) }

// Configuration

func (s *Server) handleConfig(ctx *fasthttp.RequestCtx) {
	cfg := s.state.Load().cfg
	writeJSON(ctx, fasthttp.StatusOK, map[string]any{"version": cfg.Version, "rules_count": len(cfg.Rules)})
}

func (s *Server) handleRules(ctx *fasthttp.RequestCtx) {
	writeJSON(ctx, fasthttp.StatusOK, map[string]any{"count": len(s.state.Load().cfg.Rules)})
}

// handlePush validates the rules in the request body and applies them. They
// live in memory: a restart or a reload returns to the local config.
func (s *Server) handlePush(ctx *fasthttp.RequestCtx) {
	if !s.state.Load().auth.IsEnabled() {
		writeError(ctx, fasthttp.StatusForbidden, "pushing config requires auth to be enabled")
		return
	}
	cfg, err := config.ParseRules(ctx.PostBody())
	if err != nil {
		writeError(ctx, fasthttp.StatusUnprocessableEntity, "invalid config: "+err.Error())
		return
	}
	version, changed, err := s.replaceRules(cfg, change{
		event: versioning.AuditEventConfigPushed, configSource: "push", actor: actor(ctx), origin: ctx.RemoteIP().String(),
	})
	if err != nil {
		writeError(ctx, fasthttp.StatusUnprocessableEntity, "config not applied: "+err.Error())
		return
	}
	status := "applied"
	if !changed {
		status = "unchanged"
	}
	writeJSON(ctx, fasthttp.StatusOK, map[string]any{
		"status": status, "version": version.Version, "hash": version.Hash, "rules_count": version.RulesCount,
	})
}

func (s *Server) handleReload(ctx *fasthttp.RequestCtx) {
	if s.configPath == "" {
		writeError(ctx, fasthttp.StatusServiceUnavailable, "config path not set")
		return
	}
	// The body used to be ignored silently, so clients that sent a config
	// believed it was in effect.
	if len(ctx.PostBody()) > 0 {
		writeError(ctx, fasthttp.StatusBadRequest, "reload re-reads the local config and takes no body; use POST /api/v1/config to push rules")
		return
	}
	start := time.Now()
	version, err := s.reload(s.configPath, actor(ctx), ctx.RemoteIP().String())
	if err != nil {
		writeError(ctx, fasthttp.StatusInternalServerError, "reload failed: "+err.Error())
		return
	}
	writeJSON(ctx, fasthttp.StatusOK, map[string]any{
		"status": "reloaded", "rules_count": version.RulesCount, "duration_ms": time.Since(start).Milliseconds(),
	})
}

func (s *Server) handleVersions(ctx *fasthttp.RequestCtx) {
	writeJSON(ctx, fasthttp.StatusOK, s.versionStore.List())
}

func (s *Server) handleCurrentVersion(ctx *fasthttp.RequestCtx) {
	current := s.versionStore.Current()
	if current == nil {
		writeError(ctx, fasthttp.StatusNotFound, "no version available")
		return
	}
	writeJSON(ctx, fasthttp.StatusOK, current)
}

// handleRollback restores the rules of an earlier version. Like a push, it
// lasts until the next reload or restart.
func (s *Server) handleRollback(ctx *fasthttp.RequestCtx) {
	var req struct {
		Version int `json:"version"`
	}
	if err := json.Unmarshal(ctx.PostBody(), &req); err != nil || req.Version < 1 {
		writeError(ctx, fasthttp.StatusBadRequest, `invalid request body, expected {"version": N} with N >= 1`)
		return
	}
	target := s.versionStore.Get(req.Version)
	if target == nil {
		writeError(ctx, fasthttp.StatusNotFound, fmt.Sprintf("version %d not found", req.Version))
		return
	}
	version, _, err := s.replaceRules(target.Config, change{
		event:        versioning.AuditEventConfigRollback,
		configSource: fmt.Sprintf("rollback:%d", req.Version),
		actor:        actor(ctx),
		origin:       ctx.RemoteIP().String(),
	})
	if err != nil {
		writeError(ctx, fasthttp.StatusInternalServerError, "rollback failed: "+err.Error())
		return
	}
	writeJSON(ctx, fasthttp.StatusOK, map[string]any{
		"status": "rolled_back", "from_version": req.Version, "new_version": version.Version, "rules_count": version.RulesCount,
	})
}

func (s *Server) handleAudit(ctx *fasthttp.RequestCtx) {
	writeJSON(ctx, fasthttp.StatusOK, s.auditLog.Recent(limitParam(ctx)))
}

func limitParam(ctx *fasthttp.RequestCtx) int {
	if n, err := strconv.Atoi(string(ctx.QueryArgs().Peek("limit"))); err == nil && n > 0 {
		return n
	}
	return 100
}

// Stats

func (s *Server) handleStats(ctx *fasthttp.RequestCtx) {
	writeJSON(ctx, fasthttp.StatusOK, s.stats.GetSummary())
}

func (s *Server) handleStatsLive(ctx *fasthttp.RequestCtx) {
	writeJSON(ctx, fasthttp.StatusOK, s.stats.GetRecentRequests(limitParam(ctx)))
}

func (s *Server) handleStatsRule(ctx *fasthttp.RequestCtx) {
	ruleStats, found := s.stats.GetRuleStats(strings.TrimPrefix(string(ctx.Path()), "/stats/rule/"))
	if !found {
		writeError(ctx, fasthttp.StatusNotFound, "rule not found")
		return
	}
	writeJSON(ctx, fasthttp.StatusOK, ruleStats)
}

func (s *Server) handleStatsEnable(ctx *fasthttp.RequestCtx) {
	s.stats.Enable()
	writeJSON(ctx, fasthttp.StatusOK, map[string]string{"status": "enabled"})
}

func (s *Server) handleStatsDisable(ctx *fasthttp.RequestCtx) {
	s.stats.Disable()
	writeJSON(ctx, fasthttp.StatusOK, map[string]string{"status": "disabled"})
}

func (s *Server) handleStatsReset(ctx *fasthttp.RequestCtx) {
	s.stats.Reset()
	writeJSON(ctx, fasthttp.StatusOK, map[string]string{"status": "reset"})
}

// Debug

// handleDebugConfig shows the effective settings without any secrets.
func (s *Server) handleDebugConfig(ctx *fasthttp.RequestCtx) {
	cfg := s.state.Load().cfg
	drain := time.Duration(0)
	if cfg.Server.DrainDelay != nil {
		drain = *cfg.Server.DrainDelay
	}
	out := map[string]any{
		"version": cfg.Version,
		"server": map[string]any{
			"port":                cfg.Server.Port,
			"management_address":  cfg.Server.ManagementAddress,
			"management_port":     cfg.Server.ManagementPort,
			"insecure_management": cfg.Server.InsecureManagement,
			"health_address":      cfg.Server.HealthAddress,
			"enable_pprof":        cfg.Server.EnablePprof,
			"trusted_proxies":     cfg.Server.TrustedProxies,
			"read_timeout":        cfg.Server.ReadTimeout.String(),
			"write_timeout":       cfg.Server.WriteTimeout.String(),
			"idle_timeout":        cfg.Server.IdleTimeout.String(),
			"drain_delay":         drain.String(),
			"max_connections":     cfg.Server.MaxConnections,
		},
		"defaults": map[string]any{
			"status_code": cfg.Defaults.StatusCode, "preserve_query": cfg.Defaults.PreserveQuery,
		},
		"rules_count": len(cfg.Rules),
	}
	if c := cfg.Stats; c != nil {
		out["stats"] = map[string]any{"enabled": c.Enabled, "buffer_size": c.BufferSize, "sampling_rate": c.SamplingRate}
	}
	if c := cfg.Auth; c != nil {
		out["auth"] = map[string]any{
			"enabled": c.Enabled, "api_key_count": len(c.APIKeys), "jwt_enabled": c.JWT != nil && c.JWT.Enabled,
			"allow_ips": c.AllowIPs, "public_metrics": c.PublicMetrics,
		}
	}
	if c := cfg.Tracing; c != nil {
		out["tracing"] = map[string]any{
			"enabled": c.Enabled, "endpoint": c.Endpoint, "service_name": c.ServiceName, "sampling_rate": c.SamplingRate,
		}
	}
	if c := cfg.RateLimit; c != nil {
		out["rate_limit"] = map[string]any{
			"enabled": c.Enabled, "global_rps": c.GlobalRPS, "per_ip_rps": c.PerIPRPS, "path_limits_count": len(c.PathLimits),
		}
	}
	writeJSON(ctx, fasthttp.StatusOK, out)
}

func (s *Server) handleDebugRules(ctx *fasthttp.RequestCtx) {
	st := s.state.Load()
	type ruleInfo struct {
		ID       string `json:"id"`
		Type     string `json:"type"`
		Path     string `json:"path,omitempty"`
		Pattern  string `json:"pattern,omitempty"`
		Host     string `json:"host,omitempty"`
		To       string `json:"to,omitempty"`
		Status   int    `json:"status"`
		Priority int    `json:"priority"`
	}
	rules := make([]ruleInfo, len(st.cfg.Rules))
	for i, r := range st.cfg.Rules {
		rules[i] = ruleInfo{
			ID: r.ID, Type: string(r.Match.Type), Path: r.Match.Path, Pattern: r.Match.Pattern, Host: r.Match.Host,
			To: r.Redirect.GetLocation(), Status: r.Redirect.Status, Priority: r.Priority,
		}
	}
	writeJSON(ctx, fasthttp.StatusOK, map[string]any{
		"count": len(rules), "router_stats": st.router.GetStats(), "rules": rules,
	})
}

func (s *Server) handleDebugRuntime(ctx *fasthttp.RequestCtx) {
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	writeJSON(ctx, fasthttp.StatusOK, map[string]any{
		"go": map[string]any{
			"version":    runtime.Version(),
			"num_cpu":    runtime.NumCPU(),
			"gomaxprocs": runtime.GOMAXPROCS(0),
			"goroutines": runtime.NumGoroutine(),
		},
		"memory": map[string]any{
			"alloc_bytes":       m.Alloc,
			"total_alloc_bytes": m.TotalAlloc,
			"sys_bytes":         m.Sys,
			"heap_alloc_bytes":  m.HeapAlloc,
			"heap_sys_bytes":    m.HeapSys,
			"heap_idle_bytes":   m.HeapIdle,
			"heap_inuse_bytes":  m.HeapInuse,
			"stack_inuse_bytes": m.StackInuse,
			"num_gc":            m.NumGC,
			"last_gc_ns":        m.LastGC,
		},
		"uptime": time.Since(s.startTime).Round(time.Second).String(),
	})
}
