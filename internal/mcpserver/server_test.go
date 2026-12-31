package mcpserver

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/mark3labs/mcp-go/mcp"

	"github.com/gzigurellasLab/GrafQLite/internal/db"
)

func call(t *testing.T, h func(context.Context, mcp.CallToolRequest) (*mcp.CallToolResult, error), args map[string]any) (string, bool) {
	t.Helper()
	req := mcp.CallToolRequest{}
	req.Params.Arguments = args
	res, err := h(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if res.IsError {
		return resultText(res), true
	}
	return resultText(res), false
}

func resultText(res *mcp.CallToolResult) string {
	for _, c := range res.Content {
		if tc, ok := c.(mcp.TextContent); ok {
			return tc.Text
		}
	}
	return ""
}

func TestRunCypherHandler(t *testing.T) {
	d, _ := db.Open(filepath.Join(t.TempDir(), "t.db"))
	defer d.Close()
	h := handleRunCypher(d)

	out, isErr := call(t, h, map[string]any{"query": `CREATE (a:P {x:1}) -[:R]-> (b:P {x:2})`})
	if isErr {
		t.Fatalf("create errored: %s", out)
	}
	out, isErr = call(t, h, map[string]any{"query": `MATCH (a:P)-[:R]->(b:P) RETURN a.x AS src, b.x AS dst`})
	if isErr {
		t.Fatalf("match errored: %s", out)
	}
	var res struct {
		Columns []string `json:"columns"`
		Rows    [][]any  `json:"rows"`
	}
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		t.Fatalf("bad json: %v: %s", err, out)
	}
	if len(res.Rows) != 1 || res.Rows[0][0] != float64(1) || res.Rows[0][1] != float64(2) {
		t.Fatalf("unexpected rows: %+v", res.Rows)
	}
}

func TestRunCypherHandlerErrors(t *testing.T) {
	d, _ := db.Open(filepath.Join(t.TempDir(), "t.db"))
	defer d.Close()
	h := handleRunCypher(d)

	// Missing required argument.
	out, isErr := call(t, h, map[string]any{})
	if !isErr {
		t.Fatal("expected error for missing query argument")
	}
	if out == "" {
		t.Fatal("expected error message")
	}
	for _, test := range []struct {
		arguments map[string]any
		want      string
	}{
		{map[string]any{"query": "RETURN 1 AS"}, "Invalid input '': expected an identifier (line 1, column 12 (offset: 11))\n\"RETURN 1 AS\"\n            ^"},
		{map[string]any{"query": "RETURN 1/0"}, "/ by zero"},
		{map[string]any{"query": "RETURN 1", "params": []any{1}}, "invalid 'params': the parameters must be a JSON object"},
	} {
		if out, isErr := call(t, h, test.arguments); !isErr || out != test.want {
			t.Errorf("%v: %q", test.arguments, out)
		}
	}
}

func TestGraphStatsHandler(t *testing.T) {
	d, _ := db.Open(filepath.Join(t.TempDir(), "t.db"))
	defer d.Close()
	if _, err := d.Query(`CREATE (a:A) -[:R]-> (b:B)`); err != nil {
		t.Fatal(err)
	}
	h := handleGraphStats(d)
	out, isErr := call(t, h, nil)
	if isErr {
		t.Fatalf("stats errored: %s", out)
	}
	var st struct {
		Nodes int      `json:"nodes"`
		Types []string `json:"types"`
	}
	if err := json.Unmarshal([]byte(out), &st); err != nil {
		t.Fatalf("bad stats json: %v", err)
	}
	if st.Nodes != 2 || len(st.Types) != 1 {
		t.Fatalf("stats wrong: %s", out)
	}
}
