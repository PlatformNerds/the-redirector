package syncer

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/PlatformNerds/the-redirector/internal/config"
	"github.com/PlatformNerds/the-redirector/internal/metrics"
)

// fakeSource returns fixed rules, or an error if yaml is empty.
type fakeSource struct {
	yaml    string
	updates chan *config.Config
	fetches atomic.Int32
}

func (f *fakeSource) Name() string                   { return "fake" }
func (f *fakeSource) Validate(context.Context) error { return nil }
func (f *fakeSource) Close() error                   { return nil }
func (f *fakeSource) SupportsWatch() bool            { return f.updates != nil }
func (f *fakeSource) Watch(context.Context) (<-chan *config.Config, error) {
	return f.updates, nil
}

func (f *fakeSource) Fetch(context.Context) (*config.Config, error) {
	f.fetches.Add(1)
	if f.yaml == "" {
		return nil, errors.New("source is down")
	}
	return config.ParseBytes([]byte(f.yaml))
}

func rule(id, matchType, path string) string {
	key := "path"
	if matchType == "regex" || matchType == "glob" {
		key = "pattern"
	}
	return fmt.Sprintf("- {id: %s, match: {type: %s, %s: %q}, redirect: {to: 'https://%s.example.com/'}}\n", id, matchType, key, path, id)
}

func rules(lines ...string) *fakeSource {
	return &fakeSource{yaml: "rules:\n" + strings.Join(lines, "")}
}

// build creates a syncer whose sources are the given fakes.
func build(t *testing.T, cfg *Config, sources ...*fakeSource) *Syncer {
	t.Helper()
	for i := range cfg.Sources {
		if cfg.Sources[i].Timeout == 0 {
			cfg.Sources[i].Timeout = 5 * time.Second
		}
	}
	s := newSyncer(cfg, metrics.NewSyncerMetrics())
	for _, source := range sources {
		s.sources = append(s.sources, source)
	}
	return s
}

func twoSources(mutate ...func(*Config)) *Config {
	cfg := DefaultConfig()
	cfg.Sources = []SourceConfig{
		{Name: "low", Prefix: "l", Priority: 10},
		{Name: "high", Prefix: "h", Priority: 100},
	}
	cfg.Retry = RetryConfig{Attempts: 1, Delay: time.Millisecond}
	for _, f := range mutate {
		f(cfg)
	}
	return cfg
}

func conflicts(mode string) func(*Config) {
	return func(c *Config) { c.Merge.ConflictResolution = mode }
}

func ids(cfg *config.Config) string {
	var out []string
	for _, r := range cfg.Rules {
		out = append(out, r.ID)
	}
	return strings.Join(out, " ")
}

func TestMerge_Conflicts(t *testing.T) {
	low := func() *fakeSource { return rules(rule("a", "exact", "/same"), rule("b", "exact", "/low")) }
	high := func() *fakeSource { return rules(rule("a", "exact", "/same"), rule("c", "exact", "/high")) }

	for mode, want := range map[string]string{
		ConflictPriority: "h/a h/c l/b",
		ConflictFirst:    "l/a l/b h/c",
	} {
		s := build(t, twoSources(conflicts(mode)), low(), high())
		got, err := s.fetchAndMerge(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if ids(got) != want {
			t.Errorf("%s: rules %q, want %q", mode, ids(got), want)
		}
		if report := s.GetStatus().LastMergeReport; len(report.Conflicts) != 1 || report.Conflicts[0].Resolution == "" {
			t.Errorf("%s: conflicts %+v", mode, report.Conflicts)
		}
	}

	s := build(t, twoSources(), low(), high())
	if _, err := s.fetchAndMerge(context.Background()); err == nil || !strings.Contains(err.Error(), "l/a") {
		t.Errorf("error mode: %v", err)
	}
	if report := s.GetStatus().LastMergeReport; len(report.Conflicts) != 1 {
		t.Errorf("conflict missing from report: %+v", report)
	}
}

func TestMerge_WhatCountsAsConflict(t *testing.T) {
	tests := []struct {
		name     string
		a, b     string
		conflict bool
	}{
		{"same prefix with and without slash", rule("a", "prefix", "/x"), rule("b", "prefix", "/x/"), true},
		{"exact and prefix on the same path", rule("a", "exact", "/x"), rule("b", "prefix", "/x"), true},
		{"different hosts",
			"- {id: a, match: {host: a.example, path: /x, type: exact}, redirect: {to: https://example.com}}\n",
			"- {id: b, match: {host: b.example, path: /x, type: exact}, redirect: {to: https://example.com}}\n", false},
		{"host case",
			"- {id: a, match: {host: A.example, path: /x, type: exact}, redirect: {to: https://example.com}}\n",
			"- {id: b, match: {host: a.example, path: /x, type: exact}, redirect: {to: https://example.com}}\n", true},
	}
	for _, tt := range tests {
		_, err := build(t, twoSources(), rules(tt.a), rules(tt.b)).fetchAndMerge(context.Background())
		if (err != nil) != tt.conflict {
			t.Errorf("%s: error = %v", tt.name, err)
		}
	}
}

func TestMerge_AllowedPaths(t *testing.T) {
	tests := []struct {
		matchType, path string
		allowed         bool
	}{
		{"exact", "/promo", true},
		{"exact", "/promo/a", true},
		{"exact", "/promotions", false},
		{"prefix", "/promo/", true},
		{"prefix", "/promo/a", true},
		{"prefix", "/promotions", false},
		{"prefix", "/", false},
		{"glob", "/promo/*", true},
		{"glob", "/promo/a", true},
		{"glob", "/promo*", false},
		{"glob", "/pro?o/a", false},
		{"glob", "/**", false},
		{"regex", "^/promo/(.*)$", true},
		{"regex", "^/promo/a|^/promo/b", false}, // not provable, so refused
		{"regex", "^/promo/a|/admin", false},
		{"regex", "^/promo(tions)?/", false},
		{"regex", "/promo/", false},
		{"regex", "(?m)^/promo/", false},
		{"regex", "(?i)^/promo/", false},
		{"regex", "^.*/promo/", false},
	}
	for _, tt := range tests {
		cfg := DefaultConfig()
		cfg.Sources = []SourceConfig{{Name: "team", AllowedPaths: []string{"/other/", "/promo"}}}
		s := build(t, cfg, rules(rule("other", "exact", "/other/x"), rule("r", tt.matchType, tt.path)))
		got, err := s.fetchAndMerge(context.Background())
		if err != nil {
			t.Errorf("%s %s: %v", tt.matchType, tt.path, err)
			continue
		}
		if (len(got.Rules) == 2) != tt.allowed {
			t.Errorf("%s %s: allowed = %v", tt.matchType, tt.path, !tt.allowed)
		}
		if warnings := s.GetStatus().LastMergeReport.Warnings; (len(warnings) == 0) != tt.allowed {
			t.Errorf("%s %s: warnings %v", tt.matchType, tt.path, warnings)
		}
	}
}

// A source that fails must not make its redirects disappear.
func TestMerge_FailedSource(t *testing.T) {
	a, b := rules(rule("a", "exact", "/a")), &fakeSource{}
	s := build(t, twoSources(), a, b)
	if _, err := s.fetchAndMerge(context.Background()); err == nil {
		t.Fatal("merged although a source was never fetched")
	}

	b.yaml = rules(rule("b", "exact", "/b")).yaml
	if _, err := s.fetchAndMerge(context.Background()); err != nil {
		t.Fatal(err)
	}

	b.yaml = ""
	got, err := s.fetchAndMerge(context.Background())
	if err != nil || ids(got) != "h/b l/a" {
		t.Fatalf("rules %v, error %v", got, err)
	}
	report := s.GetStatus().LastMergeReport
	if len(report.Warnings) != 1 || report.Sources[1].Error == "" {
		t.Errorf("failure not reported: %+v", report)
	}
}

func TestFailover(t *testing.T) {
	failover := func(c *Config) { c.Mode = ModeFailover }
	low := rules(rule("a", "exact", "/same"))
	high := rules(rule("a", "exact", "/same"))
	s := build(t, twoSources(failover), low, high)

	got, err := s.fetchAndMerge(context.Background())
	if err != nil || ids(got) != "h/a" || low.fetches.Load() != 0 {
		t.Fatalf("rules %v, error %v, fallback fetched %d times", got, err, low.fetches.Load())
	}
	high.yaml = ""
	if got, err = s.fetchAndMerge(context.Background()); err != nil || ids(got) != "l/a" {
		t.Fatalf("after failure: rules %v, error %v", got, err)
	}
	low.yaml = ""
	if _, err = s.fetchAndMerge(context.Background()); err == nil {
		t.Fatal("no error although all sources failed")
	}
}

func TestLintErrorBlocksSync(t *testing.T) {
	loop := rules(
		"- {id: a, match: {type: exact, path: /a}, redirect: {to: /b}}\n",
		"- {id: b, match: {type: exact, path: /b}, redirect: {to: /a}}\n")
	_, err := build(t, twoSources(), loop, rules(rule("x", "exact", "/x"))).fetchAndMerge(context.Background())
	var lintErr *LintError
	if !errors.As(err, &lintErr) || lintErr.Source != "low" {
		t.Errorf("error = %v", err)
	}

	// The loop only exists in the merged result.
	_, err = build(t, twoSources(),
		rules("- {id: a, match: {type: exact, path: /a}, redirect: {to: /b}}\n"),
		rules("- {id: b, match: {type: exact, path: /b}, redirect: {to: /a}}\n")).fetchAndMerge(context.Background())
	if !errors.As(err, &lintErr) || lintErr.Source != "merged" {
		t.Errorf("error = %v", err)
	}
}

func TestPush(t *testing.T) {
	tests := []struct {
		name     string
		status   int
		body     string
		wantErr  bool
		requests int32
	}{
		{"applied", 200, `{"status":"applied"}`, false, 1},
		{"unchanged", 200, `{"status":"unchanged"}`, false, 1},
		{"old redirector", 200, `{"status":"ok"}`, true, 1},
		{"not a redirector", 200, `<html>`, true, 1},
		{"redirect", 302, ``, true, 1},
		{"wrong key", 401, `{"error":"unauthorized"}`, true, 1},
		{"invalid rules", 422, `{"error":"invalid"}`, true, 1},
		{"overloaded", 503, ``, true, 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var requests atomic.Int32
			target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				body, _ := io.ReadAll(r.Body)
				got, err := config.ParseRules(body)
				if r.Method != http.MethodPost || r.URL.Path != "/api/v1/config" || r.Header.Get("X-API-Key") != "key" ||
					err != nil || ids(got) != "h/b l/a" {
					t.Errorf("unexpected request %s %s: %v\n%s", r.Method, r.URL.Path, err, body)
				}
				w.Header().Set("Location", "/elsewhere")
				w.WriteHeader(tt.status)
				_, _ = io.WriteString(w, tt.body)
			}))
			defer target.Close()

			cfg := twoSources(func(c *Config) {
				c.Targets = []TargetConfig{{Name: "t", URL: target.URL, APIKey: "key", Timeout: time.Second}}
			})
			s := build(t, cfg, rules(rule("a", "exact", "/a")), rules(rule("b", "exact", "/b")))
			if err := s.Sync(context.Background()); (err != nil) != tt.wantErr {
				t.Errorf("error = %v", err)
			}
			if requests.Load() != tt.requests {
				t.Errorf("%d requests, want %d", requests.Load(), tt.requests)
			}
			status := s.GetStatus()
			if status.Targets[0].Healthy == tt.wantErr || (status.SyncErrors == 1) != tt.wantErr {
				t.Errorf("status %+v", status)
			}
		})
	}
}

func TestOutputFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rules.yaml")
	cfg := twoSources(func(c *Config) { c.Output.File = &FileOutput{Path: path, Mode: 0o600} })
	source := rules(`- {id: a, match: {type: exact, path: /a}, redirect: {to: "https://example.com/", body: "${HOME}"}}` + "\n")
	s := build(t, cfg, source, rules(rule("b", "exact", "/b")))
	if err := s.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v, error %v", info.Mode(), err)
	}
	got, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if body := got.Rules[1].Redirect.Body; body != "${HOME}" {
		t.Errorf("remote text was expanded: %s", body)
	}

	if err := s.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	after, _ := os.Stat(path)
	if !os.SameFile(info, after) {
		t.Error("unchanged file was replaced")
	}
	if entries, _ := os.ReadDir(filepath.Dir(path)); len(entries) != 1 {
		t.Errorf("left temporary files: %v", entries)
	}
}

func TestRun_WatchTriggersFullSync(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rules.yaml")
	cfg := twoSources(func(c *Config) {
		c.Output.File = &FileOutput{Path: path, Mode: 0o600}
		c.Monitoring.Address = "off"
		c.SyncInterval = time.Hour
	})
	watched := rules(rule("a", "exact", "/a"))
	watched.updates = make(chan *config.Config)
	s := build(t, cfg, watched, rules(rule("b", "exact", "/b")))

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error)
	go func() { done <- s.Run(ctx) }()
	watched.updates <- nil // received only once the initial sync is done
	deadline := time.Now().Add(5 * time.Second)
	for watched.fetches.Load() < 2 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if n := watched.fetches.Load(); n != 2 {
		t.Fatalf("%d fetches, want 2", n)
	}
	got, err := config.Load(path)
	if err != nil || ids(got) != "h/b l/a" {
		t.Errorf("rules %v, error %v", got, err)
	}
}

const testSecret = "0123456789abcdef"

func sign(secret, body string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(body))
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

func TestWebhook(t *testing.T) {
	body := `{"ref":"refs/heads/main"}`
	github := func(sig string) map[string]string {
		return map[string]string{"X-GitHub-Event": "push", "X-Hub-Signature-256": sig}
	}
	tests := []struct {
		name    string
		method  string
		secret  string
		headers map[string]string
		status  int
		syncs   int
	}{
		{"github", "POST", testSecret, github(sign(testSecret, body)), 200, 1},
		{"gitlab", "POST", testSecret, map[string]string{"X-Gitlab-Event": "Push Hook", "X-Gitlab-Token": testSecret}, 200, 1},
		{"github ping", "POST", testSecret, map[string]string{"X-GitHub-Event": "ping", "X-Hub-Signature-256": sign(testSecret, body)}, 200, 0},
		{"unsigned ping", "POST", testSecret, map[string]string{"X-GitHub-Event": "ping"}, 403, 0},
		{"wrong signature", "POST", testSecret, github(sign("other", body)), 403, 0},
		{"signature of another body", "POST", testSecret, github(sign(testSecret, body+" ")), 403, 0},
		{"no signature", "POST", testSecret, github(""), 403, 0},
		{"signature without scheme", "POST", testSecret, github(strings.TrimPrefix(sign(testSecret, body), "sha256=")), 403, 0},
		{"wrong token", "POST", testSecret, map[string]string{"X-Gitlab-Token": "wrong"}, 403, 0},
		{"wrong signature with right token", "POST", testSecret, map[string]string{"X-Hub-Signature-256": "sha256=00", "X-Gitlab-Token": testSecret}, 403, 0},
		{"no headers", "POST", testSecret, nil, 403, 0},
		{"no secret configured", "POST", "", github(sign("", body)), 403, 0},
		{"GET", "GET", testSecret, github(sign(testSecret, body)), 405, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			syncs := 0
			h := &webhookHandler{secret: []byte(tt.secret), sync: func(context.Context) error { syncs++; return nil }, health: func() string { return "healthy" }}
			req := httptest.NewRequest(tt.method, "/webhook", strings.NewReader(body))
			for k, v := range tt.headers {
				req.Header.Set(k, v)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != tt.status || syncs != tt.syncs {
				t.Errorf("status %d, %d syncs; want %d, %d", rec.Code, syncs, tt.status, tt.syncs)
			}
		})
	}
}

func TestWebhook_BodyLimitAndSyncErrors(t *testing.T) {
	var syncErr error
	health := "degraded"
	h := &webhookHandler{secret: []byte(testSecret), sync: func(context.Context) error { return syncErr }, health: func() string { return health }}
	post := func(body io.Reader, sig string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", "/webhook", body)
		req.Header.Set("X-Hub-Signature-256", sig)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	if rec := post(bytes.NewReader(make([]byte, maxWebhookBody+1)), "sha256=00"); rec.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("large body: %d", rec.Code)
	}

	if rec := post(strings.NewReader("x"), sign(testSecret, "x")); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"degraded"`) {
		t.Errorf("failed source: %d %s", rec.Code, rec.Body)
	}

	syncErr = errors.New("internal detail")
	if rec := post(strings.NewReader("x"), sign(testSecret, "x")); rec.Code != 500 || strings.Contains(rec.Body.String(), "detail") {
		t.Errorf("failed sync: %d %s", rec.Code, rec.Body)
	}

	loop := rules("- {id: a, match: {type: exact, path: /a}, redirect: {to: /b}}\n",
		"- {id: b, match: {type: exact, path: /b}, redirect: {to: /a}}\n")
	_, syncErr = build(t, twoSources(), loop, loop).fetchAndMerge(context.Background())
	rec := post(strings.NewReader("x"), sign(testSecret, "x"))
	var reply struct {
		Status, Source string
		Issues         []any
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &reply); err != nil || rec.Code != 422 ||
		reply.Status != "lint_failed" || reply.Source != "low" || len(reply.Issues) == 0 {
		t.Errorf("lint error: %d %s", rec.Code, rec.Body)
	}
}

func TestMonitoring(t *testing.T) {
	cfg := twoSources(func(c *Config) { c.Monitoring.Token = "token" })
	h := build(t, cfg, &fakeSource{}, &fakeSource{}).monitoringHandler()
	for _, tt := range []struct {
		path, token string
		status      int
	}{
		{"/health", "", 200},
		{"/status", "", 401},
		{"/metrics", "wrong", 401},
		{"/status", "token", 200},
		{"/metrics", "token", 200},
	} {
		req := httptest.NewRequest("GET", tt.path, nil)
		if tt.token != "" {
			req.Header.Set("Authorization", "Bearer "+tt.token)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != tt.status {
			t.Errorf("%s with token %q: %d, want %d", tt.path, tt.token, rec.Code, tt.status)
		}
	}
}

func TestLoadConfig(t *testing.T) {
	t.Setenv("SYNCER_TEST_KEY", "from-env")
	load := func(yaml string) (*Config, error) {
		path := filepath.Join(t.TempDir(), "syncer.yaml")
		if err := os.WriteFile(path, []byte(yaml), 0o600); err != nil {
			t.Fatal(err)
		}
		return LoadConfig(path)
	}
	const source = "sources: [{type: file, config: {path: a.yaml}}, {type: file, enabled: false}]\n"

	cfg, err := load(source + "targets: [{url: 'http://localhost:8081/', api_key: '${SYNCER_TEST_KEY}'}]\n")
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Sources) != 1 || cfg.Sources[0].Name != "file-0" || cfg.Targets[0].APIKey != "from-env" ||
		cfg.Targets[0].URL != "http://localhost:8081" || cfg.Targets[0].Timeout == 0 {
		t.Errorf("unexpected config %+v", cfg)
	}

	for _, tt := range []struct{ yaml, want string }{
		{"sources: []", "no sources"},
		{source + "webhook: {enabled: true}", "webhook.secret is required"},
		{source + "webhook: {enabled: true, secret: short}", "at least 16"},
		{source + "monitoring: {address: ':8083'}", "monitoring.token is required"},
		{source + "webhook_secret: x", "webhook_secret"},
		{source + "mode: best", "mode"},
		{source + "merge: {conflict_resolution: last}", "conflict_resolution"},
		{source + "merge: {validate_before_push: false}", "always validated"},
		{source + "merge: {require_prefix: true}", "requires a prefix"},
		{source + "targets: [{url: 'redirector:8081'}]", "http or https"},
		{source + "targets: [{url: 'http://u:p@redirector'}]", "credentials"},
		{"sources: [{name: a, type: file}, {name: a, type: file}]", "two sources"},
	} {
		if _, err := load(tt.yaml); err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s: error = %v, want %q", tt.yaml, err, tt.want)
		}
	}
}

func TestNew_ReportsBadSource(t *testing.T) {
	for _, src := range []SourceConfig{
		{Name: "x", Type: "nope"},
		{Name: "x", Type: "s3", Config: map[string]any{"bucket": "b"}},
	} {
		cfg := DefaultConfig()
		cfg.Sources = []SourceConfig{src}
		if _, err := New(cfg, nil); err == nil || !strings.Contains(err.Error(), `source "x"`) {
			t.Errorf("error = %v", err)
		}
	}
}
