# Legal and Compatibility Notice

_Last reviewed: 24 September 2026_

This document describes the legal and provenance position of GrafQLite. It is
not legal advice, does not create a licence or warranty, and cannot replace
review by qualified counsel in the relevant jurisdiction.

## Project origin and purpose

GrafQLite was conceived as an embedded, local-first property-graph database
with a similar adoption profile to SQLite: a compact database that can live
inside an application without requiring a separate database service.

The project adopted compatibility with openCypher and selected public graph
database behaviours to reduce adoption friction and support interoperability.
That choice concerns a query language and compatibility surface; it does not
make GrafQLite a fork, port, or official implementation of Neo4j.

## Independent implementation

The GrafQLite engine and its extensions are independently developed in Go.
GrafQLite is not a translation, conversion, or port of Neo4j source code.

Compatibility work may be informed by:

- public openCypher specifications and conformance material;
- publicly available product documentation;
- publicly observable input/output behaviour used for interoperability testing;
- generally known graph-database concepts, interfaces, and software functionality;
- behaviour descriptions written by observers who may read the public Neo4j
  Community source code, as described below;
- the project's own requirements, design decisions, tests, and implementation
  history.

People and agents who implement GrafQLite do not read Neo4j source code. Separate
observers may read the public Community source and write descriptions of its
behaviour that contain no Neo4j code. Nobody decompiles, disassembles, or reads
the memory of Neo4j Enterprise. The full rules are in
[ADR 0002](docs/adr/0002-clean-room-with-separate-observers.md).

Where GrafQLite exposes functionality that resembles a feature associated with
Neo4j Community or Enterprise, that resemblance is the result of a good-faith,
best-effort compatibility and interoperability effort and is not a
representation that GrafQLite contains,
derives from, or reproduces Neo4j's implementation. Features that are not part
of openCypher or Community compatibility may be GrafQLite-specific extensions.

The repository history records the project's incremental development, including
its parser, execution engine, storage, protocol, testing, and compatibility
work. The history is evidence of development provenance, not a legal
certification or a determination that every possible claim has been excluded.

## Copyright and interoperability principles

Copyright generally protects original expression, including protectable
software code and expressive documentation. It does not, merely by describing
or implementing them, give a monopoly over ideas, procedures, processes,
systems, methods of operation, programming-language functionality, or other
unprotectable elements. The exact boundary is jurisdiction- and fact-specific.

The following authorities are relevant to the project's compatibility analysis:

- In *SAS Institute Inc. v. World Programming Ltd.*, Case C-406/10, the Court
  of Justice of the European Union held that software functionality, the
  programming language, and data-file formats used to exploit program
  functions are not, as such, forms of expression protected by the EU software
  copyright regime. This supports GrafQLite's independent implementation of
  documented syntax, functionality, and interoperability behaviour. The
  decision does not authorize copying expressive code or documentation, which
  GrafQLite treats as a separate issue. The final judgment is the controlling
  authority; the linked Advocate General's Opinion is included as background:
  [final judgment](https://eur-lex.europa.eu/legal-content/EN/TXT/?uri=CELEX:62010CJ0406)
  and [Advocate General's Opinion](https://eur-lex.europa.eu/legal-content/IT/TXT/HTML/?uri=CELEX:62010CC0406).

- In *Google LLC v. Oracle America, Inc.*, 593 U.S. 1 (2021), the United States
  Supreme Court held that the particular copying of Java API declaring code and
  organization at issue was fair use. The Court expressly assumed, without
  deciding, that the copied API material could be copyrighted. The decision is
  therefore relevant to context-specific compatibility and reimplementation
  analysis, but it is not a blanket ruling that every API, syntax, or software
  interface may be copied:
  [Supreme Court opinion](https://www.supremecourt.gov/opinions/20pdf/593us1r26_f29g.pdf).

These authorities inform GrafQLite's compatibility approach. The project is
developed around independent implementation, public technical information,
interoperability needs, and applicable licence terms. Third-party materials
remain subject to their own rights and notices.

## Community and Enterprise distinction

Neo4j Community Edition and Neo4j Enterprise Edition are separate offerings
with separate licensing positions. Neo4j states that Community Edition is
licensed under GPLv3 and that Enterprise Edition contains additional
closed-source components requiring a commercial licence:
[Neo4j repository licensing information](https://github.com/neo4j/neo4j#licensing).

GrafQLite does not include Neo4j Community or Enterprise source code and is not
distributed as a Neo4j derivative or official edition. A functional similarity
to a Community or Enterprise capability does not change GrafQLite's independent
implementation status.

Third-party software and materials remain subject to their own licences. The
MIT licence in [`LICENSE`](LICENSE) applies only to GrafQLite material covered
by that licence; it does not relicense third-party dependencies or assets.

## Third-party examples, datasets, and dependencies

The repository contains material that is intentionally separate from the
GrafQLite engine:

- `examples/neo4j/movies.cypher` and `examples/neo4j/northwind.cypher` are
  retained as upstream Neo4j example scripts and are identified as verbatim
  sources in [`examples/neo4j/SOURCES.md`](examples/neo4j/SOURCES.md).
- The Neo4j example datasets and converted databases under
  `examples/neo4j/converted/` are test and demonstration material whose
  upstream provenance and redistribution terms must be respected separately.
- The official Neo4j Go driver is an external dependency used for client and
  interoperability support. Its licence and notices remain applicable to that
  dependency; it is not GrafQLite engine code.
- `github.com/agentable/go-intl` is an MIT-licensed external dependency used
  for CLDR-backed temporal display names. Its generated CLDR data and all
  transitive dependency notices remain subject to their respective licences;
  distributors should preserve the dependency notices in accordance with those
  licences.

Users redistributing these assets or building a combined distribution must
review and preserve the applicable upstream licences, notices, attribution,
and terms. Nothing in this document grants rights to third-party materials.

## Names and trademarks

“Neo4j”, “Cypher”, “openCypher”, and other third-party names or marks belong to
their respective holders. GrafQLite uses such names descriptively to identify
compatibility, interoperability, examples, or technical references.

GrafQLite is not affiliated with, sponsored by, endorsed by, or officially
connected with Neo4j, Inc. or its affiliates. Compatibility references must not
be presented as an endorsement or certification.

## No legal or compatibility guarantee

This document records the project's current understanding and development
practices. It does not guarantee that GrafQLite is non-infringing, compatible
with every Neo4j release, or suitable for any particular deployment.

Before commercial distribution, redistribution of third-party assets, or a
material change to compatibility behaviour, the project should obtain a
jurisdiction-specific legal review and update its licence and provenance
records.
