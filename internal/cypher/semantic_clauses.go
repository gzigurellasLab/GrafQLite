package cypher

import (
	"fmt"
	"slices"
	"sort"
	"strings"
)

func AnalyzeQuery(q *Query) error {
	return AnalyzeQueryWithInitialVariables(q, nil)
}

// AnalyzeQueryWithInitialVariables runs semantic analysis for a query whose
// first clause receives variables from a table-like source such as SHOW.
func AnalyzeQueryWithInitialVariables(q *Query, names []string) error {
	return analyzeQueryForVersion(q, names, "")
}

// analyzeQueryForVersion takes the Cypher version of a query that names none.
func analyzeQueryForVersion(q *Query, names []string, version string) (err error) {
	defer recoverPanic(&err)
	err = analyzeQueryWithInitialVariables(q, names, version)
	placeIn(err, q.text)
	check := func(tokens []token) error {
		query, err := parseTokens(q.text, tokens)
		if err != nil {
			return err
		}
		return analyzeQueryWithInitialVariables(query, names, version)
	}
	if placed, ok := err.(*placedError); ok && placed.name != "" {
		placed.locateName(q.text, check)
	} else if ok && placed.about != nil {
		placed.locateExpression(q.text, check)
	}
	return syntaxError(err)
}

func analyzeQueryWithInitialVariables(q *Query, names []string, version string) error {
	// Database/admin statements are dispatched by the DBMS before regular
	// semantic analysis. If one reaches this data-query path as a syntax-only
	// NoopClause, accepting it would falsely report success without applying
	// the requested operation. EXPLAIN/PROFILE retain their dedicated plan path.
	if q != nil && !q.Explain && !q.Profile && !topLevelAdministrativeNoop(q) {
		if err := rejectInertAdminQuery(q); err != nil {
			return err
		}
	}
	if err := validateTransactionalSubqueryPlacement(q); err != nil {
		return err
	}
	if err := checkUnionMixing(q); err != nil {
		return err
	}
	if err := checkQueryParts(q); err != nil {
		return err
	}
	scope := newSemScope()
	scope.cypherVersion = version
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

// validateTransactionalSubqueryPlacement enforces the query-context
// restrictions of CALL { ... } IN TRANSACTIONS before execution. Inner
// transactions cannot be nested, placed in a UNION branch, or started after
// a write in the surrounding non-transactional query.
func validateTransactionalSubqueryPlacement(q *Query) error {
	if q == nil || !HasTransactionalSubquery(q) {
		return nil
	}
	if q.UnionLeft != nil {
		if err := validateTransactionalSubqueryPlacement(q.UnionLeft); err != nil {
			return err
		}
	}
	if q.Union != nil {
		return fmt.Errorf("cypher: CALL { ... } IN TRANSACTIONS is not supported in UNION")
	}
	if err := validateTransactionalClauses(q.Clauses, false); err != nil {
		return err
	}
	return validateTransactionalSubqueryPlacement(q.NextQuery)
}

func validateTransactionalClauses(clauses []Clause, insideCall bool) error {
	writeSeen := false
	for _, clause := range clauses {
		if union, ok := clause.(UnionClause); ok {
			for _, part := range union.Parts() {
				if err := validateTransactionalClauses(part.Clauses, true); err != nil {
					return err
				}
			}
		}
		subquery, isSubquery := clause.(SubqueryClause)
		if isSubquery {
			if subquery.InTransactions {
				if insideCall {
					return fmt.Errorf("cypher: nested CALL { ... } IN TRANSACTIONS is not supported")
				}
				if writeSeen {
					return fmt.Errorf("cypher: CALL { ... } IN TRANSACTIONS cannot follow a write clause")
				}
			}
			if err := validateTransactionalClauses(subquery.Clauses, true); err != nil {
				return err
			}
			// Writes in an ordinary CALL are part of the outer transaction and
			// prohibit a later independent transactional subquery. Writes in an
			// IN TRANSACTIONS subquery are already independently committed.
			if !subquery.InTransactions && hasWriteClauses(subquery.Clauses) {
				writeSeen = true
			}
			continue
		}
		if hasWriteClauses([]Clause{clause}) {
			writeSeen = true
		}
	}
	return nil
}

// checkUnionMixing rejects a chain that mixes UNION and UNION ALL.
func checkUnionMixing(q *Query) error {
	if q == nil {
		return nil
	}
	seen := map[bool]bool{}
	for cur := q; cur != nil; cur = cur.Union {
		if cur.Union != nil {
			seen[cur.UnionAll] = true
		}
	}
	if seen[true] && seen[false] {
		return fmt.Errorf("cypher: cannot mix UNION and UNION ALL in the same query")
	}
	if err := checkUnionMixing(q.UnionLeft); err != nil {
		return err
	}
	if err := checkUnionMixing(q.Union); err != nil {
		return err
	}
	return checkUnionMixing(q.NextQuery)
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
	for _, c := range q.Clauses {
		if err := analyzeClause(s, c); err != nil {
			return err
		}
		if _, next := c.(NextClause); next {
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
		for _, name := range queryOutputColumns(&base) {
			if value, exists := s.vars[name]; exists {
				nextScope.vars[name] = value
			} else {
				nextScope.vars[name] = semVar{kind: "value"}
			}
		}
		if err := analyzeQuery(nextScope, q.NextQuery, nil); err != nil {
			return err
		}
	}
	return nil
}

func legacySubqueryImportingWith(clauses []Clause, outer map[string]semVar) (WithClause, bool) {
	first := 0
	if len(clauses) > 0 {
		if _, isUse := clauses[0].(UseClause); isUse {
			first++
		}
	}
	if first >= len(clauses) {
		return WithClause{}, false
	}
	with, ok := clauses[first].(WithClause)
	if !ok {
		return WithClause{}, false
	}
	projection := with.Projection
	if projection.Star && len(projection.Items) != 0 {
		return with, true
	}
	expressions := make([]Expr, 0, len(projection.Items)+4)
	for _, item := range projection.Items {
		expressions = append(expressions, item.Expr)
	}
	if projection.Where != nil {
		expressions = append(expressions, projection.Where)
	}
	if projection.Order != nil {
		for _, item := range projection.Order.Items {
			expressions = append(expressions, item.Expr)
		}
	}
	expressions = append(expressions, projection.Skip, projection.Limit)
	for _, expression := range expressions {
		for _, name := range exprVars(expression) {
			if _, exists := outer[name]; exists {
				return with, true
			}
		}
	}
	return WithClause{}, false
}

func validateLegacyImportingWith(with WithClause) error {
	p := with.Projection
	if p.Star || p.Distinct || p.Where != nil || p.Order != nil || p.Skip != nil || p.Limit != nil {
		return fmt.Errorf("cypher: importing WITH in a CALL subquery can contain only direct variable references")
	}
	for _, item := range p.Items {
		if _, ok := item.Expr.(VarExpr); !ok || item.Alias != "" {
			return fmt.Errorf("cypher: importing WITH in a CALL subquery can contain only direct variable references")
		}
	}
	return nil
}

func analyzeClause(s *semScope, c Clause) error {
	switch v := c.(type) {
	case MatchClause:
		return analyzeMatch(s, v)
	case CreateClause:
		if err := checkWritePatterns("CREATE", v.Patterns); err != nil {
			return err
		}
		return analyzeCreate(s, v)
	case MergeClause:
		if err := checkWritePatterns("MERGE", []Pattern{v.Pattern}); err != nil {
			return err
		}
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
		if _, imported := s.imported[v.As]; imported {
			return fmt.Errorf("cypher: scope-clause variable %q cannot be redeclared", v.As)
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
					return fmt.Errorf("cypher: FIELDTERMINATOR must be a single character")
				}
			}
		}
		if _, imported := s.imported[v.As]; imported {
			return fmt.Errorf("cypher: scope-clause variable %q cannot be redeclared", v.As)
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
			if _, exists := s.vars[item.Alias]; exists {
				return alreadyDeclared(0, item.Alias)
			}
			if _, duplicate := bindings[item.Alias]; duplicate {
				return alreadyDeclared(0, item.Alias)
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
		if _, imported := s.imported[v.Var]; imported {
			return fmt.Errorf("cypher: scope-clause variable %q cannot be redeclared", v.Var)
		}
		s.vars[v.Var] = semVar{kind: "value", cypherType: inferStaticListElementType(s, v.List)}
	case FilterClause:
		return checkPredicate(s, v.Expr)
	case UnionClause:
		return analyzeSubqueryUnion(s, v, false)
	case ConditionalClause:
		var output []string
		branches := append([]ConditionalBranch(nil), v.Branches...)
		for _, branch := range branches {
			if err := checkPredicate(s, branch.Condition); err != nil {
				return err
			}
			inner := cloneSemScope(s)
			if err := analyzeQuery(inner, branch.Query, nil); err != nil {
				return err
			}
			names := conditionalQueryOutputNames(branch.Query)
			if output == nil {
				output = names
			} else if !sameOutputNames(output, names) {
				return fmt.Errorf("cypher: all conditional branches must return the same columns")
			}
		}
		if v.Else != nil {
			inner := cloneSemScope(s)
			if err := analyzeQuery(inner, v.Else, nil); err != nil {
				return err
			}
			names := conditionalQueryOutputNames(v.Else)
			if !sameOutputNames(output, names) {
				return fmt.Errorf("cypher: all conditional branches must return the same columns")
			}
		}
		s.vars = make(map[string]semVar, len(output))
		for _, name := range output {
			s.vars[name] = semVar{kind: "value"}
		}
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
				if err := checkExpr(s, label); err != nil {
					return err
				}
			}
			if it.Kind != SetAddLabels {
				// A pattern expression is not allowed on the right-hand side
				// of a SET assignment.
				if hasPatternExpr(it.Value) {
					return fmt.Errorf("cypher: a pattern cannot be used on the right-hand side of SET")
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
				if err := checkExpr(s, label); err != nil {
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
				return fmt.Errorf("cypher: invalid DELETE: cannot delete a label")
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
		if _, ok := lookupProcedureForVersion(v.Proc, s.cypherVersion); !ok {
			return unknownProcedure(v.Proc)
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
		// An in-query call whose procedure produces output must explicitly YIELD the columns it exposes.
		outs, _ := procOutputs(v.Proc)
		if v.InQuery && len(outs) > 0 && len(v.Yields) == 0 && !v.YieldStar {
			return errorAt(v.at, "42N25", []any{listOfColumns(outs, "`")},
				"Procedure call inside a query does not support naming results implicitly (name explicitly using `YIELD` instead)")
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
			if _, bound := s.vars[n]; bound {
				at := v.at
				if i < len(v.Yields) {
					at = v.Yields[i].variableAt
				}
				return alreadyDeclared(at, n)
			}
			s.vars[n] = semVar{kind: "value", cypherType: types[n]}
		}
	case SubqueryClause:
		if err := rejectInertAdminQuery(&Query{Clauses: v.Clauses}); err != nil {
			return err
		}
		if err := checkExpr(s, v.BatchSize); err != nil {
			return err
		}
		if transactionalBatchSizeReferencesVariable(s, v.BatchSize) {
			return fmt.Errorf("cypher: transaction batch size expression cannot reference variables")
		}
		if err := checkExpr(s, v.Concurrency); err != nil {
			return err
		}
		if err := checkExpr(s, v.RetryFor); err != nil {
			return err
		}
		if v.OnError == "RETRY" && transactionalBatchSizeReferencesVariable(s, v.RetryFor) {
			return fmt.Errorf("cypher: retry duration expression cannot reference variables")
		}
		if v.DisjointMode != "" && !v.Concurrent {
			return fmt.Errorf("cypher: DISJOINT BY requires concurrent transactions")
		}
		if v.ReportStatus != "" {
			effectiveMode := v.OnError
			if effectiveMode == "" {
				effectiveMode = "FAIL"
			}
			if effectiveMode == "RETRY" {
				effectiveMode = v.RetryThen
				if effectiveMode == "" {
					effectiveMode = "FAIL"
				}
			}
			if effectiveMode == "FAIL" && !transactionalReportStatusAllowed(v.OnError) {
				return fmt.Errorf("cypher: REPORT STATUS can only be used when errors continue or break")
			}
			if s.has(v.ReportStatus) {
				return alreadyDeclared(0, v.ReportStatus)
			}
			for _, output := range subqueryOutputNames(v.Clauses) {
				if output == v.ReportStatus {
					return alreadyDeclared(0, v.ReportStatus)
				}
			}
		}
		if union, ok := subqueryUnion(v.Clauses); ok {
			if len(v.DisjointBy) > 0 {
				return fmt.Errorf("cypher: DISJOINT BY cannot be combined with UNION in the subquery")
			}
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
		// The subquery can read the current scope (including variables imported
		// with WITH); analyze it against a copy so its bindings do not leak until
		// the subquery's final RETURN exposes them.
		inner := childSemScope(s)
		if v.HasScopeClause && v.Scope == nil {
			for name, value := range s.vars {
				inner.vars[name] = value
				inner.imported[name] = value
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
		} else if importingWith, ok := legacySubqueryImportingWith(v.Clauses, s.vars); ok {
			if err := validateLegacyImportingWith(importingWith); err != nil {
				return err
			}
			// Legacy CALL { ... } imports outer variables only through an
			// importing WITH at the beginning of the subquery (optionally after
			// USE). Do not treat the absence of a scope clause as CALL (*).
			for _, item := range importingWith.Items {
				variable := item.Expr.(VarExpr) // validated above as a direct reference
				inner.vars[variable.Name] = s.vars[variable.Name]
			}
		}
		for _, expression := range v.DisjointBy {
			if expressionContainsSubquery(expression) {
				return fmt.Errorf("cypher: DISJOINT BY expressions cannot contain subqueries")
			}
			if err := checkExpr(inner, expression); err != nil {
				return err
			}
		}
		if err := analyzeQuery(inner, &Query{Clauses: v.Clauses}, nil); err != nil {
			return err
		}
		for _, name := range subqueryOutputNames(v.Clauses) {
			if _, bound := s.vars[name]; bound {
				return alreadyDeclared(0, name)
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
// variables that it imports, and adds the common output to the scope. In an
// expression, UNION ALL can combine parts without RETURN.
func analyzeSubqueryUnion(s *semScope, union UnionClause, expression bool) error {
	if err := checkUnionMixing(union.Query); err != nil {
		return err
	}
	var output []string
	columns := map[string]semVar{}
	for i, part := range union.Parts() {
		scope := cloneSemScope(s)
		if expression {
			scope = childSemScope(s)
			scope.vars = cloneVars(s.vars)
			if err := analyzeQuery(scope, &Query{Clauses: part.Clauses}, nil); err != nil {
				return err
			}
		} else if err := analyzeClause(scope, part); err != nil {
			return err
		}
		var names []string
		last := part.Clauses[len(part.Clauses)-1]
		if returned, ok := last.(ReturnClause); ok {
			names = subqueryOutputNames(part.Clauses)
			if returned.Star {
				for name := range scope.vars {
					if !s.has(name) && !slices.Contains(names, name) {
						names = append(names, name)
					}
				}
			}
		} else if expression && !union.Query.UnionAll {
			return fmt.Errorf("cypher: each part of UNION in a subquery expression must end with RETURN")
		}
		sort.Strings(names)
		if i == 0 {
			output = names
		} else if !slices.Equal(output, names) {
			return fmt.Errorf("cypher: all parts of a UNION must return the same column names")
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

// transactionalBatchSizeReferencesVariable enforces Neo4j's static-evaluation
// restriction on OF <expression>: the batch size cannot reference query
// variables. Track comprehension/reducer locals so their bound names are not
// mistaken for references to the surrounding query scope.
func transactionalBatchSizeReferencesVariable(scope *semScope, expression Expr) bool {
	var visit func(Expr, map[string]bool) bool
	visit = func(expression Expr, shadowed map[string]bool) bool {
		if expression == nil {
			return false
		}
		uses := func(values ...Expr) bool {
			for _, value := range values {
				if visit(value, shadowed) {
					return true
				}
			}
			return false
		}
		bind := func(names ...string) map[string]bool {
			locals := make(map[string]bool, len(shadowed)+len(names))
			for name, local := range shadowed {
				locals[name] = local
			}
			for _, name := range names {
				if name != "" {
					locals[name] = true
				}
			}
			return locals
		}
		switch value := expression.(type) {
		case VarExpr:
			return !shadowed[value.Name] && scope != nil && scope.has(value.Name)
		case ListCompExpr:
			if visit(value.In, shadowed) {
				return true
			}
			locals := bind(value.Var)
			return usesWith(locals, visit, value.Where, value.Result)
		case MapCompExpr:
			if visit(value.In, shadowed) {
				return true
			}
			locals := bind(value.KeyVar, value.ValueVar)
			return usesWith(locals, visit, value.Where, value.Key, value.Value)
		case PredCallExpr:
			if visit(value.List, shadowed) {
				return true
			}
			return visit(value.Where, bind(value.Var))
		case ReduceExpr:
			if uses(value.Init, value.List) {
				return true
			}
			return visit(value.Body, bind(value.AccVar, value.ListVar))
		case AllReduceExpr:
			if uses(value.Init, value.List) {
				return true
			}
			return usesWith(bind(value.AccVar, value.ListVar), visit, value.Step, value.Predicate)
		case PatternExpr, PatternCompExpr, SubqueryExpr:
			// These expression forms execute graph-pattern/subquery work and
			// therefore cannot provide a graph-independent batch-size value.
			return true
		case ExistsExpr:
			return true
		case CallExpr:
			for _, argument := range value.Args {
				if visit(argument, shadowed) {
					return true
				}
			}
			return false
		case CaseExpr:
			if visit(value.Operand, shadowed) {
				return true
			}
			for _, branch := range value.Whens {
				if visit(branch.When, shadowed) || visit(branch.Then, shadowed) {
					return true
				}
				for _, comparator := range branch.Comparisons {
					if visit(comparator.Value, shadowed) {
						return true
					}
				}
			}
			return visit(value.Else, shadowed)
		case LabeledExpr:
			return visit(value.Value, shadowed)
		case HasLabelExpr:
			return visit(VarExpr{Name: value.Var}, shadowed)
		case TypePredicate:
			return visit(value.Value, shadowed)
		default:
			found := false
			exprChildren(expression, func(child Expr) {
				if !found && visit(child, shadowed) {
					found = true
				}
			})
			return found
		}
	}
	return visit(expression, map[string]bool{})
}

func usesWith(shadowed map[string]bool, visit func(Expr, map[string]bool) bool, expressions ...Expr) bool {
	for _, expression := range expressions {
		if visit(expression, shadowed) {
			return true
		}
	}
	return false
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

func transactionalReportStatusAllowed(mode string) bool {
	switch mode {
	case "CONTINUE", "BREAK", "RETRY":
		return true
	default:
		return false
	}
}

func sameOutputNames(left, right []string) bool {
	if len(left) != len(right) {
		return false
	}
	for i := range left {
		if left[i] != right[i] {
			return false
		}
	}
	return true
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
			return conditionalQueryOutputNames(conditional.Branches[0].Query)
		}
	}
	return nil
}

func conditionalQueryOutputNames(query *Query) []string {
	if query == nil {
		return nil
	}
	return subqueryOutputNames(query.Clauses)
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
		if !hasOneNode(pattern) {
			return fmt.Errorf("cypher: a path pattern in MATCH must have at least one node, but every part of this one can be repeated 0 times")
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
	return nil
}

// analyzeMerge validates a MERGE clause.
func analyzeMerge(s *semScope, m MergeClause) error {
	// MERGE requires exactly one relationship type.
	for _, el := range m.Pattern.Elements {
		if re, ok := el.(RelElem); ok && len(re.Types)+len(re.DynamicTypes) != 1 {
			return fmt.Errorf("cypher: MERGE requires a single relationship type")
		}
	}
	s.redeclare(m.Pattern)
	if err := analyzePattern(s, m.Pattern, s.startCreation("MERGE", m.references, m.Pattern), map[string]bool{}); err != nil {
		return err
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
				if err := checkExpr(s, label); err != nil {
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
					if seen[re.Var] || relVars[re.Var] {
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
		if create {
			return fmt.Errorf("cypher: quantified paths are only valid in MATCH")
		}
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
		if p.PathVar != "" {
			if s.has(p.PathVar) {
				return fmt.Errorf("cypher: path variable %q already declared", p.PathVar)
			}
			s.vars[p.PathVar] = semVar{kind: "path"}
		}
		return nil
	}
	if create && p.Where != nil {
		return fmt.Errorf("cypher: parenthesized path predicates are only valid in MATCH")
	}
	if p.SubpathVar != "" {
		if create {
			return fmt.Errorf("cypher: shortest-path predicates are only valid in MATCH")
		}
		if s.has(p.SubpathVar) || declared[p.SubpathVar] {
			return fmt.Errorf("cypher: path variable %q already declared", p.SubpathVar)
		}
		for _, element := range p.Elements {
			switch value := element.(type) {
			case NodeElem:
				if value.Var == p.SubpathVar {
					return fmt.Errorf("cypher: path variable %q reused as a node", p.SubpathVar)
				}
			case RelElem:
				if value.Var == p.SubpathVar {
					return fmt.Errorf("cypher: path variable %q reused as a relationship", p.SubpathVar)
				}
			}
		}
	}
	if p.Prefix != nil {
		if create {
			return fmt.Errorf("cypher: quantified path continuations are only valid in MATCH")
		}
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
		switch e := el.(type) {
		case NodeElem:
			if create && e.Where != nil {
				return fmt.Errorf("cypher: inline node predicates are only valid in MATCH")
			}
			if e.LabelExpr != nil {
				if err := checkLabelExpr(labels, *e.LabelExpr); err != nil {
					return err
				}
			}
			for _, v := range e.DynamicLabels {
				if err := checkExpr(labels, v); err != nil {
					return err
				}
			}
			for _, v := range e.Props {
				if err := checkExpr(values, v); err != nil {
					return err
				}
			}
		case RelElem:
			if create && e.Where != nil {
				return fmt.Errorf("cypher: inline relationship predicates are only valid in MATCH")
			}
			if expression, ok := relTypeExpression(e); ok {
				if create {
					return fmt.Errorf("cypher: relationship type expressions are only valid in MATCH; CREATE and MERGE need one type")
				}
				if err := checkLabelExpr(labels, expression); err != nil {
					return err
				}
				e.DynamicTypes = nil
			}
			for _, v := range e.DynamicTypes {
				if err := checkExpr(labels, v); err != nil {
					return err
				}
			}
			for _, v := range e.Props {
				if err := checkExpr(values, v); err != nil {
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
				return fmt.Errorf("cypher: path variable %q reused as a node", p.PathVar)
			}
			if re, ok := el.(RelElem); ok && re.Var == p.PathVar {
				return fmt.Errorf("cypher: path variable %q reused as a relationship", p.PathVar)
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
				variable := s.vars[e.Var]
				switch k := variable.kind; k {
				case "list":
					if !quantifiedIteration || variable.groupElement != "node" {
						return fmt.Errorf("cypher: variable %q is a %s, not a node", e.Var, k)
					}
				case "path", "rel", "map", "scalar":
					return fmt.Errorf("cypher: variable %q is a %s, not a node", e.Var, k)
				}
				if variable.kind != "list" {
					if err := checkPatternVariable(e.Var, "NODE", variable); err != nil {
						return err
					}
				}
			}
			// A node is a reference anchor (not a declaration) only when it is bare — no labels and no properties — sits in a multi-element
			// pattern, and its variable is already defined; every other named or constrained node declares a new binding.
			isAnchor := !single && len(e.Labels) == 0 && len(e.DynamicLabels) == 0 && e.LabelExpr == nil && e.Props == nil && e.PropsMap == nil && e.Where == nil && defined
			if isAnchor {
				delete(s.redeclarable, e.Var)
				continue // reference anchor; nothing new bound
			}
			// Clause-local redeclaration is always an error.
			if declared[e.Var] {
				return fmt.Errorf("cypher: variable %q already declared", e.Var)
			}
			if defined {
				// In CREATE/MERGE a bound node cannot be re-declared.
				if create {
					return fmt.Errorf("cypher: variable %q already declared", e.Var)
				}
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
				return fmt.Errorf("cypher: variable %q already declared", e.Var)
			}
			if s.has(e.Var) {
				// A bound relationship cannot be re-bound in CREATE/MERGE.
				if create {
					return fmt.Errorf("cypher: variable %q already declared", e.Var)
				}
				// A statically-known non-relationship cannot be used as a rel, except
				// that a bound relationship list may drive a variable-length traversal
				// or a relationship group list may equijoin another quantified path.
				variable := s.vars[e.Var]
				if variable.kind != "rel" && !(variable.kind == "list" && (e.VarLength || quantifiedIteration && variable.groupElement == "rel")) {
					return fmt.Errorf("cypher: variable %q is a %s, not a relationship", e.Var, variable.kind)
				}
				if e.VarLength {
					if err := checkPatternVariable(e.Var, "LIST<RELATIONSHIP>", variable); err != nil {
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
	if p.PathVar != "" {
		if s.has(p.PathVar) {
			return fmt.Errorf("cypher: path variable %q already declared", p.PathVar)
		}
		s.vars[p.PathVar] = semVar{kind: "path"}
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
		predicateScope := s
		if p.SubpathVar != "" {
			predicateScope = childSemScope(s)
			predicateScope.vars = cloneVars(s.vars)
			predicateScope.vars[p.SubpathVar] = semVar{kind: "path"}
		}
		if err := checkPredicate(predicateScope, p.Where); err != nil {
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

// checkProjectionOrder validates each ORDER BY item of a projection. An aggregate in ORDER BY requires aggregation elsewhere in the
// projection; when the projection aggregates, an order-by item mixing an aggregate with other terms may only add simple references
// (anything more is ambiguous); and every item must type-check against the pre-distinct binding table. For a DISTINCT RETURN only the
// projected aliases remain visible; otherwise incoming variables are still in scope too.

// checkWritePatterns rejects pattern forms that only select existing data. The
// write executors ignore them, so they must not reach execution.
func checkWritePatterns(clause string, patterns []Pattern) error {
	for _, pattern := range patterns {
		if pattern.ShortestPath != "" {
			return fmt.Errorf("cypher: %s(...) cannot be used in a %s clause, but only in a MATCH clause.", pattern.ShortestPath, clause)
		}
		if pattern.PathSelector != "" {
			return fmt.Errorf("cypher: path selectors are only allowed in MATCH, not in CREATE or MERGE")
		}
		for _, element := range pattern.Elements {
			if node, ok := element.(NodeElem); ok && node.LabelExpr != nil {
				return fmt.Errorf("cypher: label expressions other than A&B and $all() are only allowed in MATCH, not in CREATE or MERGE")
			}
		}
	}
	return nil
}

// subqueryColumn returns the variable that a subquery gives under a name.
func subqueryColumn(inner *semScope, name string) semVar {
	if variable, ok := inner.vars[name]; ok {
		return variable
	}
	return semVar{kind: "value"}
}
