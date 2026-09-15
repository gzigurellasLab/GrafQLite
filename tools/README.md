# Local tools

The `tools/` tree contains developer-facing entry points that compose existing
commands. They are not independent CI gates; blocking checks remain under
`tests/gates/` and are wired explicitly in `.github/workflows/ci.yml`.

The exact Neo4j example dump archives can be downloaded with
`tools/examples/download-official.sh`.

`tools/examples/run-official-browser.py` converts one official dump into a
GrafQLite database and serves it in the local web editor.

- `tools/tck/run.sh` runs the openCypher TCK command.
- `tools/benchmarks/run.sh` runs the reproducible performance gate.
- `tools/release/preflight.sh` runs the local release preflight.
