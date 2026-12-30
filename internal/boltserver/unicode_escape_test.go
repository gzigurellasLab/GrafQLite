package boltserver

import (
	"net"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/db"
	"github.com/neo4j/neo4j-go-driver/v5/neo4j"
)

// Commands and privilege checks work on the text of a query, so an escape must
// not hide a part of it from them.
func TestUnicodeEscapesAreDecodedBeforePrivilegeChecks(t *testing.T) {
	database, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	server := NewServerWithUsers(database, "test", map[string]User{
		"root": {Password: "secret", Roles: []string{"admin"}},
		"ada":  {Password: "secret", Roles: []string{"reader"}},
	})
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	go server.Serve(listener)

	run := func(user, query string) ([]*neo4j.Record, error) {
		driver, err := neo4j.NewDriver("bolt://"+listener.Addr().String(), neo4j.BasicAuth(user, "secret", ""))
		if err != nil {
			t.Fatal(err)
		}
		defer driver.Close()
		session := driver.NewSession(neo4j.SessionConfig{})
		defer session.Close()
		result, err := session.Run(query, nil)
		if err != nil {
			return nil, err
		}
		return result.Collect()
	}

	const create = `CREATE \u0052OLE fr\u0065sh`
	if _, err := run("ada", create); !hasNeo4jCode(err, "Neo.ClientError.Security.Forbidden") {
		t.Errorf("reader: got %v, want Forbidden", err)
	}
	if _, err := run("root", create); err != nil {
		t.Errorf("admin: %v", err)
	}
	records, err := run("root", `SHOW ROLES YIELD role WHERE role = 'fr\u0065sh' RETURN role`)
	if err != nil || len(records) != 1 {
		t.Errorf("got %v, %v, want the role fresh", records, err)
	}
	if _, err := run("ada", `RETURN '\u12'`); !hasNeo4jCode(err, "Neo.ClientError.Statement.SyntaxError") {
		t.Errorf("got %v, want SyntaxError", err)
	}
}
