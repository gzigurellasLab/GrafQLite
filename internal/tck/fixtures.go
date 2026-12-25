package tck

import (
	"fmt"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// namedGraphScripts holds the canonical CREATE scripts for the TCK's named graph
// templates. Each is a single query that uses WITH to keep node variable bindings alive
// across relationship creations, so every created relationship links the same nodes that
// carry their name properties.
var namedGraphScripts = map[string]string{
	"binary-tree-1": `CREATE (a:A {name: 'a'}), (b1:X {name: 'b1'}), (b2:X {name: 'b2'}), (b3:X {name: 'b3'}), (b4:X {name: 'b4'}), (c11:X {name: 'c11'}), (c12:X {name: 'c12'}), (c21:X {name: 'c21'}), (c22:X {name: 'c22'}), (c31:X {name: 'c31'}), (c32:X {name: 'c32'}), (c41:X {name: 'c41'}), (c42:X {name: 'c42'}) WITH a,b1,b2,b3,b4,c11,c12,c21,c22,c31,c32,c41,c42 CREATE (a)-[:KNOWS]->(b1), (a)-[:KNOWS]->(b2), (a)-[:FOLLOWS]->(b3), (a)-[:FOLLOWS]->(b4) WITH a,b1,b2,b3,b4,c11,c12,c21,c22,c31,c32,c41,c42 CREATE (b1)-[:FRIEND]->(c11), (b1)-[:FRIEND]->(c12), (b2)-[:FRIEND]->(c21), (b2)-[:FRIEND]->(c22), (b3)-[:FRIEND]->(c31), (b3)-[:FRIEND]->(c32), (b4)-[:FRIEND]->(c41), (b4)-[:FRIEND]->(c42) WITH b1,b2,b3,b4 CREATE (b1)-[:FRIEND]->(b2), (b2)-[:FRIEND]->(b3), (b3)-[:FRIEND]->(b4), (b4)-[:FRIEND]->(b1)`,
	"binary-tree-2": `CREATE (a:A {name: 'a'}), (b1:X {name: 'b1'}), (b2:X {name: 'b2'}), (b3:X {name: 'b3'}), (b4:X {name: 'b4'}), (c11:X {name: 'c11'}), (c12:Y {name: 'c12'}), (c21:X {name: 'c21'}), (c22:Y {name: 'c22'}), (c31:X {name: 'c31'}), (c32:Y {name: 'c32'}), (c41:X {name: 'c41'}), (c42:Y {name: 'c42'}) WITH a,b1,b2,b3,b4,c11,c12,c21,c22,c31,c32,c41,c42 CREATE (a)-[:KNOWS]->(b1), (a)-[:KNOWS]->(b2), (a)-[:FOLLOWS]->(b3), (a)-[:FOLLOWS]->(b4) WITH a,b1,b2,b3,b4,c11,c12,c21,c22,c31,c32,c41,c42 CREATE (b1)-[:FRIEND]->(c11), (b1)-[:FRIEND]->(c12), (b2)-[:FRIEND]->(c21), (b2)-[:FRIEND]->(c22), (b3)-[:FRIEND]->(c31), (b3)-[:FRIEND]->(c32), (b4)-[:FRIEND]->(c41), (b4)-[:FRIEND]->(c42) WITH b1,b2,b3,b4 CREATE (b1)-[:FRIEND]->(b2), (b2)-[:FRIEND]->(b3), (b3)-[:FRIEND]->(b4), (b4)-[:FRIEND]->(b1)`,
}

// buildNamedGraph materializes a TCK named graph template by running its CREATE script.
func buildNamedGraph(name string) (*graph.Graph, error) {
	script, ok := namedGraphScripts[name]
	if !ok {
		return nil, fmt.Errorf("unknown named graph %q", name)
	}
	g := newBaseGraph()
	q, err := cypher.Parse(script)
	if err != nil {
		return nil, fmt.Errorf("fixture parse: %v", err)
	}
	if _, err := cypher.Exec(g, q); err != nil {
		return nil, fmt.Errorf("fixture exec: %v", err)
	}
	return g, nil
}
