package cypher

import (
	"fmt"
	"reflect"
	"regexp"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// The results were observed on Neo4j 5.26.31.
func TestPatternPropertiesReadVariablesOfTheSameMatch(t *testing.T) {
	g := graph.New()
	run(t, g, `CREATE (a:Q {name: 'a', v: 1})-[:K {v: 1}]->(b:Q {name: 'a', v: 2})-[:K {v: 2}]->(c:Q {name: 'c', v: 2}), (d:Q {name: 'c', v: 1})`)
	for query, want := range map[string]string{
		`MATCH (x:Q)-[:K]->(y {name: x.name}) RETURN x.v, y.v`:                                                `[[1 2]]`,
		`MATCH (y {name: x.name})<-[:K]-(x:Q) RETURN x.v, y.v`:                                                `[[1 2]]`,
		`MATCH (x:Q)<-[:K]-(y {name: x.name}) RETURN x.v, y.v`:                                                `[[2 1]]`,
		`MATCH (y:Q {name: x.name}), (x:Q {v: 1}) RETURN y.name, y.v ORDER BY y.name, y.v`:                    `[[a 1] [a 2] [c 1] [c 2]]`,
		`MATCH (y:Q WHERE y.name = x.name), (x:Q) RETURN count(*)`:                                            `[[8]]`,
		`MATCH (x:Q)-->(y WHERE y.v = z.v), (z) RETURN count(*)`:                                              `[[4]]`,
		`MATCH (x:Q)-[r:K {v: x.v}]->(y) RETURN x.v, y.v ORDER BY x.v`:                                        `[[1 2] [2 2]]`,
		`MATCH (x:Q)-[r:K]->(y {v: r.v}) RETURN x.v, y.v`:                                                     `[[2 2]]`,
		`MATCH (x:Q)-[r:K]->(y {v: r.v})-[:K]->(z {v: y.v}) RETURN x.v`:                                       `[]`,
		`MATCH (x:Q {v: x.v}) RETURN count(*)`:                                                                `[[4]]`,
		`MATCH (x:Q {v: y.v}), (y:Q {v: x.v}) RETURN count(*)`:                                                `[[8]]`,
		`MATCH p = (x:Q)-[r:K]->(y {v: length(p) + 1}) RETURN count(*)`:                                       `[[2]]`,
		`MATCH (x:Q)-[r:K* {v: x.v}]->(y) RETURN size(r)`:                                                     `[[1] [1]]`,
		`MATCH (x:Q)-[:K* {v: x.v}]->(y) RETURN y.v`:                                                          `[[2] [2]]`,
		`MATCH (x:Q)-[:K {v: x.v}]->+(y) RETURN y.v`:                                                          `[[2] [2]]`,
		`MATCH (x:Q)-[r:K WHERE r.v = z.v]->+(z) RETURN count(*)`:                                             `[[1]]`,
		`MATCH (x:Q)-[r:K WHERE r.v = z.v]->+(y)-->(z) RETURN count(*)`:                                       `[[0]]`,
		`MATCH (z:Q)<-[r:K WHERE r.v = x.v]-+(x) RETURN count(*)`:                                             `[[2]]`,
		`MATCH (x:Q)-[:K {v: z.v}]->+(z) RETURN count(*)`:                                                     `[[1]]`,
		`MATCH (x:Q)-[:K* {v: z.v}]->(z) RETURN count(*)`:                                                     `[[1]]`,
		`MATCH p = shortestPath((x:Q)-[:K* {v: x.v}]->(y:Q)) RETURN count(*)`:                                 `[[2]]`,
		`MATCH (x:Q)-[:K]->(y WHERE any(v IN [z.v] WHERE v = 2))-[:K]->(z) RETURN count(*)`:                   `[[1]]`,
		`MATCH (x:Q)-[:K]->(y WHERE reduce(v = 0, i IN [1] | v + z.v) = 1)-[:K]->(z) RETURN count(*)`:         `[[0]]`,
		`MATCH (x:Q WHERE x.v = z.v)-[:K*1..2]->(z) RETURN count(*)`:                                          `[[1]]`,
		`MATCH (x:Q)-[r:K*1..2]->(y {v: size(r)}) RETURN count(*)`:                                            `[[1]]`,
		`MATCH (x:Q) OPTIONAL MATCH (x)-[:K]->(y)-[:K]->(z {v: y.v}) RETURN x.name, z.v ORDER BY x.name, x.v`: `[[a 2] [a <nil>] [c <nil>] [c <nil>]]`,
		`MATCH ((x:Q)-[:K]->(y {name: x.name})){1} RETURN size(x)`:                                            `[[1]]`,
		`MATCH ((a)-[:K]->(b {v: y.v})){1,2} (y) RETURN count(*)`:                                             `[[3]]`,
		`MATCH ((a)-[:K]->(b {v: a.v + 1})){1,2} (y) RETURN count(*)`:                                         `[[1]]`,
		`MATCH (x:Q) WHERE EXISTS { (x)-[:K]->(y)-[:K]->(z {v: y.v}) } RETURN count(*)`:                       `[[1]]`,
		`MATCH (x:Q)-[:K]->(y)-[:K]->() RETURN [(a:Q)-[:K]->(b {name: a.name}) | b.v]`:                        `[[[2]]]`,
		`MATCH p = shortestPath((x:Q)-[:K*]->(y:Q {v: x.v + 1})) RETURN count(*)`:                             `[[2]]`,
		`MATCH ANY SHORTEST (x:Q)-[:K]->+(y {v: x.v + 1}) RETURN count(*)`:                                    `[[2]]`,
		`MATCH (x:Q) MATCH (x)-[:K]->(y {name: x.name}) RETURN y.v`:                                           `[[2]]`,
	} {
		if got := fmt.Sprint(run(t, g, query).Rows); got != want {
			t.Errorf("%s = %s, want %s", query, got, want)
		}
	}
}

func TestPatternReferencesAddNoColumns(t *testing.T) {
	g := graph.New()
	run(t, g, `CREATE (:Q {name: 'a', v: 1})-[:K {v: 1}]->(:Q {name: 'a', v: 2})`)
	for query, want := range map[string][]string{
		`MATCH (x:Q)-[:K]->({name: x.name}) RETURN *`:                           {"x"},
		`MATCH (x:Q)-[{v: x.v}]->() RETURN *`:                                   {"x"},
		`MATCH ({name: x.name})-[:K]->(x:Q) WITH * RETURN *`:                    {"x"},
		`MATCH (x:Q)-[:K]->({name: x.name, v: x.v}) RETURN *`:                   {"x"},
		`MATCH (x:Q) CALL (*) { MATCH (y)-->({v: y.v + 1}) RETURN * } RETURN *`: {"x", "y"},
	} {
		if got := run(t, g, query).Columns; !reflect.DeepEqual(got, want) {
			t.Errorf("%s has the columns %v, want %v", query, got, want)
		}
	}
	if err := runErr(t, g, `MATCH ()-[:K]->({name: x.name}) RETURN 1`); err == nil {
		t.Error("a property reads a variable that no pattern declares")
	}
}

// An inline predicate gives the same rows as the same condition in WHERE,
// whichever element of the path it reads.
func TestInlinePredicatesMatchTheWhereClause(t *testing.T) {
	g := graph.New()
	run(t, g, `CREATE (a:Q:A {v: 1})-[:K {v: 1}]->(b:Q {v: 2})-[:K {v: 2}]->(c:Q {v: 2}), (d:Q {v: 1})-[:K {v: 1}]->(a), (c)-[:K {v: 2}]->(e:Q:E {v: 1})`)
	for _, shape := range []string{
		"(x%s)-[r%s]->(y%s)",
		"(x:Q%s)-[r:K%s]->(y:Q%s)",
		"(x:Q%s)<-[r:K%s]-(y%s)",
		"(x%s)-[r:K%s]-(y:E%s)",
		"(x:A%s)-[r:K%s]->(y%s)-[s:K%s]->(z%s)",
		"(x%s)-[r:K%s]->(y%s)-[s:K%s]->(z:E%s)",
		"(x%s)-[r:K%s]->(y:E%s)-[s:K%s]-(z%s)",
		"(x%s)-[r:K%s]->(y%s)-[s:K%s]->(z:Q%s)-[q:K%s]->(w%s)",
		"(x:Q%s)-[:K*1..2]->(y%s)-[s:K%s]->(z%s)",
		"(x%s)-[r:K%s]->(y%s)-[:K*1..2]->(z:E%s)",
		"(x%s)-[:K]->{1,2}(y%s)-[s:K%s]->(z%s)",
	} {
		names := regexp.MustCompile(`([a-z])[:A-Z]*%s`).FindAllStringSubmatch(shape, -1)
		for i, element := range names {
			for _, other := range names {
				condition := fmt.Sprintf("%s.v = %s.v", element[1], other[1])
				inline, plain := make([]any, len(names)), make([]any, len(names))
				for j := range names {
					inline[j], plain[j] = "", ""
				}
				for form, text := range map[string]string{" WHERE " + condition: "predicate", fmt.Sprintf(" {v: %s.v}", other[1]): "property"} {
					inline[i] = form
					query := "MATCH " + fmt.Sprintf(shape, inline...) + " RETURN count(*)"
					got := run(t, g, query).Rows
					want := run(t, g, "MATCH "+fmt.Sprintf(shape, plain...)+" WHERE "+condition+" RETURN count(*)").Rows
					if !reflect.DeepEqual(got, want) {
						t.Errorf("%s: %s gives %v, want %v", text, query, got, want)
					}
				}
			}
		}
	}
}
