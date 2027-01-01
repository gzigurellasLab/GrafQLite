package cypher

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"
)

// deprecatedUse is a place where a query may use something deprecated. The
// status depends on the language version, and is nil if nothing is deprecated.
type deprecatedUse struct {
	offset int
	status func(version string) map[string]any
}

// wholeQuery is the offset of a deprecation that Neo4j reports without a position.
const wholeQuery = -1

// noteDeprecated keeps a possible deprecation. A parser of a part of the text
// does not know the positions, and keeps none.
func (p *parser) noteDeprecated(offset int, status func(version string) map[string]any) {
	if p.deprecations != nil {
		p.deprecations[offset] = deprecatedUse{offset: offset, status: status}
	}
}

// DeprecationWarnings returns a notification for each use of a deprecated
// function, procedure or syntax, for each procedure whose output will change,
// for each variable of a subquery that hides an outer one, and for each OPTIONAL
// before a call that returns no rows. The version is that of a query that names none.
func DeprecationWarnings(query *Query, version string) []any {
	if query == nil {
		return nil
	}
	if query.CypherVersion != "" {
		version = query.CypherVersion
	}
	uses := slices.Clone(query.deprecatedNames)
	for _, key := range slices.Sorted(maps.Keys(query.deprecations)) {
		uses = append(uses, query.deprecations[key])
	}
	for _, key := range slices.Sorted(maps.Keys(query.optionals)) {
		uses = append(uses, query.optionals[key])
	}
	if query.deprecatedByType {
		uses = slices.AppendSeq(uses, maps.Values(deprecationsByType(query, version)))
	}
	slices.SortStableFunc(uses, func(a, b deprecatedUse) int { return cmp.Compare(a.offset, b.offset) })
	var warnings []any
	for _, use := range uses {
		status := use.status(version)
		if status == nil {
			continue
		}
		record := map[string]any{
			"OPERATION": "", "OPERATION_CODE": "0", "CURRENT_SCHEMA": "/",
			"_classification": "DEPRECATION", "_severity": "WARNING",
		}
		if status["neo4j_code"] == nil {
			status["neo4j_code"] = "Neo.ClientNotification.Statement.FeatureDeprecationWarning"
			status["title"] = "This feature is deprecated and will be removed in future versions."
		} else {
			record["_classification"] = "GENERIC"
			switch code := status["gql_status"].(string); {
			case code == "01N84":
				record["_classification"] = "UNSUPPORTED"
			case strings.HasPrefix(code, "03"):
				record["_severity"] = "INFORMATION"
			}
		}
		if use.offset != wholeQuery {
			record["_position"] = NotificationPosition(query.text, use.offset)
		}
		status["diagnostic_record"] = record
		warnings = append(warnings, status)
	}
	return warnings
}

func deprecatedStatus(message, description string) map[string]any {
	return map[string]any{
		"gql_status": "01N00", "description": description,
		"status_description": "warn: feature deprecated. " + message,
	}
}

func replacedStatus(old, replacement, description string) map[string]any {
	return map[string]any{
		"gql_status": "01N01", "description": description,
		"status_description": fmt.Sprintf("warn: feature deprecated with replacement. %s is deprecated. It is replaced by %s.", old, replacement),
	}
}

func removedStatus(old, description string) map[string]any {
	return map[string]any{
		"gql_status": "01N02", "description": description,
		"status_description": fmt.Sprintf("warn: feature deprecated without replacement. %s is deprecated and will be removed without a replacement.", old),
	}
}

func changedOutputStatus(procedure, warning string) map[string]any {
	return map[string]any{
		"gql_status": "01N62", "neo4j_code": "Neo.ClientNotification.Procedure.ProcedureWarning",
		"title":       "The query used a procedure that generated a warning.",
		"description": "The query used a procedure that generated a warning. (" + warning + ")",
		"status_description": "warn: procedure or function execution warning. Execution of the procedure " +
			procedure + "() generated the warning " + warning,
	}
}

func deprecatedID(version string) map[string]any {
	if version != "25" {
		return removedStatus("id", "The query used a deprecated function: `id`.")
	}
	const replacement = "elementId or consider using an application-generated id"
	return replacedStatus("id", replacement, "The query used a deprecated function. ('id' has been replaced by '"+replacement+"')")
}

// replacedFunctions has the new name of each function that got another one.
var replacedFunctions = map[string]string{"stdev_samp": "stdDev_samp", "stdev_pop": "stdDev_pop"}

func replacedFunction(name string) func(string) map[string]any {
	return func(string) map[string]any {
		replacement := replacedFunctions[name]
		return replacedStatus(name, replacement, fmt.Sprintf("The query used a deprecated function. ('%s' has been replaced by '%s')", name, replacement))
	}
}

func deprecatedProcedure(name string) func(string) map[string]any {
	return func(version string) map[string]any {
		if version != "25" && (name == "db.schema.nodeTypeProperties" || name == "db.schema.relTypeProperties") {
			return changedOutputStatus(name, "The field `propertyTypes` will change output format in the next major version.")
		}
		procedure, found := ProcedureForCypherVersion(name, version)
		if !found || !procedure.IsDeprecated {
			return nil
		}
		if procedure.DeprecatedBy == "" {
			return removedStatus(name, "The query used a deprecated procedure: `"+name+"`.")
		}
		replacement := procedure.DeprecatedBy
		return replacedStatus(name, replacement, fmt.Sprintf("The query used a deprecated procedure. ('%s' has been replaced by '%s')", name, replacement))
	}
}

// deprecatedSubquery reports CALL { ... } without the variables that it imports.
func deprecatedSubquery(clauses []Clause, optional bool) func(string) map[string]any {
	return func(version string) map[string]any {
		call, now := "CALL", "now "
		if version == "25" {
			now = ""
			if optional {
				call = "OPTIONAL CALL"
			}
		}
		text := call + " subquery without a variable scope clause is "
		advice := "deprecated. Use " + call + " (" + importedNames(clauses, version == "25") + ") { ... }"
		return deprecatedStatus(text+advice, text+now+advice)
	}
}

// importedNames returns what the WITH at the start of a subquery imports.
// Cypher 5 repeats a name that several parts of a UNION import.
func importedNames(clauses []Clause, once bool) string {
	parts := [][]Clause{clauses}
	if union, ok := clauses[0].(UnionClause); ok {
		parts = nil
		for _, part := range union.Parts() {
			parts = append(parts, part.Clauses)
		}
	}
	var names []string
	for _, part := range parts {
		imports, ok := part[0].(WithClause)
		if !ok {
			continue
		}
		if imports.Star {
			return "*"
		}
		for _, item := range imports.Items {
			variable, ok := item.Expr.(VarExpr)
			if !ok || item.Alias != "" {
				return ""
			}
			if !once || !slices.Contains(names, variable.Name) {
				names = append(names, variable.Name)
			}
		}
	}
	return strings.Join(names, ", ")
}

// typeAlternatives builds how Neo4j writes the types in [:A|:B], and how they
// should be written.
type typeAlternatives struct {
	old, replacement string
	separator        string // the last one in old
	offset           int    // of the last '|' before a colon
}

func (types *typeAlternatives) add(separator, name string) {
	if types.separator != "" && types.separator != separator {
		types.old = "(" + types.old + ")"
	}
	types.old += separator + name
	types.separator = separator
	if types.replacement != "" {
		types.replacement += "|"
	}
	types.replacement += name
}

func (types typeAlternatives) status(string) map[string]any {
	return replacedStatus("':"+types.old+"'", "':"+types.replacement+"'", "The semantics of using colon in the separation of alternative relationship types "+
		"will change in a future version. (Please use ':"+types.replacement+"' instead)")
}

// alternativeText returns an alternative as Neo4j writes it in the message.
func alternativeText(alternative LabelExpr) string {
	if alternative.Op == "name" {
		return neo4jQuoteIdentifier(alternative.Name)
	}
	if literal, ok := alternative.Dynamic.(LitExpr); ok && alternative.Op == "dynamic" {
		if name, ok := literal.Val.(string); ok {
			return `$all("` + name + `")`
		}
	}
	return labelExprText(alternative)
}

func (p *parser) noteDeprecatedOption(name token, value string) {
	switch {
	case strings.EqualFold(name.text, "runtime") && strings.EqualFold(value, "interpreted"):
		p.noteDeprecated(wholeQuery, func(string) map[string]any {
			return replacedStatus("runtime=interpreted", "runtime=slotted", "The query used a deprecated runtime option. "+
				"('runtime=interpreted' is deprecated, please use 'runtime=slotted' instead)")
		})
	case strings.EqualFold(name.text, "plannerVersion") && value == oldestPlanner:
		p.noteDeprecated(name.start, func(string) map[string]any {
			const text = "The Cypher planner version " + oldestPlanner + " is no longer supported. The default planner version is used instead."
			return map[string]any{
				"gql_status":         "01N84",
				"neo4j_code":         "Neo.ClientNotification.Statement.PlannerVersionUnsupportedWarning",
				"title":              "The requested planner version is no longer supported.",
				"description":        text,
				"status_description": "warn: unsupported planner version. " + text,
			}
		})
	case strings.EqualFold(name.text, "connectComponentsPlanner"):
		p.noteDeprecated(name.start, func(string) map[string]any {
			return removedStatus("connectComponentsPlanner", "The Cypher query option `connectComponentsPlanner` is deprecated and will be removed without a replacement. "+
				"The product's default behavior of using a cost-based IDP search algorithm when combining sub-plans will be kept. For more information, see Cypher Manual -> Cypher planner.")
		})
	case strings.EqualFold(name.text, "eagerAnalyzer"):
		p.noteDeprecated(name.start, func(version string) map[string]any {
			if version != "25" {
				return nil
			}
			return removedStatus("eagerAnalyzer", "The Cypher query option `eagerAnalyzer` is deprecated. It will be removed without a replacement. "+
				"The option is ignored, eagerness analysis is systematically performed on the logical plan regardless of the value provided.")
		})
	}
}

// deprecationsByType returns the deprecations that need the types of variables.
// An error of the query is not one of them: the query fails with it.
func deprecationsByType(query *Query, version string) (found map[int]deprecatedUse) {
	var err error
	defer recoverPanic(&err)
	found = map[int]deprecatedUse{}
	scope := newSemScope()
	scope.cypherVersion, scope.deprecations = version, found
	err = analyzeQuery(scope, query, nil)
	return found
}

// noteCopiedEntity reports SET n = m where m is a node or a relationship.
func (s *semScope) noteCopiedEntity(item SetItem) {
	value, ok := item.Value.(VarExpr)
	if !ok || item.valueAt == 0 || s.deprecations == nil {
		return
	}
	operator := " = "
	if item.Kind == SetMergeProps {
		operator = " += "
	}
	change := "SET " + item.Target.(VarExpr).Name + operator
	s.deprecations[item.valueAt] = deprecatedUse{offset: item.valueAt, status: func(string) map[string]any {
		return replacedStatus("'"+change+value.Name+"'", "'"+change+"properties("+value.Name+")'", "The use of nodes or relationships for setting properties is deprecated "+
			"and will be removed in a future version. Please use properties() instead.")
	}}
}
