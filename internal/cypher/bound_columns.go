package cypher

import "cmp"

// columnsAfter returns the columns of the rows that a clause gives, from the
// columns of the rows that it gets. RETURN * needs them when there are no rows.
func columnsAfter(columns []string, clause Clause) []string {
	switch clause := clause.(type) {
	case MatchClause:
		columns = matchBoundVars(columns, clause.Patterns)
		if clause.Search != nil {
			columns = appendUniqueColumn(columns, clause.Search.ScoreAlias)
		}
	case CreateClause:
		columns = matchBoundVars(columns, clause.Patterns)
	case MergeClause:
		columns = matchBoundVars(columns, []Pattern{clause.Pattern})
	case storedCount:
		columns = appendUniqueColumn(columns, clause.as)
	case UnwindClause:
		columns = appendUniqueColumn(columns, clause.As)
	case ForClause:
		columns = appendUniqueColumn(columns, clause.Var)
	case LoadCSVClause:
		columns = appendUniqueColumn(columns, clause.As)
	case LetClause:
		for _, item := range clause.Items {
			columns = appendUniqueColumn(columns, item.Alias)
		}
	case CallClause:
		for _, item := range clause.Yields {
			columns = appendUniqueColumn(columns, cmp.Or(item.Alias, item.Col))
		}
	case SubqueryClause:
		for _, name := range subqueryColumns(clause.Clauses) {
			columns = appendUniqueColumn(columns, name)
		}
		columns = appendUniqueColumn(columns, clause.ReportStatus)
	case ConditionalClause:
		return queryColumns(clause.Branches[0].Query)
	case ReturnClause:
		return projectionOutCols(clause.Projection, columns)
	case WithClause:
		return projectionOutCols(clause.Projection, columns)
	}
	return columns
}

// subqueryColumns returns the columns that a subquery adds. With RETURN *
// these are not the variables that it imports, which the outer rows have.
func subqueryColumns(clauses []Clause) []string {
	if union, ok := subqueryUnion(clauses); ok {
		return subqueryColumns(union.Query.Clauses)
	}
	if !returnsStar(clauses) {
		return subqueryOutputNames(clauses)
	}
	var columns []string
	for _, clause := range clauses {
		columns = columnsAfter(columns, clause)
	}
	return columns
}

// queryColumns returns the columns of a branch of WHEN, none for one that
// returns no rows.
func queryColumns(query *Query) []string {
	switch {
	case query.NextQuery != nil:
		return queryColumns(query.NextQuery)
	case query.UnionLeft != nil:
		return queryColumns(query.UnionLeft)
	case len(query.Clauses) == 0:
		return nil
	}
	switch query.Clauses[len(query.Clauses)-1].(type) {
	case ReturnClause, ConditionalClause:
		return subqueryColumns(query.Clauses)
	}
	return nil
}
