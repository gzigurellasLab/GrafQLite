# Local tools

The `tools/` tree contains developer-facing entry points that compose existing
commands. They are not independent CI gates; blocking checks remain under
`tests/gates/` and are wired explicitly in `.github/workflows/ci.yml`.

For a new checkout, run `./tools/doctor.sh` to inspect prerequisites and
`./tools/bootstrap.sh` to install locked frontend dependencies, build the
embedded web assets, and create `bin/gql`. `./tools/build.sh` only rebuilds the
CLI and creates its output directory automatically. To install the CLI for the
current user or all OS users, use `./tools/install.sh` or
`sudo ./tools/install.sh --prefix /usr/local/bin`.

The exact Neo4j example dump archives can be downloaded with
`tools/examples/download-official.sh`.

`tools/examples/run-official-browser.py` converts one official dump into a
GrafQLite database and serves it in the local web editor.

- `tools/tck/run.sh` runs the openCypher TCK command.
- `tools/benchmarks/run.sh` runs the reproducible performance gate.
- `tools/release/preflight.sh` runs the local release preflight.
- `tools/release/build.sh` builds the files of a release without publishing.
- `tools/release/smoke.sh` checks the archive for the current machine.
- `tools/release/require-gate.sh` checks that a commit may be released.
