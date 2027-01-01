package cypher

import "testing"

// The hidden texts are those of SHOW TRANSACTIONS in Neo4j 2026.11 with
// db.logs.query.obfuscate_literals=true.
func TestHideLiterals(t *testing.T) {
	for query, want := range map[string]string{
		"RETURN [1, 2, 'a'] AS l, {k: 'v', m: -7} AS m, null AS n, [1,2,3][0..2] AS s, \"double\" AS d":                                              "RETURN [******, ******, ******] AS l, {k: ******, m: ******} AS m, ****** AS n, [******,******,******][******..******] AS s, ****** AS d",
		"MERGE (n:Zq {id: 1, `a b`: 2}) ON CREATE SET n.x = 'y', n += {z: 3} WITH n RETURN n.x":                                                      "MERGE (n:Zq {id: ******, `a b`: ******}) ON CREATE SET n.x = ******, n += {z: ******} WITH n RETURN n.x",
		"RETURN 0x1F, 1e3, 'it\\'s', INF, NaN, true, false, -1.5, 0o17 AS o":                                                                         "RETURN ******, ******, ******, ******, ******, ******, ******, ******, ****** AS o",
		"UNWIND [7] AS zz WITH zz SKIP 1 + 0 LIMIT 5 + 1 RETURN zz SKIP 1 LIMIT toInteger('3')":                                                      "UNWIND [******] AS zz WITH zz SKIP 1 + 0 LIMIT 5 + 1 RETURN zz SKIP 1 LIMIT toInteger('3')",
		"MATCH p=(a)-[:R*1..3]->(b) WHERE a.name STARTS WITH 'x' RETURN p":                                                                           "MATCH p=(a)-[:R*1..3]->(b) WHERE a.name STARTS WITH ****** RETURN p",
		"RETURN EXISTS { MATCH (n {a: 1}) } AS e, [x IN [1] WHERE x = 1 | x * 2] AS c, CASE 1 WHEN 1 THEN 'a' ELSE 'b' END AS d // comment 'secret'": "RETURN EXISTS { MATCH (n {a: ******}) } AS e, [x IN [******] WHERE x = ****** | x * ******] AS c, CASE ****** WHEN ****** THEN ****** ELSE ****** END AS d // comment 'secret'",
		"RETURN reduce(s = 0, x IN [1] | s + x), date('2020-01-01')":                                                                                 "RETURN reduce(s = ******, x IN [******] | s + x), date(******)",
		"MATCH (x)-[:R]->{1,3}(y) WHERE x:A|B RETURN x":                                                                                              "MATCH (x)-[:R]->{1,3}(y) WHERE x:A|B RETURN x",
		"WITH 1 AS one RETURN one IS :: INTEGER NOT NULL, $a, one IS NULL OR NOT false":                                                              "WITH ****** AS one RETURN one IS :: INTEGER NOT NULL, $a, one IS NULL OR NOT ******",
		"CALL { RETURN 5 AS f } IN TRANSACTIONS OF 10 ROWS RETURN f":                                                                                 "CALL { RETURN ****** AS f } IN TRANSACTIONS OF ****** ROWS RETURN f",
		"CYPHER 25 WITH 1 AS z RETURN s'a{z}b{1 + z}' AS i, vector([1, 2], 2, INTEGER) AS v":                                                         "CYPHER 25 WITH ****** AS z RETURN s'{******}{z}{******}{****** + z}' AS i, vector([******, ******], ******, INTEGER) AS v",
		"CYPHER 25 MATCH SHORTEST 2 (a {k: 1})-[:R]->+(b) RETURN 3":                                                                                  "CYPHER 25 MATCH SHORTEST 2 (a {k: ******})-[:R]->+(b) RETURN ******",
		"MATCH (n:$('A')) RETURN n['x'], n{.a, b: 2}":                                                                                                "MATCH (n:$(******)) RETURN n[******], n{.a, b: ******}",
		"EXPLAIN MATCH (n:A) USING INDEX n:A(k) WHERE n.k = 1 RETURN n":                                                                              "EXPLAIN MATCH (n:A) USING INDEX n:A(k) WHERE n.k = ****** RETURN n",
		"CREATE INDEX a FOR (n:A) ON (n.k)":                                                                                                          "CREATE INDEX a FOR (n:A) ON (n.k)",
		"CREATE USER ann SET PASSWORD 'secret'":                                                                                                      "CREATE USER ann SET PASSWORD ******",
		"MATCH (a), (b) WHERE (a)-[:R*1..3]->(b) OR (a {k: 1})-[:R]-() RETURN [(a)-[:R*2]-(c) | c.v + 1] AS l":                                       "MATCH (a), (b) WHERE (a)-[:R*1..3]->(b) OR (a {k: ******})-[:R]-() RETURN [(a)-[:R*2]-(c) | c.v + ******] AS l",
		"CYPHER 25 MATCH (a) WHERE EXISTS { (a)-[:R]->{1,3}(b) } RETURN a LIMIT 3":                                                                   "CYPHER 25 MATCH (a) WHERE EXISTS { (a)-[:R]->{1,3}(b) } RETURN a LIMIT 3",
		"UNWIND [1] AS x RETURN x ORDER BY x + 1 SKIP 1 LIMIT 2 UNION RETURN 2 AS x":                                                                 "UNWIND [******] AS x RETURN x ORDER BY x + ****** SKIP 1 LIMIT 2 UNION RETURN ****** AS x",
		"RETURN coll.max([1, 2])":  "RETURN coll.max([******, ******])",
		"LET x = 1 RETURN x":       "LET x = ****** RETURN x",
		"RETURN 'secret":           "",
		"MATCH (n RETURN 'secret'": "",
	} {
		for name, language := range map[string]string{"": "", "after a prefix in lower case": "cypher 25 "} {
			if language != "" && (want == "" || query[0] == 'C' && query[1] == 'Y' || query[0] == 'E') {
				continue
			}
			if got := HideLiterals(language + query); got != language+want && (want != "" || got != "") {
				t.Errorf("%s %s\n got %s\nwant %s", query, name, got, language+want)
			}
		}
	}
}
