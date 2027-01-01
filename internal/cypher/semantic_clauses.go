package cypher

import (
	"fmt"
	"maps"
	"slices"
	"strings"
)

func AnalyzeQuery(q *Query) error {
	return AnalyzeQueryWithInitialVariables(q, nil)
}

// AnalyzeQueryWithInitialVariables runs semantic analysis for a query whose
// first clause receives variables from a table-like source such as SHOW.
func AnalyzeQueryWithInitialVariables(q *Query, names []string) error {
	return analyzeQueryForVersion(q, names, "", nil)
}

// analyzeQueryForVersion takes the Cypher version of a query that names none.
func analyzeQueryForVersion(q *Query, names []string, version string, params Params) (err error) {
	defer recoverPanic(&err)
	err = analyzeQueryWithInitialVariables(q, names, version, params)
	placeIn(err, q.text)
	check := func(tokens []token) error {
		query, err := parseTokens(q.text, tokens)
		if err != nil {
			return err
		}
		return analyzeQueryWithInitialVariables(query, names, version, params)
	}
	locateClause(err, q.text, func(query *Query) error { return analyzeQueryWithInitialVariables(query, names, version, params) })
	if placed, ok := err.(*placedError); ok && placed.name != "" {
		placed.locateName(q.text, check)
	} else if ok && placed.variable != "" {
		placed.locateVariable(q.text, check)
	} else if ok && placed.about != nil {
		placed.locateExpression(q.text, check)
	}
	return syntaxError(err)
}

func analyzeQueryWithInitialVariables(q *Query, names []string, version string, params Params) error {
	// Database/admin statements are dispatched by the DBMS before regular
	// semantic analysis. If one reaches this data-query path as a syntax-only
	// NoopClause, accepting it would falsely report success without applying
	// the requested operation. EXPLAIN/PROFILE retain their dedicated plan path.
	if q != nil && !q.Explain && !q.Profile && !topLevelAdministrativeNoop(q) {
		if err := rejectInertAdminQuery(q); err != nil {
			return err
		}
	}
	if err := checkTransactionPlaces(q); err != nil {
		return err
	}
	if err := checkUnions(q, false); err != nil {
		return err
	}
	if err := checkQueryParts(q); err != nil {
		return err
	}
	scope := newSemScope()
	scope.cypherVersion, scope.params = version, params
	unionInputs := make(map[string]semVar, len(names))
	for _, name := range names {
		value := semVar{kind: "value"}
		scope.vars[name] = value
		unionInputs[name] = value
	}
	if err := analyzeQuery(scope, q, unionInputs); err != nil {
		return err
	}
	return nil
}

func topLevelAdministrativeNoop(q *Query) bool {
	if q == nil || len(q.Clauses) == 0 {
		return false
	}
	if _, ok := q.Clauses[0].(NoopClause); !ok {
		return false
	}
	fields := strings.Fields(q.Source)
	if len(fields) == 0 {
		return false
	}
	first := strings.ToUpper(fields[0])
	if first == "CYPHER" {
		for _, field := range fields[1:] {
			candidate := strings.ToUpper(field)
			if candidate == "CREATE" || candidate == "DROP" || candidate == "SHOW" {
				return true
			}
		}
		return false
	}
	return first == "CREATE" || first == "DROP" || first == "SHOW"
}

func analyzeQuery(s *semScope, q *Query, unionInputs map[string]semVar) error {
	if q != nil && q.CypherVersion != "" {
		s.cypherVersion = q.CypherVersion
	}
	if s.cypherVersion == "25" && q.onlyInCypher5 != nil {
		return q.onlyInCypher5
	}
	if q.UnionLeft != nil {
		if err := analyzeQuery(s, q.UnionLeft, unionInputs); err != nil {
			return err
		}
	}
	var nextUnionInputs map[string]semVar
	for i, c := range q.Clauses {
		if err := analyzeClause(s, c); err != nil {
			return err
		}
		if match, ok := c.(MatchClause); ok && len(match.PlannerHints) != 0 {
			// We also accept the predicate for the hint in a FILTER.
			if match.Where == nil && i+1 < len(q.Clauses) {
				if filter, ok := q.Clauses[i+1].(FilterClause); ok {
					match.Where = filter.Expr
				}
			}
			if err := checkHints(s, match); err != nil {
				return err
			}
		}
		if _, next := c.(NextClause); next {
			if returnsNoTable(q.Clauses[:i]) {
				s.vars = cloneVars(s.imported)
			}
			nextUnionInputs = make(map[string]semVar, len(s.vars))
			for name, value := range s.vars {
				nextUnionInputs[name] = value
			}
		}
	}
	if q.Union != nil {
		// UNION resets scope; column compatibility is validated at merge time.
		branchInputs := unionInputs
		if nextUnionInputs != nil {
			branchInputs = nextUnionInputs
		}
		rs := childSemScope(s)
		for name, value := range branchInputs {
			rs.vars[name] = value
		}
		for name, value := range s.imported {
			rs.vars[name] = value
			rs.imported[name] = value
		}
		if err := analyzeQuery(rs, q.Union, branchInputs); err != nil {
			return err
		}
	}
	if q.NextQuery != nil {
		nextScope := childSemScope(s)
		base := *q
		base.NextQuery = nil
		for _, name := range queryColumns(&base) {
			if value, exists := s.vars[name]; exists {
				nextScope.vars[name] = value
			} else {
				nextScope.vars[name] = semVar{kind: "value"}
			}
		}
		if err := analyzeQuery(nextScope, q.NextQuery, cloneVars(nextScope.vars)); err != nil {
			return err
		}
	}
	return nil
}

func analyzeClause(s *semScope, c Clause) error {
	switch v := c.(type) {
	case MatchClause:
		return analyzeMatch(s, v)
	case CreateClause:
		return analyzeCreate(s, v)
	case MergeClause:
		return analyzeMerge(s, v)
	case WhereClause:
		return checkPredicate(s, v.Expr)
	case ReturnClause:
		return analyzeProjection(s, v.Projection, true)
	case WithClause:
		return analyzeProjection(s, v.Projection, false)
	case UnwindClause:
		if err := checkExpr(s, v.Expr); err != nil {
			return err
		}
		if err := s.declareAgain(v.asAt, v.As); err != nil {
			return err
		}
		s.vars[v.As] = semVar{kind: "value", cypherType: iteratedType(s, v.Expr)}
	case UseClause:
		// Database names may intentionally be unresolved in an embedded handle
		// (for example USE $database), so this clause is syntax-only here.
	case LoadCSVClause:
		if err := checkExpr(s, v.URL); err != nil {
			return err
		}
		if err := checkStaticType(s, v.URL, "STRING"); err != nil {
			return err
		}
		if err := checkExpr(s, v.FieldTerminator); err != nil {
			return err
		}
		if v.FieldTerminator != nil {
			if err := checkStaticType(s, v.FieldTerminator, "STRING"); err != nil {
				return err
			}
			if literal, ok := v.FieldTerminator.(LitExpr); ok {
				if delimiter, ok := literal.Val.(string); ok && len([]rune(delimiter)) != 1 {
					return errWideFieldTerminator(v.terminatorAt)
				}
			}
		}
		if err := s.declareAgain(v.asAt, v.As); err != nil {
			return err
		}
		csvType := "LIST<STRING>"
		if v.WithHeaders {
			csvType = "MAP"
		}
		s.vars[v.As] = semVar{kind: "value", cypherType: csvType}
	case LetClause:
		bindings := make(map[string]semVar, len(v.Items))
		for _, item := range v.Items {
			if err := checkExpr(s, item.Expr); err != nil {
				return err
			}
			if err := s.checkNew(item.aliasAt, item.Alias); err != nil {
				return err
			}
			if _, duplicate := bindings[item.Alias]; duplicate {
				return duplicateColumnError(s, item.aliasAt, item.aliasAt)
			}
			bindings[item.Alias] = semVar{kind: "value", cypherType: inferStaticCypherType(s, item.Expr)}
		}
		for name, binding := range bindings {
			s.vars[name] = binding
		}
	case ForClause:
		if err := checkExpr(s, v.List); err != nil {
			return err
		}
		if err := s.declareAgain(v.varAt, v.Var); err != nil {
			return err
		}
		s.vars[v.Var] = semVar{kind: "value", cypherType: inferStaticListElementType(s, v.List)}
	case FilterClause:
		return checkPredicate(s, v.Expr)
	case UnionClause:
		return analyzeSubqueryUnion(s, v, false)
	case ConditionalClause:
		output := queryColumns(v.Branches[0].Query)
		for _, branch := range v.Branches {
			if err := checkPredicate(s, branch.Condition); err != nil {
				return err
			}
			if err := analyzeQuery(branchScope(s, branch.Query), branch.Query, nil); err != nil {
				return err
			}
			if err := checkBranchColumns(output, branch.Query, branch.at); err != nil {
				return err
			}
		}
		if v.Else != nil {
			if err := analyzeQuery(branchScope(s, v.Else), v.Else, nil); err != nil {
				return err
			}
			if err := checkBranchColumns(output, v.Else, v.elseAt); err != nil {
				return err
			}
		}
		s.vars = make(map[string]semVar, len(output))
		for _, name := range output {
			s.vars[name] = semVar{kind: "value"}
			delete(s.imported, name)
		}
		maps.Copy(s.vars, s.imported)
	case NextClause, FinishClause:
		// No semantic work.
	case SetClause:
		for _, it := range v.Items {
			if err := checkExpr(s, it.Target); err != nil {
				return err
			}
			if it.DynamicKey != nil {
				if err := checkExpr(s, it.DynamicKey); err != nil {
					return err
				}
			}
			for _, label := range it.DynamicLabels {
				if err := checkTokenNames(s, label); err != nil {
					return err
				}
			}
			if it.Kind != SetAddLabels {
				// A pattern expression is not allowed on the right-hand side
				// of a SET assignment.
				if pattern := patternIn(it.Value); pattern != nil {
					return patternAsValue(pattern)
				}
				if err := checkExpr(s, it.Value); err != nil {
					return err
				}
			}
			if err := checkSetTypes(s, it); err != nil {
				return err
			}
		}
	case RemoveClause:
		for _, it := range v.Items {
			if err := checkExpr(s, it.Target); err != nil {
				return err
			}
			if it.DynamicKey != nil {
				if err := checkExpr(s, it.DynamicKey); err != nil {
					return err
				}
			}
			for _, label := range it.DynamicLabels {
				if err := checkTokenNames(s, label); err != nil {
					return err
				}
			}
			if err := checkRemoveTypes(s, it); err != nil {
				return err
			}
		}
	case DeleteClause:
		for _, e := range v.Items {
			if err := checkExpr(s, e); err != nil {
				return err
			}
			// Deleting a label expression is invalid.
			switch e.(type) {
			case HasLabelExpr, LabeledExpr:
				return &placedError{
					place: place{offset: -1}, about: e, code: "42I26",
					message: "DELETE doesn't support removing labels from a node. Try REMOVE.",
				}
			}
			// DELETE requires a node, relationship, or path. As an extension, it
			// takes a list of them.
			if actual := inferStaticCypherType(s, e); isListType(actual) && acceptsStaticType("LIST<NODE | RELATIONSHIP | PATH>", actual) {
				continue
			}
			if err := checkStaticType(s, e, "NODE", "RELATIONSHIP", "PATH"); err != nil {
				return err
			}
		}
	case ForeachClause:
		if err := checkExpr(s, v.List); err != nil {
			return err
		}
		// The body sees the outer variables; what it declares stays inside.
		sub := foreachSemScope(s, v.Var)
		sub.vars[v.Var] = semVar{kind: "value", cypherType: iteratedType(s, v.List)}
		for _, u := range v.Updates {
			if err := analyzeClause(sub, u); err != nil {
				return err
			}
		}
	case CallClause:
		if table, ok := lookupProcedureForVersion(v.Proc, s.cypherVersion); !ok || table == showCommandTables[v.Proc] && !v.IsShowCommand() {
			return unknownProcedure(v.Proc)
		}
		if v.IsShowCommand() {
			if err := checkShowClause(v, s.cypherVersion); err != nil {
				return err
			}
		}
		if err := s.using(withAggregates, func() error { return checkProcedureArguments(s, v) }); err != nil {
			return err
		}
		for _, a := range v.Args {
			if aggregate := firstAggregate(a); aggregate != nil {
				return misplacedAggregate(aggregate, "Procedure call cannot take an aggregating function as argument, please add a 'WITH' to your statement.\n"+
					"For example:\n    MATCH (n:Person) WITH collect(n.name) AS names CALL proc(names) YIELD value RETURN value")
			}
		}
		if outs, ok := procOutputs(v.Proc); ok && len(outs) == 0 && isYield(v) {
			return errorAt(v.at, "42I42", nil, "Cannot yield value from void procedure.")
		}
		// An in-query call whose procedure produces output must explicitly YIELD the columns it exposes.
		outs, _ := procOutputs(v.Proc)
		if v.InQuery && len(outs) > 0 && len(v.Yields) == 0 && !v.YieldStar {
			return unnamedResults(v, outs)
		}
		names, ok := procOutputs(v.Proc)
		if !ok && v.InQuery {
			return unknownProcedure(v.Proc)
		}
		if len(names) == 0 {
			names = callOutputs(v.Proc)
		}
		types := procedureOutputTypes(v.Proc)
		exposed := make([]string, 0, len(v.Yields))
		for _, y := range v.Yields {
			nm := y.Col
			if nm == "" || !containsStr(names, nm) {
				return errorAt(y.at, "42N50", []any{y.Col, listOfColumns(names, "'")}, "Unknown procedure output: `"+y.Col+"`")
			}
			if y.Alias != "" {
				exposed = append(exposed, y.Alias)
				types[y.Alias] = types[nm]
			} else {
				exposed = append(exposed, nm)
			}
		}
		if len(exposed) == 0 {
			// No explicit yield (or YIELD *): every declared output column is bound.
			exposed = names
		}
		for i, n := range exposed {
			at := v.at
			if i < len(v.Yields) {
				at = v.Yields[i].variableAt
			}
			if err := s.checkNew(at, n); err != nil {
				return err
			}
			s.vars[n] = semVar{kind: "value", cypherType: types[n]}
		}
	case SubqueryClause:
		if err := rejectInertAdminQuery(&Query{Clauses: v.Clauses}); err != nil {
			return err
		}
		if err := s.checkTransactionOptions(v); err != nil {
			return err
		}
		// The subquery can read the current scope (including variables imported
		// with WITH); analyze it against a copy so its bindings do not leak until
		// the subquery's final RETURN exposes them.
		inner := childSemScope(s)
		if v.HasScopeClause && v.Scope == nil {
			inner.vars, inner.imported = cloneVars(s.vars), cloneVars(s.vars)
			if v.wholeTable {
				inner.imported = cloneVars(s.imported)
			}
		} else if v.HasScopeClause {
			for _, name := range v.Scope {
				value, ok := s.vars[name]
				if !ok {
					return undefinedVariable(name)
				}
				inner.vars[name] = value
				inner.imported[name] = value
			}
		} else if with, ok := importingWith(v.Clauses, s.vars); ok {
			if err := checkImportingWith(v.Clauses); err != nil {
				return err
			}
			// Legacy CALL { ... } imports outer variables only through an
			// importing WITH at the beginning of the subquery (optionally after
			// USE). Do not treat the absence of a scope clause as CALL (*).
			if with.Star {
				maps.Copy(inner.vars, s.vars)
			}
			for _, item := range with.Items {
				variable := item.Expr.(VarExpr) // validated above as a direct reference
				inner.vars[variable.Name] = s.vars[variable.Name]
			}
		}
		for _, expression := range v.DisjointBy {
			if expressionContainsSubquery(expression) {
				return &placedError{place: place{offset: -1}, about: expression, code: "42N7C", message: "DISJOINT BY expressions must not contain subquery expressions"}
			}
			if err := checkExpr(inner, expression); err != nil {
				return err
			}
		}
		if union, ok := subqueryUnion(v.Clauses); ok {
			for _, part := range union.Parts() {
				if _, use := part.Clauses[0].(UseClause); use && v.InTransactions {
					return fmt.Errorf("cypher: USE in a UNION part cannot be combined with IN TRANSACTIONS")
				}
			}
			if err := analyzeSubqueryUnion(s, union, false); err != nil {
				return err
			}
			if v.ReportStatus != "" {
				s.vars[v.ReportStatus] = semVar{kind: "map"}
			}
			break
		}
		if err := analyzeQuery(inner, &Query{Clauses: v.Clauses}, nil); err != nil {
			return err
		}
		for _, name := range subqueryOutputNames(v.Clauses) {
			if err := s.checkSubqueryColumn(v, name); err != nil {
				return err
			}
			s.vars[name] = subqueryColumn(inner, name)
		}
		if returned, ok := v.Clauses[len(v.Clauses)-1].(ReturnClause); ok && returned.Star {
			for name := range inner.vars {
				if _, bound := s.vars[name]; !bound {
					s.vars[name] = inner.vars[name]
				}
			}
		}
		if v.ReportStatus != "" {
			s.vars[v.ReportStatus] = semVar{kind: "map"}
		}
	case *SchemaCommand:
		if err := v.check(s.cypherVersion); err != nil || v.Options == nil {
			return err
		}
		return checkExpr(s, v.Options)
	case NoopClause:
	}
	return nil
}

// analyzeSubqueryUnion analyzes each part of a UNION in a subquery with the
// variables that it imports, and adds the common output to the scope.
func analyzeSubqueryUnion(s *semScope, union UnionClause, expression bool) error {
	if err := checkUnion(union.Query, true); err != nil {
		return err // of a subquery in an expression, see checkNestedParts for others
	}
	var output []string
	columns := map[string]semVar{}
	at := union.Query.unionAt
	for i, part := range union.Parts() {
		scope := cloneSemScope(s)
		if expression {
			scope = childSemScope(s)
			scope.vars, scope.imported = cloneVars(s.vars), keptVariables(part.Clauses, s.vars)
			if err := analyzeQuery(scope, &Query{Clauses: part.Clauses}, nil); err != nil {
				return err
			}
		} else if err := analyzeClause(scope, part); err != nil {
			return err
		}
		var names []string
		switch last := part.Clauses[len(part.Clauses)-1].(type) {
		case ConditionalClause:
			names = subqueryOutputNames(part.Clauses)
		case ReturnClause:
			names = subqueryOutputNames(part.Clauses)
			if last.Star {
				for name := range scope.vars {
					if !s.has(name) && !isUnnamed(name) && !slices.Contains(names, name) {
						names = append(names, name)
					}
				}
			}
		}
		if i == 0 {
			output = names
		} else if !sameColumns(s, output, names) {
			return differentColumns(at)
		}
		for _, name := range names {
			column := subqueryColumn(scope, name)
			if i > 0 {
				column = mergeVariables(columns[name], column)
			}
			columns[name] = column
		}
	}
	if !expression {
		for _, name := range output {
			s.vars[name] = columns[name]
		}
	}
	return nil
}

// sameColumns compares the columns of two parts of a UNION in a subquery, except
// those with the name of an outer variable: RETURN * has them only if the part
// declares them again.
func sameColumns(outer *semScope, left, right []string) bool {
	own := func(names []string) []string {
		names = slices.DeleteFunc(slices.Clone(names), outer.has)
		slices.Sort(names)
		return slices.Compact(names)
	}
	return slices.Equal(own(left), own(right))
}

// rejectInertAdminQuery prevents syntax-only admin clauses from silently
// succeeding in a data query. Top-level schema/admin statements are dispatched
// by the DBMS; nested or mixed statements have no such dispatcher.
func rejectInertAdminQuery(q *Query) error {
	if q == nil {
		return nil
	}
	for _, clause := range q.Clauses {
		switch v := clause.(type) {
		case NoopClause:
			return fmt.Errorf("cypher: administrative commands have no data-query execution semantics")
		case UnionClause:
			if err := rejectInertAdminQuery(v.Query); err != nil {
				return err
			}
		case SubqueryClause:
			if err := rejectInertAdminQuery(&Query{Clauses: v.Clauses}); err != nil {
				return err
			}
		case ForeachClause:
			if err := rejectInertAdminClauses(v.Updates); err != nil {
				return err
			}
		case ConditionalClause:
			for _, branch := range v.Branches {
				if err := rejectInertAdminQuery(branch.Query); err != nil {
					return err
				}
			}
			if err := rejectInertAdminQuery(v.Else); err != nil {
				return err
			}
		}
	}
	if err := rejectInertAdminQuery(q.NextQuery); err != nil {
		return err
	}
	if err := rejectInertAdminQuery(q.UnionLeft); err != nil {
		return err
	}
	return rejectInertAdminQuery(q.Union)
}

func rejectInertAdminClauses(clauses []Clause) error {
	return rejectInertAdminQuery(&Query{Clauses: clauses})
}

// branchScope is the scope of a branch of WHEN. All of its clauses see the outer
// variables, as in a CALL (*) subquery.
func branchScope(s *semScope, branch *Query) *semScope {
	scope := cloneSemScope(s)
	scope.imported = keptVariables(branch.Clauses, s.vars)
	return scope
}

// checkBranchColumns compares the columns of a branch of WHEN with those of the
// first one. Their order can differ.
func checkBranchColumns(first []string, branch *Query, at branchPlace) error {
	columns := queryColumns(branch)
	switch {
	case (len(first) == 0) != (len(columns) == 0):
		return errorAt(at.query, "42N3A", nil, "42N3A: All conditional queries need to either return rows or update the graph.")
	case len(first) != len(columns):
		return errorAt(at.word, "42N3B", nil, "42N3B: All conditional queries must return the same number of columns.")
	case !slices.Equal(slices.Sorted(slices.Values(first)), slices.Sorted(slices.Values(columns))):
		return errorAt(at.word, "42N39", []any{"conditional queries"},
			"42N39: All conditional queries must have the same return column names. Use `AS` to ensure columns have the same name.")
	}
	return nil
}

func subqueryOutputNames(clauses []Clause) []string {
	for i := len(clauses) - 1; i >= 0; i-- {
		if union, ok := clauses[i].(UnionClause); ok {
			return subqueryOutputNames(union.Query.Clauses)
		}
		if ret, ok := clauses[i].(ReturnClause); ok {
			names := make([]string, 0, len(ret.Items))
			for _, item := range ret.Items {
				if name := colName(item); name != "" {
					names = append(names, name)
				}
			}
			return names
		}
		if conditional, ok := clauses[i].(ConditionalClause); ok && len(conditional.Branches) != 0 {
			return queryColumns(conditional.Branches[0].Query)
		}
	}
	return nil
}

// analyzeMatch validates a MATCH clause: bind pattern vars (reuse = filter),
// then validate the WHERE with the extended scope.
func analyzeMatch(s *semScope, m MatchClause) error {
	if m.RepeatableElements && patternsHaveUnboundedQuantifier(m.Patterns) {
		return fmt.Errorf("cypher: REPEATABLE ELEMENTS requires every quantified pattern to have an upper bound")
	}
	for _, pattern := range m.Patterns {
		if pattern.PathMode != "" && patternsHaveLegacyVariableLengthRelationship([]Pattern{pattern}) {
			return fmt.Errorf("cypher: explicit path modes cannot be used with variable-length relationships")
		}
	}
	if err := checkQuantifiedVariables(s, m.Patterns); err != nil {
		return err
	}
	for _, pattern := range m.Patterns {
		if pattern.mayBeEmpty != nil {
			return pattern.mayBeEmpty
		}
	}
	if err := analyzePatterns(s, m.Patterns); err != nil {
		return err
	}
	if m.Search != nil {
		kind, found := searchPatternBindingKind(m.Patterns, m.Search.Binding)
		if !found {
			return fmt.Errorf("cypher: SEARCH binding %q is not defined by the MATCH pattern", m.Search.Binding)
		}
		if kind != "node" && kind != "rel" {
			return fmt.Errorf("cypher: SEARCH binding %q must refer to a node or relationship", m.Search.Binding)
		}
		if err := validateSearchPattern(m.Patterns, m.Search.Binding); err != nil {
			return err
		}
		if m.Search.Where != nil && !validVectorSearchFilter(m.Search.Where, m.Search.Binding) {
			return fmt.Errorf("cypher: invalid SEARCH vector WHERE predicate combination; use supported property predicates joined by AND with at most one lower and one upper bound per property")
		}
		if m.Search.Kind == "VECTOR" && exprReferencesVariable(m.Search.Query, m.Search.Binding) {
			return fmt.Errorf("cypher: SEARCH vector expression cannot reference its binding variable")
		}
		if err := checkExpr(s, m.Search.Query); err != nil {
			return err
		}
		if err := checkExpr(s, m.Search.Analyzer); err != nil {
			return err
		}
		if err := checkExpr(s, m.Search.Skip); err != nil {
			return err
		}
		if err := checkExpr(s, m.Search.Limit); err != nil {
			return err
		}
		if m.Search.Where != nil {
			if err := checkPredicate(s, m.Search.Where); err != nil {
				return err
			}
		}
		if m.Search.ScoreAlias != "" {
			if s.has(m.Search.ScoreAlias) {
				return alreadyDeclared(0, m.Search.ScoreAlias)
			}
			s.vars[m.Search.ScoreAlias] = semVar{kind: "value", cypherType: "FLOAT"}
		}
	}
	if m.Where != nil {
		return checkPredicate(s, m.Where)
	}
	return nil
}

func patternsHaveUnboundedQuantifier(patterns []Pattern) bool {
	for _, pattern := range patterns {
		if pattern.Prefix != nil && patternsHaveUnboundedQuantifier([]Pattern{*pattern.Prefix}) {
			return true
		}
		if pattern.Quantified != nil {
			if pattern.Quantified.Max < 0 || patternsHaveUnboundedQuantifier([]Pattern{pattern.Quantified.Pattern}) {
				return true
			}
		}
		for _, element := range pattern.Elements {
			if relationship, ok := element.(RelElem); ok && relationship.VarLength && relationship.MaxHops < 0 {
				return true
			}
		}
	}
	return false
}

func patternsHaveLegacyVariableLengthRelationship(patterns []Pattern) bool {
	for _, pattern := range patterns {
		if pattern.Prefix != nil && patternsHaveLegacyVariableLengthRelationship([]Pattern{*pattern.Prefix}) {
			return true
		}
		if pattern.Quantified != nil && patternsHaveLegacyVariableLengthRelationship([]Pattern{pattern.Quantified.Pattern}) {
			return true
		}
		for _, element := range pattern.Elements {
			if relationship, ok := element.(RelElem); ok && relationship.LegacyVarLength {
				return true
			}
		}
	}
	return false
}

func searchPatternBindingKind(patterns []Pattern, name string) (string, bool) {
	var kind string
	var found bool
	var walk func(Pattern)
	walk = func(pattern Pattern) {
		if pattern.Prefix != nil {
			walk(*pattern.Prefix)
		}
		if pattern.Quantified != nil {
			walk(pattern.Quantified.Pattern)
		}
		for _, element := range pattern.Elements {
			switch value := element.(type) {
			case NodeElem:
				if value.Var == name {
					kind, found = "node", true
				}
			case RelElem:
				if value.Var == name {
					kind, found = "rel", true
				}
			}
		}
	}
	for _, pattern := range patterns {
		walk(pattern)
	}
	return kind, found
}

// SEARCH is defined over a single bound entity. Its MATCH pattern may contain
// at most one relationship hop and may not filter any other pattern element.
func validateSearchPattern(patterns []Pattern, binding string) error {
	if len(patterns) != 1 {
		return fmt.Errorf("cypher: SEARCH MATCH pattern cannot contain multiple pattern parts")
	}
	bound := map[string]string{}
	for _, pattern := range patterns {
		if pattern.Quantified != nil || len(pattern.Elements) > 3 {
			return fmt.Errorf("cypher: SEARCH MATCH pattern may contain at most one relationship hop")
		}
		for _, element := range pattern.Elements {
			switch value := element.(type) {
			case NodeElem:
				if value.Var != "" {
					bound[value.Var] = "node"
				}
			case RelElem:
				if value.Var != "" {
					bound[value.Var] = "rel"
				}
			}
		}
	}
	if len(bound) > 1 {
		return fmt.Errorf("cypher: SEARCH MATCH pattern cannot have more than one bound variable")
	}
	if _, ok := bound[binding]; !ok {
		return fmt.Errorf("cypher: SEARCH binding %q is not defined by the MATCH pattern", binding)
	}
	for _, pattern := range patterns {
		for _, element := range pattern.Elements {
			switch value := element.(type) {
			case NodeElem:
				if value.Var != binding && (len(value.Labels) > 0 || value.LabelExpr != nil || len(value.DynamicLabels) > 0 || len(value.Props) > 0 || value.Where != nil) {
					return fmt.Errorf("cypher: SEARCH MATCH pattern cannot have predicates on elements other than its binding")
				}
			case RelElem:
				if value.Var != binding && (len(value.Types) > 0 || len(value.DynamicTypes) > 0 || len(value.Props) > 0 || value.Where != nil) {
					return fmt.Errorf("cypher: SEARCH MATCH pattern cannot have predicates on elements other than its binding")
				}
			}
		}
	}
	return nil
}

type searchPropertyConstraints struct {
	exact  bool
	inList bool
	lower  bool
	upper  bool
}

func validVectorSearchFilter(expr Expr, binding string) bool {
	constraints := make(map[string]searchPropertyConstraints)
	var validate func(Expr) bool
	validate = func(expr Expr) bool {
		if predicate, ok := expr.(BinExpr); ok && predicate.Op == "AND" {
			return validate(predicate.L) && validate(predicate.R)
		}
		predicate, ok := expr.(BinExpr)
		if !ok {
			return false
		}
		if predicate.Op == "IS NULL" || predicate.Op == "IS NOT NULL" {
			property, propertyOK := searchProperty(predicate.L, binding)
			return propertyOK && predicate.R == nil && addSearchPropertyConstraint(constraints, property, "exact")
		}
		switch predicate.Op {
		case "=", "<", "<=", ">", ">=", "IN":
		default:
			return false
		}
		_, leftOK := searchProperty(predicate.L, binding)
		_, rightOK := searchProperty(predicate.R, binding)
		if leftOK == rightOK {
			return false
		}
		if predicate.Op == "IN" && rightOK {
			return false
		}
		other := predicate.R
		property := ""
		if rightOK {
			other = predicate.L
			property, _ = searchProperty(predicate.R, binding)
		} else {
			property, _ = searchProperty(predicate.L, binding)
		}
		if exprReferencesVariable(other, binding) {
			return false
		}
		constraint := "exact"
		if predicate.Op == "IN" {
			constraint = "in"
		} else if predicate.Op == ">" || predicate.Op == ">=" {
			constraint = "lower"
			if rightOK {
				constraint = "upper"
			}
		} else if predicate.Op == "<" || predicate.Op == "<=" {
			constraint = "upper"
			if rightOK {
				constraint = "lower"
			}
		}
		return addSearchPropertyConstraint(constraints, property, constraint)
	}
	return validate(expr)
}

func addSearchPropertyConstraint(constraints map[string]searchPropertyConstraints, property, constraint string) bool {
	current := constraints[property]
	switch constraint {
	case "exact":
		if current.exact || current.inList || current.lower || current.upper {
			return false
		}
		current.exact = true
	case "in":
		if current.exact || current.lower || current.upper {
			return false
		}
		current.inList = true
	case "lower":
		if current.exact || current.inList || current.lower {
			return false
		}
		current.lower = true
	case "upper":
		if current.exact || current.inList || current.upper {
			return false
		}
		current.upper = true
	default:
		return false
	}
	constraints[property] = current
	return true
}

func searchProperty(expr Expr, binding string) (string, bool) {
	property, ok := expr.(PropExpr)
	if !ok {
		return "", false
	}
	variable, ok := property.Target.(VarExpr)
	return property.Key, ok && variable.Name == binding
}

func exprReferencesVariable(expr Expr, name string) bool {
	found := false
	walk(expr, func(value Expr) bool {
		if variable, ok := value.(VarExpr); ok && variable.Name == name {
			found = true
			return false
		}
		return true
	})
	return found
}

// analyzeCreate validates a CREATE clause: re-binding an existing node/rel is
// a VariableAlreadyBound error.
func analyzeCreate(s *semScope, c CreateClause) error {
	if c.written.form != nil {
		return c.written.form
	}
	s.redeclare(c.Patterns...)
	name := "CREATE"
	if c.Insert {
		name = "INSERT"
	}
	clause := s.startCreation(name, c.references, c.Patterns...)
	for i, p := range c.Patterns {
		clause.pattern = i
		if err := analyzePattern(s, p, clause, map[string]bool{}); err != nil {
			return err
		}
	}
	return c.written.shape
}

// analyzeMerge validates a MERGE clause.
func analyzeMerge(s *semScope, m MergeClause) error {
	if m.written.form != nil {
		return m.written.form
	}
	s.redeclare(m.Pattern)
	if err := analyzePattern(s, m.Pattern, s.startCreation("MERGE", m.references, m.Pattern), map[string]bool{}); err != nil {
		return err
	}
	if m.written.shape != nil {
		return m.written.shape
	}
	for _, it := range append(append([]SetItem{}, m.OnMatch...), m.OnCreate...) {
		if err := checkExpr(s, it.Target); err != nil {
			return err
		}
		if it.DynamicKey != nil {
			if err := checkExpr(s, it.DynamicKey); err != nil {
				return err
			}
		}
		if it.Kind != SetAddLabels {
			if err := checkExpr(s, it.Value); err != nil {
				return err
			}
		} else {
			for _, label := range it.DynamicLabels {
				if err := checkTokenNames(s, label); err != nil {
					return err
				}
			}
		}
		if err := checkSetTypes(s, it); err != nil {
			return err
		}
	}
	return nil
}

// analyzePatterns validates several patterns of one clause.
func analyzePatterns(s *semScope, pats []Pattern) error {
	// Track rel vars across patterns in the same clause for uniqueness, and
	// clause-local declarations for redeclaration checks (Create1[15]).
	relVars := map[string]bool{}
	declared := map[string]bool{}
	for _, p := range pats {
		// Within one pattern, a rel var may appear only once.
		seen := map[string]bool{}
		for _, el := range p.Elements {
			if re, ok := el.(RelElem); ok {
				if re.Var != "" {
					if (seen[re.Var] || relVars[re.Var]) && s.cypherVersion != "25" {
						if p.ShortestPath != "" {
							return boundInShortestPath(re.Var, p.ShortestPath)
						}
						return fmt.Errorf("cypher: variable %q already bound (relationship reused)", re.Var)
					}
					seen[re.Var] = true
					relVars[re.Var] = true
				}
			}
		}
		if err := analyzePattern(s, p, nil, declared); err != nil {
			return err
		}
	}
	return nil
}

// analyzePattern takes the clause that creates the pattern, or nil for a match.
func analyzePattern(s *semScope, p Pattern, clause *creation, declared map[string]bool) error {
	return analyzePatternMode(s, p, clause, declared, false)
}

func analyzePatternMode(s *semScope, p Pattern, clause *creation, declared map[string]bool, quantifiedIteration bool) error {
	create := clause != nil
	if p.Quantified != nil {
		if p.Prefix != nil {
			if err := analyzePattern(s, *p.Prefix, nil, declared); err != nil {
				return err
			}
		}
		if err := validateQuantifiedPatternBody(p.Quantified.Pattern); err != nil {
			return err
		}
		outer := cloneVars(s.vars)
		if err := analyzePatternMode(s, p.Quantified.Pattern, nil, declared, true); err != nil {
			return err
		}
		if p.Quantified.Where != nil {
			if err := checkPredicate(s, p.Quantified.Where); err != nil {
				return err
			}
		}
		for _, group := range quantifiedPatternGroups(p.Quantified.Pattern) {
			if variable, ok := s.vars[group.name]; ok && (variable.kind == "node" || variable.kind == "rel") {
				variable.kind = "list"
				variable.groupElement = group.kind
				if _, bound := outer[group.name]; !bound {
					variable.cypherType = "LIST<" + variableType(semVar{kind: group.kind}) + ">"
				}
				s.vars[group.name] = variable
			}
		}
		for _, name := range p.pathNames() {
			if s.has(name) {
				return s.wrongPathVariable(name)
			}
			s.vars[name] = semVar{kind: "path"}
		}
		if p.Where != nil {
			return checkPredicate(s, p.Where)
		}
		return nil
	}
	if create && p.Where != nil {
		return fmt.Errorf("cypher: parenthesized path predicates are only valid in MATCH")
	}
	if p.SubpathVar != "" {
		if s.has(p.SubpathVar) || declared[p.SubpathVar] {
			return s.wrongPathVariable(p.SubpathVar)
		}
		for _, element := range p.Elements {
			switch value := element.(type) {
			case NodeElem:
				if value.Var == p.SubpathVar {
					return wrongVariable(p.SubpathVar, useBefore)
				}
			case RelElem:
				if value.Var == p.SubpathVar {
					return wrongVariable(p.SubpathVar, useBefore)
				}
			}
		}
	}
	if p.Prefix != nil {
		if err := analyzePattern(s, *p.Prefix, nil, declared); err != nil {
			return err
		}
	}
	// Element predicates are validated after the whole path has declared its
	// variables. Cypher lets an inline predicate reference variables in scope in
	// that containing path, including elements matched before this element.
	outerVars := cloneVars(s.vars)
	// Validate node/rel property expressions first (in current scope).
	labels, values := s, s
	if create {
		labels, values = s.creationScope(clause, true), s.creationScope(clause, false)
	}
	for _, el := range p.Elements {
		if relationship, ok := el.(RelElem); ok && relationship.LegacyVarLength && relationship.Where != nil {
			return &placedError{
				place: place{offset: -1}, about: relationship.Where, code: "42N37",
				message: "Relationship pattern predicates are not supported for variable-length relationships.",
			}
		}
	}
	for _, el := range p.Elements {
		switch e := el.(type) {
		case NodeElem:
			if e.LabelExpr != nil {
				if err := checkPatternLabels(labels, *e.LabelExpr, create); err != nil {
					return err
				}
			}
			for _, v := range e.DynamicLabels {
				if err := checkPatternTokenNames(labels, v, create); err != nil {
					return err
				}
			}
			for _, v := range e.Props {
				if err := checkExpr(values, v); err != nil {
					return err
				}
			}
			if e.PropsMap != nil {
				if err := checkStaticType(values, e.PropsMap, "MAP", "NODE", "RELATIONSHIP"); err != nil {
					return err
				}
			}
		case RelElem:
			if expression, ok := relTypeExpression(e); ok {
				if err := checkPatternLabels(labels, expression, create); err != nil {
					return err
				}
				e.DynamicTypes = nil
			}
			for _, v := range e.DynamicTypes {
				if err := checkPatternTokenNames(labels, v, create); err != nil {
					return err
				}
			}
			for _, v := range e.Props {
				if err := checkExpr(values, v); err != nil {
					return err
				}
			}
			if e.PropsMap != nil {
				if err := checkStaticType(values, e.PropsMap, "MAP", "NODE", "RELATIONSHIP"); err != nil {
					return err
				}
			}
		}
	}
	// A path variable cannot also name a node/relationship in the same pattern.
	if p.PathVar != "" {
		if p.Prefix != nil {
			if _, exists := patternVars(*p.Prefix)[p.PathVar]; exists {
				return fmt.Errorf("cypher: path variable %q reused in its pattern", p.PathVar)
			}
		}
		for _, el := range p.Elements {
			if ne, ok := el.(NodeElem); ok && ne.Var == p.PathVar {
				return wrongVariable(p.PathVar, useBefore)
			}
			if re, ok := el.(RelElem); ok && re.Var == p.PathVar {
				return wrongVariable(p.PathVar, useBefore)
			}
		}
	}
	single := len(p.Elements) == 1
	// Bind or validate each element var.
	for _, el := range p.Elements {
		switch e := el.(type) {
		case NodeElem:
			if e.Var == "" {
				continue
			}
			defined := s.has(e.Var)
			if defined && !create {
				if err := s.referCreated(e.Var); err != nil {
					return err
				}
			}
			// A statically-known non-node cannot be used as a node (Neo4j
			// VariableTypeConflict).
			if defined {
				if create && (single || e.constrained()) {
					return alreadyBound(e, single, clause)
				}
				variable := s.vars[e.Var]
				if inQuantified := quantifiedIteration && variable.groupElement == "node"; !(variable.kind == "list" && inQuantified) {
					if err := s.checkPatternVariable(e.Var, "NODE", variable); err != nil {
						return err
					}
				}
			}
			// A node is a reference anchor (not a declaration) only when it is bare — no labels and no properties — sits in a multi-element
			// pattern, and its variable is already defined; every other named or constrained node declares a new binding.
			isAnchor := !single && defined && !e.constrained() && e.Where == nil
			if isAnchor {
				delete(s.redeclarable, e.Var)
				continue // reference anchor; nothing new bound
			}
			if defined {
				continue // MATCH reuse is a filter.
			}
			if create {
				declared[e.Var] = true
			}
			s.vars[e.Var] = semVar{kind: "node"}
		case RelElem:
			if e.Var == "" {
				continue
			}
			if declared[e.Var] {
				return wrongVariable(e.Var, lastUse)
			}
			if s.has(e.Var) {
				// A bound relationship cannot be re-bound in CREATE/MERGE.
				if create {
					return wrongVariable(e.Var, lastUse)
				}
				// A statically-known non-relationship cannot be used as a rel, except
				// that a bound relationship list may drive a variable-length traversal
				// or a relationship group list may equijoin another quantified path.
				variable := s.vars[e.Var]
				if !(quantifiedIteration && variable.kind == "list" && variable.groupElement == "rel") {
					expected := "RELATIONSHIP"
					if e.VarLength {
						expected = "LIST<RELATIONSHIP>"
					}
					if err := s.checkPatternVariable(e.Var, expected, variable); err != nil {
						if p.ShortestPath != "" && variable.kind == "rel" {
							return boundInShortestPath(e.Var, p.ShortestPath)
						}
						return err
					}
				}
				continue // MATCH reuse is a filter.
			}
			if create {
				declared[e.Var] = true
			}
			variable := semVar{kind: "rel"}
			if e.VarLength {
				variable = semVar{kind: "list", cypherType: "LIST<RELATIONSHIP>"}
			}
			s.vars[e.Var] = variable
		}
	}
	for _, name := range p.pathNames() {
		if s.has(name) {
			return s.wrongPathVariable(name)
		}
		s.vars[name] = semVar{kind: "path"}
	}
	// Inline predicates are checked after bindings are analyzed. In a quantified
	// path, each iteration exposes its local variables. In a regular path, expose
	// the containing query scope and all named elements in the path, but not the
	// path variable itself (which is produced only after the path has matched).
	pathPredicateVars := cloneVars(outerVars)
	for _, el := range p.Elements {
		switch e := el.(type) {
		case NodeElem:
			if variable, ok := s.vars[e.Var]; e.Var != "" && ok {
				pathPredicateVars[e.Var] = variable
			}
		case RelElem:
			if variable, ok := s.vars[e.Var]; e.Var != "" && ok {
				pathPredicateVars[e.Var] = variable
			}
		}
	}
	for _, el := range p.Elements {
		var predicate Expr
		switch e := el.(type) {
		case NodeElem:
			predicate = e.Where
		case RelElem:
			predicate = e.Where
		}
		if predicate != nil {
			predicateScope := s
			if !quantifiedIteration {
				predicateScope = childSemScope(s)
				predicateScope.vars = cloneVars(pathPredicateVars)
			}
			if rel, ok := el.(RelElem); ok && rel.VarLength && rel.Var != "" {
				predicateScope.vars[rel.Var] = semVar{kind: "rel"} // each relationship of the list
			}
			if err := checkPredicate(predicateScope, predicate); err != nil {
				return err
			}
		}
	}
	if p.Where != nil {
		if err := checkPredicate(s, p.Where); err != nil {
			return err
		}
	}
	return nil
}

// validateQuantifiedPatternBody enforces Neo4j's prohibition on nesting a
// quantified relationship or quantified path pattern inside the repeated
// path. Quantifiers inside boolean subqueries in the WHERE expression are not
// part of this pattern body and are therefore validated independently.
func validateQuantifiedPatternBody(pattern Pattern) error {
	if pattern.Quantified != nil {
		return fmt.Errorf("cypher: quantified path patterns cannot be nested")
	}
	for _, element := range pattern.Elements {
		if relationship, ok := element.(RelElem); ok && relationship.VarLength {
			return fmt.Errorf("cypher: quantified relationships cannot be nested inside a quantified path pattern")
		}
	}
	return nil
}

type quantifiedGroupVariable struct {
	name string
	kind string
}

func quantifiedPatternGroups(pattern Pattern) []quantifiedGroupVariable {
	seen := make(map[string]bool)
	var groups []quantifiedGroupVariable
	for _, element := range pattern.Elements {
		var name, kind string
		switch value := element.(type) {
		case NodeElem:
			name, kind = value.Var, "node"
		case RelElem:
			name, kind = value.Var, "rel"
		}
		if name != "" && !seen[name] {
			seen[name] = true
			groups = append(groups, quantifiedGroupVariable{name: name, kind: kind})
		}
	}
	return groups
}

// checkPatternLabels checks a label expression in a pattern. In a predicate,
// the types of the names are only checked when the query runs.
func checkPatternLabels(s *semScope, expr LabelExpr, create bool) error {
	for _, operand := range []*LabelExpr{expr.Left, expr.Right} {
		if operand != nil {
			if err := checkPatternLabels(s, *operand, create); err != nil {
				return err
			}
		}
	}
	if expr.Op == "dynamic" {
		return checkPatternTokenNames(s, expr.Dynamic, create)
	}
	return checkLabelExpr(s, expr)
}

func checkPatternTokenNames(s *semScope, names Expr, create bool) error {
	if _, isParameter := names.(ParamExpr); isParameter && !create {
		return nil // Neo4j checks it when the query runs
	}
	return checkTokenNames(s, names)
}

// checkTokenNames checks the expression in $(expression).
func checkTokenNames(s *semScope, names Expr) error {
	if err := checkExpr(s, names); err != nil {
		return err
	}
	return checkStaticType(s, names, "STRING", "LIST<STRING>")
}

func checkLabelExpr(s *semScope, expr LabelExpr) error {
	switch expr.Op {
	case "wildcard":
		return nil
	case "dynamic":
		return checkExpr(s, expr.Dynamic)
	case "not":
		return checkLabelExpr(s, *expr.Left)
	case "and", "or":
		if err := checkLabelExpr(s, *expr.Left); err != nil {
			return err
		}
		return checkLabelExpr(s, *expr.Right)
	case "name":
		return nil
	default:
		return fmt.Errorf("cypher: unknown label expression %q", expr.Op)
	}
}

// layerAliases returns a fresh scope holding base.vars (when includeBase is set) plus the projected aliases, which shadow incoming
// variables of the same name. ORDER BY and WHERE share this construction; they differ only in whether
// the incoming variables remain visible.
func layerAliases(base *semScope, nextVars map[string]semVar, includeBase bool) *semScope {
	sc := childSemScope(base)
	if includeBase {
		for n, v := range base.vars {
			sc.vars[n] = v
		}
	}
	for n, v := range nextVars {
		sc.vars[n] = v
	}
	return sc
}

// subqueryColumn returns the variable that a subquery gives under a name.
func subqueryColumn(inner *semScope, name string) semVar {
	if variable, ok := inner.vars[name]; ok {
		return variable
	}
	return semVar{kind: "value"}
}
