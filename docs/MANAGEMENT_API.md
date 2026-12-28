# Management API

The management API listens on `127.0.0.1:8081`. Set `server.management_address`
to reach it from elsewhere, which requires [authentication](#authentication).

Without authentication, the `Host` of a request has to be `localhost` or a loopback
address, or the answer is a 403. Otherwise a web page could read the API through your
browser, with a DNS name that points to your machine. `/health` and `/ready` are
exempt, and so is an instance with `server.insecure_management` on another address.

Responses are JSON, apart from `/metrics` and profiles. Errors look like
`{"error": "permission denied: write"}`.

| Method and path | Permission | Purpose |
|-----------------|------------|---------|
| `GET /health` | none | The process runs |
| `GET /ready` | none | 200, or 503 while shutting down, and without rules if `server.require_rules` is set |
| `GET /metrics` | `stats:read` | [Prometheus metrics](#prometheus-metrics); public with `auth.public_metrics` |
| `GET /api/v1/config` | `read` | Version label and number of rules |
| `POST /api/v1/config` | `write` | [Replace the rules](#pushing-rules) |
| `GET /api/v1/rules` | `read` | Number of rules |
| `POST /api/v1/reload` | `reload` | Read the local configuration again |
| `GET /api/v1/versions` | `read` | The last 10 configurations |
| `GET /api/v1/versions/current` | `read` | The one in use |
| `POST /api/v1/rollback` | `write` | [Go back to a version](#versions-and-rollback) |
| `GET /api/v1/audit?limit=100` | `read` | Recent changes and who made them |
| `GET /stats` | `stats:read` | Summary |
| `GET /stats/live?limit=100` | `stats:read` | Recent requests, for the TUI |
| `GET /stats/rule/{id}` | `stats:read` | Hits and latency of a rule |
| `POST /stats/enable`, `/stats/disable`, `/stats/reset` | `stats:write` | Control statistics |
| `GET /debug/config`, `/debug/rules`, `/debug/runtime` | `admin` | Effective settings without secrets, all rules, memory |
| `GET /debug/pprof/`, `/debug/vars` | `admin` | Only with `server.enable_pprof` |

`server.health_address` adds a listener that serves only `/health` and `/ready`,
for probes that cannot reach the management address.

Requests that change something must use POST, and are refused if they carry an
`Origin` header, so that a web page cannot send them through your browser.

## Authentication

See the `auth` section in [CONFIGURATION.md](CONFIGURATION.md#auth-auth).

- **API key**: `X-API-Key: <key>` or `Authorization: ApiKey <key>`. Keys in the
  query string are not accepted, because URLs end up in logs.
- **JWT**: `Authorization: Bearer <token>`. Needs an `exp` claim. Permissions are
  taken from the `permissions` list or the space-separated `scope`.
- **IP allowlist**: these addresses have all permissions without credentials. Only the
  address of the connection counts, not `X-Forwarded-For`. **Never list a proxy**: all
  of its clients would have full access.

```bash
curl -H "X-API-Key: $API_KEY" http://localhost:8081/api/v1/versions
```

Changed keys take effect when the configuration is reloaded.

## Reloading

```bash
REDIRECTOR_API_KEY=... redirector sync
# or
curl -X POST -H "X-API-Key: $API_KEY" http://localhost:8081/api/v1/reload
# {"duration_ms":15,"rules_count":25,"status":"reloaded"}
```

The request takes no body. If the configuration is invalid, the answer is a 500
with the reason and the running configuration stays.

## Pushing rules

```bash
curl -X POST -H "X-API-Key: $API_KEY" --data-binary @rules.yaml \
  http://localhost:8081/api/v1/config
# {"hash":"8f1d...","rules_count":25,"status":"applied","version":4}
```

- Authentication must be enabled, also on a loopback address.
- The body is a configuration with `version`, `defaults` and `rules`. The rules
  replace all current ones. Any other section, `rules_include` and an empty rule
  set are errors, and so is `${VAR}` in a rule.
- `status` is `applied`, or `unchanged` if the rules are the same. Invalid rules
  get a 422 with the reason, and nothing changes.

**Pushed rules are kept in memory only.** A restart, a reload, or a change of the
local file returns to the rules in the local file. `redirector-sync` pushes again
at every `sync_interval`, so this heals by itself.

## Versions and rollback

```bash
curl -X POST -H "X-API-Key: $API_KEY" -d '{"version": 3}' \
  http://localhost:8081/api/v1/rollback
# {"from_version":3,"new_version":5,"rules_count":24,"status":"rolled_back"}
```

A rollback restores the rules, not the server or auth settings. Like a push, it
lasts until the next reload, push or restart, so also correct the source. Versions
and the audit log (1000 entries) are kept in memory.

## Statistics

Statistics are off unless `stats.enabled` is set or `/stats/enable` is called.

```bash
curl http://localhost:8081/stats
# {
#   "uptime_seconds": 3600,
#   "total_requests": 150000,
#   "total_errors": 42,
#   "requests_per_second": 41.67,
#   "error_rate": 0.00028,
#   "status_counts": {"301": 149000, "404": 42},
#   "latency_buckets": {"<100us": 120000},
#   "top_rules": [{"id": "api-redirect", "hits": 50000}]
# }
```

## Prometheus Metrics

| Metric | Type | Labels | Description |
|--------|------|--------|-------------|
| `redirector_requests_total` | Counter | method, status, rule_id | Requests. `status` is a class such as `3xx`; unknown methods count as `other` |
| `redirector_request_duration_seconds` | Histogram | method, status | Duration |
| `redirector_requests_in_flight` | Gauge | | Requests in progress |
| `redirector_response_size_bytes` | Histogram | status | Response size |
| `redirector_rule_matches_total` | Counter | rule_id, match_type | Matches per rule |
| `redirector_host_rejected_total` | Counter | | Requests for unknown hosts |
| `redirector_rate_limited_total` | Counter | scope | Rejected by the rate limit (`global`, `per_ip`, `path`) |
| `redirector_config_reloads_total` | Counter | status | Changes of the configuration |
| `redirector_config_rules_count` | Gauge | | Rules in use |
| `redirector_config_last_reload_timestamp_seconds` | Gauge | | Time of the last change |
| `redirector_config_load_duration_seconds` | Histogram | | Time to load |
| `redirector_config_info` | Gauge | version, hash, source | The configuration in use |
| `redirector_build_info` | Gauge | version, commit, build_time, go_version | Build |
| `redirector_uptime_seconds` | Gauge | | Time since the start |
| `redirector_goroutines`, `redirector_memory_alloc_bytes` | Gauge | | Runtime |
| `go_*`, `process_*` | | | Standard metrics |

To let Prometheus authenticate:

```yaml
scrape_configs:
  - job_name: redirector
    authorization:
      type: ApiKey
      credentials_file: /etc/prometheus/redirector-key
    static_configs:
      - targets: ['redirector:8081']
```

The metrics of `redirector-sync` are described in
[SYNCER.md](SYNCER.md#monitoring).
