package cypher

import (
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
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
	known := true
	walk(expression, func(part Expr) bool {
		switch value := part.(type) {
		case VarExpr:
			known = known && !bound[value.Name]
		case LitExpr, ParamExpr, PropExpr, IndexExpr, ListExpr, BinExpr, UnExpr:
		case CallExpr:
			switch strings.ToLower(value.Name) {
			case "tointeger", "tostring", "tofloat", "coalesce", "id", "elementid":
			default:
				known = false
			}
		default:
			known = false
		}
		return known
	})
	return known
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
	depends := func(value Expr) bool {
		if in, ok := value.(indexMembershipInExpr); ok {
			value = in.expression
		}
		return value != nil && !authorizationConstantExpr(value)
	}
	for _, values := range []map[string]Expr{ctx.indexPredicates[variable], ctx.indexMembershipPredicates[variable]} {
		for _, value := range values {
			if depends(value) {
				return true
			}
		}
	}
	for _, predicate := range ctx.rangeIndexPredicates[variable] {
		if depends(predicate.Value) || depends(predicate.SecondValue) {
			return true
		}
	}
	return false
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

// matchRelationshipByID matches a pattern with one relationship that WHERE
// gives the identifiers of.
func matchRelationshipByID(g *graph.Graph, ctx *EvalCtx, frames []matchFrame, pattern Pattern) ([]matchFrame, bool, error) {
	if len(ctx.idPredicates) == 0 || !seeksRelationshipByID(pattern) {
		return nil, false, nil
	}
	start := pattern.Elements[0].(NodeElem)
	relationship := pattern.Elements[1].(RelElem)
	end := pattern.Elements[2].(NodeElem)
	candidates := make([][]uint64, len(frames))
	for i, frame := range frames {
		for _, name := range matchBoundVars(nil, []Pattern{pattern}) {
			if _, bound := frame.r[name]; bound {
				return nil, false, nil
			}
		}
		ids, known := ctx.idsOf(relationship.Var, frame.r)
		if !known {
			return nil, false, nil
		}
		candidates[i] = ids
	}
	var matched []matchFrame
	for i, frame := range frames {
		for _, id := range candidates[i] {
			if err := ctx.checkCancelled(); err != nil {
				return nil, true, err
			}
			rel := g.Rel(id)
			ctx.recordDBHits(1)
			if ctx.matchPatternHits != nil {
				ctx.matchPatternHits.RelationshipIndexDBHits++
			}
			if rel == nil || !relMatches(rel, relationship, frame.r, ctx) {
				continue
			}
			ends := [][2]uint64{{rel.Start, rel.End}}
			if relationship.Dir == DirIncoming {
				ends[0] = [2]uint64{rel.End, rel.Start}
			} else if relationship.Dir == DirEither && rel.Start != rel.End {
				ends = append(ends, [2]uint64{rel.End, rel.Start})
			}
			for _, nodes := range ends {
				from, to := g.Node(nodes[0]), g.Node(nodes[1])
				if from == nil || to == nil {
					continue
				}
				bindings := maps.Clone(frame.r)
				if bindings == nil {
					bindings = row{}
				}
				bindings[relationship.Var] = rel
				if start.Var != "" {
					bindings[start.Var] = from
				}
				if end.Var != "" {
					bindings[end.Var] = to
				}
				if !nodeMatches(from, start, bindings, ctx) || !nodeMatches(to, end, bindings, ctx) {
					continue
				}
				matched = append(matched, matchFrame{r: bindings, path: append(slices.Clone(frame.path), from, rel, to)})
				if ctx.matchPatternHits != nil {
					ctx.matchPatternHits.RelationshipIndexRows++
				}
			}
		}
	}
	return matched, true, nil
}

func seeksRelationshipByID(pattern Pattern) bool {
	if len(pattern.Elements) != 3 || pattern.PathSelector != "" || pattern.Quantified != nil || pattern.Prefix != nil ||
		!uniquePatternBindings(pattern) || elementsReferToOthers(pattern) {
		return false
	}
	relationship, ok := pattern.Elements[1].(RelElem)
	return ok && !relationship.VarLength
}

// valueKnownBefore tells whether an index can use a value: it is a constant, or
// each input row of a match that binds these variables has one.
func valueKnownBefore(value Expr, bound map[string]bool) bool {
	return authorizationConstantExpr(value) || knownBefore(value, bound)
}
