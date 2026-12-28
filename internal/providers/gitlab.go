// Package providers implements configuration sources.
// This file implements GitLab repository integration.
package providers

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/PlatformNerds/the-redirector/internal/config"
)

func init() {
	Registry.Register("gitlab", NewGitLabSource)
}

// GitLabSource reads configuration from a GitLab project, following releases,
// tags or a branch, or pinned to one commit.
type GitLabSource struct {
	projectPath string // namespace/project
	filePath    string // config file in the repository
	strategy    DeploymentStrategy
	environment string // maps to a branch or a release channel
	tagPattern  string // glob for tag names, e.g. "v*"
	ref         string // fixed commit, branch, tag or release tag

	auth    GitLabAuth
	baseURL string
	options SourceOptions
	client  *http.Client
	cache   configCache
}

// GitLabAuth configures authentication to GitLab.
type GitLabAuth interface {
	// AddAuth adds authentication to an HTTP request.
	AddAuth(req *http.Request) error
}

// GitLabTokenAuth authenticates using a Personal Access Token or Project Token.
// This is the simplest authentication method.
//
// Token types:
//   - Personal Access Token: Full user access, good for development
//   - Project Access Token: Scoped to specific project, recommended for CI/CD
//   - Group Access Token: Scoped to group of projects
type GitLabTokenAuth struct {
	// Token is the access token
	Token string

	// TokenType specifies the header format
	// "private-token" (default) or "oauth" for OAuth2 tokens
	TokenType string
}

// AddAuth adds the token to the request.
func (a *GitLabTokenAuth) AddAuth(req *http.Request) error {
	if a.Token == "" {
		return nil
	}

	if a.TokenType == "oauth" {
		req.Header.Set("Authorization", "Bearer "+a.Token)
	} else {
		// Default: Private-Token header for PAT/Project tokens
		req.Header.Set("PRIVATE-TOKEN", a.Token)
	}

	return nil
}

// GitLabOAuthAuth authenticates using OAuth2.
// Supports automatic token refresh.
type GitLabOAuthAuth struct {
	// AccessToken is the current OAuth2 access token
	AccessToken string

	// RefreshToken for obtaining new access tokens
	RefreshToken string

	// ClientID and ClientSecret for the OAuth application
	ClientID     string
	ClientSecret string

	// TokenURL is the token endpoint (e.g., https://gitlab.com/oauth/token)
	TokenURL string

	// Token expiry
	expiresAt time.Time
	mu        sync.Mutex
}

// AddAuth adds OAuth2 authentication to the request.
func (a *GitLabOAuthAuth) AddAuth(req *http.Request) error {
	a.mu.Lock()
	defer a.mu.Unlock()

	// Check if token needs refresh
	if time.Now().Add(5*time.Minute).After(a.expiresAt) && a.RefreshToken != "" {
		if err := a.refreshToken(req.Context()); err != nil {
			return fmt.Errorf("refreshing OAuth token: %w", err)
		}
	}

	req.Header.Set("Authorization", "Bearer "+a.AccessToken)
	return nil
}

func (a *GitLabOAuthAuth) refreshToken(ctx context.Context) error {
	data := url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {a.RefreshToken},
		"client_id":     {a.ClientID},
		"client_secret": {a.ClientSecret},
	}

	req, err := http.NewRequestWithContext(ctx, "POST", a.TokenURL, strings.NewReader(data.Encode()))
	if err != nil {
		return fmt.Errorf("creating refresh request: %w", clean(err))
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := do(newHTTPClient(30*time.Second), req)
	if err != nil {
		return fmt.Errorf("refreshing token: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("token refresh: %w", statusError(req, resp.StatusCode))
	}

	var tokenResp struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		ExpiresIn    int64  `json:"expires_in"`
		TokenType    string `json:"token_type"`
	}

	if err := json.NewDecoder(io.LimitReader(resp.Body, maxConfigBytes)).Decode(&tokenResp); err != nil {
		return fmt.Errorf("decoding token response: %w", err)
	}

	a.AccessToken = tokenResp.AccessToken
	if tokenResp.RefreshToken != "" {
		a.RefreshToken = tokenResp.RefreshToken
	}
	a.expiresAt = time.Now().Add(time.Duration(tokenResp.ExpiresIn) * time.Second)

	return nil
}

// GitLabSourceConfig configures the GitLab source.
type GitLabSourceConfig struct {
	// Project in "namespace/project" format
	Project string `yaml:"project"`

	// Path to the config file in the repository (default: config.yaml)
	Path string `yaml:"path"`

	// BaseURL for self-hosted GitLab (default: https://gitlab.com)
	BaseURL string `yaml:"base_url"`

	// Strategy selects the revision (default: release, or branch if Ref is set)
	Strategy DeploymentStrategy `yaml:"strategy"`

	// Ref names the revision: a full SHA for the commit strategy, otherwise
	// the branch, tag or release tag to use.
	Ref string `yaml:"ref"`

	// Environment picks the branch or release channel when Ref is not set.
	Environment string `yaml:"environment"`

	// TagPattern is a glob for the tag strategy, e.g. "v*"
	TagPattern string `yaml:"tag_pattern"`

	Token     string `yaml:"token"`
	TokenType string `yaml:"token_type"` // "private-token" or "oauth"

	PollInterval time.Duration `yaml:"poll_interval"`
}

// NewGitLabSource creates a new GitLab configuration source.
func NewGitLabSource(cfg map[string]interface{}) (Source, error) {
	c := GitLabSourceConfig{
		Path:         "config.yaml",
		BaseURL:      "https://gitlab.com",
		Environment:  "production",
		TokenType:    "private-token",
		PollInterval: DefaultSourceOptions().PollInterval,
	}
	if err := decodeConfig("gitlab", cfg, &c); err != nil {
		return nil, err
	}
	if err := required("gitlab", "project", c.Project); err != nil {
		return nil, err
	}
	if c.Strategy == "" {
		c.Strategy = defaultStrategy(c.Ref)
	}
	if err := checkRevision(c.Strategy, c.Ref); err != nil {
		return nil, fmt.Errorf("gitlab source: %w", err)
	}
	if c.TokenType != "private-token" && c.TokenType != "oauth" {
		return nil, fmt.Errorf("gitlab source: unknown token_type %q (use private-token or oauth)", c.TokenType)
	}
	if c.PollInterval <= 0 {
		return nil, fmt.Errorf("gitlab source: poll_interval must be positive")
	}

	options := DefaultSourceOptions()
	options.PollInterval = c.PollInterval
	source := &GitLabSource{
		projectPath: c.Project,
		filePath:    c.Path,
		baseURL:     strings.TrimSuffix(c.BaseURL, "/"),
		strategy:    c.Strategy,
		environment: c.Environment,
		tagPattern:  c.TagPattern,
		ref:         c.Ref,
		options:     options,
		client:      newHTTPClient(30 * time.Second),
	}
	if c.Token != "" {
		source.auth = &GitLabTokenAuth{Token: c.Token, TokenType: c.TokenType}
	}
	return source, nil
}

// Name returns the source type identifier.
func (g *GitLabSource) Name() string {
	return "gitlab"
}

// Fetch retrieves the configuration from GitLab.
func (g *GitLabSource) Fetch(ctx context.Context) (*config.Config, error) {
	ref, err := g.resolveRef(ctx)
	if err != nil {
		return nil, fmt.Errorf("resolving %s: %w", g.strategy, err)
	}
	// Without a ref, GitLab would serve the default branch.
	if ref == "" {
		return nil, fmt.Errorf("resolving %s: GitLab returned no revision", g.strategy)
	}

	req, err := g.newRequest(ctx, "/repository/files/"+url.PathEscape(g.filePath)+"/raw?ref="+url.QueryEscape(ref))
	if err != nil {
		return nil, err
	}
	cfg, err := g.cache.fetch(g.client, req)
	if err != nil {
		return nil, fmt.Errorf("fetching %s at %s: %w", g.filePath, ref, err)
	}
	return cfg, nil
}

// resolveRef returns the revision to deploy.
func (g *GitLabSource) resolveRef(ctx context.Context) (string, error) {
	if g.ref != "" && g.strategy != StrategyBranch {
		return g.ref, checkRevision(g.strategy, g.ref)
	}
	switch g.strategy {
	case StrategyRelease:
		return g.latestRelease(ctx)
	case StrategyTag:
		return g.latestTag(ctx)
	case StrategyBranch:
		return g.branchHead(ctx)
	default:
		return "", checkRevision(g.strategy, g.ref)
	}
}

// apiURL constructs the GitLab API URL for the project.
func (g *GitLabSource) apiURL(path string) string {
	// Project path must be URL-encoded
	encodedProject := url.PathEscape(g.projectPath)
	return fmt.Sprintf("%s/api/v4/projects/%s%s", g.baseURL, encodedProject, path)
}

// latestRelease returns the tag of the newest release for the environment.
// GitLab has no prerelease flag, so tags containing -rc, -beta or -alpha count
// as prereleases.
func (g *GitLabSource) latestRelease(ctx context.Context) (string, error) {
	var releases []struct {
		TagName  string `json:"tag_name"`
		Upcoming bool   `json:"upcoming_release"`
	}
	if err := g.get(ctx, "/releases?per_page=100", &releases); err != nil {
		return "", err
	}
	for _, r := range releases {
		prerelease := strings.Contains(r.TagName, "-rc") ||
			strings.Contains(r.TagName, "-beta") ||
			strings.Contains(r.TagName, "-alpha")
		if r.Upcoming || (g.environment == "production" && prerelease) || (g.environment == "staging" && !prerelease) {
			continue
		}
		return r.TagName, nil
	}
	return "", fmt.Errorf("no suitable release found for environment %s", g.environment)
}

// latestTag returns the most recently updated tag that matches the pattern.
func (g *GitLabSource) latestTag(ctx context.Context) (string, error) {
	var tags []struct {
		Name string `json:"name"`
	}
	if err := g.get(ctx, "/repository/tags?per_page=100", &tags); err != nil {
		return "", err
	}
	for _, tag := range tags {
		if matchesTag(g.tagPattern, tag.Name) {
			return tag.Name, nil
		}
	}
	return "", fmt.Errorf("no tags matching pattern %q found", g.tagPattern)
}

// branchHead returns the commit a branch points to, so that the file is read
// from a fixed revision.
func (g *GitLabSource) branchHead(ctx context.Context) (string, error) {
	branch := g.ref
	if branch == "" {
		branch = branchFor(g.environment)
	}
	var info struct {
		Commit struct {
			ID string `json:"id"`
		} `json:"commit"`
	}
	if err := g.get(ctx, "/repository/branches/"+url.PathEscape(branch), &info); err != nil {
		return "", err
	}
	return info.Commit.ID, nil
}

// newRequest prepares a request for a path below the project.
func (g *GitLabSource) newRequest(ctx context.Context, path string) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, g.apiURL(path), nil)
	if err != nil {
		return nil, clean(err)
	}
	if g.auth != nil {
		return req, g.auth.AddAuth(req)
	}
	return req, nil
}

func (g *GitLabSource) get(ctx context.Context, path string, out any) error {
	req, err := g.newRequest(ctx, path)
	if err != nil {
		return err
	}
	return getJSON(g.client, req, out)
}

// Watch polls the project for changes.
func (g *GitLabSource) Watch(ctx context.Context) (<-chan *config.Config, error) {
	return pollForChanges(ctx, "gitlab", g.options.PollInterval, g.Fetch), nil
}

// SupportsWatch returns true.
func (g *GitLabSource) SupportsWatch() bool {
	return true
}

// Validate checks GitLab API access.
func (g *GitLabSource) Validate(ctx context.Context) error {
	return g.get(ctx, "", nil)
}

// Close releases resources.
func (g *GitLabSource) Close() error {
	return nil
}
