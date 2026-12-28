# Configuration Reference

Complete reference for all configuration options in The Redirector, redirector-sync, and redirector-tui.

Unknown keys are errors, so that a typo cannot silently switch off a setting.

**Environment variables.** Values in local files can contain `${VAR}`, which is an
error if `VAR` is not set, or `${VAR:-default}`. A `$` without braces is ordinary
text, so regex captures such as `$1` stay as they are. Content that is fetched
from a remote source or pushed is never expanded. `expand_env: false` at the top of
a file switches expansion off for it.

---

## Redirector Config (`config.yaml`)

### Root Fields

| Field | Type | YAML Key | Default | Description |
|-------|------|----------|---------|-------------|
| Version | string | `version` | `""` | Config version string (e.g., `"1.0"`) |
| Server | object | `server` | — | HTTP server settings |
| Defaults | object | `defaults` | — | Default values for redirects |
| Stats | object | `stats` | disabled | Statistics collection |
| Auth | object | `auth` | disabled | Management API authentication |
| Tracing | object | `tracing` | disabled | OpenTelemetry tracing |
| RateLimit | object | `rate_limit` | disabled | Rate limiting |
| Logging | object | `logging` | JSON to stderr | Log level, format and file |
| Rules | array | `rules` | **(required)** | Redirect/response rules; `[]` to start without any |
| RulesInclude | array | `rules_include` | `[]` | CSV or YAML rule files, relative to this file and inside its directory |
| ExpandEnv | bool | `expand_env` | `true` | Expand `${VAR}` in this file |

If `-config` names a directory, all YAML files in it and its subdirectories are
merged in alphabetical order, except hidden ones. Links are followed, also to
directories, and a file that can be reached in two ways counts once. Rules are combined. Any other
section may only be in one file, unless the values are the same.

---

### Server (`server`)

| Field | Type | YAML Key | Default | Description |
|-------|------|----------|---------|-------------|
| Port | int | `port` | `8080` | Main redirect server port |
| ManagementAddress | string | `management_address` | `127.0.0.1` | IP address of the management API. Others than loopback need `auth` |
| ManagementPort | int | `management_port` | `8081` | Management API port |
| InsecureManagement | bool | `insecure_management` | `false` | Allow another address without `auth`. Anybody who can connect can then read all rules, reload and control statistics |
| HealthAddress | string | `health_address` | `""` (off) | `host:port` that serves only `/health` and `/ready`, e.g. `":8082"` |
| EnablePprof | bool | `enable_pprof` | `false` | Profiles and `/debug/vars` on the management API |
| TrustedProxies | array | `trusted_proxies` | `[]` | Addresses or CIDR ranges whose `X-Forwarded-For` is believed |
| ReadTimeout | duration | `read_timeout` | `5s` | Time to read a request |
| WriteTimeout | duration | `write_timeout` | `5s` | Time to write a response |
| IdleTimeout | duration | `idle_timeout` | `120s` | Time an idle connection is kept |
| MaxConnections | int | `max_connections` | `0` | Concurrent connections (0 = the server library's limit of 262144) |
| MaxConnectionsPerIP | int | `max_connections_per_ip` | `1000`, or no limit with `trusted_proxies` | Concurrent connections from one address; more get a 429 (0 = no limit) |
| RequireRules | bool | `require_rules` | `false` | `/ready` answers 503 while there are no rules. Useful if they are pushed |
| DrainDelay | duration | `drain_delay` | `5s` | How long `/ready` answers 503 before connections are closed on shutdown |

The client's address is used for rate limits and statistics. Without `trusted_proxies`
it is the address of the connection. Otherwise it is the last entry of
`X-Forwarded-For` that is not a trusted proxy. `auth.allow_ips` always uses the address
of the connection.

`trusted_proxies`, `insecure_management` and `require_rules` take effect with a reload,
the other settings after a restart. That includes the default of
`max_connections_per_ip`, if the first proxy is added.

---

### Defaults (`defaults`)

| Field | Type | YAML Key | Default | Description |
|-------|------|----------|---------|-------------|
| StatusCode | int | `status_code` | `301` | Default HTTP status code for redirects |
| PreserveQuery | bool | `preserve_query` | `false` | Forward query string by default |
| Headers | map | `headers` | `null` | Response headers for all rules. A header of the rule wins |

---

### Stats (`stats`)

| Field | Type | YAML Key | Default | Description |
|-------|------|----------|---------|-------------|
| Enabled | bool | `enabled` | `false` | Enable stats collection |
| BufferSize | int | `buffer_size` | `1000` | Ring buffer size for live request view |
| SamplingRate | float | `sampling_rate` | `1.0` | Fraction of requests to record (`0.01` = 1%) |

---

### Auth (`auth`)

| Field | Type | YAML Key | Default | Description |
|-------|------|----------|---------|-------------|
| Enabled | bool | `enabled` | `false` | Enable management API authentication |
| APIKeys | array | `api_keys` | `[]` | API key entries |
| JWT | object | `jwt` | `null` | JWT authentication config |
| AllowIPs | array | `allow_ips` | `[]` | Addresses or CIDR ranges with all permissions, without credentials. The address of the connection counts, never `X-Forwarded-For`, so listing a proxy gives full access to everybody behind it |
| PublicMetrics | bool | `public_metrics` | `false` | Serve `/metrics` without credentials |

#### API Keys (`auth.api_keys[]`)

| Field | Type | YAML Key | Default | Description |
|-------|------|----------|---------|-------------|
| Name | string | `name` | `""` | Descriptive name for the key |
| Key | string | `key` | `""` | The API key value (use `${ENV_VAR}`) |
| Permissions | array | `permissions` | `[]` | Granted permissions |

**Available permissions:** `read`, `write`, `reload`, `stats:read`, `stats:write`, and
`admin` for everything. [MANAGEMENT_API.md](MANAGEMENT_API.md) says what each
request needs. A key without permissions cannot do anything.

#### JWT (`auth.jwt`)

| Field | Type | YAML Key | Default | Description |
|-------|------|----------|---------|-------------|
| Enabled | bool | `enabled` | `false` | Enable JWT authentication |
| Secret | string | `secret` | `""` | HMAC secret (use `${ENV_VAR}`) |
| PublicKey | string | `public_key` | `""` | RSA/ECDSA public key (PEM-encoded) |
| Issuer | string | `issuer` | `""` | Expected `iss` claim. Not checked if empty |
| Audience | string | `audience` | `""` | Expected `aud` claim. Not checked if empty |

Tokens need an `exp` claim. Set `issuer` and `audience` if the key also signs
tokens for other services.

---

### Tracing (`tracing`)

| Field | Type | YAML Key | Default | Description |
|-------|------|----------|---------|-------------|
| Enabled | bool | `enabled` | `false` | Enable OpenTelemetry tracing |
| Endpoint | string | `endpoint` | `""` | OTLP endpoint (e.g., `"localhost:4317"`) |
| ServiceName | string | `service_name` | `"the-redirector"` | Service name in traces |
| Environment | string | `environment` | `""` | Deployment environment label |
| SamplingRate | float | `sampling_rate` | `1.0` | Trace sampling rate (0.0–1.0) |
| Insecure | bool | `insecure` | `false` | Connect without TLS |

---

### Rate Limiting (`rate_limit`)

| Field | Type | YAML Key | Default | Description |
|-------|------|----------|---------|-------------|
| Enabled | bool | `enabled` | `false` | Enable rate limiting |
| GlobalRPS | float | `global_rps` | `10000` | Global requests per second |
| GlobalBurst | int | `global_burst` | twice the rate | Global burst size |
| PerIPRPS | float | `per_ip_rps` | `100` | Per-IP requests per second |
| PerIPBurst | int | `per_ip_burst` | twice the rate | Per-IP burst size |
| PathLimits | array | `path_limits` | `[]` | Path-specific rate limits |
| ExemptIPs | array | `exempt_ips` | `[]` | Addresses or CIDR ranges without limits |
| CleanupInterval | duration | `cleanup_interval` | `5m` | Interval to remove stale IP limiters |
| IPTTL | duration | `ip_ttl` | `10m` | TTL for inactive IP limiters |

#### Path Limits (`rate_limit.path_limits[]`)

| Field | Type | YAML Key | Default | Description |
|-------|------|----------|---------|-------------|
| Path | string | `path` | `""` | Exact path or prefix (with `*`) |
| RPS | float | `rps` | **(required)** | Requests per second for this path |
| Burst | int | `burst` | twice the rate | Burst size for this path |

---

### Logging (`logging`)

| Field | Type | YAML Key | Default | Description |
|-------|------|----------|---------|-------------|
| Level | string | `level` | `"info"` | Minimum log level: `debug`, `info`, `warn`, `error` |
| Format | string | `format` | `"json"` | Log format: `json` or `console` |
| File | object | `file` | `null` | Also write to a file, as JSON and with rotation |

#### File (`logging.file`)

| Field | Type | YAML Key | Default | Description |
|-------|------|----------|---------|-------------|
| Path | string | `path` | `""` | Log file path |
| MaxSizeMB | int | `max_size_mb` | `100` | Rotate at this size (MB) |
| MaxBackups | int | `max_backups` | `5` | Max old log files to retain |
| MaxAgeDays | int | `max_age_days` | `30` | Delete rotated files after N days |
| Compress | bool | `compress` | `true` | Gzip compress rotated files |

---

### Rules (`rules[]`)

| Field | Type | YAML Key | Default | Description |
|-------|------|----------|---------|-------------|
| ID | string | `id` | generated | Unique rule identifier |
| Match | object | `match` | — | Request matching criteria |
| Redirect | object | `redirect` | — | Response behavior |
| Priority | int | `priority` | `0` | Evaluation priority (higher first) |

#### Match (`rules[].match`)

| Field | Type | YAML Key | Default | Description |
|-------|------|----------|---------|-------------|
| Type | string | `type` | `"exact"` | Match type: `exact`, `prefix`, `regex`, `glob` |
| Path | string | `path` | `""` | Path to match (for `exact`/`prefix`). Starts with `/` |
| Pattern | string | `pattern` | `""` | Pattern to match (for `regex`/`glob`) |
| Host | string | `host` | `""` | Hostname to match, without wildcards. A port is ignored (see the host allowlist in [RULE_TYPES.md](RULE_TYPES.md)) |

#### Redirect / Response (`rules[].redirect`)

| Field | Type | YAML Key | Default | Description |
|-------|------|----------|---------|-------------|
| Status | int | `status` | inherited from `defaults.status_code` | HTTP status code (200–599) |
| To | string | `to` | `""` | Redirect destination URL |
| Location | string | `location` | `""` | Alias for `to` |
| Body | string | `body` | `""` | Response body (for non-redirect responses) |
| PreservePath | bool | `preserve_path` | `false` | Append the rest of the path (after a prefix, or from a glob's first wildcard) |
| PreserveQuery | bool | `preserve_query` | inherited from `defaults.preserve_query` | Forward query string |
| Headers | map | `headers` | `null` | Custom response headers |

---

### Complete Redirector Example

```yaml
# Every redirector config option with inline comments
version: "1.0"

server:
  port: 8080                    # Main traffic port
  management_port: 8081         # Management API port
  management_address: 0.0.0.0   # Default 127.0.0.1; others need auth
  health_address: ":8082"       # Only /health and /ready
  trusted_proxies:              # Whose X-Forwarded-For is believed
    - "10.0.0.0/8"
  read_timeout: 5s
  write_timeout: 5s
  idle_timeout: 120s
  max_connections: 100000
  drain_delay: 5s

defaults:
  status_code: 301              # Default redirect status
  preserve_query: true          # Forward query strings by default
  headers:
    X-Powered-By: "the-redirector"

stats:
  enabled: true
  buffer_size: 1000             # Ring buffer for live view
  sampling_rate: 1.0            # 1.0 = all requests, 0.01 = 1%

auth:
  enabled: true
  api_keys:
    - name: "ci-deploy"
      key: ${DEPLOY_API_KEY}
      permissions: [reload, read]
    - name: "admin"
      key: ${ADMIN_API_KEY}
      permissions: [admin]
  jwt:
    enabled: true
    secret: ${JWT_SECRET}
    issuer: "auth.example.com"
    audience: "redirector"
  allow_ips:
    - "10.1.2.3"                # Has all permissions without credentials

tracing:
  enabled: true
  endpoint: "localhost:4317"
  service_name: "the-redirector"
  environment: "production"
  sampling_rate: 0.1            # Sample 10% of requests
  insecure: false

rate_limit:
  enabled: true
  global_rps: 10000
  global_burst: 20000
  per_ip_rps: 100
  per_ip_burst: 200
  exempt_ips:
    - "10.0.0.0/8"
  path_limits:
    - path: "/api/*"
      rps: 50
      burst: 100

logging:
  level: info
  format: json
  file:
    path: /var/log/redirector/redirector.log
    max_size_mb: 100
    max_backups: 5
    max_age_days: 30
    compress: true

rules:
  # Exact match
  - id: homepage
    match:
      type: exact
      host: www.example.com
      path: /old-home
    redirect:
      to: https://example.com/
      status: 301

  # Prefix match with path preservation
  - id: blog-redirect
    match:
      type: prefix
      host: www.example.com
      path: /blog/
    redirect:
      to: https://blog.example.com/
      preserve_path: true
      status: 301

  # Regex with capture groups
  - id: product-redirect
    match:
      type: regex
      host: www.example.com
      pattern: ^/product/(\d+)$
    redirect:
      to: https://shop.example.com/item/$1
      status: 302

  # Glob match
  - id: docs-redirect
    match:
      type: glob
      host: www.example.com
      pattern: /docs/*/guide
    redirect:
      to: https://docs.example.com/
      preserve_path: true

  # Non-redirect response (404)
  - id: block-wp-admin
    match:
      type: prefix
      host: www.example.com
      path: /wp-admin
    redirect:
      status: 404
      body: "Not Found"

  # Maintenance mode
  - id: maintenance
    match:
      type: glob
      host: www.example.com
      pattern: /api/**
    redirect:
      status: 503
      body: "Service temporarily unavailable"
      headers:
        Retry-After: "3600"
    priority: 1000

  # Environment variable in destination
  - id: api-gateway
    match:
      type: prefix
      host: www.example.com
      path: /gateway/
    redirect:
      to: ${API_GATEWAY_URL:-https://gateway.example.com}/
      preserve_path: true

  # Low-priority fallback
  - id: fallback
    match:
      type: glob
      host: www.example.com
      pattern: /**
    redirect:
      to: https://example.com/not-found
      status: 302
    priority: -100

# Include external rule files
rules_include:
  - rules/marketing.csv
  - rules/legacy-urls.csv
  - rules/api-redirects.yaml
```

---

## Syncer Config (`syncer.yaml`)

### Root Fields

| Field | Type | YAML Key | Default | Description |
|-------|------|----------|---------|-------------|
| Mode | string | `mode` | `"merge"` | `merge` combines all sources; `failover` uses the one with the highest priority that works |
| SyncInterval | duration | `sync_interval` | `60s` | How often to fetch all sources and update all targets |
| Sources | array | `sources` | **(required)** | Configuration sources |
| Merge | object | `merge` | — | Multi-source merge behavior |
| Targets | array | `targets` | `[]` | Redirector instances to push to |
| Output | object | `output` | — | Write the rules to a file |
| Webhook | object | `webhook` | disabled | Listener for GitHub and GitLab webhooks |
| Monitoring | object | `monitoring` | `127.0.0.1:8083` | Listener for `/status` and `/metrics` |
| Retry | object | `retry` | — | Retry behavior on failed pushes |
| LogLevel | string | `log_level` | `"info"` | Log level: `debug`, `info`, `warn`, `error` |
| LogFormat | string | `log_format` | `"json"` | Log format: `json` or `console` |

---

### Sources (`sources[]`)

| Field | Type | YAML Key | Default | Description |
|-------|------|----------|---------|-------------|
| Name | string | `name` | auto-generated | Human-readable source name |
| Type | string | `type` | **(required)** | Source type (see below) |
| Enabled | bool | `enabled` | `true` | Use this source |
| Prefix | string | `prefix` | `""` | Auto-prepended to all rule IDs from this source |
| Timeout | duration | `timeout` | `30s` | Limit for each fetch, for any type. The last good version is used if it is exceeded |
| Priority | int | `priority` | `0` | Rules of a higher source always win over those of a lower one. The highest is tried first in failover |
| AllowedPaths | array | `allowed_paths` | `[]` | Paths that this source may define rules for. Regex and glob rules must start with a fixed part inside one of them |
| Config | map | `config` | `{}` | Source-specific configuration (see per-type sections) |

#### Source: File (`type: file`)

| Config Key | Type | Default | Description |
|------------|------|---------|-------------|
| `path` | string | **(required)** | Local filesystem path |
| `poll_interval` | duration | `1m` | Change detection interval |

#### Source: S3 (`type: s3`)

| Config Key | Type | Default | Description |
|------------|------|---------|-------------|
| `bucket` | string | **(required)** | S3 bucket name |
| `key` | string | **(required)** | Object path in bucket |
| `region` | string | SDK default | AWS region |
| `role_arn` | string | `""` | Cross-account IAM role ARN |
| `endpoint` | string | `""` | S3-compatible endpoint (MinIO, LocalStack) |
| `poll_interval` | duration | `5m` | Change detection interval |

#### Source: Azure Blob (`type: azureblob`)

| Config Key | Type | Default | Description |
|------------|------|---------|-------------|
| `storage_account` | string | `""` | Azure storage account name |
| `container` | string | **(required)** | Blob container name |
| `blob_name` | string | **(required)** | Blob name |
| `connection_string` | string | `""` | Azure connection string |
| `account_key` | string | `""` | Storage account key |
| `sas_token` | string | `""` | Shared access signature token |
| `use_default_credential` | bool | `false` | Use Azure DefaultAzureCredential |
| `poll_interval` | duration | `5m` | Change detection interval |

#### Source: GCS (`type: gcs`)

| Config Key | Type | Default | Description |
|------------|------|---------|-------------|
| `bucket` | string | **(required)** | GCS bucket name |
| `object` | string | **(required)** | Object name |
| `project` | string | `""` | GCP project ID |
| `credentials_file` | string | `""` | Path to service account JSON |
| `credentials_json` | string | `""` | Inline JSON credentials |
| `endpoint` | string | `""` | Custom endpoint (emulator) |
| `poll_interval` | duration | `5m` | Change detection interval |

Environment: `STORAGE_EMULATOR_HOST` — if set, GCS uses the emulator endpoint.

#### Source: GitHub (`type: github`)

| Config Key | Type | Default | Description |
|------------|------|---------|-------------|
| `repository` | string | **(required)** | `"owner/repo"`, or use `owner` and `repo` |
| `path` | string | `"config.yaml"` | Path to config file in repo |
| `token` | string | `""` | Personal Access Token |
| `base_url` | string | `"https://api.github.com"` | GitHub API URL (for GHES) |
| `strategy` | string | see below | Deployment strategy: `release`, `tag`, `branch`, `commit` |
| `ref` | string | `""` | The branch, tag or commit to use |
| `environment` | string | `"production"` | Without `ref`: picks the branch or release channel |
| `tag_pattern` | string | `""` | Glob for tag matching (e.g., `"v*"`) |
| `poll_interval` | duration | `1m` | Change detection interval |

Without `strategy`, it is `commit` if `ref` is a full commit SHA, `branch` for any
other `ref`, and `release` without a `ref`. The `commit` strategy needs a full SHA.
A revision that does not exist is an error. This also applies to GitLab.

**GitHub App auth** (alternative to PAT):

| Config Key | Type | Default | Description |
|------------|------|---------|-------------|
| `app.app_id` | int | `0` | GitHub App ID |
| `app.installation_id` | int | `0` | Installation ID |
| `app.private_key_path` | string | `""` | Path to App's private key file |
| `app.private_key` | string | `""` | PEM-encoded private key inline |

See [GITHUB_INTEGRATION.md](GITHUB_INTEGRATION.md) for detailed setup.

#### Source: GitLab (`type: gitlab`)

| Config Key | Type | Default | Description |
|------------|------|---------|-------------|
| `project` | string | **(required)** | `"namespace/project"` format |
| `path` | string | `"config.yaml"` | Path to config file in repo |
| `base_url` | string | `"https://gitlab.com"` | GitLab URL (for self-hosted) |
| `token` | string | `""` | PAT/Project/Group access token |
| `token_type` | string | `"private-token"` | `"private-token"` or `"oauth"` |
| `strategy` | string | see below | Deployment strategy: `release`, `tag`, `branch`, `commit` |
| `ref` | string | `""` | The branch, tag or commit to use |
| `environment` | string | `"production"` | Without `ref`: picks the branch or release channel |
| `tag_pattern` | string | `""` | Glob for tag matching |
| `poll_interval` | duration | `1m` | Change detection interval |

#### Source: HTTP (`type: http`)

| Config Key | Type | Default | Description |
|------------|------|---------|-------------|
| `url` | string | **(required)** | HTTP/HTTPS endpoint |
| `headers` | map | `null` | Custom request headers |
| `timeout` | duration | `30s` | HTTP request timeout |
| `bearer_token` | string | `""` | Bearer token for auth |
| `basic_auth.username` | string | `""` | Basic auth username |
| `basic_auth.password` | string | `""` | Basic auth password |
| `poll_interval` | duration | `1m` | Change detection interval |

Supports ETag-based caching automatically.

#### Source: Parameter Store (`type: parameterstore`)

| Config Key | Type | Default | Description |
|------------|------|---------|-------------|
| `path` | string | **(required)** | SSM parameter path (trailing `/` for hierarchy) |
| `region` | string | SDK default | AWS region |
| `role_arn` | string | `""` | IAM role ARN for assume role |
| `with_decryption` | bool | `true` | Decrypt SecureString parameters |
| `recursive` | bool | `false` | Recursively fetch parameters |
| `poll_interval` | duration | `1m` | Change detection interval |

#### Source: Secrets Manager (`type: secretsmanager`)

| Config Key | Type | Default | Description |
|------------|------|---------|-------------|
| `secret_id` | string | **(required)** | Secret name or ARN |
| `region` | string | SDK default | AWS region |
| `role_arn` | string | `""` | IAM role ARN for assume role |
| `version_id` | string | `""` | Specific version ID |
| `version_stage` | string | `""` | Version stage (e.g., `AWSCURRENT`) |
| `cache_ttl` | duration | `5m` | Cache time-to-live |
| `poll_interval` | duration | `5m` | Change detection interval |

#### Source: Consul (`type: consul`)

| Config Key | Type | Default | Description |
|------------|------|---------|-------------|
| `key` | string | **(required)** | KV path |
| `address` | string | `"127.0.0.1:8500"` | Consul HTTP address |
| `datacenter` | string | agent default | Datacenter to query |
| `token` | string | `""` | ACL token |
| `namespace` | string | `""` | Consul Enterprise namespace |
| `partition` | string | `""` | Consul Enterprise partition |
| `wait_time` | duration | `5m` | Blocking query wait time |

**TLS** (`tls` sub-object):

| Config Key | Type | Default | Description |
|------------|------|---------|-------------|
| `tls.address` | string | `""` | SNI/verification address |
| `tls.ca_file` | string | `""` | CA certificate path |
| `tls.ca_path` | string | `""` | CA certificate directory |
| `tls.cert_file` | string | `""` | Client certificate |
| `tls.key_file` | string | `""` | Client key |
| `tls.insecure_skip_verify` | bool | `false` | Skip TLS verification |

#### Source: etcd (`type: etcd`)

| Config Key | Type | Default | Description |
|------------|------|---------|-------------|
| `key` | string | **(required)** | KV key path |
| `endpoints` | array | `["127.0.0.1:2379"]` | etcd server addresses |
| `username` | string | `""` | Authentication username |
| `password` | string | `""` | Authentication password |
| `dial_timeout` | duration | `5s` | Connection timeout |
| `request_timeout` | duration | `10s` | Individual request timeout |

**TLS** (`tls` sub-object):

| Config Key | Type | Default | Description |
|------------|------|---------|-------------|
| `tls.cert_file` | string | `""` | Client certificate |
| `tls.key_file` | string | `""` | Client key |
| `tls.ca_file` | string | `""` | Trusted CA certificate |
| `tls.insecure_skip_verify` | bool | `false` | Skip TLS verification |

---

### Targets (`targets[]`)

| Field | Type | YAML Key | Default | Description |
|-------|------|----------|---------|-------------|
| Name | string | `name` | `""` | Friendly identifier |
| URL | string | `url` | **(required)** | Redirector management API endpoint |
| APIKey | string | `api_key` | `""` | Authentication key |
| Timeout | duration | `timeout` | `10s` | Request timeout |

---

### Merge (`merge`)

| Field | Type | YAML Key | Default | Description |
|-------|------|----------|---------|-------------|
| ConflictResolution | string | `conflict_resolution` | `"error"` | `"error"`, `"priority"`, or `"first"` (the source listed first) |
| RequirePrefix | bool | `require_prefix` | `false` | Require all sources to have a prefix |

The merged rules are always validated. `validate_before_push: true` is accepted in
existing files; `false` is an error.

---

### Output (`output.file`)

| Field | Type | YAML Key | Default | Description |
|-------|------|----------|---------|-------------|
| Path | string | `path` | **(required)** | File to replace, atomically, when the rules change |
| Mode | int | `mode` | `0640` | File mode |

---

### Webhook (`webhook`)

| Field | Type | YAML Key | Default | Description |
|-------|------|----------|---------|-------------|
| Enabled | bool | `enabled` | `false` | Listen for webhooks at `/webhook` |
| Port | int | `port` | `8082` | Port, on all addresses |
| Secret | string | `secret` | **(required)** | Checks the GitHub signature or GitLab token; at least 16 characters |

---

### Monitoring (`monitoring`)

| Field | Type | YAML Key | Default | Description |
|-------|------|----------|---------|-------------|
| Address | string | `address` | `"127.0.0.1:8083"` | Listener for `/status`, `/metrics` and `/health`, or `off` |
| Token | string | `token` | `""` | Bearer token for `/status` and `/metrics`. Required if the address is not loopback |

---

### Retry (`retry`)

| Field | Type | YAML Key | Default | Description |
|-------|------|----------|---------|-------------|
| Attempts | int | `attempts` | `3` | Attempts to push |
| Delay | duration | `delay` | `1s` | Delay before the first retry; doubles each time |

---

### Complete Syncer Example

```yaml
# Every syncer config option with inline comments
mode: merge                       # merge or failover
sync_interval: 60s
log_level: info                   # debug, info, warn, error
log_format: json                  # json or console

sources:
  # Local file
  - name: local-fallback
    type: file
    prefix: "local"
    priority: 1
    config:
      path: /etc/redirector/config.yaml
      poll_interval: 10s

  # AWS S3
  - name: s3-primary
    type: s3
    prefix: "s3"
    priority: 100
    config:
      bucket: my-config-bucket
      key: config/redirector.yaml
      region: us-east-1
      role_arn: arn:aws:iam::123456789012:role/redirector-config
      poll_interval: 5m

  # Azure Blob
  - name: azure-backup
    type: azureblob
    prefix: "azure"
    priority: 50
    config:
      storage_account: mystorageaccount
      container: configs
      blob_name: redirector.yaml
      connection_string: ${AZURE_STORAGE_CONNECTION_STRING}

  # GCS
  - name: gcs-config
    type: gcs
    prefix: "gcs"
    priority: 50
    config:
      bucket: my-config-bucket
      object: redirector/config.yaml
      credentials_file: /path/to/service-account.json

  # GitHub with PAT
  - name: github-eng
    type: github
    prefix: "eng"
    priority: 20
    allowed_paths:
      - "/docs/"
      - "/api/"
    config:
      repository: myorg/engineering-redirects
      path: config/rules.yaml
      token: ${GITHUB_TOKEN}
      strategy: release
      environment: production
      tag_pattern: "v*"

  # GitHub with App auth
  - name: github-platform
    type: github
    prefix: "platform"
    priority: 100
    config:
      repository: myorg/platform-config
      path: redirects.yaml
      ref: main
      app:
        app_id: 12345
        installation_id: 67890
        private_key_path: /etc/redirector/github-app.pem

  # GitLab
  - name: gitlab-marketing
    type: gitlab
    prefix: "marketing"
    priority: 10
    allowed_paths:
      - "/promo/"
      - "/campaign/"
    config:
      project: mygroup/marketing-redirects
      path: config/redirector.yaml
      base_url: https://gitlab.example.com
      token: ${GITLAB_TOKEN}
      token_type: private-token
      strategy: release

  # HTTP endpoint
  - name: http-config
    type: http
    prefix: "http"
    priority: 30
    config:
      url: https://config-server.internal/redirector/config.yaml
      bearer_token: ${CONFIG_SERVER_TOKEN}
      timeout: 10s
      poll_interval: 30s
      headers:
        X-Custom-Header: "my-value"

  # AWS Parameter Store
  - name: aws-params
    type: parameterstore
    prefix: "ssm"
    priority: 40
    config:
      path: /myapp/redirector/config
      region: us-east-1
      with_decryption: true
      recursive: false
      poll_interval: 1m

  # AWS Secrets Manager
  - name: aws-secrets
    type: secretsmanager
    prefix: "secrets"
    priority: 45
    config:
      secret_id: myapp/redirector-config
      region: us-east-1
      version_stage: AWSCURRENT
      cache_ttl: 5m

  # Consul
  - name: consul-kv
    type: consul
    prefix: "consul"
    priority: 60
    config:
      key: redirector/config
      address: consul.service.consul:8500
      datacenter: dc1
      token: ${CONSUL_TOKEN}
      namespace: ""
      wait_time: 5m
      tls:
        ca_file: /etc/ssl/consul-ca.pem
        cert_file: /etc/ssl/consul-cert.pem
        key_file: /etc/ssl/consul-key.pem

  # etcd
  - name: etcd-kv
    type: etcd
    prefix: "etcd"
    priority: 70
    config:
      key: /redirector/config
      endpoints:
        - etcd1:2379
        - etcd2:2379
        - etcd3:2379
      username: root
      password: ${ETCD_PASSWORD}
      dial_timeout: 5s
      request_timeout: 10s
      tls:
        cert_file: /etc/ssl/etcd-cert.pem
        key_file: /etc/ssl/etcd-key.pem
        ca_file: /etc/ssl/etcd-ca.pem

merge:
  conflict_resolution: priority   # error, priority, first
  require_prefix: true

targets:
  - name: redirector-prod-1
    url: http://redirector-1:8081
    api_key: ${REDIRECTOR_API_KEY}
    timeout: 10s
  - name: redirector-prod-2
    url: http://redirector-2:8081
    api_key: ${REDIRECTOR_API_KEY}
    timeout: 10s

# Instead of or in addition to targets
output:
  file:
    path: /var/lib/redirector/rules.yaml
    mode: 0640

webhook:
  enabled: true
  port: 8082
  secret: ${WEBHOOK_SECRET}       # At least 16 characters

monitoring:
  address: 0.0.0.0:8083
  token: ${MONITORING_TOKEN}

retry:
  attempts: 3
  delay: 1s
```

---

## CLI Flags

### `redirector`

| Flag | Type | Default | Description |
|------|------|---------|-------------|
| `-config` | string | `"config.yaml"` | Path to config file or directory |
| `-log-level` | string | `""` | Overrides `logging.level` |
| `-watch` | bool | `true` | Reload when the config or an included file changes |
| `-watch-debounce` | duration | `500ms` | Debounce duration for config reload |
| `-version` | bool | `false` | Show version and exit |

To start without rules, for example before `redirector-sync` pushes them, write
`rules: []` in the config file.

**Subcommands:**

| Command | Description |
|---------|-------------|
| `redirector sync` | Make a running server read its local config again |
| `redirector version` | Show version |
| `redirector help` | Show help |

**`redirector sync` flags:**

| Flag | Type | Default | Description |
|------|------|---------|-------------|
| `-url` | string | `"http://localhost:8081"` | Management API URL |
| `-api-key` | string | `""` | API key; prefer `REDIRECTOR_API_KEY` |
| `-timeout` | duration | `10s` | Request timeout |

### `redirector-sync`

| Flag | Type | Default | Description |
|------|------|---------|-------------|
| `-config` | string | `"syncer.yaml"` | Path to syncer configuration |
| `-one-shot` | bool | `false` | Sync once and exit |
| `-dry-run` | bool | `false` | Fetch and merge once, print the result, and exit |
| `-lint` | bool | `false` | Lint mode: validate and exit |
| `-lint-json` | bool | `false` | Output lint results as JSON |
| `-lint-quiet` | bool | `false` | Only show lint errors (no warnings) |
| `-lint-config` | string | `""` | Lint this redirector config file or directory instead of the sources |
| `-version` | bool | `false` | Show version and exit |

### `redirector-tui`

| Flag | Type | Default | Description |
|------|------|---------|-------------|
| `-url` | string | `"http://localhost:8081"` | Management API base URL |
| `-api-key` | string | `""` | API key; prefer `REDIRECTOR_API_KEY` |
| `-syncer-url` | string | `""` | Monitoring URL of `redirector-sync`, e.g. `http://localhost:8083` |
| `-syncer-token` | string | `""` | Monitoring token; prefer `REDIRECTOR_SYNCER_TOKEN` |

---

## Build-Time Variables

Set via `-ldflags` during `go build`:

| Variable | Default | Description |
|----------|---------|-------------|
| `version` | `"dev"` | Application version string |
| `buildTime` | `"unknown"` | Build timestamp |

Example:
```bash
go build -ldflags "-X main.version=1.0.0 -X main.buildTime=$(date -u +%Y-%m-%dT%H:%M:%SZ)" ./cmd/redirector
```

---

## Environment Variables

| Variable | Where Used | Description |
|----------|-----------|-------------|
| `${VAR}` / `${VAR:-default}` in YAML | Local config files | Expanded in values after parsing, so they cannot add YAML structure |
| `REDIRECTOR_API_KEY` | `redirector sync`, `redirector-tui` | API key |
| `REDIRECTOR_SYNCER_TOKEN` | `redirector-tui` | Monitoring token of the syncer |
| `STORAGE_EMULATOR_HOST` | GCS provider | If set, GCS uses the storage emulator endpoint |

---

## Signal Handling

| Signal | Action |
|--------|--------|
| `SIGHUP` | Read the local config again (server) |
| `SIGINT` / `SIGTERM` | Graceful shutdown (server and syncer). A second signal stops the server at once |
