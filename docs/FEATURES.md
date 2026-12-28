# Features

| Feature | Details |
|---------|---------|
| Match types | Exact, prefix, regex with captures, glob; by host; with priorities. [RULE_TYPES.md](RULE_TYPES.md) |
| Responses | Any status from 200 to 599, with body and headers |
| Rule formats | YAML, one-line short form, CSV; split over several files |
| Hot reload | On file changes (including Kubernetes ConfigMaps), `SIGHUP` or an API call |
| Sources | Files, HTTP, GitHub, GitLab, S3, GCS, Azure Blob, Parameter Store, Secrets Manager, Consul, etcd. [SYNCER.md](SYNCER.md) |
| Several teams | Merging with prefixes, allowed paths and conflict handling |
| Linting | Loops, shadowed and overlapping rules, greedy patterns, conflicts between teams |
| Versions | The last 10 configurations, rollback and an audit log, in memory. [MANAGEMENT_API.md](MANAGEMENT_API.md) |
| Protection | Host allowlist, rate limits globally, per client and per path |
| Access | API keys, JWT and IP allowlist, with permissions |
| Observability | Prometheus metrics, OpenTelemetry traces, JSON logs with rotation, live terminal view. [TUI.md](TUI.md) |

## Not supported

- Conditions on headers, cookies or the user agent
- Terminating TLS; put a load balancer or proxy in front
- Editing single rules through the API; push the whole rule set
- Keeping pushed rules across a restart

Plans are in the [roadmap](../ROADMAP.md).
