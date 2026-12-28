# Deployment

## Docker

Images for `linux/amd64` and `linux/arm64` contain `redirector` and
`redirector-sync`:

```bash
docker run -p 8080:8080 \
  -v "$(pwd)/config.yaml:/etc/redirector/config.yaml:ro" \
  ghcr.io/platformnerds/the-redirector:1.0.0
```

The container runs as user 1000, which must be able to read the file. To pick up
changes without a restart, mount the directory instead of the file: a mounted
file does not change when an editor replaces the original.

The management API listens on `127.0.0.1` inside the container, where the health
check uses it. To publish it, configure an address and authentication:

```yaml
server:
  port: 8080
  management_port: 8081
  management_address: 0.0.0.0
auth:
  enabled: true
  api_keys:
    - name: admin
      key: ${ADMIN_API_KEY}
      permissions: [admin]
rules: []
```

```bash
docker run -p 8080:8080 -p 127.0.0.1:8081:8081 -e ADMIN_API_KEY \
  -v "$(pwd)/config.yaml:/etc/redirector/config.yaml:ro" \
  ghcr.io/platformnerds/the-redirector:1.0.0
```

The syncer is in the same image:

```bash
docker run --entrypoint redirector-sync \
  -e HEALTHCHECK_URL=http://127.0.0.1:8083/health \
  -v "$(pwd)/syncer.yaml:/etc/redirector/syncer.yaml:ro" \
  ghcr.io/platformnerds/the-redirector:1.0.0 -config /etc/redirector/syncer.yaml
```

The health check of the image requests `HEALTHCHECK_URL`, by default
`http://127.0.0.1:8081/health`. Change it together with `server.management_port`.

## Kubernetes with Helm

```bash
helm install redirector oci://ghcr.io/platformnerds/charts/the-redirector \
  --version 1.0.0 --values values.yaml
```

`config` in the values is the configuration file itself, with the names from
[CONFIGURATION.md](CONFIGURATION.md):

```yaml
# values.yaml
config:
  server:
    trusted_proxies: ["10.0.0.0/8"]   # the ingress controller
  rules:
    - id: docs
      match: {type: prefix, path: /docs/}
      redirect: {to: https://docs.example.com/, preserve_path: true}
```

Pods restart when these values change.

**Management API.** It listens on `127.0.0.1` in each pod, and `kubectl
port-forward` reaches it there. The probes use a separate port that serves
nothing else. To expose the API in the cluster:

```yaml
managementService:
  enabled: true
envFrom:
  - secretRef:
      name: redirector-keys      # has DEPLOY_API_KEY and METRICS_API_KEY
networkPolicy:
  managementFrom:
    - namespaceSelector:
        matchLabels:
          kubernetes.io/metadata.name: monitoring
serviceMonitor:
  enabled: true
  apiKeySecret: {name: prometheus-redirector-key, key: token}
config:
  auth:
    enabled: true
    api_keys:
      - {name: deploy, key: "${DEPLOY_API_KEY}", permissions: [reload, read]}
      - {name: metrics, key: "${METRICS_API_KEY}", permissions: ["stats:read"]}
  rules:
    - /old -> https://example.com/new
```

Installing fails if the service is enabled without authentication, or if a key is
written into `config`, which ends up in a ConfigMap.

**Several replicas.** Pushing rules to a Service updates only one of its pods. Put
the rules in the values, or in a ConfigMap named by `existingConfigMap`. To use
`redirector-sync` with several replicas, run it as a sidecar that writes a file; see
[ARCHITECTURE.md](ARCHITECTURE.md#deployment-patterns). The chart has no setting for
sidecars, so this needs manifests of your own.

**NetworkPolicy.** Redirect traffic and probes are open; the management port is
only open to `networkPolicy.managementFrom`. This needs a network plugin that
enforces policies.

## Behind a proxy or load balancer

List its addresses, or all visitors share one rate limit and one address in the
statistics:

```yaml
server:
  trusted_proxies: ["10.0.0.0/8"]
```

This also removes the default limit of 1000 connections per address, which a proxy
that connects for all visitors could reach. Without `trusted_proxies`, set
`max_connections_per_ip` if many clients share an address.

Only list proxies that you run. A client in one of these ranges can claim any
address.

## Shutdown

On `SIGTERM`, `/ready` answers 503 for `server.drain_delay` (5 seconds) while
requests are still served. Set it higher than your load balancer needs to notice,
and the termination grace period higher than that. A second signal stops at once.

## Tuning

```yaml
server:
  read_timeout: 5s
  write_timeout: 5s
  idle_timeout: 120s
  max_connections: 100000
stats:
  enabled: true
  sampling_rate: 0.01  # record 1% of requests
```

Statistics are off by default. Logs go to standard error as JSON; to write a file
with rotation as well, see `logging` in [CONFIGURATION.md](CONFIGURATION.md).

For measuring, see [PERFORMANCE.md](PERFORMANCE.md).
