package providers

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog/log"
	"gopkg.in/yaml.v3"

	"github.com/PlatformNerds/the-redirector/internal/config"
)

// maxConfigBytes limits how much is read from any remote source.
const maxConfigBytes = 16 << 20

// decodeConfig fills out from a source's "config" map. Unknown keys and
// values of the wrong type are errors: ignoring them could, for example, turn
// a pinned commit into "whatever is on the default branch".
func decodeConfig(sourceType string, cfg map[string]interface{}, out any) error {
	data, err := yaml.Marshal(cfg)
	if err != nil {
		return fmt.Errorf("%s source: %w", sourceType, err)
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(out); err != nil {
		return fmt.Errorf("%s source: invalid config: %w", sourceType, err)
	}
	if interval, ok := cfg["poll_interval"].(string); ok && strings.HasPrefix(interval, "-") {
		return fmt.Errorf("%s source: poll_interval must be positive", sourceType)
	}
	return nil
}

func required(sourceType, key, value string) error {
	if value == "" {
		return fmt.Errorf("%s source requires '%s'", sourceType, key)
	}
	return nil
}

// readLimited reads a response, refusing anything implausibly large.
func readLimited(r io.Reader) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, maxConfigBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxConfigBytes {
		return nil, fmt.Errorf("response is larger than %d MiB", maxConfigBytes>>20)
	}
	return data, nil
}

// newHTTPClient returns a client that does not carry credentials to another
// host. Go only strips the standard ones (Authorization, Cookie) itself.
func newHTTPClient(timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout: timeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return errors.New("too many redirects")
			}
			first := via[0].URL
			if req.URL.Host != first.Host || (first.Scheme == "https" && req.URL.Scheme != "https") {
				req.Header = http.Header{"Accept": req.Header.Values("Accept")}
			}
			return nil
		},
	}
}

// do sends a request. Errors name only the host and path, because a query
// string or user info may hold credentials.
func do(client *http.Client, req *http.Request) (*http.Response, error) {
	resp, err := client.Do(req)
	if err != nil {
		var urlErr *url.Error
		if errors.As(err, &urlErr) {
			err = urlErr.Err
		}
		return nil, fmt.Errorf("requesting %s: %w", safeURL(req.URL), clean(err))
	}
	return resp, nil
}

func statusError(req *http.Request, status int) error {
	hint := ""
	switch status {
	case http.StatusUnauthorized:
		hint = " (authentication failed)"
	case http.StatusForbidden:
		hint = " (access forbidden or rate limited)"
	case http.StatusNotFound:
		hint = " (not found or not accessible)"
	}
	return fmt.Errorf("HTTP %d%s from %s", status, hint, safeURL(req.URL))
}

func safeURL(u *url.URL) string { return u.Scheme + "://" + u.Host + u.EscapedPath() }

// getJSON sends req and decodes a 200 response into out, unless out is nil.
func getJSON(client *http.Client, req *http.Request, out any) error {
	resp, err := do(client, req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return statusError(req, resp.StatusCode)
	}
	if out == nil {
		return nil
	}
	data, err := readLimited(resp.Body)
	if err != nil {
		return fmt.Errorf("reading %s: %w", safeURL(req.URL), err)
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("decoding %s: %w", safeURL(req.URL), err)
	}
	return nil
}

// configCache fetches configs with conditional requests. "Not modified" means
// the config that was parsed earlier is still current; it is not a failure.
// The same config is also returned if the server sent the same content again.
type configCache struct {
	mu   sync.Mutex
	url  string
	etag string
	hash [sha256.Size]byte
	cfg  *config.Config
}

func (c *configCache) fetch(client *http.Client, req *http.Request) (*config.Config, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	target := req.URL.String()
	if c.cfg != nil && c.etag != "" && c.url == target {
		req.Header.Set("If-None-Match", c.etag)
	}
	resp, err := do(client, req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusNotModified:
		if c.cfg == nil || c.url != target {
			return nil, statusError(req, resp.StatusCode)
		}
		return c.cfg, nil
	default:
		return nil, statusError(req, resp.StatusCode)
	}

	data, err := readLimited(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", safeURL(req.URL), err)
	}
	hash := sha256.Sum256(data)
	if c.cfg != nil && c.url == target && c.hash == hash {
		c.etag = resp.Header.Get("ETag")
		return c.cfg, nil
	}
	cfg, err := config.ParseBytes(data)
	if err != nil {
		return nil, fmt.Errorf("parsing config: %w", err)
	}
	// Remember the ETag only once the content is known to be good. Otherwise a
	// broken file would be "not modified" from then on.
	c.url, c.etag, c.hash, c.cfg = target, resp.Header.Get("ETag"), hash, cfg
	return cfg, nil
}

// bounded limits a call made while watching. Without a limit, an endpoint that
// never answers would silently end the detection of changes.
func bounded[T any](ctx context.Context, call func(context.Context) (T, error)) (T, error) {
	ctx, cancel := context.WithTimeout(ctx, watchTimeout)
	defer cancel()
	return call(ctx)
}

var watchTimeout = DefaultSourceOptions().Timeout

// pollForChanges fetches periodically and emits a config whenever the source
// returned a new one.
func pollForChanges(ctx context.Context, name string, interval time.Duration, fetch func(context.Context) (*config.Config, error)) <-chan *config.Config {
	updates := make(chan *config.Config, 1)
	go func() {
		defer close(updates)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		var last *config.Config
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
			cfg, err := bounded(ctx, fetch)
			if err != nil {
				log.Warn().Err(err).Str("source", name).Msg("Polling failed")
				continue
			}
			if cfg == last {
				continue
			}
			last = cfg
			select {
			case updates <- cfg:
			case <-ctx.Done():
				return
			}
		}
	}()
	return updates
}

// Git hosting

// DeploymentStrategy defines which revision of a repository is deployed.
type DeploymentStrategy string

const (
	// StrategyRelease deploys the latest release. Recommended for production.
	StrategyRelease DeploymentStrategy = "release"
	// StrategyTag deploys the first tag the API lists that matches tag_pattern.
	StrategyTag DeploymentStrategy = "tag"
	// StrategyBranch deploys the head of a branch.
	StrategyBranch DeploymentStrategy = "branch"
	// StrategyCommit deploys one fixed commit.
	StrategyCommit DeploymentStrategy = "commit"
)

var fullSHA = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)

// checkRevision validates strategy and ref together. A pinned commit must be a
// full SHA: an abbreviated one, or a branch name, could start to mean
// something else.
func checkRevision(strategy DeploymentStrategy, ref string) error {
	switch strategy {
	case StrategyRelease, StrategyTag, StrategyBranch:
		return nil
	case StrategyCommit:
		if !fullSHA.MatchString(ref) {
			return fmt.Errorf("strategy %q requires 'ref' to be a full commit SHA (lowercase hex), got %q", strategy, ref)
		}
		return nil
	default:
		return fmt.Errorf("unknown strategy %q (use release, tag, branch or commit)", strategy)
	}
}

// branchFor maps an environment to its branch.
func branchFor(environment string) string {
	switch environment {
	case "production":
		return "main"
	case "development":
		return "develop"
	default: // includes staging
		return environment
	}
}
