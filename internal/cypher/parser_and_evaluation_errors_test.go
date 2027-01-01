package cypher

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func TestPlannerHintsAreAcceptedAndValidated(t *testing.T) {
	g := fixture(t)
	catalog := graph.NewIndexCatalog()
	catalog.SetPropertyIndexes([]graph.PropertyIndex{
		{Name: "person_name", Label: "Person", Property: "name", Type: "RANGE"},
		{Name: "person_name_age", Label: "Person", Properties: []string{"name", "age"}, Type: "RANGE"},
		{Name: "knows_since", RelationshipType: "KNOWS", Property: "since", Type: "RANGE", EntityType: "RELATIONSHIP"},
	})
	g.SetIndexCatalog(catalog)
	for _, query := range []string{
		`MATCH (n:Person) USING INDEX n:Person(name) WHERE n.name = "Alice" RETURN n.name`,
		`MATCH (n:Person) USING INDEX n:Person(name, age) WHERE n.name = "Alice" AND n.age = 30 RETURN n.name`,
		// Neo4j accepts SEEK hints in both languages; 5.20 already does.
		`MATCH (n:Person) USING INDEX SEEK n:Person(name) WHERE n.name = "Alice" RETURN n.name`,
		`CYPHER 5 MATCH (n:Person) USING RANGE INDEX SEEK n:Person(name) WHERE n.name = "Alice" RETURN n.name`,
		`CYPHER 25 MATCH (n:Person) USING INDEX SEEK n:Person(name) WHERE n.name = "Alice" RETURN n.name`,
		`CYPHER 25 MATCH (n:Person) USING RANGE INDEX SEEK n:Person(name) WHERE n.name = "Alice" RETURN n.name`,
		`MATCH (n:Person) USING SCAN n:Person RETURN n.name`,
		`MATCH (:Person)-[r:KNOWS]->() USING SCAN r:KNOWS RETURN r`,
		`MATCH (a:Person)-[:KNOWS]->(b:Person) USING JOIN ON b RETURN count(*)`,
	} {
		result, err := Exec(g, mustParse(t, query))
		if err != nil {
			t.Fatalf("planner hint %q: %v", query, err)
		}
		if strings.Contains(query, "SEEK") && !reflect.DeepEqual(col(result, 0), []any{"Alice"}) {
			t.Fatalf("planner hint %q returned %#v, want [Alice]", query, col(result, 0))
		}
	}
	for _, query := range []string{
		`CYPHER 25 MATCH (n:Person) USING TEXT INDEX SEEK n:Person(name) WHERE n.name = "Alice" RETURN n.name`,
		`CYPHER 25 MATCH (n:Person) USING POINT INDEX SEEK n:Person(name) WHERE n.name = "Alice" RETURN n.name`,
	} {
		if _, err := Parse(query); err != nil {
			t.Errorf("typed planner hint syntax %q: %v", query, err)
		}
	}
	profiled, err := Exec(g, mustParse(t, `PROFILE CYPHER 25 MATCH (n:Person) USING RANGE INDEX SEEK n:Person(name) WHERE n.name = "Alice" RETURN n.name`))
	if err != nil {
		t.Fatalf("profile explicit index seek: %v", err)
	}
	if seek := findPlanOperatorByType(profiled.Profile, "NodeIndexSeek"); seek == nil {
		t.Fatalf("range index hint did not produce a measured NodeIndexSeek: %#v", profiled.Profile)
	} else if args, ok := seek["args"].(map[string]any); !ok || !strings.Contains(fmt.Sprint(args["Details"]), "person_name") {
		t.Fatalf("range index hint selected an unexpected index: %#v", seek)
	}
	relationshipHint, err := Exec(g, mustParse(t, `PROFILE MATCH (a:Person)-[r:KNOWS]->(b:Person) USING INDEX r:KNOWS(since) WHERE r.since = 2020 RETURN r.since`))
	if err != nil {
		t.Fatalf("profile relationship index hint: %v", err)
	}
	if seek := findPlanOperatorByType(relationshipHint.Profile, "DirectedRelationshipIndexSeek"); seek == nil {
		t.Fatalf("relationship index hint did not produce a measured seek: %#v", relationshipHint.Profile)
	}
	scanProfile, err := Exec(g, mustParse(t, `PROFILE CYPHER 25 MATCH (n:Person) USING SCAN n:Person WHERE n.name = "Alice" RETURN n.name`))
	if err != nil {
		t.Fatalf("profile explicit label scan: %v", err)
	}
	if got := col(scanProfile, 0); !reflect.DeepEqual(got, []any{"Alice"}) {
		t.Fatalf("explicit scan results = %#v, want same row as index seek", got)
	}
	if findPlanOperatorByType(scanProfile.Profile, "NodeIndexSeek") != nil || findPlanOperatorByType(scanProfile.Profile, "NodeByLabelScan") == nil {
		t.Fatalf("USING SCAN did not force a measured label scan: %#v", scanProfile.Profile)
	}
	parsed := mustParse(t, `CYPHER 25 MATCH (n:Person) USING RANGE INDEX SEEK n:Person(name) WHERE n.name = "Alice" RETURN n.name`)
	match, ok := parsed.Clauses[0].(MatchClause)
	if !ok || len(match.PlannerHints) != 1 || match.Where == nil || len(parsed.Clauses) != 2 {
		t.Fatalf("planner hint was not attached to MATCH: %#v", parsed.Clauses)
	}
	if _, ok := parsed.Clauses[1].(ReturnClause); !ok {
		t.Fatalf("WHERE after planner hint was not folded into MATCH: %#v", parsed.Clauses)
	}
	hint := match.PlannerHints[0]
	if hint.Kind != "INDEX" || hint.IndexType != "RANGE" || !hint.Seek || hint.Variable != "n" || hint.Token != "Person" || !reflect.DeepEqual(hint.Properties, []string{"name"}) {
		t.Fatalf("parsed index hint = %+v", hint)
	}
	joinQuery := mustParse(t, `MATCH (a:Person)-[:KNOWS]->(b:Person) USING JOIN ON a, b RETURN a.name`)
	joinMatch, ok := joinQuery.Clauses[0].(MatchClause)
	if !ok || len(joinMatch.PlannerHints) != 1 || !reflect.DeepEqual(joinMatch.PlannerHints[0].JoinVars, []string{"a", "b"}) {
		t.Fatalf("parsed join hint = %#v", joinQuery.Clauses)
	}
	for _, query := range []string{
		`MATCH (n) USING`,
		`MATCH (n) USING INDEX`,
		`MATCH (n) USING VECTOR INDEX SEEK n:Person(name) RETURN n`,
		`MATCH (n) USING INDEX SEEK RETURN n`,
		`MATCH (n) USING RANGE TEXT INDEX SEEK n:Person(name) RETURN n`,
		`MATCH (n) USING RANGE SEEK n:Person(name) RETURN n`,
		`MATCH (n) USING RANGE SCAN n:Person RETURN n`,
		`MATCH (n) USING JOIN b RETURN n`,
		`MATCH (n) USING JOIN ON`,
		`MATCH (n) USING INDEX n Person(name) RETURN n`,
		`MATCH (n) USING INDEX n:Person RETURN n`,
		`MATCH (n) USING INDEX n:Person() RETURN n`,
		`MATCH (n) USING INDEX n:Person(name RETURN n`,
	} {
		if _, err := Parse(query); err == nil {
			t.Fatalf("expected malformed planner hint to fail: %q", query)
		}
	}
	for _, query := range []string{
		`MATCH (n:Person) USING INDEX n:Person(name) RETURN n.name`,
		`MATCH (n:Person) USING INDEX n:Missing(name) WHERE n.name = "Alice" RETURN n.name`,
		`MATCH (n:Person) USING INDEX n:Person(age) WHERE n.name = "Alice" RETURN n.name`,
		`MATCH (n:Person) USING SCAN missing:Person RETURN n.name`,
	} {
		if _, err := Exec(g, mustParse(t, query)); err == nil {
			t.Errorf("unusable planner hint unexpectedly succeeded: %s", query)
		}
	}
}

func TestMoreParserErrors(t *testing.T) {
	cases := []string{
		`MATCH (n) DELETE`,
		`MATCH (n) DELETE,`,
		`MATCH (n) REMOVE`,
		`MATCH (n) SET n.x`,
		`MATCH (n) SET n.x = `,
		`FOREACH (x IN [1] |`,
		`FOREACH (x IN [1] | MATCH)`,
		`MATCH (n),`,
		`MATCH (n) -[`,
		`MATCH (n) -[r`,
		`MATCH ()-[r:*1.5]->()`,
		`MATCH ()-[r:*..]->()`,
		`MATCH (n {x: })`,
		`MATCH (n) RETURN {a: }`,
		`MATCH (n) RETURN [`,
		`MATCH (n) RETURN [`,
		`MATCH (n) RETURN [1,`,
		`MATCH (n) RETURN n.`,
		`MATCH (n) RETURN n[`,
		`MATCH (n) RETURN n[1`,
		`MATCH (n) RETURN n[1..`,
		`MATCH (n) RETURN n[..2`,
		`MATCH (n) RETURN n:`,
		`MATCH (n) RETURN n:1`,
		`MERGE`,
		`RETURN all(x IN [1] WHERE)`,
		`RETURN CASE 1 WHEN 1 THEN 2 ELSE`,
		`RETURN CASE WHEN`,
		`RETURN exists()`,
		`MATCH (n) RETURN n UNION MATCH (n) RETURN n UNION`,
		`MATCH (n) RETURN count(`,
	}
	for _, src := range cases {
		if _, err := Parse(src); err == nil {
			t.Fatalf("expected parse error for %q", src)
		}
	}
}

func TestMoreFunctionErrors(t *testing.T) {
	g := fixture(t)
	cases := []string{
		`RETURN substring(1, 2, 3)`,
		`RETURN substring("a", "x")`,
		`RETURN split("a", 1)`,
		`RETURN left(1, 2)`,
		`RETURN left("a", "b")`,
		`RETURN abs("x")`,
		`RETURN sqrt("x")`,
		`RETURN range(1, "x")`,
		`RETURN isEmpty({a:1}, {b:2})`,
		`RETURN keys(n, n)`,
		`RETURN properties(n, n)`,
		`RETURN nodes(5)`,
		`RETURN relationships(5)`,
		`RETURN length(5)`,
		`RETURN size(5)`,
		`RETURN head(5)`,
		`RETURN last(5)`,
		`RETURN reverse(5)`,
		`RETURN round(1, "x")`,
	}
	for _, src := range cases {
		if err := runErr(t, g, src); err == nil {
			t.Fatalf("expected error for %q", src)
		}
	}
}

func TestMoreEvalErrors(t *testing.T) {
	g := fixture(t)
	cases := []string{
		`MATCH (n) WHERE n RETURN n`,

		`RETURN 5 - [1]`,
		`RETURN 5 * "x"`,
		`RETURN n.age / 0`,
	}
	for _, src := range cases {
		if err := runErr(t, g, src); err == nil {
			t.Fatalf("expected error for %q", src)
		}
	}
}
