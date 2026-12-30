package cypher

import (
	"fmt"
	"strings"
)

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
			if isAggregateFunction(v.Name) {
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
	case MapCompExpr:
		f(v.In)
		f(v.Where)
		f(v.Key)
		f(v.Value)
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
		switch x.(type) {
		case ExistsExpr:
			return false // exists(pattern) is an ordinary boolean
		case PatternExpr:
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
			if isAggregateFunction(x.(CallExpr).Name) {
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
	if err := checkExpr(s, e); err != nil {
		return err
	}
	return checkBoolean(s, e)
}
