package boltserver

import (
	"sort"
	"strings"
	"unicode/utf16"
)

const (
	featureDeprecationCode       = "Neo.ClientNotification.Statement.FeatureDeprecationWarning"
	unknownRelationshipTypeCode  = "Neo.ClientNotification.Statement.UnknownRelationshipTypeWarning"
	unknownRelationshipTypeTitle = "The provided relationship type is not in the database."
	unknownRelationshipTypeText  = "One of the relationship types in your query is not available in the database, " +
		"make sure you didn't misspell it or that the label is available when you run this statement in your application " +
		"(the missing relationship type is: %s)"
)

// notificationPosition describes a byte offset in the query as Neo4j does: it
// counts UTF-16 units, the offset from zero and the line and column from one.
func notificationPosition(query string, at int) map[string]any {
	units := func(text string) int64 { return int64(len(utf16.Encode([]rune(text)))) }
	before := query[:at]
	return map[string]any{
		"offset": units(before),
		"line":   int64(strings.Count(before, "\n") + 1),
		"column": units(before[strings.LastIndex(before, "\n")+1:]) + 1,
	}
}

// addStatuses adds a query's notifications to its summary. Bolt 5.7 replaced
// "notifications" with "statuses", which also has one entry for the outcome.
func addStatuses(summary map[string]any, version boltVersion, statuses []any, columns, rows int, explained bool) {
	if version.major < 5 || version.major == 5 && version.minor < 7 {
		if len(statuses) != 0 {
			summary["notifications"] = notificationMetadata(statuses)
		}
		return
	}
	code, description := "00000", "note: successful completion"
	switch {
	case columns == 0 || explained:
		code, description = "00001", "note: successful completion - omitted result"
	case rows == 0:
		code, description = "02000", "note: no data"
	}
	all := append(gqlStatusMetadata(statuses), map[string]any{
		"gql_status":         code,
		"status_description": description,
		"diagnostic_record":  map[string]any{"OPERATION": "", "OPERATION_CODE": "0", "CURRENT_SCHEMA": "/"},
	})
	// The GQL standard puts "no data" first, then warnings, then success.
	rank := func(status any) int {
		code, _ := status.(map[string]any)["gql_status"].(string)
		return strings.Index("02 01 00", (code + "  ")[:2])
	}
	sort.SliceStable(all, func(i, j int) bool {
		first, second := rank(all[i]), rank(all[j])
		return first >= 0 && (second < 0 || first < second)
	})
	summary["statuses"] = all
}
