package cypher

import (
	"fmt"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// checkTextIndexHints finds hints for a TEXT index with predicates that such an
// index cannot answer. See checkHints for the other errors of hints.
func checkTextIndexHints(g *graph.Graph, q *Query) error {
	if q == nil {
		return nil
	}
	for clauseIndex, clause := range q.Clauses {
		match, ok := clause.(MatchClause)
		if !ok {
			continue
		}
		// We also accept the predicate for the hint in a FILTER.
		if match.Where == nil && clauseIndex+1 < len(q.Clauses) {
			switch filter := q.Clauses[clauseIndex+1].(type) {
			case WhereClause:
				match.Where = filter.Expr
			case FilterClause:
				match.Where = filter.Expr
			}
		}
		for _, hint := range match.PlannerHints {
			entityType := hintedEntityType(match, hint)
			if hint.IndexType != "TEXT" || !hintedIndexExists(g, entityType, hint.Token, hint) ||
				plannerHintHasTextPredicate(match, hint.Variable, hint.Properties) || plannerHintHasStringEquality(match, hint.Variable, hint.Properties) {
				continue
			}
			return &statusError{
				fmt.Errorf("cypher: Cannot use text index hint `%s` in this context: The hint specifies using a text index but the predicate found cannot be used by a text index. "+
					"You could try to convert the compared value to string by calling `toString()` on it or by testing whether it is a string using `STARTS WITH`. "+
					"For more information on when a text index is applicable, please consult the documentation on the use of text indexes.", hint.text()),
				gqlstatus.New("42N76", hint.text()).Because("42N77", hint.text(), entityType, hint.Variable),
			}
		}
	}
	for _, nested := range []*Query{q.UnionLeft, q.Union, q.NextQuery} {
		if err := checkTextIndexHints(g, nested); err != nil {
			return err
		}
	}
	return nil
}

// hintedEntityType returns NODE or RELATIONSHIP.
func hintedEntityType(match MatchClause, hint PlannerHint) string {
	if hintedElementIn(match, hint.Variable).relationship {
		return "RELATIONSHIP"
	}
	return "NODE"
}

// hintedIndexExists reports whether the schema holds an index the hint can use.
// A hint without an index type accepts any property index family.
func hintedIndexExists(g *graph.Graph, entityType, token string, hint PlannerHint) bool {
	if g == nil {
		return false
	}
	indexTypes := []string{hint.IndexType}
	if hint.IndexType == "" {
		indexTypes = []string{"RANGE", "TEXT", "POINT"}
	}
	for _, indexType := range indexTypes {
		if _, exists := g.IndexCatalog().FindPropertyIndexByHint(entityType, token, hint.Properties, indexType); exists {
			return true
		}
	}
	return false
}

// missingHintedIndex is an INDEX hint whose index is absent from the schema.
//
// It is also a JOIN hint that no plan can fulfil.
type missingHintedIndex struct {
	entityType string
	hint       PlannerHint
}

// missingHintedIndexStatuses returns one warning for each INDEX hint whose
// index is absent from the schema, and for each JOIN hint that no plan can
// fulfil. Neo4j plans such a query without the hint.
func missingHintedIndexStatuses(g *graph.Graph, q *Query) []any {
	var statuses []any
	for _, missing := range missingHintedIndexes(g, q) {
		if missing.hint.Kind == "JOIN" {
			statuses = append(statuses, impossibleJoinStatus(missing.hint))
			continue
		}
		statuses = append(statuses, missingHintedIndexStatus(missing.entityType, missing.hint.Token, missing.hint))
	}
	return statuses
}

// checkHintedIndexes fails for a hint that missingHintedIndexStatuses warns
// about, if the setting for it says so.
func checkHintedIndexes(g *graph.Graph, q *Query) error {
	if settingNamed(hintErrorsSetting).current() != "true" {
		return nil
	}
	for _, missing := range missingHintedIndexes(g, q) {
		if missing.hint.Kind == "JOIN" {
			return &statusError{fmt.Errorf("cypher: no plan can fulfil the hint %s", missing.hint.text()), gqlstatus.New("42N76", missing.hint.text())}
		}
		index := missing.hint.index(missing.entityType)
		return &IndexError{indexNotFoundCode, "No such index: " + index, gqlstatus.New("42001").Because("22N69", index)}
	}
	return nil
}

// index describes the index of the hint.
func (h PlannerHint) index(entityType string) string {
	properties := make([]string, len(h.Properties))
	for index, property := range h.Properties {
		properties[index] = fmt.Sprintf("`%s`.`%s`", h.Variable, property)
	}
	target := fmt.Sprintf("(`%s`:`%s`)", h.Variable, h.Token)
	if entityType == "RELATIONSHIP" {
		target = fmt.Sprintf("()-[`%s`:`%s`]-()", h.Variable, h.Token)
	}
	return fmt.Sprintf("%s FOR %s ON (%s)", strings.TrimSpace(h.IndexType+" INDEX"), target, strings.Join(properties, ", "))
}

func missingHintedIndexes(g *graph.Graph, q *Query) []missingHintedIndex {
	if q == nil {
		return nil
	}
	missing := missingHintedIndexesIn(g, q.Clauses)
	for _, nested := range []*Query{q.UnionLeft, q.Union, q.NextQuery} {
		missing = append(missing, missingHintedIndexes(g, nested)...)
	}
	return missing
}

func missingHintedIndexesIn(g *graph.Graph, clauses []Clause) []missingHintedIndex {
	var missing []missingHintedIndex
	for _, clause := range clauses {
		switch value := clause.(type) {
		case UnionClause:
			for _, part := range value.Parts() {
				missing = append(missing, missingHintedIndexesIn(g, []Clause{part})...)
			}
		case SubqueryClause:
			if len(value.Clauses) != 0 {
				if _, routed := value.Clauses[0].(UseClause); routed {
					// These clauses run against another graph's schema.
					continue
				}
			}
			missing = append(missing, missingHintedIndexesIn(g, value.Clauses)...)
		case MatchClause:
			for _, hint := range value.PlannerHints {
				if hint.Kind == "JOIN" && hint.impossible {
					missing = append(missing, missingHintedIndex{hint: hint})
				}
				if hint.Kind != "INDEX" {
					continue
				}
				entityType := hintedEntityType(value, hint)
				if !hintedIndexExists(g, entityType, hint.Token, hint) {
					missing = append(missing, missingHintedIndex{entityType, hint})
				}
			}
		}
	}
	return missing
}

func missingHintedIndexStatus(entityType, token string, hint PlannerHint) map[string]any {
	family := strings.TrimSpace(hint.IndexType + " INDEX")
	return map[string]any{
		"gql_status":  "01N31",
		"neo4j_code":  "Neo.ClientNotification.Schema.HintedIndexNotFound",
		"title":       "The request (directly or indirectly) referred to an index that does not exist.",
		"description": fmt.Sprintf("The hinted index does not exist, please check the schema (index is: %s)", hint.index(entityType)),
		"status_description": fmt.Sprintf("warn: hinted index does not exist. Unable to create a plan with '%s :%s(%s)' because the index does not exist.",
			family, token, strings.Join(hint.Properties, ", ")),
		"diagnostic_record": map[string]any{
			"OPERATION": "", "OPERATION_CODE": "0", "CURRENT_SCHEMA": "/",
			"_classification": "HINT", "_severity": "WARNING",
		},
	}
}

func plannerHintHasTextPredicate(match MatchClause, variable string, properties []string) bool {
	if len(properties) != 1 {
		return false
	}
	predicate := extractIndexRangePredicates(match.Patterns, match.Where)[variable][properties[0]]
	return isTextSearchOperator(predicate.Operator)
}

// plannerHintHasStringEquality reports whether an equality or IN predicate can
// use a TEXT index. The compared value must be a string, or an expression whose
// type is unknown until execution, such as a parameter.
func plannerHintHasStringEquality(match MatchClause, variable string, properties []string) bool {
	if len(properties) != 1 {
		return false
	}
	property := properties[0]
	mayBeString := func(expression Expr) bool {
		if _, propertyValue := expression.(PropExpr); propertyValue {
			return false
		}
		typ := inferStaticCypherType(nil, expression)
		return typ != "NULL" && acceptsStaticType("STRING", typ)
	}
	if value := extractIndexEqualityPredicates(match.Patterns, match.Where)[variable][property]; value != nil && mayBeString(value) {
		return true
	}
	if value := patternPropertyValue(match.Patterns, variable, property); value != nil && mayBeString(value) {
		return true
	}
	values := extractIndexMembershipPredicates(match.Patterns, match.Where)[variable][property]
	if membership, ok := values.(indexMembershipInExpr); ok {
		values = membership.expression
	}
	if values == nil {
		return false
	}
	list, ok := values.(ListExpr)
	if !ok {
		return acceptsStaticType("LIST<STRING>", inferStaticCypherType(nil, values))
	}
	for _, element := range list.Elems {
		if !mayBeString(element) {
			return false
		}
	}
	return len(list.Elems) != 0
}

func plannerRelationshipScanHintVariables(match MatchClause) map[string]bool {
	var scanVariables map[string]bool
	for _, hint := range match.PlannerHints {
		if hint.Kind != "SCAN" {
			continue
		}
		if !plannerRelationshipScanHintUsable(match, hint) {
			continue
		}
		if scanVariables == nil {
			scanVariables = make(map[string]bool)
		}
		scanVariables[hint.Variable] = true
	}
	return scanVariables
}

func plannerRelationshipScanHintUsable(match MatchClause, hint PlannerHint) bool {
	if match.Optional || len(match.Patterns) != 1 {
		return false
	}
	pattern := match.Patterns[0]
	if pattern.PathVar != "" || pattern.PathSelector != "" || pattern.Prefix != nil || pattern.Quantified != nil || len(pattern.Elements) != 3 {
		return false
	}
	start, startOK := pattern.Elements[0].(NodeElem)
	relationship, relationshipOK := pattern.Elements[1].(RelElem)
	end, endOK := pattern.Elements[2].(NodeElem)
	return startOK && relationshipOK && endOK && relationship.Var == hint.Variable && !relationship.VarLength &&
		containsString(relationship.Types, hint.Token) && relationshipScanCompatibleNode(start) && relationshipScanCompatibleNode(end) &&
		plannerRelationshipScanHintExpressionsSupported(relationship, pattern) && uniquePatternBindings(pattern)
}

// plannerRelationshipScanHintExpressionsSupported permits deterministic
// relationship predicates to reference variables bound by an earlier clause.
// Those values are evaluated per input row by the forced scan executor. The
// relationship itself may appear only in its inline WHERE predicate, after it
// has been bound; property-map expressions run before that binding exists.
func plannerRelationshipScanHintExpressionsSupported(relationship RelElem, pattern Pattern) bool {
	patternVariables := make(map[string]bool)
	for _, element := range pattern.Elements {
		switch value := element.(type) {
		case NodeElem:
			if value.Var != "" {
				patternVariables[value.Var] = true
			}
		case RelElem:
			if value.Var != "" {
				patternVariables[value.Var] = true
			}
		}
	}
	for _, expression := range relationship.Props {
		if !dynamicTokenExpressionIsPure(expression) {
			return false
		}
		for _, variable := range exprVars(expression) {
			if patternVariables[variable] {
				return false
			}
		}
	}
	if relationship.Where == nil {
		return true
	}
	if !dynamicTokenExpressionIsPure(relationship.Where) {
		return false
	}
	for _, variable := range exprVars(relationship.Where) {
		if patternVariables[variable] && variable != relationship.Var {
			return false
		}
	}
	return true
}

func plannerRelationshipScanExpressionsHaveOuterReferences(relationship RelElem, pattern Pattern) bool {
	patternVariables := make(map[string]bool)
	for _, element := range pattern.Elements {
		switch value := element.(type) {
		case NodeElem:
			if value.Var != "" {
				patternVariables[value.Var] = true
			}
		case RelElem:
			if value.Var != "" {
				patternVariables[value.Var] = true
			}
		}
	}
	for _, expression := range relationship.Props {
		for _, variable := range exprVars(expression) {
			if !patternVariables[variable] {
				return true
			}
		}
	}
	for _, variable := range exprVars(relationship.Where) {
		if variable != relationship.Var && !patternVariables[variable] {
			return true
		}
	}
	return false
}

func plannerRelationshipScanExpressionsSupported(relationship RelElem) bool {
	for _, expression := range relationship.Props {
		if !plannerHashJoinExpressionIsIndependent(expression, nil) {
			return false
		}
	}
	allowed := map[string]bool{}
	if relationship.Var != "" {
		allowed[relationship.Var] = true
	}
	return plannerHashJoinExpressionIsIndependent(relationship.Where, allowed)
}

func plannerScanHintVariables(match MatchClause) map[string]bool {
	var scanVariables map[string]bool
	for _, hint := range match.PlannerHints {
		if hint.Kind != "SCAN" {
			continue
		}
		if scanVariables == nil {
			scanVariables = make(map[string]bool)
		}
		scanVariables[hint.Variable] = true
	}
	return scanVariables
}

func matchHasPlannerScanHint(match MatchClause, variable string) bool {
	for _, hint := range match.PlannerHints {
		if hint.Kind == "SCAN" && hint.Variable == variable {
			return true
		}
	}
	return false
}

func plannerSchemaIndexAllowed(ctx *EvalCtx, variable string) bool {
	return ctx != nil && !ctx.scanHintVariables[variable]
}

// plannerOptionalHashJoinHint selects independent fixed or quantified
// relationship chains in OPTIONAL MATCH for hash joining on any already-bound
// node in the chain. Other valid JOIN hint shapes remain advisory until their
// build/probe semantics are represented by the executor and profile plan.
func plannerOptionalHashJoinHint(match MatchClause) (Pattern, string, bool) {
	pattern, variables, supported := plannerOptionalHashJoinHints(match)
	if !supported || len(variables) != 1 {
		return Pattern{}, "", false
	}
	return pattern, variables[0], true
}

func plannerOptionalHashJoinHints(match MatchClause) (Pattern, []string, bool) {
	if !match.Optional || match.Where != nil || match.Search != nil || len(match.Patterns) != 1 {
		return Pattern{}, nil, false
	}
	pattern := match.Patterns[0]
	if !optionalHashJoinPathModeSupported(pattern.PathMode, match.RepeatableElements) ||
		(pattern.PathSelector != "" && pattern.Quantified == nil) ||
		(pattern.PathSelector == "" && (pattern.PathSelectorCount != 0 || pattern.PathSelectorCountExpr != nil)) ||
		pattern.SubpathVar != "" || pattern.Where != nil {
		return Pattern{}, nil, false
	}
	if pattern.Quantified != nil {
		return plannerOptionalHashJoinQuantifiedPattern(match, pattern)
	}
	if pattern.Prefix != nil || len(pattern.Elements) < 3 || len(pattern.Elements)%2 == 0 {
		return Pattern{}, nil, false
	}
	seenNodes := make(map[string]bool, len(pattern.Elements)/2+1)
	seenRelationships := make(map[string]bool, len(pattern.Elements)/2)
	for index := 0; index < len(pattern.Elements); index++ {
		element := pattern.Elements[index]
		if index%2 == 0 {
			node, ok := element.(NodeElem)
			if !ok || len(node.DynamicLabels) != 0 || !optionalHashJoinLabelExpressionSupported(node.LabelExpr) {
				return Pattern{}, nil, false
			}
			if node.Var != "" {
				if seenRelationships[node.Var] {
					return Pattern{}, nil, false
				}
				// Repeated node variables are valid path structure (for example,
				// a cycle whose start and end are the same node). matchPattern
				// enforces the repeated binding while building the hash-join RHS.
				seenNodes[node.Var] = true
			}
			continue
		}
		relationship, ok := element.(RelElem)
		if !ok || len(relationship.DynamicTypes) != 0 ||
			(relationship.VarLength && !relationship.LegacyVarLength && (relationship.MinHops < 0 || relationship.MaxHops < -1)) {
			return Pattern{}, nil, false
		}
		if relationship.Var != "" {
			if seenNodes[relationship.Var] || seenRelationships[relationship.Var] {
				return Pattern{}, nil, false
			}
			seenRelationships[relationship.Var] = true
		}
	}
	for _, hint := range match.PlannerHints {
		if hint.Kind != "JOIN" || hint.impossible || len(hint.JoinVars) == 0 || hint.JoinVars[0] == "" {
			continue
		}
		anchorIndex := fixedPatternNodeIndex(pattern, hint.JoinVars[0])
		if anchorIndex < 0 || len(hint.JoinVars) != len(uniqueStrings(hint.JoinVars)) {
			continue
		}
		validJoinKeys := true
		for _, variable := range hint.JoinVars {
			if variable == "" || fixedPatternNodeIndex(pattern, variable) < 0 {
				validJoinKeys = false
				break
			}
		}
		if !validJoinKeys {
			continue
		}
		eligible := true
		for index, element := range pattern.Elements {
			if index%2 == 0 {
				node := element.(NodeElem)
				for _, value := range node.Props {
					if !plannerHashJoinExpressionIsIndependent(value, nil) {
						eligible = false
						break
					}
				}
				if !eligible || !plannerHashJoinExpressionIsIndependent(node.Where, map[string]bool{node.Var: true}) {
					eligible = false
					break
				}
				continue
			}
			relationship := element.(RelElem)
			if relationship.Where != nil && !plannerHashJoinExpressionIsIndependent(relationship.Where, map[string]bool{relationship.Var: true}) {
				eligible = false
				break
			}
			for _, value := range relationship.Props {
				if !plannerHashJoinExpressionIsIndependent(value, nil) {
					eligible = false
					break
				}
			}
			if !eligible {
				break
			}
		}
		if !eligible {
			continue
		}
		return pattern, append([]string(nil), hint.JoinVars...), true
	}
	return Pattern{}, nil, false
}

// optionalHashJoinPathModeSupported admits only path modes whose uniqueness
// semantics remain represented by the ordinary matcher inside the independent
// hash-join branch. ACYCLIC has an explicit no-repeated-node matcher path;
// TRAIL and WALK are safe with the default DIFFERENT RELATIONSHIPS mode, and
// WALK also composes with REPEATABLE ELEMENTS. TRAIL cannot compose with the
// repeatable match mode (the parser rejects that combination as well).
func optionalHashJoinPathModeSupported(mode string, repeatableElements bool) bool {
	switch mode {
	case "":
		return true
	case "ACYCLIC", "TRAIL":
		return !repeatableElements
	case "WALK":
		return true
	default:
		return false
	}
}

// plannerOptionalHashJoinQuantifiedPattern admits a linear fixed scalar prefix
// followed by one linear QPP. A named node in the prefix can be a scalar key;
// one or more group variables in the repeated body can also be used when the
// fixed prefix is static and the incoming row binds each ordered group.
func plannerOptionalHashJoinQuantifiedPattern(match MatchClause, pattern Pattern) (Pattern, []string, bool) {
	if pattern.Prefix == nil || len(pattern.Elements) != 0 || pattern.Quantified == nil ||
		pattern.Quantified.Where != nil || pattern.Quantified.Min < 0 ||
		(pattern.Quantified.Max >= 0 && pattern.Quantified.Max < pattern.Quantified.Min) {
		return Pattern{}, nil, false
	}
	prefix := *pattern.Prefix
	if prefix.Prefix != nil || prefix.Quantified != nil || prefix.Where != nil ||
		prefix.PathVar != "" || !optionalHashJoinPathModeSupported(prefix.PathMode, match.RepeatableElements) ||
		prefix.PathSelector != "" || prefix.PathSelectorCount != 0 || prefix.PathSelectorCountExpr != nil ||
		prefix.SubpathVar != "" || len(prefix.Elements) == 0 || len(prefix.Elements)%2 == 0 {
		return Pattern{}, nil, false
	}
	if pattern.PathSelectorCountExpr != nil &&
		!plannerHashJoinExpressionIsIndependent(pattern.PathSelectorCountExpr, nil) {
		return Pattern{}, nil, false
	}
	prefixVariables := make(map[string]bool, len(prefix.Elements))
	for index, element := range prefix.Elements {
		if index%2 == 0 {
			node, ok := element.(NodeElem)
			if !ok || len(node.DynamicLabels) != 0 || !optionalHashJoinLabelExpressionSupported(node.LabelExpr) {
				return Pattern{}, nil, false
			}
			if node.Var != "" {
				if prefixVariables[node.Var] {
					return Pattern{}, nil, false
				}
				prefixVariables[node.Var] = true
			}
			for _, value := range node.Props {
				if !plannerHashJoinExpressionIsIndependent(value, nil) {
					return Pattern{}, nil, false
				}
			}
			if !plannerHashJoinExpressionIsIndependent(node.Where, map[string]bool{node.Var: true}) {
				return Pattern{}, nil, false
			}
			continue
		}
		relationship, ok := element.(RelElem)
		if !ok || relationship.VarLength || len(relationship.DynamicTypes) != 0 {
			return Pattern{}, nil, false
		}
		if relationship.Var != "" {
			if prefixVariables[relationship.Var] {
				return Pattern{}, nil, false
			}
			prefixVariables[relationship.Var] = true
		}
		for _, value := range relationship.Props {
			if !plannerHashJoinExpressionIsIndependent(value, nil) {
				return Pattern{}, nil, false
			}
		}
		if !plannerHashJoinExpressionIsIndependent(relationship.Where, map[string]bool{relationship.Var: true}) {
			return Pattern{}, nil, false
		}
	}
	inner := pattern.Quantified.Pattern
	if inner.Prefix != nil || inner.Quantified != nil || inner.Where != nil || inner.PathVar != "" ||
		inner.PathMode != "" || inner.PathSelector != "" || inner.PathSelectorCount != 0 ||
		inner.PathSelectorCountExpr != nil || inner.SubpathVar != "" ||
		len(inner.Elements) < 3 || len(inner.Elements)%2 == 0 {
		return Pattern{}, nil, false
	}
	seen := make(map[string]bool, len(prefixVariables)+len(inner.Elements))
	for variable := range prefixVariables {
		seen[variable] = true
	}
	for index, element := range inner.Elements {
		if index%2 == 0 {
			node, ok := element.(NodeElem)
			if !ok || len(node.DynamicLabels) != 0 || !optionalHashJoinLabelExpressionSupported(node.LabelExpr) {
				return Pattern{}, nil, false
			}
			if node.Var != "" {
				if seen[node.Var] {
					return Pattern{}, nil, false
				}
				seen[node.Var] = true
			}
			for _, value := range node.Props {
				if !plannerHashJoinExpressionIsIndependent(value, nil) {
					return Pattern{}, nil, false
				}
			}
			if !plannerHashJoinExpressionIsIndependent(node.Where, map[string]bool{node.Var: true}) {
				return Pattern{}, nil, false
			}
			continue
		}
		relationship, ok := element.(RelElem)
		if !ok || relationship.VarLength || len(relationship.DynamicTypes) != 0 {
			return Pattern{}, nil, false
		}
		if relationship.Var != "" {
			if seen[relationship.Var] {
				return Pattern{}, nil, false
			}
			seen[relationship.Var] = true
		}
		for _, value := range relationship.Props {
			if !plannerHashJoinExpressionIsIndependent(value, nil) {
				return Pattern{}, nil, false
			}
		}
		if !plannerHashJoinExpressionIsIndependent(relationship.Where, map[string]bool{relationship.Var: true}) {
			return Pattern{}, nil, false
		}
	}
	for _, hint := range match.PlannerHints {
		if hint.Kind == "JOIN" && len(hint.JoinVars) == 1 && hint.JoinVars[0] != "" {
			for index := 0; index < len(prefix.Elements); index += 2 {
				node := prefix.Elements[index].(NodeElem)
				if node.Var == hint.JoinVars[0] {
					return pattern, []string{node.Var}, true
				}
			}
		}
	}
	return Pattern{}, nil, false
}

func optionalHashJoinLabelExpressionSupported(expression *LabelExpr) bool {
	return expression == nil || staticLabelExpressionTree(*expression)
}

func uniqueStrings(values []string) []string {
	seen := make(map[string]bool, len(values))
	unique := make([]string, 0, len(values))
	for _, value := range values {
		if !seen[value] {
			seen[value] = true
			unique = append(unique, value)
		}
	}
	return unique
}

// plannerHashJoinExpressionIsIndependent restricts an independently built
// optional hash-join RHS to deterministic expressions over the current
// pattern element (for inline predicates) or constants/parameters (for
// property maps). This keeps volatile functions and references to unrelated
// outer bindings on the ordinary correlated matcher path.
func plannerHashJoinExpressionIsIndependent(expression Expr, allowedVariables map[string]bool) bool {
	if expression == nil {
		return true
	}
	if !dynamicTokenExpressionIsPure(expression) {
		return false
	}
	independent := true
	walk(expression, func(value Expr) bool {
		if variable, ok := value.(VarExpr); ok && !allowedVariables[variable.Name] {
			independent = false
			return false
		}
		return true
	})
	return independent
}

func plannerOptionalHashJoinAnchor(pattern Pattern, variable string) (NodeElem, bool) {
	if variable == "" {
		return NodeElem{}, false
	}
	if pattern.Prefix != nil {
		if anchor, ok := plannerOptionalHashJoinAnchor(*pattern.Prefix, variable); ok {
			return anchor, true
		}
	}
	for index := 0; index < len(pattern.Elements); index += 2 {
		node, ok := pattern.Elements[index].(NodeElem)
		if ok && node.Var == variable {
			return node, true
		}
	}
	return NodeElem{}, false
}

// plannerOptionalHashJoinVariableLengthScanNode returns the canonical source
// node for the supported single-segment variable-length OPTIONAL hash join.
// Neo4j builds that branch in pattern order even when the hinted key is the
// terminal endpoint; the completed RHS is still hashed by the requested key.
func plannerOptionalHashJoinVariableLengthScanNode(pattern Pattern, variables []string) (NodeElem, bool) {
	if len(variables) != 1 || variables[0] == "" || len(pattern.Elements) != 3 {
		return NodeElem{}, false
	}
	start, startOK := pattern.Elements[0].(NodeElem)
	relationship, relationshipOK := pattern.Elements[1].(RelElem)
	end, endOK := pattern.Elements[2].(NodeElem)
	if !startOK || !relationshipOK || !endOK || !relationship.VarLength || start.Var == "" || end.Var == "" ||
		(variables[0] != start.Var && variables[0] != end.Var) {
		return NodeElem{}, false
	}
	return start, true
}

// optionalHashJoinSelectiveFirstRelationship reports whether a deliberately
// narrow two-hop OPTIONAL hash-join shape can be seeded more cheaply from its
// first typed relationship than from the first node label. Execution and plan
// construction share this predicate so PROFILE never describes a different
// access path than the matcher actually uses.
func optionalHashJoinSelectiveFirstRelationship(g *graph.Graph, pattern Pattern, joinVariables []string) bool {
	if g == nil || len(joinVariables) == 0 || len(pattern.Elements) != 5 {
		return false
	}
	start, startOK := pattern.Elements[0].(NodeElem)
	middle, middleOK := pattern.Elements[2].(NodeElem)
	end, endOK := pattern.Elements[4].(NodeElem)
	firstRel, firstRelOK := pattern.Elements[1].(RelElem)
	secondRel, secondRelOK := pattern.Elements[3].(RelElem)
	if !startOK || !middleOK || !endOK || !firstRelOK || !secondRelOK ||
		start.Var == "" || middle.Var == "" || end.Var == "" || start.Var == middle.Var || start.Var == end.Var || middle.Var == end.Var ||
		len(start.DynamicLabels) != 0 || len(middle.DynamicLabels) != 0 || len(end.DynamicLabels) != 0 ||
		len(start.Props) != 0 || start.Where != nil || len(middle.Props) != 0 || middle.Where != nil || len(end.Props) != 0 || end.Where != nil ||
		firstRel.VarLength || firstRel.Var != "" || len(firstRel.Types) != 1 || len(firstRel.DynamicTypes) != 0 || len(firstRel.Props) != 0 || firstRel.Where != nil ||
		secondRel.VarLength || secondRel.Var != "" || len(secondRel.Types) != 1 || len(secondRel.DynamicTypes) != 0 || len(secondRel.Props) != 0 || secondRel.Where != nil ||
		(firstRel.Dir != DirOutgoing && firstRel.Dir != DirIncoming) || (secondRel.Dir != DirOutgoing && secondRel.Dir != DirIncoming) ||
		firstRel.Types[0] == secondRel.Types[0] || len(start.Labels) == 0 {
		return false
	}
	joinSet := make(map[string]struct{}, len(joinVariables))
	hasStartKey, hasSuffixKey := false, false
	for _, variable := range joinVariables {
		if variable == "" {
			return false
		}
		if _, duplicate := joinSet[variable]; duplicate {
			return false
		}
		joinSet[variable] = struct{}{}
		switch variable {
		case start.Var:
			hasStartKey = true
		case middle.Var, end.Var:
			hasSuffixKey = true
		default:
			return false
		}
	}
	// A single-key join keeps the historical suffix-seeded shapes. Composite
	// keys can use the same physical branch when they bind both the start and
	// at least one node in the scanned suffix; the completed independent RHS
	// is still hashed by the entire tuple.
	if len(joinVariables) == 1 {
		if hasStartKey || !hasSuffixKey {
			return false
		}
	} else if !hasStartKey || !hasSuffixKey {
		return false
	}
	startCandidates := float64(g.NodeCountByLabel(start.Labels[0]))
	if len(start.Labels) > 1 {
		startCandidates = float64(g.NodeCount())
	}
	// Seed from the final relationship next to the bound hash-join side. Neo4j
	// builds this independent branch right-to-left for both terminal and
	// interior join anchors, then expands the remaining prefix toward the start.
	relationshipCandidates := float64(g.RelCountByType(secondRel.Types[0]))
	return relationshipCandidates > 0 && startCandidates > 0 && relationshipCandidates <= startCandidates
}

// optionalHashJoinRelationshipTypeScan reports whether a single fixed
// relationship is a cheaper independent build side than scanning the hinted
// endpoint. The caller executes the complete pattern against an empty row,
// then hashes those matches by the bound endpoint for the OPTIONAL probe.
func optionalHashJoinRelationshipTypeScan(g *graph.Graph, params Params, pattern Pattern, joinVariables []string) bool {
	if g == nil || len(joinVariables) != 1 || pattern.PathVar != "" || pattern.PathSelector != "" ||
		pattern.PathSelectorCount != 0 || pattern.PathSelectorCountExpr != nil || pattern.SubpathVar != "" ||
		pattern.Prefix != nil || pattern.Quantified != nil || len(pattern.Elements) != 3 {
		return false
	}
	start, startOK := pattern.Elements[0].(NodeElem)
	relationship, relationshipOK := pattern.Elements[1].(RelElem)
	end, endOK := pattern.Elements[2].(NodeElem)
	if !startOK || !relationshipOK || !endOK || start.Var == "" || end.Var == "" ||
		(start.Var != joinVariables[0] && end.Var != joinVariables[0]) || relationship.VarLength ||
		len(relationship.Types) == 0 || len(relationship.DynamicTypes) != 0 || len(relationship.Props) != 0 || relationship.Where != nil ||
		!optionalHashJoinRelationshipScanEndpointCompatibleNode(start) || !optionalHashJoinRelationshipScanEndpointCompatibleNode(end) || !uniquePatternBindings(pattern) {
		return false
	}
	types, _, _ := relationshipScanTypes(g, NewEvalCtx(g, params), relationship)
	anchor := start
	if end.Var == joinVariables[0] {
		anchor = end
	}
	scanRows := relationshipTypeScanEstimatedRows(g, types, relationship.Dir)
	return scanRows < estimateNodeCandidates(g, anchor, params) &&
		scanRows < relationshipScanCandidateCount(g, start, params)
}

func optionalHashJoinRelationshipScanEndpointCompatibleNode(node NodeElem) bool {
	return len(node.DynamicLabels) == 0 && optionalHashJoinLabelExpressionSupported(node.LabelExpr)
}

func fixedPatternNodeIndex(pattern Pattern, variable string) int {
	if variable == "" {
		return -1
	}
	for index := 0; index < len(pattern.Elements); index += 2 {
		node, ok := pattern.Elements[index].(NodeElem)
		if ok && node.Var == variable {
			return index
		}
	}
	return -1
}

// plannerFixedPathHashJoinHint recognizes an uncorrelated, non-optional fixed
// path that USING JOIN ON can split at one of its interior nodes.
func plannerFixedPathHashJoinHint(match MatchClause) (Pattern, string, bool) {
	if match.Optional || match.Where != nil || match.Search != nil || len(match.Patterns) != 1 {
		return Pattern{}, "", false
	}
	pattern := match.Patterns[0]
	if pattern.PathVar != "" || pattern.PathMode != "" || pattern.PathSelector != "" ||
		pattern.PathSelectorCount != 0 || pattern.PathSelectorCountExpr != nil || pattern.SubpathVar != "" ||
		pattern.Prefix != nil || pattern.Quantified != nil || pattern.Where != nil || len(pattern.Elements) < 5 || len(pattern.Elements)%2 == 0 {
		return Pattern{}, "", false
	}
	seen := make(map[string]bool, 5)
	for index, element := range pattern.Elements {
		name := ""
		if index%2 == 0 {
			value, ok := element.(NodeElem)
			if !ok || value.Where != nil || len(value.Props) != 0 || len(value.DynamicLabels) != 0 || value.LabelExpr != nil {
				return Pattern{}, "", false
			}
			name = value.Var
		} else {
			value, ok := element.(RelElem)
			if !ok || value.VarLength || len(value.DynamicTypes) != 0 || len(value.Props) != 0 || value.Where != nil {
				return Pattern{}, "", false
			}
			name = value.Var
		}
		if name != "" {
			if seen[name] {
				return Pattern{}, "", false
			}
			seen[name] = true
		}
	}
	for _, hint := range match.PlannerHints {
		if hint.Kind == "JOIN" && !hint.impossible && len(hint.JoinVars) == 1 && fixedPathHashJoinAnchorIndex(pattern, hint.JoinVars[0]) >= 0 {
			return pattern, hint.JoinVars[0], true
		}
	}
	return Pattern{}, "", false
}

func fixedPathHashJoinAnchorIndex(pattern Pattern, variable string) int {
	if variable == "" {
		return -1
	}
	for index := 2; index < len(pattern.Elements)-1; index += 2 {
		node, ok := pattern.Elements[index].(NodeElem)
		if ok && node.Var == variable {
			return index
		}
	}
	return -1
}

// patternPropertyValue returns the value that a pattern's property map requires
// for the variable, or nil when no map mentions the property.
func patternPropertyValue(patterns []Pattern, variable, property string) Expr {
	for _, pattern := range patterns {
		for _, element := range pattern.Elements {
			switch value := element.(type) {
			case NodeElem:
				if value.Var == variable && value.Props[property] != nil {
					return value.Props[property]
				}
			case RelElem:
				if value.Var == variable && value.Props[property] != nil {
					return value.Props[property]
				}
			}
		}
		if pattern.Prefix != nil {
			if value := patternPropertyValue([]Pattern{*pattern.Prefix}, variable, property); value != nil {
				return value
			}
		}
		if pattern.Quantified != nil {
			if value := patternPropertyValue([]Pattern{pattern.Quantified.Pattern}, variable, property); value != nil {
				return value
			}
		}
	}
	return nil
}
