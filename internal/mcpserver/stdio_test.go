package mcpserver

import (
	"bufio"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/boltserver"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
)

// stdioClient drives a server through the process's standard streams, as an MCP
// client does.
type stdioClient struct {
	t      *testing.T
	input  *os.File
	output *bufio.Reader
	nextID int
}

// startStdio runs serve with standard input and output replaced by pipes, and
// checks at the end of the test that it stops when the client disconnects.
func startStdio(t *testing.T, serve func() error) *stdioClient {
	t.Helper()
	serverIn, clientOut, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	clientIn, serverOut, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stdin, stdout := os.Stdin, os.Stdout
	os.Stdin, os.Stdout = serverIn, serverOut
	if err := clientIn.SetReadDeadline(time.Now().Add(30 * time.Second)); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		err := serve()
		serverOut.Close() // a server that fails to start must not block the client
		done <- err
	}()
	t.Cleanup(func() {
		clientOut.Close()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("server stopped with %v", err)
			}
		case <-time.After(10 * time.Second):
			t.Error("server did not stop after the client disconnected")
		}
		os.Stdin, os.Stdout = stdin, stdout
		serverIn.Close()
		clientIn.Close()
	})
	client := &stdioClient{t: t, input: clientOut, output: bufio.NewReader(clientIn)}
	client.request("initialize", map[string]any{
		"protocolVersion": "2024-11-05",
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": "test", "version": "1"},
	})
	client.send(map[string]any{"jsonrpc": "2.0", "method": "notifications/initialized"})
	return client
}

func (c *stdioClient) send(message map[string]any) {
	c.t.Helper()
	line, err := json.Marshal(message)
	if err != nil {
		c.t.Fatal(err)
	}
	if _, err := c.input.Write(append(line, '\n')); err != nil {
		c.t.Fatal(err)
	}
}

func (c *stdioClient) request(method string, params map[string]any) json.RawMessage {
	c.t.Helper()
	c.nextID++
	c.send(map[string]any{"jsonrpc": "2.0", "id": c.nextID, "method": method, "params": params})
	for {
		line, err := c.output.ReadBytes('\n')
		if err != nil {
			c.t.Fatalf("read response to %s: %v", method, err)
		}
		var response struct {
			ID     int             `json:"id"`
			Result json.RawMessage `json:"result"`
			Error  json.RawMessage `json:"error"`
		}
		if err := json.Unmarshal(line, &response); err != nil {
			c.t.Fatalf("invalid response %q: %v", line, err)
		}
		if response.ID != c.nextID {
			continue // a notification
		}
		if response.Error != nil {
			c.t.Fatalf("%s failed: %s", method, response.Error)
		}
		return response.Result
	}
}

// callTool returns the text of a tool result and whether it is an error.
func (c *stdioClient) callTool(name string, arguments map[string]any) (string, bool) {
	c.t.Helper()
	var result struct {
		Content []struct {
			Text string `json:"text"`
		} `json:"content"`
		IsError bool `json:"isError"`
	}
	raw := c.request("tools/call", map[string]any{"name": name, "arguments": arguments})
	if err := json.Unmarshal(raw, &result); err != nil || len(result.Content) != 1 {
		c.t.Fatalf("unexpected %s result %s: %v", name, raw, err)
	}
	return result.Content[0].Text, result.IsError
}

func (c *stdioClient) mustCallTool(name string, arguments map[string]any) string {
	c.t.Helper()
	text, isError := c.callTool(name, arguments)
	if isError {
		c.t.Fatalf("%s failed: %s", name, text)
	}
	return text
}

// tools returns the tools with their arguments as docs/integrations/mcp.md
// describes them.
func (c *stdioClient) tools() []string {
	c.t.Helper()
	var result struct {
		Tools []struct {
			Name        string `json:"name"`
			InputSchema struct {
				Properties map[string]struct {
					Type string `json:"type"`
				} `json:"properties"`
				Required []string `json:"required"`
			} `json:"inputSchema"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(c.request("tools/list", map[string]any{}), &result); err != nil {
		c.t.Fatal(err)
	}
	var tools []string
	for _, tool := range result.Tools {
		tools = append(tools, tool.Name)
		for name, property := range tool.InputSchema.Properties {
			kind := property.Type
			if slices.Contains(tool.InputSchema.Required, name) {
				kind += ", required"
			}
			tools = append(tools, tool.Name+" "+name+": "+kind)
		}
	}
	slices.Sort(tools)
	return tools
}

// checkDocumented compares the tools with a section of docs/integrations/mcp.md:
// they are stable from 1.0.
func (c *stdioClient) checkDocumented(section string) {
	c.t.Helper()
	manual, err := os.ReadFile("../../docs/integrations/mcp.md")
	if err != nil {
		c.t.Fatal(err)
	}
	_, text, _ := strings.Cut(string(manual), "\n## "+section+"\n")
	text, _, _ = strings.Cut(text, "\n## ")
	var documented []string
	tool := ""
	for _, line := range regexp.MustCompile("(?m)^(?:### `(.*)`|\\| `(.*?)` \\| (.*?) \\|.*)$").FindAllStringSubmatch(text, -1) {
		if line[1] != "" {
			tool = line[1]
			documented = append(documented, tool)
		} else if tool != "" {
			documented = append(documented, tool+" "+line[2]+": "+line[3])
		}
	}
	slices.Sort(documented)
	if tools := c.tools(); !slices.Equal(tools, documented) {
		c.t.Errorf("tools: %q\ndocumented: %q", tools, documented)
	}
}

func TestRunServesDatabaseOverStdio(t *testing.T) {
	path := filepath.Join(t.TempDir(), "memory.gqlite")
	client := startStdio(t, func() error { return Run(path) })

	client.checkDocumented("Tools")
	client.mustCallTool("run_cypher", map[string]any{
		"query": "CREATE (:Person {name: $name})", "params": map[string]any{"name": "Ada"},
	})
	got := client.mustCallTool("run_cypher", map[string]any{"query": "MATCH (p:Person) RETURN p.name AS name"})
	if want := `{"columns":["name"],"rows":[["Ada"]]}`; got != want {
		t.Fatalf("query result = %s; want %s", got, want)
	}
}

func TestRunReportsUnusableDatabase(t *testing.T) {
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Run(filepath.Join(file, "memory.gqlite")); err == nil {
		t.Fatal("Run accepted a path below a regular file")
	}
}

func startBolt(t *testing.T) string {
	t.Helper()
	manager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { manager.Close() })
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	go boltserver.NewServerWithManager(manager, "memory-test").Serve(listener)
	return "bolt://" + listener.Addr().String()
}

func TestBoltMemoryStoresAndFindsMemories(t *testing.T) {
	uri := startBolt(t)
	client := startStdio(t, func() error { return RunBoltMemory(uri, "neo4j", "neo4j", "password") })

	client.checkDocumented("Memory tools")
	decision := map[string]any{"content": " Use MCP for agents ", "kind": "decision", "project_id": "p1", "tags": []string{" mcp "}}
	first := client.mustCallTool("memory_store", decision)
	if second := client.mustCallTool("memory_store", decision); second != first {
		t.Fatalf("storing the same memory twice returned %s, then %s", first, second)
	}
	client.mustCallTool("memory_store", map[string]any{"content": "MCP runs over stdio", "project_id": "p2"})
	if got := client.mustCallTool("memory_stats", map[string]any{}); got != `{"memories":2}` {
		t.Fatalf("stats = %s; want two memories", got)
	}

	count := func(arguments map[string]any) int {
		t.Helper()
		var found struct {
			Memories []json.RawMessage `json:"memories"`
		}
		text := client.mustCallTool("memory_search", arguments)
		if err := json.Unmarshal([]byte(text), &found); err != nil {
			t.Fatalf("invalid search result %s: %v", text, err)
		}
		return len(found.Memories)
	}
	for _, test := range []struct {
		name      string
		arguments map[string]any
		want      int
	}{
		{"any case", map[string]any{"query": "mcp"}, 2},
		{"project scope", map[string]any{"query": "mcp", "project_id": "p1"}, 1},
		{"issue scope", map[string]any{"query": "mcp", "issue_id": "other"}, 0},
		{"limit raised to one", map[string]any{"query": "mcp", "limit": 0}, 1},
		{"limit lowered to twenty", map[string]any{"query": "mcp", "limit": 50}, 2},
		{"no match", map[string]any{"query": "absent"}, 0},
	} {
		if got := count(test.arguments); got != test.want {
			t.Errorf("%s: found %d memories; want %d", test.name, got, test.want)
		}
	}
	client.mustCallTool("memory_store", map[string]any{"content": "long tag", "tags": []string{strings.Repeat("è", 101)}})
	for query, want := range map[string]string{
		"agents":   `{"content":"Use MCP for agents","issue_id":"","kind":"decision","project_id":"p1","source":"","tags":["mcp"]}`,
		"long tag": `{"content":"long tag","issue_id":"","kind":"fact","project_id":"","source":"","tags":["` + strings.Repeat("è", 100) + `"]}`,
	} {
		var found struct {
			Memories []map[string]any `json:"memories"`
		}
		text := client.mustCallTool("memory_search", map[string]any{"query": query})
		if err := json.Unmarshal([]byte(text), &found); err != nil || len(found.Memories) != 1 {
			t.Fatalf("search for %q: %s, %v", query, text, err)
		}
		memory := found.Memories[0]
		if memory["id"] == nil || memory["created_at"] == nil {
			t.Errorf("no id or time: %s", text)
		}
		delete(memory, "id")
		delete(memory, "created_at")
		if got, _ := json.Marshal(memory); string(got) != want {
			t.Errorf("search for %q: %s", query, got)
		}
	}

	for name, arguments := range map[string]map[string]any{
		"memory_search": {"query": "  "},
		"memory_store":  {"content": strings.Repeat("x", 20001)},
	} {
		if text, isError := client.callTool(name, arguments); !isError {
			t.Errorf("%s accepted invalid input: %s", name, text)
		}
	}
}

func TestBoltMemoryRequiresConnectionSettings(t *testing.T) {
	for _, test := range []struct{ uri, database, username, password, want string }{
		{"", "neo4j", "neo4j", "password", "GQL_BOLT_URI"},
		{"bolt://127.0.0.1:1", " ", "neo4j", "password", "GQL_DATABASE"},
		{"bolt://127.0.0.1:1", "neo4j", "neo4j", "", "GQL_PASSWORD"},
		{"invalid://127.0.0.1", "neo4j", "neo4j", "password", "create GrafQLite Bolt client"},
	} {
		err := RunBoltMemory(test.uri, test.database, test.username, test.password)
		if err == nil || !strings.Contains(err.Error(), test.want) {
			t.Errorf("RunBoltMemory(%q, %q) = %v; want an error naming %s", test.uri, test.database, err, test.want)
		}
	}
}
