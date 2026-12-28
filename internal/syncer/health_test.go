package syncer

import (
	"context"
	"errors"
	"net"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/PlatformNerds/the-redirector/internal/config"
)

// stuckSource ignores its context, as a badly behaved SDK would.
type stuckSource struct {
	fakeSource
	stuck chan struct{} // nil while it works
}

func (s *stuckSource) Fetch(ctx context.Context) (*config.Config, error) {
	if s.stuck != nil {
		s.fetches.Add(1)
		<-s.stuck
	}
	return s.fakeSource.Fetch(ctx)
}

func get(t *testing.T, s *Syncer, path string) (int, string) {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", path, nil)
	req.Host = "localhost"
	s.monitoringHandler().ServeHTTP(rec, req)
	return rec.Code, rec.Body.String()
}

func TestSync_StuckSource(t *testing.T) {
	cfg := twoSources()
	for i := range cfg.Sources {
		cfg.Sources[i].Timeout = 50 * time.Millisecond
	}
	stuck := &stuckSource{fakeSource: fakeSource{yaml: rules(rule("a", "exact", "/a")).yaml}}
	good := rules(rule("b", "exact", "/b"))
	s := build(t, cfg, &stuck.fakeSource, good)
	s.sources[0] = stuck

	if err := s.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	if code, body := get(t, s, "/health"); code != 200 || !strings.Contains(body, `"healthy"`) {
		t.Errorf("health %d %s", code, body)
	}

	stuck.stuck = make(chan struct{})
	good.yaml = rules(rule("new", "exact", "/new")).yaml
	for range 3 {
		start := time.Now()
		merged, err := s.fetchAndMerge(context.Background())
		if err != nil || ids(merged) != "h/new l/a" {
			t.Fatalf("rules %v, error %v", merged, err)
		}
		if took := time.Since(start); took > 2*time.Second {
			t.Errorf("took %v", took)
		}
	}
	if n := stuck.fetches.Load(); n != 2 { // one good, one stuck
		t.Errorf("%d fetches: more requests pile up behind a stuck one", n)
	}

	code, health := get(t, s, "/health")
	if code != 200 || !strings.Contains(health, "degraded") || strings.Contains(health, "low") {
		t.Errorf("health %d %s", code, health)
	}
	status := s.GetStatus().Sources
	if status[0].Healthy || status[0].LastSuccess.IsZero() || !strings.Contains(status[0].Error, "50ms") || !status[1].Healthy {
		t.Errorf("status %+v", status)
	}
	_, metrics := get(t, s, "/metrics")
	for _, want := range []string{
		`redirector_sync_fetch_total{source="low",status="timeout"} 3`,
		`redirector_sync_source_up{source="low"} 0`,
		`redirector_sync_source_up{source="high"} 1`,
		`redirector_sync_source_last_success_timestamp_seconds{source="low"}`,
	} {
		if !strings.Contains(metrics, want) {
			t.Errorf("no %s in metrics", want)
		}
	}

	close(stuck.stuck)
	time.Sleep(20 * time.Millisecond)
	if err := s.Sync(context.Background()); err != nil || !s.GetStatus().Sources[0].Healthy {
		t.Errorf("did not recover: %v, %+v", err, s.GetStatus().Sources[0])
	}
}

// Every remote source has to give up when an endpoint accepts connections but
// never answers.
func TestFetch_EveryProviderHasADeadline(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			if _, err := ln.Accept(); err != nil {
				return
			}
		}
	}()
	addr := ln.Addr().String()
	for k, v := range map[string]string{
		"AWS_ACCESS_KEY_ID": "x", "AWS_SECRET_ACCESS_KEY": "y", "AWS_REGION": "us-east-1", "AWS_ENDPOINT_URL": "http://" + addr,
		"AWS_CONFIG_FILE": "/dev/null", "AWS_SHARED_CREDENTIALS_FILE": "/dev/null",
	} {
		t.Setenv(k, v)
	}
	for kind, settings := range map[string]map[string]any{
		"http":           {"url": "http://" + addr},
		"github":         {"repository": "o/r", "base_url": "http://" + addr},
		"gitlab":         {"project": "o/r", "base_url": "http://" + addr},
		"s3":             {"bucket": "b", "key": "k", "endpoint": "http://" + addr},
		"parameterstore": {"path": "/p"},
		"secretsmanager": {"secret_id": "s"},
		"azureblob":      {"container": "c", "blob_name": "b", "connection_string": "DefaultEndpointsProtocol=http;AccountName=a;AccountKey=a2V5;BlobEndpoint=http://" + addr + "/a;"},
		"gcs":            {"bucket": "b", "object": "o", "endpoint": "http://" + addr + "/storage/v1/"},
		"consul":         {"key": "k", "address": addr},
		"etcd":           {"key": "k", "endpoints": []string{addr}},
	} {
		t.Run(kind, func(t *testing.T) {
			cfg := DefaultConfig()
			cfg.Sources = []SourceConfig{{Name: "x", Type: kind, Timeout: 300 * time.Millisecond, Config: settings}}
			s, err := New(cfg, nil)
			if err != nil {
				t.Fatal(err)
			}
			start := time.Now()
			_, err = s.fetch(context.Background(), 0)
			if took := time.Since(start); !errors.Is(err, context.DeadlineExceeded) || took > 3*time.Second {
				t.Errorf("after %v: %v", took, err)
			}
			// The provider itself has to give up too, or it leaks.
			select {
			case s.fetching[0] <- struct{}{}:
			case <-time.After(3 * time.Second):
				t.Error("the request goes on in the background")
			}
			_ = s.Close()
		})
	}
}

// One team's mistake must not keep the others from updating.
func TestMerge_LintErrorFallsBackToLastGood(t *testing.T) {
	const loop = "rules:\n- {id: b, match: {path: /b}, redirect: {to: /b}}\n"
	a, b := rules(rule("a", "exact", "/a")), rules(rule("b", "exact", "/b"))
	s := build(t, twoSources(), a, b)
	if err := s.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	b.yaml = loop
	a.yaml = rules(rule("a2", "exact", "/a2")).yaml
	got, err := s.fetchAndMerge(context.Background())
	if err != nil || ids(got) != "h/b l/a2" || got.Rules[0].Redirect.To == "/b" {
		t.Fatalf("rules %+v, error %v", got, err)
	}
	status := s.GetStatus()
	if src := status.Sources[1]; src.Healthy || !strings.Contains(src.Error, "lint") || len(status.LastMergeReport.Warnings) != 1 {
		t.Errorf("not reported: %+v, warnings %v", src, status.LastMergeReport.Warnings)
	}

	// Without a last good version the sync has to fail.
	_, err = build(t, twoSources(), a, b).fetchAndMerge(context.Background())
	var lintErr *LintError
	if !errors.As(err, &lintErr) || lintErr.Source != "high" {
		t.Errorf("error %v", err)
	}
}

func TestMerge_LintErrorOnlyAfterMergingNamesSources(t *testing.T) {
	_, err := build(t, twoSources(noPrefix),
		rules("- {id: a, match: {path: /a}, redirect: {to: /b}}\n"),
		rules("- {id: b, match: {path: /b}, redirect: {to: /a}}\n")).fetchAndMerge(context.Background())
	var lintErr *LintError
	if !errors.As(err, &lintErr) || lintErr.Source != "merged" || !strings.Contains(err.Error(), "high, low") ||
		!strings.Contains(err.Error(), "Circular") {
		t.Errorf("error %v", err)
	}
}

func TestMonitoring_WithoutTokenNeedsLocalHost(t *testing.T) {
	for _, tt := range []struct {
		host, token string
		want        int
	}{
		{"localhost:8083", "", 200}, {"127.0.0.1:8083", "", 200}, {"[::1]:8083", "", 200},
		{"rebind.example:8083", "", 403}, {"rebind.example", "0123456789abcdef", 200},
	} {
		s := build(t, twoSources(func(c *Config) { c.Monitoring.Token = tt.token }), &fakeSource{}, &fakeSource{})
		for path, want := range map[string]int{"/status": tt.want, "/metrics": tt.want, "/health": 200} {
			rec := httptest.NewRecorder()
			req := httptest.NewRequest("GET", path, nil)
			req.Host = tt.host
			req.Header.Set("Authorization", "Bearer "+tt.token)
			s.monitoringHandler().ServeHTTP(rec, req)
			if rec.Code != want {
				t.Errorf("%s%s: %d, want %d", tt.host, path, rec.Code, want)
			}
		}
	}
}
