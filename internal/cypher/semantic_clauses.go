package cypher

import (
	"fmt"
)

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
