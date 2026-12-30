package cypher

import (
	"fmt"
	"slices"
)

// checkQueryParts checks the order of the clauses in each part of a query: in
// UNION, after NEXT, in the branches of WHEN and in CALL subqueries.
func checkQueryParts(q *Query) error {
	for ; q != nil; q = q.NextQuery {
		if err := checkQueryParts(q.UnionLeft); err != nil {
			return err
		}
		if len(q.Clauses) != 0 {
			if err := checkClauseOrder(q.Clauses); err != nil {
				return err
			}
		}
		if err := checkQueryParts(q.Union); err != nil {
			return err
		}
	}
	return nil
}

func checkClauseOrder(clauses []Clause) error {
	if next := slices.IndexFunc(clauses, func(clause Clause) bool { _, ok := clause.(NextClause); return ok }); next >= 0 {
		if err := checkClauseOrder(clauses[:next]); err != nil {
			return err
		}
		return checkClauseOrder(clauses[next+1:])
	}
	if err := checkClauses(clauses); err != nil {
		return err
	}
	for _, clause := range clauses {
		if err := checkNestedParts(clause); err != nil {
			return err
		}
	}
	return checkConclusion(clauses)
}

func checkNestedParts(clause Clause) error {
	switch value := clause.(type) {
	case SubqueryClause:
		if union, ok := subqueryUnion(value.Clauses); ok {
			for _, part := range union.Parts() {
				if err := checkNestedParts(part); err != nil {
					return err
				}
			}
			return nil
		}
		if len(value.Clauses) != 0 && isYield(value.Clauses[len(value.Clauses)-1]) {
			return checkClauses(value.Clauses) // a subquery can end with YIELD
		}
		return checkClauseOrder(value.Clauses)
	case ConditionalClause:
		for _, branch := range value.Branches {
			if err := checkQueryParts(branch.Query); err != nil {
				return err
			}
		}
		return checkQueryParts(value.Else)
	}
	return nil
}

func isYield(clause Clause) bool {
	call, ok := clause.(CallClause)
	return ok && (len(call.Yields) != 0 || call.YieldStar)
}

// isOnlyClause reports whether a query has one clause, after USE or not.
func isOnlyClause(clauses []Clause) bool {
	if len(clauses) == 2 {
		_, use := clauses[0].(UseClause)
		return use
	}
	return len(clauses) == 1
}

// checkClauses rejects clauses after RETURN and, in a query that is more than
// one CALL, a procedure call without parentheses or with YIELD *.
func checkClauses(clauses []Clause) error {
	for i, clause := range clauses {
		if call, ok := clause.(CallClause); ok && !call.Standalone {
			if call.YieldStar {
				return errorAt(call.at, "42I43", nil, "Cannot use `YIELD *` outside standalone call")
			}
			if !call.ArgsProvided {
				return errorAt(call.at, "42N36", nil, "Procedure call is missing parentheses: "+call.Proc)
			}
		}
		if _, ok := clause.(ReturnClause); ok && i != len(clauses)-1 {
			if _, next := clauses[i+1].(NextClause); !next {
				return fmt.Errorf("cypher: RETURN can only be used at the end of the query")
			}
		}
	}
	return nil
}

// checkConclusion rejects a last clause that gives no result and changes
// nothing.
func checkConclusion(clauses []Clause) error {
	if len(clauses) == 0 {
		return nil
	}
	name := ""
	switch last := clauses[len(clauses)-1].(type) {
	case MatchClause:
		name = "MATCH"
	case WithClause, WhereClause:
		name = "WITH"
	case UnwindClause:
		name = "UNWIND"
	case ForClause:
		name = "FOR"
	case LoadCSVClause:
		name = "LOAD CSV"
	case LetClause:
		name = "LET"
	case FilterClause:
		name = "FILTER"
	case UseClause:
		name = "USE"
	case SubqueryClause:
		if len(subqueryOutputNames(last.Clauses)) != 0 || returnsStar(last.Clauses) {
			name = "CALL"
		}
	case CallClause:
		if last.Standalone {
			return nil
		}
		if isYield(last) {
			return fmt.Errorf("cypher: a query cannot conclude with CALL together with YIELD")
		}
		if outputs, _ := procOutputs(last.Proc); len(outputs) != 0 {
			return fmt.Errorf("cypher: a CALL inside a query must name the results of %s with YIELD", last.Proc)
		}
	}
	if name == "" {
		return nil
	}
	return fmt.Errorf("cypher: a query cannot conclude with %s: it must end with RETURN, FINISH, an updating clause, a CALL subquery without results or a procedure call without YIELD", name)
}

func returnsStar(clauses []Clause) bool {
	if len(clauses) == 0 {
		return false
	}
	returned, ok := clauses[len(clauses)-1].(ReturnClause)
	return ok && returned.Star
}

// checkReadsAfterWrites rejects a clause that reads right after one that
// updates the graph. Cypher 5 needs WITH between them.
func checkReadsAfterWrites(q *Query) error {
	for ; q != nil; q = q.NextQuery {
		if err := checkReadsAfterWrites(q.UnionLeft); err != nil {
			return err
		}
		if err := checkClausesReadAfterWrite(q.Clauses); err != nil {
			return err
		}
		if err := checkReadsAfterWrites(q.Union); err != nil {
			return err
		}
	}
	return nil
}

func checkClausesReadAfterWrite(clauses []Clause) error {
	written := ""
	for _, clause := range clauses {
		read := ""
		update := ""
		switch value := clause.(type) {
		case CreateClause:
			update = "CREATE"
		case MergeClause:
			update = "MERGE"
		case SetClause:
			update = "SET"
		case RemoveClause:
			update = "REMOVE"
		case DeleteClause:
			update = "DELETE"
		case ForeachClause:
			update = "FOREACH"
		case MatchClause:
			read = "MATCH"
		case UnwindClause:
			read = "UNWIND"
		case LoadCSVClause:
			read = "LOAD CSV"
		case CallClause:
			read = "CALL"
		case UseClause:
			read = "USE"
		case UnionClause:
			if err := checkReadsAfterWrites(value.Query); err != nil {
				return err
			}
		case SubqueryClause:
			read = "CALL"
			if err := checkClausesReadAfterWrite(value.Clauses); err != nil {
				return err
			}
		}
		if written != "" && read != "" {
			return fmt.Errorf("cypher: WITH is required between %s and %s", written, read)
		}
		written = update
	}
	return nil
}
