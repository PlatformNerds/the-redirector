// Package syncer merges redirect rules from several sources and delivers them
// to redirector instances.
package syncer

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/PlatformNerds/the-redirector/internal/config"
)

// How sources are combined.
const (
	// ModeMerge combines the rules of all sources.
	ModeMerge = "merge"
	// ModeFailover uses the highest-priority source that works.
	ModeFailover = "failover"
)

// What happens when two sources define a rule for the same path.
const (
	// ConflictError fails the sync.
	ConflictError = "error"
	// ConflictPriority keeps the rule of the source with the higher priority.
	ConflictPriority = "priority"
	// ConflictFirst keeps the rule of the source listed first.
	ConflictFirst = "first"
)

// Config configures the syncer. It is read from syncer.yaml.
type Config struct {
	// Mode is "merge" (default) or "failover".
	Mode string `yaml:"mode"`

	// SyncInterval is how often all sources are fetched and all targets are
	// updated, in addition to webhooks and detected changes.
	SyncInterval time.Duration `yaml:"sync_interval"`

	Sources    []SourceConfig   `yaml:"sources"`
	Merge      MergeConfig      `yaml:"merge"`
	Targets    []TargetConfig   `yaml:"targets"`
	Output     OutputConfig     `yaml:"output"`
	Retry      RetryConfig      `yaml:"retry"`
	Webhook    WebhookConfig    `yaml:"webhook"`
	Monitoring MonitoringConfig `yaml:"monitoring"`

	LogLevel  string `yaml:"log_level"`
	LogFormat string `yaml:"log_format"`
}

// SourceConfig configures one source of rules.
type SourceConfig struct {
	// Name identifies the source, e.g. "marketing". Generated if empty.
	Name string `yaml:"name"`

	// Type is a source type such as file, s3 or github.
	Type string `yaml:"type"`

	// Enabled allows switching a source off. Default: true.
	Enabled *bool `yaml:"enabled"`

	// Prefix is prepended to all rule IDs: "campaign" becomes
	// "marketing/campaign".
	Prefix string `yaml:"prefix"`

	// Priority orders sources. The highest wins.
	Priority int `yaml:"priority"`

	// AllowedPaths restricts which paths the rules of this source can match.
	// Empty means all.
	AllowedPaths []string `yaml:"allowed_paths"`

	// Timeout limits each attempt to fetch the source. Default: 30s.
	Timeout time.Duration `yaml:"timeout"`

	// Config holds the settings of the source type.
	Config map[string]interface{} `yaml:"config"`
}

// TargetConfig configures a redirector that receives the rules.
type TargetConfig struct {
	Name string `yaml:"name"`

	// URL of the management API, e.g. "https://redirector:8081"
	URL string `yaml:"url"`

	// APIKey needs write permission on the redirector.
	APIKey string `yaml:"api_key"`

	Timeout time.Duration `yaml:"timeout"`
}

// OutputConfig configures writing the rules to a file.
type OutputConfig struct {
	File *FileOutput `yaml:"file"`
}

// FileOutput is a file that is replaced atomically on every change.
type FileOutput struct {
	Path string `yaml:"path"`

	// Mode is the file mode. Default: 0640.
	Mode os.FileMode `yaml:"mode"`
}

// MergeConfig configures how sources are merged.
type MergeConfig struct {
	// ConflictResolution is "error" (default), "priority" or "first".
	ConflictResolution string `yaml:"conflict_resolution"`

	// ValidateBeforePush is kept for existing files. Validation always runs.
	ValidateBeforePush *bool `yaml:"validate_before_push"`

	// RequirePrefix makes a source without a prefix an error.
	RequirePrefix bool `yaml:"require_prefix"`
}

// RetryConfig configures retries of failed pushes.
type RetryConfig struct {
	Attempts int           `yaml:"attempts"`
	Delay    time.Duration `yaml:"delay"` // doubles with each attempt
}

// WebhookConfig configures the listener for GitHub and GitLab webhooks.
type WebhookConfig struct {
	Enabled bool   `yaml:"enabled"`
	Port    int    `yaml:"port"`
	Secret  string `yaml:"secret"`
}

// MonitoringConfig configures the listener for /status and /metrics.
type MonitoringConfig struct {
	// Address defaults to 127.0.0.1:8083. "off" disables the listener.
	Address string `yaml:"address"`

	// Token must be sent as a bearer token if set. It is required when
	// Address is not a loopback address.
	Token string `yaml:"token"`
}

// DefaultConfig returns the defaults.
func DefaultConfig() *Config {
	return &Config{
		Mode:         ModeMerge,
		SyncInterval: 60 * time.Second,
		Merge:        MergeConfig{ConflictResolution: ConflictError},
		Retry:        RetryConfig{Attempts: 3, Delay: time.Second},
		Webhook:      WebhookConfig{Port: 8082},
		Monitoring:   MonitoringConfig{Address: "127.0.0.1:8083"},
		LogLevel:     "info",
	}
}

// LoadConfig reads syncer.yaml. ${VAR} is expanded in it.
func LoadConfig(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	cfg := DefaultConfig()
	if err := config.DecodeLocal(data, cfg); err != nil {
		return nil, fmt.Errorf("parsing %s: %w", path, err)
	}
	if err := cfg.prepare(); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return cfg, nil
}

// prepare fills in names and defaults, drops disabled sources and validates.
func (c *Config) prepare() error {
	if c.Mode == "" {
		c.Mode = ModeMerge
	}
	if c.Mode != ModeMerge && c.Mode != ModeFailover {
		return fmt.Errorf("mode must be %q or %q, got %q", ModeMerge, ModeFailover, c.Mode)
	}
	if c.SyncInterval <= 0 {
		return errors.New("sync_interval must be positive")
	}
	if c.Retry.Attempts < 0 || c.Retry.Attempts > 20 || c.Retry.Delay < 0 {
		return errors.New("retry.attempts must be between 0 and 20, and retry.delay not negative")
	}
	if err := c.prepareSources(); err != nil {
		return err
	}

	switch c.Merge.ConflictResolution {
	case "":
		c.Merge.ConflictResolution = ConflictError
	case ConflictError, ConflictPriority, ConflictFirst:
	default:
		return fmt.Errorf("merge.conflict_resolution must be error, priority or first, got %q", c.Merge.ConflictResolution)
	}
	if v := c.Merge.ValidateBeforePush; v != nil && !*v {
		return errors.New("merge.validate_before_push cannot be false: rules are always validated")
	}

	for i := range c.Targets {
		if err := c.Targets[i].prepare(i); err != nil {
			return err
		}
	}
	if f := c.Output.File; f != nil {
		if f.Path == "" {
			return errors.New("output.file requires a path")
		}
		if f.Mode == 0 {
			f.Mode = 0o640
		}
	}
	if err := c.Webhook.validate(); err != nil {
		return err
	}
	return c.Monitoring.validate()
}

func (c *Config) prepareSources() error {
	var enabled []SourceConfig
	names := map[string]bool{}
	for i, src := range c.Sources {
		if src.Enabled != nil && !*src.Enabled {
			continue
		}
		if src.Name == "" {
			src.Name = fmt.Sprintf("%s-%d", src.Type, i)
		}
		if names[src.Name] {
			return fmt.Errorf("two sources are named %q", src.Name)
		}
		names[src.Name] = true
		if c.Merge.RequirePrefix && src.Prefix == "" {
			return fmt.Errorf("source %q requires a prefix (merge.require_prefix is true)", src.Name)
		}
		if src.Timeout == 0 {
			src.Timeout = 30 * time.Second
		}
		if src.Timeout < 0 {
			return fmt.Errorf("source %q: timeout must be positive", src.Name)
		}
		for _, p := range src.AllowedPaths {
			if !strings.HasPrefix(p, "/") {
				return fmt.Errorf("source %q: allowed path %q must start with /", src.Name, p)
			}
		}
		enabled = append(enabled, src)
	}
	if len(enabled) == 0 {
		return errors.New("no sources configured")
	}
	c.Sources = enabled
	return nil
}

func (t *TargetConfig) prepare(i int) error {
	if t.Name == "" {
		t.Name = fmt.Sprintf("target-%d", i)
	}
	u, err := url.Parse(t.URL)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return fmt.Errorf("target %q: url must be an http or https URL", t.Name)
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("target %q: url cannot contain credentials, a query or a fragment; use api_key", t.Name)
	}
	t.URL = strings.TrimSuffix(t.URL, "/")
	if t.Timeout == 0 {
		t.Timeout = 10 * time.Second
	}
	if t.Timeout < 0 {
		return fmt.Errorf("target %q: timeout must be positive", t.Name)
	}
	return nil
}

func (w WebhookConfig) validate() error {
	if !w.Enabled {
		return nil
	}
	if w.Secret == "" {
		return errors.New("webhook.secret is required when the webhook is enabled")
	}
	if len(w.Secret) < 16 {
		return errors.New("webhook.secret must have at least 16 characters")
	}
	if w.Port < 1 || w.Port > 65535 {
		return errors.New("webhook.port must be between 1 and 65535")
	}
	return nil
}

func (m MonitoringConfig) enabled() bool { return m.Address != "off" }

func (m MonitoringConfig) validate() error {
	if !m.enabled() {
		return nil
	}
	host, _, err := net.SplitHostPort(m.Address)
	if err != nil {
		return fmt.Errorf("monitoring.address: %w", err)
	}
	ip, err := netip.ParseAddr(host)
	loopback := host == "localhost" || (err == nil && ip.Unmap().IsLoopback())
	if !loopback && m.Token == "" {
		return errors.New("monitoring.token is required when monitoring.address is not a loopback address")
	}
	return nil
}
