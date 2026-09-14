package cypher

// Semantic analysis: compile-time checks matching Neo4j's front-end so that
// queries which must fail (undefined variables, already-bound entities,
// column-name conflicts, …) are rejected even when the failing clause would
// see zero rows at runtime.

import (
	"fmt"
	"strings"
)

type semVar struct {
	kind string // "node", "rel", "value", "path"
}

type semScope struct {
	vars map[string]semVar
}

func newSemScope() *semScope { return &semScope{vars: map[string]semVar{}} }

func (s *semScope) has(name string) bool { _, ok := s.vars[name]; return ok }

// knownFunctions mirrors the scalar + aggregate functions dispatch so the
// front-end can raise UnknownFunction before execution.
var knownFunctions = buildKnownFunctionSet()

func buildKnownFunctionSet() map[string]bool {
	m := map[string]bool{}
	for name := range aggFunctions {
		m[name] = true
	}
	for _, name := range []string{
		"abs", "acos", "asin", "atan", "atan2", "btrim", "ceil", "char_length",
		"coalesce", "collflatten", "collindexof", "collinsert", "collmax",
		"collmin", "collremove", "collsort", "cos", "cosh", "cot", "coth", "date",
		"datetime", "degrees", "distance", "duration", "e", "elementid", "endnode",
		"exp", "floor", "format", "haversin", "head", "id", "isempty", "isnan",
		"keys", "labels", "last", "left", "length", "ln", "localdatetime",
		"localtime", "log", "log10", "ltrim", "nodes", "normalize", "nullif", "pi",
		"point", "point.distance", "properties", "radians", "rand", "randomuuid", "range",
		"relationships", "replace", "reverse", "right", "round", "rtrim", "sign",
		"sin", "sinh", "size", "split", "sqrt", "startnode", "stringindexof",
		"stringjoin", "stringregexreplace", "substring", "tail", "tan", "tanh",
		"time", "timestamp", "toboolean", "tobooleanlist", "tobooleanornull",
		"tofloat", "tofloatlist", "tofloatornull", "tointeger", "tointegerlist",
		"tointegerornull", "tolower", "tostring", "tostringlist", "tostringornull",
		"toupper", "trim", "type", "valuetype", "withinbbox", "durationbetween",
		"collflatten", "collindexof", "collinsert", "collmax", "collmin",
		"collremove", "collsort", "celldistinct", "celldistinctalias", "upper",
		"lower", "zoneddatetime", "zonedtime", "all", "any", "none", "single",
		"date.truncate",
		"datetime.truncate", "localdatetime.truncate", "localtime.truncate",
		"time.truncate", "duration.between", "duration.inseconds", "duration.indays", "duration.inmonths",
		"date.statement", "date.fromclock", "date.transaction",
		"datetime.fromclock", "localdatetime.fromclock", "localtime.fromclock",
		"time.fromclock", "date.realtime", "datetime.realtime",
		"date.transaction", "datetime.transaction", "datetime.statement",
		"datetime.realtime", "localtime.transaction", "localtime.statement",
		"localtime.realtime", "time.transaction", "time.statement", "time.realtime",
		"localdatetime.transaction", "localdatetime.statement", "localdatetime.realtime",
		"datetime.fromepoch",
		"localdatetime.fromepoch", "datetime.fromepochmillis",
		"localdatetime.fromepochmillis", "datetime.fromepochseconds",
		"localdatetime.fromepochseconds", "datetime.frommicroseconds",
		"localdatetime.frommicroseconds", "date.year", "date.quarter", "date.month",
		"date.week", "date.dayofquarter", "date.dayofweek", "date.dayofyear",
		"date.ordinalday", "date.weekday",
	} {
		m[name] = true
	}
	return m
}

// AnalyzeQuery runs compile-time semantic checks over a parsed query.
func AnalyzeQuery(q *Query) error {
	if err := checkUnionMixing(q); err != nil {
		return err
	}
	if err := analyzeQuery(newSemScope(), q); err != nil {
		return err
	}
	return nil
}

// checkUnionMixing rejects a chain that mixes UNION and UNION ALL.
func checkUnionMixing(q *Query) error {
	seen := map[bool]bool{}
	for cur := q; cur != nil; cur = cur.Union {
		if cur.Union != nil {
			seen[cur.UnionAll] = true
		}
	}
	if seen[true] && seen[false] {
		return fmt.Errorf("cypher: cannot mix UNION and UNION ALL in the same query")
	}
	return nil
}

func analyzeQuery(s *semScope, q *Query) error {
	for _, c := range q.Clauses {
		if err := analyzeClause(s, c); err != nil {
			return err
		}
	}
	if q.Union != nil {
		// UNION resets scope; column compatibility is validated at merge time.
		rs := newSemScope()
		if err := analyzeQuery(rs, q.Union); err != nil {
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
		s.vars[v.As] = semVar{kind: "value"}
	case SetClause:
		for _, it := range v.Items {
			if err := checkExpr(s, it.Target); err != nil {
				return err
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
		}
	case RemoveClause:
		for _, it := range v.Items {
			if err := checkExpr(s, it.Target); err != nil {
				return err
			}
			for _, label := range it.DynamicLabels {
				if err := checkExpr(s, label); err != nil {
					return err
				}
			}
		}
	case DeleteClause:
		for _, e := range v.Items {
			if err := checkExpr(s, e); err != nil {
				return err
			}
			// Deleting a label expression is invalid.
			if _, ok := e.(HasLabelExpr); ok {
				return fmt.Errorf("cypher: invalid DELETE: cannot delete a label")
			}
			// DELETE requires a node, relationship, or path (or list of them).
			if !isDeletableExpr(s, e) {
				return fmt.Errorf("cypher: invalid DELETE: expected a node, relationship, or path")
			}
		}
	case ForeachClause:
		if err := checkExpr(s, v.List); err != nil {
			return err
		}
		sub := newSemScope()
		sub.vars[v.Var] = semVar{kind: "value"}
		for _, u := range v.Updates {
			if err := analyzeClause(sub, u); err != nil {
				return err
			}
		}
	case CallClause:
		if _, ok := procOutputs(v.Proc); !ok && !isBuiltinProcedure(v.Proc) {
			return fmt.Errorf("cypher: procedure %q not found", v.Proc)
		}
		for _, a := range v.Args {
			if hasAggregateNoSubquery(a) {
				return fmt.Errorf("cypher: aggregation function cannot be used in a CALL argument")
			}
		}
		// An in-query call whose procedure produces output must explicitly YIELD the columns it exposes.
		outs, _ := procOutputs(v.Proc)
		if v.InQuery && len(outs) > 0 && len(v.Yields) == 0 && !v.YieldStar {
			return fmt.Errorf("cypher: procedure %q produces output; an in-query call must YIELD it", v.Proc)
		}

		// YIELD * is only valid for standalone calls, not when chaining into further clauses.
		if v.InQuery && v.YieldStar {
			return fmt.Errorf("cypher: cannot use YIELD * in an in-query call to procedure %q", v.Proc)
		}
		names, ok := procOutputs(v.Proc)
		if !ok && v.InQuery {
			return fmt.Errorf("cypher: procedure %q not found", v.Proc)
		}
		if len(names) == 0 {
			names = callOutputs(v.Proc)
		}
		exposed := make([]string, 0, len(v.Yields))
		for _, y := range v.Yields {
			nm := y.Col
			if nm == "" || !containsStr(names, nm) {
				return fmt.Errorf("cypher: procedure %q has no output column %q", v.Proc, y.Col)
			}
			if y.Alias != "" {
				if _, dup := s.vars[y.Alias]; dup && y.Alias != nm {
					// alias shadowing a bound variable is rejected by checkCallSemantics.
				}
				exposed = append(exposed, y.Alias)
			} else {
				exposed = append(exposed, nm)
			}
		}
		if len(exposed) == 0 {
			// No explicit yield (or YIELD *): every declared output column is bound.
			exposed = names
		}
		for _, n := range exposed {
			if _, bound := s.vars[n]; bound {
				return fmt.Errorf("cypher: variable %q is already bound", n)
			}
			s.vars[n] = semVar{kind: "value"}
		}
	case SubqueryClause:
		// The subquery can read the current scope (including variables imported
		// with WITH); analyze it against a copy so its bindings do not leak until
		// the subquery's final RETURN exposes them.
		inner := newSemScope()
		for name, value := range s.vars {
			inner.vars[name] = value
		}
		if err := analyzeQuery(inner, &Query{Clauses: v.Clauses}); err != nil {
			return err
		}
		for _, name := range subqueryOutputNames(v.Clauses) {
			if _, bound := s.vars[name]; bound {
				return fmt.Errorf("cypher: variable %q is already bound", name)
			}
			s.vars[name] = semVar{kind: "value"}
		}
	case NoopClause:
	}
	return nil
}

func subqueryOutputNames(clauses []Clause) []string {
	for i := len(clauses) - 1; i >= 0; i-- {
		if ret, ok := clauses[i].(ReturnClause); ok {
			names := make([]string, 0, len(ret.Items))
			for _, item := range ret.Items {
				if item.Alias != "" {
					names = append(names, item.Alias)
				} else if name := exprText(item.Expr); name != "" {
					names = append(names, name)
				}
			}
			return names
		}
	}
	return nil
}

// analyzeMatch validates a MATCH clause: bind pattern vars (reuse = filter),
// then validate the WHERE with the extended scope.
func analyzeMatch(s *semScope, m MatchClause) error {
	if err := analyzePatterns(s, m.Patterns, false); err != nil {
		return err
	}
	if m.Where != nil {
		return checkPredicate(s, m.Where)
	}
	return nil
}

// analyzeCreate validates a CREATE clause: re-binding an existing node/rel is
// a VariableAlreadyBound error.
func analyzeCreate(s *semScope, c CreateClause) error {
	for _, p := range c.Patterns {
		if err := analyzePattern(s, p, true, map[string]bool{}); err != nil {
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
	if err := analyzePattern(s, m.Pattern, true, map[string]bool{}); err != nil {
		return err
	}
	for _, it := range append(append([]SetItem{}, m.OnMatch...), m.OnCreate...) {
		if err := checkExpr(s, it.Target); err != nil {
			return err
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
	}
	return nil
}

// analyzePatterns validates several patterns of one clause.
func analyzePatterns(s *semScope, pats []Pattern, create bool) error {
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
		if err := analyzePattern(s, p, create, declared); err != nil {
			return err
		}
	}
	return nil
}

func analyzePattern(s *semScope, p Pattern, create bool, declared map[string]bool) error {
	// Validate node/rel property expressions first (in current scope).
	for _, el := range p.Elements {
		switch e := el.(type) {
		case NodeElem:
			for _, v := range e.DynamicLabels {
				if err := checkExpr(s, v); err != nil {
					return err
				}
			}
			for _, v := range e.Props {
				if err := checkExpr(s, v); err != nil {
					return err
				}
			}
		case RelElem:
			for _, v := range e.DynamicTypes {
				if err := checkExpr(s, v); err != nil {
					return err
				}
			}
			for _, v := range e.Props {
				if err := checkExpr(s, v); err != nil {
					return err
				}
			}
		}
	}
	// A path variable cannot also name a node/relationship in the same pattern.
	if p.PathVar != "" {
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
			// A statically-known non-node cannot be used as a node (Neo4j
			// VariableTypeConflict).
			if defined {
				switch k := s.vars[e.Var].kind; k {
				case "list", "path", "rel", "map", "scalar":
					return fmt.Errorf("cypher: variable %q is a %s, not a node", e.Var, k)
				}
			}
			// A node is a reference anchor (not a declaration) only when it is bare — no labels and no properties — sits in a multi-element
			// pattern, and its variable is already defined; every other named or constrained node declares a new binding.
			isAnchor := !single && len(e.Labels) == 0 && len(e.DynamicLabels) == 0 && e.Props == nil && defined
			if isAnchor {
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
				// that a bound list of relationships may drive a variable-length traversal.
				if k := s.vars[e.Var].kind; k != "rel" && !(k == "list" && e.VarLength) {
					return fmt.Errorf("cypher: variable %q is a %s, not a relationship", e.Var, k)
				}
				continue // MATCH reuse is a filter.
			}
			if create {
				declared[e.Var] = true
			}
			kind := "rel"
			if e.VarLength {
				kind = "list" // a var-length rel variable binds to a list of rels
			}
			s.vars[e.Var] = semVar{kind: kind}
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

// layerAliases returns a fresh scope holding base.vars (when includeBase is set) plus any projected aliases not already present, so an
// alias never shadows an incoming variable of the same name. ORDER BY and WHERE share this construction; they differ only in whether
// the incoming variables remain visible.
func layerAliases(base *semScope, nextVars map[string]semVar, includeBase bool) *semScope {
	sc := newSemScope()
	if includeBase {
		for n, v := range base.vars {
			sc.vars[n] = v
		}
	}
	for n, v := range nextVars {
		if _, exists := sc.vars[n]; !exists {
			sc.vars[n] = v
		}
	}
	return sc
}

// checkProjectionOrder validates each ORDER BY item of a projection. An aggregate in ORDER BY requires aggregation elsewhere in the
// projection; when the projection aggregates, an order-by item mixing an aggregate with other terms may only add simple references
// (anything more is ambiguous); and every item must type-check against the pre-distinct binding table. For a DISTINCT RETURN only the
// projected aliases remain visible; otherwise incoming variables are still in scope too.
func checkProjectionOrder(s *semScope, nextVars map[string]semVar, p Projection, projHasAgg bool, isReturn bool) error {
	if p.Order == nil {
		return nil
	}
	orderScope := layerAliases(s, nextVars, !p.Distinct || !isReturn)
	for _, it := range p.Order.Items {
		if !projHasAgg && hasAggregateNoSubquery(it.Expr) {
			return fmt.Errorf("cypher: aggregate functions in ORDER BY require aggregation in the projection")
		}
		if projHasAgg && hasAggregateNoSubquery(it.Expr) {
			for _, part := range orderNonAggParts(it.Expr) {
				switch part.(type) {
				case LitExpr, ParamExpr, VarExpr, PropExpr:
				default:
					return fmt.Errorf("cypher: ambiguous aggregation expression in ORDER BY")
				}
			}
		}
		if err := checkExpr(orderScope, it.Expr); err != nil {
			return err
		}
	}
	return nil
}

// checkProjectionWhere validates a WITH ... WHERE predicate. Both the incoming scope and the newly projected aliases are visible to
// the predicate (Neo4j allows either), so it is checked against their union with no shadowing.
func checkProjectionWhere(s *semScope, nextVars map[string]semVar, where Expr) error {
	if where == nil {
		return nil
	}
	whereScope := layerAliases(s, nextVars, true)
	return checkPredicate(whereScope, where)
}

// analyzeProjection validates RETURN/WITH items and updates the scope.
func analyzeProjection(s *semScope, p Projection, isReturn bool) error {
	if p.Star && isReturn && len(s.vars) == 0 {
		// RETURN * requires at least one variable in scope; WITH * with no
		// variables is a legal row passthrough.
		return fmt.Errorf("cypher: RETURN * is not allowed when there are no variables in scope")
	}
	seen := map[string]bool{}
	next := newSemScope()
	// AmbiguousAggregationExpression: a non-group-key variable mixed with an
	// aggregate inside a single computed (binary/unary) expression is invalid.
	if err := checkAmbiguousAggregation(p.Items); err != nil {
		return err
	}
	for _, it := range p.Items {
		// Pattern expressions are not allowed as projection items.
		if _, ok := it.Expr.(PatternExpr); ok {
			return fmt.Errorf("cypher: a pattern cannot be used in a RETURN/WITH projection")
		}
		if err := checkExpr(s, it.Expr); err != nil {
			return err
		}
		name := it.Alias
		if name == "" {
			if ve, ok := it.Expr.(VarExpr); ok {
				name = ve.Name
			}
		}
		if !isReturn {
			// WITH items that are bare expressions need an alias.
			if name == "" {
				return fmt.Errorf("cypher: expression in WITH must be aliased (use AS)")
			}
		}
		if name != "" {
			if seen[name] {
				return fmt.Errorf("cypher: multiple result columns with the same name are not allowed (column %q)", name)
			}
			seen[name] = true
			next.vars[name] = semVar{kind: inferredKind(s, it.Expr)}
		}
	}
	if p.Star {
		for name, v := range s.vars {
			next.vars[name] = v
		}
	}
	projHasAgg := false
	for _, it := range p.Items {
		if hasAggregateNoSubquery(it.Expr) {
			projHasAgg = true
		}
	}
	if err := checkProjectionOrder(s, next.vars, p, projHasAgg, isReturn); err != nil {
		return err
	}
	if err := checkProjectionWhere(s, next.vars, p.Where); err != nil {
		return err
	}
	if !isReturn {
		*s = *next
	} else {
		s.vars = next.vars
	}
	return nil
}

// checkExpr validates every variable reference in e is in scope, descending
// into local-binding constructs (list comps, predicates, reduce).
func checkExpr(s *semScope, e Expr) error {
	if e == nil {
		return nil
	}
	switch v := e.(type) {
	case VarExpr:
		if !s.has(v.Name) {
			return fmt.Errorf("cypher: variable %q not defined", v.Name)
		}
	case PropExpr:
		if ve, ok := v.Target.(VarExpr); ok {
			if sv, ok := s.vars[ve.Name]; ok && sv.kind == "path" {
				// A path has no properties; accessing .name on a path fails.
				return fmt.Errorf("cypher: cannot access property on a path (variable %q)", ve.Name)
			}
		}
		if err := checkExpr(s, v.Target); err != nil {
			return err
		}
	case IndexExpr:
		if err := checkExpr(s, v.Target); err != nil {
			return err
		}
		return checkExpr(s, v.Index)
	case SliceExpr:
		if err := checkExpr(s, v.Target); err != nil {
			return err
		}
		if err := checkExpr(s, v.From); err != nil {
			return err
		}
		return checkExpr(s, v.To)
	case ListExpr:
		for _, el := range v.Elems {
			if err := checkExpr(s, el); err != nil {
				return err
			}
		}
	case MapExpr:
		for _, el := range v.Vals {
			if err := checkExpr(s, el); err != nil {
				return err
			}
		}
	case MapProjectionExpr:
		if err := checkExpr(s, v.Source); err != nil {
			return err
		}
		for _, entry := range v.Entries {
			if err := checkExpr(s, entry.Expr); err != nil {
				return err
			}
		}
	case ListCompExpr:
		// Aggregates may appear in the iterable (e.g. [x IN collect(p) | ...]) but
		// not in the WHERE or result clauses.
		if hasAggregateNoSubquery(v.Where) || hasAggregateNoSubquery(v.Result) {
			return fmt.Errorf("cypher: aggregate functions are not allowed in list comprehensions")
		}
		if err := checkExpr(s, v.In); err != nil {
			return err
		}
		sub := newSemScope()
		sub.vars = cloneVars(s.vars) // comprehension body sees outer variables
		sub.vars[v.Var] = semVar{kind: "value"}
		if err := checkExpr(sub, v.Where); err != nil {
			return err
		}
		return checkExpr(sub, v.Result)
	case PatternCompExpr:
		sub := newSemScope()
		sub.vars = cloneVars(s.vars)
		if err := analyzePattern(sub, v.Pattern, false, map[string]bool{}); err != nil {
			return err
		}
		if v.Pattern.PathVar != "" {
			sub.vars[v.Pattern.PathVar] = semVar{kind: "path"}
		}
		if err := checkExpr(sub, v.Where); err != nil {
			return err
		}
		return checkExpr(sub, v.Result)
	case CaseExpr:
		if err := checkExpr(s, v.Operand); err != nil {
			return err
		}
		for _, w := range v.Whens {
			if err := checkExpr(s, w.When); err != nil {
				return err
			}
			if err := checkExpr(s, w.Then); err != nil {
				return err
			}
		}
		return checkExpr(s, v.Else)
	case BinExpr:
		if err := checkExpr(s, v.L); err != nil {
			return err
		}
		return checkExpr(s, v.R)
	case UnExpr:
		return checkExpr(s, v.X)
	case CallExpr:
		return checkCallExpr(s, v)
	case ExistsExpr:
		return checkExpr(s, v.Arg)
	case PredCallExpr:
		if err := checkExpr(s, v.List); err != nil {
			return err
		}
		sub := newSemScope()
		sub.vars = cloneVars(s.vars) // quantifier body sees outer variables
		sub.vars[v.Var] = semVar{kind: "value"}
		return checkExpr(sub, v.Where)
	case HasLabelExpr:
		if !s.has(v.Var) {
			return fmt.Errorf("cypher: variable %q not defined", v.Var)
		}
	case ReduceExpr:
		if err := checkExpr(s, v.Init); err != nil {
			return err
		}
		if err := checkExpr(s, v.List); err != nil {
			return err
		}
		sub := newSemScope()
		sub.vars = cloneVars(s.vars) // reduce body sees outer variables
		sub.vars[v.AccVar] = semVar{kind: "value"}
		sub.vars[v.ListVar] = semVar{kind: "value"}
		return checkExpr(sub, v.Body)
	case SubqueryExpr:
		return checkSubqueryExpr(s, v)
	case PatternExpr:
		// A pattern predicate cannot introduce new (unbound) variables.
		for _, el := range v.Pattern.Elements {
			if ne, ok := el.(NodeElem); ok && ne.Var != "" && !s.has(ne.Var) {
				return fmt.Errorf("cypher: variable %q not defined", ne.Var)
			}
			if re, ok := el.(RelElem); ok && re.Var != "" && !s.has(re.Var) {
				return fmt.Errorf("cypher: variable %q not defined", re.Var)
			}
		}
		sub := newSemScope()
		sub.vars = cloneVars(s.vars)
		return analyzePattern(sub, v.Pattern, false, map[string]bool{})
	case StarExpr, LitExpr, ParamExpr:
	}
	return nil
}

// checkCallExpr validates a function call expression: the name must be known, every argument must itself be valid, size() rejects bare patterns, aggregates may not embed rand(), and the argument types must match.
func checkCallExpr(s *semScope, v CallExpr) error {
	if !knownFunctions[v.Name] {
		return fmt.Errorf("cypher: unknown function %q()", v.Name)
	}
	for _, a := range v.Args {
		if err := checkExpr(s, a); err != nil {
			return err
		}
	}
	// size() rejects a bare pattern argument (use a pattern comprehension instead).
	if v.Name == "size" {
		for _, a := range v.Args {
			if _, ok := a.(PatternExpr); ok {
				return fmt.Errorf("cypher: size() does not accept a pattern argument")
			}
		}
	}
	if aggFunctions[v.Name] {
		for _, a := range v.Args {
			if containsRand(a) {
				return fmt.Errorf("cypher: non-deterministic function rand() cannot be used inside an aggregate")
			}
		}
	}
	return checkArgTypes(s, v)
}

// checkSubqueryExpr validates an EXISTS/COUNT subquery. An exists subquery may not contain update clauses; the inner
// clauses are analyzed in a scope that inherits all outer variables.
func checkSubqueryExpr(s *semScope, v SubqueryExpr) error {
	if v.Kind == "exists" {
		for _, c := range v.Clauses {
			if HasWrite(&Query{Clauses: []Clause{c}}) {
				return fmt.Errorf("cypher: EXISTS subquery cannot contain a write clause")
			}
		}
	}
	sub := newSemScope()
	sub.vars = cloneVars(s.vars)
	for _, c := range v.Clauses {
		if err := analyzeClause(sub, c); err != nil {
			return err
		}
	}
	return nil
}

// isDeletableExpr reports whether e is statically a node, relationship, path,
// or a list of those (the only things DELETE accepts).
func isDeletableExpr(s *semScope, e Expr) bool {
	switch v := e.(type) {
	case VarExpr:
		return true // could be a node/rel/path/list at runtime; runtime validates
	case ListExpr:
		return true
	case IndexExpr, SliceExpr:
		return true // indexing into a list of nodes is a valid delete
	case PropExpr:
		// A property read on a statically-typed node or relationship yields a scalar
		// (not deletable); on any other base (a map, an unknown value) it may yield an
		// entity such as DELETE m.node, so defer the check to runtime.
		switch staticKind(s, v.Target) {
		case "node", "rel":
			return false
		default:
			return true
		}
	case LitExpr, BinExpr, UnExpr, CallExpr:
		return false // computational expressions are never deletable entities
	}
	return true
}

// checkAmbiguousAggregation rejects projection items that mix an aggregate with a
// non-aggregate sub-expression that is not itself one of the grouping keys (Neo4j
// AmbiguousAggregationExpression). The grouping keys are the non-aggregate projection
// items; e.g. "me.age, me.age + count(you.age)" is legal because both reference the
// grouped key me.age, but "me.age + you.age + count(*)" is not.
func checkAmbiguousAggregation(items []ReturnItem) error {
	// Grouping keys come from the clause's non-aggregate projection items. A bare
	// variable or an aliased item is a "variable key": any expression built solely from
	// it is well-defined per group (e.g. "WITH a" then "[a] + count(b)"). Any other
	// item is an exact-expression key that validates only data referencing the same leaf.
	var varKeys [][]string
	exprKeys := map[string]bool{}
	for _, it := range items {
		if hasAggregateNoSubquery(it.Expr) {
			continue
		}
		switch e := it.Expr.(type) {
		case VarExpr: // bare variable column (e.g. "WITH a")
			varKeys = append(varKeys, []string{e.Name})
		default:
			exprKeys[exprText(it.Expr)] = true
			if it.Alias != "" { // aliased item usable as a plain value column
				varKeys = append(varKeys, []string{it.Alias})
			}
		}
	}

	var ambiguous []string
	seenBad := map[string]bool{}
	for _, it := range items {
		if !hasAggregateNoSubquery(it.Expr) {
			continue
		}
		for _, c := range nonAggComponents(it.Expr) {
			switch {
			case refsNoVars(c): // pure constants are always well-defined per group
				continue
			case coveredByVarKey(c, varKeys):
				continue
			case dataLeavesCovered(c, exprKeys):
				continue
			}
			t := exprText(c)
			if seenBad[t] {
				continue
			}
			seenBad[t] = true
			ambiguous = append(ambiguous, t)
		}
	}
	if len(ambiguous) > 0 {
		return fmt.Errorf("cypher: ambiguous aggregation expression: %s", strings.Join(ambiguous, ", "))
	}
	return nil
}

// nonAggComponents returns the aggregate-free sub-expressions of a mixed (aggregate-
// bearing) projection item that Neo4j treats as implicit grouping expressions. It
// descends through arithmetic and container nodes but never into an aggregate call's
// arguments, since those are aggregated rather than grouped.
func nonAggComponents(e Expr) []Expr {
	switch v := e.(type) {
	case BinExpr:
		var out []Expr
		for _, side := range []Expr{v.L, v.R} {
			if hasAggregateNoSubquery(side) {
				out = append(out, nonAggComponents(side)...)
			} else if !isLit(side) { // pure constants carry no grouping data
				out = append(out, side)
			}
		}
		return out
	case UnExpr:
		if hasAggregateNoSubquery(v.X) {
			return nonAggComponents(v.X)
		}
		if isLit(v.X) {
			return nil
		}
		return []Expr{v.X}
	case ListExpr:
		var out []Expr
		for _, el := range v.Elems {
			if hasAggregateNoSubquery(el) {
				out = append(out, nonAggComponents(el)...)
			} else if !isLit(el) {
				out = append(out, el)
			}
		}
		return out
	default:
		// A top-level aggregate call or other node: its arguments are aggregated, not
		// grouped, so there are no grouping components to check.
		return nil
	}
}

// isLit reports whether e is a bare literal (no variables).
func isLit(e Expr) bool { _, ok := e.(LitExpr); return ok }

// refsNoVars reports whether e references no variables at all (a pure constant).
func refsNoVars(e Expr) bool { return len(exprVars(e)) == 0 }

// coveredByVarKey reports whether every variable referenced by c lies within a single
// variable-key column set, so the expression is well-defined per group.
func coveredByVarKey(c Expr, varKeys [][]string) bool {
	vs := exprVars(c)
	for _, k := range varKeys {
		set := make(map[string]bool, len(k))
		for _, n := range k {
			set[n] = true
		}
		ok := true
		for _, v := range vs {
			if !set[v] {
				ok = false
				break
			}
		}
		if ok {
			return true
		}
	}
	return false
}

// dataLeavesCovered reports whether every data leaf (variable or property reference) in
// c is itself one of the exact-expression grouping keys.
func dataLeavesCovered(c Expr, exprKeys map[string]bool) bool {
	var leaves []Expr
	var walk func(x Expr)
	walk = func(x Expr) {
		switch v := x.(type) {
		case CallExpr:
			if aggFunctions[v.Name] {
				return // aggregated arguments are not grouping data
			}
			for _, a := range v.Args {
				walk(a)
			}
		case VarExpr, PropExpr:
			leaves = append(leaves, x)
		default:
			exprChildren(x, walk)
		}
	}
	walk(c)
	if len(leaves) == 0 {
		return false
	}
	for _, l := range leaves {
		if !exprKeys[exprText(l)] {
			return false
		}
	}
	return true
}

// exprVars returns the distinct variable names referenced anywhere in e.
func exprVars(e Expr) []string {
	var out []string
	seen := map[string]bool{}
	var walk func(x Expr)
	walk = func(x Expr) {
		switch v := x.(type) {
		case CallExpr:
			for _, a := range v.Args {
				walk(a)
			}
		case VarExpr:
			if !seen[v.Name] {
				seen[v.Name] = true
				out = append(out, v.Name)
			}
		default:
			exprChildren(x, walk)
		}
	}
	walk(e)
	return out
}

// exprChildren invokes f on the immediate sub-expressions of e for container nodes.
func exprChildren(e Expr, f func(Expr)) {
	switch v := e.(type) {
	case BinExpr:
		f(v.L)
		f(v.R)
	case UnExpr:
		f(v.X)
	case ListExpr:
		for _, el := range v.Elems {
			f(el)
		}
	case MapExpr:
		for _, val := range v.Vals {
			f(val)
		}
	case MapProjectionExpr:
		f(v.Source)
		for _, entry := range v.Entries {
			f(entry.Expr)
		}
	case PropExpr:
		f(v.Target)
	case IndexExpr:
		f(v.Target)
		f(v.Index)
	case SliceExpr:
		if v.From != nil {
			f(v.From)
		}
		if v.To != nil {
			f(v.To)
		}
	}
}

// hasPatternExpr reports whether e contains a pattern expression anywhere.
func hasPatternExpr(e Expr) bool {
	found := false
	walk(e, func(x Expr) bool {
		if _, ok := x.(PatternExpr); ok {
			found = true
			return false
		}
		return true
	})
	return found
}

// orderNonAggParts returns the maximal aggregate-free sub-expressions of an
// aggregate-bearing expression at arithmetic operand boundaries, used to validate
// ORDER BY items that mix aggregates with other terms.
func orderNonAggParts(e Expr) []Expr {
	if !hasAggregateNoSubquery(e) {
		return []Expr{e}
	}
	var out []Expr
	switch v := e.(type) {
	case BinExpr:
		out = append(out, orderNonAggParts(v.L)...)
		out = append(out, orderNonAggParts(v.R)...)
	case UnExpr:
		out = append(out, orderNonAggParts(v.X)...)
	}
	return out
}

// hasAggregateNoSubquery reports whether e contains an aggregate call,
// ignoring any nested subquery (EXISTS/COUNT scopes have their own rules).
func hasAggregateNoSubquery(e Expr) bool {
	found := false
	if e == nil {
		return false
	}
	walk(e, func(x Expr) bool {
		switch x.(type) {
		case SubqueryExpr:
			return false
		case CallExpr:
			if aggFunctions[x.(CallExpr).Name] {
				found = true
				return false
			}
		}
		return true
	})
	return found
}

// containsRand reports whether e contains a rand() call.
func containsRand(e Expr) bool {
	found := false
	walk(e, func(x Expr) bool {
		if ce, ok := x.(CallExpr); ok && ce.Name == "rand" {
			found = true
			return false
		}
		return true
	})
	return found
}

// checkPredicate validates a WHERE expression: no aggregates, and the whole
// expression must not be a statically-known non-boolean (e.g. a bare node).
func checkPredicate(s *semScope, e Expr) error {
	if hasAggregateNoSubquery(e) {
		return fmt.Errorf("cypher: aggregate functions are not allowed in WHERE")
	}
	if ve, ok := e.(VarExpr); ok {
		if sv, ok := s.vars[ve.Name]; ok {
			if sv.kind == "node" || sv.kind == "rel" || sv.kind == "path" {
				return fmt.Errorf("cypher: WHERE predicate must be a boolean, not a %s", sv.kind)
			}
		}
	}
	return checkExpr(s, e)
}

// checkArgTypes rejects calls where a statically-known argument kind is
// incompatible with the function's signature (Neo4j compile-time
// InvalidArgumentType).
func checkArgTypes(s *semScope, c CallExpr) error {
	if len(c.Args) == 0 {
		return nil
	}
	kind := staticKind(s, c.Args[0])
	if kind == "" {
		return nil
	}
	switch c.Name {
	case "length":
		if kind == "node" || kind == "rel" {
			return fmt.Errorf("cypher: length() requires a path or string, not %s", kind)
		}
	case "type":
		if kind != "rel" {
			return fmt.Errorf("cypher: type() requires a relationship, not %s", kind)
		}
	case "size":
		if kind == "path" || kind == "node" || kind == "rel" {
			return fmt.Errorf("cypher: size() requires a list, string, or map, not %s", kind)
		}
	}
	return nil
}

// staticKind returns the statically-known graph-element kind of e ("node",
// "rel", "path"), or "" when it cannot be determined.
func staticKind(s *semScope, e Expr) string {
	switch v := e.(type) {
	case VarExpr:
		if sv, ok := s.vars[v.Name]; ok {
			return sv.kind
		}
		return ""
	case PropExpr:
		return ""
	}
	return ""
}

// inferredKind computes the static type of a projection expression for
// variable-rebinding checks (e.g. a list cannot later be used as a node).
func inferredKind(s *semScope, e Expr) string {
	switch v := e.(type) {
	case VarExpr:
		if sv, ok := s.vars[v.Name]; ok {
			return sv.kind
		}
		return "value"
	case ListExpr:
		return "list"
	case MapExpr:
		return "map"
	case MapProjectionExpr:
		return "map"
	case LitExpr:
		switch v.Val.(type) {
		case nil:
			return "null" // null is compatible with any element type
		default:
			return "scalar" // bool/int/float/string literals cannot be nodes or rels
		}
	}
	return "value"
}

// containsStr reports whether s is present in xs.
func containsStr(xs []string, s string) bool {
	for _, x := range xs {
		if x == s {
			return true
		}
	}
	return false
}

// callOutputs lists the default output columns of a built-in procedure.
func callOutputs(proc string) []string {
	switch proc {
	case "db.labels":
		return []string{"label"}
	case "db.relationshipTypes":
		return []string{"relationshipType"}
	case "db.propertyKeys":
		return []string{"propertyKey"}
	}
	return nil
}

func cloneVars(m map[string]semVar) map[string]semVar {
	out := make(map[string]semVar, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}
