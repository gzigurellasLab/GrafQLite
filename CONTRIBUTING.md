# Contributing to GrafQLite

## Before you start

Read the [developer guide](docs/README.md) and the [compatibility gap
matrix](docs/compatibility/gap-matrix.md). Compatibility claims require both
tests and evidence; do not silently turn a partial or extension behavior into
a supported guarantee.

## Local setup

Install Go 1.26.6 or newer. If you change the browser editor, install Node.js
and rebuild its tracked assets:

```sh
npm ci --prefix webapp
npm run build --prefix webapp
```

## Verification

Run the relevant checks before opening a pull request:

```sh
./check.sh fast
./check.sh full
```

Changes to persistence, protocol behavior, compatibility, security, or release
gates should also run the focused gate(s) under `tests/gates/`. Neo4j
differential and openCypher TCK checks are documented in `docs/README.md` and
may require Docker or external fixtures.

## Pull requests

- Keep changes focused and explain user-visible behavior.
- Add regression tests for bugs and compatibility changes.
- Update the relevant contract or README when behavior or workflow changes.
- Keep generated web assets in sync with `webapp/src`.
- Do not commit credentials, local databases, dependency directories, or
  generated dump archives.

Use clear imperative commit subjects. Reviewers should be able to reproduce
the stated verification from the commands and evidence in the pull request.
