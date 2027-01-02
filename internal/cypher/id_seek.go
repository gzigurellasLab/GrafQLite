package cypher

import (
	"maps"
	"slices"
	"strconv"
	"strings"
)

// IDPredicate is a predicate of WHERE that gives the identifiers of the nodes
// or relationships of a variable: id(n) = 1 or elementId(n) IN $ids.
type IDPredicate struct {
	ElementID bool
	In        bool
	Value     Expr // the identifier, or the list of them for IN
	Predicate Expr // as in the query
}

// matchIDPredicates returns the predicates on identifiers of a MATCH clause.
func matchIDPredicates(clauses []Clause, index int) map[string]IDPredicate {
	match, ok := clauses[index].(MatchClause)
	if !ok {
		return nil
	}
	return extractIDPredicates(match.Patterns, whereOfMatch(clauses, index))
}

// whereOfMatch returns the predicate of a MATCH clause, which can be the next
// clause.
func whereOfMatch(clauses []Clause, index int) Expr {
	match := clauses[index].(MatchClause)
	where := match.Where
	if where == nil && index+1 < len(clauses) {
		switch filter := clauses[index+1].(type) {
		case WhereClause:
			where = filter.Expr
		case FilterClause:
			if !match.Optional {
				where = filter.Expr
			}
		}
	}
	return where
}

// extractIDPredicates returns the predicates that give the identifiers of
// variables of the patterns from values known before the match. A query still
// evaluates its predicates for the elements that they find.
func extractIDPredicates(patterns []Pattern, where Expr) map[string]IDPredicate {
	own := map[string]bool{}
	for _, name := range matchBoundVars(nil, patterns) {
		own[name] = true
	}
	found := map[string]IDPredicate{}
	add := func(predicate Expr) {
		for _, part := range conjuncts(predicate) {
			variable, seek, ok := idPredicate(part)
			if _, exists := found[variable]; ok && !exists && own[variable] && knownBefore(seek.Value, own) {
				seek.Predicate = part
				found[variable] = seek
			}
		}
	}
	add(where)
	for _, pattern := range patterns {
		for _, element := range pattern.Elements {
			switch value := element.(type) {
			case NodeElem:
				add(value.Where)
			case RelElem:
				if !value.VarLength {
					add(value.Where)
				} else {
					delete(own, value.Var)
				}
			}
		}
	}
	for name := range found {
		if !own[name] {
			delete(found, name)
		}
	}
	return found
}

// idPredicate reads a comparison of an identifier, or several with OR.
func idPredicate(predicate Expr) (string, IDPredicate, bool) {
	binary, ok := predicate.(BinExpr)
	if !ok {
		return "", IDPredicate{}, false
	}
	switch strings.ToUpper(binary.Op) {
	case "=":
		for _, sides := range [][2]Expr{{binary.L, binary.R}, {binary.R, binary.L}} {
			if variable, elementID, ok := idCall(sides[0]); ok {
				return variable, IDPredicate{ElementID: elementID, Value: sides[1]}, true
			}
		}
	case "IN":
		if variable, elementID, ok := idCall(binary.L); ok {
			return variable, IDPredicate{ElementID: elementID, In: true, Value: binary.R}, true
		}
	case "OR":
		left, a, okA := idPredicate(binary.L)
		right, b, okB := idPredicate(binary.R)
		if okA && okB && left == right && a.ElementID == b.ElementID {
			values := func(p IDPredicate) ([]Expr, bool) {
				if !p.In {
					return []Expr{p.Value}, true
				}
				list, ok := p.Value.(ListExpr)
				return list.Elems, ok
			}
			first, okA := values(a)
			second, okB := values(b)
			return left, IDPredicate{ElementID: a.ElementID, In: true, Value: ListExpr{Elems: slices.Concat(first, second)}}, okA && okB
		}
	}
	return "", IDPredicate{}, false
}

func idCall(expression Expr) (variable string, elementID, ok bool) {
	call, isCall := expression.(CallExpr)
	if !isCall || len(call.Args) != 1 {
		return "", false, false
	}
	target, isVariable := call.Args[0].(VarExpr)
	elementID = strings.EqualFold(call.Name, "elementId")
	return target.Name, elementID, isVariable && (elementID || strings.EqualFold(call.Name, "id"))
}

// knownBefore tells whether an expression has one value for each input row of a
// match that binds these variables.
func knownBefore(expression Expr, bound map[string]bool) bool {
	if !givesSameValue(expression) {
		return false
	}
	for name := range referencedVariables(expression) {
		if bound[name] {
			return false
		}
	}
	return true
}

// ids returns the identifiers that the predicate allows for a row, in order. It
// reports false if the row has no value for them.
func (p IDPredicate) ids(ctx *EvalCtx, r row) ([]uint64, bool) {
	value, err := evalExpr(r, ctx, p.Value)
	if err != nil {
		return nil, false
	}
	values := []any{value}
	if p.In {
		list, ok := value.([]any)
		if !ok && value != nil {
			return nil, false
		}
		values = list
	}
	ids := make([]uint64, 0, len(values))
	for _, value := range values {
		if id, ok := p.id(value); ok {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	return slices.Compact(ids), true
}

func (p IDPredicate) id(value any) (uint64, bool) {
	switch value := value.(type) {
	case int64:
		return uint64(value), !p.ElementID && value >= 0
	case float64:
		return uint64(value), !p.ElementID && value >= 0 && value < 1<<63 && value == float64(uint64(value))
	case string:
		id, err := strconv.ParseUint(value[strings.LastIndexByte(value, ':')+1:], 10, 64)
		return id, p.ElementID && err == nil
	}
	return 0, false
}

// candidatesDependOnRow tells whether an identifier or an index finds other
// elements for a variable in each row.
func (ctx *EvalCtx) candidatesDependOnRow(variable string) bool {
	if _, exists := ctx.idPredicates[variable]; exists {
		return true
	}
	for _, values := range []map[string]Expr{ctx.indexPredicates[variable], ctx.indexMembershipPredicates[variable]} {
		for _, value := range values {
			if dependsOnRow(value) {
				return true
			}
		}
	}
	for _, predicate := range ctx.rangeIndexPredicates[variable] {
		if predicate.dependsOnRow() {
			return true
		}
	}
	for _, predicate := range ctx.spatialIndexPredicates[variable] {
		if predicate.dependsOnRow() {
			return true
		}
	}
	return false
}

func dependsOnRow(value Expr) bool {
	if in, ok := value.(indexMembershipInExpr); ok {
		value = in.expression
	}
	return value != nil && !authorizationConstantExpr(value) && (len(referencedVariables(value)) != 0 || !givesSameValue(value))
}

func (p IndexRangePredicate) dependsOnRow() bool {
	return dependsOnRow(p.Value) || dependsOnRow(p.SecondValue)
}

func (p SpatialIndexPredicate) dependsOnRow() bool {
	return dependsOnRow(p.Point) || dependsOnRow(p.LowerLeft) || dependsOnRow(p.UpperRight) || dependsOnRow(p.Radius)
}

// keepIndexValues leaves only the values for the indexes of a variable that are
// the same for each row, or only the others. The result undoes it.
func (ctx *EvalCtx) keepIndexValues(variable string, constant bool) (undo func()) {
	equal, member, inRange, spatial := ctx.indexPredicates, ctx.indexMembershipPredicates, ctx.rangeIndexPredicates, ctx.spatialIndexPredicates
	ctx.indexPredicates = keepValues(equal, variable, func(value Expr) bool { return dependsOnRow(value) != constant })
	ctx.indexMembershipPredicates = keepValues(member, variable, func(value Expr) bool { return dependsOnRow(value) != constant })
	ctx.rangeIndexPredicates = keepValues(inRange, variable, func(p IndexRangePredicate) bool { return p.dependsOnRow() != constant })
	ctx.spatialIndexPredicates = keepValues(spatial, variable, func(p SpatialIndexPredicate) bool { return p.dependsOnRow() != constant })
	return func() {
		ctx.indexPredicates, ctx.indexMembershipPredicates, ctx.rangeIndexPredicates, ctx.spatialIndexPredicates = equal, member, inRange, spatial
	}
}

func keepValues[P any](predicates map[string]map[string]P, variable string, keep func(P) bool) map[string]map[string]P {
	kept := maps.Clone(predicates)
	if values, exists := kept[variable]; exists {
		kept[variable] = maps.Clone(values)
		maps.DeleteFunc(kept[variable], func(_ string, p P) bool { return !keep(p) })
	}
	return kept
}

// comparesWithNull tells whether a property of a pattern has to be equal to a
// value that is null in this row, so that no element matches.
func (ctx *EvalCtx) comparesWithNull(r row, properties ...map[string]Expr) bool {
	for _, values := range properties {
		for _, value := range values {
			if !valueKnownBefore(value, nil) {
				continue
			}
			if known, err := evalExpr(r, ctx, value); err == nil && known == nil {
				return true
			}
		}
	}
	return false
}

func (ctx *EvalCtx) idsOf(variable string, r row) ([]uint64, bool) {
	predicate, exists := ctx.idPredicates[variable]
	if !exists || ctx.scanHintVariables[variable] || ctx.scanHintRelationshipVars[variable] {
		return nil, false
	}
	return predicate.ids(ctx, r)
}

// valueKnownBefore tells whether an index can use a value: it is a constant, or
// each input row of a match that binds these variables has one.
func valueKnownBefore(value Expr, bound map[string]bool) bool {
	return authorizationConstantExpr(value) || knownBefore(value, bound)
}
