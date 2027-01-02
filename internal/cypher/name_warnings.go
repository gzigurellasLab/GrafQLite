package cypher

import (
	"fmt"
	"strings"
	"unicode/utf16"
)

// KnownNames tells which names a database has, or had.
type KnownNames interface {
	HasLabel(name string) bool
	HasRelationshipType(name string) bool
	HasPropertyKey(name string) bool
}

// UnknownNameWarnings returns a notification for each place where a query
// refers to a label, relationship type or property that the database does not
// have. A query that writes gets none, because it can create the names. The
// version is that of a query that names none. The names of a part that runs on
// another graph than the named database are not checked.
func UnknownNameWarnings(query *Query, version string, known KnownNames, database string) []any {
	if query == nil || HasWrite(query) {
		return nil
	}
	var unknown []nameRead
	needsTypes := false
	own, _ := firstUse(query)
	for _, read := range query.names {
		if read.use != nil && read.use.at != own.at && !read.use.selects(database) {
			continue
		}
		if !read.isKnown(known) {
			unknown = append(unknown, read)
			needsTypes = needsTypes || read.owner != nil
		}
	}
	if len(unknown) == 0 {
		return nil
	}
	owners := ownerTypes{}
	if needsTypes {
		if query.CypherVersion != "" {
			version = query.CypherVersion
		}
		scope := newSemScope()
		scope.cypherVersion, scope.owners = version, owners
		// The query was analyzed before it ran, so there is no error to report.
		_ = analyzeQuery(scope, query, nil)
	}
	var warnings []any
	for _, read := range unknown {
		kind := read.kind
		if read.owner != nil {
			owner := owners[ownerKey(read.owner)]
			switch {
			case owner == "":
				continue // a map or a value of unknown type
			case kind == labelOrTypeName && owner == "RELATIONSHIP":
				kind = relationshipTypeName
			case kind == labelOrTypeName:
				kind = labelName
			}
			if kind == labelName && known.HasLabel(read.name) || kind == relationshipTypeName && known.HasRelationshipType(read.name) {
				continue
			}
		}
		if status := unknownNameStatus(kind, read.name); status != nil {
			status["diagnostic_record"].(map[string]any)["_position"] = NotificationPosition(query.text, read.offset)
			warnings = append(warnings, status)
		}
	}
	return warnings
}

// setGraphOfNames notes the USE of a part for the names after the first ones. A
// subquery has noted its own before.
func (p *parser) setGraphOfNames(first int, clauses []Clause) {
	if len(clauses) == 0 {
		return
	}
	use, ok := clauses[0].(UseClause)
	if _, with := clauses[0].(WithClause); with && len(clauses) > 1 {
		use, ok = clauses[1].(UseClause)
	}
	if !ok {
		return
	}
	for i := first; i < len(p.names); i++ {
		if p.names[i].use == nil {
			p.names[i].use = &use
		}
	}
}

// selects reports whether the clause has the name of the database.
func (c UseClause) selects(database string) bool {
	name, ok := dottedName(c.Graph)
	return ok && (strings.EqualFold(name, database) || IsDefaultDatabaseName(name) && IsDefaultDatabaseName(database))
}

func (read nameRead) isKnown(known KnownNames) bool {
	switch read.kind {
	case labelName:
		return known.HasLabel(read.name)
	case relationshipTypeName:
		return known.HasRelationshipType(read.name)
	case labelOrTypeName:
		return known.HasLabel(read.name) && known.HasRelationshipType(read.name)
	case propertyName:
		return known.HasPropertyKey(read.name)
	}
	return true
}

func unknownNameStatus(kind nameKind, name string) map[string]any {
	text := func(status, code, title, plural, singular, what, called string) map[string]any {
		return map[string]any{
			"gql_status": status,
			"neo4j_code": "Neo.ClientNotification.Statement." + code,
			"title":      title,
			"description": fmt.Sprintf("One of the %s in your query is not available in the database, make sure you didn't misspell it "+
				"or that the label is available when you run this statement in your application (the missing %s is: %s)", plural, singular, name),
			"status_description": fmt.Sprintf("warn: %s does not exist. The %s `%s` does not exist. Verify that the spelling is correct.", what, called, name),
			"diagnostic_record": map[string]any{
				"OPERATION": "", "OPERATION_CODE": "0", "CURRENT_SCHEMA": "/",
				"_classification": "UNRECOGNIZED", "_severity": "WARNING",
			},
		}
	}
	switch kind {
	case labelName:
		return text("01N50", "UnknownLabelWarning", "The provided label is not in the database.",
			"labels", "label name", "label", "label")
	case relationshipTypeName:
		return text("01N51", "UnknownRelationshipTypeWarning", "The provided relationship type is not in the database.",
			"relationship types", "relationship type", "relationship type", "relationship type")
	case propertyName:
		return text("01N52", "UnknownPropertyKeyWarning", "The provided property key is not in the database",
			"property names", "property name", "property key", "property")
	}
	return nil
}

// NotificationPosition describes a byte offset in the query as Neo4j does: it
// counts UTF-16 units, the offset from zero and the line and column from one.
func NotificationPosition(query string, at int) map[string]any {
	units := func(text string) int64 { return int64(len(utf16.Encode([]rune(text)))) }
	before := query[:at]
	return map[string]any{
		"offset": units(before),
		"line":   int64(strings.Count(before, "\n") + 1),
		"column": units(before[strings.LastIndex(before, "\n")+1:]) + 1,
	}
}
