# Contributing to GrafQLite

GrafQLite has several fairly independent contribution areas. Start with the
path that matches your change; you do not need to understand the whole
database before working on one of them.

## Choose your contribution path

| If you want to... | Start here | Read first | Verify with |
| --- | --- | --- | --- |
| Improve the web editor | `webapp/` | [serving and web editor guide](docs/serving.md) | `./check.sh frontend` |
| Change the Go engine, Cypher, storage, or transactions | `internal/`, `pkg/` | [developer guide](docs/README.md), relevant operation contract | `./check.sh backend` |
| Change the CLI, server, Bolt, or MCP integrations | `cmd/`, `internal/webserver/`, `internal/bolt*`, `internal/mcpserver/` | [getting started](docs/getting-started.md), [serving guide](docs/serving.md), [MCP guide](docs/integrations/mcp.md) | `./check.sh backend` plus the focused smoke test |
| Add compatibility or interoperability coverage | `tests/differential/`, `tests/interop/`, `cmd/tck`, `tools/tck/` | [compatibility gap matrix](docs/compatibility/gap-matrix.md) | focused gate, differential test, or TCK |
| Improve durability, security, performance, or release checks | `tests/gates/`, `tools/` | [release-readiness contract](docs/compatibility/release-readiness.md) | the affected gate and, when appropriate, `./check.sh release` |
| Improve documentation or developer tooling | `docs/`, `tools/`, root Markdown files | [developer guide](docs/README.md) | documentation checks plus the affected local check |

The sections below describe the minimum setup for each path.

## Before you start

For a full development checkout, use:

```sh
./tools/doctor.sh
./tools/bootstrap.sh
```

The full repository setup uses Go 1.26.12 or newer and Node.js 22.12.0+, 24.x,
or 26+ (the versions supported by Vitest 5).
You only need the toolchain required by your contribution:

- Web editor-only work normally needs Node.js and the locked dependencies in
  `webapp/`. From the repository root, install only those dependencies with
  `npm ci --prefix webapp --ignore-scripts`. You do not need to study the Go
  engine first.
- Go engine, CLI, server, protocol, and storage work needs Go.
- Integration, browser, compatibility, and release checks may also need Node,
  Docker, Chromium, or external fixtures; the relevant path below calls this
  out.

For binary installation rather than development, use the [installation
runbook](AGENTS.install.md).

## Web editor contributions

The React/TypeScript editor lives in `webapp/`. Its bundled assets are emitted
into `internal/webserver/static/` and embedded by the Go server.

For a UI-only change:

```sh
npm run check --prefix webapp
npm run build --prefix webapp
```

For the repository's frontend verification, including asset freshness:

```sh
./check.sh frontend
```

For browser smoke tests, install Chromium once and run:

```sh
npx --prefix webapp playwright install chromium
./check.sh frontend-e2e
```

If you need to exercise the editor against a real database, start the server
with `gql serve PATH --web` and open `http://127.0.0.1:8080`. See the [serving
guide](docs/serving.md). Commit regenerated files under
`internal/webserver/static/` when the source change updates them.

## Go engine and backend contributions

Use this path for changes to Cypher execution, graph state, transactions,
storage, WAL/recovery, the public Go SDK, or backend services.

Run the focused package tests while iterating, then the backend suite:

```sh
go test ./internal/your/package/...
./check.sh backend
```

Changes involving persistence, concurrency, protocol behavior, security, or
compatibility should also run the relevant gate under `tests/gates/`. The
[durability contracts](docs/operations/durability-contract.md) and
[compatibility matrix](docs/compatibility/gap-matrix.md) explain which behavior
is part of the product contract.

## CLI, server, Bolt, and MCP contributions

Use the same Go setup as backend work, but begin with the user-facing or
protocol documentation for the surface being changed:

- CLI and database workflows: [getting started](docs/getting-started.md) and
  [CLI reference](docs/cli.md)
- HTTP/web and Bolt serving: [serving guide](docs/serving.md)
- MCP behavior: [MCP integration guide](docs/integrations/mcp.md)

Run `./check.sh backend` and the focused smoke or interoperability test. For
changes that alter a protocol or compatibility claim, include a regression
test and update the relevant compatibility documentation.

## Compatibility, interoperability, and release checks

Compatibility work needs more than a local unit test. Keep the relevant
contract and evidence together:

- Differential checks compare GrafQLite with the supported Neo4j Community
  matrix and may require Docker.
- The openCypher TCK requires a checked-out feature directory:

  ```sh
  TCK_FEATURES=/path/to/opencypher/tck/features TCK_STRICT=1 ./check.sh tck
  ```

- Persistence, security, fuzz, performance, and compatibility gates live under
  `tests/gates/`.
- `./check.sh release` is a local preflight. The CI Neo4j matrix and strict TCK
  remain required for release readiness.

Do not turn a `PARTIAL`, `EXTENSION`, or known compatibility gap into a
`SUPPORTED` claim without the tests and documentation required by the
[compatibility gap matrix](docs/compatibility/gap-matrix.md).

## Documentation and tooling contributions

Documentation-only changes usually do not require the Go or Node toolchains.
Keep user-facing instructions in the relevant guide and developer contracts in
`docs/compatibility/` or `docs/operations/`. Completed review records belong in
`docs/reviews/`; unresolved findings belong in the issue or pull-request
workflow, not in the review archive.

For tooling or CI changes, run the narrowest affected command and inspect the
workflow locally when possible. Do not commit credentials, local databases,
dependency directories, generated dump archives, or unrelated generated
output.

## General verification

When the change crosses multiple areas, use the aggregate checks:

```sh
./check.sh fast       # quick repository checks
./check.sh full       # race-enabled repository checks
./check.sh static     # formatting, assets, build, and vet
```

Run only the checks relevant to the change while iterating, but report the
commands you ran in the pull request. Reviewers should be able to reproduce
the stated verification.

## Branches

The project follows git-flow. `master` holds released code and `develop` holds
the work for the next release.

| Branch | Starts from | Pull request into | Use for |
| --- | --- | --- | --- |
| `feature/<name>` | `develop` | `develop` | features, documentation, tooling, and refactoring |
| `bugfix/<name>` | `develop` | `develop` | fixes for unreleased code |
| `release/<version>` | `develop` | `master`, then back into `develop` | release preparation, such as `release/1.0.0` |
| `hotfix/<version>` | `master` | `master`, then back into `develop` | urgent fixes to a released version |

Name a branch in plain words, so that a reader can tell what it changes without
opening it. Use lowercase words separated by hyphens, for example
`bugfix/removed-database-option-stays-visible`. Do not use generated names,
session identifiers, or a bare issue number.

## Releases

1. On `release/<version>`, rename the `Unreleased` section of `CHANGELOG.md` to
   `## <version> - <date>`, for example `## 0.1.0 - 2027-01-15`. It becomes the
   release notes. Add a new empty `Unreleased` section above it.
2. Check the files with
   `./tools/release/build.sh <version> <empty directory>`. This publishes
   nothing.
3. Merge the branch into `master` and wait for its CI to pass.
4. Tag that commit on `master` as `v<version>` and push the tag.

The release workflow then builds the binaries, runs them on x86-64 and ARM64,
and publishes them. It refuses if the commit is not on `master` or the release
gate has not passed for it. If the tag was pushed too early, rerun the failed
job after CI passes. Versions with a suffix, such as `0.2.0-rc.1`, become
pre-releases.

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

- Make each pull request as small as it can be while still passing its checks on
  its own: one bug, one feature, or one documentation topic. Split unrelated
  changes, even small ones, into separate pull requests.
- Give the pull request a Conventional Commit title, because it becomes the
  commit subject when the pull request is squashed.
- Link the issue it resolves. GitHub closes issues automatically only for merges
  into the default branch, so close the issue by hand after merging into
  `develop`.
- Explain user-visible behavior.
- Add regression tests for bugs and compatibility changes.
- Update the relevant contract or README when behavior or workflow changes.
- Keep generated web assets in sync with `webapp/src`.
- Explain any unavailable external dependency or CI-only verification.
