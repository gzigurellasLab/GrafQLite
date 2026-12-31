package mcpserver

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
	"github.com/neo4j/neo4j-go-driver/v5/neo4j"
)

// RunBoltMemory exposes a bounded, purpose-built memory API over stdio MCP.
// GrafQLite's Bolt server owns the database; this process is only a client.
func RunBoltMemory(uri, database, username, password string) error {
	if strings.TrimSpace(uri) == "" {
		return fmt.Errorf("GQL_BOLT_URI is required")
	}
	if strings.TrimSpace(database) == "" {
		return fmt.Errorf("GQL_DATABASE is required")
	}
	if strings.TrimSpace(username) == "" || password == "" {
		return fmt.Errorf("GQL_USERNAME and GQL_PASSWORD are required")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	driver, err := neo4j.NewDriverWithContext(uri, neo4j.BasicAuth(username, password, ""))
	if err != nil {
		return fmt.Errorf("create GrafQLite Bolt client: %w", err)
	}
	defer driver.Close(context.Background())
	if err := driver.VerifyConnectivity(ctx); err != nil {
		return fmt.Errorf("connect to GrafQLite Bolt server: %w", err)
	}

	s := server.NewMCPServer("grafqlite-memory", "1.0.0", server.WithToolCapabilities(true))
	s.AddTool(mcp.NewTool("memory_search",
		mcp.WithDescription("Search durable, shareable memories by text and optional Paperclip project/issue scope. Returns at most 20 matching records."),
		mcp.WithString("query", mcp.Required(), mcp.Description("Text to find in remembered content; use a few distinctive terms.")),
		mcp.WithString("project_id", mcp.Description("Optional Paperclip project ID scope.")),
		mcp.WithString("issue_id", mcp.Description("Optional Paperclip issue ID scope.")),
		mcp.WithNumber("limit", mcp.Description("Maximum number of results (1-20; default 8).")),
		mcp.WithReadOnlyHintAnnotation(true),
	), func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		query, err := req.RequireString("query")
		if err != nil || strings.TrimSpace(query) == "" {
			return mcp.NewToolResultError("query must be a non-empty string"), nil
		}
		limit := req.GetInt("limit", 8)
		if limit < 1 {
			limit = 1
		}
		if limit > 20 {
			limit = 20
		}
		projectID := req.GetString("project_id", "")
		issueID := req.GetString("issue_id", "")
		result, err := neo4j.ExecuteQuery(ctx, driver,
			"MATCH (m:Memory) WHERE toLower(m.content) CONTAINS toLower($query) AND ($projectId = '' OR m.projectId = $projectId) AND ($issueId = '' OR m.issueId = $issueId) RETURN m.memoryId AS id, m.content AS content, m.kind AS kind, m.tags AS tags, m.source AS source, m.projectId AS project_id, m.issueId AS issue_id, m.createdAt AS created_at ORDER BY m.createdAt DESC LIMIT $limit",
			map[string]any{"query": strings.TrimSpace(query), "projectId": projectID, "issueId": issueID, "limit": limit}, neo4j.EagerResultTransformer, neo4j.ExecuteQueryWithDatabase(database))
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		memories := make([]map[string]any, len(result.Records))
		for i, record := range result.Records {
			memories[i] = record.AsMap()
		}
		return memoryJSONResult(map[string]any{"memories": memories})
	})
	s.AddTool(mcp.NewTool("memory_store",
		mcp.WithDescription("Save a concise, durable, shareable fact or decision. Do not store credentials, secrets, or full conversation transcripts."),
		mcp.WithString("content", mcp.Required(), mcp.Description("A concise fact, preference, decision, or useful finding.")),
		mcp.WithString("kind", mcp.Description("Memory kind, e.g. fact, decision, preference, or finding.")),
		mcp.WithString("source", mcp.Description("Brief provenance, such as an issue ID or user-provided context.")),
		mcp.WithArray("tags", mcp.WithStringItems(), mcp.Description("Optional short retrieval tags.")),
		mcp.WithString("project_id", mcp.Description("Optional Paperclip project ID scope.")),
		mcp.WithString("issue_id", mcp.Description("Optional Paperclip issue ID scope.")),
		mcp.WithString("agent_id", mcp.Description("Optional Paperclip agent ID provenance.")),
		mcp.WithString("run_id", mcp.Description("Optional Paperclip run ID provenance.")),
		mcp.WithDestructiveHintAnnotation(false),
		mcp.WithIdempotentHintAnnotation(true),
	), func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		content, err := req.RequireString("content")
		if err != nil || strings.TrimSpace(content) == "" {
			return mcp.NewToolResultError("content must be a non-empty string"), nil
		}
		content = strings.TrimSpace(content)
		if len(content) > 20000 {
			return mcp.NewToolResultError("content must be 20,000 bytes or fewer"), nil
		}
		kind := strings.TrimSpace(req.GetString("kind", "fact"))
		if kind == "" {
			kind = "fact"
		}
		tags := req.GetStringSlice("tags", nil)
		if len(tags) > 20 {
			tags = tags[:20]
		}
		for i, tag := range tags {
			tags[i] = strings.TrimSpace(tag)
			if characters := []rune(tags[i]); len(characters) > 100 {
				tags[i] = string(characters[:100])
			}
		}
		projectID, issueID := req.GetString("project_id", ""), req.GetString("issue_id", "")
		identity := strings.Join([]string{projectID, issueID, kind, content}, "\x00")
		hash := sha256.Sum256([]byte(identity))
		id := hex.EncodeToString(hash[:])
		now := time.Now().UTC().Format(time.RFC3339Nano)
		_, err = neo4j.ExecuteQuery(ctx, driver,
			"MERGE (m:Memory {memoryId: $id}) ON CREATE SET m.createdAt = $now SET m.content = $content, m.kind = $kind, m.tags = $tags, m.source = $source, m.projectId = $projectId, m.issueId = $issueId, m.agentId = $agentId, m.runId = $runId, m.updatedAt = $now RETURN m.memoryId AS id",
			map[string]any{"id": id, "now": now, "content": content, "kind": kind, "tags": tags, "source": req.GetString("source", ""), "projectId": projectID, "issueId": issueID, "agentId": req.GetString("agent_id", ""), "runId": req.GetString("run_id", "")}, neo4j.EagerResultTransformer, neo4j.ExecuteQueryWithDatabase(database))
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		return memoryJSONResult(map[string]any{"stored": true, "memory_id": id})
	})
	s.AddTool(mcp.NewTool("memory_stats",
		mcp.WithDescription("Return the number of stored memories in the configured GrafQLite database."),
		mcp.WithReadOnlyHintAnnotation(true),
	), func(ctx context.Context, _ mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		result, err := neo4j.ExecuteQuery(ctx, driver, "MATCH (m:Memory) RETURN count(m) AS memories", nil, neo4j.EagerResultTransformer, neo4j.ExecuteQueryWithDatabase(database))
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		var count any = int64(0)
		if len(result.Records) > 0 {
			count, _ = result.Records[0].Get("memories")
		}
		return memoryJSONResult(map[string]any{"memories": count})
	})
	return server.ServeStdio(s)
}

func memoryJSONResult(payload any) (*mcp.CallToolResult, error) {
	data, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	return mcp.NewToolResultText(string(data)), nil
}
