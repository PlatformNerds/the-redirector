# Architecture

The Redirector separates answering requests from collecting configuration.

```mermaid
flowchart LR
    subgraph sources [Sources]
        G[GitHub / GitLab]
        S[S3, GCS, Azure Blob]
        K[Consul, etcd]
        P[Parameter Store, Secrets Manager]
        H[HTTP, files]
    end
    sources --> Y[redirector-sync<br/>fetch, lint, merge]
    G -. signed webhook .-> Y
    Y -- "POST /api/v1/config" --> R1[redirector]
    Y -- "POST /api/v1/config" --> R2[redirector]
    Y -- file --> R3[redirector]
    C[Clients] --> R1 & R2 & R3
```

`redirector-sync` is optional. A redirector with a local configuration file
needs nothing else.

## redirector

Answers requests from memory and never contacts another service to do so.

| Listener | Default | Serves |
|----------|---------|--------|
| Redirects | `:8080` | Responses from the rules |
| Management | `127.0.0.1:8081` | Metrics, statistics, pushing and reloading. See [MANAGEMENT_API.md](MANAGEMENT_API.md) |
| Health | off | Only `/health` and `/ready`, for probes from outside |

**A request** goes through these steps:

1. Rate limiting, if enabled. The client is the connection's address, or the
   last address in `X-Forwarded-For` that is not one of `server.trusted_proxies`.
2. The host allowlist: if every rule names a host, other hosts get a 421.
3. Matching. All kinds of rules compete on priority; see
   [RULE_TYPES.md](RULE_TYPES.md#priority-and-ordering). Exact rules are found
   in a map. Prefix, regex and glob rules are tried in order, so many of them
   cost time on every request.
4. Building the destination. It is parsed into its parts when the configuration
   is loaded. Input from the request is only ever escaped into the path, query
   or fragment, so it cannot change the scheme or host. A result that would
   leave the configured path, also after repeated decoding, is answered with 400.

**State.** The configuration, router, rate limiter and authentication form one
immutable value that is swapped as a whole. A request sees either the old or the
new one. A new configuration that is invalid is rejected and the old one stays.

**Reloading** happens when a watched file changes, on `SIGHUP`, or through the
API. Changes to `server`, `stats`, `tracing` and `logging` need a restart, and a
warning in the log says so.

**Shutdown.** `/ready` answers 503 for `server.drain_delay` while requests are
still served, so that load balancers can notice. Then connections are closed.

## redirector-sync

1. Fetches all sources, every `sync_interval`, when a source reports a change,
   and on a signed webhook. A source that fails is replaced by its last good
   version. Without one the sync fails and nothing is delivered.
2. Runs the linter on each source, whose errors stop the sync, and leaves out rules
   outside of the source's `allowed_paths`, with a warning.
3. Merges the rules and applies `conflict_resolution`, or, with
   `mode: failover`, uses the best source that works.
4. Delivers rules to the targets and the output file.

Only rules are delivered. A source cannot change the server, auth or other
settings of a redirector. `${VAR}` in fetched content is never expanded, because
whoever writes the content could otherwise read the environment's secrets.

## Failures

| What fails | What happens |
|------------|--------------|
| A source, or its rules have lint errors | Its last good version is used, and `redirector_sync_source_up` is 0 |
| redirector-sync | Redirectors keep the rules they have |
| A push | Retried, and repeated at every `sync_interval` |
| A redirector restarts | It starts with its local file and gets the rules again at the next sync |
| A new configuration is invalid | The running one stays in use |

## Deployment patterns

**A sidecar that writes a file** suits several replicas behind a load balancer.
Each redirector watches a file that its own `redirector-sync` replaces
(`output.file`), so no replica is missed and rules survive a container restart.

**A central redirector-sync that pushes** needs every instance listed in
`targets`. Do not use the address of a load balancer or a Kubernetes Service: a
push reaches only one of the instances behind it.

**GitOps**: keep the rules in the repository that deploys the redirector, for
example in the values of the Helm chart. `redirector-sync` is not needed then,
other than for linting in CI.
