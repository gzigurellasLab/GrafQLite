package main

import (
	"context"
	"testing"

	"github.com/neo4j/neo4j-go-driver/v5/neo4j"
)

// startAlone starts a server without a cluster, with these settings.
func startAlone(t *testing.T, settings ...string) *testProcess {
	t.Helper()
	server := newTestProcesses(t, 1)[0]
	server.args = []string{"serve-root", server.root, "--port", server.ports[0], "--user", "neo4j", "--password", "secret-of-all"}
	for _, setting := range settings {
		server.args = append(server.args, "--setting", setting)
	}
	server.start()
	return server
}

// runAs executes a query for a client.
func (p *testProcess) runAs(client neo4j.AuthToken, query string) ([]any, error) {
	p.t.Helper()
	return p.runWith("bolt", client, query)
}

func (p *testProcess) runWith(scheme string, client neo4j.AuthToken, query string) ([]any, error) {
	p.t.Helper()
	ctx := context.Background()
	driver, err := neo4j.NewDriverWithContext(scheme+"://localhost:"+p.ports[0], client)
	if err != nil {
		p.t.Fatal(err)
	}
	defer func() { _ = driver.Close(ctx) }()
	result, err := neo4j.ExecuteQuery(ctx, driver, query, nil, neo4j.EagerResultTransformer)
	if err != nil {
		return nil, err
	}
	var values []any
	for _, record := range result.Records {
		values = append(values, record.Values[0])
	}
	return values, nil
}

func TestAuthRulesOfAServer(t *testing.T) {
	for setting, seen := range map[string]int64{"dbms.security.abac.authorization_providers=": 0, "dbms.security.abac.authorization_providers=native": 1} {
		server := startAlone(t, setting)
		server.run("bolt", "neo4j", `CREATE ()`)
		for _, command := range []string{
			`CREATE USER alice SET PASSWORD 'secret-of-alice' CHANGE NOT REQUIRED SET TAGS ['finance']`,
			`CREATE AUTH RULE finance SET CONDITION 'finance' IN abac.native.user_tags()`,
			`GRANT ROLE reader TO AUTH RULE finance`,
		} {
			server.run("bolt", "system", command)
		}
		if got, err := server.runAs(neo4j.BasicAuth("alice", "secret-of-alice", ""), `MATCH (n) RETURN count(n)`); err != nil || got[0] != seen {
			t.Errorf("%s: %v, %v", setting, got, err)
		}
	}
}
