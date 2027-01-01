package cypher

import (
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
	if err := checkEachNested(clauses); err != nil {
		return err
	}
	return checkConclusion(clauses)
}

func checkEachNested(clauses []Clause) error {
	for _, clause := range clauses {
		if err := checkNestedParts(clause); err != nil {
			return err
		}
	}
	return nil
}

func checkNestedParts(clause Clause) error {
	switch value := clause.(type) {
	case ForeachClause:
		for i := range value.Updates {
			if name, updates := ClauseName(value.Updates[i]); !updates {
				return misplacedClause(&value.Updates[i], "42I01", []any{name}, "Invalid use of "+name+" inside FOREACH")
			}
		}
		return checkEachNested(value.Updates)
	case SubqueryClause:
		if union, ok := subqueryUnion(value.Clauses); ok {
			if err := checkUnion(union.Query, true); err != nil {
				return err
			}
			for _, part := range union.Parts() {
				if err := checkNestedParts(part); err != nil {
					return err
				}
			}
			return nil
		}
		if len(value.Clauses) != 0 && isYield(value.Clauses[len(value.Clauses)-1]) {
			if err := checkClauses(value.Clauses); err != nil {
				return err
			}
			return checkEachNested(value.Clauses) // a subquery can end with YIELD
		}
		return checkClauseOrder(value.Clauses)
	case ConditionalClause:
		for _, branch := range value.Branches {
			if err := checkBranch(branch.Query); err != nil {
				return err
			}
		}
		return checkBranch(value.Else)
	}
	return nil
}

func checkBranch(branch *Query) error {
	if branch != nil && branch.Union == nil && branch.NextQuery == nil && len(branch.Clauses) != 0 {
		if last, ok := branch.Clauses[len(branch.Clauses)-1].(CallClause); ok && isYield(last) && !last.IsShowCommand() {
			if err := checkClauses(branch.Clauses); err != nil {
				return err
			}
			return checkEachNested(branch.Clauses) // a branch can end with YIELD
		}
	}
	if err := checkUnions(branch, true); err != nil {
		return err
	}
	return checkQueryParts(branch)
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
		if use, ok := clause.(UseClause); ok && i > 0 {
			if _, with := clauses[0].(WithClause); !with || i > 1 {
				return misplacedUse(use)
			}
		}
		if call, ok := clause.(CallClause); ok && !call.Standalone && !call.IsShowCommand() {
			if call.YieldStar {
				return errorAt(call.at, "42I43", nil, "Cannot use `YIELD *` outside standalone call")
			}
			if !call.ArgsProvided {
				return errorAt(call.at, "42N36", nil, "Procedure call is missing parentheses: "+call.Proc)
			}
		}
		name, _ := ClauseName(clause)
		if (name == "RETURN" || name == "FINISH") && i != len(clauses)-1 {
			if _, next := clauses[i+1].(NextClause); !next {
				return misplacedClause(&clauses[i], "42I38", []any{name}, name+" can only be used at the end of the query.")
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
	conclusion := &clauses[len(clauses)-1]
	name, updates := ClauseName(*conclusion)
	if updates || name == "RETURN" || name == "FINISH" {
		return nil
	}
	const wrong = "42N71"
	switch last := (*conclusion).(type) {
	case SubqueryClause:
		if last.ReportStatus == "" && len(subqueryOutputNames(last.Clauses)) == 0 && !returnsStar(last.Clauses) {
			return nil
		}
	case CallClause:
		if last.Standalone {
			return nil
		}
		if last.IsShowCommand() && len(last.Yields) == 0 {
			return unnamedColumns(last)
		}
		if last.IsShowCommand() {
			return unfinishedShow(clauses, last.at)
		}
		if isYield(last) {
			return misplacedClause(conclusion, wrong, nil, "Query cannot conclude with CALL together with YIELD")
		}
		if outputs, _ := procOutputs(last.Proc); len(outputs) != 0 {
			return unnamedResults(last, outputs)
		}
		return nil
	case WithClause:
		if last.yieldAt != 0 {
			return unfinishedShow(clauses, last.yieldAt)
		}
		if last.page != "" {
			name = last.page
		}
	case UseClause:
		name = "USE GRAPH"
	case WhereClause:
		name = "WITH"
	}
	if name == "" {
		return nil
	}
	return misplacedClause(conclusion, wrong, nil, "Query cannot conclude with "+name+
		" (must be a RETURN clause, a FINISH clause, an update clause, a unit subquery call, or a procedure call with no YIELD).")
}

func unnamedResults(call CallClause, columns []string) error {
	return errorAt(call.at, "42N25", []any{listOfColumns(columns, "`")},
		"Procedure call inside a query does not support naming results implicitly (name explicitly using `YIELD` instead)")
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
	for i, clause := range clauses {
		name, updates := ClauseName(clause)
		switch value := clause.(type) {
		case UnionClause:
			if err := checkReadsAfterWrites(value.Query); err != nil {
				return err
			}
		case SubqueryClause:
			if err := checkClausesReadAfterWrite(value.Clauses); err != nil {
				return err
			}
		}
		if written != "" && slices.Contains([]string{"MATCH", "UNWIND", "LOAD CSV", "CALL", "USE"}, name) {
			return misplacedClause(&clauses[i], "42N24", []any{written, name}, "WITH is required between "+written+" and "+name)
		}
		if written = ""; updates {
			written = name
		}
	}
	return nil
}

// ClauseName returns the name of a clause for errors, and if it updates the
// graph.
func ClauseName(clause Clause) (name string, updates bool) {
	switch clause := clause.(type) {
	case CreateClause:
		if clause.Insert {
			return "INSERT", true
		}
		return "CREATE", true
	case MergeClause:
		return "MERGE", true
	case SetClause:
		return "SET", true
	case RemoveClause:
		return "REMOVE", true
	case DeleteClause:
		return "DELETE", true
	case ForeachClause:
		return "FOREACH", true
	case MatchClause:
		return "MATCH", false
	case WithClause:
		return "WITH", false
	case UnwindClause:
		return "UNWIND", false
	case ForClause:
		return "FOR", false
	case LoadCSVClause:
		return "LOAD CSV", false
	case LetClause:
		return "LET", false
	case FilterClause:
		return "FILTER", false
	case UseClause:
		return "USE", false
	case CallClause:
		if clause.IsShowCommand() {
			return clause.Proc, false
		}
		return "CALL", false
	case SubqueryClause:
		return "CALL", false
	case ReturnClause:
		return "RETURN", false
	case FinishClause:
		return "FINISH", false
	case WhereClause:
		return "WHERE", false
	case NextClause:
		return "NEXT", false
	}
	return "", false
}

func misplacedClause(clause *Clause, code string, args []any, message string) error {
	return &placedError{place: place{offset: -1}, clause: clause, code: code, args: args, message: message}
}

// locateClause finds where the clause is that an error is about. The syntax
// tree has no positions. So this parses the query again, notes where each clause
// starts, and checks it again.
func locateClause(err error, src string, check func(*Query) error) {
	placed, ok := err.(*placedError)
	if !ok || placed.clause == nil {
		return
	}
	tokens, err := lex(src)
	if err != nil {
		return
	}
	starts := map[*Clause]int{}
	query, err := readClauses(src, tokens, nil, starts)
	if err != nil {
		return
	}
	if again, ok := check(query).(*placedError); ok {
		if start, ok := starts[again.clause]; ok {
			placed.text, placed.offset = src, tokens[start].start
		}
	}
}
