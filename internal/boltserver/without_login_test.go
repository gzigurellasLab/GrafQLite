package boltserver

import (
	"net"
	"path/filepath"
	"strings"
	"testing"

	"github.com/neo4j/neo4j-go-driver/v5/neo4j"

	"github.com/gzigurellasLab/GrafQLite/internal/db"
)

// Whoever can open the socket file may do everything that an administrator may,
// even if PUBLIC may do nothing.
func TestClientsWithoutLogin(t *testing.T) {
	manager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = manager.Close() })
	server := NewServerWithManagerUsers(manager, "test", map[string]User{
		"neo4j": {Password: "password", Roles: []string{"admin"}},
		"ann":   {Password: "password", Roles: []string{"reader"}},
	})
	connect := serveUsers(t, server)
	listener, err := net.Listen("unix", filepath.Join(t.TempDir(), "s"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() { _ = server.ServeWithoutLogin(listener) }()
	for _, login := range []neo4j.AuthToken{neo4j.NoAuth(), neo4j.BasicAuth("ann", "wrong", "")} {
		driver, err := neo4j.NewDriver("bolt+unix://"+listener.Addr().String(), login)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = driver.Close() }()
		for _, query := range []struct{ database, text string }{
			{"system", "DENY ACCESS ON DATABASE * TO PUBLIC"},
			{"system", "DENY EXECUTE PROCEDURE * ON DBMS TO PUBLIC"},
			{"system", "CREATE OR REPLACE USER eve SET PASSWORD 'password' CHANGE NOT REQUIRED"},
			{"system", "ALTER USER neo4j SET PASSWORD 'password2'"},
			{"system", "ALTER USER neo4j SET PASSWORD 'password'"},
			{"system", "CREATE OR REPLACE ROLE guests"},
			{"system", "GRANT ROLE guests TO eve"},
			{"system", "GRANT MATCH {*} ON GRAPH * TO guests"},
			{"system", "REVOKE MATCH {*} ON GRAPH * FROM guests"},
			{"system", "SHOW USERS"},
			{"system", "SHOW ROLES WITH USERS"},
			{"system", "SHOW PRIVILEGES"},
			{"system", "SHOW USER eve PRIVILEGES"},
			{"system", "SHOW USERS YIELD *"},
			{"system", "SHOW USER ann PRIVILEGES AS COMMANDS"},
			{"system", "SHOW DATABASES"},
			{"system", "CREATE OR REPLACE DATABASE films WAIT"},
			{"system", "CREATE OR REPLACE ALIAS movies FOR DATABASE films"},
			{"system", "SHOW ALIASES FOR DATABASE"},
			{"system", "STOP DATABASE films WAIT"},
			{"system", "START DATABASE films WAIT"},
			{"system", "SHOW SERVERS"},
			{"neo4j", "SHOW SETTINGS"},
			{"neo4j", "SHOW TRANSACTIONS"},
			{"neo4j", "SHOW PROCEDURES"},
			{"neo4j", "CALL dbms.listConfig('db.') YIELD name RETURN name LIMIT 1"},
			{"neo4j", "CALL dbms.listConnections() YIELD connectionId RETURN connectionId"},
			{"neo4j", "CALL db.labels() YIELD label RETURN count(*)"},
			{"movies", "MERGE (n:Film {title: 'Heat'}) SET n.seen = true RETURN n"},
			{"movies", "MATCH (n) SET n:Seen WITH n CALL (n) { CREATE (n)-[:SEQUEL]->(:Film) } RETURN n.title"},
			{"movies", "CREATE INDEX titles IF NOT EXISTS FOR (n:Film) ON (n.title)"},
			{"movies", "DROP INDEX titles"},
			{"neo4j", "USE films MATCH (n:Film) DETACH DELETE n"},
			{"neo4j", "UNWIND [1, 2] AS x CALL (x) { CREATE (:Row {x: x}) } IN TRANSACTIONS"},
			{"neo4j", "CALL db.createLabel('Label' + randomUUID())"},
			{"system", "DROP ALIAS movies FOR DATABASE"},
			{"system", "DROP DATABASE films WAIT"},
			{"system", "DROP ROLE guests"},
		} {
			session := driver.NewSession(neo4j.SessionConfig{DatabaseName: query.database})
			result, err := session.Run(query.text, nil)
			if err == nil {
				var rows []*neo4j.Record
				if rows, err = result.Collect(); err == nil && strings.HasPrefix(query.text, "SHOW ") && len(rows) == 0 {
					t.Errorf("%s: no rows", query.text)
				}
			}
			if err != nil {
				t.Errorf("%s: %v", query.text, err)
			}
			_ = session.Close()
			if strings.HasSuffix(query.text, "IN TRANSACTIONS") {
				continue
			}
			session = driver.NewSession(neo4j.SessionConfig{DatabaseName: query.database})
			transaction, err := session.BeginTransaction()
			if err == nil {
				if result, err = transaction.Run(query.text, nil); err == nil {
					_, err = result.Consume()
				}
				_ = transaction.Rollback()
			}
			if err != nil && strings.Contains(err.Error(), "Security") {
				t.Errorf("in a transaction: %s: %v", query.text, err)
			}
			_ = session.Close()
		}
	}
	if err := connect("nobody").VerifyConnectivity(); err == nil {
		t.Error("other clients need no login either")
	}
}
