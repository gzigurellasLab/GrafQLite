# GrafQLite determinism contract

GrafQLite treats repeatability as a product guarantee for the embedded API.
For a fixed committed snapshot, query text, parameters, and database
configuration, repeated executions return equal values in equal row order.
This includes the natural scan order of supported queries that do not contain
`ORDER BY`; callers that need Neo4j's explicit ordering semantics should still
use `ORDER BY`.

The guarantee applies to supported scalar, nested list/map, temporal, spatial,
node, relationship, and path result values. Entity IDs remain implementation
details and are not part of cross-engine differential equality.

The blocking regression `TestRepeatedOrderedQueryResultsAreDeterministic`
checks 4096 rows with nested lists across repeated execution and reopen, then
checks the same fixture without `ORDER BY`. Storage mutation encoders and
backup archives have separate byte-level determinism tests.

This is intentionally stronger than the Cypher language requirement that
leaves unordered row order unspecified. It is a GrafQLite product contract;
it must not be reported as Neo4j ordering parity when comparing unordered
queries.
