package server

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/valyala/fasthttp"
	"github.com/valyala/fasthttp/fasthttputil"

	"github.com/PlatformNerds/the-redirector/internal/config"
)

const rules = `
rules:
  - {id: exact, match: {path: /old}, redirect: {to: "https://example.com/new"}}
  - {id: rel, match: {path: /login-old}, redirect: {to: /login}}
  - {id: join, match: {type: prefix, path: /p}, redirect: {to: "https://example.com", preserve_path: true}}
  - {id: gh, match: {type: prefix, path: /gh/}, redirect: {to: "https://github.com/myorg/", preserve_path: true, preserve_query: true}}
  - {id: item, match: {type: regex, pattern: '^/product/(\d+)$'}, redirect: {to: "https://shop.example.com/item/$1"}}
`

const authYAML = `
auth:
  enabled: true
  api_keys:
    - {name: admin, key: k-admin, permissions: [admin]}
    - {name: writer, key: k-write, permissions: [write]}
    - {name: reader, key: k-read, permissions: [read]}
`

func load(t *testing.T, yaml string) (*Server, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	writeFile(t, path, yaml)
	cfg, err := config.LoadDirectory(path)
	if err != nil {
		t.Fatal(err)
	}
	s, err := New(cfg, path)
	if err != nil {
		t.Fatal(err)
	}
	return s, path
}

func writeFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// raw sends bytes to a handler over an in-memory connection, so that the real
// HTTP parser sees them, and returns the parsed response.
func raw(t *testing.T, h fasthttp.RequestHandler, request string) (*http.Response, string) {
	t.Helper()
	ln := fasthttputil.NewInmemoryListener()
	srv := &fasthttp.Server{Handler: h, MaxRequestBodySize: maxPushBytes}
	go srv.Serve(ln) //nolint:errcheck // ends with the listener
	defer ln.Close()
	conn, err := ln.Dial()
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := io.WriteString(conn, request); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp, string(body)
}

func api(t *testing.T, s *Server, method, path, key, body string, headers ...string) (int, string) {
	t.Helper()
	req := fmt.Sprintf("%s %s HTTP/1.1\r\nHost: localhost\r\nConnection: close\r\nContent-Length: %d\r\n", method, path, len(body))
	if key != "" {
		req += "X-API-Key: " + key + "\r\n"
	}
	for _, h := range headers {
		req += h + "\r\n"
	}
	resp, got := raw(t, s.handleManagement, req+"\r\n"+body)
	return resp.StatusCode, got
}

func location(t *testing.T, s *Server, target string) (int, string) {
	t.Helper()
	resp, _ := raw(t, s.servePublic, "GET "+target+" HTTP/1.1\r\nHost: evil.com\r\nConnection: close\r\n\r\n")
	return resp.StatusCode, resp.Header.Get("Location")
}

func TestRedirect_OverTheWire(t *testing.T) {
	s, _ := load(t, rules)
	for target, want := range map[string]string{
		"/old":                         "https://example.com/new",
		"/login-old":                   "/login",
		"http://evil.com/login-old":    "/login",
		"/p/x":                         "https://example.com/x",
		"/gh/repo?a=1&b=%20":           "https://github.com/myorg/repo?a=1&b=%20",
		"/gh/a%20b":                    "https://github.com/myorg/a%20b",
		"/gh/a%3Fb%23c":                "https://github.com/myorg/a%3Fb%23c",
		"/product/123":                 "https://shop.example.com/item/123",
		"/gh/@evil.com/x":              "https://github.com/myorg/@evil.com/x",
		"/gh/repo?x=%0d%0aSet-Cookie:": "https://github.com/myorg/repo?x=%0d%0aSet-Cookie:",
	} {
		if status, got := location(t, s, target); got != want || status != 301 {
			t.Errorf("%s: %d %q, want 301 %q", target, status, got, want)
		}
	}
	for target, want := range map[string]int{
		"/p@evil.com/x":                    404,
		"/p.evil.com/x":                    404,
		"/gh/%252e%252e/evilorg/repo":      400,
		"/gh/%25252e%25252e/evilorg":       400,
		"/gh/..%252fevilorg":               400,
		"/gh/..%255cevilorg":               400,
		"/gh/x%0d%0aSet-Cookie:%20a=b":     400,
		"/product/123%0a":                  404,
		"/gh/%2e%2e/%2e%2e/evilorg/secret": 404, // resolved by the HTTP parser, no longer under /gh/
	} {
		if status, got := location(t, s, target); status != want || got != "" {
			t.Errorf("%s: %d %q, want %d and no Location", target, status, got, want)
		}
	}
}

func TestManagement_AuthMatrix(t *testing.T) {
	s, _ := load(t, authYAML+rules)
	for _, tc := range []struct {
		method, path, key string
		want              int
	}{
		{"GET", "/health", "", 200},
		{"GET", "/ready", "", 200},
		{"GET", "/metrics", "", 401},
		{"GET", "/metrics", "k-admin", 200},
		{"GET", "/api/v1/config", "", 401},
		{"GET", "/api/v1/config", "wrong", 401},
		{"GET", "/api/v1/config", "k-read", 200},
		{"GET", "/api/v1/config?api_key=k-read", "", 401},
		{"POST", "/api/v1/config", "k-read", 403},
		{"POST", "/api/v1/reload", "", 401},
		{"POST", "/api/v1/reload", "k-read", 403},
		{"POST", "/api/v1/reload", "k-write", 200},
		{"GET", "/api/v1/reload", "k-admin", 405},
		{"GET", "/stats/reset", "k-admin", 405},
		{"GET", "/stats/enable", "k-admin", 405},
		{"GET", "/stats/disable", "k-admin", 405},
		{"POST", "/stats/reset", "k-admin", 200},
		{"GET", "/debug/config", "k-write", 403},
		{"GET", "/debug/config", "k-admin", 200},
		{"GET", "/debug/pprof/heap", "k-admin", 404},
		{"GET", "/debug/vars", "k-admin", 404},
		{"GET", "/nope", "k-admin", 404},
	} {
		if got, body := api(t, s, tc.method, tc.path, tc.key, ""); got != tc.want {
			t.Errorf("%s %s key=%q: %d %s, want %d", tc.method, tc.path, tc.key, got, body, tc.want)
		}
	}
	if _, body := api(t, s, "GET", "/debug/config", "k-admin", ""); strings.Contains(body, "k-write") {
		t.Error("/debug/config leaks keys")
	}
}

func TestManagement_PprofAndPublicMetricsAreOptIn(t *testing.T) {
	s, _ := load(t, "server: {enable_pprof: true}\n"+strings.Replace(authYAML, "enabled: true", "enabled: true\n  public_metrics: true", 1)+rules)
	for path, want := range map[string]int{"/debug/pprof/heap": 200, "/debug/pprof/": 200, "/debug/vars": 200} {
		if got, _ := api(t, s, "GET", path, "k-admin", ""); got != want {
			t.Errorf("%s: %d, want %d", path, got, want)
		}
		if got, _ := api(t, s, "GET", path, "", ""); got != 401 {
			t.Errorf("%s without a key: %d, want 401", path, got)
		}
	}
	if got, _ := api(t, s, "GET", "/metrics", "", ""); got != 200 {
		t.Errorf("/metrics with public_metrics: %d", got)
	}
}

func TestManagement_RejectsBrowserPosts(t *testing.T) {
	s, _ := load(t, rules) // no auth, loopback only
	if got, _ := api(t, s, "POST", "/api/v1/reload", "", "", "Origin: https://evil.example"); got != 403 {
		t.Errorf("cross-site POST: %d, want 403", got)
	}
	if got, _ := api(t, s, "POST", "/api/v1/reload", "", ""); got != 200 {
		t.Errorf("plain POST: %d, want 200", got)
	}
}

func TestManagementExposureRequiresAuth(t *testing.T) {
	for yaml, ok := range map[string]bool{
		rules: true,
		"server: {management_address: \"0.0.0.0\"}\n" + rules:                            false,
		"server: {management_address: \"::\"}\n" + rules:                                 false,
		"server: {management_address: \"0.0.0.0\"}\nauth: {enabled: false}\n" + rules:    false,
		"server: {management_address: \"0.0.0.0\", insecure_management: true}\n" + rules: true,
		"server: {management_address: \"0.0.0.0\"}\n" + authYAML + rules:                 true,
		"server: {management_address: \"::1\"}\n" + rules:                                true,
	} {
		path := filepath.Join(t.TempDir(), "c.yaml")
		writeFile(t, path, yaml)
		if _, err := config.Load(path); (err == nil) != ok {
			t.Errorf("ok=%v, err=%v for:\n%s", ok, err, yaml)
		}
	}
}

func TestReload_RotatesKeysAndRefusesToDropAuth(t *testing.T) {
	const exposed = "server: {management_address: \"0.0.0.0\"}\n"
	s, path := load(t, exposed+authYAML+rules)
	writeFile(t, path, exposed+strings.ReplaceAll(authYAML, "k-read", "k-new")+rules)
	if err := s.ReloadConfig(path); err != nil {
		t.Fatal(err)
	}
	if got, _ := api(t, s, "GET", "/api/v1/config", "k-read", ""); got != 401 {
		t.Errorf("revoked key: %d, want 401", got)
	}
	if got, _ := api(t, s, "GET", "/api/v1/config", "k-new", ""); got != 200 {
		t.Errorf("new key: %d, want 200", got)
	}

	// Moving the address to loopback in the file does not move the listener.
	writeFile(t, path, rules)
	if err := s.ReloadConfig(path); err == nil {
		t.Error("reload dropped auth on an exposed listener")
	}
	if got, _ := api(t, s, "GET", "/api/v1/config", "", ""); got != 401 {
		t.Errorf("after refused reload: %d, want 401", got)
	}
}

func TestPush(t *testing.T) {
	s, path := load(t, authYAML+rules)
	push := func(key, body string) (int, string) { return api(t, s, "POST", "/api/v1/config", key, body) }
	const pushed = `{version: v2, rules: [{id: n, match: {path: /n}, redirect: {to: "https://new.example/$HOME"}}]}`

	if got, body := push("k-write", pushed); got != 200 || !strings.Contains(body, `"applied"`) {
		t.Fatalf("push: %d %s", got, body)
	}
	if _, loc := location(t, s, "/n"); loc != "https://new.example/$HOME" {
		t.Errorf("pushed rule: %q", loc)
	}
	if status, _ := location(t, s, "/old"); status != 404 {
		t.Errorf("removed rule still answers: %d", status)
	}
	if got, body := push("k-write", pushed); got != 200 || !strings.Contains(body, `"unchanged"`) {
		t.Errorf("same push again: %d %s", got, body)
	}
	for name, body := range map[string]string{
		"variable": `rules: ['/x -> https://${HOME}.example/']`,
		"empty":    "", "no rules": "rules: []", "bad yaml": "{", "auth section": "auth: {enabled: false}\n" + pushedRule,
		"server section": "server: {port: 1}\n" + pushedRule, "unsafe": `rules: ['^/(\w+)$ -> https://$1.example/']`,
	} {
		if got, resp := push("k-write", body); got != 422 {
			t.Errorf("%s: %d %s, want 422", name, got, resp)
		}
	}
	if _, loc := location(t, s, "/n"); loc == "" {
		t.Error("a rejected push changed the running config")
	}
	if got, _ := api(t, s, "GET", "/api/v1/config", "", ""); got != 401 {
		t.Error("a push must not affect auth")
	}

	// A reload returns to the local file.
	if err := s.ReloadConfig(path); err != nil {
		t.Fatal(err)
	}
	if _, loc := location(t, s, "/old"); loc == "" {
		t.Error("reload did not restore the local rules")
	}
	if got, _ := api(t, s, "POST", "/api/v1/reload", "k-write", pushed); got != 400 {
		t.Error("reload must reject a body instead of ignoring it")
	}
}

const pushedRule = "rules: [{id: n, match: {path: /n}, redirect: {to: https://new.example/}}]"

func TestPush_RequiresAuth(t *testing.T) {
	s, _ := load(t, rules)
	if got, _ := api(t, s, "POST", "/api/v1/config", "", pushedRule); got != 403 {
		t.Errorf("push without auth configured: %d, want 403", got)
	}
}

func TestRollback_RestoresRulesOnly(t *testing.T) {
	s, path := load(t, authYAML+rules)
	writeFile(t, path, strings.ReplaceAll(authYAML, "k-read", "k-new")+pushedRule)
	if err := s.ReloadConfig(path); err != nil {
		t.Fatal(err)
	}
	if got, body := api(t, s, "POST", "/api/v1/rollback", "k-write", `{"version": 1}`); got != 200 {
		t.Fatalf("rollback: %d %s", got, body)
	}
	if _, loc := location(t, s, "/old"); loc != "https://example.com/new" {
		t.Errorf("rolled back rule: %q", loc)
	}
	if got, _ := api(t, s, "GET", "/api/v1/config", "k-read", ""); got != 401 {
		t.Error("rollback brought back a revoked key")
	}
	if got, _ := api(t, s, "POST", "/api/v1/rollback", "k-write", `{"version": 99}`); got != 404 {
		t.Errorf("unknown version: %d", got)
	}
	_, body := api(t, s, "GET", "/api/v1/audit", "k-read-is-gone", "")
	if strings.Contains(body, "config_rollback") {
		t.Error("audit log readable without a valid key")
	}
	if _, body := api(t, s, "GET", "/api/v1/audit", "k-admin", ""); !strings.Contains(body, `"writer"`) {
		t.Errorf("audit does not name the actor: %s", body)
	}
}

func TestReloadErrorIsValidJSON(t *testing.T) {
	s, path := load(t, rules)
	writeFile(t, path, "rules: [\"a \\\"quoted\\\" thing\"]")
	got, body := api(t, s, "POST", "/api/v1/reload", "", "")
	if got != 500 || !json.Valid([]byte(body)) {
		t.Errorf("%d %s", got, body)
	}
	if status, _ := location(t, s, "/old"); status != 301 {
		t.Error("a failed reload must keep the running config")
	}
}

func TestRateLimit_DefaultBurstAndReload(t *testing.T) {
	s, path := load(t, "rate_limit: {enabled: true, per_ip_rps: 0.5}\n"+rules)
	if status, _ := location(t, s, "/old"); status != 301 {
		t.Fatalf("first request with a default burst: %d", status)
	}
	limiter := s.state.Load().limiter
	if err := s.ReloadConfig(path); err != nil {
		t.Fatal(err)
	}
	if s.state.Load().limiter != limiter {
		t.Error("an unchanged reload reset the limiter")
	}
	if status, _ := location(t, s, "/old"); status != 429 {
		t.Errorf("second request: %d, want 429", status)
	}
	writeFile(t, path, rules)
	if err := s.ReloadConfig(path); err != nil {
		t.Fatal(err)
	}
	if status, _ := location(t, s, "/old"); status != 301 {
		t.Errorf("after turning limits off: %d", status)
	}
}

// Run with -race: requests, API reads and resets during reloads.
func TestConcurrentReload(t *testing.T) {
	s, path := load(t, "stats: {enabled: true}\nrate_limit: {enabled: true, per_ip_rps: -1, global_rps: -1}\n"+rules)
	stop := make(chan struct{})
	var wg sync.WaitGroup
	for _, call := range []func(*fasthttp.RequestCtx){s.servePublic, s.handleConfig, s.handleStats, s.handleStatsReset, s.handleDebugRules} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
					ctx := &fasthttp.RequestCtx{}
					ctx.Request.SetRequestURI("/old")
					call(ctx)
				}
			}
		}()
	}
	for i := 0; i < 50; i++ {
		if err := s.ReloadConfig(path); err != nil {
			t.Fatal(err)
		}
	}
	close(stop)
	wg.Wait()
}

func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

func TestStart_DrainsBeforeShutdown(t *testing.T) {
	port, mgmt, health := freePort(t), freePort(t), freePort(t)
	s, _ := load(t, fmt.Sprintf("server: {port: %d, management_port: %d, health_address: \"127.0.0.1:%d\", drain_delay: 700ms}\n%s", port, mgmt, health, rules))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.Start(ctx) }()

	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	status := func(port int, path string) int {
		resp, err := client.Get(fmt.Sprintf("http://127.0.0.1:%d%s", port, path))
		if err != nil {
			return 0
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	for i := 0; status(health, "/ready") != 200; i++ {
		if i > 100 {
			t.Fatal("server did not start")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got := status(health, "/metrics"); got != 404 {
		t.Errorf("health listener serves /metrics: %d", got)
	}

	cancel()
	time.Sleep(150 * time.Millisecond)
	if got := status(health, "/ready"); got != 503 {
		t.Errorf("/ready while draining: %d, want 503", got)
	}
	if got := status(mgmt, "/health"); got != 200 {
		t.Errorf("/health while draining: %d, want 200", got)
	}
	if got := status(port, "/old"); got != 301 {
		t.Errorf("redirect while draining: %d, want 301", got)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("server did not stop")
	}
	if got := status(port, "/old"); got != 0 {
		t.Errorf("still answering after shutdown: %d", got)
	}
}

// A web page can point a DNS name of its own at 127.0.0.1 and then read the
// API of a developer's machine. The Host header gives that away.
func TestManagement_WithoutAuthNeedsLocalHost(t *testing.T) {
	const open = "server: {management_address: %s, insecure_management: %t}\n"
	for _, tt := range []struct {
		name, yaml, host, key string
		want                  int
	}{
		{"localhost", rules, "localhost:8081", "", 200},
		{"IPv4", rules, "127.0.0.1:8081", "", 200},
		{"IPv6", rules, "[::1]:8081", "", 200},
		{"name", rules, "rebind.example:8081", "", 403},
		{"similar name", rules, "localhost.example", "", 403},
		{"flag on loopback", fmt.Sprintf(open, "127.0.0.1", true) + rules, "rebind.example", "", 403},
		{"accepted risk", fmt.Sprintf(open, "0.0.0.0", true) + rules, "redirector:8081", "", 200},
		{"auth", authYAML + rules, "redirector:8081", "k-admin", 200},
	} {
		s, _ := load(t, tt.yaml)
		get := func(path string) int {
			resp, _ := raw(t, s.handleManagement, "GET "+path+" HTTP/1.1\r\nHost: "+tt.host+"\r\nX-API-Key: "+tt.key+"\r\nConnection: close\r\n\r\n")
			return resp.StatusCode
		}
		if got := get("/api/v1/rules"); got != tt.want {
			t.Errorf("%s: %d, want %d", tt.name, got, tt.want)
		}
		if got := get("/health"); got != 200 {
			t.Errorf("%s: health %d", tt.name, got)
		}
	}
}

// Rules that come and go must not leave time series and statistics behind.
func TestApply_ForgetsRemovedRules(t *testing.T) {
	s, _ := load(t, authYAML+"stats: {enabled: true}\n"+rules)
	push := func(id string) {
		t.Helper()
		body := "rules: [{id: " + id + ", match: {path: /x}, redirect: {to: https://example.com/}}, {id: kept, match: {path: /k}, redirect: {status: 200, body: ok}}]"
		if got, resp := api(t, s, "POST", "/api/v1/config", "k-write", body); got != 200 {
			t.Fatalf("push: %d %s", got, resp)
		}
		location(t, s, "/x")
		location(t, s, "/k")
	}
	for i := range 20 {
		push(fmt.Sprintf("gone-%d", i))
	}
	push("last")

	_, text := api(t, s, "GET", "/metrics", "k-admin", "")
	if strings.Contains(text, "gone-") {
		t.Error("series of removed rules are left")
	}
	for _, want := range []string{
		`redirector_rule_matches_total{match_type="exact",rule_id="kept"} 21`,
		`redirector_requests_total{method="GET",rule_id="kept",status="2xx"} 21`,
		`redirector_requests_total{method="GET",rule_id="last",status="3xx"} 1`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("no %s", want)
		}
	}
	if _, body := api(t, s, "GET", "/stats", "k-admin", ""); strings.Contains(body, "gone-") || !strings.Contains(body, "kept") {
		t.Errorf("stats: %s", body)
	}
}

// One address may only hold so many connections. Behind a proxy all of them
// come from the same address, so there is no limit then unless it is set.
func TestConnectionsPerIP(t *testing.T) {
	for settings, want := range map[string]int{
		"max_connections_per_ip: 2":                               2,
		"max_connections_per_ip: 0":                               4,
		"trusted_proxies: [127.0.0.1]":                            4,
		"trusted_proxies: [127.0.0.1], max_connections_per_ip: 3": 3,
	} {
		t.Run(settings, func(t *testing.T) {
			port := freePort(t)
			s, _ := load(t, fmt.Sprintf("server: {port: %d, management_port: %d, drain_delay: 0s, %s}\n", port, freePort(t), settings)+rules)
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan error, 1)
			go func() { done <- s.Start(ctx) }()
			defer func() { cancel(); <-done }()

			served := 0
			for range 4 {
				var conn net.Conn
				var err error
				for range 200 {
					if conn, err = net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", port)); err == nil {
						break
					}
					time.Sleep(10 * time.Millisecond)
				}
				if err != nil {
					t.Fatal(err)
				}
				defer conn.Close()
				_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
				fmt.Fprint(conn, "GET /old HTTP/1.1\r\nHost: x\r\n\r\n")
				if resp, err := http.ReadResponse(bufio.NewReader(conn), nil); err == nil && resp.StatusCode == 301 {
					served++
				}
			}
			if served != want {
				t.Errorf("%d connections served, want %d", served, want)
			}
		})
	}
	for settings, want := range map[string]int{"{}": 1000, "{trusted_proxies: [10.0.0.0/8]}": 0} {
		s, _ := load(t, "server: "+settings+"\n"+rules)
		if got := s.startCfg.Server.ConnectionsPerIP(); got != want {
			t.Errorf("%s: limit %d, want %d", settings, got, want)
		}
	}
}

// Started without rules and waiting for a push, an instance would answer
// everything with a 404. require_rules keeps traffic away until then.
func TestReady_RequireRules(t *testing.T) {
	ready := func(s *Server) int { status, _ := api(t, s, "GET", "/ready", "", ""); return status }
	s, _ := load(t, authYAML+"rules: []\n")
	if got := ready(s); got != 200 {
		t.Errorf("by default: %d", got)
	}
	s, _ = load(t, authYAML+"server: {require_rules: true}\nrules: []\n")
	if got := ready(s); got != 503 {
		t.Errorf("without rules: %d", got)
	}
	if status, _ := api(t, s, "GET", "/health", "", ""); status != 200 {
		t.Errorf("health %d", status)
	}
	if status, body := api(t, s, "POST", "/api/v1/config", "k-write", pushedRule); status != 200 {
		t.Fatalf("push: %d %s", status, body)
	}
	if got := ready(s); got != 200 {
		t.Errorf("after a push: %d", got)
	}
}
