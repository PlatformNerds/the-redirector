package syncer

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/prometheus/client_golang/prometheus/promhttp"
	"github.com/rs/zerolog/log"

	"github.com/PlatformNerds/the-redirector/internal/config"
)

const (
	// maxWebhookBody is the most GitHub sends.
	maxWebhookBody = 25 << 20
	// webhookSyncTimeout bounds a sync that a webhook waits for.
	webhookSyncTimeout = 45 * time.Second
)

type listeners struct {
	servers []*http.Server
	failed  chan error
}

// listen starts the webhook and monitoring listeners. An address that cannot
// be used is an error right away.
func (s *Syncer) listen() (*listeners, error) {
	l := &listeners{failed: make(chan error, 2)}
	if s.cfg.Webhook.Enabled {
		mux := http.NewServeMux()
		mux.Handle("/webhook", &webhookHandler{secret: []byte(s.cfg.Webhook.Secret), sync: s.Sync, health: s.Health})
		mux.HandleFunc("GET /health", s.handleHealth)
		if err := l.start("webhook", fmt.Sprintf(":%d", s.cfg.Webhook.Port), mux); err != nil {
			return nil, err
		}
	}
	if s.cfg.Monitoring.enabled() {
		if err := l.start("monitoring", s.cfg.Monitoring.Address, s.monitoringHandler()); err != nil {
			l.shutdown()
			return nil, err
		}
	}
	return l, nil
}

func (l *listeners) start(name, addr string, handler http.Handler) error {
	ln, err := new(net.ListenConfig).Listen(context.Background(), "tcp", addr)
	if err != nil {
		return fmt.Errorf("%s listener: %w", name, err)
	}
	srv := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      webhookSyncTimeout + 45*time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    32 << 10,
	}
	l.servers = append(l.servers, srv)
	go func() {
		if err := srv.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
			l.failed <- fmt.Errorf("%s listener: %w", name, err)
		}
	}()
	log.Info().Str("address", ln.Addr().String()).Msgf("Serving %s", name)
	return nil
}

func (l *listeners) shutdown() {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for _, srv := range l.servers {
		_ = srv.Shutdown(ctx)
	}
}

func (s *Syncer) monitoringHandler() http.Handler {
	protected := http.NewServeMux()
	protected.HandleFunc("GET /status", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, s.GetStatus())
	})
	if s.metrics != nil && s.metrics.Gatherer != nil {
		protected.Handle("GET /metrics", promhttp.HandlerFor(s.metrics.Gatherer, promhttp.HandlerOpts{EnableOpenMetrics: true}))
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", s.handleHealth)
	mux.Handle("/", requireToken(s.cfg.Monitoring.Token, protected))
	return mux
}

func requireToken(token string, next http.Handler) http.Handler {
	if token == "" {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// Otherwise a web page could use DNS rebinding to get here.
			if !config.IsLoopbackHost(r.Host) {
				writeJSON(w, http.StatusForbidden, map[string]string{"error": "without a token, the Host has to be localhost or a loopback address"})
				return
			}
			next.ServeHTTP(w, r)
		})
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || !equal(got, token) {
			w.Header().Set("WWW-Authenticate", "Bearer")
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
			return
		}
		next.ServeHTTP(w, r)
	})
}

// handleHealth needs no credentials, so it does not say what is wrong. A
// restart does not help against a failing source, so only a stall is an error.
func (s *Syncer) handleHealth(w http.ResponseWriter, _ *http.Request) {
	health, status := s.Health(), http.StatusOK
	if health == "stalled" {
		status = http.StatusServiceUnavailable
	}
	writeJSON(w, status, map[string]string{"status": health})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// equal compares in constant time, without revealing the length.
func equal(a, b string) bool {
	x, y := sha256.Sum256([]byte(a)), sha256.Sum256([]byte(b))
	return subtle.ConstantTimeCompare(x[:], y[:]) == 1
}

// webhookHandler starts a sync for authentic GitHub and GitLab webhooks. The
// payload only has to be authentic, its content is not used.
type webhookHandler struct {
	secret []byte
	sync   func(context.Context) error
	health func() string
}

func (h *webhookHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxWebhookBody)
	if err := h.authenticate(r); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			http.Error(w, "Payload too large", http.StatusRequestEntityTooLarge)
			return
		}
		log.Warn().Err(err).Str("remote", r.RemoteAddr).Msg("Rejected webhook")
		http.Error(w, "Forbidden", http.StatusForbidden)
		return
	}

	if r.Header.Get("X-GitHub-Event") == "ping" {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok", "message": "pong"})
		return
	}
	log.Info().Str("github", r.Header.Get("X-GitHub-Event")).Str("gitlab", r.Header.Get("X-Gitlab-Event")).Msg("Received webhook")

	// Finish the sync even if the sender hangs up. GitHub waits 10 seconds.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), webhookSyncTimeout)
	defer cancel()
	err := h.sync(ctx)
	var lintErr *LintError
	switch {
	case err == nil && h.health() != "healthy":
		// Whoever pushed a broken file should not read "ok".
		writeJSON(w, http.StatusOK, map[string]string{
			"status": "degraded", "message": "a source failed and its last good version is in use, see /status",
		})
	case err == nil:
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	case errors.As(err, &lintErr):
		writeJSON(w, http.StatusUnprocessableEntity, map[string]any{
			"status":  "lint_failed",
			"source":  lintErr.Source,
			"sources": lintErr.Sources,
			"message": lintErr.Error(),
			"issues":  lintErr.Result.Issues,
		})
	default:
		log.Error().Err(err).Msg("Webhook sync failed")
		http.Error(w, "Sync failed", http.StatusInternalServerError)
	}
}

// authenticate checks the GitHub signature or the GitLab token. The body is
// hashed while it is read, so an unauthenticated one is never held in memory.
func (h *webhookHandler) authenticate(r *http.Request) error {
	if len(h.secret) == 0 {
		return errors.New("no webhook secret configured")
	}
	if signature := r.Header.Get("X-Hub-Signature-256"); signature != "" {
		hexMAC, ok := strings.CutPrefix(signature, "sha256=")
		got, err := hex.DecodeString(hexMAC)
		if !ok || err != nil {
			return errors.New("malformed signature")
		}
		mac := hmac.New(sha256.New, h.secret)
		if _, err := io.Copy(mac, r.Body); err != nil {
			return err
		}
		if !hmac.Equal(got, mac.Sum(nil)) {
			return errors.New("signature mismatch")
		}
		return nil
	}
	if token := r.Header.Get("X-Gitlab-Token"); token != "" {
		if !equal(token, string(h.secret)) {
			return errors.New("token mismatch")
		}
		return nil
	}
	return errors.New("neither a GitHub signature nor a GitLab token")
}
