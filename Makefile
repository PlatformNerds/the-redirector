.PHONY: all build build-all build-linux dist test test-short test-coverage \
	integration-up integration-down integration-test bench bench-router \
	load-test-quick load-test-full load-test-wrk lint fmt vet deps tidy \
	docker-build docker-run run run-dev clean help

# Variables
BINARY_NAME=redirector
VERSION=$(shell git describe --tags --always --dirty 2>/dev/null || echo "dev")
BUILD_TIME=$(shell date -u '+%Y-%m-%dT%H:%M:%SZ')
LDFLAGS=-ldflags "-X main.version=$(VERSION) -X main.buildTime=$(BUILD_TIME)"

# Go parameters
GOCMD=go
GOBUILD=$(GOCMD) build
GOTEST=$(GOCMD) test
GOGET=$(GOCMD) get
GOMOD=$(GOCMD) mod

all: lint test build

## Build

build: ## Build the redirector binary
	$(GOBUILD) $(LDFLAGS) -o bin/$(BINARY_NAME) ./cmd/redirector

build-all: ## Build all binaries (redirector, redirector-sync, redirector-tui)
	$(GOBUILD) $(LDFLAGS) -o bin/redirector ./cmd/redirector
	$(GOBUILD) $(LDFLAGS) -o bin/redirector-sync ./cmd/redirector-sync
	$(GOBUILD) $(LDFLAGS) -o bin/redirector-tui ./cmd/redirector-tui

build-linux: ## Build all binaries for Linux (amd64 and arm64)
	for arch in amd64 arm64; do for cmd in redirector redirector-sync redirector-tui; do \
		CGO_ENABLED=0 GOOS=linux GOARCH=$$arch $(GOBUILD) $(LDFLAGS) -o bin/$$cmd-linux-$$arch ./cmd/$$cmd || exit 1; \
	done; done

dist: ## Build the release archives and their checksums in dist/
	./scripts/build-dist.sh $(VERSION)

## Testing

test: ## Run unit tests
	$(GOTEST) -v -race -cover ./...

test-short: ## Run short tests only
	$(GOTEST) -v -short ./...

test-coverage: ## Run tests with coverage report
	$(GOTEST) -v -race -coverprofile=coverage.out ./...
	$(GOCMD) tool cover -html=coverage.out -o coverage.html
	@echo "Coverage report: coverage.html"

## Integration Testing

# The ports can be changed, see test/integration/docker-compose.yml
COMPOSE=docker compose -f test/integration/docker-compose.yml

integration-up: ## Start the emulators for the integration tests
	$(COMPOSE) up -d --wait

integration-down: ## Stop the emulators
	$(COMPOSE) down -v

integration-test: integration-up ## Run the integration tests against emulators
	$(GOTEST) -tags=integration -count=1 -v ./test/integration/...; \
		status=$$?; $(MAKE) integration-down; exit $$status

## Benchmarking

bench: ## Run benchmarks
	$(GOTEST) -bench=. -benchmem ./...

bench-router: ## Run router benchmarks
	$(GOTEST) -bench=. -benchmem ./internal/router/

## Load Testing

load-test-quick: ## Run quick load test (30 seconds)
	@if command -v k6 > /dev/null; then \
		k6 run --vus 50 --duration 30s test/load/sustained-load.js; \
	else \
		echo "k6 not installed. Install with: brew install k6"; \
	fi

load-test-full: ## Run full load test suite
	@if command -v k6 > /dev/null; then \
		k6 run test/load/sustained-load.js; \
	else \
		echo "k6 not installed. Install with: brew install k6"; \
	fi

load-test-wrk: ## Run wrk throughput test
	@if command -v wrk > /dev/null; then \
		wrk -t12 -c400 -d30s http://localhost:8080/test; \
	else \
		echo "wrk not installed. Install with: brew install wrk"; \
	fi

## Quality

lint: ## Run linter
	@if command -v golangci-lint > /dev/null; then \
		golangci-lint run ./...; \
	else \
		echo "golangci-lint not installed. Install with: brew install golangci-lint"; \
	fi

fmt: ## Format code
	$(GOCMD) fmt ./...

vet: ## Run go vet
	$(GOCMD) vet ./...

## Dependencies

deps: ## Download dependencies
	$(GOMOD) download

tidy: ## Tidy dependencies
	$(GOMOD) tidy

## Docker

docker-build: ## Build Docker image
	docker build --build-arg VERSION=$(VERSION) -t the-redirector:$(VERSION) .

docker-run: ## Run Docker container (the management API is not published)
	docker run -p 8080:8080 -v "$(CURDIR)/config.yaml:/etc/redirector/config.yaml:ro" the-redirector:$(VERSION)

## Development

run: build ## Build and run locally
	./bin/$(BINARY_NAME) --config config.yaml

run-dev: ## Run with go run (faster iteration)
	$(GOCMD) run ./cmd/redirector --config config.yaml --log-level debug

## Cleanup

clean: ## Clean build artifacts
	rm -rf bin/ dist/
	rm -f coverage.out coverage.html

## Help

help: ## Show this help
	@grep -E '^[a-zA-Z_-]+:.*?## .*$$' $(MAKEFILE_LIST) | sort | awk 'BEGIN {FS = ":.*?## "}; {printf "\033[36m%-20s\033[0m %s\n", $$1, $$2}'
