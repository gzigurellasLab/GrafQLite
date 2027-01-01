package boltserver

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"testing"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/db"
	"github.com/neo4j/neo4j-go-driver/v5/neo4j"
)

func TestPropertyIntrospectionPrivilegeParityWithNeo4jEnterprise(t *testing.T) {
	neoURI := os.Getenv("NEO4J_ENTERPRISE_URI")
	if neoURI == "" {
		t.Skip("set NEO4J_ENTERPRISE_URI to run the privilege introspection differential")
	}
	neoUser, neoPassword := os.Getenv("NEO4J_ENTERPRISE_USER"), os.Getenv("NEO4J_ENTERPRISE_PASSWORD")
	if neoUser == "" {
		neoUser = "neo4j"
	}
	if neoPassword == "" {
		neoPassword = "password"
	}
	neoDriver, err := neo4j.NewDriver(neoURI, neo4j.BasicAuth(neoUser, neoPassword, ""))
	if err != nil {
		t.Fatalf("connect Neo4j Enterprise oracle: %v", err)
	}
	t.Cleanup(func() { _ = neoDriver.Close() })
	if err := neoDriver.VerifyConnectivity(); err != nil {
		t.Fatalf("verify Neo4j Enterprise oracle: %v", err)
	}

	database, err := db.OpenSingleFile(filepath.Join(t.TempDir(), "privilege-introspection.gqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	server := NewServerWithAuth(database, "GrafQLite 1.0", "neo4j", "password")
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = listener.Close() })
	localURI := fmt.Sprintf("bolt://127.0.0.1:%d", listener.Addr().(*net.TCPAddr).Port)
	localDriver, err := neo4j.NewDriver(localURI, neo4j.BasicAuth("neo4j", "password", ""))
	if err != nil {
		t.Fatalf("connect local single-file Bolt endpoint: %v", err)
	}
	t.Cleanup(func() { _ = localDriver.Close() })
	if err := localDriver.VerifyConnectivity(); err != nil {
		t.Fatalf("verify local single-file endpoint: %v", err)
	}

	suffix := fmt.Sprintf("%x", time.Now().UnixNano())
	role, user := "property_view_"+suffix, "property_viewer_"+suffix
	label, relationshipType := "IntrospectionNode"+suffix, "IntrospectionRel"+suffix
	runID := "introspection-" + suffix
	run := func(driver neo4j.Driver, database, statement string) error {
		t.Helper()
		session := driver.NewSession(neo4j.SessionConfig{DatabaseName: database})
		defer session.Close()
		result, err := session.Run(statement, nil)
		if err == nil {
			_, err = result.Consume()
		}
		return err
	}
	query := func(driver neo4j.Driver, database, statement string) ([][]any, error) {
		t.Helper()
		session := driver.NewSession(neo4j.SessionConfig{DatabaseName: database})
		defer session.Close()
		result, err := session.Run(statement, map[string]any{"runId": runID})
		if err != nil {
			return nil, err
		}
		var rows [][]any
		for result.Next() {
			rows = append(rows, append([]any(nil), result.Record().Values...))
		}
		return rows, result.Err()
	}

	for _, endpoint := range []struct {
		driver          neo4j.Driver
		dataDB, adminDB string
	}{{neoDriver, "neo4j", "system"}, {localDriver, "neo4j", "neo4j"}} {
		driver, dataDB, adminDB := endpoint.driver, endpoint.dataDB, endpoint.adminDB
		t.Cleanup(func() {
			_ = run(driver, dataDB, fmt.Sprintf("MATCH (n:`%s` {runId: '%s'}) DETACH DELETE n", label, runID))
			_ = run(driver, adminDB, "DROP USER `"+user+"` IF EXISTS")
			_ = run(driver, adminDB, "DROP ROLE `"+role+"` IF EXISTS")
		})
		for _, statement := range []string{
			"CREATE ROLE `" + role + "`",
			"CREATE USER `" + user + "` SET PASSWORD 'introspection-secret' CHANGE NOT REQUIRED",
			"GRANT ROLE `" + role + "` TO `" + user + "`",
			"GRANT ACCESS ON DATABASE `" + dataDB + "` TO `" + role + "`",
			fmt.Sprintf("GRANT TRAVERSE ON GRAPH * NODES `%s` TO `%s`", label, role),
			fmt.Sprintf("GRANT READ {name, classification, runId} ON GRAPH * NODES `%s` TO `%s`", label, role),
			fmt.Sprintf("GRANT TRAVERSE ON GRAPH * RELATIONSHIPS `%s` TO `%s`", relationshipType, role),
			fmt.Sprintf("GRANT READ {visible} ON GRAPH * RELATIONSHIPS `%s` TO `%s`", relationshipType, role),
		} {
			if err := run(driver, adminDB, statement); err != nil {
				t.Fatalf("%s admin %q: %v", adminDB, statement, err)
			}
		}
		seed := fmt.Sprintf(
			"CREATE (n:`%s` {runId: '%s', name: 'Ada', classification: 'public', secret: 'hidden'}) "+
				"CREATE (n)-[:`%s` {visible: 'public', secret: 'hidden'}]->(n)",
			label, runID, relationshipType,
		)
		if err := run(driver, dataDB, seed); err != nil {
			t.Fatalf("%s seed: %v", adminDB, err)
		}
	}
	neoUserDriver, err := neo4j.NewDriver(neoURI, neo4j.BasicAuth(user, "introspection-secret", ""))
	if err != nil {
		t.Fatalf("connect Neo4j privilege user: %v", err)
	}
	t.Cleanup(func() { _ = neoUserDriver.Close() })
	localUserDriver, err := neo4j.NewDriver(localURI, neo4j.BasicAuth(user, "introspection-secret", ""))
	if err != nil {
		t.Fatalf("connect GrafQLite privilege user: %v", err)
	}
	t.Cleanup(func() { _ = localUserDriver.Close() })

	queries := []struct {
		name, statement string
		want            [][]any
	}{
		{
			name: "node keys()/properties() honor selectors",
			statement: fmt.Sprintf("MATCH (n:`%s` {runId: $runId, name: 'Ada'}) "+
				"RETURN keys(n), properties(n)", label),
			want: [][]any{{[]any{"classification", "name", "runId"}, map[string]any{
				"classification": "public", "name": "Ada", "runId": runID,
			}}},
		},
		{
			name: "node properties() remain filtered in collect and comprehension",
			statement: fmt.Sprintf("MATCH (n:`%s` {runId: $runId, name: 'Ada'}) "+
				"RETURN collect(properties(n)), [item IN [n] | properties(item)]", label),
			want: [][]any{{
				[]any{map[string]any{"classification": "public", "name": "Ada", "runId": runID}},
				[]any{map[string]any{"classification": "public", "name": "Ada", "runId": runID}},
			}},
		},
		{
			name: "relationship keys()/properties() honor selectors",
			statement: fmt.Sprintf("MATCH (n:`%s` {runId: $runId, name: 'Ada'})-[r:`%s`]->(n) "+
				"RETURN keys(r), properties(r)", label, relationshipType),
			want: [][]any{{[]any{"visible"}, map[string]any{"visible": "public"}}},
		},
		{
			name: "relationship properties() remain filtered in collect and comprehension",
			statement: fmt.Sprintf("MATCH (n:`%s` {runId: $runId, name: 'Ada'})-[r:`%s`]->(n) "+
				"RETURN collect(properties(r)), [item IN [r] | properties(item)]", label, relationshipType),
			want: [][]any{{[]any{map[string]any{"visible": "public"}}, []any{map[string]any{"visible": "public"}}}},
		},
	}
	for _, test := range queries {
		neoRows, neoErr := query(neoUserDriver, "neo4j", test.statement)
		localRows, localErr := query(localUserDriver, "neo4j", test.statement)
		if neoErr != nil || localErr != nil {
			t.Errorf("%s errors: Neo4j=%v GrafQLite=%v", test.name, neoErr, localErr)
			continue
		}
		want := canonicalPrivilegeIntrospectionRows(test.want)
		neoRows = canonicalPrivilegeIntrospectionRows(neoRows)
		localRows = canonicalPrivilegeIntrospectionRows(localRows)
		if !reflect.DeepEqual(neoRows, want) || !reflect.DeepEqual(localRows, neoRows) {
			t.Errorf("%s rows: want=%#v Neo4j=%#v GrafQLite=%#v", test.name, want, neoRows, localRows)
			continue
		}
		t.Logf("PASS %s", test.name)
	}
}

func canonicalPrivilegeIntrospectionRows(rows [][]any) [][]any {
	canonical := make([][]any, len(rows))
	for rowIndex, row := range rows {
		canonical[rowIndex] = append([]any(nil), row...)
		for valueIndex, value := range canonical[rowIndex] {
			if keys, ok := value.([]any); ok {
				names := make([]string, 0, len(keys))
				for _, key := range keys {
					if name, ok := key.(string); ok {
						names = append(names, name)
					}
				}
				sort.Strings(names)
				canonical[rowIndex][valueIndex] = names
			}
		}
	}
	return canonical
}
