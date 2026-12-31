package cypher

import (
	"fmt"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// The errors were observed on Neo4j 2026.11.
func TestWhatSubqueriesInExpressionsCannotContain(t *testing.T) {
	const (
		collect = "A Collect Expression must end with a single return column."
		updates = " Expression cannot contain any updates"
		finish  = " Expression cannot contain a query ending with FINISH."
	)
	for _, tc := range []struct {
		query, message, code string
		offset               int
	}{
		{"RETURN EXISTS { MATCH (n) SET n.a = 1 }", "An Exists" + updates, "42N57", 7},
		{"RETURN 1 + COUNT { MERGE (n) RETURN n }", "A Count" + updates, "42N57", 11},
		{"RETURN COLLECT { CREATE (n) RETURN n }", "A Collect" + updates, "42N57", 7},
		{"RETURN EXISTS { CALL { CREATE (n) } }", "An Exists" + updates, "42N57", 7},
		{"RETURN EXISTS { RETURN 1 AS a UNION CREATE (n) RETURN 1 AS a }", "An Exists" + updates, "42N57", 7},
		{"RETURN EXISTS { MATCH (n) FINISH }", "An Exists" + finish, "42I57", 7},
		{"RETURN COUNT { MATCH (n) FINISH }", "A Count" + finish, "42I57", 7},
		{"RETURN EXISTS { FINISH UNION FINISH }", "An Exists" + finish, "42I57", 7},
		{"RETURN COLLECT { MATCH (n) FINISH }", collect, "42N22", 7},
		{"MATCH (n) WHERE COLLECT { MATCH (m) } = [] RETURN n", collect, "42N22", 16},
		{"RETURN COLLECT { MATCH (n) RETURN n, 1 AS b }", collect, "42N22", 7},
		{"RETURN COLLECT { MATCH (n) RETURN * }", collect, "42N22", 7},
		{"RETURN COLLECT { MATCH (n) RETURN *, 1 AS b }", collect, "42N22", 7},
		{"RETURN COLLECT { RETURN 1 AS a UNION RETURN 2 AS b }", collect, "42N22", 7},
		{"RETURN COLLECT { MATCH (n) UNION MATCH (n) }", collect, "42N22", 7},
		{"RETURN COLLECT { RETURN 1 AS a, 2 AS b UNION RETURN 2 AS a, 1 AS b }", collect, "42N22", 7},
		{"RETURN COLLECT { RETURN 1 AS a UNION RETURN 2 AS a UNION ALL RETURN 3 AS a }", "Invalid combination of UNION and UNION ALL", "42I40", 51},
	} {
		_, err := Exec(graph.New(), mustParse(t, tc.query))
		if err == nil || err.Error() != "cypher: "+tc.message {
			t.Errorf("%s: %v, want %s", tc.query, err, tc.message)
			continue
		}
		if status := gqlstatus.Of(err); status == nil || status.Cause == nil || status.Cause.Code != tc.code {
			t.Errorf("%s: status %+v, want %s", tc.query, status, tc.code)
		}
		if place, _ := ErrorPlace(err, tc.query); !strings.Contains(place, fmt.Sprintf("(offset: %d)", tc.offset)) {
			t.Errorf("%s: place %q, want %d", tc.query, place, tc.offset)
		}
	}
}
