package db

import (
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
)

func TestErrorsOfGraphReferences(t *testing.T) {
	manager := openManager(t, t.TempDir())
	for _, test := range []struct{ query, message, cause string }{
		{"USE a.b.c RETURN 1", "Graph not found: a.b.c", "42N00"},
		{"CALL { USE a.b.c RETURN 1 AS x } RETURN x", "Graph not found: a.b.c", "42N00"},
		{"USE graph.byElementId('4:abc:0') RETURN 1", "No database is corresponding to `graph.byElementId(4:abc:0)`. Verify that the elementId is correct.", "42NA7"},
		{"USE graph.byName() RETURN 1", "Insufficient parameters for function 'graph.byName'", "42I13"},
		{"USE graph.byName(1) RETURN 1", "The name of a graph must be a string, but was 1", "22N01"},
		{"USE toUpper('neo4j') RETURN 1", "Not the name of a graph: toupper(neo4j)", "42N72"},
		{"USE $none RETURN 1", "Expected parameter(s): none", "42N81"},
		{"RETURN graph.byName('x')", "`graph.byName` is only allowed at the first position of a USE clause.", "42N75"},
		{"MATCH (n) WHERE graph.byElementId('x') = 1 RETURN n", "`graph.byElementId` is only allowed at the first position of a USE clause.", "42N75"},
	} {
		_, err := manager.QueryParams("neo4j", test.query, nil)
		if err == nil {
			t.Errorf("%s: no error", test.query)
			continue
		}
		status := gqlstatus.Of(err)
		if strings.TrimPrefix(err.Error(), "cypher: ") != test.message || status == nil || status.Cause == nil || status.Cause.Code != test.cause {
			t.Errorf("%s: %v %+v", test.query, err, status)
		}
	}
}
