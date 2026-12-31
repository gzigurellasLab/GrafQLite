// Package mcpserver exposes a graph database over the Model Context
// Protocol (stdio transport) so LLMs can query and mutate it via tools.
package mcpserver

import (
	"context"
	"encoding/json"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
	"github.com/gzigurellasLab/GrafQLite/internal/errorcode"
)

// Run opens the database at path and serves the MCP protocol over stdio
// until the client closes the stream.
func Run(path string) error {
	d, err := db.Open(path)
	if err != nil {
		return err
	}
	defer d.Close()

	s := server.NewMCPServer("graphdb", "1.0.0",
		server.WithToolCapabilities(true),
		server.WithLogging(),
	)

	s.AddTool(mcp.NewTool("run_cypher",
		mcp.WithDescription("Execute a Cypher statement against the graph database. "+
			"Supports the full query language: MATCH/OPTIONAL MATCH/WHERE/RETURN/CREATE/MERGE/"+
			"SET/REMOVE/DELETE/WITH/UNWIND/FOREACH/UNION, aggregations, functions, and $parameters. "+
			"Returns the result columns and rows as JSON."),
		mcp.WithString("query",
			mcp.Required(),
			mcp.Description("The Cypher statement to execute, e.g. "+
				"`MATCH (n:Person) WHERE n.age >= $min RETURN n.name, count(*)`"),
		),
		mcp.WithObject("params",
			mcp.Description("Optional map of query parameters referenced as $name"),
		),
	), handleRunCypher(d))

	s.AddTool(mcp.NewTool("graph_stats",
		mcp.WithDescription("Return a summary of the graph: node count, "+
			"relationship count, distinct labels, and relationship types. "+
			"Use this to discover the schema before querying."),
	), handleGraphStats(d))

	return server.ServeStdio(s)
}

// handleRunCypher executes the "query" argument as Cypher and returns the
// columns/rows as JSON.
func handleRunCypher(d *db.DB) func(context.Context, mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	return func(_ context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		q, err := req.RequireString("query")
		if err != nil {
			return mcp.NewToolResultError("missing required argument 'query'"), nil
		}
		var params cypher.Params
		if raw, ok := req.GetArguments()["params"]; ok && raw != nil {
			b, _ := json.Marshal(raw)
			if params, err = cypher.ParamsFromJSON(b); err != nil {
				return mcp.NewToolResultError("invalid 'params': " + err.Error()), nil
			}
		}
		res, err := d.QueryParams(q, params)
		if err != nil {
			return mcp.NewToolResultError(errorcode.InQuery(err, q)), nil
		}
		payload, err := json.Marshal(map[string]any{"columns": res.JSONColumns(), "rows": res.JSONRows()})
		if err != nil {
			return nil, err
		}
		return mcp.NewToolResultText(string(payload)), nil
	}
}

// handleGraphStats returns a JSON summary of database contents.
func handleGraphStats(d *db.DB) func(context.Context, mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	return func(_ context.Context, _ mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		st := d.Stats()
		payload, _ := json.Marshal(st)
		return mcp.NewToolResultText(string(payload)), nil
	}
}
