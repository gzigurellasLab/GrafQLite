package db

import (
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
)

// The notifications are those of Neo4j 5.26 and 2026.11.
func TestSchemaCommandsWarnAboutTheirOptions(t *testing.T) {
	const (
		provider = "01N00 WARNING DEPRECATION The `indexProvider` option is deprecated and will be removed in a future version. " +
			"Neo4j does not use the given option but instead selects the most performant index provider available."
		dimensions = "00NA2 INFORMATION SCHEMA When creating a vector index, `vector.dimensions` should be specified. Omitting it is allowed, " +
			"but specifying dimensions ensures that only vectors of that size are indexed and makes dimension mismatches fail clearly at query time. " +
			"For example, set `OPTIONS { indexConfig: { `vector.dimensions`: 1536 } }` when creating the index."
		exists = "00NA0"
	)
	d := openTestDB(t)
	params := cypher.Params{"options": map[string]any{"indexProvider": "text-2.0"}, "provider": "text-2.0"}
	for _, test := range []struct {
		command string
		want    []string
	}{
		{"CREATE TEXT INDEX a FOR (n:A) ON (n.a) OPTIONS {indexProvider: 'text-2.0'}", []string{provider}},
		{"CREATE TEXT INDEX a IF NOT EXISTS FOR (n:A) ON (n.a) OPTIONS {indexProvider: 'text-2.0'}", []string{provider, exists}},
		{"CREATE TEXT INDEX b FOR (n:A) ON (n.b) OPTIONS $options", []string{provider}},
		{"CREATE TEXT INDEX c FOR (n:A) ON (n.c) OPTIONS {indexProvider: $provider}", []string{provider}},
		{"CREATE TEXT INDEX d FOR (n:A) ON (n.d) OPTIONS {indexProvider: null}", nil},
		{"CREATE TEXT INDEX e FOR (n:A) ON (n.e) OPTIONS {indexConfig: {}}", nil},
		{"CREATE CONSTRAINT f FOR (n:A) REQUIRE n.f IS UNIQUE OPTIONS {indexProvider: 'range-1.0'}", []string{provider}},
		{"CREATE VECTOR INDEX g FOR (n:A) ON (n.g)", nil},
		{"CYPHER 25 CREATE VECTOR INDEX h FOR (n:A) ON (n.h)", []string{dimensions}},
		{"CYPHER 25 CREATE VECTOR INDEX h IF NOT EXISTS FOR (n:A) ON (n.h)", []string{exists, dimensions}},
		{"CYPHER 25 CREATE VECTOR INDEX i FOR (n:A) ON (n.i) OPTIONS {indexConfig: {`vector.similarity_function`: 'cosine'}}", []string{dimensions}},
		{"CYPHER 25 CREATE VECTOR INDEX j FOR (n:A) ON (n.j) OPTIONS {indexConfig: {`vector.dimensions`: 4}}", nil},
		{"CYPHER 25 CREATE TEXT INDEX k FOR (n:A) ON (n.k)", nil},
	} {
		result, err := d.QueryParams(test.command, params)
		if err != nil {
			t.Errorf("%s: %v", test.command, err)
			continue
		}
		if len(result.Statuses) != len(test.want) {
			t.Errorf("%s: %d notifications, want %d: %v", test.command, len(result.Statuses), len(test.want), result.Statuses)
			continue
		}
		for i, want := range test.want {
			status := result.Statuses[i].(map[string]any)
			record := status["diagnostic_record"].(map[string]any)
			got := strings.Join([]string{
				status["gql_status"].(string), record["_severity"].(string), record["_classification"].(string), status["description"].(string),
			}, " ")
			if !strings.HasPrefix(got, want) {
				t.Errorf("%s:\ngot  %s\nwant %s", test.command, got, want)
			}
		}
	}
}
