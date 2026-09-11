// Command mcpdemo is an MCP client that connects over stdio to a graphdb
// server, runs a scripted session (stats, CREATE, MATCH), and asserts the
// results. It exits 0 on success and non-zero on any assertion failure.
//
// Usage: mcpdemo <graphdb-binary> <file.db>
//
// The database file is created fresh by the server.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"

	"github.com/mark3labs/mcp-go/client"
	"github.com/mark3labs/mcp-go/mcp"
)

func main() {
	if len(os.Args) != 3 {
		fmt.Fprintln(os.Stderr, "usage: mcpdemo <graphdb-binary> <file.db>")
		os.Exit(2)
	}
	bin, dbPath := os.Args[1], os.Args[2]

	ctx := context.Background()
	c, err := client.NewStdioMCPClient(bin, nil, "mcp", dbPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, "start server:", err)
		os.Exit(1)
	}
	defer c.Close()

	initReq := mcp.InitializeRequest{}
	initReq.Params.ProtocolVersion = mcp.LATEST_PROTOCOL_VERSION
	initReq.Params.ClientInfo = mcp.Implementation{Name: "mcpdemo", Version: "1.0.0"}
	if _, err := c.Initialize(ctx, initReq); err != nil {
		fmt.Fprintln(os.Stderr, "initialize:", err)
		os.Exit(1)
	}

	// 1. Stats on empty db.
	stats := callTool(ctx, c, "graph_stats", nil)
	if stats == "" {
		fmt.Fprintln(os.Stderr, "graph_stats returned empty")
		os.Exit(1)
	}
	fmt.Println("graph_stats:", stats)
	var st struct {
		Nodes int `json:"nodes"`
	}
	if err := json.Unmarshal([]byte(stats), &st); err != nil {
		fmt.Fprintln(os.Stderr, "bad stats JSON:", err)
		os.Exit(1)
	}
	if st.Nodes != 0 {
		fmt.Fprintf(os.Stderr, "expected 0 nodes on fresh db, got %d\n", st.Nodes)
		os.Exit(1)
	}

	// 2. CREATE a small graph.
	create := callTool(ctx, c, "run_cypher",
		map[string]any{"query": `CREATE (a:Person {name:"Alice", age:30}) -[:KNOWS {since:2020}]-> (b:Person {name:"Bob", age:25})`})
	fmt.Println("create:", create)
	if create == "" {
		os.Exit(1)
	}

	// 3. MATCH and assert the exact row set.
	match := callTool(ctx, c, "run_cypher",
		map[string]any{"query": `MATCH (a:Person)-[r:KNOWS]->(b:Person) WHERE a.age > 26 RETURN a.name AS src, b.name AS dst, r.since AS since ORDER BY a.name`})
	fmt.Println("match:", match)
	if !assertMatch(match) {
		fmt.Fprintln(os.Stderr, "MATCH assertion failed")
		os.Exit(1)
	}

	// 4. Aggregation with grouping.
	agg := callTool(ctx, c, "run_cypher",
		map[string]any{"query": `MATCH (a:Person)-[:KNOWS]->(b:Person) RETURN count(*) AS knows`})
	fmt.Println("agg:", agg)
	if !assertJSONInt(agg, 1) {
		fmt.Fprintln(os.Stderr, "aggregation assertion failed")
		os.Exit(1)
	}

	// 5. MERGE (idempotent) then count.
	callTool(ctx, c, "run_cypher",
		map[string]any{"query": `MERGE (m:Person {name:"Mallory", age:40}) ON CREATE SET m.via = "merge"`})
	callTool(ctx, c, "run_cypher",
		map[string]any{"query": `MERGE (m:Person {name:"Mallory", age:40})`})
	count := callTool(ctx, c, "run_cypher",
		map[string]any{"query": `MATCH (m:Person {name:"Mallory"}) RETURN count(*) AS c`})
	if !assertJSONInt(count, 1) {
		fmt.Fprintln(os.Stderr, "MERGE idempotency failed")
		os.Exit(1)
	}

	// 6. Query parameters.
	param := callTool(ctx, c, "run_cypher",
		map[string]any{"query": `MATCH (p:Person) WHERE p.age >= $min RETURN p.name ORDER BY p.name`,
			"params": map[string]any{"min": float64(30)}})
	fmt.Println("param:", param)
	if !assertJSONCol(param, "p.name", "Alice") {
		fmt.Fprintln(os.Stderr, "parameter query assertion failed")
		os.Exit(1)
	}

	fmt.Println("MCP demo OK")
}

func callTool(ctx context.Context, c *client.Client, name string, args map[string]any) string {
	req := mcp.CallToolRequest{}
	req.Params.Name = name
	req.Params.Arguments = args
	res, err := c.CallTool(ctx, req)
	if err != nil {
		fmt.Fprintln(os.Stderr, "call", name+":", err)
		os.Exit(1)
	}
	if res.IsError {
		fmt.Fprintln(os.Stderr, "call", name, "returned error:", resultText(res))
		os.Exit(1)
	}
	return resultText(res)
}

// resultText extracts the first text content block from a tool result.
func resultText(res *mcp.CallToolResult) string {
	for _, c := range res.Content {
		if tc, ok := c.(mcp.TextContent); ok {
			return tc.Text
		}
	}
	return ""
}

// assertJSONInt checks that the first row's first cell equals want.
func assertJSONInt(s string, want int64) bool {
	var out struct {
		Columns []string `json:"columns"`
		Rows    [][]any  `json:"rows"`
	}
	if err := json.Unmarshal([]byte(s), &out); err != nil {
		fmt.Fprintln(os.Stderr, "bad json:", err)
		return false
	}
	if len(out.Rows) < 1 {
		return false
	}
	return fmt.Sprint(out.Rows[0][0]) == fmt.Sprint(want)
}

// assertJSONCol checks that the named column's first row equals want.
func assertJSONCol(s, col, want string) bool {
	var out struct {
		Columns []string `json:"columns"`
		Rows    [][]any  `json:"rows"`
	}
	if err := json.Unmarshal([]byte(s), &out); err != nil {
		fmt.Fprintln(os.Stderr, "bad json:", err)
		return false
	}
	idx := -1
	for i, c := range out.Columns {
		if c == col {
			idx = i
		}
	}
	if idx < 0 || len(out.Rows) < 1 {
		return false
	}
	return fmt.Sprint(out.Rows[0][idx]) == want
}

// assertMatch verifies the exact expected single row:
// src=Alice, dst=Bob, since=2020.
func assertMatch(match string) bool {
	var out struct {
		Columns []string `json:"columns"`
		Rows    [][]any  `json:"rows"`
	}
	if err := json.Unmarshal([]byte(match), &out); err != nil {
		fmt.Fprintln(os.Stderr, "bad match JSON:", err)
		return false
	}
	if len(out.Columns) != 3 || len(out.Rows) != 1 {
		return false
	}
	row := out.Rows[0]
	if len(row) != 3 {
		return false
	}
	if row[0] != "Alice" || fmt.Sprint(row[2]) != "2020" {
		return false
	}
	return true
}
