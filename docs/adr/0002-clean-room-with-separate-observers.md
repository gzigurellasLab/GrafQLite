# Clean room with separate observers and implementers

Parity with Neo4j needs evidence from Neo4j itself, while GrafQLite must stay independent of its code. We split the work between two roles. **Observers** study Neo4j and write behaviour descriptions; **implementers** work only from those descriptions and public manuals. No person or agent session holds both roles for the same feature.

## What each role may use

| | Observer | Implementer |
| --- | --- | --- |
| Public manuals and openCypher material | yes | yes |
| External behaviour of Community and Enterprise: queries, results, errors, plans, and PROFILE | yes | only through descriptions and differential test results |
| Public Community source code (GPLv3) | yes | no |
| Enterprise binaries: decompiling, disassembling, or reading memory | no | no |

A behaviour description states inputs, outputs, and rules in the observer's own words. It contains no Neo4j code, pseudocode that follows its structure, internal names, or comments.

## Considered options

- One role using external behaviour only: simpler, but slower where behaviour is hard to infer from outside.
- Letting observers inspect Enterprise code in memory: rejected, because the licence probably forbids it and it would undermine the claim of independent implementation.

## Consequences

Enterprise comparisons run under a trial licence. Its terms must be checked before the first run, including whether results may be published.
