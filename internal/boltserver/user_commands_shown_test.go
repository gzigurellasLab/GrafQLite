package boltserver

import (
	"fmt"
	"regexp"
	"testing"
)

func TestShownUserCommands(t *testing.T) {
	server, run := roleServer(t)
	for _, command := range []string{
		"CREATE USER new SET PASSWORD 'password'",
		"CREATE USER `it's_me` SET STATUS SUSPENDED SET HOME DATABASE neo4j SET AUTH 'oidc1' {SET ID 'it\\'s \\\\ me'} SET TAGS ['a', 'b\\'s']",
		"CREATE USER both SET AUTH 'oidc1' {SET ID 'both'} SET AUTH 'native' {SET PASSWORD 'password' SET PASSWORD CHANGE NOT REQUIRED}",
	} {
		run(command)
	}
	const native = "SET AUTH PROVIDER 'native' { SET ENCRYPTED PASSWORD 'gql2,…' "
	want := map[string]string{
		"new":     "CREATE USER new " + native + "}",
		"it's_me": "CREATE USER `it's_me` SET STATUS SUSPENDED SET HOME DATABASE neo4j SET AUTH PROVIDER 'oidc1' { SET ID 'it\\'s \\\\ me' } SET TAGS ['a', 'b\\'s']",
		"both":    "CREATE USER both " + native + "SET PASSWORD CHANGE NOT REQUIRED } SET AUTH PROVIDER 'oidc1' { SET ID 'both' }",
	}
	admin := &connState{principal: "neo4j", roles: []string{"admin"}}
	shown, err := server.showUsersAsCommands(true, false)
	if err != nil {
		t.Fatal(err)
	}
	password := regexp.MustCompile(`'gql2,[^']*'`)
	for _, row := range shown.Rows {
		command, name := row[0].(string), row[1].(string)
		if want[name] == "" {
			continue
		}
		if text := password.ReplaceAllString(command, "'gql2,…'"); text != want[name] {
			t.Errorf("%s:\n%s; want\n%s", name, text, want[name])
		}
		before, _ := server.lookupUser(name)
		for _, query := range []string{"DROP USER `" + name + "`", command} {
			if _, _, err := server.executeAdminQueryWithParams(admin, query, nil); err != nil {
				t.Fatalf("%s: %v", query, err)
			}
		}
		if after, _ := server.lookupUser(name); fmt.Sprint(after) != fmt.Sprint(before) {
			t.Errorf("%s is %+v after the command, was %+v", name, after, before)
		}
	}
	for query, columns := range map[string]string{
		"SHOW USERS YIELD *":                       "[user roles passwordChangeRequired suspended home tags]",
		"SHOW USERS WITH AUTH YIELD *":             "[user roles passwordChangeRequired suspended home provider auth tags]",
		"SHOW USERS AS COMMANDS YIELD *":           "[command user roles tags]",
		"SHOW USERS WITH AUTH AS COMMANDS YIELD *": "[command user roles provider auth tags]",
	} {
		result, _, err := server.executeAdminQueryWithParams(admin, query, nil)
		if err != nil || fmt.Sprint(result.Columns) != columns {
			t.Errorf("%s: %v (%v); want %s", query, result.Columns, err, columns)
		}
	}
}

// Every user has the role PUBLIC.
func TestShownRolesOfUsers(t *testing.T) {
	_, run := roleServer(t)
	run("CREATE USER new SET PASSWORD 'password'")
	run("GRANT SHOW USER METADATA ON DBMS TO PUBLIC")
	run("GRANT ROLE admin TO bob")
	for query, want := range map[string]string{
		"SHOW USERS YIELD user, roles WHERE user = 'new' RETURN roles":             "[PUBLIC]",
		"SHOW USERS YIELD user, roles WHERE user = 'ann' RETURN roles":             "[reader PUBLIC]",
		"SHOW USERS YIELD user, roles WHERE user = 'bob' RETURN roles":             "[admin editor PUBLIC]",
		"SHOW USERS AS COMMANDS YIELD user, roles WHERE user = 'ann' RETURN roles": "[reader PUBLIC]",
		"SHOW USERS YIELD user, roles WHERE 'PUBLIC' IN roles RETURN count(*)":     "4",
		"ann> SHOW CURRENT USER YIELD roles":                                       "[reader PUBLIC]",
		"bob> SHOW CURRENT USER YIELD roles":                                       "[admin editor PUBLIC]",
	} {
		if rows := run(query); len(rows) != 1 || rows[0] != want {
			t.Errorf("%s: %v; want %s", query, rows, want)
		}
	}
}
