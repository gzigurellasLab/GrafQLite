package boltserver

import (
	"reflect"
	"testing"
)

func TestSummaryStatusesDependOnTheBoltVersion(t *testing.T) {
	warning := map[string]any{
		"gql_status": "01N00", "neo4j_code": "Neo.ClientNotification.Statement.FeatureDeprecationWarning", "title": "t", "description": "d", "status_description": "s",
		"diagnostic_record": map[string]any{"_classification": "DEPRECATION", "_severity": "WARNING"},
	}
	schema := map[string]any{
		"gql_status": "00NA0", "neo4j_code": "c", "title": "t", "description": "d", "status_description": "s",
		"diagnostic_record": map[string]any{"_classification": "SCHEMA", "_severity": "INFORMATION"},
	}
	for _, test := range []struct {
		name          string
		statuses      []any
		columns, rows int
		explained     bool
		want          []string
	}{
		{"rows", nil, 1, 1, false, []string{"00000"}},
		{"no rows", nil, 1, 0, false, []string{"02000"}},
		{"no columns", nil, 0, 0, false, []string{"00001"}},
		{"explain", nil, 1, 0, true, []string{"00001"}},
		{"warning before success", []any{warning}, 1, 1, false, []string{"01N00", "00000"}},
		{"no data before warning", []any{warning}, 1, 0, false, []string{"02000", "01N00"}},
		{"schema note before success", []any{schema}, 0, 0, false, []string{"00NA0", "00001"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			summary := map[string]any{}
			addStatuses(summary, boltVersion{5, 7}, test.statuses, test.columns, test.rows, test.explained)
			var got []string
			for _, status := range summary["statuses"].([]any) {
				got = append(got, status.(map[string]any)["gql_status"].(string))
			}
			if !reflect.DeepEqual(got, test.want) || summary["notifications"] != nil {
				t.Fatalf("Bolt 5.7 statuses = %v, summary = %v, want %v", got, summary, test.want)
			}
			older := map[string]any{}
			addStatuses(older, boltVersion{5, 0}, test.statuses, test.columns, test.rows, test.explained)
			if older["statuses"] != nil || (older["notifications"] != nil) != (len(test.statuses) != 0) {
				t.Fatalf("Bolt 5.0 summary = %v", older)
			}
		})
	}
}
