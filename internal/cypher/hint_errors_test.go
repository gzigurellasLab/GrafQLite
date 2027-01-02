package cypher

import (
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// The errors are those of Neo4j 2026.11 with the same setting.
func TestHintsForMissingIndexesAsErrors(t *testing.T) {
	g := graph.New()
	run(t, g, "CREATE (:A {id: 1})")
	g.SetIndexCatalog(graph.NewIndexCatalog())
	g.IndexCatalog().SetPropertyIndexes([]graph.PropertyIndex{{Name: "known", EntityType: "NODE", Type: "RANGE", Label: "A", Property: "known"}})
	for hint, index := range map[string]string{
		"MATCH (a:A) USING INDEX a:A(id) WHERE a.id = 1 RETURN a":                      "INDEX FOR (`a`:`A`) ON (`a`.`id`)",
		"EXPLAIN MATCH (a:A) USING INDEX a:A(id) WHERE a.id = 1 RETURN a":              "INDEX FOR (`a`:`A`) ON (`a`.`id`)",
		"MATCH (a:A) USING INDEX SEEK a:A(id) WHERE a.id = 1 RETURN a":                 "INDEX FOR (`a`:`A`) ON (`a`.`id`)",
		"MATCH (a:A) USING TEXT INDEX a:A(known) WHERE a.known = 'x' RETURN a":         "TEXT INDEX FOR (`a`:`A`) ON (`a`.`known`)",
		"MATCH (a:A) USING INDEX a:A(id, z) WHERE a.id = 1 AND a.z = 3 RETURN a":       "INDEX FOR (`a`:`A`) ON (`a`.`id`, `a`.`z`)",
		"MATCH ()-[r:R]->() USING INDEX r:R(id) WHERE r.id = 1 RETURN 1":               "INDEX FOR ()-[`r`:`R`]-() ON (`r`.`id`)",
		"CALL () { MATCH (a:A) USING INDEX a:A(id) WHERE a.id = 1 RETURN a } RETURN a": "INDEX FOR (`a`:`A`) ON (`a`.`id`)",
		"MATCH (a:A) USING INDEX a:A(known) WHERE a.known = 1 RETURN a":                "",
		"MATCH (a:A) USING SCAN a:A WHERE a.id = 1 RETURN a":                           "",
	} {
		if _, err := Exec(g, mustParse(t, hint)); err != nil {
			t.Fatalf("with the default: %v", err)
		}
		if err := startWith(t, "dbms.cypher.hints_error=true"); err != nil {
			t.Fatal(err)
		}
		_, err := Exec(g, mustParse(t, hint))
		settingNamed("dbms.cypher.hints_error").startup = ""
		if index == "" {
			if err != nil {
				t.Errorf("%s: %v", hint, err)
			}
			continue
		}
		if err == nil || err.Error() != "No such index: "+index {
			t.Errorf("%s\n got %v\nwant No such index: %s", hint, err, index)
			continue
		}
		if status := gqlstatus.Of(err); status.Code != "42001" || status.Cause == nil || status.Cause.Code != "22N69" {
			t.Errorf("%s: status %+v", hint, status)
		}
	}
}
