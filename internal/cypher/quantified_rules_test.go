package cypher

import "testing"

// The results were observed on Neo4j 5.26.31 and 2026.11.
func TestVariablesOfAQuantifiedPattern(t *testing.T) {
	for query, valid := range map[string]bool{
		`MATCH (a) MATCH ((a)-->(b))+ RETURN 1`:                               false,
		`MATCH (a) OPTIONAL MATCH ((a)-->(b))+ RETURN 1`:                      false,
		`MATCH ()-[r]->() MATCH ((x)-[r]->(y))+ RETURN 1`:                     false,
		`MATCH (a)-[r]->+(b) MATCH (a)-[r]->+(c) RETURN 1`:                    false,
		`MATCH ()-[r*1..2]->() MATCH (a)-[r]->+(c) RETURN 1`:                  false,
		`MATCH ()-[r]->+() MATCH ()-[r*]->() RETURN 1`:                        true,
		`MATCH ((a)-->(b))+ MATCH ((a)-->(c))+ RETURN 1`:                      false,
		`MATCH (a)((a)-->(b))+ RETURN 1`:                                      false,
		`MATCH ((a)-->(b))+(a) RETURN 1`:                                      false,
		`MATCH (a), ((a)-->(b))+ RETURN 1`:                                    false,
		`MATCH ((a)-->(b))+, (a) RETURN 1`:                                    false,
		`MATCH ((a)-->(b))+((a)-->(c))+ RETURN 1`:                             false,
		`MATCH ((a)-->(b))+, ((a)-->(c))+ RETURN 1`:                           false,
		`MATCH ((a)-[r]->(b))+, ((c)-[r]->(d))+ RETURN 1`:                     false,
		`MATCH (a) WHERE EXISTS { ((a)-->(b))+ } RETURN 1`:                    false,
		`MATCH ((a)-->(b) WHERE EXISTS { ((a)-->(z))+ })+ RETURN 1`:           false,
		`MATCH (a) CALL (a) { MATCH ((a)-->(b))+ RETURN 1 AS x } RETURN 1`:    false,
		`MATCH (a) CALL { WITH a MATCH ((a)-->(b))+ RETURN 1 AS x } RETURN x`: false,
		`MATCH (a) CALL { MATCH ((a)-->(b))+ RETURN 1 AS x } RETURN x`:        true,
		`MATCH (a) MATCH (a)((x)-->(y))+ RETURN 1`:                            true,
		`MATCH (z) MATCH ((a)-->(b) WHERE a.k = z.k)+ RETURN 1`:               true,
		`MATCH (z) MATCH ((a {k: z.k})-->(b))+ RETURN 1`:                      true,
		`MATCH (a) WHERE EXISTS { (a)((x)-->(b))+ } RETURN 1`:                 true,
		`MATCH ((a)-->(b) WHERE EXISTS { (a)-->(z) })+ RETURN 1`:              true,
	} {
		assertAcceptance(t, query, valid)
	}
}

func TestLimitsOfAQuantifiedPattern(t *testing.T) {
	for query, valid := range map[string]bool{
		`MATCH ((a)-->(b)){0} RETURN 1`:                       false,
		`MATCH (z)((a)-->(b)){0,0} RETURN 1`:                  false,
		`MATCH (a)-[r]->{0}(b) RETURN 1`:                      false,
		`MATCH (a)-[r*0..0]->(b) RETURN 1`:                    true,
		`MATCH ((a)-->(b))* RETURN 1`:                         false,
		`MATCH ((a)-->(b)){,2} RETURN 1`:                      false,
		`MATCH p = ((a)-->(b)){0,2} RETURN 1`:                 false,
		`MATCH ANY SHORTEST ((a)-->(b))* RETURN 1`:            false,
		`MATCH ((a)-->(b))*((c)-->(d))* RETURN 1`:             false,
		`RETURN COUNT { ((a)-->(b))* } AS n`:                  false,
		`MATCH ((a)-->(b))*((c)-->(d))+ RETURN 1`:             true,
		`MATCH ((a)-->(b))*(z) RETURN 1`:                      true,
		`MATCH (z)((a)-->(b))* RETURN 1`:                      true,
		`MATCH (a)-[r]->*(b) RETURN 1`:                        true,
		`MATCH shortestPath((a)-[r]->+(b)) RETURN 1`:          false,
		`MATCH allShortestPaths((a)-[r]->+(b)) RETURN 1`:      false,
		`MATCH p = shortestPath((a)((x)-->(y))+(b)) RETURN 1`: false,
		`MATCH SHORTEST 1 (a)-[r]->+(b) RETURN 1`:             true,
		`MATCH (a) WHERE (a)-[]->+() RETURN 1`:                false,
		`MATCH (a) WHERE NOT (a)-[]->+() RETURN 1`:            false,
		`MATCH (a) RETURN [(a)-[r]->+(c) | 1] AS n`:           false,
		`MATCH (a) RETURN [(a)((x)-->(b))+(c) | 1] AS n`:      false,
		`MATCH (a) RETURN [(a)-[*]->(c) | 1] AS n`:            true,
		`MATCH (a) WHERE (a)-[*]->() RETURN 1`:                true,
	} {
		assertAcceptance(t, query, valid)
	}
}

func TestRepeatedNodeInAQuantifiedPattern(t *testing.T) {
	g := fixture(t)
	run(t, g, `CREATE (x:Q {v: 1})-[:T]->(y:Q {v: 2})-[:T]->(x), (y)-[:T]->(:Q {v: 3})-[:L]->(z:Q {v: 4})-[:L]->(z)`)
	for query, want := range map[string]int64{
		`MATCH ((a:Q)-[:T]->(a))+ RETURN count(*)`:                                0,
		`MATCH ((a:Q)-[:L]->(a))+ RETURN count(*)`:                                1,
		`MATCH ((a:Q)-[:T]->(b)-[:T]->(a))+ RETURN count(*)`:                      2,
		`MATCH ((a:Q {v: 1})-[:T]->(b)-[:T]->(a))+ RETURN size(a) * 10 + size(b)`: 11,
	} {
		if got := col(run(t, g, query), 0)[0]; got != want {
			t.Errorf("%s = %v, want %d", query, got, want)
		}
	}
}

func TestPlanOfAQuantifiedPatternWithABoundStart(t *testing.T) {
	g := fixture(t)
	for _, clause := range []string{`MATCH`, `OPTIONAL MATCH`} {
		query := `EXPLAIN MATCH (seed:Person {age: 20}) ` + clause + ` (seed)((a)-[:KNOWS]->(b)){1,2} RETURN seed, b`
		result, err := Exec(g, mustParse(t, query))
		if err != nil {
			t.Fatal(err)
		}
		if scans := findPlanOperatorsByType(result.Plan, "AllNodesScan"); len(scans) != 0 {
			t.Errorf("%s scans all nodes, but the start is known: %v", clause, result.Plan)
		}
	}
}
