# GitHub Integration Guide

This guide covers setting up GitHub as a configuration source for The Redirector using best practices including GitHub App authentication and release-based deployments.

## Overview

The GitHub integration allows you to:
- Store redirect configurations in a Git repository
- Use releases for production deployments
- Use branches for staging/development
- Update at once with webhooks
- Audit all configuration changes through Git history

## Architecture

```
┌─────────────────────────────────────────────────────────────────────┐
│                     GitHub Config Repository                        │
│                                                                     │
│   main branch ─────────────────────────────────────────────────────│
│     │                                                               │
│     ├─── config/                                                    │
│     │    ├── production.yaml    (production)                       │
│     │    └── staging.yaml       (staging)                          │
│     │                                                               │
│     └─── README.md                                                  │
│                                                                     │
│   Releases: v1.0.0, v1.1.0, v1.2.0 (production deploys)           │
│   Pre-releases: v1.3.0-rc.1 (staging deploys)                      │
└─────────────────────────────────────────────────────────────────────┘
                              │
                              │ Webhook Events
                              │ (release.published, push)
                              ▼
┌─────────────────────────────────────────────────────────────────────┐
│                       redirector-sync                                │
│                                                                     │
│   ┌─────────────┐    ┌─────────────┐    ┌─────────────┐           │
│   │   GitHub    │───▶│  Validate   │───▶│    Push     │           │
│   │   Source    │    │   Config    │    │  to Nodes   │           │
│   └─────────────┘    └─────────────┘    └─────────────┘           │
│         │                                                          │
│         │ GitHub App Auth (JWT + Installation Token)               │
└─────────────────────────────────────────────────────────────────────┘
```

## Setting Up GitHub App Authentication

### Why GitHub App?

| Feature | Personal Token | GitHub App |
|---------|----------------|------------|
| Tied to user | Yes | No |
| Fine-grained permissions | Limited | Yes |
| Automatic token rotation | No | Yes |
| Audit trail | Limited | Full |
| Rate limits | Per user | Per app |
| Organization control | Limited | Full |

### Step 1: Create a GitHub App

1. Go to **Settings > Developer settings > GitHub Apps > New GitHub App**

2. Configure the app:
   ```
   App Name: redirector-sync
   Homepage URL: https://github.com/PlatformNerds/the-redirector
   Webhook URL: https://syncer.example.com/webhook
   Webhook Secret: <output of "openssl rand -hex 32">
   ```

3. Set permissions:
   ```yaml
   Repository permissions:
     Contents: Read-only          # Read config files
     Metadata: Read-only          # Required for API access

   Subscribe to events:
     - Push                        # Branch updates
     - Release                     # Release publications
     - Create                      # Tag creation
   ```

4. Generate a private key and save it securely

### Step 2: Install the App

1. Go to your GitHub App settings
2. Click **Install App**
3. Select the organization/account
4. Choose **Only select repositories**
5. Select your config repository

### Step 3: Note the IDs

After installation, note:
- **App ID**: Found on the App settings page
- **Installation ID**: Found in the URL after installing (e.g., `/installations/12345678`)

## Authentication Methods

### Method 1: Personal Access Token (PAT) - Simplest

Best for small teams or development environments.

```yaml
sources:
  - type: github
    config:
      repository: "my-org/redirect-config"
      path: "config/production.yaml"
      token: ${GITHUB_TOKEN}
```

### Method 2: GitHub App - Recommended for Production

Best for production. Tokens auto-rotate, permissions are fine-grained, and the App is not tied to a user.

```yaml
sources:
  - type: github
    config:
      repository: "my-org/redirect-config"
      path: "config/production.yaml"
      app:
        app_id: 123456
        installation_id: 12345678
        private_key_path: /secrets/github-app-key.pem
        # Or inline: private_key: ${GITHUB_APP_PRIVATE_KEY}
```

The provider handles the full GitHub App auth flow:
1. Loads the RSA private key (PKCS1 or PKCS8 PEM format)
2. Creates a JWT signed with RS256 (iss=AppID, 10min expiry)
3. Exchanges JWT for an installation access token via `POST /app/installations/{id}/access_tokens`
4. Caches the token and auto-refreshes 5 minutes before expiry

## Configuration

### redirector-sync Configuration

```yaml
# syncer.yaml
sources:
  - name: production
    type: github
    config:
      repository: "my-org/redirect-config"
      path: "config/production.yaml"
      strategy: release
      environment: production
      app:                              # or token: ${GITHUB_TOKEN}
        app_id: 123456
        installation_id: 12345678
        private_key_path: /secrets/github-app-key.pem

webhook:
  enabled: true
  port: 8082
  secret: ${GITHUB_WEBHOOK_SECRET}

targets:
  - name: redirector
    url: http://redirector:8081
    api_key: ${REDIRECTOR_API_KEY}
```

### Environment Variables

```bash
# For PAT auth
export GITHUB_TOKEN="ghp_xxxxxxxxxxxxxxxxxxxx"

# For GitHub App auth - private key as PEM string
export GITHUB_APP_PRIVATE_KEY="$(cat private-key.pem)"

# Webhook secret for validating payloads
export GITHUB_WEBHOOK_SECRET="$(openssl rand -hex 32)"

# API key with write permission on the redirector
export REDIRECTOR_API_KEY="..."
```

## Deployment Strategies

### Strategy 1: Release-Based (Recommended for Production)

Use the newest published GitHub Release.

```yaml
sources:
  - type: github
    config:
      repository: "my-org/redirect-config"
      path: "config/production.yaml"
      strategy: release
      environment: production  # Only non-prerelease releases
```

**Workflow:**
1. Merge PRs to `main`
2. Test changes in staging
3. Create a new release (e.g., `v1.2.0`)
4. Webhook triggers config deployment
5. Each redirector instance switches to the new rules at once

### Strategy 2: Branch-Based (For Staging/Development)

Deploy on every push to a branch.

```yaml
sources:
  - type: github
    config:
      repository: "my-org/redirect-config"
      path: "config/staging.yaml"
      strategy: branch
      environment: staging  # Maps to 'staging' branch
```

Or name the branch with `ref: my-branch`. Without `ref`, `environment` selects it:
| Environment | Branch |
|-------------|--------|
| production | main |
| staging | staging |
| development | develop |

### Strategy 3: Tag-Based with Pattern Matching

Use the newest tag that matches a glob pattern.

```yaml
sources:
  - type: github
    config:
      repository: "my-org/redirect-config"
      path: "config/production.yaml"
      strategy: tag
      tag_pattern: "v*"           # Only deploy on tags starting with "v"
```

**Pattern examples:**
| Pattern | Matches | Doesn't Match |
|---------|---------|---------------|
| `v*` | `v1.0.0`, `v2.0-rc1` | `release-1.0`, `latest` |
| `config-*` | `config-1.0`, `config-prod` | `v1.0`, `release` |
| `release-[0-9]*` | `release-1`, `release-23` | `release-beta` |

Without `tag_pattern`, the first tag that GitHub lists is used. With a pattern, only tags matching the glob are considered.

### Strategy 4: Pre-release (Staging with Releases)

Use GitHub pre-releases for staging.

```yaml
sources:
  - type: github
    config:
      repository: "my-org/redirect-config"
      path: "config/staging.yaml"
      strategy: release
      environment: staging  # Pre-releases only
```

### Strategy 5: Pinned Commit

```yaml
sources:
  - type: github
    config:
      repository: "my-org/redirect-config"
      path: "config/production.yaml"
      ref: 0123456789abcdef0123456789abcdef01234567   # the full SHA
```

A revision that does not exist is an error. The syncer never falls back to the
default branch.

## Config Repository Structure

### Recommended Structure

```
redirect-config/
├── README.md
├── CODEOWNERS                    # Require reviews
├── .github/
│   └── workflows/
│       └── validate.yaml         # CI validation
│
├── config/
│   ├── production.yaml
│   └── staging.yaml
```

### CODEOWNERS

```
# .github/CODEOWNERS
# Require platform team review for all config changes
* @my-org/platform-team

# Production requires additional approval
config/production.yaml @my-org/platform-leads
```

### CI Validation Workflow

```yaml
# .github/workflows/validate.yaml
name: Validate Config

on:
  pull_request:
    paths:
      - 'config/**'

jobs:
  validate:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v7

      - name: Validate configs
        run: |
          for config in config/*.yaml; do
            docker run --rm -v "$PWD:/work:ro" --entrypoint redirector-sync \
              ghcr.io/platformnerds/the-redirector:1.0.0 -lint -lint-config "/work/$config"
          done
```

## Webhook Setup

`redirector-sync` accepts webhooks at `POST /webhook`, on the port from the `webhook`
section. It checks the `X-Hub-Signature-256` header before anything else and answers
403 if the signature is missing or wrong.

Every authentic event except `ping` starts a sync of all sources. Which revision is
used depends on `strategy`, so a push does nothing if a source waits for releases.

GitHub gives up after 10 seconds and then shows a timeout, but the sync goes on.

## Release Workflow

### Creating a Release

```bash
# 1. Ensure main is up to date
git checkout main
git pull origin main

# 2. Create a tag
git tag -a v1.2.0 -m "Release v1.2.0: Add mobile redirect rules"

# 3. Push the tag
git push origin v1.2.0

# 4. Create release on GitHub (or use gh CLI)
gh release create v1.2.0 \
  --title "v1.2.0" \
  --notes "## Changes
- Added mobile redirect rules
- Fixed /api/v1 prefix matching"
```

### Automated Release Notes

```yaml
# .github/release.yml
changelog:
  categories:
    - title: New Rules
      labels:
        - new-rule
    - title: Modified Rules
      labels:
        - rule-change
    - title: Removed Rules
      labels:
        - rule-removal
```

## Rollback

### Using Releases

```bash
# Rollback to previous release
gh release delete v1.2.0  # Delete bad release
# Previous release (v1.1.0) will be detected as latest
```

### Using the Management API

For an immediate effect, roll back the redirectors, then correct the repository. The
next sync delivers what the repository has. See
[MANAGEMENT_API.md](MANAGEMENT_API.md#versions-and-rollback).

### Using Git

```bash
# Revert the config change
git revert HEAD
git push origin main

# Create a new release with the revert
gh release create v1.2.1 --notes "Rollback: Revert changes from v1.2.0"
```

## Monitoring

[SYNCER.md](SYNCER.md#monitoring) lists the metrics. An alert for failing syncs:

```yaml
groups:
  - name: redirector-sync
    rules:
      - alert: ConfigSyncFailed
        expr: redirector_sync_last_sync_success == 0 or redirector_sync_source_up == 0
        for: 10m
        labels:
          severity: warning
        annotations:
          summary: "Redirect rules are not up to date"
```

## Troubleshooting

### Enable Debug Logging

Set `log_level: debug` in `syncer.yaml`. Settings and fetched content are not logged,
because they can contain secrets.

### Common Errors

| Error | Cause | Fix |
|-------|-------|-----|
| `no suitable release found for environment production` | Default strategy is `release` but no GitHub Releases exist | Publish a release, or set `ref: <branch>` |
| `parsing config: validating config: no rules defined` | Fetched content is not valid redirect config YAML | Check that the file has a `rules:` section that is not empty |
| `getting auth token: PAT token is empty` | Token env var not set or empty | Verify `${GITHUB_TOKEN}` is exported in your environment |
| `GitHub API returned 404` | Repository, path, or ref not found | Check owner/repo, file path, and branch/tag name |
| `GitHub API returned 401` | Invalid or expired token | Regenerate PAT or check GitHub App private key |

## Security Best Practices

1. **Use GitHub App** - Never use personal access tokens in production
2. **Minimal permissions** - Only request `contents:read` and `metadata:read`
3. **Webhook secrets** - Use a random secret; without one the listener does not start
4. **Private key security** - Store in secrets manager, not in code
5. **Branch protection** - Require reviews for production config
6. **CODEOWNERS** - Enforce team ownership of config files
7. **Audit logging** - Git history provides full audit trail
