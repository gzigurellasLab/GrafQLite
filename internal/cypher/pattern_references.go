package cypher

import (
	"maps"
	"slices"
	"strconv"
	"strings"
)

// unnamedPrefix starts the names given to elements that the query does not name.
const unnamedPrefix = " unnamed "

func isUnnamed(variable string) bool { return strings.HasPrefix(variable, unnamedPrefix) }

func (p *parser) unnamedVariable() string {
	p.unnamed++
	return unnamedPrefix + strconv.Itoa(p.unnamed)
}

// patternReferences moves the conditions of pattern elements that read
// variables bound after the element. A property such as {name: x.name} becomes
// an inline predicate, which waits for the other elements of its path, or a
// condition of the whole clause when it reads another path.
type patternReferences struct {
	parser *parser
	where  Expr // conditions for the whole clause
}

// resolvePatternReferences returns the patterns of a MATCH and its WHERE with
// the conditions moved to where all their variables are bound.
func (p *parser) resolvePatternReferences(patterns []Pattern, where Expr) ([]Pattern, Expr) {
	references := &patternReferences{parser: p}
	resolved := slices.Clone(patterns)
	bound := map[string]bool{}
	for i, pattern := range patterns {
		later := map[string]bool{}
		for _, other := range patterns[i+1:] {
			addPatternVariables(later, other)
		}
		for _, name := range pattern.pathNames() {
			later[name] = true
		}
		resolved[i] = references.resolve(pattern, bound, later)
		addPatternVariables(bound, pattern)
	}
	if references.where != nil {
		where = bothConditions(references.where, where)
	}
	return resolved, where
}

func addPatternVariables(names map[string]bool, pattern Pattern) {
	for name := range patternVars(pattern) {
		names[name] = true
	}
}

func bothConditions(left, right Expr) Expr {
	switch {
	case left == nil:
		return right
	case right == nil:
		return left
	}
	return BinExpr{Op: "AND", L: left, R: right}
}

// resolve handles one path. The variables in bound have a value before the
// path is matched, and those in later only after it.
func (references *patternReferences) resolve(pattern Pattern, bound, later map[string]bool) Pattern {
	if pattern.Prefix != nil {
		afterPrefix := maps.Clone(later)
		rest := pattern
		rest.Prefix = nil
		addPatternVariables(afterPrefix, rest)
		prefix := references.resolve(*pattern.Prefix, bound, afterPrefix)
		bound = maps.Clone(bound)
		addPatternVariables(bound, prefix)
		pattern.Prefix = &prefix
	}
	if pattern.Quantified != nil {
		quantified := *pattern.Quantified
		quantified.Pattern.Elements = references.resolveElements(quantified.Pattern, bound, later, true)
		pattern.Quantified = &quantified
		return pattern
	}
	pattern.Elements = references.resolveElements(pattern, bound, later, false)
	return pattern
}

func (references *patternReferences) resolveElements(pattern Pattern, bound, later map[string]bool, repeated bool) []PatternElem {
	own := map[string]bool{}
	addPatternVariables(own, Pattern{Elements: pattern.Elements})
	resolved := slices.Clone(pattern.Elements)
	for i := range resolved {
		switch value := resolved[i].(type) {
		case NodeElem:
			element := elementConditions{variable: value.Var, properties: value.Props, where: value.Where, isList: repeated}
			if references.move(&element, own, bound, later, pattern.PathSelector != "") {
				value.Var, value.Props, value.Where = element.variable, element.properties, element.where
				resolved[i] = value
			}
		case RelElem:
			element := elementConditions{variable: value.Var, properties: value.Props, where: value.Where, isList: repeated || value.VarLength, hops: value.VarLength}
			if references.move(&element, own, bound, later, pattern.PathSelector != "") {
				value.Var, value.Props, value.Where = element.variable, element.properties, element.where
				resolved[i] = value
				if next, ok := resolved[i+1].(NodeElem); ok {
					next.Where = bothConditions(element.nextWhere, next.Where)
					resolved[i+1] = next
				}
			}
		}
	}
	return resolved
}

// elementConditions holds what a node or relationship pattern requires.
type elementConditions struct {
	variable   string
	properties map[string]Expr
	where      Expr
	isList     bool // the variable has a list after the path is matched
	hops       bool // a relationship of variable length
	nextWhere  Expr // for the node after a relationship of variable length
}

// move changes the conditions that cannot be checked when the element is
// matched, and reports whether there were any.
func (references *patternReferences) move(element *elementConditions, own, bound, later map[string]bool, selective bool) bool {
	reads := func(condition Expr, names map[string]bool) bool {
		for name := range referencedVariables(condition) {
			if names[name] && !bound[name] {
				return true
			}
		}
		return false
	}
	name := func() string {
		if element.variable == "" {
			element.variable = references.parser.unnamedVariable()
		}
		return element.variable
	}
	changed := false
	forEach := func(condition Expr) Expr {
		if !element.isList {
			return condition
		}
		return PredCallExpr{Name: "all", Var: element.variable, List: VarExpr{Name: element.variable}, Where: condition}
	}
	toClause := func(condition Expr) {
		references.where = bothConditions(references.where, forEach(condition))
		changed = true
	}
	// Conditions on a selected path decide which path is selected, so they
	// cannot wait until the clause is matched.
	if element.where != nil && !selective && reads(element.where, later) {
		name()
		toClause(element.where)
		element.where = nil
	}
	others := maps.Clone(own)
	delete(others, element.variable)
	if element.where != nil && element.hops && reads(element.where, others) {
		// The hops are matched before the nodes that follow, so the predicate
		// is checked again when all of them are bound.
		name()
		element.nextWhere = forEach(element.where)
		changed = true
	}
	properties := element.properties
	element.properties = maps.Clone(properties)
	for _, key := range slices.Sorted(maps.Keys(properties)) {
		value := properties[key]
		readsLater := reads(value, later)
		if !readsLater && !reads(value, own) || selective && readsLater {
			continue
		}
		condition := BinExpr{Op: "=", L: PropExpr{Target: VarExpr{Name: name()}, Key: key}, R: value}
		delete(element.properties, key)
		switch {
		case readsLater:
			toClause(condition)
		case element.hops:
			element.nextWhere = bothConditions(element.nextWhere, forEach(condition))
		default:
			element.where = bothConditions(element.where, condition)
		}
		changed = true
	}
	if len(element.properties) == 0 {
		element.properties = nil
	}
	return changed
}

// referencedVariables returns the names that an expression reads, including
// those that it declares itself, such as x in [x IN list | x].
func referencedVariables(expression Expr) map[string]bool {
	names := map[string]bool{}
	var visit func(...Expr)
	visit = func(expressions ...Expr) {
		for _, expression := range expressions {
			walk(expression, func(part Expr) bool {
				switch value := part.(type) {
				case VarExpr:
					names[value.Name] = true
				case HasLabelExpr:
					names[value.Var] = true
				case LabeledExpr:
					visit(value.Value)
				case TypePredicate:
					visit(value.Value)
				case ReduceExpr:
					visit(value.Init, value.List, value.Body)
				case AllReduceExpr:
					visit(value.Init, value.List, value.Step, value.Predicate)
				}
				return true
			})
		}
	}
	visit(expression)
	return names
}
