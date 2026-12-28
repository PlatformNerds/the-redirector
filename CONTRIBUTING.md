# Contributing to The Redirector

Thank you for your interest in contributing! This guide will help you get started.

## Development Setup

### Prerequisites

- Go 1.27 or later
- Docker (optional, for container builds)
- k6 (optional, for load testing)
- golangci-lint (optional, for linting)

### Getting Started

```bash
# Clone the repository
git clone https://github.com/PlatformNerds/the-redirector.git
cd the-redirector

# Install dependencies
go mod download

# Build
make build

# Run tests
make test

# Run linter
make lint
```

## Code Style

- Follow standard Go conventions
- Use `gofmt` for formatting
- Keep functions small and focused (single responsibility)
- Write tests for all new functionality
- Use meaningful variable and function names

## Adding a New Configuration Source

One of the most valuable contributions is adding support for new configuration sources. Here's how to do it:

### 1. Create a New Source File

Create a new file in `internal/providers/`:

```go
// internal/providers/mycloud.go
package providers

import (
	"context"
	"fmt"
	"time"

	"github.com/PlatformNerds/the-redirector/internal/config"
)

func init() {
	// Register your source at package initialization
	Registry.Register("mycloud", NewMyCloudSource)
}

// MyCloudSourceConfig is the source's "config" section in syncer.yaml.
type MyCloudSourceConfig struct {
	Bucket       string        `yaml:"bucket"`
	Key          string        `yaml:"key"`
	PollInterval time.Duration `yaml:"poll_interval"`
}

// MyCloudSource reads configuration from MyCloud storage.
type MyCloudSource struct {
	cfg    MyCloudSourceConfig
	client *mycloud.Client
}

// NewMyCloudSource creates a new MyCloud configuration source.
func NewMyCloudSource(cfg map[string]interface{}) (Source, error) {
	c := MyCloudSourceConfig{PollInterval: time.Minute}
	// Reports unknown keys and wrong types.
	if err := decodeConfig("mycloud", cfg, &c); err != nil {
		return nil, err
	}
	if err := required("mycloud", "bucket", c.Bucket); err != nil {
		return nil, err
	}
	client, err := mycloud.NewClient()
	if err != nil {
		return nil, fmt.Errorf("creating mycloud client: %w", err)
	}
	return &MyCloudSource{cfg: c, client: client}, nil
}

// Name returns the source type identifier.
func (s *MyCloudSource) Name() string { return "mycloud" }

// Fetch retrieves the configuration from MyCloud.
func (s *MyCloudSource) Fetch(ctx context.Context) (*config.Config, error) {
	body, err := s.client.GetObject(ctx, s.cfg.Bucket, s.cfg.Key)
	if err != nil {
		return nil, fmt.Errorf("fetching from mycloud: %w", err)
	}
	defer body.Close()
	data, err := readLimited(body)
	if err != nil {
		return nil, err
	}
	// For remote content. It does not expand environment variables; never use
	// config.Load here.
	return config.ParseBytes(data)
}

// Watch returns a channel that receives changed configurations.
func (s *MyCloudSource) Watch(ctx context.Context) (<-chan *config.Config, error) {
	return pollForChanges(ctx, s.Name(), s.cfg.PollInterval, s.Fetch), nil
}

// SupportsWatch returns whether Watch works.
func (s *MyCloudSource) SupportsWatch() bool { return true }

// Validate checks that the source can be reached.
func (s *MyCloudSource) Validate(ctx context.Context) error {
	return s.client.HeadObject(ctx, s.cfg.Bucket, s.cfg.Key)
}

// Close releases resources. It may be called more than once.
func (s *MyCloudSource) Close() error { return s.client.Close() }
```

### 2. Write Tests

Create a test file `internal/providers/mycloud_test.go`:

```go
package providers

import (
	"context"
	"testing"
)

func TestMyCloudSource_Name(t *testing.T) {
	src := &MyCloudSource{}
	if src.Name() != "mycloud" {
		t.Errorf("expected name 'mycloud', got %s", src.Name())
	}
}

func TestNewMyCloudSource_MissingBucket(t *testing.T) {
	_, err := NewMyCloudSource(map[string]interface{}{
		"key": "config.yaml",
	})
	if err == nil {
		t.Error("expected error for missing bucket")
	}
}

func TestMyCloudSource_Fetch(t *testing.T) {
	// Use a mock client or integration test
	// ...
}
```

### 3. Add Documentation

Describe the settings in `docs/CONFIGURATION.md`, and add an example to
`docs/SYNCER.md`. A test loads all YAML examples in the documentation.

### 4. Submit a Pull Request

1. Create a feature branch: `git checkout -b feature/mycloud-source`
2. Make your changes
3. Run tests: `make test`
4. Run linter: `make lint`
5. Commit with a clear message
6. Push and create a PR

## Source Interface Reference

```go
type Source interface {
	// Name returns a unique identifier for this source type.
	Name() string

	// Fetch retrieves the current configuration.
	Fetch(ctx context.Context) (*config.Config, error)

	// Watch returns a channel for config updates (nil if not supported).
	Watch(ctx context.Context) (<-chan *config.Config, error)

	// SupportsWatch indicates if real-time updates are available.
	SupportsWatch() bool

	// Validate checks if the source is properly configured.
	Validate(ctx context.Context) error

	// Close releases any resources.
	Close() error
}
```

## Currently Supported Sources

| Source | Status | Maintainer |
|--------|--------|------------|
| `file` | Stable | Core Team |
| `http` | Stable | Core Team |
| `s3` | Stable | Core Team |
| `parameterstore` | Stable | Core Team |
| `secretsmanager` | Stable | Core Team |
| `azureblob` | Stable | Core Team |
| `gcs` | Stable | Core Team |
| `github` | Stable | Core Team |
| `gitlab` | Stable | Core Team |
| `consul` | Stable | Core Team |
| `etcd` | Stable | Core Team |

## Pull Request Guidelines

1. **One feature per PR** - Keep PRs focused
2. **Tests required** - All new code must have tests
3. **Documentation** - Update relevant docs
4. **Clean history** - Squash commits if needed
5. **Descriptive title** - Summarize the change
6. **Link issues** - Reference related issues

## Testing

```bash
# Run all tests
make test

# Run tests with coverage
make test-coverage

# Run specific package tests
go test -v ./internal/providers/

# Run benchmarks
make bench

# Run integration tests against emulators (needs Docker)
make integration-test
```

If a port is in use, set another one, for example `CONSUL_PORT=18500`. The names are
in `test/integration/docker-compose.yml`. The tests of the Helm chart are skipped if
`helm` is not installed.

## Releasing

Merging to `main` does not release anything. Pushing a version tag does.

1. Set the version, without `v`, in `VERSION` and in both `version` and `appVersion`
   of `charts/the-redirector/Chart.yaml`, and add a section to `CHANGELOG.md`
   with the release date (`## [1.2.3] - 2026-01-31`). Check with `./scripts/release-version.sh v1.2.3`.
2. Merge this to `main` and wait for CI and the integration tests.
3. Tag the merged commit: `git tag -a v1.2.3 -m v1.2.3 && git push origin v1.2.3`

The release workflow checks the versions and that the tag is on `main`, runs the
tests, and then publishes the image, the chart and finally the GitHub release. If it
fails, start it again by hand with the same tag. Pre-releases such as `v1.2.3-rc.1`
do not change `latest` or the other general image tags.

**After the first release**, both packages are private, because GitHub creates them that
way, and `docker run` and `helm install` from the README fail for everybody else. Open
<https://github.com/orgs/PlatformNerds/packages>, and for `the-redirector` and
`charts/the-redirector` choose *Package settings*, *Change visibility*, *Public*. The
organization has to allow public packages. Then test without credentials:

```bash
export DOCKER_CONFIG="$(mktemp -d)" HELM_REGISTRY_CONFIG="$(mktemp)"
docker pull ghcr.io/platformnerds/the-redirector:1.2.3
helm show chart oci://ghcr.io/platformnerds/charts/the-redirector --version 1.2.3
```

## Questions?

- Open an issue for bugs or feature requests
- Use discussions for questions
- Tag maintainers if you need help

Thank you for contributing!
