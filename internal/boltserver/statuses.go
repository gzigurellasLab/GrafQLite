package boltserver

import (
	"sort"
	"strings"
)

const featureDeprecationCode = "Neo.ClientNotification.Statement.FeatureDeprecationWarning"

// addStatuses adds a query's notifications to its summary. Bolt 5.5 replaced
// "notifications" with "statuses", which also has one entry for the outcome.
func addStatuses(summary map[string]any, version boltVersion, statuses []any, columns, rows int, explained bool) {
	if version.before(boltVersion{5, 5}) {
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
