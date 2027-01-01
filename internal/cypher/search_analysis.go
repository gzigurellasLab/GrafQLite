package cypher

import (
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
)

// searchedElement is where a node or a relationship of the MATCH of a SEARCH
// has its variable, and its first condition.
type searchedElement struct{ variable, condition sourceOffset }

// searchedElements reads the places in a pattern without groups, whose tokens
// are given. A relationship without brackets has none.
func (p *parser) searchedElements(start, end int) []searchedElement {
	var elements []searchedElement
	depth := 0
	for at := start; at < end; at++ {
		switch kind := p.toks[at].kind; {
		case kind == tLParen || kind == tLBracket:
			if depth == 0 {
				if kind == tLParen && len(elements)%2 == 1 {
					elements = append(elements, searchedElement{})
				}
				elements = append(elements, searchedElement{variable: p.sourceOffset(at + 1)})
			}
			depth++
		case kind == tRParen || kind == tRBracket || kind == tRBrace:
			depth--
		case depth == 1 && elements[len(elements)-1].condition == 0:
			element := &elements[len(elements)-1]
			switch {
			case kind == tLBrace:
				element.condition = p.sourceOffset(at)
			case kind == tColon || kind == tKeyword && (strings.EqualFold(p.toks[at].text, "where") || strings.EqualFold(p.toks[at].text, "is")):
				element.condition = p.sourceOffset(at + 1)
			}
			if kind == tLBrace {
				depth++
			}
		case kind == tLBrace:
			depth++
		}
	}
	return elements
}

// analyzeSearch checks the SEARCH of a MATCH, whose variables are in the scope.
func analyzeSearch(s *semScope, m MatchClause) error {
	search := m.Search
	kind, found := searchPatternBindingKind(m.Patterns, search.Binding)
	if !found {
		return search.unknownBinding(s, m.Patterns)
	}
	if kind != "node" && kind != "rel" {
		return fmt.Errorf("cypher: SEARCH binding %q must refer to a node or relationship", search.Binding)
	}
	if err := validateSearchPattern(m.Patterns, search); err != nil {
		return err
	}
	if search.Kind == "VECTOR" && slices.Contains(exprVars(search.Query), search.Binding) {
		return dependsOnBinding(search.Query, search.Binding)
	}
	if search.Where != nil {
		if err := checkPredicate(s, search.Where); err != nil {
			return err
		}
		if err := checkSearchFilter(search.Where, search.Binding); err != nil {
			return err
		}
	}
	for _, expression := range []Expr{search.Query, search.Analyzer, search.Skip, search.Limit} {
		if err := checkExpr(s, expression); err != nil {
			return err
		}
	}
	if err := search.checkTypes(s); err != nil {
		return err
	}
	for _, bound := range search.bounds() {
		if err := bound.checkSearched(s); err != nil {
			return err
		}
	}
	if search.ScoreAlias != "" {
		if s.has(search.ScoreAlias) {
			return alreadyDeclared(search.scoreAt, search.ScoreAlias)
		}
		s.vars[search.ScoreAlias] = semVar{kind: "value", cypherType: "FLOAT"}
	}
	return nil
}

// unknownBinding is the error about a variable that is not a node or a
// relationship of the MATCH.
func (c *SearchClause) unknownBinding(s *semScope, patterns []Pattern) error {
	for _, pattern := range patterns {
		if pattern.PathVar == c.Binding {
			err := s.typeMismatch(VarExpr{Name: c.Binding}, roleOf(VarExpr{Name: c.Binding}), []string{"NODE", "RELATIONSHIP"}, "PATH")
			err.about, err.offset = nil, int(c.bindingAt)-1
			return err
		}
	}
	if !s.has(c.Binding) {
		return undefinedVariableAt(c.bindingAt, c.Binding)
	}
	return errorAt(c.bindingAt, "42I69", []any{c.Binding},
		fmt.Sprintf("The variable `%s` in SEARCH must reference a variable from the same MATCH statement.", c.Binding))
}

// checkTypes checks the values whose type is known before the query runs.
func (c *SearchClause) checkTypes(s *semScope) error {
	accepted := []string{"STRING"}
	if c.Kind == "VECTOR" {
		accepted = []string{"VECTOR", "LIST<FLOAT>"}
	}
	for _, value := range []Expr{c.Query, c.Analyzer} {
		if value == nil {
			continue
		}
		actual := inferStaticCypherType(s, value)
		fits := false
		for _, typ := range accepted {
			fits = fits || acceptsStaticType(typ, actual)
		}
		if fits {
			continue
		}
		err := s.typeMismatch(value, parameterRole(value), accepted, actual)
		if c.Kind == "VECTOR" {
			subject, was := s.mismatch(value, actual)
			err.message = subject + ": expected Vector, List<Float>, List<Integer> or List<Number> but was " + was
			err.args[wantedArgument(err.args)] = "VECTOR or LIST<INTEGER | FLOAT>"
		}
		return err
	}
	return nil
}

// parameterRole returns the role of a parameter in the status of an error.
func parameterRole(value Expr) string {
	if parameter, ok := value.(ParamExpr); ok {
		return " parameter: " + parameter.Name
	}
	return ""
}

// wantedArgument returns the index of the expected types in the arguments of
// 22NB1 and 22N27.
func wantedArgument(args []any) int {
	if len(args) == 3 {
		return 2
	}
	return 0
}

func (c *SearchClause) bounds() []rowBound {
	var bounds []rowBound
	if c.Skip != nil {
		bounds = append(bounds, rowBound{"SKIP", c.Skip, c.skipAt})
	}
	return append(bounds, rowBound{"LIMIT", c.Limit, c.limitAt})
}

// checkSearched checks a constant bound of a SEARCH before the query runs.
func (b rowBound) checkSearched(s *semScope) error {
	value, constant, err := EvaluateConstantExpression(b.Expr, nil)
	if !constant || err != nil {
		return nil
	}
	switch value := value.(type) {
	case int64:
		if value >= 0 && value <= math.MaxInt32 {
			return nil
		}
	case nil, float64, string, bool:
	default:
		return s.typeMismatch(b.Expr, "", []string{"INTEGER"}, inferStaticCypherType(s, b.Expr))
	}
	err = errorAt(b.at, "42N31", []any{b.keyword, "INTEGER NOT NULL", 0, math.MaxInt32, boundText(value)},
		fmt.Sprintf("Invalid input. '%s' is not a valid value. Must be a non-negative integer smaller than or equal to %d.", boundText(value), math.MaxInt32))
	if _, operation := b.Expr.(BinExpr); operation {
		err.(*placedError).about, err.(*placedError).offset = b.Expr, -1
	}
	return err
}

// dependsOnBinding is the error about a value that is not the same for all the
// entities that a SEARCH compares.
func dependsOnBinding(value Expr, binding string) error {
	return &placedError{place: place{offset: -1}, about: value, code: "42I75", args: []any{filterText(value), binding},
		message: "Non-predicate expressions in the search clause may not depend on the search clause binding variable."}
}

// validateSearchPattern checks that the pattern of a SEARCH is one node or one
// relationship, and that only the searched one has a variable and conditions.
func validateSearchPattern(patterns []Pattern, search *SearchClause) error {
	pattern := patterns[0]
	if len(patterns) > 1 {
		pattern = patterns[1]
	}
	if len(patterns) > 1 || pattern.Quantified != nil || len(pattern.Elements) > 3 {
		return errorAt(pattern.at, "42I72", nil, "In order to have a search clause, a MATCH statement can only have a single node or relationship pattern and no selectors.")
	}
	at := make([]searchedElement, len(pattern.Elements))
	copy(at, search.elements)
	for i, element := range pattern.Elements {
		if name := elementVariable(element); name != "" && name != search.Binding {
			return errorAt(at[i].variable, "42I70", nil, "In order to have a search clause, a MATCH statement can only have one bound variable.")
		}
	}
	for i, element := range pattern.Elements {
		if elementVariable(element) != search.Binding && elementHasCondition(element) {
			return errorAt(at[i].condition, "42I71", nil, "In order to have a search clause, a MATCH statement can only have predicates on the bound variable.")
		}
	}
	return nil
}

func elementVariable(element PatternElem) string {
	switch element := element.(type) {
	case NodeElem:
		return element.Var
	case RelElem:
		return element.Var
	}
	return ""
}

func elementHasCondition(element PatternElem) bool {
	switch element := element.(type) {
	case NodeElem:
		return element.constrained() || element.Where != nil
	case RelElem:
		return len(element.Types) != 0 || len(element.DynamicTypes) != 0 || len(element.Props) != 0 || element.PropsMap != nil || element.Where != nil
	}
	return false
}

type searchPropertyConstraints struct {
	exact  bool
	inList bool
	lower  bool
	upper  bool
}

// comparePropertiesOf writes the properties that are conditions by themselves
// as comparisons with true. Those of another type than BOOLEAN are not true.
func comparePropertiesOf(binding string, filter Expr) Expr {
	if both, ok := filter.(BinExpr); ok && both.Op == "AND" {
		both.L, both.R = comparePropertiesOf(binding, both.L), comparePropertiesOf(binding, both.R)
		return both
	}
	if _, property := searchProperty(filter, binding); property {
		return BinExpr{Op: "=", L: filter, R: LitExpr{Val: true}}
	}
	return filter
}

// checkSearchFilter checks that an index can answer the filter of a SEARCH: it
// compares properties, and has at most one range or value for each of them.
func checkSearchFilter(filter Expr, binding string) error {
	constraints := make(map[string]searchPropertyConstraints)
	allowed := true
	var check func(Expr) error
	check = func(expr Expr) error {
		predicate, ok := expr.(BinExpr)
		if ok && predicate.Op == "AND" {
			if err := check(predicate.L); err != nil {
				return err
			}
			return check(predicate.R)
		}
		property, value, constraint := searchConstraint(predicate, binding)
		if !ok || constraint == "" {
			return invalidSearchFilter(expr)
		}
		if value != nil && slices.Contains(exprVars(value), binding) {
			return dependsOnBinding(value, binding)
		}
		allowed = addSearchPropertyConstraint(constraints, property, constraint) && allowed
		return nil
	}
	if err := check(filter); err != nil {
		return err
	}
	if !allowed {
		return invalidSearchFilter(filter)
	}
	return nil
}

// searchConstraint returns the property that a predicate compares, with what,
// and how: exact, in, lower or upper. How is empty if an index cannot answer
// the predicate.
func searchConstraint(predicate BinExpr, binding string) (property string, value Expr, how string) {
	property, onLeft := searchProperty(predicate.L, binding)
	value = predicate.R
	kinds := map[string]string{"=": "exact", "IN": "in", ">": "lower", ">=": "lower", "<": "upper", "<=": "upper", "IS NULL": "exact", "IS NOT NULL": "exact"}
	if !onLeft {
		var onRight bool
		if property, onRight = searchProperty(predicate.R, binding); !onRight {
			return "", nil, ""
		}
		value = predicate.L
		kinds = map[string]string{"=": "exact", ">": "upper", ">=": "upper", "<": "lower", "<=": "lower"}
	}
	return property, value, kinds[predicate.Op]
}

func invalidSearchFilter(filter Expr) error {
	text := filterText(filter)
	return &placedError{place: place{offset: -1}, about: filter, code: "42I73", args: []any{text}, message: fmt.Sprintf(searchFilterRule, text)}
}

const searchFilterRule = "The vector search filter predicate '%s' must consist of one or more property predicates joined by AND, " +
	"and the combined property predicates for each property must specify either an exact value (e.g. x.prop = 1), " +
	"a half-bounded range (e.g. x.prop >= 1), or a bounded range (e.g. x.prop > 1 AND x.prop < 100). " +
	"Note that this is not an exhaustive list of valid predicates, see documentation for all rules."

// filterText writes an expression without parentheses around the operations.
func filterText(expression Expr) string {
	switch expression := expression.(type) {
	case LitExpr:
		if text, isText := expression.Val.(string); isText {
			return strconv.Quote(text)
		}
	case BinExpr:
		if expression.R != nil {
			return filterText(expression.L) + " " + expression.Op + " " + filterText(expression.R)
		}
		text := exprText(expression)
		return text[1 : len(text)-1]
	case UnExpr:
		if expression.Op == "NOT" {
			return "NOT " + filterText(expression.X)
		}
	case IndexExpr:
		return filterText(expression.Target) + "[" + filterText(expression.Index) + "]"
	case LabeledExpr:
		if !expression.Not {
			return filterText(expression.Value) + ":" + labelExprText(expression.Expr)
		}
	}
	return exprText(expression)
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
