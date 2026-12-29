# Security policy

## Supported versions

Security fixes are developed against the current `master` branch. Older
versions are not guaranteed to receive security updates unless a release note
states otherwise.

## Reporting a vulnerability

Please do not disclose an exploitable vulnerability in a public issue. Use a
private [GitHub security advisory report](https://github.com/gzigurellasLab/GrafQLite/security/advisories/new)
when available. Include the affected commit or version, reproduction steps,
impact, and any suggested mitigation.

If private advisories are unavailable, contact the repository maintainer
privately through GitHub and avoid posting exploit details publicly until a fix
is available.

We will acknowledge valid reports, coordinate a fix and disclosure timeline,
and credit reporters who want attribution.

## Deployment note

The web editor has write access and is loopback-only by design. For a networked
Bolt endpoint, configure authentication and use TLS or a trusted private
network. See the [server documentation](docs/README.md#bolt-server).
