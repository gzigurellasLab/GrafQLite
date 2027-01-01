package boltserver

import (
	"fmt"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
)

// The manual: rolesExecution has the roles permitted to execute a procedure,
// and is null without the privilege SHOW ROLE.
func TestRolesThatExecuteProceduresAndFunctions(t *testing.T) {
	t.Cleanup(cypher.ResetProcedures)
	t.Cleanup(func() { cypher.UnregisterUserFunction("test.twice") })
	cypher.RegisterFn(&cypher.Procedure{
		Name: "test.restricted", RolesExecution: []string{"editor"}, RolesBoostedExecution: []string{"publisher"},
		Fn: func(*cypher.Tx, []any) ([][]any, error) { return nil, nil },
	})
	if err := cypher.RegisterUserFunction("test.twice", "", "", "", 1, 1, nil, func([]any) (any, error) { return nil, nil }); err != nil {
		t.Fatal(err)
	}
	server, run := roleServer(t)
	for _, command := range []string{
		"CREATE ROLE clerk", "CREATE ROLE boss", "GRANT ROLE clerk TO ann",
		"GRANT EXECUTE PROCEDURE db.labels ON DBMS TO clerk",
		"GRANT EXECUTE PROCEDURE dbms.listConfig, db.labels ON DBMS TO boss",
		"GRANT EXECUTE BOOSTED PROCEDURE dbms.listConfig, db.labels, db.info ON DBMS TO boss",
		"GRANT EXECUTE USER DEFINED FUNCTION test.* ON DBMS TO boss",
	} {
		run(command)
	}
	check := func(query, want string) {
		t.Helper()
		if got := fmt.Sprint(run(query)); got != want {
			t.Errorf("%s:\n got %s\nwant %s", query, got, want)
		}
	}
	procedure := " YIELD name, rolesExecution AS e, rolesBoostedExecution AS b WHERE name = "
	check("SHOW PROCEDURES"+procedure+"'db.labels' RETURN e, b", "[[PUBLIC admin boss clerk] [admin boss]]")
	check("SHOW PROCEDURES"+procedure+"'db.info' RETURN e, b", "[[PUBLIC admin] [admin]]")
	check("SHOW PROCEDURES"+procedure+"'dbms.listConfig' RETURN e, b", "[[admin boss] [admin boss]]")
	check("SHOW PROCEDURES"+procedure+"'test.restricted' RETURN e, b", "[[editor] []]")
	check("SHOW FUNCTIONS"+procedure+"'test.twice' RETURN e, b", "[[PUBLIC admin boss] [admin]]")
	check("SHOW FUNCTIONS"+procedure+"'abs' RETURN e, b", "[<nil> <nil>]")
	check("CYPHER 25 SHOW CURRENT USER YIELD user SHOW PROCEDURES"+procedure+"'db.info' RETURN user, e", "[neo4j [PUBLIC admin]]")
	check("ann> SHOW PROCEDURES"+procedure+"'db.labels' RETURN e, b", "[<nil> <nil>]")
	run("GRANT SHOW ROLE ON DBMS TO reader")
	check("ann> SHOW PROCEDURES"+procedure+"'db.info' RETURN e, b", "[[PUBLIC admin] [admin]]")

	// EXECUTABLE follows the same privileges as CALL.
	names := " YIELD name WHERE name IN ['abs', 'db.info', 'db.labels', 'dbms.listConfig', 'test.restricted', 'test.twice'] RETURN name ORDER BY name"
	check("SHOW PROCEDURES EXECUTABLE"+names, "[db.info db.labels dbms.listConfig]")
	check("SHOW PROCEDURES EXECUTABLE BY ann"+names, "[db.info db.labels]")
	check("SHOW PROCEDURES EXECUTABLE BY bob"+names, "[db.info db.labels test.restricted]")
	check("ann> SHOW PROCEDURES EXECUTABLE BY CURRENT USER"+names, "[db.info db.labels]")
	run("DENY EXECUTE PROCEDURE db.labels ON DBMS TO clerk")
	check("SHOW PROCEDURES EXECUTABLE BY ann"+names, "[db.info]")
	run("DENY EXECUTE PROCEDURE db.info ON DBMS TO PUBLIC")
	check("SHOW PROCEDURES EXECUTABLE BY `bob`"+names, "[db.labels test.restricted]")
	check("SHOW PROCEDURES"+procedure+"'db.info' RETURN e, b", "[[] []]")
	check("SHOW FUNCTIONS EXECUTABLE BY ann"+names, "[abs test.twice]")
	run("DENY EXECUTE USER DEFINED FUNCTION * ON DBMS TO clerk")
	check("SHOW USER DEFINED FUNCTIONS EXECUTABLE BY ann"+names, "[]")
	check("SHOW FUNCTIONS EXECUTABLE BY ann"+names, "[abs]")
	_ = server
}
