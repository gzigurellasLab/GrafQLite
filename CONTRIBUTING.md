# Contributing to GrafQLite

## Before you start

Read the [developer guide](docs/README.md) and the [compatibility gap
matrix](docs/compatibility/gap-matrix.md). Compatibility claims require both
tests and evidence; do not silently turn a partial or extension behavior into
a supported guarantee.

For binary installation, use the repository [installation runbook](AGENTS.install.md).
For a development checkout, use `./tools/bootstrap.sh` as described below.

## Local setup

Install Go 1.26.6 or newer and Node.js 22 or newer. The shared checks install
the locked frontend dependencies when needed:

```sh
./tools/doctor.sh
./tools/bootstrap.sh
```

## Verification

Run the relevant checks before opening a pull request:

```sh
./check.sh fast
./check.sh full
./check.sh backend
./check.sh frontend
./check.sh frontend-e2e
./check.sh static
```

Changes to persistence, protocol behavior, compatibility, security, or release
gates should also run the focused gate(s) under `tests/gates/`. Neo4j
differential and openCypher TCK checks are documented in `docs/README.md` and
may require Docker or external fixtures.

## Commits

Use a Conventional Commit subject in the form:

```text
type(scope): imperative summary
```

Use the type that best describes the change, such as `feat`, `fix`, `docs`,
`refactor`, `test`, `chore`, or `ci`. Keep the summary concise, lowercase
after the colon, and focused on one logical change. A scope is optional; use it
when it makes the affected area clearer, for example `docs(reviews): ...`.

## Pull requests

- Keep changes focused and explain user-visible behavior.
- Add regression tests for bugs and compatibility changes.
- Update the relevant contract or README when behavior or workflow changes.
- Keep generated web assets in sync with `webapp/src`.
- Browser smoke tests require Chromium, installable with
  `npx --prefix webapp playwright install chromium`.
- Do not commit credentials, local databases, dependency directories, or
  generated dump archives.

Reviewers should be able to reproduce the stated verification from the
commands and evidence in the pull request.
