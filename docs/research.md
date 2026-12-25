# Research notes and references

This page records the research that informs GrafQLite and its use as agent
memory. The references are deliberately separated from the root README:
they explain design context and current gaps, but they are not compatibility
claims or a promise that every idea in a cited work is implemented here.

## Current positioning

GrafQLite currently combines an embedded property graph, an openCypher query
engine, durable storage, native node vectors, and approximate vector search.
Agents use that substrate as durable memory through the
[MCP server](integrations/mcp.md).

The closest architectural reference is **AkasicDB**: it describes a unified
execution model for vector similarity, graph traversal, and relational
filtering in an Omni-RAG system. GrafQLite shares the goal of keeping graph
and vector data behind one local database surface, but it is not yet an
AkasicDB-equivalent system. In particular, the current implementation does
not provide:

- a relational engine or SQL/PGQ execution layer alongside the graph store;
- a single planner/operator pipeline that combines traversal, vector search,
  relational predicates, and global top-k;
- an embedding-based RAG pipeline with document chunks, entity extraction,
  answer generation, and retrieval evidence;
- the multiple vector index families and dedicated stores described by
  AkasicDB.

The references below should therefore be read as architecture, implementation,
and related-work context rather than as claims of feature parity.

## Core architecture and query semantics

### AkasicDB

Geonho Lee, Jeongho Park, Donghyoung Han, and Min-Soo Kim, “AkasicDB:
Demonstrating Omni RAG with a Unified Vector-Graph-Relational DBMS,” *SIGMOD
Companion ’26*, 2026.

- Paper: <https://arxiv.org/abs/2608.09214>
- DOI: <https://doi.org/10.1145/3788853.3801609>

This is the primary architectural reference for the project’s longer-term
direction. It motivates combining vector retrieval, graph relationships, and
structured predicates in one execution framework. GrafQLite currently
implements the graph/vector substrate, while unified cross-modal planning and
full Omni-RAG remain future work.

```bibtex
@inproceedings{lee2026akasicdb,
  author    = {Lee, Geonho and Park, Jeongho and Han, Donghyoung and Kim, Min-Soo},
  title     = {AkasicDB: Demonstrating Omni RAG with a Unified Vector-Graph-Relational DBMS},
  booktitle = {Companion of the International Conference on Management of Data},
  series    = {SIGMOD Companion '26},
  year      = {2026},
  pages     = {70--73},
  doi       = {10.1145/3788853.3801609},
  url       = {https://arxiv.org/abs/2608.09214}
}
```

### openCypher semantics

“[Formalising openCypher Graph Queries in Relational Algebra](https://arxiv.org/abs/1705.02844)”
provides the formal query-semantics context for the parser, evaluator, and
compatibility work. It is especially relevant to the declared openCypher
subset and the differential/TCK tests; it does not imply full openCypher
parity.

## Vector search and indexing

“[Lucene for Approximate Nearest-Neighbors Search on Arbitrary Dense Vectors](https://arxiv.org/abs/1910.10208)”
is the closest reference for the ANN/HNSW direction used by the vector index.
It belongs in the vector-search documentation because GrafQLite persists
vector data and maintains a rebuildable HNSW topology.

“[Similarity Search in the Blink of an Eye with Compressed Indices](https://arxiv.org/abs/2304.04759)”
is relevant to the repository’s vector-quantization work. It should be read as
implementation context for compressed vector indexes, not as evidence that
GrafQLite implements every index or compression method described in the paper.

## Agent memory and retrieval

The `gql mcp` server does not prescribe a retrieval pipeline: the agent chooses
its own Cypher queries, such as full-text search, graph traversal, or substring
matching. The following references explain possible directions without
overstating the current implementation.

- “[RepoGraph](https://arxiv.org/abs/2410.14684)” — dependency-graph retrieval
  for repository-level coding agents.
- “[Keyword Search is All You Need](https://arxiv.org/abs/2602.23368)” — a
  lexical/agentic retrieval direction that is closer to full-text and
  substring queries than an embedding-first design.
- “[Context Selection for Repository-Level Code Generation](https://arxiv.org/abs/2503.20589)”
  — evidence for selecting structural context such as signatures and API
  contracts rather than indiscriminately retrieving similar text.

Agent-runtime context also includes “[Honey, I Shrunk the Coding Agent](https://open.substack.com/pub/itayinbarr/p/honey-i-shrunk-the-coding-agent)”.
It discusses scaffold/model fit, local models, benchmark work, and KV-cache
constraints. It is a useful agent-runtime reference, but it is not a core
GrafQLite database or memory-system paper.

## Visual graph tooling

“[VisualNeo: Bridging the Gap between Visual Query Interfaces and Graph Query Engines](https://arxiv.org/abs/2604.25283)”
is relevant to the bundled browser graph editor and its goal of making graph
inspection and query composition accessible through a visual interface. The
current editor is a local graph explorer/editor; it is not a claim to
implement VisualNeo’s complete visual-query model.

## Related work, not foundational dependencies

“[Evaluating Graph Retrieval-Augmented Generation with Neo4j and FAISS](https://kth.diva-portal.org/smash/record.jsf?pid=diva2%3A1986682)”
is useful comparative material for hybrid graph/vector retrieval. It is a
technical thesis rather than a foundational peer-reviewed dependency, so it is
listed here as related work rather than used to justify core storage behavior.

## What is intentionally not cited here yet

Neural recurrent-memory papers, KV-cache quantization papers, and full
GraphRAG frameworks are not cited as GrafQLite foundations at this stage.
They may become relevant if the repository adds model-side memory, embedding
generation, document chunking, or answer-generation orchestration.
