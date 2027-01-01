package boltserver

import (
	"fmt"
	"regexp"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/db"
)

// The parameters of a privilege have the values that the command gave.
func TestPropertyRuleKeepsItsParameters(t *testing.T) {
	database, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	connect := serveUsers(t, NewServerWithAuth(database, "test", "neo4j", "password"))
	admin := connect("neo4j")
	for _, query := range []string{
		"CREATE (:Doc {level: 'public', title: 'a'}), (:Doc {level: 'secret', title: 'b'})",
		"CREATE USER ann SET PASSWORD 'password' CHANGE NOT REQUIRED",
		"CREATE ROLE r",
		"GRANT ACCESS ON DATABASE * TO `r`",
		"GRANT ROLE r TO ann",
	} {
		runQuery(t, admin, query, nil)
	}
	runQuery(t, admin, "GRANT TRAVERSE ON GRAPH * FOR (n:Doc) WHERE n.level = $level TO `r`", map[string]any{"level": "public"})
	runQuery(t, admin, "GRANT READ {*} ON GRAPH * FOR (n:Doc) WHERE n.level IN $levels TO `r`", map[string]any{"levels": []any{"public"}})
	runQuery(t, admin, "GRANT READ {title} ON GRAPH * FOR (:Doc {level: $level}) TO `r`", map[string]any{"level": "public"})
	all := map[string]any{"level": "secret", "levels": []any{"secret", "public"}}
	for _, params := range []map[string]any{nil, all} {
		records := runQuery(t, connect("ann"), "MATCH (d:Doc) RETURN collect(d.title)", params)
		if got := fmt.Sprint(records[0].Values); got != "[[a]]" {
			t.Errorf("with %v the user reads %s", params, got)
		}
	}
}

func TestPropertyRulesWithUserTags(t *testing.T) {
	database, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	server := NewServerWithAuth(database, "test", "neo4j", "password")
	connect := serveUsers(t, server)
	admin := connect("neo4j")
	for _, query := range []string{
		"UNWIND [[1, 'gold', null], [2, 'red', ['gold', 'red']], [3, null, ['red']], [4, null, 'gold'], [5, null, []]] AS d CREATE (:Doc {id: d[0], level: d[1], levels: d[2]})",
		"CREATE USER ann SET PASSWORD 'password' CHANGE NOT REQUIRED SET TAGS ['gold', 'blue']",
		"CREATE USER bob SET PASSWORD 'password' CHANGE NOT REQUIRED",
		"CREATE ROLE one", "CREATE ROLE many", "CREATE ROLE plugin", "CREATE ROLE list",
		"GRANT ACCESS ON DATABASE * TO one, many, plugin, list",
		"GRANT MATCH {*} ON GRAPH * FOR (n:Doc) WHERE n.level IN abac.native.user_tags() TO one",
		"CYPHER 25 GRANT MATCH {*} ON GRAPH * FOR (n:Doc) WHERE coll.hasAnyOf(abac.native.user_tags(), n.levels) TO many",
		"CYPHER 25 GRANT MATCH {*} ON GRAPH * FOR (n:Doc) WHERE n.level IN abac.plugin.user_tags() TO plugin",
		"CYPHER 25 GRANT MATCH {*} ON GRAPH * FOR (n:Doc) WHERE coll.hasAnyOf(['red', 'x'], n.levels) TO list",
	} {
		runQuery(t, admin, query, nil)
	}
	check := func(user, role, want string) {
		t.Helper()
		runQuery(t, admin, "GRANT ROLE "+role+" TO "+user, nil)
		for _, version := range []string{"5", "25"} {
			records := runQuery(t, connect(user), "CYPHER "+version+" MATCH (d:Doc) WITH d.id AS id ORDER BY id RETURN collect(id)", nil)
			if got := fmt.Sprint(records[0].Values); got != want {
				t.Errorf("%s with role %s reads %s, want %s", user, role, got, want)
			}
		}
		runQuery(t, admin, "REVOKE ROLE "+role+" FROM "+user, nil)
	}
	check("ann", "one", "[[]]") // the provider of tags is not configured
	check("ann", "list", "[[2 3]]")
	if err := server.ConfigureABACAuthorizationProviders("native"); err != nil {
		t.Fatal(err)
	}
	check("ann", "one", "[[1]]")
	check("ann", "many", "[[2]]")
	check("ann", "plugin", "[[]]")
	check("bob", "one", "[[]]")
	check("bob", "many", "[[]]")
	for _, rule := range []string{
		"DENY READ {*} ON GRAPH * FOR (n) WHERE n.level IN abac.native.user_tags() TO one",
		"DENY READ {*} ON GRAPH * FOR (n) WHERE coll.hasAnyOf(n.level, abac.plugin.user_tags()) TO one",
		"GRANT READ {*} ON GRAPH * FOR (n) WHERE NOT n.level IN abac.native.user_tags() TO one",
		"GRANT READ {*} ON GRAPH * FOR (n) WHERE NOT coll.hasAnyOf(n.levels, abac.native.user_tags()) TO one",
		"GRANT READ {*} ON GRAPH * FOR (n) WHERE n.level IN abac.oidc.user_attribute('level') TO one",
		"GRANT READ {*} ON GRAPH * FOR (n) WHERE size(abac.native.user_tags()) = 0 TO one",
	} {
		runForError(t, admin, "", "CYPHER 25 "+rule)
	}
}

func TestStoredFormOfPropertyRules(t *testing.T) {
	driver := administrator(t)
	params := map[string]any{"n": int64(3), "list": []any{"a", "it's"}, "x": 1.0}
	for rule, want := range map[string]string{
		"READ {*} ON GRAPH * FOR (n) WHERE $n < n.level":                                    "n.level > 3",
		"READ {*} ON GRAPH * FOR (n) WHERE n.level IN $list":                                `n.level IN ['a', 'it\'s']`,
		"READ {*} ON GRAPH * FOR (n) WHERE n.level = '$n'":                                  "n.level = '$n'",
		"READ {*} ON GRAPH * FOR (n) WHERE n.level = $x":                                    "n.level = 1.0",
		"READ {*} ON GRAPH * FOR (n) WHERE coll.hasAnyOf($list, n.levels)":                  `coll.hasAnyOf(n.levels, ['a', 'it\'s'])`,
		"READ {*} ON GRAPH * FOR (n) WHERE coll.hasAnyOf(ABAC.native.user_tags(), n.`a b`)": "coll.hasAnyOf(n.`a b`, abac.native.user_tags())",
	} {
		runQuery(t, driver, "CREATE OR REPLACE ROLE r", nil)
		runQuery(t, driver, "CYPHER 25 GRANT "+rule+" TO `r`", params)
		command := runQuery(t, driver, "SHOW ROLE r PRIVILEGES AS COMMANDS", nil)[0].Values[0].(string)
		if _, got, _ := strings.Cut(command, " WHERE "); got != want+" TO `r`" {
			t.Errorf("%s: %s", rule, command)
		}
		runQuery(t, driver, "CYPHER 25 REVOKE GRANT "+rule+" FROM r", params)
		if records := runQuery(t, driver, "SHOW ROLE r PRIVILEGES", nil); len(records) != 0 {
			t.Errorf("%s: not revoked", rule)
		}
	}
	runQuery(t, driver, "GRANT READ {*} ON GRAPH * FOR (n) WHERE n.created > date() TO `r`", nil)
	command := runQuery(t, driver, "SHOW ROLE r PRIVILEGES AS COMMANDS", nil)[0].Values[0].(string)
	if !regexp.MustCompile(`n\.created > date\('\d{4}-\d\d-\d\d'\) TO .r.$`).MatchString(command) {
		t.Errorf("the date is not stored: %s", command)
	}
	runForError(t, driver, "", "GRANT READ {*} ON GRAPH * FOR (n) WHERE n.level = $missing TO `r`")
}

// Earlier versions stored the parameter itself.
func TestStoredParametersGiveNoAccess(t *testing.T) {
	for effect, want := range map[string]string{"GRANT": "false", "DENY": "true"} {
		for _, rule := range []Privilege{
			{Effect: effect, Predicate: "n.level = $level"},
			{Effect: effect, PatternProperties: "level: $level"},
			{Effect: effect, PathPattern: "(n {level: $`my level`})-->()"},
		} {
			if got := rule.ruleFor(nil); got.Predicate != want || got.PatternProperties != "" || got.PathPattern != "" {
				t.Errorf("%+v became %+v", rule, got)
			}
		}
	}
}
