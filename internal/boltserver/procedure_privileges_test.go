package boltserver

import (
	"fmt"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
)

// A procedure that writes needs the same privileges as the clause that writes.
func TestWriteProceduresNeedWritePrivileges(t *testing.T) {
	cypher.ResetProcedures()
	t.Cleanup(cypher.ResetProcedures)
	cypher.RegisterFn(&cypher.Procedure{
		Name: "test.write", Mode: cypher.TxWrite,
		Fn: func(*cypher.Tx, []any) ([][]any, error) { return nil, nil },
	})
	database, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	if _, err := database.Query("CREATE (:T {k: 1, v: [0.5]})-[:R {v: [0.5]}]->(:U)"); err != nil {
		t.Fatal(err)
	}
	server := NewServerWithAuth(database, "test", "neo4j", "password")
	run := func(role, query string) error {
		cs := &connState{principal: "user", roles: []string{role}, database: "neo4j"}
		if role == "admin" {
			cs.principal = "neo4j"
		}
		params := cypher.Params{"name": "Param" + role}
		if err := server.authorizeQueryWithParams(cs, query, params); err != nil {
			return err
		}
		_, err := server.executeQuery(cs, query, params)
		return err
	}
	for _, setup := range []string{
		"CREATE ROLE vectors", "GRANT ACCESS ON DATABASE * TO vectors", "GRANT MATCH {*} ON GRAPH * TO vectors",
		"GRANT SET PROPERTY {v} ON GRAPH * NODES T TO vectors",
		"CREATE ROLE namer", "GRANT ACCESS ON DATABASE * TO namer", "GRANT CREATE NEW NODE LABEL ON DATABASE * TO namer",
	} {
		if err := run("admin", setup); err != nil {
			t.Fatalf("%s: %v", setup, err)
		}
	}
	const (
		setNode   = "MATCH (n:T) CALL db.create.setNodeVectorProperty(n, 'v', [1.0])"
		setNew    = "MATCH (n:T) CALL db.create.setNodeVectorProperty(n, 'fresh', [1.0])"
		setAny    = "MATCH (n:T) CALL db.create.setVectorProperty(n, 'v', [1.0]) YIELD node RETURN node"
		setRel    = "MATCH ()-[r:R]->() CALL db.create.setRelationshipVectorProperty(r, 'v', [1.0])"
		setNested = "MATCH (n:T) CALL (n) { CALL db.create.setNodeVectorProperty(n, 'v', [1.0]) } RETURN n"
		setUse    = "CALL { USE neo4j MATCH (n:T) CALL db.create.setNodeVectorProperty(n, 'v', [1.0]) } RETURN 1"
		custom    = "MATCH (n:T) CALL test.write() RETURN n"
		label     = "CALL db.createLabel('L%s')"
		known     = "CALL db.createLabel('T')"
		labelVar  = "CALL db.createLabel($name)"
		property  = "CALL db.createProperty('p%s')"
		typ       = "CALL db.createRelationshipType('R%s')"
	)
	all := []string{setNode, setNew, setAny, setRel, setNested, setUse, custom, label, known, labelVar, property, typ}
	allowed := map[string][]string{
		"reader":    nil,
		"vectors":   {setNode, setAny, setNested, setUse},
		"namer":     {label, known, labelVar},
		"editor":    {setNode, setAny, setRel, setNested, custom, known}, // setUse: new names cannot be ruled out, so it is refused
		"publisher": all,
		"admin":     all,
	}
	for _, role := range []string{"reader", "vectors", "namer", "editor", "publisher", "admin"} {
		for _, query := range all {
			want := false
			for _, candidate := range allowed[role] {
				want = want || candidate == query
			}
			text := query
			if query == label || query == property || query == typ {
				text = fmt.Sprintf(query, role)
			}
			if err := run(role, text); (err == nil) != want {
				t.Errorf("%s: %s: %v, want allowed = %v", role, text, err, want)
			}
		}
	}
}
