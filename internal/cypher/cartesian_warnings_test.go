package cypher

import (
	"slices"
	"strings"
	"testing"
)

const cartesianAdvice = "If a part of a query contains multiple disconnected patterns, this will build a cartesian product between all those parts. " +
	"This may produce a large amount of data and slow down query processing. While occasionally intended, it may often be possible to reformulate " +
	"the query that avoids the use of this cross product, perhaps by adding a relationship between the different parts or by using OPTIONAL MATCH "

// cartesianProductsIn returns the pattern and the identifiers of each warning.
func cartesianProductsIn(t *testing.T, query, version string) []string {
	t.Helper()
	var found []string
	for _, warning := range CartesianProductWarnings(mustParse(t, query), version) {
		status := warning.(map[string]any)
		text := status["status_description"].(string)
		text = strings.TrimPrefix(text, "info: cartesian product. The disconnected pattern '")
		text = strings.TrimSuffix(text, "' builds a cartesian product. A cartesian product may produce a large amount of data and slow down query processing.")
		identifiers := strings.TrimPrefix(status["description"].(string), cartesianAdvice)
		found = append(found, text+" "+identifiers)
	}
	return found
}

func TestCartesianProducts(t *testing.T) {
	for query, want := range map[string][]string{
		"MATCH (n), (m) RETURN 1":                                         {"(n), (m) (identifier is: (m))"},
		"MATCH (n:A), (m:B)-[:R]->(o) RETURN 1":                           {"(n:A), (m:B)-[:R]->(o) (identifiers are: (m, o))"},
		"MATCH (n), (m), (o) RETURN 1":                                    {"(n), (m), (o) (identifier is: (m))", "(n), (m), (o) (identifier is: (o))"},
		"MATCH (a), (b), (a)-->(c) RETURN 1":                              {"(a), (b), (a)-->(c) (identifier is: (b))"},
		"MATCH (a)-->(b), (c)-->(d), (e), (b)-->(c) RETURN 1":             {"(a)-->(b), (c)-->(d), (e), (b)-->(c) (identifier is: (e))"},
		"MATCH (), () RETURN 1":                                           {"(), () (identifiers are: ())"},
		"MATCH (a)-[r]->(), (:B)-->(c) RETURN 1":                          {"(a)-[r]->(), (:B)-->(c) (identifier is: (c))"},
		"MATCH (n) WITH n MATCH (a), (n) RETURN 1":                        {"(a), (n) (identifier is: (n))"},
		"MATCH (n) WHERE EXISTS { MATCH (a), (b) } RETURN n":              {"(a), (b) (identifier is: (b))"},
		"MATCH (n) WHERE (n)-->({x: COUNT { (a), (b) }}) RETURN 1":        {"(a), (b) (identifier is: (b))"},
		"RETURN COUNT { (a), (b) }":                                       {"(a), (b) (identifier is: (b))"},
		"MATCH (a), (b) CREATE (:C)":                                      {"(a), (b) (identifier is: (b))"},
		"MATCH (a), (b) RETURN 1 AS r UNION MATCH (c), (d) RETURN 1 AS r": {"(a), (b) (identifier is: (b))", "(c), (d) (identifier is: (d))"},
		"MATCH (n), (m), (n)-->(m) RETURN 1":                              nil,
		"MATCH (n) MATCH (m) RETURN 1":                                    nil,
		"MATCH (a), (a) RETURN 1":                                         nil,
		"MATCH (a)-->(b), (b)-->(c) RETURN 1":                             nil,
		"MATCH (n), (m), p=shortestPath((n)-[*]->(m)) RETURN p":           nil,
		"CREATE (a), (b)":                                                 nil,
		"MERGE (a) MERGE (b)":                                             nil,
	} {
		if got := cartesianProductsIn(t, query, "5"); !slices.Equal(got, want) {
			t.Errorf("%s\n got %q\nwant %q", query, got, want)
		}
	}
}

func TestCartesianProductsInCypher25(t *testing.T) {
	for query, want := range map[string][]string{
		"MATCH (n), (m), (o) RETURN 1":              {"(n), (m), (o) (identifier is: (m))"},
		"MATCH (z), (a)-[r]->(b) RETURN 1":          {"(z), (a)-[r]->(b) (identifiers are: (a, r, b))"},
		"MATCH (a)-[r]->(b), (c)-[r]->(d) RETURN 1": nil,
	} {
		if got := cartesianProductsIn(t, query, "25"); !slices.Equal(got, want) {
			t.Errorf("%s\n got %q\nwant %q", query, got, want)
		}
	}
}

func TestPatternsAreWrittenAsInNeo4j(t *testing.T) {
	for written, want := range map[string]string{
		"  (a:NtA   {x: 2,y:3})": "(a:NtA {x: 2, y: 3})",
		`(a {t: 'it\'s', s: "q", l: [1,2.5,true,null], d: date('2020-01-01')})`: "(a {t: 'it's', s: 'q', l: [1, 2.5, true, NULL], d: date('2020-01-01')})",
		"(a {x: $p, y: $m.x, w: -1, v: 1+2 *3})":                                "(a {x: $p, y: $m.x, w: -1, v: 1 + 2 * 3})",
		"(a where a.x>1 and (a.y < 2 or not a.z is null))":                      "(a WHERE a.x > 1 AND (a.y < 2 OR NOT a.z IS NULL))",
		"(a WHERE a.y starts with 'a' XOR a.x >= 2)":                            "(a WHERE a.y STARTS WITH 'a' XOR a.x >= 2)",
		"(a)-[r:R|S {w: 1}]->(b)<-[:R*2..3]-(c)-[*2]-(d)-[*..4]-(e)-[*1..]-(f)": "(a)-[r:R|S {w: 1}]->(b)<-[:R*2..3]-(c)-[*2..2]-(d)-[*..4]-(e)-[*1..]-(f)",
		"(a)-[r:R WHERE r.w = 1]->(b)":                                          "(a)-[r:R WHERE r.w = 1]->(b)",
		"p = (c) --> (d)":                                                       "p = (c)-->(d)",
		"p=shortestPath((a)-[*..3]->(b))":                                       "p = shortestPath((a)-[*..3]->(b))",
		"((a)-[r:R]->(b) WHERE a.x < b.x){1,3}":                                 "((a)-[r:R]->(b) WHERE a.x < b.x){1, 3}",
		"(y) ((a)-[r:R]->(b))+ (x)":                                             "(y) ((a)-[r:R]->(b))+ (x)",
		"(a)-[:R]->{2}(b)":                                                      "(a) (()-[:R]->()){2} (b)",
		"(a)-->{,3}(b)":                                                         "(a) (()-->()){, 3} (b)",
		"(a)-->{2,}(b)":                                                         "(a) (()-->()){2, } (b)",
		"(a)-->+(b)<--*(c)":                                                     "(a) (()-->())+ (b) (()<--())* (c)",
		"(a:$(['A','B']))":                                                      "(a:$all(['A', 'B']))",
		"(a:$any(['A']))":                                                       "(a:$any(['A']))",
		"(a:!A&(B|%))":                                                          "(a:!A&(B|%))",
		"(a:A:B)":                                                               "(a:A:B)",
		"(a IS A)":                                                              "(a IS A)",
		"(`a b`:`N t` {`x y`: 1, `z`: 2})":                                      "(`a b`:`N t` {`x y`: 1, z: 2})",
		"(case:case)":                                                           "(case:case)",
		"({x: 1})":                                                              "({x: 1})",
		"(a {x: size([i IN [1,2] WHERE i > 1 | i+1]), z: {k: 1}})":    "(a {x: size([i IN [1, 2] WHERE i > 1 | i + 1]), z: {k: 1}})",
		"(a {x: [1,2][0], y: [1,2,3][0..2], w: 2^3, u: 5%2, v: 5/2})": "(a {x: [1, 2][0], y: [1, 2, 3][0..2], w: 2 ^ 3, u: 5 % 2, v: 5 / 2})",
		"(a WHERE EXISTS { (a)-->() })":                               "(a WHERE EXISTS { MATCH (a)-->() })",
		"(a WHERE a:A)":                                               "(a WHERE a:A)",
		"(a)<-[r]->(b)<-->(c)":                                        "(a)-[r]-(b)--(c)",
		"(a WHERE a.x = 1.0 AND a.w = 0x1F)":                          "(a WHERE a.x = 1.0 AND a.w = 0x1F)",
		"(a WHERE any(q IN [1] WHERE q = 1))":                         "(a WHERE any(q IN [1] WHERE q = 1))",
		"(a WHERE (a)-->())":                                          "(a WHERE (a)-->())",
	} {
		got := cartesianProductsIn(t, "MATCH (z), "+written+" RETURN 1", "5")
		if len(got) != 1 || !strings.HasPrefix(got[0], "(z), "+want+" (identifier") {
			t.Errorf("%s\n got %q\nwant %q", written, got, want)
		}
	}
}
