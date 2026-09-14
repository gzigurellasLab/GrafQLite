# Local tools

The `tools/` tree contains developer-facing entry points that compose existing
commands. They are not independent CI gates; blocking checks remain under
`tests/gates/` and are wired explicitly in `.github/workflows/ci.yml`.

- `tools/tck/run.sh` runs the openCypher TCK command.
- `tools/benchmarks/run.sh` runs the reproducible performance gate.
- `tools/release/preflight.sh` runs the local release preflight.
