// Package e2e runs the real binaries on the configuration files that ship with
// the project.
package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/PlatformNerds/the-redirector/internal/syncer"
)

const root = "../.."

var binDir string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "redirector-e2e-")
	if err != nil {
		panic(err)
	}
	binDir = dir
	build := exec.Command("go", "build", "-o", dir+"/", "./cmd/redirector", "./cmd/redirector-sync")
	build.Dir = root
	build.Stdout, build.Stderr = os.Stderr, os.Stderr
	code := 1
	if err := build.Run(); err == nil {
		code = m.Run()
	}
	os.RemoveAll(dir)
	os.Exit(code)
}

type instance struct {
	config  string // path of the copied config file
	traffic string
	mgmt    string
}

func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

var portLine = regexp.MustCompile(`(?m)^(  (?:management_)?port:) \d+`)

// start runs the redirector on a copy of the config's directory that only
// differs in the ports.
func start(t *testing.T, config string, env ...string) instance {
	t.Helper()
	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS(filepath.Dir(config))); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, filepath.Base(config))
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	ports := []int{freePort(t), freePort(t)}
	n := 0
	text := portLine.ReplaceAllStringFunc(string(data), func(line string) string {
		n++
		return fmt.Sprintf("%s: %d", strings.SplitN(line, ":", 2)[0], ports[n-1])
	})
	if n != 2 {
		t.Fatalf("%s: found %d port settings, want port and management_port", config, n)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command(filepath.Join(binDir, "redirector"), "-config", path, "-watch-debounce", "50ms")
	cmd.Env = append(os.Environ(), env...)
	var logs strings.Builder
	cmd.Stderr = &logs
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	t.Cleanup(func() {
		// The second interrupt skips the drain delay.
		_ = cmd.Process.Signal(os.Interrupt)
		time.Sleep(50 * time.Millisecond)
		_ = cmd.Process.Signal(os.Interrupt)
		select {
		case <-exited:
		case <-time.After(5 * time.Second):
			_ = cmd.Process.Kill()
			<-exited
		}
		if t.Failed() {
			t.Logf("redirector log:\n%s", logs.String())
		}
	})

	in := instance{path, fmt.Sprintf("http://127.0.0.1:%d", ports[0]), fmt.Sprintf("http://127.0.0.1:%d", ports[1])}
	eventually(t, "ready", func() bool {
		resp, err := http.Get(in.mgmt + "/ready")
		if err != nil {
			return false
		}
		resp.Body.Close()
		return resp.StatusCode == http.StatusOK
	})
	return in
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("timed out waiting: %s", what)
}

// get requests target, which may start with a host, and returns the status
// and Location header.
func (in instance) get(t *testing.T, target string) (int, string) {
	t.Helper()
	host, path := "", target
	if !strings.HasPrefix(target, "/") {
		host, path, _ = strings.Cut(target, "/")
		path = "/" + path
	}
	req, err := http.NewRequest(http.MethodGet, in.traffic+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Host = host
	resp, err := http.DefaultTransport.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode, resp.Header.Get("Location")
}

type want struct {
	target   string
	status   int
	location string
}

func TestShippedConfigs(t *testing.T) {
	for config, wants := range map[string][]want{
		"config.yaml": {
			{"/old-home", 301, "https://example.com/"},
			{"/old-home?a=1", 301, "https://example.com/?a=1"},
			{"/api/v1/legacy", 301, "https://api.example.com/v2/"},
			{"/api/v1/users", 307, "https://api.example.com/v2/users"},
			{"/blog/hello-world", 301, "https://blog.example.com/hello-world"},
			{"/product/12345", 302, "https://shop.example.com/item/12345"},
			{"/user/johndoe/profile", 301, "https://profiles.example.com/johndoe"},
			{"/category/electronics/item/42", 301, "https://shop.example.com/electronics/42"},
			{"/docs/v1/guide", 301, "https://docs.example.com/v1/guide"},
			{"/legacy/a/b/c/d", 301, "https://new.example.com/a/b/c/d"},
			{"old.example.com/x/y", 301, "https://new.example.com/x/y"},
			{"old.example.com:8080/x", 301, "https://new.example.com/x"},
			{"/gateway/x", 301, "https://gateway.example.com/x"},
			{"/landing", 302, "https://example.com/landing-variant-b"},
			{"/wp-admin/x", 404, ""},
			{"/.env", 403, ""},
			{"/old-product", 410, ""},
			{"/anything/else", 302, "https://example.com/not-found"},
		},
		"examples/shortform/config.yaml": {
			{"/old-home", 301, "https://example.com/"},
			{"/temp-promo", 302, "https://shop.example.com/sale"},
			{"/blog/a/b", 301, "https://blog.example.com/a/b"},
			{"/api/v1/users", 307, "https://api.example.com/v2/users"},
			{"/search/x?q=1", 307, "https://search.example.com/x?q=1"},
			{"old.example.com/a", 301, "https://new.example.com/a"},
			{"legacy.example.com/app/x", 301, "https://app.example.com/x"},
			{"/files/a.txt", 301, "https://files.example.com/a.txt"},
			{"/legacy/a/b", 301, "https://new.example.com/a/b"},
			{"/product/7", 302, "https://shop.example.com/item/7"},
			{"/user/jo/profile", 301, "https://profiles.example.com/jo"},
			{"/wp-admin", 404, ""},
			{"/promo/spring", 302, "https://shop.example.com/spring-sale"},
			{"/campaign/bf/tv", 302, "https://shop.example.com/black-friday/tv"},
			{"/landing/a/b", 302, "https://example.com/landing/a/b"},
			{"/go/x1", 302, "https://example.com/links/x1"},
			{"promo.example.com/x", 302, "https://shop.example.com/x"},
			{"/page1.html", 301, "https://example.com/pages/1"},
			{"/index.html", 301, "https://example.com/"},
			{"/c/12-shoes", 301, "https://shop.example.com/category/shoes?id=12"},
			{"/nothing", 302, "https://example.com/not-found"},
		},
		"test/config/benchmark.yaml": {
			{"/exact/path/one", 301, "https://example.com/one"},
			{"/docs/v2/a", 301, "https://docs.example.com/v2/a"},
			{"/article/2024/05/title", 301, "https://archive.example.com/2024-05/title"},
			{"/assets/a/b.js", 301, "https://cdn.example.com/a/b.js"},
			{"/images/a.jpg", 301, "https://images.example.com/a.jpg"},
			{"/static/x/bundle.js", 301, "https://cdn.example.com/js/x/bundle.js"},
			{"/.env", 403, ""},
			{"/x", 302, "https://example.com/not-found"},
		},
	} {
		t.Run(config, func(t *testing.T) {
			in := start(t, filepath.Join(root, config))
			for _, w := range wants {
				if status, location := in.get(t, w.target); status != w.status || location != w.location {
					t.Errorf("%s: %d %q, want %d %q", w.target, status, location, w.status, w.location)
				}
			}
		})
	}
}

func TestEnvironmentVariableInConfig(t *testing.T) {
	in := start(t, filepath.Join(root, "config.yaml"), "API_GATEWAY_URL=https://gw.example.net")
	if _, location := in.get(t, "/gateway/x"); location != "https://gw.example.net/x" {
		t.Errorf("location %q", location)
	}
}

func TestHotReload(t *testing.T) {
	in := start(t, filepath.Join(root, "examples/shortform/config.yaml"))
	include := filepath.Join(filepath.Dir(in.config), "rules", "marketing.csv")
	if err := os.WriteFile(include, []byte("/promo/spring,https://example.com/new,302\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	eventually(t, "included file to be reloaded", func() bool {
		_, location := in.get(t, "/promo/spring")
		return location == "https://example.com/new"
	})

	if err := os.WriteFile(in.config, []byte("rules: [broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	if _, location := in.get(t, "/promo/spring"); location != "https://example.com/new" {
		t.Errorf("broken config replaced the running one: %q", location)
	}
}

// The syncer merges two teams and delivers to a redirector that requires a key.
func TestMultiTeamSync(t *testing.T) {
	dir := t.TempDir()
	const cfg = `server:
  port: 1
  management_port: 1
auth:
  enabled: true
  api_keys:
    - {name: syncer, key: "${SYNC_KEY}", permissions: [write]}
rules:
  - /local -> https://example.com/local
`
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	const key = "e2e-0123456789abcdef0123456789abcdef"
	in := start(t, filepath.Join(dir, "config.yaml"), "SYNC_KEY="+key)

	sync := func(key string) (string, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, filepath.Join(binDir, "redirector-sync"), "-config", "syncer.yaml", "-one-shot")
		cmd.Dir = filepath.Join(root, "examples/multi-team")
		cmd.Env = append(os.Environ(), "REDIRECTOR_URL="+in.mgmt, "REDIRECTOR_API_KEY="+key)
		out, err := cmd.CombinedOutput()
		return string(out), err
	}

	if out, err := sync("wrong"); err == nil || !strings.Contains(out, "401") {
		t.Errorf("wrong key: %v\n%s", err, out)
	}
	if status, _ := in.get(t, "/local"); status != 301 {
		t.Errorf("rejected push changed the rules")
	}
	if out, err := sync(key); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	for _, w := range []want{
		{"/promo/spring", 302, "https://example.com/spring-sale"},
		{"/campaign/bf/tv", 301, "https://shop.example.com/black-friday/tv"},
		{"/docs/v1/a", 301, "https://docs.example.com/v2/a"},
		{"/api/v1/users", 307, "https://api.example.com/v2/users"},
		{"/local", 404, ""},
	} {
		if status, location := in.get(t, w.target); status != w.status || location != w.location {
			t.Errorf("%s: %d %q, want %d %q", w.target, status, location, w.status, w.location)
		}
	}

	// Auth from the local config still protects the API.
	for path, status := range map[string]int{"/api/v1/config": 401, "/metrics": 401, "/health": 200} {
		resp, err := http.Get(in.mgmt + path)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		if resp.StatusCode != status {
			t.Errorf("%s without a key: %d, want %d", path, resp.StatusCode, status)
		}
	}
}

func TestShippedSyncerConfigs(t *testing.T) {
	for _, name := range []string{"GITHUB_TOKEN", "REDIRECTOR_API_KEY", "REDIRECTOR_STAGING_API_KEY", "WEBHOOK_SECRET"} {
		t.Setenv(name, "0123456789abcdef")
	}
	for _, path := range []string{"syncer.yaml", "examples/multi-team/syncer.yaml", "examples/multi-team/syncer-remote.yaml"} {
		cfg, err := syncer.LoadConfig(filepath.Join(root, path))
		if err != nil {
			t.Error(err)
			continue
		}
		s, err := syncer.New(cfg, nil)
		if err != nil {
			t.Errorf("%s: %v", path, err)
			continue
		}
		_ = s.Close()
	}
}

func TestLintJSON(t *testing.T) {
	out, err := exec.Command(filepath.Join(binDir, "redirector-sync"), "-lint", "-lint-json", "-lint-config", filepath.Join(root, "config.yaml")).Output()
	if err != nil {
		t.Fatal(err)
	}
	var result struct {
		Rules int `json:"rules_count"`
	}
	if err := json.Unmarshal(out, &result); err != nil || result.Rules == 0 {
		t.Errorf("result %+v, error %v", result, err)
	}
}
