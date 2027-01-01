package boltserver

import (
	"fmt"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
)

func TestAnnotatedCommands(t *testing.T) {
	server, run := roleServer(t)
	for _, query := range []string{
		"@Note('setup') CREATE (:Person {name: 'Ann'})",
		"@Note('setup') CREATE INDEX names FOR (p:Person) ON (p.name)",
		"@Note() @Note() CREATE USER eve SET PASSWORD 'password' CHANGE NOT REQUIRED",
		"/* x */ @Note('@Note() DROP') GRANT ROLE reader TO eve",
	} {
		run(query)
	}
	for query, want := range map[string]string{
		"@Note() SHOW INDEXES YIELD name WHERE name = 'names' @Note() RETURN name": "[names]",
		"@Note() SHOW USERS YIELD user, roles WHERE user = 'eve'":                  "[eve [reader PUBLIC]]",
		"ann> @Note() MATCH (p) RETURN p.name":                                     "[Ann]",
		"ann> @Note() SHOW CURRENT USER YIELD user":                                "[ann]",
	} {
		if got := fmt.Sprint(run(query)); got != want {
			t.Errorf("%s: got %s, want %s", query, got, want)
		}
	}
	reader := &connState{principal: "ann", roles: []string{"reader"}}
	for _, query := range []string{"@Note() CREATE (:Person)", "@Note() MATCH (p) @Note() DETACH DELETE p", "@Note() DROP USER eve"} {
		if err := tryWrite(server, reader, query, cypher.Params{}); err == nil {
			t.Errorf("a reader may run %s", query)
		}
	}
}
