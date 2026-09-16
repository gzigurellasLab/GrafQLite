package cypher

import (
	"fmt"
)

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
