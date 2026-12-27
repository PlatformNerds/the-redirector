# Security

## Reporting a vulnerability

Please do not open a public issue. Use
[private vulnerability reporting](https://github.com/PlatformNerds/the-redirector/security/advisories/new)
on GitHub, and include the version, the configuration that is needed, and how to
reproduce the problem.

## Supported versions

| Version | Security fixes |
|---------|----------------|
| 1.x | yes |
| 0.x | no; upgrade to 1.x |

## What to expect from the design

- **Redirects.** Input from a request cannot change the scheme or host of a
  destination, or leave its configured path.
- **Management API.** It listens on loopback unless authentication is enabled or
  `server.insecure_management` is set. Without authentication it only answers requests
  for `localhost` or a loopback address, so that web pages cannot use DNS rebinding.
  Whoever has the `write` permission decides
  where visitors are sent, so treat such keys like deployment credentials.
- **Sources.** Whoever can write to a source of `redirector-sync` can define
  redirects, within `allowed_paths` if set. They cannot change other settings of the
  redirector or read environment variables.
- **Local configuration** is trusted.
- **Webhooks** are refused without a valid signature or token.

Not covered: TLS, which a proxy in front has to provide, and large denial-of-service
attacks. The host allowlist and rate limits only make small ones cheaper.

## Operating it safely

- Keep keys in the environment or a Secret and refer to them as `${NAME}`.
- Give each client its own API key with only the permissions it needs.
- List only proxies that you run in `server.trusted_proxies`.
- Do not list proxies, or machines on which people browse the web, in `auth.allow_ips`.
- Set `issuer` and `audience` for JWT.
- Traffic between `redirector-sync` and a redirector is plain HTTP. Use a private
  network, or a proxy with TLS.
