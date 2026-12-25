package cypher

import (
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// TestNeo4jSemanticFidelity verifies behaviors that must match Neo4j exactly.
func TestNeo4jSemanticFidelity(t *testing.T) {
	g := fixture(t)
	// Division by zero errors (Neo4j raises an error, not null).
	if err := runErr(t, g, `RETURN 1/0`); err == nil {
		t.Fatal("1/0 must error")
	}
	// Incomparable type comparisons yield null, not an error.
	res2 := run(t, g, `RETURN 1 < "a" AS r`)
	if got := res2.Rows[0][0]; got != nil {
		t.Fatalf("1 < \"a\" = %v, want null", got)
	}
	// Equality across types is false, not an error.
	res := run(t, g, `RETURN 1 = "1"`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{false}) {
		t.Fatalf("1 = \"1\": %v", got)
	}
	// Numeric equality across int/float.
	res = run(t, g, `RETURN 1 = 1.0`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{true}) {
		t.Fatalf("1 = 1.0: %v", got)
	}
	// Null comparisons yield null.
	res = run(t, g, `RETURN null = 1`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{nil}) {
		t.Fatalf("null = 1: %v", got)
	}
	// Division result type: integer/integer integral stays integer.
	res = run(t, g, `RETURN 6/3`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{int64(2)}) {
		t.Fatalf("6/3: %v", got)
	}
	res = run(t, g, `RETURN 5/2`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{int64(2)}) {
		t.Fatalf("5/2: %v", got)
	}
}

func TestNeo4jToStringFidelity(t *testing.T) {
	g := fixture(t)
	cases := []struct {
		q    string
		want any
	}{
		{`RETURN toString(1.0)`, "1.0"},
		{`RETURN toString(42)`, "42"},
		{`RETURN toString(true)`, "true"},
		{`RETURN toString(null)`, nil},
		{`CYPHER 25 RETURN toString([1,"two"])`, "[1, two]"},
		{`CYPHER 25 RETURN toString({b:2, a:1})`, "{a: 1, b: 2}"},
		{`CYPHER 25 RETURN toStringOrNull([1,2])`, "[1, 2]"},
		{`CYPHER 25 RETURN toStringOrNull({a:1})`, "{a: 1}"},
		{`RETURN toStringOrNull(5)`, "5"},
	}
	for _, c := range cases {
		res := run(t, g, c.q)
		if got := col(res, 0); !reflect.DeepEqual(got, []any{c.want}) {
			t.Fatalf("%q: got %v want %v", c.q, got, c.want)
		}
	}
}

func TestToStringCompositeInputsAreCypher25Only(t *testing.T) {
	g := graph.New()
	if _, err := Exec(g, mustParse(t, `CREATE (n:Thing)-[r:LINK]->()`)); err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{
		`RETURN toString([1, 2])`,
		`RETURN toString({a: 1})`,
		`MATCH (n:Thing) RETURN toString(n)`,
		`MATCH ()-[r:LINK]->() RETURN toString(r)`,
		`MATCH p=(n:Thing)-[:LINK]->() RETURN toString(p)`,
	} {
		if _, err := Exec(g, mustParse(t, query)); err == nil {
			t.Errorf("Cypher 5 accepted composite toString input: %s", query)
		}
	}
	nullResult, err := Exec(g, mustParse(t, `RETURN toStringOrNull([1, 2])`))
	if err != nil || !reflect.DeepEqual(col(nullResult, 0), []any{nil}) {
		t.Fatalf("Cypher 5 toStringOrNull(list) = %#v, err=%v", nullResult, err)
	}
	modernResult, err := Exec(g, mustParse(t, `CYPHER 25 RETURN toString([1, "two"]), toString({a: 1})`))
	if err != nil || !reflect.DeepEqual(modernResult.Rows, [][]any{{"[1, two]", "{a: 1}"}}) {
		t.Fatalf("Cypher 25 composite conversion = %#v, err=%v", modernResult, err)
	}
}

func TestCypher25ToStringRequiresListAny(t *testing.T) {
	g := graph.New()
	for _, query := range []string{
		`CYPHER 25 RETURN toString([1, 2])`,
		`CYPHER 25 WITH [1, 2] AS values RETURN toString(values)`,
	} {
		_, err := Exec(g, mustParse(t, query))
		if err == nil || !strings.Contains(err.Error(), "Type mismatch") || !strings.Contains(err.Error(), "List<Integer>") {
			t.Errorf("%q error = %v, want List<Integer> type mismatch", query, err)
		}
	}
	_, err := ExecParams(g, mustParse(t, `CYPHER 25 RETURN toString($values)`), Params{
		"values": []any{int64(1), int64(2)},
	})
	if err == nil || !strings.Contains(err.Error(), "List<Integer>") {
		t.Fatalf("parameterized homogeneous-list toString error = %v, want List<Integer> mismatch", err)
	}
	accepted, err := Exec(g, mustParse(t, `CYPHER 25 RETURN toString([]), toString([null, 1]), toString([1, "two"])`))
	if err != nil || !reflect.DeepEqual(accepted.Rows, [][]any{{"[]", "[null, 1]", "[1, two]"}}) {
		t.Fatalf("LIST<ANY> toString results = %#v, err=%v", accepted, err)
	}
}

func TestNeo4jToStringGraphEntitiesAndPaths(t *testing.T) {
	g := fixture(t)
	if _, err := Exec(g, mustParse(t, `CREATE (:Zebra:Alpha)-[:KNOWS]->(:Person)`)); err != nil {
		t.Fatal(err)
	}
	forward := run(t, g, `CYPHER 25 MATCH p=(a:Zebra:Alpha)-[r:KNOWS]->(b:Person)
		RETURN toString(a), toString(r), toString(p), toStringOrNull(a), toStringOrNull(r), toStringOrNull(p)`)
	want := [][]any{{
		"(:Alpha:Zebra)", "[:KNOWS]", "(:Alpha:Zebra)-[:KNOWS]->(:Person)",
		"(:Alpha:Zebra)", "[:KNOWS]", "(:Alpha:Zebra)-[:KNOWS]->(:Person)",
	}}
	if !reflect.DeepEqual(forward.Rows, want) {
		t.Fatalf("toString graph entity/path values = %#v, want %#v", forward.Rows, want)
	}
	backward := run(t, g, `CYPHER 25 MATCH p=(b:Person)<-[:KNOWS]-(a:Zebra) RETURN toString(p)`)
	if got := col(backward, 0); !reflect.DeepEqual(got, []any{"(:Person)<-[:KNOWS]-(:Alpha:Zebra)"}) {
		t.Fatalf("toString backwards path = %#v", got)
	}
}

func TestNeo4jCASEStrictness(t *testing.T) {
	g := fixture(t)
	// Non-boolean WHEN in searched CASE errors.
	if err := runErr(t, g, `RETURN CASE WHEN 5 THEN 1 END`); err == nil {
		t.Fatal("CASE WHEN non-boolean must error")
	}
	// null WHEN is skipped.
	res := run(t, g, `RETURN CASE WHEN null THEN 1 WHEN true THEN 2 END`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{int64(2)}) {
		t.Fatalf("CASE null WHEN: %v", got)
	}
}

func TestNeo4jNullSemantics(t *testing.T) {
	g := fixture(t)
	// 3-valued logic.
	cases := []struct {
		q    string
		want any
	}{
		{`RETURN null AND false`, false},
		{`RETURN null AND true`, nil},
		{`RETURN null OR true`, true},
		{`RETURN null OR false`, nil},
		{`RETURN null XOR true`, nil},
		{`RETURN NOT null`, nil},
		{`RETURN null = null`, nil},
		{`RETURN 1 IN [1, null]`, true},
		{`RETURN 2 IN [1, null]`, nil},
	}
	for _, c := range cases {
		res := run(t, g, c.q)
		if got := col(res, 0); !reflect.DeepEqual(got, []any{c.want}) {
			t.Fatalf("%q: got %v want %v", c.q, got, c.want)
		}
	}
}

func TestNeo4jProcedures(t *testing.T) {
	g := fixture(t)
	res := run(t, g, `CALL db.labels() YIELD label RETURN label ORDER BY label`)
	got := map[any]bool{}
	for _, v := range col(res, 0) {
		got[v] = true
	}
	if !got["Person"] || !got["Engineer"] {
		t.Fatalf("db.labels: %v", got)
	}
	filtered := run(t, g, `CALL db.labels() YIELD label AS name WHERE name = 'Person' RETURN name`)
	if rows := col(filtered, 0); !reflect.DeepEqual(rows, []any{"Person"}) {
		t.Fatalf("procedure YIELD WHERE with alias = %#v, want [Person]", rows)
	}
	filtered = run(t, g, `CALL db.labels() YIELD label WHERE label = null RETURN label`)
	if filtered.RowCount() != 0 {
		t.Fatalf("procedure YIELD WHERE retained a row for an unknown predicate: %#v", filtered.Rows)
	}
	res = run(t, g, `CALL db.relationshipTypes() YIELD relationshipType RETURN relationshipType`)
	if res.RowCount() != 2 {
		t.Fatalf("db.relationshipTypes: %d", res.RowCount())
	}
	res = run(t, g, `CALL db.propertyKeys() YIELD propertyKey RETURN propertyKey`)
	keys := map[any]bool{}
	for _, v := range col(res, 0) {
		keys[v] = true
	}
	if !keys["name"] || !keys["age"] || !keys["since"] {
		t.Fatalf("db.propertyKeys: %v", keys)
	}
	// Unknown procedure errors.
	if err := runErr(t, g, `CALL db.nope()`); err == nil {
		t.Fatal("unknown procedure must error")
	}
}

func TestNeo4jSubqueries(t *testing.T) {
	g := fixture(t)
	// EXISTS {} subquery with outer variable correlation.
	res := run(t, g, `MATCH (n:Person) WHERE exists { MATCH (n)-[:KNOWS]->() } RETURN n.name ORDER BY n.name`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{"Alice", "Dave"}) {
		t.Fatalf("EXISTS subquery: %v", got)
	}
	// COUNT {} subquery.
	res = run(t, g, `MATCH (n:Person) RETURN n.name, count { MATCH (n)-[:KNOWS]->() } AS knows ORDER BY n.name`)
	got := map[string]int64{}
	for _, r := range res.Rows {
		got[r[0].(string)] = r[1].(int64)
	}
	if got["Alice"] != 2 || got["Bob"] != 0 || got["Carol"] != 0 {
		t.Fatalf("COUNT subquery: %v", got)
	}
}

func TestNeo4jFunctions(t *testing.T) {
	g := fixture(t)
	cases := []struct {
		q     string
		check func(t *testing.T, v any)
	}{
		{`RETURN tointegerornull("abc")`, func(t *testing.T, v any) {
			if v != nil {
				t.Fatalf("toIntegerOrNull bad string: %v", v)
			}
		}},
		{`CYPHER 25 RETURN char_length("héllo")`, func(t *testing.T, v any) {
			if v != int64(5) {
				t.Fatalf("char_length: %v", v)
			}
		}},
		{`RETURN reduce(acc = 0, x IN [1,2,3] | acc + x)`, func(t *testing.T, v any) {
			if v != int64(6) {
				t.Fatalf("reduce: %v", v)
			}
		}},
		{`RETURN reduce(s = "", x IN ["a","b"] | s + x)`, func(t *testing.T, v any) {
			if v != "ab" {
				t.Fatalf("reduce str: %v", v)
			}
		}},
		{`RETURN toString(date("2020-01-15"))`, func(t *testing.T, v any) {
			if v != "2020-01-15" {
				t.Fatalf("date: %v", v)
			}
		}},
		{`RETURN toString(point({x:1.5, y:2.5}))`, func(t *testing.T, v any) {
			if v != "point({x: 1.5, y: 2.5})" {
				t.Fatalf("point: %v", v)
			}
		}},
		{`RETURN timestamp() > 0`, func(t *testing.T, v any) {
			if v != true {
				t.Fatalf("timestamp: %v", v)
			}
		}},
		{`RETURN randomUUID()`, func(t *testing.T, v any) {
			s, _ := v.(string)
			re := regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)
			if !re.MatchString(s) {
				t.Fatalf("randomUUID: %v", v)
			}
		}},
	}
	for _, c := range cases {
		res := run(t, g, c.q)
		c.check(t, res.Rows[0][0])
	}
}

func TestNeo4jAdminNoop(t *testing.T) {
	g := fixture(t)
	before := g.NodeCount()
	// Admin statements parse and are inert.
	if _, err := Parse(`CREATE INDEX FOR (n:Person) ON (n.name)`); err != nil {
		t.Fatalf("CREATE INDEX parse: %v", err)
	}
	if _, err := Parse(`DROP INDEX myidx IF EXISTS`); err != nil {
		t.Fatalf("DROP INDEX parse: %v", err)
	}
	if _, err := Parse(`SHOW INDEXES`); err != nil {
		t.Fatalf("SHOW INDEXES parse: %v", err)
	}
	if g.NodeCount() != before {
		t.Fatal("admin no-op must not mutate graph")
	}
}

func newCycleGraph() *graph.Graph {
	g := graph.New()
	g.AddNode([]string{"N"}, map[string]any{"start": true})
	g.AddNode([]string{"N"}, map[string]any{})
	g.AddRel("R", 0, 1, nil)
	g.AddRel("R", 1, 0, nil)
	return g
}

func TestNeo4jVarLengthRelationshipBased(t *testing.T) {
	// A->B->A cycle: paths never reuse a relationship, but may revisit nodes.
	g := newCycleGraph()
	res := run(t, g, `MATCH (a:N {start:true}) -[:R*1..4]-> (b) RETURN count(*)`)
	if res.RowCount() != 1 {
		t.Fatalf("cycle: %v", col(res, 0))
	}
	if got := col(res, 0); !reflect.DeepEqual(got, []any{int64(2)}) {
		t.Fatalf("cycle paths: %v", got)
	}
}
