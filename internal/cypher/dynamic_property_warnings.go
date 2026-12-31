package cypher

import (
	"cmp"
	"maps"
	"slices"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// dynamicRead is a MATCH, or a pattern comprehension, whose predicates name a
// property with an expression, as n[$key] does.
type dynamicRead struct {
	patterns  []Pattern
	predicate Expr
}

// readDynamicProperties keeps the patterns that the tokens from start to p.pos
// describe, if a predicate names a property with an expression.
func (p *parser) readDynamicProperties(start int, patterns []Pattern, where Expr) {
	if p.dynamicReads == nil {
		return
	}
	predicate := where
	for _, pattern := range patterns {
		for _, element := range pattern.Elements {
			switch element := element.(type) {
			case NodeElem:
				predicate = joinConditions(predicate, element.Where)
			case RelElem:
				predicate = joinConditions(predicate, element.Where)
			}
		}
	}
	found := false
	eachIndexableCondition(predicate, func(condition Expr) { found = found || dynamicOwner(condition) != "" })
	if found {
		p.dynamicReads[p.toks[start].start] = dynamicRead{patterns, predicate}
	}
}

func joinConditions(a, b Expr) Expr {
	switch {
	case a == nil:
		return b
	case b == nil:
		return a
	}
	return BinExpr{Op: "AND", L: a, R: b}
}

// eachIndexableCondition visits the conditions that an index could answer if
// they named a property, at any depth of AND, OR and XOR.
func eachIndexableCondition(e Expr, visit func(Expr)) {
	switch v := e.(type) {
	case BinExpr:
		if v.Op == "AND" || v.Op == "OR" || v.Op == "XOR" {
			eachIndexableCondition(v.L, visit)
			eachIndexableCondition(v.R, visit)
			return
		}
		visit(e)
	case UnExpr:
		if inner, ok := v.X.(UnExpr); ok && v.Op == "NOT" && inner.Op == "NOT" {
			eachIndexableCondition(inner.X, visit)
		}
	case PredCallExpr:
		if strings.EqualFold(v.Name, "any") {
			eachIndexableCondition(v.Where, visit)
		}
	}
}

// dynamicOwner returns the variable whose property the condition names with an
// expression, or "" if an index could not answer the condition anyway.
func dynamicOwner(condition Expr) string {
	comparison, ok := condition.(BinExpr)
	if !ok {
		return ""
	}
	owner := func(e Expr) string {
		if index, ok := e.(IndexExpr); ok && staticKey(index) == "" {
			variable, _ := index.Target.(VarExpr)
			return variable.Name
		}
		return ""
	}
	switch comparison.Op {
	case "IN", "STARTS WITH", "ENDS WITH", "CONTAINS", "=~", "IS NOT NULL":
		return owner(comparison.L)
	case "=", "<", "<=", ">", ">=":
		if variable := owner(comparison.L); variable != "" && !readsStoredValue(comparison.R) {
			return variable
		}
		if !readsStoredValue(comparison.L) {
			return owner(comparison.R)
		}
	}
	return ""
}

func staticKey(e IndexExpr) string {
	literal, _ := e.Index.(LitExpr)
	key, _ := literal.Val.(string)
	return key
}

// readsStoredValue reports whether the expression is a property, an element of
// a list or an id. Neo4j does not look for an index that has such a value.
func readsStoredValue(e Expr) bool {
	switch v := e.(type) {
	case PropExpr:
		return true
	case IndexExpr:
		_, literal := v.Index.(LitExpr)
		return literal
	case CallExpr:
		return strings.EqualFold(v.Name, "id")
	}
	return false
}

// DynamicPropertyWarnings returns a notification for each group of labels and
// each relationship type that has an index, if a predicate on it names the
// property with an expression and no other predicate uses an index.
func DynamicPropertyWarnings(query *Query, catalog *graph.IndexCatalog) []any {
	if query == nil || catalog == nil {
		return nil
	}
	var warnings []any
	var reported []string
	report := func(kind string, names []string) {
		key := kind + strings.Join(names, "\x00")
		if len(names) != 0 && !slices.Contains(reported, key) {
			reported = append(reported, key)
			warnings = append(warnings, dynamicPropertyStatus(kind, names))
		}
	}
	for _, offset := range slices.Sorted(maps.Keys(query.dynamicReads)) {
		read := query.dynamicReads[offset]
		for _, variables := range connectedPatterns(read.patterns, true) {
			labels, types := read.dynamicNames(variables, catalog)
			for _, names := range labels {
				report("label", names)
			}
			for _, name := range types {
				report("relationship type", []string{name})
			}
		}
	}
	return warnings
}

// dynamicNames returns the indexed labels and types of the variables whose
// properties the read names with an expression.
func (read dynamicRead) dynamicNames(variables []string, catalog *graph.IndexCatalog) (labels [][]string, types []string) {
	dynamic := map[string]bool{}
	eachIndexableCondition(read.predicate, func(condition Expr) { dynamic[dynamicOwner(condition)] = true })
	var joined []string // the labels that nodes have together
	for _, pattern := range read.patterns {
		for _, element := range pattern.Elements {
			switch element := element.(type) {
			case NodeElem:
				if !slices.Contains(variables, element.Var) {
					continue
				}
				choices := read.labelsOf(element)
				for i, choice := range choices {
					choices[i] = slices.DeleteFunc(slices.Clone(choice), func(label string) bool {
						return len(catalog.PropertyIndexesOf("NODE", label)) == 0
					})
				}
				if slices.ContainsFunc(slices.Concat(choices...), func(label string) bool {
					return read.usesIndex(element.Var, element.Props, catalog.PropertyIndexesOf("NODE", label))
				}) {
					return nil, nil
				}
				switch {
				case !dynamic[element.Var]:
				case len(choices) == 1:
					for _, label := range choices[0] {
						if !slices.Contains(joined, label) {
							joined = append(joined, label)
						}
					}
				default:
					labels = append(labels, choices...)
				}
			case RelElem:
				if element.VarLength || !slices.Contains(variables, element.Var) {
					continue
				}
				for _, name := range element.Types {
					indexes := catalog.PropertyIndexesOf("RELATIONSHIP", name)
					if read.usesIndex(element.Var, element.Props, indexes) {
						return nil, nil
					}
					if dynamic[element.Var] && len(indexes) != 0 {
						types = append(types, name)
					}
				}
			}
		}
	}
	return append([][]string{joined}, labels...), types
}

// labelsOf returns the labels that the node has. If it has one of several
// combinations of labels, it returns each of them.
func (read dynamicRead) labelsOf(node NodeElem) [][]string {
	choices := [][]string{node.Labels}
	if node.LabelExpr != nil {
		choices = bothLabels(choices, labelChoices(*node.LabelExpr))
	}
	for _, condition := range conjuncts(read.predicate) {
		choices = bothLabels(choices, conditionLabels(condition, node.Var))
	}
	return choices
}

func conditionLabels(condition Expr, variable string) [][]string {
	switch v := condition.(type) {
	case HasLabelExpr:
		if v.Var == variable {
			return [][]string{v.Labels}
		}
	case LabeledExpr:
		if owner, _ := v.Value.(VarExpr); owner.Name == variable && !v.Not {
			return labelChoices(v.Expr)
		}
	case BinExpr:
		if v.Op == "OR" {
			return eitherLabels(conditionLabels(v.L, variable), conditionLabels(v.R, variable))
		}
	}
	return nil
}

func labelChoices(expression LabelExpr) [][]string {
	switch expression.Op {
	case "name":
		return [][]string{{expression.Name}}
	case "and":
		return bothLabels(labelChoices(*expression.Left), labelChoices(*expression.Right))
	case "or":
		return eitherLabels(labelChoices(*expression.Left), labelChoices(*expression.Right))
	}
	return nil
}

func eitherLabels(a, b [][]string) [][]string {
	if len(a) == 0 || len(b) == 0 {
		return nil // one side says nothing about the labels
	}
	return slices.Concat(a, b)
}

func bothLabels(a, b [][]string) [][]string {
	if len(a) == 0 {
		return b
	}
	if len(b) == 0 {
		return a
	}
	var all [][]string
	for _, left := range a {
		for _, right := range b {
			all = append(all, slices.Concat(left, right))
		}
	}
	return all
}

// usesIndex reports whether the other predicates on the variable are enough to
// read one of the indexes.
func (read dynamicRead) usesIndex(variable string, properties map[string]Expr, indexes []graph.PropertyIndex) bool {
	if len(indexes) == 0 {
		return false
	}
	known, texts := map[string]bool{}, map[string]bool{}
	note := func(property string, value Expr, text bool) {
		literal, _ := value.(LitExpr)
		_, isText := literal.Val.(string)
		known[property], texts[property] = true, texts[property] || text || isText
	}
	for name, value := range properties {
		note(name, value, false)
	}
	for _, condition := range conjuncts(read.predicate) {
		comparison, ok := condition.(BinExpr)
		if !ok {
			continue
		}
		left, right := propertyOf(comparison.L, variable), propertyOf(comparison.R, variable)
		switch comparison.Op {
		case "STARTS WITH", "ENDS WITH", "CONTAINS", "IN", "IS NOT NULL", "=~":
			if left != "" {
				note(left, comparison.R, comparison.Op != "IN" && comparison.Op != "IS NOT NULL")
			}
		case "=", "<>", "<", "<=", ">", ">=":
			if name := cmp.Or(left, right); name != "" {
				value := comparison.R
				if left == "" {
					value = comparison.L
				}
				note(name, value, false)
			}
		}
	}
	return slices.ContainsFunc(indexes, func(index graph.PropertyIndex) bool {
		names := index.Properties
		if len(names) == 0 {
			names = []string{index.Property}
		}
		return !slices.ContainsFunc(names, func(name string) bool {
			return !known[name] || index.Type == "POINT" || index.Type == "TEXT" && !texts[name]
		})
	})
}

func propertyOf(e Expr, variable string) string {
	target, name := e, ""
	switch v := e.(type) {
	case PropExpr:
		target, name = v.Target, v.Key
	case IndexExpr:
		target, name = v.Target, staticKey(v)
	}
	if owner, _ := target.(VarExpr); owner.Name != variable {
		return ""
	}
	return name
}

func dynamicPropertyStatus(kind string, names []string) map[string]any {
	subject := "indexed " + kind + " is"
	if len(names) > 1 {
		subject = "indexed " + kind + "s are"
	}
	return map[string]any{
		"gql_status": "03N95",
		"neo4j_code": "Neo.ClientNotification.Statement.DynamicProperty",
		"title":      "Queries using dynamic properties will use neither index seeks nor index scans for those properties",
		"description": "Using a dynamic property makes it impossible to use an index lookup for this query (" +
			subject + ": (:" + strings.Join(names, ", :") + "))",
		"status_description": "info: dynamic property. An index already exists on the relationship type or the label(s) `" + strings.Join(names, "` and `") +
			"`. It is not possible to use indexes for dynamic properties. Consider using static properties.",
		"diagnostic_record": map[string]any{
			"OPERATION": "", "OPERATION_CODE": "0", "CURRENT_SCHEMA": "/",
			"_classification": "PERFORMANCE", "_severity": "INFORMATION",
		},
	}
}
