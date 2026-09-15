# Official Neo4j example data

This directory contains the official Neo4j example sources, not reduced or
re-created fixtures. The vendored Cypher files are copied from the upstream
repositories listed below and retain their original statements and data model.

| Dataset | Official source | Local asset |
| --- | --- | --- |
| Movies | [neo4j-graph-examples/movies](https://github.com/neo4j-graph-examples/movies) | [movies.cypher](neo4j/movies.cypher) |
| Northwind | [neo4j-graph-examples/northwind](https://github.com/neo4j-graph-examples/northwind) | [northwind.cypher](neo4j/northwind.cypher) |
| StackOverflow | [neo4j-graph-examples/stackoverflow](https://github.com/neo4j-graph-examples/stackoverflow) | official dump via downloader |
| Recommendations | [neo4j-graph-examples/recommendations](https://github.com/neo4j-graph-examples/recommendations) | official dump via downloader |
| FinCEN | [neo4j-graph-examples/fincen](https://github.com/neo4j-graph-examples/fincen) | official dump via downloader |
| POLE | [neo4j-graph-examples/pole](https://github.com/neo4j-graph-examples/pole) | official dump via downloader |
| Twitter v2 | [neo4j-graph-examples/twitter-v2](https://github.com/neo4j-graph-examples/twitter-v2) | official dump via downloader |

The upstream repositories do not all publish a Cypher seed script. For those
datasets, the Neo4j dump is the canonical source and must be loaded by
Neo4j's neo4j-admin database load. GrafQLite's differential harness can then
mirror the loaded graph through Bolt; a Neo4j store dump is not a GrafQLite
native database file.

## Get the exact Neo4j 5 dumps

Use the downloader to retrieve the exact versioned dump archives from the
official repositories:

~~~sh
tools/examples/download-official.sh /tmp/neo4j-examples
~~~

To fetch only selected datasets:

~~~sh
tools/examples/download-official.sh /tmp/neo4j-examples movies recommendations
~~~

The downloaded files are intentionally kept outside the repository. The
script prints the source URL for every archive.

## Pre-converted GrafQLite databases

The complete converted databases are checked in under
examples/neo4j/converted/. The largest is Recommendations.

Start it directly in the GrafQLite web editor with:

~~~sh
go run ./cmd/graphdb serve examples/neo4j/converted/recommendations.db --web --web-port 18080
~~~

Then open http://127.0.0.1:18080.

## Convert an official dump for GrafQLite

GrafQLite cannot open a Neo4j store dump directly. The browser runner uses a
temporary Neo4j container only as a decoder, imports the complete graph over
Bolt into a GrafQLite database, and then serves that converted database in the
GrafQLite web editor:

~~~sh
python3 -m venv /tmp/grafqlite-neo4j-venv && /tmp/grafqlite-neo4j-venv/bin/pip install --quiet neo4j && /tmp/grafqlite-neo4j-venv/bin/python tools/examples/run-official-browser.py recommendations
~~~

Open the printed local URL, usually http://127.0.0.1:8080. This requires
Docker and the Python neo4j driver. Stop it with Ctrl-C.

To materialize every supported official dump as a native GrafQLite database,
run the same command with --convert-only for each dataset and store the
results under examples/neo4j/converted/.

## Load the vendored Cypher scripts

The Movies and Northwind files are the upstream scripts verbatim. They contain
multiple statements, constraints, and MERGE operations, so use a
multi-statement Cypher client such as Neo4j cypher-shell for the original
behavior. GrafQLite's CLI currently accepts one statement per invocation; the
official files are retained for source fidelity rather than rewritten into a
different seed format.

For the full official dataset inventory, see [Neo4j's example datasets documentation](https://neo4j.com/docs/getting-started/appendix/example-data/).
