package cypher

import "slices"

// checkUnions checks each UNION of a query, but not those in subqueries.
// Continued is true if the query gets rows from another one.
func checkUnions(q *Query, continued bool) error {
	for ; q != nil; q = q.NextQuery {
		if err := checkUnion(q, continued); err != nil {
			return err
		}
		continued = true
	}
	return nil
}

// checkUnion rejects a UNION with UNION ALL in the same chain and parts with
// different columns. Like Neo4j, it starts with the last part.
func checkUnion(q *Query, continued bool) error {
	if q == nil || q.Union == nil {
		return nil
	}
	var chain []*Query
	for part := q; part != nil; part = part.Union {
		if err := checkUnions(part.UnionLeft, continued); err != nil {
			return err
		}
		chain = append(chain, part)
	}
	continued = continued || slices.ContainsFunc(q.Clauses, func(clause Clause) bool { _, next := clause.(NextClause); return next })
	first, known := partColumns(q, continued)
	for i := len(chain) - 2; i >= 0; i-- {
		if i > 0 && chain[i].UnionAll != chain[i-1].UnionAll {
			return errorAt(chain[i].unionAt, "42I40", nil, "Invalid combination of UNION and UNION ALL")
		}
		if columns, ok := partColumns(chain[i+1], continued); known && ok && !slices.Equal(first, columns) {
			return differentColumns(chain[i].unionAt)
		}
	}
	return nil
}

func differentColumns(at sourceOffset) error {
	return errorAt(at, "42N39", []any{"UNION subqueries"}, "All sub queries in an UNION must have the same return column names")
}

func returnsNothing(union *Query) bool {
	columns, known := partColumns(union, false)
	return known && len(columns) == 0
}

// partColumns returns the columns of one part of a UNION in order, without
// repetitions. They are not known for a command, and for RETURN * in a part
// that gets rows from another query.
func partColumns(part *Query, continued bool) (columns []string, known bool) {
	if part.UnionLeft != nil {
		return partColumns(part.UnionLeft, continued)
	}
	if len(part.Clauses) == 0 || continued && returnsStar(part.Clauses) {
		return nil, false
	}
	switch last := part.Clauses[len(part.Clauses)-1].(type) {
	case *SchemaCommand, ConditionalClause, NextClause:
		return nil, false
	case CallClause:
		if !isYield(last) {
			return nil, false // see checkConclusion
		}
	case ReturnClause:
		for _, clause := range part.Clauses {
			columns = columnsAfter(columns, clause)
		}
	}
	columns = slices.Clone(columns)
	slices.Sort(columns)
	return slices.Compact(columns), true
}
