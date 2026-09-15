# GrafQLite

GrafQLite is a compact Go graph database with an embedded API, a Bolt endpoint,
and a Neo4j-oriented compatibility surface.

The detailed product, operations, compatibility, performance, and release
notes live in [docs/README.md](docs/README.md). Normative contracts are under
[docs/compatibility/](docs/compatibility/); review history is under
[docs/reviews/](docs/reviews/); and archived CI evidence is under
[docs/releases/](docs/releases/).

## Quick checks

```sh
./check.sh fast
./check.sh full
./check.sh release
```

The GitHub Actions workflow remains at
[.github/workflows/ci.yml](.github/workflows/ci.yml). Test conventions and the
distinction between CI gates, differential tests, fixtures, local tools, and
bootstrap scripts are documented in [docs/README.md](docs/README.md).

## Pi memory package

The [pi/](pi/) directory contains the first-class Pi package for using
GrafQLite as persistent agent memory. See [pi/README.md](pi/README.md) for
installation, configuration, and the `memory_remember`, `memory_recall`, and
`memory_query` tools.

## Example graphs

Official Neo4j example sources and dump-download tooling are available in
[examples/](examples/). See the instructions in
[examples/README.md](examples/README.md).
