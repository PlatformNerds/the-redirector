package providers

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/PlatformNerds/the-redirector/internal/config"
)

const testSHA = "0123456789abcdef0123456789abcdef01234567"

func newTestSource(t *testing.T, kind string, cfg map[string]interface{}) Source {
	t.Helper()
	factory, ok := Registry.Get(kind)
	if !ok {
		t.Fatalf("no source %q", kind)
	}
	source, err := factory(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return source
}

// Every source rejects keys it does not know and values of the wrong type.
func TestSources_StrictConfig(t *testing.T) {
	minimal := map[string]map[string]interface{}{
		"file":           {"path": "c.yaml"},
		"http":           {"url": "https://example.com"},
		"github":         {"repository": "o/r"},
		"gitlab":         {"project": "o/r"},
		"s3":             {"bucket": "b", "key": "k"},
		"gcs":            {"bucket": "b", "object": "o"},
		"azureblob":      {"container": "c", "blob_name": "b"},
		"consul":         {"key": "k"},
		"etcd":           {"key": "k"},
		"parameterstore": {"path": "/p"},
		"secretsmanager": {"secret_id": "s"},
	}
	for _, kind := range Registry.List() {
		cfg, ok := minimal[kind]
		if !ok {
			t.Errorf("no test config for source %q", kind)
			continue
		}
		factory, _ := Registry.Get(kind)
		for key, value := range map[string]interface{}{"no_such_key": "x", "poll_interval": "soon"} {
			bad := map[string]interface{}{key: value}
			for k, v := range cfg {
				bad[k] = v
			}
			if _, err := factory(bad); err == nil || !strings.Contains(err.Error(), "invalid config") {
				t.Errorf("%s with %s=%v: error = %v", kind, key, value, err)
			}
		}
	}
}

func TestHTTPSource_HeadersAndBasicAuthFromConfig(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pass, _ := r.BasicAuth()
		if user != "u" || pass != "p" || r.Header.Get("X-Token") != "t" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(validTestConfig))
	}))
	defer srv.Close()
	source := newTestSource(t, "http", map[string]interface{}{
		"url":        srv.URL,
		"headers":    map[string]string{"X-Token": "t"},
		"basic_auth": map[string]string{"username": "u", "password": "p"},
	})
	if _, err := source.Fetch(context.Background()); err != nil {
		t.Error(err)
	}
}

// 304 means the known config is still current, not that the source failed.
func TestConditionalFetch(t *testing.T) {
	body, etag := validTestConfig, `"1"`
	var conditional int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("If-None-Match") == etag {
			conditional++
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", etag)
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()

	for kind, cfg := range map[string]map[string]interface{}{
		"http":   {"url": srv.URL},
		"github": {"repository": "o/r", "base_url": srv.URL, "strategy": "commit", "ref": testSHA},
		"gitlab": {"project": "o/r", "base_url": srv.URL, "strategy": "commit", "ref": testSHA},
	} {
		t.Run(kind, func(t *testing.T) {
			body, etag, conditional = validTestConfig, `"1"`, 0
			source := newTestSource(t, kind, cfg)
			first, err := source.Fetch(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			second, err := source.Fetch(context.Background())
			if err != nil || second != first || conditional != 1 {
				t.Fatalf("second fetch: same=%v conditional=%d err=%v", second == first, conditional, err)
			}

			// A broken version keeps failing instead of becoming "unchanged".
			body, etag = "rules: [", `"2"`
			for range 2 {
				if _, err := source.Fetch(context.Background()); err == nil {
					t.Fatal("broken config accepted")
				}
			}
			body, etag = validTestConfig+"\n", `"3"`
			if third, err := source.Fetch(context.Background()); err != nil || third == first {
				t.Fatalf("after repair: new=%v err=%v", third != first, err)
			}
		})
	}
}

func TestGitSources_PinningFailsClosed(t *testing.T) {
	var requested []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requested = append(requested, r.URL.RequestURI())
		switch {
		case strings.Contains(r.URL.Path, "/branches/"):
			_, _ = w.Write([]byte(`{}`)) // no commit
		case strings.HasSuffix(r.URL.Path, "/tags"), strings.HasSuffix(r.URL.Path, "/releases"):
			w.WriteHeader(http.StatusForbidden)
		default:
			_, _ = w.Write([]byte(validTestConfig))
		}
	}))
	defer srv.Close()

	base := map[string]map[string]interface{}{
		"github": {"repository": "o/r", "base_url": srv.URL},
		"gitlab": {"project": "o/r", "base_url": srv.URL},
	}
	with := func(kind string, extra map[string]interface{}) map[string]interface{} {
		cfg := map[string]interface{}{}
		for k, v := range base[kind] {
			cfg[k] = v
		}
		for k, v := range extra {
			cfg[k] = v
		}
		return cfg
	}

	for kind := range base {
		factory, _ := Registry.Get(kind)
		for name, bad := range map[string]map[string]interface{}{
			"commit without ref":  {"strategy": "commit"},
			"abbreviated commit":  {"strategy": "commit", "ref": testSHA[:12]},
			"branch as a commit":  {"strategy": "commit", "ref": "main"},
			"unknown strategy":    {"strategy": "latest"},
			"misspelled strategy": {"stratgy": "commit", "ref": testSHA},
		} {
			if _, err := factory(with(kind, bad)); err == nil {
				t.Errorf("%s: %s accepted", kind, name)
			}
		}

		for _, strategy := range []string{"branch", "tag", "release"} {
			requested = nil
			source := newTestSource(t, kind, with(kind, map[string]interface{}{"strategy": strategy}))
			if _, err := source.Fetch(context.Background()); err == nil {
				t.Errorf("%s %s: fetched without a revision", kind, strategy)
			}
			if len(requested) != 1 {
				t.Errorf("%s %s: continued to request %v", kind, strategy, requested[1:])
			}
		}

		requested = nil
		source := newTestSource(t, kind, with(kind, map[string]interface{}{"ref": testSHA}))
		if _, err := source.Fetch(context.Background()); err != nil {
			t.Error(err)
		}
		if len(requested) != 1 || !strings.HasSuffix(requested[0], "ref="+testSHA) {
			t.Errorf("%s: pinned commit requested %v", kind, requested)
		}
	}
}

// PRIVATE-TOKEN and custom headers are not stripped by net/http.
func TestCredentialsStayOnTheirHost(t *testing.T) {
	var leaked http.Header
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		leaked = r.Header.Clone()
		_, _ = w.Write([]byte(validTestConfig))
	}))
	defer other.Close()
	srv := httptest.NewServer(http.RedirectHandler(other.URL, http.StatusFound))
	defer srv.Close()

	for kind, cfg := range map[string]map[string]interface{}{
		"gitlab": {"project": "o/r", "base_url": srv.URL, "ref": testSHA, "token": "secret"},
		"github": {"repository": "o/r", "base_url": srv.URL, "ref": testSHA, "token": "secret"},
		"http":   {"url": srv.URL, "headers": map[string]string{"X-Token": "secret"}},
	} {
		leaked = nil
		if _, err := newTestSource(t, kind, cfg).Fetch(context.Background()); err != nil {
			t.Errorf("%s: %v", kind, err)
		}
		if leaked == nil {
			t.Errorf("%s: redirect not followed", kind)
		}
		for name, values := range leaked {
			if strings.Contains(strings.Join(values, ""), "secret") {
				t.Errorf("%s: %s sent to another host", kind, name)
			}
		}
	}
}

func TestFetchLimitsAndErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/big" {
			_, _ = w.Write(make([]byte, maxConfigBytes+1))
			return
		}
		w.WriteHeader(http.StatusTeapot)
		_, _ = w.Write([]byte("response-body"))
	}))
	url := srv.URL
	fetch := func(path string) string {
		_, err := newTestSource(t, "http", map[string]interface{}{"url": url + path}).Fetch(context.Background())
		if err == nil {
			t.Fatalf("%s: no error", path)
		}
		return err.Error()
	}
	if msg := fetch("/big"); !strings.Contains(msg, "larger than") {
		t.Error(msg)
	}
	status := fetch("/x?sig=secret")
	srv.Close()
	for _, msg := range []string{status, fetch("/x?sig=secret")} {
		if strings.Contains(msg, "secret") || strings.Contains(msg, "response-body") {
			t.Errorf("error reveals too much: %s", msg)
		}
	}
}

func TestWatch_EmitsOnlyChanges(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("If-None-Match") == `"1"` {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", `"1"`)
		_, _ = w.Write([]byte(validTestConfig))
	}))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	updates, err := newTestSource(t, "http", map[string]interface{}{"url": srv.URL, "poll_interval": "10ms"}).Watch(ctx)
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for range updates {
		count++
	}
	if count != 1 {
		t.Errorf("got %d updates for one version", count)
	}
}

// A request that is never answered must not end the detection of changes.
func TestWatch_SurvivesHangingRequest(t *testing.T) {
	old := watchTimeout
	watchTimeout = 50 * time.Millisecond
	defer func() { watchTimeout = old }()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	calls := 0
	want := &config.Config{}
	updates := pollForChanges(ctx, "test", time.Millisecond, func(ctx context.Context) (*config.Config, error) {
		if calls++; calls == 1 {
			<-ctx.Done()
			return nil, ctx.Err()
		}
		return want, nil
	})
	select {
	case got := <-updates:
		if got != want {
			t.Errorf("got %v", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("still waiting for the first request")
	}
}
