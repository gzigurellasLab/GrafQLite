package cypher

import (
	"fmt"
	"github.com/gzigurella/GrafQLite/internal/graph"
)

type Result struct {
	Columns []string
	Rows    [][]any
	RawRows [][]any
}

// WireRows returns typed rows when the projection retained them, otherwise the
// rendered rows. This lets Bolt preserve temporal/spatial values without
// changing CLI, MCP, or TCK output semantics.
func (r *Result) WireRows() [][]any {
	if len(r.RawRows) != 0 {
		return r.RawRows
	}
	return r.Rows
}

// RowCount returns the number of rows.
func (r *Result) RowCount() int { return len(r.Rows) }

// HasCreate reports whether the query mutates the graph.
func HasCreate(q *Query) bool { return HasWrite(q) }

// HasWrite reports whether any clause mutates the graph. A call to a registered write-mode
// procedure also counts as a write, so such calls execute against an atomic working copy that
// commits only on success (matching Neo4j's transactional CALL semantics).
func HasWrite(q *Query) bool {
	if hasWriteClauses(q.Clauses) {
		return true
	}
	return q.Union != nil && HasWrite(q.Union)
}

func hasWriteClauses(clauses []Clause) bool {
	for _, c := range clauses {
		switch cc := c.(type) {
		case CreateClause, MergeClause, SetClause, RemoveClause, DeleteClause, ForeachClause:
			return true
		case CallClause:
			if procedureIsWrite(cc.Proc) {
				return true
			}
		case SubqueryClause:
			if hasWriteClauses(cc.Clauses) {
				return true
			}
		}
	}
	return false
}

// Exec runs a parsed query against the graph g without parameters.
func Exec(g *graph.Graph, q *Query) (*Result, error) { return ExecParams(g, q, nil) }

// ExecParams runs a parsed query against g with parameters. Write queries
// execute atomically against a clone, so a failure leaves g unchanged.
func ExecParams(g *graph.Graph, q *Query, p Params) (*Result, error) {
	if err := AnalyzeQuery(q); err != nil {
		return nil, err
	}
	// Streaming full-scan aggregate fast path: for a single unanchored relationship MATCH followed by a pure-aggregate
	// RETURN (no group keys), stream every matching edge into one aggregate group instead of materializing all rows in
	// memory. This keeps intermediate memory O(1) so a billion-edge scan stays feasible and avoids any temp-table blowup.
	if res, ok, serr := streamFullScanAggregate(g, q, p); ok {
		return res, serr
	}
	target := g
	if HasWrite(q) {
		target = graph.Clone(g)
	}
	res, err := execOn(target, optimizeQuery(target, q), p)
	if err != nil {
		return nil, err
	}
	if target != g {
		graph.ReplaceInto(g, target)
	}
	return res, nil
}

func execOn(g *graph.Graph, q *Query, p Params) (*Result, error) {
	res, err := execClauses(g, q.Clauses, p)
	if err != nil {
		return nil, err
	}
	if q.Union != nil {
		right, err := execOn(g, q.Union, p)
		if err != nil {
			return nil, err
		}
		res, err = mergeUnion(res, right, q.UnionAll)
		if err != nil {
			return nil, err
		}
	}
	return res, nil
}

func mergeUnion(left, right *Result, all bool) (*Result, error) {
	if len(left.Columns) != len(right.Columns) {
		return nil, fmt.Errorf("cypher: UNION queries must return the same number of columns")
	}
	for i := range left.Columns {
		if left.Columns[i] != right.Columns[i] {
			return nil, fmt.Errorf("cypher: UNION queries must return the same column names")
		}
	}
	res := &Result{Columns: left.Columns}
	seen := map[string]bool{}
	for _, r := range left.Rows {
		key := sortKeysString(r)
		if !all {
			if seen[key] {
				continue
			}
			seen[key] = true
		}
		res.Rows = append(res.Rows, r)
	}
	for _, r := range right.Rows {
		key := sortKeysString(r)
		if !all {
			if seen[key] {
				continue
			}
			seen[key] = true
		}
		res.Rows = append(res.Rows, r)
	}
	res.RawRows = append(res.RawRows, left.RawRows...)
	res.RawRows = append(res.RawRows, right.RawRows...)
	return res, nil
}

func execClauses(g *graph.Graph, clauses []Clause, p Params) (*Result, error) {
	return execClausesFrom(g, clauses, p, []row{{}})
}

func execClausesFrom(g *graph.Graph, clauses []Clause, p Params, startRows []row) (*Result, error) {
	_, final, err := runClauses(g, clauses, p, startRows)
	if err != nil {
		return nil, err
	}
	if final != nil {
		return final, nil
	}
	// A query without RETURN produces no rows (as in Neo4j).
	return &Result{}, nil
}

// optionalMatchRows implements OPTIONAL MATCH for a single pattern against each
// input row. Each row is extended with its matches of pat; a row matching
// nothing is preserved by nulling the pattern's not-yet-bound variables. The WHERE
// predicate filters only which matches are kept, so a row that fails it entirely
// still survives with nulls (per OPTIONAL MATCH semantics).
