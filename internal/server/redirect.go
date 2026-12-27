package server

import (
	"time"

	"github.com/rs/zerolog/log"
	"github.com/valyala/fasthttp"

	"github.com/PlatformNerds/the-redirector/internal/clientip"
	"github.com/PlatformNerds/the-redirector/internal/config"
	"github.com/PlatformNerds/the-redirector/internal/ratelimit"
	"github.com/PlatformNerds/the-redirector/internal/stats"
	"github.com/PlatformNerds/the-redirector/internal/tracing"
)

const (
	headerRedirectedBy = "X-Redirected-By"
	headerMatchedBy    = "X-Matched-By"
	headerRuleID       = "X-Rule-ID"
	headerValueApp     = "the-redirector"
)

// servePublic is the entry point of the public port.
func (s *Server) servePublic(ctx *fasthttp.RequestCtx) {
	if limiter := s.state.Load().limiter; limiter != nil && !limiter.Allow(ctx) {
		ratelimit.SendTooManyRequests(ctx)
		return
	}
	s.handleRedirect(ctx)
}

// handleRedirect answers a request from the rules. Rules may use any HTTP
// status code, not just redirects.
func (s *Server) handleRedirect(ctx *fasthttp.RequestCtx) {
	start := time.Now()
	st := s.state.Load()
	path := string(ctx.Path())
	host := string(ctx.Host())
	method := string(ctx.Method())

	span := s.spanFor(method, path, host)
	if span != nil {
		defer span.End()
		span.SetAttributes(tracing.AttrClientIP.String(clientip.FromRequest(ctx, st.proxies).String()))
	}

	s.metrics.IncrementInFlight()
	defer s.metrics.DecrementInFlight()

	// Reject unknown domains before evaluating any rule.
	if !st.router.IsAllowedHost(host) {
		s.metrics.RecordHostRejected()
		log.Debug().Str("host", host).Msg("Rejected unknown host")
		ctx.SetStatusCode(fasthttp.StatusMisdirectedRequest)
		ctx.SetBodyString("Misdirected Request")
		return
	}

	rule, captures := st.router.Match(host, path)
	destination := respond(ctx, rule, path, captures)

	if span != nil {
		if rule == nil {
			tracing.RecordNoMatch(span)
		} else {
			tracing.RecordRuleMatch(span, rule.ID, string(rule.Match.Type), destination, ctx.Response.StatusCode())
		}
	}

	duration := time.Since(start)
	status := ctx.Response.StatusCode()
	ruleID := ""
	if rule != nil {
		ruleID = rule.ID
		s.metrics.RecordRuleMatch(ruleID, string(rule.Match.Type))
	}
	s.metrics.RecordRequest(method, status, ruleID, duration.Seconds(), len(ctx.Response.Body()))
	if s.stats != nil && s.stats.IsEnabled() {
		s.stats.Record(stats.RequestRecord{
			Timestamp:   start,
			Path:        path,
			Host:        host,
			Status:      status,
			RuleID:      ruleID,
			Destination: destination,
			LatencyUs:   duration.Microseconds(),
			ClientIP:    clientip.FromRequest(ctx, st.proxies).String(),
		})
	}
}

// respond writes the response for the matched rule and returns the
// destination, if it is a redirect.
func respond(ctx *fasthttp.RequestCtx, rule *config.Rule, path string, captures []string) string {
	if rule == nil {
		ctx.SetStatusCode(fasthttp.StatusNotFound)
		ctx.SetBodyString("Not Found")
		return ""
	}

	destination := ""
	if rule.Redirect.IsRedirect() {
		var err error
		destination, err = rule.Location(path, captures, string(ctx.URI().QueryString()))
		if err != nil {
			log.Debug().Err(err).Str("path", path).Str("rule_id", rule.ID).Msg("Rejected request")
			ctx.SetStatusCode(fasthttp.StatusBadRequest)
			ctx.SetBodyString("Bad Request")
			return ""
		}
	}

	for key, value := range rule.Redirect.Headers {
		ctx.Response.Header.Set(key, value)
	}
	ctx.Response.Header.Set(headerRuleID, rule.ID)
	ctx.SetStatusCode(rule.Redirect.Status)
	if destination == "" {
		ctx.Response.Header.Set(headerMatchedBy, headerValueApp)
		ctx.SetBodyString(rule.Redirect.Body)
		return ""
	}
	// Set Location directly: ctx.Redirect would make a relative destination
	// absolute using the client-supplied Host header.
	ctx.Response.Header.Set(headerRedirectedBy, headerValueApp)
	ctx.Response.Header.Set(fasthttp.HeaderLocation, destination)
	log.Debug().Str("path", path).Str("destination", destination).Str("rule_id", rule.ID).Msg("Redirect")
	return destination
}
