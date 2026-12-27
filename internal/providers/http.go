// Package providers implements configuration sources.
// This file implements HTTP/HTTPS endpoint integration.
package providers

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/PlatformNerds/the-redirector/internal/config"
)

func init() {
	Registry.Register("http", NewHTTPSource)
}

// HTTPSource reads configuration from an HTTP/HTTPS endpoint.
type HTTPSource struct {
	url         string
	headers     map[string]string
	basicAuth   *HTTPBasicAuth
	bearerToken string
	options     SourceOptions
	client      *http.Client
	cache       configCache
}

// HTTPBasicAuth configures HTTP basic authentication.
type HTTPBasicAuth struct {
	Username string `yaml:"username"`
	Password string `yaml:"password"`
}

// HTTPSourceConfig configures the HTTP source.
type HTTPSourceConfig struct {
	URL          string            `yaml:"url"`
	Headers      map[string]string `yaml:"headers"`
	Timeout      time.Duration     `yaml:"timeout"`
	BasicAuth    *HTTPBasicAuth    `yaml:"basic_auth"`
	BearerToken  string            `yaml:"bearer_token"`
	PollInterval time.Duration     `yaml:"poll_interval"`
}

// NewHTTPSource creates a new HTTP configuration source from a config map.
func NewHTTPSource(cfg map[string]interface{}) (Source, error) {
	c := HTTPSourceConfig{Timeout: 30 * time.Second, PollInterval: DefaultSourceOptions().PollInterval}
	if err := decodeConfig("http", cfg, &c); err != nil {
		return nil, err
	}
	if err := required("http", "url", c.URL); err != nil {
		return nil, err
	}
	if c.BasicAuth != nil && c.BasicAuth.Username == "" {
		return nil, errors.New("http source: basic_auth requires a username")
	}
	if c.BasicAuth != nil && c.BearerToken != "" {
		return nil, errors.New("http source: use either basic_auth or bearer_token, not both")
	}
	if c.Timeout <= 0 || c.PollInterval <= 0 {
		return nil, errors.New("http source: timeout and poll_interval must be positive")
	}
	options := DefaultSourceOptions()
	options.PollInterval = c.PollInterval
	return &HTTPSource{
		url:         c.URL,
		headers:     c.Headers,
		basicAuth:   c.BasicAuth,
		bearerToken: c.BearerToken,
		options:     options,
		client:      newHTTPClient(c.Timeout),
	}, nil
}

// Name returns the source type identifier.
func (h *HTTPSource) Name() string {
	return "http"
}

// Fetch retrieves the configuration from the HTTP endpoint.
func (h *HTTPSource) Fetch(ctx context.Context) (*config.Config, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, h.url, nil)
	if err != nil {
		return nil, fmt.Errorf("creating request: %w", clean(err))
	}
	h.addHeaders(req)
	return h.cache.fetch(h.client, req)
}

// addHeaders adds authentication and custom headers to the request.
func (h *HTTPSource) addHeaders(req *http.Request) {
	for k, v := range h.headers {
		req.Header.Set(k, v)
	}

	if h.bearerToken != "" {
		req.Header.Set("Authorization", "Bearer "+h.bearerToken)
	}

	if h.basicAuth != nil {
		req.SetBasicAuth(h.basicAuth.Username, h.basicAuth.Password)
	}
}

// Watch polls the HTTP endpoint for changes.
func (h *HTTPSource) Watch(ctx context.Context) (<-chan *config.Config, error) {
	return pollForChanges(ctx, "http", h.options.PollInterval, h.Fetch), nil
}

// SupportsWatch returns false — HTTP uses polling, not real-time push.
func (h *HTTPSource) SupportsWatch() bool {
	return false
}

// Validate checks that the HTTP endpoint is accessible.
func (h *HTTPSource) Validate(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, "HEAD", h.url, nil)
	if err != nil {
		return fmt.Errorf("creating request: %w", clean(err))
	}

	h.addHeaders(req)

	resp, err := do(h.client, req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 400 && resp.StatusCode != http.StatusMethodNotAllowed {
		return statusError(req, resp.StatusCode)
	}

	return nil
}

// Close releases any resources.
func (h *HTTPSource) Close() error {
	return nil
}
