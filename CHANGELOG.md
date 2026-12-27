# Changelog

Versions follow [semantic versioning](https://semver.org/).

## [1.0.0] - YYYY-MM-DD (placeholder: the owner sets the release date)

This release fixes security problems in every 0.x version. Upgrade as soon as you
can, and read [Migrating from 0.x](#migrating-from-0x) first: several defaults and
settings changed.

### Security

- Open redirect: with `preserve_path` or captures, a request could change the host of
  the destination or leave its path. Destinations are now built from their parts.
- Loading a directory with `-config` dropped `auth`, `rate_limit` and `tracing`
  without a warning.
- `redirector-sync` accepted webhooks without checking the secret.
- Content from remote sources could read environment variables, including secrets.
- The management API was open on all addresses without authentication. It now listens
  on loopback unless authentication is enabled, and profiles are opt-in.
- `/stats/reset` could crash the process. Requests that change something need POST.
- Clients could choose their address through `X-Forwarded-For`, and so avoid rate
  limits. Only the proxies in `server.trusted_proxies` are believed.
- The limiter's memory and the number of metric series could grow without bound.
- A relative destination was completed with the request's `Host` header.
- Revoked API keys worked until a restart.
- A GitHub or GitLab source that could not find its commit, branch or tag used the
  default branch.
- Request paths could send control sequences to the terminal of the TUI.
- JWTs without an expiry were accepted. API keys in the query string are refused.
- Credentials for HTTP, GitHub and GitLab sources are no longer sent to another host
  after a redirect.
- `/status` and `/metrics` of `redirector-sync` were open to everybody.
- Without authentication, the management API and the monitoring of `redirector-sync`
  only answer requests for `localhost` or a loopback address. A web page could reach
  them through DNS rebinding.
- Errors of sources no longer contain credentials of URLs, such as signatures.
- Control characters in rule IDs and paths are replaced in lint results and console logs.
- All dependencies are updated. `govulncheck` reported 20 reachable vulnerabilities
  before, and none now.

### Added

- `POST /api/v1/config` replaces the rules. `redirector-sync` uses it; before, its
  pushes were ignored but reported as successful.
- Merging the rules of several teams, all source types, `mode: failover`, and writing
  to a file in `redirector-sync`. These were documented, but not in the binary. No rule
  can override one of a source with a higher `priority`, and a source that fails or has
  lint errors does not hold up the others.
- Short-form rules, CSV files and `rules_include`, which were documented as well.
- `server`: `management_address`, `health_address`, `trusted_proxies`, `drain_delay`,
  `enable_pprof`, `max_connections_per_ip`, `require_rules`. `auth.public_metrics`.
  `expand_env`.
- `timeout` for each source of `redirector-sync`. Its `/health`, `/status` and metrics
  show which sources fail or hang.
- `HEALTHCHECK_URL` for the image.
- `/ready` answers 503 while shutting down, and requests are served until then.
- `-api-key` for `redirector sync` and the TUI.
- Helm chart published to `oci://ghcr.io/platformnerds/charts/the-redirector`, with a
  NetworkPolicy, a seccomp profile and keys in a Secret.
- Tests that run the binaries on every example, and load every example in the docs.

### Fixed

- Captures such as `$1` were deleted, and `${VAR:-default}` was always empty.
- `priority` was ignored between match types, and reversed for equal exact rules.
- Rules with a host did not match when the `Host` header had a port.
- An unanchored regex left parts of the request path in the destination.
- Query strings were appended wrongly if the destination had a query or fragment.
- `preserve_path` had no effect for glob rules.
- Rate limits without a burst rejected everything.
- `read_timeout`, `write_timeout`, `idle_timeout`, `max_connections`,
  `defaults.headers` and `logging` had no effect.
- The configuration hash did not change with the rules.
- Reloading did not notice replaced files, such as Kubernetes ConfigMaps. A directory
  mounted from a ConfigMap was loaded twice.
- An HTTP 304 from a source was treated as a failure.
- `headers` and `basic_auth` of HTTP sources were ignored.
- `allow_ips` had no effect without other credentials, and probes needed credentials.
- The linter reported loops between different hosts, ignored priorities, and warned
  about slow regular expressions, which Go does not have.
- A directory given with `-config` that is a link, or contains links to directories, was
  loaded without its rules.
- `poll_interval` of HTTP sources had no effect.
- Linting 20,000 rules took seconds, and now takes milliseconds.
- Metrics of rules that were removed stayed until a restart.
- The default Helm installation crashed, and its image tag did not exist.
- The arm64 image contained amd64 binaries.

### Changed

- Built with Go 1.27 on Alpine 3.25.
- Releases are made by pushing a version tag. Merging to `main` no longer releases.
  Pre-releases do not change the `latest` image.

### Migrating from 0.x

**redirector**

| Before | Now |
|--------|-----|
| Management API on all addresses | On `127.0.0.1`. Set `server.management_address` and `auth`. For probes only, set `server.health_address: ":8082"` |
| `rate_limit.trust_proxy: true` | Error. List your proxies in `server.trusted_proxies` |
| Unknown keys and `match.conditions` ignored | Error, with the line |
| Undefined `${VAR}` became empty | Error. Use `${VAR:-}` for an empty value |
| `$VAR` was expanded | Only `${VAR}` is |
| Prefix `/old` matched `/older` | Only `/old` and what is below `/old/` |
| `GET` for `/stats/enable`, `/stats/disable` and `/stats/reset` | `POST` |
| `?api_key=` | `X-API-Key` header |
| JWT without `exp` | Refused |
| `/debug/pprof` always on | `server.enable_pprof: true` |
| `/metrics` public | Needs `stats:read` if auth is enabled, or `auth.public_metrics: true` |
| The most specific match type won | The highest `priority` wins. Check rules that have one, such as catch-all rules |
| Several files with the same section in a directory | Error, unless they are the same |
| Paths without a leading `/`, and `http://`, paths or `*` in `match.host`, never matched | Error |
| `http:` destinations without a host, and `javascript:`, `data:` and `vbscript:` | Error |
| Any `Host` for the management API without auth | `localhost` or a loopback address. Enable `auth` to use another name |
| At most 1000 connections per address | The same, but no limit with `trusted_proxies`. See `max_connections_per_ip` |
| Relative destinations became `http://<host>/...` | Sent as they are |
| `rule_id` on `redirector_request_duration_seconds` | Removed. Use `redirector_rule_matches_total` |

**redirector-sync**

| Before | Now |
|--------|-----|
| Settings of a source next to `type`, or below `s3:`, `github:` etc. | Below `config:` |
| `enabled` was `false` by default | `true` |
| The first source that worked was used | All are merged. For the old behavior set `mode: failover` |
| Types `azure` and `parameter_store` | `azureblob` and `parameterstore`, with the settings in [CONFIGURATION.md](docs/CONFIGURATION.md) |
| `retry_attempts`, `retry_delay`, `webhook_port`, `webhook_secret` ignored | Error. Use `retry` and `webhook` |
| Webhook without a secret | Does not start; at least 16 characters |
| `output.type`, `output.api`, `output.file.atomic` | `targets` and `output.file.path`; files are always replaced atomically |
| `webhook_secret`, `webhook_token` of a source | `webhook.secret` for all |
| `watch` of a file source | `poll_interval` |
| `/status` and `/metrics` on the webhook port | On `127.0.0.1:8083`; see `monitoring` |
| Pushing without auth on the redirector | Enable `auth` there, with a key that has `write` |
| Short commit SHA | Full SHA |
| `${VAR}` in fetched rules | Error, also with a default. See below |

Variables are only expanded in local files. A remote source is not trusted with the
environment of the process, which holds secrets. A rule with `${VAR}` or
`${VAR:-default}` from GitHub, S3 or another remote source, or pushed to the API, is now
an error, and that source keeps its last good version. Use one of these instead:

- Write the value into the rule.
- Fill in the values when you publish the file, for example with
  `envsubst '$BASE_URL' < rules.tmpl.yaml > rules.yaml` in CI. `envsubst` does not know
  `${VAR:-default}`.
- Put these rules into a local file, which `redirector-sync` reads with a `file` source.

Names of capture groups, as in `${name}` for `(?P<name>...)`, are not affected.

**Helm chart**

`config` now has the names of the configuration file: `config.server.managementPort`
is `config.server.management_port`, `config.auth.apiKeys` is `config.auth.api_keys`
and so on. `config.existingConfigMap` is `existingConfigMap`, and `config.inline` is
gone, since `config` takes everything. Keys must be references like `${NAME}`. The
management service is off by default; see
[DEPLOYMENT.md](docs/DEPLOYMENT.md#kubernetes-with-helm).

Values with the old names are refused, and all of them are listed. Probes use the port
`health` instead of `management`. After `helm upgrade --reuse-values`, the defaults of the
old chart count as your values; use `--reset-then-reuse-values`.

**Image.** It is `ghcr.io/platformnerds/the-redirector`.
