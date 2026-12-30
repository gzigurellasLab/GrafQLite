package cypher

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func TestReferenceToWhatTheSameClauseCreates(t *testing.T) {
	const (
		create = " . Creating an entity (%) and referencing that entity in a property definition in the same CREATE is deprecated."
		merge  = " . Merging an entity (%) and referencing that entity in a property definition in the same MERGE is deprecated."
	)
	at := func(offset, name, text string) []string {
		return []string{"01N00 " + offset + strings.ReplaceAll(text, "%", name)}
	}
	for query, want := range map[string][]string{
		"CREATE (a {x: 1}), (b {x: a.x + a.y}), (c {x: a.x, y: b.x})": at("26", "a", create),
		"CREATE (b {x: a.x}), (a {x: 1})":                             at("14", "a", create),
		"CREATE (a)-[r:R]->(b), (c {k: 1, x: r.x})":                   at("36", "r", create),
		"CREATE p = (a), (b {x: length(p)})":                          at("30", "p", create),
		"CREATE (a {x: 1}), (b {x: [q IN [1] | a.x][0]})":             at("38", "a", create),
		"CREATE (a {x: 1}), (b {x: a:A})":                             at("26", "a", create),
		"MATCH (a) CREATE (a)-[:R]->(b), (c {x: a.x, y: b.x})":        at("47", "b", create),
		"FOREACH (i IN [1] | CREATE (a {x: 1}), (b {x: a.x}))":        at("46", "a", create),
		"MERGE (a {x: 1})-[:R {y: a.x}]->(b {x: a.x})":                at("25", "a", merge),
		"CREATE (a {x: 1}), (b {x: [a IN [1] | a][0]})":               nil,
		"CREATE (a {x: 'q'}), (b:$(a.x))":                             nil,
		"CREATE (a {x: 1}) CREATE (b {x: a.x})":                       nil,
		"MATCH (a) CREATE (a)-[:R {x: a.x}]->(b)":                     nil,
		"MERGE (a {x: 1})-[r:R]->(b) ON CREATE SET b.x = a.x":         nil,
	} {
		if got := deprecationsIn(t, query, "5"); !slices.Equal(got, want) {
			t.Errorf("%s\n got %q\nwant %q", query, got, want)
		}
		if _, err := Exec(graph.New(), mustParse(t, query)); err != nil {
			t.Errorf("%s: %v", query, err)
		}
	}
}

func TestForbiddenReferenceToWhatTheSameClauseCreates(t *testing.T) {
	const allowed = " that is created in the same CREATE clause which is not allowed. Please only reference variables created in earlier clauses."
	same := func(name, clause string) string {
		return "Creating an entity (" + name + ") and referencing that entity in a property definition in the same " + clause +
			" is not allowed. Only reference variables created in earlier clauses."
	}
	for query, want := range map[string]string{
		"CREATE (a {x: 1})-[:R]->(b {x: a.x})":                "The Node variable 'a' is referencing a Node" + allowed,
		"CREATE (a {x: a.x})":                                 "The Node variable 'a' is referencing a Node" + allowed,
		"CREATE (a {x: 'q'})-[:R]->(b:$(a.x))":                "The Node variable 'a' is referencing a Node" + allowed,
		"CREATE (a)-[r:R]->(b {x: r.x})":                      "The Relationship variable 'r' is referencing a Relationship" + allowed,
		"CREATE p = (a {x: length(p)})":                       "The Path variable 'p' is referencing a Path" + allowed,
		"CREATE (a {x: 1})-[:R]->(b {x: COUNT { (a)--() }})":  "The Node variable 'a' is referencing a Node" + allowed,
		"INSERT (a {x: 1}), (b {x: a.x})":                     same("a", "INSERT"),
		"CYPHER 25 CREATE (a {x: 1}), (b {x: a.x})":           same("a", "CREATE"),
		"CYPHER 25 CREATE (a {x: a.x})":                       same("a", "CREATE"),
		"CYPHER 25 CREATE (a {x: 'q'}), (b:$(a.x))":           same("a", "CREATE"),
		"CYPHER 25 CREATE (a), (b {x: COUNT { (a)--() }})":    same("a", "CREATE"),
		"CYPHER 25 MERGE (a {x: 1})-[r:R]->(b {x: r.x})":      same("r", "MERGE"),
		"CYPHER 25 MATCH (a) CREATE (a)-[:R]->(b), (c {x:b})": same("b", "CREATE"),
		"CREATE (b {x: length(p)}), p = (a)":                  `variable "p" not defined`,
	} {
		_, err := Exec(graph.New(), mustParse(t, query))
		if !errors.As(err, new(*SyntaxError)) || err.Error() != "cypher: "+want {
			t.Errorf("%s\n got %v\nwant %s", query, err, want)
		}
	}
}

func TestValuesOfReferencesWithinCreateAndMerge(t *testing.T) {
	for query, want := range map[string]string{
		"CREATE (b:N {n: 'b', x: a.x}), (a:N {n: 'a', x: 1})":                                      "a:1 b:-",
		"CREATE (a:N {n: 'a', x: 1}), (b:N {n: 'b', x: a.x})":                                      "a:1 b:1",
		"CREATE (a:N {n: 'a'})-[r:R {x: 1}]->(b), (c:N {n: 'c', x: r.x})":                          "a:- c:1",
		"MERGE (a:N {n: 'a', x: 1})-[:R]->(b:N {n: 'b', x: a.x})":                                  "a:1 b:1",
		"MERGE (a:N {n: 'a', x: coalesce(a.x, 1)})":                                                "a:1",
		"MERGE (a:N {n: 'a', x: 1})-[r:R {x: 1}]->(b:N {n: 'b', x: coalesce(r.x, 4)})":             "a:1 b:4",
		"CREATE (:N {n: 'a', x: 1})-[:R]->(:N {n: 'b', x: 1}) MERGE (a {x: 1})-[:R]->(b {x: a.x})": "a:1 b:1",
		"CREATE (:N {n: 'a', x: 1})-[:R]->(:N {n: 'b', x: 1}) MERGE (a {x: b.x})-[:R]->(b {x: 1})": "a:1 b:1",
		"CREATE (:N {n: 'a', x: 1})-[:R]->(:N {n: 'b', x: 2}) " +
			"MERGE (a:N {n: 'a', x: 1})-[:R]->(b:N {n: 'b', x: a.x})": "a:1 a:1 b:1 b:2",
		"CREATE (:N {n: 'a', x: 1}) MERGE (a:N {x: a.x})": "a:1",
	} {
		g := graph.New()
		if _, err := Exec(g, mustParse(t, query)); err != nil {
			t.Errorf("%s: %v", query, err)
			continue
		}
		result := run(t, g, "MATCH (n:N) RETURN n.n + ':' + coalesce(toString(n.x), '-') AS v ORDER BY v")
		var got []string
		for _, row := range result.Rows {
			got = append(got, row[0].(string))
		}
		if strings.Join(got, " ") != want {
			t.Errorf("%s: got %q, want %s", query, got, want)
		}
	}
	_, err := Exec(graph.New(), mustParse(t, "MERGE (a {x: b.x})-[:R]->(b {x: 1})"))
	if err == nil || !strings.Contains(err.Error(), "null property value") {
		t.Errorf("got %v, want an error about a null property", err)
	}
}
