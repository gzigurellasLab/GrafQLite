package cypher

import (
	"fmt"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// Annotations are metadata before a clause, which do not change the query.
func TestAnnotations(t *testing.T) {
	g := graph.New()
	run(t, g, `@Author("me") CREATE (:User {name: 'Ann', status: 'active'})`)
	for _, annotation := range []string{
		`@Deprecated()`,
		`@Description("Fetch all active users.")`,
		`@Author(name: "John Doe", email: "john.doe@example.com", year: 2023)`,
		"@Config(\n  targetEnv: \"production\",\n  retryLimit: -3,\n  supportedRegions: [\"us-east\", \"eu-west\"],\n  settings: {autoCommit: true, threshold: 0.95, limits: [1, 2]}\n)",
		`@A() @B(false) /* between */ @A(x: [], y: {})`,
		"@`my tool`(match: 1)",
		`@ Return ( 'x' )`,
	} {
		for _, query := range []string{
			"%s MATCH (u:User) RETURN u.name AS name",
			"MATCH (u:User) %s RETURN u.name AS name",
			"CYPHER 5 %s MATCH (u:User) WHERE u.status = 'active' %[1]s WITH u %[1]s RETURN u.name AS name",
			"CYPHER 25 CALL () { %s MATCH (u) RETURN u UNION %[1]s MATCH (u) RETURN u } %[1]s RETURN u.name AS name",
			"CYPHER 25 MATCH (u) %s FILTER u.name = 'Ann' %[1]s LET name = u.name %[1]s RETURN name",
		} {
			query = fmt.Sprintf(query, annotation)
			if got := run(t, g, query); fmt.Sprint(got.Columns, got.Rows) != "[name] [[Ann]]" {
				t.Errorf("%s: got %v %v", query, got.Columns, got.Rows)
			}
		}
	}
}

func TestWrongAnnotations(t *testing.T) {
	for query, want := range map[string]string{
		`@Config(timeout: 100, timeout: 200) MATCH (n) RETURN n`:        "The annotation parameter `timeout` occurs more than once (line 1, column 23 (offset: 22))",
		`@Meta(details: {nested: {level: 2}}) MATCH (n) RETURN n`:       "Invalid input '{': expected a string, number, boolean or list (line 1, column 25 (offset: 24))",
		`@Meta({a: 1, a: 2}) RETURN 1`:                                  "The annotation parameter `a` occurs more than once (line 1, column 14 (offset: 13))",
		`MATCH (u) @Log(u.name) RETURN u`:                               "Invalid input 'u': expected a string, number, boolean, list or map (line 1, column 16 (offset: 15))",
		`@Log(null) RETURN 1`:                                           "Invalid input 'null': expected a string, number, boolean, list or map (line 1, column 6 (offset: 5))",
		`@Log($p) RETURN 1`:                                             "Invalid input '$': expected a string, number, boolean, list or map (line 1, column 6 (offset: 5))",
		`@Log([[1]]) RETURN 1`:                                          "Invalid input '[': expected a string, number or boolean (line 1, column 7 (offset: 6))",
		`@Log(1, 2) RETURN 1`:                                           "Invalid input ',': expected ')' (line 1, column 7 (offset: 6))",
		`@Log(a: 1, 2) RETURN 1`:                                        "Invalid input '2': expected an identifier (line 1, column 12 (offset: 11))",
		`@Log(a: 1 RETURN 1`:                                            "Invalid input 'RETURN': expected ',' or ')' (line 1, column 11 (offset: 10))",
		`@Log(1 + 2) RETURN 1`:                                          "Invalid input '+': expected ')' (line 1, column 8 (offset: 7))",
		`MATCH (@Node(label: "TEST", properties: {}) n:Label) RETURN n`: "Invalid input '@': expected a graph pattern, a parameter, a variable name, ')', ':', 'IS', 'WHERE' or '{' (line 1, column 8 (offset: 7))",
		`MATCH (n) @A() WHERE true RETURN n`:                            "Invalid input '@': expected",
		`MATCH (n) RETURN n @A()`:                                       "Invalid input '@': expected",
		`@Log RETURN 1`:                                                 "Invalid input '@': expected",
	} {
		_, err := Parse(query)
		if err == nil {
			t.Errorf("%s: no error", query)
			continue
		}
		place, _ := ErrorPlace(err, query)
		if got := strings.TrimPrefix(err.Error(), "cypher: ") + place; !strings.HasPrefix(got, want) {
			t.Errorf("%s\n got %s\nwant %s", query, got, want)
		}
	}
}
