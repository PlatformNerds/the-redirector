# Roadmap

What is planned but does not exist yet. See [CHANGELOG.md](CHANGELOG.md) for
what has been released.

## Planned

- Replace `gopkg.in/yaml.v3`, which is no longer maintained
- Move the TUI to bubbletea v2
- Keep pushed rules across restarts of the redirector
- Matching on headers or the user agent (`match.conditions` is rejected today)

## Under consideration

- Multi-tenancy: rule sets, metrics and limits per tenant
- A limit on redirect hops at run time, in addition to lint's loop detection
- Validating a configuration through the management API without applying it
- Weighted destinations for A/B tests
