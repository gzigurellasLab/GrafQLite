// Command auth_rule_parity compares auth-rule authorization over direct Bolt.
// It deliberately uses uniquely named roles/users/rules and removes them on exit.
package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"strings"
	"time"

	"github.com/neo4j/neo4j-go-driver/v5/neo4j"
)

type outcome struct {
	rows []string
	err  error
}

func main() {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	neoURI := env("NEO4J_URI", "bolt://127.0.0.1:17688")
	gqlURI := env("GQL_URI", "bolt://127.0.0.1:17689")
	neoPassword := env("NEO4J_PASSWORD", "password")
	gqlPassword := env("GQL_PASSWORD", "password")
	neo, err := neo4j.NewDriverWithContext(neoURI, neo4j.BasicAuth(env("NEO4J_USER", "neo4j"), neoPassword, ""))
	check(err)
	defer neo.Close(ctx)
	gql, err := neo4j.NewDriverWithContext(gqlURI, neo4j.BasicAuth(env("GQL_USER", "neo4j"), gqlPassword, ""))
	check(err)
	defer gql.Close(ctx)
	check(neo.VerifyConnectivity(ctx))
	check(gql.VerifyConnectivity(ctx))

	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	role, user, rule := "auth_parity_"+suffix, "auth_user_"+suffix, "auth_rule_"+suffix
	password := "Auth-" + suffix + "-A1!"
	defer cleanup(ctx, neo, "system", role, user, rule)
	defer cleanup(ctx, gql, "system", role, user, rule)

	for _, target := range []struct {
		driver   neo4j.DriverWithContext
		database string
	}{{neo, env("NEO4J_DATA_DATABASE", "neo4j")}, {gql, env("GQL_DATABASE", "gql")}} {
		adminExec(ctx, target.driver, "system", "CREATE ROLE `"+role+"`")
		adminExec(ctx, target.driver, "system", "CREATE USER `"+user+"` SET PASSWORD '"+password+"' CHANGE NOT REQUIRED")
		adminExec(ctx, target.driver, "system", "GRANT ACCESS ON DATABASE `"+target.database+"` TO `"+role+"`")
		adminExec(ctx, target.driver, "system", "GRANT ROLE `"+role+"` TO `"+user+"`")
	}
	neoUser, err := neo4j.NewDriverWithContext(neoURI, neo4j.BasicAuth(user, password, ""))
	check(err)
	defer neoUser.Close(ctx)
	gqlUser, err := neo4j.NewDriverWithContext(gqlURI, neo4j.BasicAuth(user, password, ""))
	check(err)
	defer gqlUser.Close(ctx)
	check(neoUser.VerifyConnectivity(ctx))
	check(gqlUser.VerifyConnectivity(ctx))

	compare := func(name, query string, wantSuccess bool) {
		a := run(ctx, neoUser, "system", query)
		b := run(ctx, gqlUser, "system", query)
		if (a.err == nil) != wantSuccess || (b.err == nil) != wantSuccess {
			log.Fatalf("FAIL %s: want success=%t; Neo4j=%v GrafQLite=%v", name, wantSuccess, a.err, b.err)
		}
		if !wantSuccess && errorCode(a.err) != errorCode(b.err) {
			log.Fatalf("FAIL %s: error code Neo4j=%s GrafQLite=%s (%v / %v)", name, errorCode(a.err), errorCode(b.err), a.err, b.err)
		}
		fmt.Printf("PASS %s\n", name)
	}
	grant := func(command string) {
		for _, driver := range []neo4j.DriverWithContext{neo, gql} {
			adminExec(ctx, driver, "system", command+" ON DBMS TO `"+role+"`")
		}
	}
	revoke := func(command string) {
		for _, driver := range []neo4j.DriverWithContext{neo, gql} {
			adminExec(ctx, driver, "system", "REVOKE GRANT "+command+" ON DBMS FROM `"+role+"`")
		}
	}
	compare("CREATE AUTH RULE denied without privilege", "CREATE AUTH RULE `"+rule+"` SET CONDITION true", false)
	grant("GRANT CREATE AUTH RULE")
	compare("CREATE AUTH RULE allowed after grant", "CREATE AUTH RULE `"+rule+"` SET CONDITION true", true)
	compare("CREATE OR REPLACE requires DROP AUTH RULE", "CREATE OR REPLACE AUTH RULE `"+rule+"` SET CONDITION false", false)
	grant("GRANT DROP AUTH RULE")
	compare("CREATE OR REPLACE allowed with both privileges", "CREATE OR REPLACE AUTH RULE `"+rule+"` SET CONDITION false", true)
	compare("ALTER AUTH RULE denied without privilege", "ALTER AUTH RULE `"+rule+"` SET ENABLED false", false)
	grant("GRANT ALTER AUTH RULE")
	compare("ALTER AUTH RULE allowed after grant", "ALTER AUTH RULE `"+rule+"` SET ENABLED false", true)
	compare("SHOW AUTH RULES denied without privilege", "SHOW AUTH RULES YIELD name WHERE name = '"+rule+"' RETURN name", false)
	grant("GRANT SHOW AUTH RULE")
	show := run(ctx, neoUser, "system", "SHOW AUTH RULES YIELD name WHERE name = '"+rule+"' RETURN name")
	showGQL := run(ctx, gqlUser, "system", "SHOW AUTH RULES YIELD name WHERE name = '"+rule+"' RETURN name")
	if show.err != nil || showGQL.err != nil || strings.Join(show.rows, "\n") != strings.Join(showGQL.rows, "\n") {
		log.Fatalf("FAIL SHOW AUTH RULES rows: Neo4j=%v/%v GrafQLite=%v/%v", show.rows, show.err, showGQL.rows, showGQL.err)
	}
	fmt.Println("PASS SHOW AUTH RULES rows match")
	compare("RENAME AUTH RULE denied without privilege", "RENAME AUTH RULE `"+rule+"` TO `"+rule+"_renamed`", false)
	grant("GRANT RENAME AUTH RULE")
	compare("RENAME AUTH RULE allowed after grant", "RENAME AUTH RULE `"+rule+"` TO `"+rule+"_renamed`", true)
	revoke("DROP AUTH RULE")
	compare("DROP AUTH RULE denied after revoke", "DROP AUTH RULE `"+rule+"_renamed`", false)
	grant("GRANT DROP AUTH RULE")
	compare("DROP AUTH RULE allowed after grant", "DROP AUTH RULE `"+rule+"_renamed`", true)
	fmt.Println("AUTH RULE BOLT DIFFERENTIAL: PASS")
}

func run(ctx context.Context, driver neo4j.DriverWithContext, database, query string) outcome {
	session := driver.NewSession(ctx, neo4j.SessionConfig{DatabaseName: database})
	defer session.Close(ctx)
	result, err := session.Run(ctx, query, nil)
	if err != nil {
		return outcome{err: err}
	}
	rows := make([]string, 0)
	for result.Next(ctx) {
		rows = append(rows, fmt.Sprint(result.Record().Values...))
	}
	if err := result.Err(); err != nil {
		return outcome{err: err}
	}
	return outcome{rows: rows}
}

func adminExec(ctx context.Context, driver neo4j.DriverWithContext, database, query string) {
	if got := run(ctx, driver, database, query); got.err != nil {
		log.Fatalf("setup/cleanup %q failed: %v", query, got.err)
	}
}

func cleanup(ctx context.Context, driver neo4j.DriverWithContext, database, role, user, rule string) {
	for _, query := range []string{
		"DROP AUTH RULE `" + rule + "_renamed` IF EXISTS",
		"DROP AUTH RULE `" + rule + "` IF EXISTS",
		"DROP USER `" + user + "` IF EXISTS",
		"DROP ROLE `" + role + "` IF EXISTS",
	} {
		_ = run(ctx, driver, database, query)
	}
}

func errorCode(err error) string {
	if err == nil {
		return ""
	}
	if neoErr, ok := err.(*neo4j.Neo4jError); ok {
		return neoErr.Code
	}
	return fmt.Sprintf("%T", err)
}

func env(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}

func check(err error) {
	if err != nil {
		log.Fatal(err)
	}
}
