package cypher

import "testing"

func TestPlannerHintsAreAcceptedAndValidated(t *testing.T) {
	g := fixture(t)
	for _, query := range []string{
		`MATCH (n:Person) USING INDEX n:Person(name) WHERE n.name = "Alice" RETURN n.name`,
		`MATCH (n:Person) USING SCAN n:Person RETURN n.name`,
		`MATCH (a:Person)-[:KNOWS]->(b:Person) USING JOIN ON b RETURN count(*)`,
	} {
		if _, err := Exec(g, mustParse(t, query)); err != nil {
			t.Fatalf("planner hint %q: %v", query, err)
		}
	}
	for _, query := range []string{`MATCH (n) USING`, `MATCH (n) USING INDEX`} {
		if _, err := Parse(query); err == nil {
			t.Fatalf("expected malformed planner hint to fail: %q", query)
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
