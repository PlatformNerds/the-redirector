# The Redirector
#
# Build: docker build -t the-redirector .
# Run:   docker run -p 8080:8080 -v "$(pwd)/config.yaml:/etc/redirector/config.yaml:ro" the-redirector
#
# The management API listens on 127.0.0.1 inside the container. To publish port
# 8081, set server.management_address and auth in the configuration.

# The builder runs on the build machine and cross-compiles for the target.
FROM --platform=$BUILDPLATFORM golang:1.27.5-alpine3.25@sha256:8a75a689dd0c842764e6df05ff6d8a06fd2c2824f3668352f747bef28e6b39fa AS builder

RUN apk add --no-cache ca-certificates tzdata

WORKDIR /build

# Dependencies change less often than the source
COPY go.mod go.sum ./
RUN go mod download

COPY . .

# Set by BuildKit. They must not have defaults, which would override it.
ARG TARGETOS
ARG TARGETARCH
ARG VERSION=dev

# The TUI is not included, as it requires a terminal
RUN mkdir -p /out/bin /out/log && \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath \
    -ldflags="-s -w -X main.version=${VERSION} -X main.buildTime=$(date -u +%Y-%m-%dT%H:%M:%SZ)" \
    -o /out/bin/ ./cmd/redirector ./cmd/redirector-sync

# No RUN below: it would need emulation for other platforms.
FROM alpine:3.25.1@sha256:deacde40308b959536d03736c06b3d40e090189155a25fe244ec5c606cf9dc2e

LABEL org.opencontainers.image.title="The Redirector" \
      org.opencontainers.image.description="High-performance URL redirect and response service" \
      org.opencontainers.image.source="https://github.com/PlatformNerds/the-redirector" \
      org.opencontainers.image.licenses="MIT"

COPY --from=builder /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/
COPY --from=builder /usr/share/zoneinfo /usr/share/zoneinfo
COPY --from=builder /out/bin/ /usr/local/bin/
COPY --from=builder --chown=1000:1000 /out/log /var/log/redirector

# Sample configuration; mount your own
COPY config.yaml /etc/redirector/config.yaml

USER 1000:1000

# 8080: redirects, 8081: management API
EXPOSE 8080 8081

# Set this if you change server.management_port, or run redirector-sync, which
# has it on http://127.0.0.1:8083/health.
ENV HEALTHCHECK_URL=http://127.0.0.1:8081/health
HEALTHCHECK --interval=30s --timeout=3s --start-period=5s --retries=3 \
    CMD wget -q --spider "$HEALTHCHECK_URL"

ENTRYPOINT ["redirector"]
CMD ["-config", "/etc/redirector/config.yaml"]
