# The Redirector

> A vanity URL redirect service built in Go

## Why

Managing redirects at scale tends to end up in tools made for something else:

- **nginx**: complex syntax, and configuration that is hard to distribute
- **AWS S3 redirects**: limited to 50 routing rules, without regular expressions
- **Lambda@Edge**: cold starts and a complex deployment

The Redirector does only this job. Teams own their rules in a repository or
bucket, and changes take effect without a restart.

## Principles

- **Fast and predictable.** Requests are answered from memory. Fetching
  configuration is the job of another process.
- **Safe by default.** Request input cannot change where a redirect leads. The
  management API is local until authentication is set up. Invalid configuration
  is refused, and unknown settings are errors.
- **Any response.** Not just redirects: 404 for bots, 410 for removed pages, 503
  during maintenance.

## Goals

These are goals, not measurements. [PERFORMANCE.md](docs/PERFORMANCE.md)
explains how to measure on your own hardware.

- Latency below 1 ms at the 99th percentile
- More than 100,000 requests per second per instance for exact matches

Exact rules are looked up in a map, whatever their number. Prefix, regex and
glob rules are compared one by one, so prefer exact rules for large sets.

## More

- [Features](docs/FEATURES.md) and what is not supported
- [Architecture](docs/ARCHITECTURE.md)
- [Configuration](docs/CONFIGURATION.md)
- [Roadmap](ROADMAP.md)
