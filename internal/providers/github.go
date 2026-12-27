// Package providers implements configuration sources.
// This file implements GitHub repository integration using GitHub App authentication.
package providers

import (
	"context"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/rs/zerolog/log"

	"github.com/PlatformNerds/the-redirector/internal/config"
)

func init() {
	Registry.Register("github", NewGitHubSource)
}

// GitHubSource reads configuration from a GitHub repository, following
// releases, tags or a branch, or pinned to one commit.
type GitHubSource struct {
	owner       string
	repo        string
	path        string // config file in the repository
	strategy    DeploymentStrategy
	environment string // maps to a branch or a release channel
	tagPattern  string // glob for tag names, e.g. "v*"
	ref         string // fixed commit, branch, tag or release tag

	auth    GitHubAuth
	baseURL string
	options SourceOptions
	client  *http.Client
	cache   configCache
}

// GitHubAuth configures authentication to GitHub.
type GitHubAuth interface {
	// GetToken returns a valid access token.
	// For GitHub Apps, this handles JWT generation and installation token exchange.
	GetToken(ctx context.Context) (string, error)
}

// GitHubPATAuth authenticates using a Personal Access Token.
type GitHubPATAuth struct {
	Token string
}

// GetToken returns the PAT token.
func (a *GitHubPATAuth) GetToken(ctx context.Context) (string, error) {
	if a.Token == "" {
		return "", fmt.Errorf("PAT token is empty")
	}
	return a.Token, nil
}

// GitHubAppAuth authenticates using a GitHub App.
// This is the recommended authentication method for production.
//
// Benefits over Personal Access Tokens:
//   - Fine-grained permissions (only what's needed)
//   - Automatic token rotation
//   - Audit trail of actions
//   - Organization-level control
//   - No dependency on individual user accounts
type GitHubAppAuth struct {
	// AppID is the GitHub App's ID
	AppID int64

	// InstallationID is the installation ID for the target org/repo
	InstallationID int64

	// PrivateKey is the App's private key (PEM format)
	PrivateKey *rsa.PrivateKey

	// BaseURL is the API that issued the App (default: api.github.com)
	BaseURL string

	// Cached installation token
	token          string
	tokenExpiresAt time.Time
	mu             sync.Mutex
}

// GetToken returns a valid installation access token.
// Handles JWT creation and token refresh automatically.
func (a *GitHubAppAuth) GetToken(ctx context.Context) (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()

	// Return cached token if still valid (with 5 min buffer)
	if a.token != "" && time.Now().Add(5*time.Minute).Before(a.tokenExpiresAt) {
		return a.token, nil
	}

	if a.PrivateKey == nil {
		return "", fmt.Errorf("GitHub App private key is not configured")
	}

	// 1. Create JWT signed with App private key
	now := time.Now()
	claims := jwt.RegisteredClaims{
		Issuer:    fmt.Sprintf("%d", a.AppID),
		IssuedAt:  jwt.NewNumericDate(now.Add(-60 * time.Second)),
		ExpiresAt: jwt.NewNumericDate(now.Add(10 * time.Minute)),
	}

	jwtToken := jwt.NewWithClaims(jwt.SigningMethodRS256, claims)
	signedJWT, err := jwtToken.SignedString(a.PrivateKey)
	if err != nil {
		return "", fmt.Errorf("signing JWT: %w", err)
	}

	// 2. Exchange JWT for installation access token
	token, expiresAt, err := a.exchangeForInstallationToken(ctx, signedJWT)
	if err != nil {
		return "", err
	}

	a.token = token
	a.tokenExpiresAt = expiresAt

	return a.token, nil
}

// apiBaseURL is the GitHub API base URL. Overridable for testing.
var githubAPIBaseURL = "https://api.github.com"

// exchangeForInstallationToken exchanges a JWT for an installation access token.
func (a *GitHubAppAuth) exchangeForInstallationToken(ctx context.Context, signedJWT string) (string, time.Time, error) {
	base := a.BaseURL
	if base == "" {
		base = githubAPIBaseURL
	}
	url := fmt.Sprintf("%s/app/installations/%d/access_tokens", base, a.InstallationID)

	req, err := http.NewRequestWithContext(ctx, "POST", url, nil)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("creating token request: %w", clean(err))
	}

	req.Header.Set("Authorization", "Bearer "+signedJWT)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")

	resp, err := do(newHTTPClient(30*time.Second), req)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("exchanging JWT for token: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusCreated {
		return "", time.Time{}, fmt.Errorf("GitHub token exchange: %w", statusError(req, resp.StatusCode))
	}

	var tokenResp struct {
		Token     string    `json:"token"`
		ExpiresAt time.Time `json:"expires_at"`
	}

	if err := json.NewDecoder(io.LimitReader(resp.Body, maxConfigBytes)).Decode(&tokenResp); err != nil {
		return "", time.Time{}, fmt.Errorf("decoding token response: %w", err)
	}

	return tokenResp.Token, tokenResp.ExpiresAt, nil
}

// GitHubSourceConfig configures the GitHub source.
type GitHubSourceConfig struct {
	// Repository in "owner/repo" format. Owner and Repo are an alternative.
	Repository string `yaml:"repository"`
	Owner      string `yaml:"owner"`
	Repo       string `yaml:"repo"`

	// Path to the config file in the repository (default: config.yaml)
	Path string `yaml:"path"`

	// Strategy selects the revision (default: release, or branch if Ref is set)
	Strategy DeploymentStrategy `yaml:"strategy"`

	// Ref names the revision: a full SHA for the commit strategy, otherwise
	// the branch, tag or release tag to use.
	Ref string `yaml:"ref"`

	// Environment picks the branch or release channel when Ref is not set.
	Environment string `yaml:"environment"`

	// TagPattern is a glob for the tag strategy, e.g. "v*"
	TagPattern string `yaml:"tag_pattern"`

	// Token is a personal access token. App is the alternative.
	Token string           `yaml:"token"`
	App   *GitHubAppConfig `yaml:"app"`

	// BaseURL of the API, for GitHub Enterprise Server
	BaseURL string `yaml:"base_url"`

	PollInterval time.Duration `yaml:"poll_interval"`
}

// GitHubAppConfig configures GitHub App authentication.
type GitHubAppConfig struct {
	// AppID is the GitHub App ID
	AppID int64 `yaml:"app_id" json:"app_id"`

	// InstallationID for the target repository
	InstallationID int64 `yaml:"installation_id" json:"installation_id"`

	// PrivateKeyPath is path to the App's private key file
	PrivateKeyPath string `yaml:"private_key_path" json:"private_key_path"`

	// PrivateKey is the PEM-encoded private key (alternative to path)
	// Use environment variable: ${GITHUB_APP_PRIVATE_KEY}
	PrivateKey string `yaml:"private_key" json:"private_key"`
}

// NewGitHubSource creates a new GitHub configuration source.
func NewGitHubSource(cfg map[string]interface{}) (Source, error) {
	c := GitHubSourceConfig{
		Path:         "config.yaml",
		Environment:  "production",
		BaseURL:      githubAPIBaseURL,
		PollInterval: DefaultSourceOptions().PollInterval,
	}
	if err := decodeConfig("github", cfg, &c); err != nil {
		return nil, err
	}
	if c.Repository == "" && c.Owner != "" && c.Repo != "" {
		c.Repository = c.Owner + "/" + c.Repo
	}
	if err := required("github", "repository", c.Repository); err != nil {
		return nil, err
	}
	owner, repo, _ := strings.Cut(c.Repository, "/")
	if owner == "" || repo == "" || strings.Contains(repo, "/") {
		return nil, fmt.Errorf("invalid repository format, expected 'owner/repo'")
	}
	if c.Strategy == "" {
		c.Strategy = defaultStrategy(c.Ref)
	}
	if err := checkRevision(c.Strategy, c.Ref); err != nil {
		return nil, fmt.Errorf("github source: %w", err)
	}
	if c.PollInterval <= 0 {
		return nil, fmt.Errorf("github source: poll_interval must be positive")
	}

	options := DefaultSourceOptions()
	options.PollInterval = c.PollInterval
	source := &GitHubSource{
		owner:       owner,
		repo:        repo,
		path:        c.Path,
		strategy:    c.Strategy,
		environment: c.Environment,
		tagPattern:  c.TagPattern,
		ref:         c.Ref,
		baseURL:     strings.TrimSuffix(c.BaseURL, "/"),
		options:     options,
		client:      newHTTPClient(30 * time.Second),
	}
	switch {
	case c.App != nil:
		auth, err := newGitHubAppAuth(c.App)
		if err != nil {
			return nil, fmt.Errorf("configuring GitHub App auth: %w", err)
		}
		auth.BaseURL = source.baseURL
		source.auth = auth
	case c.Token != "":
		source.auth = &GitHubPATAuth{Token: c.Token}
	}
	return source, nil
}

// defaultStrategy follows releases, unless the config names a ref.
func defaultStrategy(ref string) DeploymentStrategy {
	switch {
	case ref == "":
		return StrategyRelease
	case fullSHA.MatchString(ref):
		return StrategyCommit
	default:
		return StrategyBranch
	}
}

func newGitHubAppAuth(c *GitHubAppConfig) (*GitHubAppAuth, error) {
	if c.AppID == 0 {
		return nil, fmt.Errorf("app_id is required")
	}
	if c.InstallationID == 0 {
		return nil, fmt.Errorf("installation_id is required")
	}
	pemData := []byte(c.PrivateKey)
	if c.PrivateKeyPath != "" {
		var err error
		if pemData, err = os.ReadFile(c.PrivateKeyPath); err != nil {
			return nil, fmt.Errorf("reading private key file: %w", err)
		}
	}
	if len(pemData) == 0 {
		return nil, fmt.Errorf("private_key or private_key_path is required")
	}
	key, err := parseRSAPrivateKey(pemData)
	if err != nil {
		return nil, fmt.Errorf("parsing private key: %w", err)
	}
	return &GitHubAppAuth{AppID: c.AppID, InstallationID: c.InstallationID, PrivateKey: key}, nil
}

// parseRSAPrivateKey parses a PEM-encoded RSA private key.
// Supports both PKCS1 and PKCS8 formats.
func parseRSAPrivateKey(pemBytes []byte) (*rsa.PrivateKey, error) {
	block, _ := pem.Decode(pemBytes)
	if block == nil {
		return nil, fmt.Errorf("no PEM block found in private key data")
	}

	// Try PKCS1 first (RSA PRIVATE KEY)
	if key, err := x509.ParsePKCS1PrivateKey(block.Bytes); err == nil {
		return key, nil
	}

	// Try PKCS8 (PRIVATE KEY)
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("failed to parse private key (tried PKCS1 and PKCS8): %w", err)
	}

	rsaKey, ok := parsed.(*rsa.PrivateKey)
	if !ok {
		return nil, fmt.Errorf("private key is not RSA")
	}

	return rsaKey, nil
}

// Name returns the source type identifier.
func (g *GitHubSource) Name() string {
	return "github"
}

// Fetch retrieves the configuration from GitHub.
func (g *GitHubSource) Fetch(ctx context.Context) (*config.Config, error) {
	ref, err := g.resolveRef(ctx)
	if err != nil {
		return nil, fmt.Errorf("resolving %s: %w", g.strategy, err)
	}
	// Without a ref, GitHub would serve the default branch.
	if ref == "" {
		return nil, fmt.Errorf("resolving %s: GitHub returned no revision", g.strategy)
	}

	file := (&url.URL{Path: strings.TrimPrefix(g.path, "/")}).EscapedPath()
	req, err := g.newRequest(ctx, "/contents/"+file+"?ref="+url.QueryEscape(ref))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github.raw")
	cfg, err := g.cache.fetch(g.client, req)
	if err != nil {
		return nil, fmt.Errorf("fetching %s at %s: %w", g.path, ref, err)
	}
	log.Debug().Str("repository", g.owner+"/"+g.repo).Str("ref", ref).Int("rules", len(cfg.Rules)).Msg("GitHub: fetch complete")
	return cfg, nil
}

// resolveRef returns the revision to deploy.
func (g *GitHubSource) resolveRef(ctx context.Context) (string, error) {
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

// latestRelease returns the tag of the newest release for the environment:
// stable releases for production, prereleases for staging, otherwise any.
func (g *GitHubSource) latestRelease(ctx context.Context) (string, error) {
	var releases []struct {
		TagName    string `json:"tag_name"`
		Prerelease bool   `json:"prerelease"`
		Draft      bool   `json:"draft"`
	}
	if err := g.get(ctx, "/releases?per_page=100", &releases); err != nil {
		return "", err
	}
	for _, r := range releases {
		if r.Draft || (g.environment == "production" && r.Prerelease) || (g.environment == "staging" && !r.Prerelease) {
			continue
		}
		return r.TagName, nil
	}
	return "", fmt.Errorf("no suitable release found for environment %s", g.environment)
}

// latestTag returns the first matching tag in the order GitHub lists them,
// which is by name, not by date.
func (g *GitHubSource) latestTag(ctx context.Context) (string, error) {
	var tags []struct {
		Name string `json:"name"`
	}
	if err := g.get(ctx, "/tags?per_page=100", &tags); err != nil {
		return "", err
	}
	for _, tag := range tags {
		if matchesTag(g.tagPattern, tag.Name) {
			return tag.Name, nil
		}
	}
	return "", fmt.Errorf("no tags matching pattern %q found", g.tagPattern)
}

func matchesTag(pattern, tag string) bool {
	if pattern == "" {
		return true
	}
	ok, err := path.Match(pattern, tag)
	return ok && err == nil
}

// branchHead returns the commit a branch points to, so that the file is read
// from a fixed revision.
func (g *GitHubSource) branchHead(ctx context.Context) (string, error) {
	branch := g.ref
	if branch == "" {
		branch = branchFor(g.environment)
	}
	var info struct {
		Commit struct {
			SHA string `json:"sha"`
		} `json:"commit"`
	}
	if err := g.get(ctx, "/branches/"+url.PathEscape(branch), &info); err != nil {
		return "", err
	}
	return info.Commit.SHA, nil
}

// newRequest prepares a request for a path below the repository.
func (g *GitHubSource) newRequest(ctx context.Context, path string) (*http.Request, error) {
	u := fmt.Sprintf("%s/repos/%s/%s%s", g.baseURL, url.PathEscape(g.owner), url.PathEscape(g.repo), path)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, clean(err)
	}
	return req, g.addAuthHeader(ctx, req)
}

func (g *GitHubSource) get(ctx context.Context, path string, out any) error {
	req, err := g.newRequest(ctx, path)
	if err != nil {
		return err
	}
	return getJSON(g.client, req, out)
}

// addAuthHeader adds authentication to the request.
func (g *GitHubSource) addAuthHeader(ctx context.Context, req *http.Request) error {
	// Only set Accept if the caller hasn't already set it (e.g., getFileContent
	// sets application/vnd.github.raw to get raw file content).
	if req.Header.Get("Accept") == "" {
		req.Header.Set("Accept", "application/vnd.github+json")
	}
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")

	if g.auth != nil {
		token, err := g.auth.GetToken(ctx)
		if err != nil {
			return fmt.Errorf("getting auth token: %w", err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
	}

	return nil
}

// Watch polls the repository for changes.
func (g *GitHubSource) Watch(ctx context.Context) (<-chan *config.Config, error) {
	return pollForChanges(ctx, "github", g.options.PollInterval, g.Fetch), nil
}

// SupportsWatch returns true.
func (g *GitHubSource) SupportsWatch() bool {
	return true
}

// Validate checks GitHub API access.
func (g *GitHubSource) Validate(ctx context.Context) error {
	return g.get(ctx, "", nil)
}

// Close releases resources.
func (g *GitHubSource) Close() error {
	return nil
}
