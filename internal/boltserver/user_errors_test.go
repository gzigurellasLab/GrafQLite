package boltserver

import (
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
)

// The statuses are those of Neo4j 2026.11.
func TestStatusesOfUserErrors(t *testing.T) {
	server, _ := roleServer(t)
	admin := &connState{principal: "neo4j", roles: []string{"admin"}}
	params := cypher.Params{"x": "nope", "number": int64(5)}
	const (
		invalid  = "42001 < "
		nobody   = "42N09 A user with the name `nope` was not found. Verify that the spelling is correct."
		exists   = "42N12 A user with the name `ann` already exists."
		short    = "22N05 Invalid input '***' for password. < 22N85 Expected the string to be at least 8 characters long."
		same     = "22N05 Invalid input '***' for neo4j password. < 22N89 Expected the new password to be different from the old password."
		own      = "42N99 Cannot delete the user record of the current user."
		paramOfX = "42N51 Invalid parameter $`x`."
	)
	for command, want := range map[string]string{
		"CREATE USER ann SET PASSWORD 'password'":                       invalid + exists,
		"RENAME USER bob TO ann":                                        invalid + exists,
		"DROP USER nope":                                                invalid + nobody,
		"DROP USER $x":                                                  invalid + paramOfX + " < " + nobody,
		"ALTER USERS ann, $x ADD TAG 'a'":                               invalid + paramOfX + " < " + nobody,
		"RENAME USER $x TO a":                                           invalid + paramOfX + " < " + nobody,
		"DROP USER neo4j":                                               own,
		"CREATE OR REPLACE USER neo4j SET PASSWORD 'password'":          own,
		"ALTER USER neo4j SET STATUS SUSPENDED":                         "42N98 Cannot modify the user record of the current user.",
		"ALTER USER neo4j SET PASSWORD 'password'":                      same,
		"ALTER CURRENT USER SET PASSWORD FROM 'password' TO 'password'": same,
		"ALTER CURRENT USER SET PASSWORD FROM 'x' TO 'password2'":       "42NFF Access denied, see the security logs for details.",
		"CREATE USER a SET PASSWORD 'p'":                                short,
		"CREATE USER a SET PASSWORD ''":                                 "22NB6 Invalid input. Password is not allowed to be an empty string.",
		"CREATE USER `` SET PASSWORD 'password'":                        "22NB6 Invalid input. Username is not allowed to be an empty string.",
		"CREATE USER `a,b` SET PASSWORD 'password'": "22N05 Invalid input 'a,b' for username. < 22N82 Input 'a,b' contains invalid characters for username. " +
			"Special characters may require that the input is quoted using backticks.",
		"ALTER USER ann REMOVE ALL AUTH":              "42N96 User has no auth provider. Add at least one auth provider for the user or consider suspending them.",
		"CREATE USER a SET ENCRYPTED PASSWORD 'x'":    invalid + "22N04 Invalid input '*' for password format. Expected ''<encryption-version>,<hash>,<salt>''.",
		"CREATE USER $number SET PASSWORD 'password'": "42N51 Invalid parameter $`number`. < 22G03 < 22N27 Invalid input '5' for $`number`. Expected to be STRING.",
		"CREATE USER a SET PASSWORD $number":          "42N51 Invalid parameter $`number`. < 22G03 < 22N27 Invalid input '******' for $`number`. Expected to be STRING.",
	} {
		_, _, err := server.executeAdminQueryWithParams(admin, command, params)
		var got []string
		for status := gqlstatus.Of(err); status != nil; status = status.Cause {
			got = append(got, strings.TrimSpace(status.Code+" "+status.Message))
		}
		if strings.Join(got, " < ") != want {
			t.Errorf("%s:\n got %s\nwant %s\n(%v)", command, strings.Join(got, " < "), want, err)
		}
	}
}
