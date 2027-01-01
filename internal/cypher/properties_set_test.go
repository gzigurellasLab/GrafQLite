package cypher

import (
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// Neo4j 2026.11 counts these properties, and 5.26 does too.
func TestCountOfPropertiesSet(t *testing.T) {
	for query, want := range map[string]int64{
		"MATCH (n:Q) SET n.z = null":                                       0,
		"MATCH (n:Q) SET n.k = null":                                       1,
		"MATCH (n:Q) SET n.k = 1":                                          1,
		"MATCH (n:Q) SET n += {z: null}":                                   1,
		"MATCH (n:Q) SET n += {z: null, k: null}":                          2,
		"MATCH (n:Q) SET n += {k: 1}":                                      1,
		"MATCH (n:Q) SET n += {}":                                          0,
		"MATCH (n:Q) SET n = {z: null}":                                    3,
		"MATCH (n:Q) SET n = {k: 1}":                                       2,
		"MATCH (n:Q) SET n = {id: 1, k: 1}":                                2,
		"MATCH (n:Q) SET n = {}":                                           2,
		"MATCH (n:Q) SET n = {id: 5}":                                      2,
		"MATCH (n:Q) SET n = {id: null, k: 3, z: null}":                    3,
		"MATCH (n:Q) SET n = properties(n)":                                2,
		"MATCH (n:Q) REMOVE n.z":                                           0,
		"MATCH (n:Q) REMOVE n.k":                                           1,
		"MATCH (n:Q) REMOVE n.k, n.k":                                      1,
		"MATCH (n:Q) SET n['z'] = null":                                    0,
		"MATCH (n:Q) SET n['k'] = null":                                    1,
		"MATCH ()-[n:T]->() SET n.z = null":                                0,
		"MATCH ()-[n:T]->() SET n.w = null":                                1,
		"MATCH ()-[n:T]->() SET n += {z: null}":                            1,
		"MATCH ()-[n:T]->() SET n = {z: null}":                             2,
		"MATCH ()-[n:T]->() SET n = {}":                                    1,
		"MATCH ()-[n:T]->() SET n = {w: 1}":                                1,
		"MATCH ()-[n:T]->() REMOVE n.z":                                    0,
		"MATCH ()-[n:T]->() REMOVE n.w":                                    1,
		"CREATE (n {a: null})":                                             0,
		"CREATE (n {a: null, b: 1})":                                       1,
		"CREATE ({a: 1})-[:T {a: null}]->()":                               1,
		"MERGE (n:New {a: 1}) ON CREATE SET n.b = null":                    1,
		"MERGE (n:New {a: 1}) ON CREATE SET n += {b: null, c: 1}":          3,
		"MERGE (n:Q {id: 1}) ON MATCH SET n.z = null":                      0,
		"CREATE (n) SET n = {a: null, b: 1}":                               2,
		"CREATE (n) SET n = {a: null, b: 1} SET n.b = 1":                   3,
		"MATCH (n:Q) SET n.a = null, n.b = null, n.k = 7":                  3,
		"MATCH (n:Q) SET n:Q":                                              0,
		"MATCH (n:Q) REMOVE n:Zz":                                          0,
		"MATCH (n:Q) SET n:Q:P":                                            0,
		"MATCH (n:Q) SET n.id = 1.0":                                       1,
		"OPTIONAL MATCH (n:Nope) SET n.k = 1, n:X, n += {a: 1} REMOVE n.k": 0,
		"MATCH (n:Q) SET n.a = 1, n.a = 2":                                 1,
		"MATCH (n:Q) SET n.a = 1, n.a = null":                              1,
		"MATCH (n:Q) SET n.a = null, n.a = null":                           1,
		"MATCH (n:Q), (m:Q2) SET n.a = null, m.a = null":                   0,
		"MATCH (n:Q) SET n.a = null SET n.b = null":                        0,
		"MATCH (n:Q) SET n.a = null, n:X, n.b = null":                      0,
		"MATCH (n:Q) SET n += {a: null}, n.b = null":                       1,
		"MATCH (n:Q) SET n.a = null, n['b'] = null":                        2,
		"CREATE (n {a: null}) SET n = {b: null}":                           1,
		"MERGE (n:New {a: 1}) ON CREATE SET n.b = null, n.c = null":        3,
	} {
		g := graph.New()
		run(t, g, "CREATE (:Q {id: 1, k: 1})-[:T {w: 1}]->(:Q2)")
		progress := NewQueryProgress()
		if _, err := ExecParams(g, mustParse(t, "CYPHER 25 "+query), Params{QueryProgressParam: progress}); err != nil {
			t.Errorf("%s: %v", query, err)
		} else if got := progress.propertiesSet.Load(); got != want {
			t.Errorf("%s sets %d properties, want %d", query, got, want)
		}
	}
}

func TestPropertiesForSetAllCopiesEntityProperties(t *testing.T) {
	node := &graph.Node{Props: graph.Properties{"name": "Alice"}}
	rel := &graph.Relationship{Props: graph.Properties{"since": int64(2024)}}
	for name, value := range map[string]any{"node": node, "relationship": rel} {
		props, err := copiedProperties(value)
		if err != nil || len(props) != 1 {
			t.Fatalf("%s properties = %#v, err=%v", name, props, err)
		}
	}
	if _, err := copiedProperties(int64(1)); err == nil {
		t.Fatal("scalar unexpectedly accepted as SET-all property map")
	}
}
