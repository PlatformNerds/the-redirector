// Package ratelimit provides rate limiting middleware for the redirector.
package ratelimit

import (
	"container/list"
	"net/netip"
	"strings"
	"sync"
	"time"

	"github.com/valyala/fasthttp"
	"golang.org/x/time/rate"

	"github.com/PlatformNerds/the-redirector/internal/clientip"
)

// maxClients bounds how many client addresses are tracked. When the limit is
// reached, the client that has been idle the longest is forgotten.
const maxClients = 100_000

// Config configures rate limiting. An RPS of zero or less disables that limit.
type Config struct {
	Enabled bool

	// Global rate limit (requests per second across all clients)
	GlobalRPS   float64
	GlobalBurst int

	// Per-client rate limit. IPv6 clients are grouped by /64.
	PerIPRPS   float64
	PerIPBurst int

	// PathLimits are shared by all clients of a path.
	PathLimits []PathLimit

	CleanupInterval time.Duration // how often idle clients are forgotten
	IPTTL           time.Duration // idle time after which a client is forgotten

	// TrustedProxies are the proxies whose X-Forwarded-For entries are believed.
	TrustedProxies []netip.Prefix
	// ExemptIPs bypass rate limiting.
	ExemptIPs []netip.Prefix

	// OnLimited, if set, is called with the scope of each rejected request:
	// "per_ip", "path" or "global".
	OnLimited func(scope string)
}

// PathLimit limits an exact path, or a prefix when Path ends in "*".
type PathLimit struct {
	Path  string
	RPS   float64
	Burst int
}

// DefaultConfig returns sensible defaults.
func DefaultConfig() *Config {
	return &Config{
		GlobalRPS:       10000,
		GlobalBurst:     20000,
		PerIPRPS:        100,
		PerIPBurst:      200,
		CleanupInterval: 5 * time.Minute,
		IPTTL:           10 * time.Minute,
	}
}

type client struct {
	key        netip.Prefix
	limiter    *rate.Limiter
	lastAccess time.Time
}

// Limiter provides rate limiting functionality.
type Limiter struct {
	cfg          *Config
	global       *rate.Limiter
	pathLimiters map[string]*rate.Limiter
	maxClients   int

	mu      sync.Mutex
	clients map[netip.Prefix]*list.Element // of *client
	recent  *list.List                     // most recently used first

	stop     chan struct{}
	stopOnce sync.Once
}

// New creates a new rate limiter. Close it to stop its cleanup goroutine.
func New(cfg *Config) *Limiter {
	if cfg == nil {
		cfg = DefaultConfig()
	}
	l := &Limiter{
		cfg:          cfg,
		pathLimiters: make(map[string]*rate.Limiter),
		maxClients:   maxClients,
		clients:      make(map[netip.Prefix]*list.Element),
		recent:       list.New(),
		stop:         make(chan struct{}),
	}
	if cfg.GlobalRPS > 0 {
		l.global = rate.NewLimiter(rate.Limit(cfg.GlobalRPS), cfg.GlobalBurst)
	}
	for _, pl := range cfg.PathLimits {
		l.pathLimiters[pl.Path] = rate.NewLimiter(rate.Limit(pl.RPS), pl.Burst)
	}
	if cfg.CleanupInterval > 0 && cfg.IPTTL > 0 {
		go l.cleanupLoop()
	}
	return l
}

func (l *Limiter) cleanupLoop() {
	ticker := time.NewTicker(l.cfg.CleanupInterval)
	defer ticker.Stop()
	for {
		select {
		case <-l.stop:
			return
		case <-ticker.C:
			l.cleanup()
		}
	}
}

// cleanup forgets clients that have been idle for longer than the TTL.
func (l *Limiter) cleanup() {
	l.mu.Lock()
	defer l.mu.Unlock()
	for e := l.recent.Back(); e != nil && time.Since(e.Value.(*client).lastAccess) > l.cfg.IPTTL; e = l.recent.Back() {
		l.forget(e)
	}
}

func (l *Limiter) forget(e *list.Element) {
	delete(l.clients, e.Value.(*client).key)
	l.recent.Remove(e)
}

// Allow checks if a request should be allowed. The per-client limit is checked
// first, so that one noisy client cannot use up the shared limits.
func (l *Limiter) Allow(ctx *fasthttp.RequestCtx) bool {
	if !l.cfg.Enabled {
		return true
	}

	ip := clientip.FromRequest(ctx, l.cfg.TrustedProxies)
	for _, p := range l.cfg.ExemptIPs {
		if p.Contains(ip) {
			return true
		}
	}

	if l.cfg.PerIPRPS > 0 && !l.allowClient(ip) {
		return l.reject("per_ip")
	}
	if limiter := l.pathLimiter(string(ctx.Path())); limiter != nil && !limiter.Allow() {
		return l.reject("path")
	}
	if l.global != nil && !l.global.Allow() {
		return l.reject("global")
	}
	return true
}

func (l *Limiter) reject(scope string) bool {
	if l.cfg.OnLimited != nil {
		l.cfg.OnLimited(scope)
	}
	return false
}

func (l *Limiter) allowClient(ip netip.Addr) bool {
	// A single IPv6 customer usually controls a whole /64.
	bits := ip.BitLen()
	if ip.Is6() {
		bits = 64
	}
	key, err := ip.Prefix(bits)
	if err != nil { // no usable address; share one bucket
		key = netip.Prefix{}
	}

	now := time.Now()
	l.mu.Lock()
	defer l.mu.Unlock()
	e, ok := l.clients[key]
	if ok {
		l.recent.MoveToFront(e)
	} else {
		if len(l.clients) >= l.maxClients {
			l.forget(l.recent.Back())
		}
		e = l.recent.PushFront(&client{
			key:     key,
			limiter: rate.NewLimiter(rate.Limit(l.cfg.PerIPRPS), l.cfg.PerIPBurst),
		})
		l.clients[key] = e
	}
	c := e.Value.(*client)
	c.lastAccess = now
	return c.limiter.AllowN(now, 1)
}

// pathLimiter returns the limiter for an exact path, or for the longest
// matching prefix.
func (l *Limiter) pathLimiter(path string) *rate.Limiter {
	if limiter, ok := l.pathLimiters[path]; ok {
		return limiter
	}
	var best *rate.Limiter
	longest := -1
	for pattern, limiter := range l.pathLimiters {
		prefix, isPrefix := strings.CutSuffix(pattern, "*")
		if isPrefix && len(prefix) > longest && strings.HasPrefix(path, prefix) {
			best, longest = limiter, len(prefix)
		}
	}
	return best
}

// Middleware wraps a handler with rate limiting.
func (l *Limiter) Middleware(handler fasthttp.RequestHandler) fasthttp.RequestHandler {
	return func(ctx *fasthttp.RequestCtx) {
		if !l.Allow(ctx) {
			SendTooManyRequests(ctx)
			return
		}
		handler(ctx)
	}
}

// SendTooManyRequests sends a 429 response.
func SendTooManyRequests(ctx *fasthttp.RequestCtx) {
	ctx.SetStatusCode(fasthttp.StatusTooManyRequests)
	ctx.SetContentType("application/json")
	ctx.Response.Header.Set("Retry-After", "1")
	ctx.SetBodyString(`{"error":"too_many_requests","message":"Rate limit exceeded. Please try again later."}`)
}

// Close stops the cleanup goroutine. It may be called more than once.
func (l *Limiter) Close() {
	l.stopOnce.Do(func() { close(l.stop) })
}

// Stats returns current rate limiter statistics.
func (l *Limiter) Stats() Stats {
	l.mu.Lock()
	defer l.mu.Unlock()
	return Stats{ActiveIPLimiters: len(l.clients), PathLimiters: len(l.pathLimiters)}
}

// Stats contains rate limiter statistics.
type Stats struct {
	ActiveIPLimiters int `json:"active_ip_limiters"`
	PathLimiters     int `json:"path_limiters"`
}
