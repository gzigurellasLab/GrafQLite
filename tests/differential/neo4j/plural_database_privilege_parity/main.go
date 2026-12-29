// plural_database_privilege_parity compares plural database-scope privilege
// selectors over Bolt against Neo4j. Both sides use disposable databases;
// GrafQLite stores each database as an independent native file.
package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/gzigurellasLab/GrafQLite/internal/boltserver"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
	"github.com/neo4j/neo4j-go-driver/v5/neo4j"
)

func main() {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	neoURI := env("NEO4J_URI", "bolt://127.0.0.1:17688")
	neoUser, neoPassword := env("NEO4J_USER", "neo4j"), env("NEO4J_PASSWORD", "password")
	const gqlPassword = "password"
	suffix := strings.ReplaceAll(uuid.NewString(), "-", "")[:12]
	neoDBs := []string{"gqlite-priv-a-" + suffix, "gqlite-priv-b-" + suffix, "gqlite-priv-x-" + suffix}
	role, user := "gqlite_priv_role_"+suffix, "gqlite_priv_user_"+suffix
	label := "GQLitePluralPrivilege_" + suffix
	relType := "GQLitePluralPrivilegeRel_" + suffix

	neo, err := neo4j.NewDriverWithContext(neoURI, neo4j.BasicAuth(neoUser, neoPassword, ""))
	check("connect Neo4j: %v", err)
	defer neo.Close(ctx)
	if staleSuffix := os.Getenv("CLEANUP_SUFFIX"); staleSuffix != "" {
		cleanupNeo4j(ctx, neo, []string{"gqlite-priv-a-" + staleSuffix, "gqlite-priv-b-" + staleSuffix, "gqlite-priv-x-" + staleSuffix}, "gqlite_priv_role_"+staleSuffix, "gqlite_priv_user_"+staleSuffix)
		fmt.Printf("CLEANUP ONLY: completed for exact probe suffix %s\n", staleSuffix)
		return
	}
	if staleSuffix := os.Getenv("INSPECT_SUFFIX"); staleSuffix != "" {
		inspectNeo4jFixtures(ctx, neo, []string{"gqlite-priv-a-" + staleSuffix, "gqlite-priv-b-" + staleSuffix, "gqlite-priv-x-" + staleSuffix}, "gqlite_priv_role_"+staleSuffix, "gqlite_priv_user_"+staleSuffix)
		return
	}
	defer cleanupNeo4j(ctx, neo, neoDBs, role, user)

	tempDir, err := os.MkdirTemp("", "gqlite-plural-db-privilege-")
	check("create temp directory: %v", err)
	defer os.RemoveAll(tempDir)
	manager, err := db.OpenManager(filepath.Join(tempDir, "catalog"))
	check("open GrafQLite file manager: %v", err)
	defer manager.Close()
	gqlDBs := []string{"gqlite-priv-a-" + suffix, "gqlite-priv-b-" + suffix, "gqlite-priv-x-" + suffix}
	for _, name := range gqlDBs {
		check("create GrafQLite database %s: %v", name, manager.Create(name))
		_, err := manager.QueryParams(name, "CREATE (n:`"+label+"` {target: $target})-[:`"+relType+"`]->(n)", map[string]any{"target": name})
		check("seed GrafQLite database %s: %v", name, err)
	}
	server := boltserver.NewServerWithManagerUsers(manager, "GrafQLite 1.0", map[string]boltserver.User{
		"admin": {Password: gqlPassword, Roles: []string{"admin"}},
		"alice": {Password: gqlPassword, Roles: []string{role}},
	})
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	check("listen for GrafQLite Bolt: %v", err)
	defer listener.Close()
	go func() { _ = server.Serve(listener) }()
	gqlURI := fmt.Sprintf("bolt://%s", listener.Addr().String())
	gql, err := neo4j.NewDriverWithContext(gqlURI, neo4j.BasicAuth("admin", gqlPassword, ""))
	check("connect admin to GrafQLite: %v", err)
	defer gql.Close(ctx)
	neoAdmin, err := neo4j.NewDriverWithContext(neoURI, neo4j.BasicAuth(neoUser, neoPassword, ""))
	check("open Neo4j admin driver: %v", err)
	defer neoAdmin.Close(ctx)

	for _, database := range neoDBs {
		admin(ctx, neo, "system", "CREATE DATABASE `"+database+"` WAIT")
		_, err := run(ctx, neo, database, "CREATE (n:`"+label+"` {target: $target})-[:`"+relType+"`]->(n)", map[string]any{"target": database})
		check("seed Neo4j database %s: %v", database, err)
	}
	admin(ctx, neo, "system", "CREATE ROLE `"+role+"`")
	admin(ctx, neo, "system", "CREATE USER `"+user+"` SET PASSWORD '"+gqlPassword+"' CHANGE NOT REQUIRED")
	admin(ctx, neo, "system", "GRANT ROLE `"+role+"` TO `"+user+"`")
	neoAlice, err := neo4j.NewDriverWithContext(neoURI, neo4j.BasicAuth(user, gqlPassword, ""))
	check("connect as Neo4j test user: %v", err)
	defer neoAlice.Close(ctx)
	gqlAlice, err := neo4j.NewDriverWithContext(gqlURI, neo4j.BasicAuth("alice", gqlPassword, ""))
	check("connect as GrafQLite test user: %v", err)
	defer gqlAlice.Close(ctx)

	localAdmin := gql.NewSession(ctx, neo4j.SessionConfig{DatabaseName: "gql"})
	defer localAdmin.Close(ctx)
	for _, command := range []string{
		"CREATE ROLE `" + role + "`",
		"GRANT ACCESS ON DATABASES `" + gqlDBs[0] + "`, `" + gqlDBs[1] + "` TO `" + role + "`",
		"GRANT MATCH ON GRAPHS `" + gqlDBs[0] + "`, `" + gqlDBs[1] + "` NODES `" + label + "` TO `" + role + "`",
		"GRANT MATCH {*} ON GRAPHS `" + gqlDBs[0] + "`, `" + gqlDBs[1] + "` RELATIONSHIPS `" + relType + "` TO `" + role + "`",
	} {
		consumeCommand(ctx, localAdmin, command)
	}
	for _, command := range []string{
		"GRANT ACCESS ON DATABASES `" + neoDBs[0] + "`, `" + neoDBs[1] + "` TO `" + role + "`",
		"GRANT MATCH {*} ON GRAPHS `" + neoDBs[0] + "`, `" + neoDBs[1] + "` NODES `" + label + "` TO `" + role + "`",
		"GRANT MATCH {*} ON GRAPHS `" + neoDBs[0] + "`, `" + neoDBs[1] + "` RELATIONSHIPS `" + relType + "` TO `" + role + "`",
	} {
		admin(ctx, neoAdmin, "system", command)
	}

	for index := range 2 {
		neoRows, neoErr := run(ctx, neoAlice, neoDBs[0], "USE `"+neoDBs[index]+"` MATCH (n:`"+label+"`) RETURN n.target", nil)
		gqlRows, gqlErr := run(ctx, gqlAlice, "gql", "USE `"+gqlDBs[index]+"` MATCH (n:`"+label+"`) RETURN n.target", nil)
		if neoErr != nil || gqlErr != nil {
			panic(fmt.Sprintf("listed database %s query errors: Neo4j=%v GrafQLite=%v", neoDBs[index], neoErr, gqlErr))
		}
		if !reflect.DeepEqual(neoRows, gqlRows) {
			panic(fmt.Sprintf("listed database %s rows differ: Neo4j=%v GrafQLite=%v", neoDBs[index], neoRows, gqlRows))
		}
		fmt.Printf("PASS plural ACCESS + MATCH on %s: %v\n", neoDBs[index], neoRows)
	}
	// A plural graph grant must retain each graph selector after canonical
	// parsing. An exact DENY on one member overrides the plural MATCH grant
	// only for that graph, and REVOKE DENY restores visibility without
	// disturbing the other selected graph.
	neoScopedDeny := "DENY TRAVERSE ON GRAPH `" + neoDBs[1] + "` NODES `" + label + "` TO `" + role + "`"
	gqlScopedDeny := "DENY TRAVERSE ON GRAPH `" + gqlDBs[1] + "` NODES `" + label + "` TO `" + role + "`"
	admin(ctx, neoAdmin, "system", neoScopedDeny)
	consumeCommand(ctx, localAdmin, gqlScopedDeny)
	for index := range 2 {
		neoRows, neoErr := run(ctx, neoAlice, neoDBs[0], "USE `"+neoDBs[index]+"` MATCH (n:`"+label+"`) RETURN n.target", nil)
		gqlRows, gqlErr := run(ctx, gqlAlice, "gql", "USE `"+gqlDBs[index]+"` MATCH (n:`"+label+"`) RETURN n.target", nil)
		if neoErr != nil || gqlErr != nil {
			panic(fmt.Sprintf("plural graph scoped DENY query errors on %s: Neo4j=%v GrafQLite=%v", neoDBs[index], neoErr, gqlErr))
		}
		if !reflect.DeepEqual(neoRows, gqlRows) {
			panic(fmt.Sprintf("plural graph scoped DENY rows differ on %s: Neo4j=%v GrafQLite=%v", neoDBs[index], neoRows, gqlRows))
		}
		if index == 0 && len(neoRows) != 1 || index == 1 && len(neoRows) != 0 {
			panic(fmt.Sprintf("plural graph scoped DENY affected the wrong graph %s: %v", neoDBs[index], neoRows))
		}
		fmt.Printf("PASS plural graph grant + scoped DENY on %s: %v\n", neoDBs[index], neoRows)
	}
	admin(ctx, neoAdmin, "system", "REVOKE DENY TRAVERSE ON GRAPH `"+neoDBs[1]+"` NODES `"+label+"` FROM `"+role+"`")
	consumeCommand(ctx, localAdmin, "REVOKE DENY TRAVERSE ON GRAPH `"+gqlDBs[1]+"` NODES `"+label+"` FROM `"+role+"`")
	neoRestored, neoErr := run(ctx, neoAlice, neoDBs[1], "USE `"+neoDBs[1]+"` MATCH (n:`"+label+"`) RETURN n.target", nil)
	gqlRestored, gqlErr := run(ctx, gqlAlice, "gql", "USE `"+gqlDBs[1]+"` MATCH (n:`"+label+"`) RETURN n.target", nil)
	if neoErr != nil || gqlErr != nil || !reflect.DeepEqual(neoRestored, gqlRestored) || len(neoRestored) != 1 {
		panic(fmt.Sprintf("plural graph visibility after REVOKE DENY differs: Neo4j=%v err=%v GrafQLite=%v err=%v", neoRestored, neoErr, gqlRestored, gqlErr))
	}
	fmt.Printf("PASS plural graph scoped visibility after REVOKE DENY: %v\n", neoRestored)
	neoRelDeny := "DENY TRAVERSE ON GRAPH `" + neoDBs[1] + "` RELATIONSHIPS `" + relType + "` TO `" + role + "`"
	gqlRelDeny := "DENY TRAVERSE ON GRAPH `" + gqlDBs[1] + "` RELATIONSHIPS `" + relType + "` TO `" + role + "`"
	admin(ctx, neoAdmin, "system", neoRelDeny)
	consumeCommand(ctx, localAdmin, gqlRelDeny)
	for index := range 2 {
		queryNeo := "USE `" + neoDBs[index] + "` MATCH ()-[r:`" + relType + "`]->() RETURN type(r)"
		queryGQL := "USE `" + gqlDBs[index] + "` MATCH ()-[r:`" + relType + "`]->() RETURN type(r)"
		neoRows, neoErr := run(ctx, neoAlice, neoDBs[0], queryNeo, nil)
		gqlRows, gqlErr := run(ctx, gqlAlice, "gql", queryGQL, nil)
		if neoErr != nil || gqlErr != nil || !reflect.DeepEqual(neoRows, gqlRows) {
			panic(fmt.Sprintf("plural relationship scoped DENY differs on %s: Neo4j=%v err=%v GrafQLite=%v err=%v", neoDBs[index], neoRows, neoErr, gqlRows, gqlErr))
		}
		if index == 0 && len(neoRows) != 1 || index == 1 && len(neoRows) != 0 {
			panic(fmt.Sprintf("plural relationship scoped DENY affected the wrong graph %s: %v", neoDBs[index], neoRows))
		}
		fmt.Printf("PASS plural relationship grant + scoped DENY on %s: %v\n", neoDBs[index], neoRows)
	}
	admin(ctx, neoAdmin, "system", "REVOKE DENY TRAVERSE ON GRAPH `"+neoDBs[1]+"` RELATIONSHIPS `"+relType+"` FROM `"+role+"`")
	consumeCommand(ctx, localAdmin, "REVOKE DENY TRAVERSE ON GRAPH `"+gqlDBs[1]+"` RELATIONSHIPS `"+relType+"` FROM `"+role+"`")
	neoRelRestored, neoErr := run(ctx, neoAlice, neoDBs[1], "USE `"+neoDBs[1]+"` MATCH ()-[r:`"+relType+"`]->() RETURN type(r)", nil)
	gqlRelRestored, gqlErr := run(ctx, gqlAlice, "gql", "USE `"+gqlDBs[1]+"` MATCH ()-[r:`"+relType+"`]->() RETURN type(r)", nil)
	if neoErr != nil || gqlErr != nil || !reflect.DeepEqual(neoRelRestored, gqlRelRestored) || len(neoRelRestored) != 1 {
		panic(fmt.Sprintf("plural relationship visibility after REVOKE DENY differs: Neo4j=%v err=%v GrafQLite=%v err=%v", neoRelRestored, neoErr, gqlRelRestored, gqlErr))
	}
	fmt.Printf("PASS plural relationship visibility after REVOKE DENY: %v\n", neoRelRestored)
	neoDenied := errorCode(runError(ctx, neoAlice, neoDBs[2], "USE `"+neoDBs[2]+"` RETURN 1"))
	gqlDenied := errorCode(runError(ctx, gqlAlice, "gql", "USE `"+gqlDBs[2]+"` RETURN 1"))
	compareDenied("unlisted database", neoDenied, gqlDenied)

	admin(ctx, neoAdmin, "system", "DENY ACCESS ON DATABASE `"+neoDBs[1]+"` TO `"+role+"`")
	consumeCommand(ctx, localAdmin, "DENY ACCESS ON DATABASE `"+gqlDBs[1]+"` TO `"+role+"`")
	neoDenied = errorCode(runError(ctx, neoAlice, neoDBs[1], "USE `"+neoDBs[1]+"` RETURN 1"))
	gqlDenied = errorCode(runError(ctx, gqlAlice, "gql", "USE `"+gqlDBs[1]+"` RETURN 1"))
	compareDenied("DENY over plural grant", neoDenied, gqlDenied)
	admin(ctx, neoAdmin, "system", "REVOKE DENY ACCESS ON DATABASE `"+neoDBs[1]+"` FROM `"+role+"`")
	consumeCommand(ctx, localAdmin, "REVOKE DENY ACCESS ON DATABASE `"+gqlDBs[1]+"` FROM `"+role+"`")
	for _, pair := range []struct {
		driver neo4j.DriverWithContext
		db     string
	}{{neoAlice, neoDBs[1]}, {gqlAlice, gqlDBs[1]}} {
		rows, err := run(ctx, pair.driver, pair.db, "USE `"+pair.db+"` RETURN 1", nil)
		check("access after REVOKE DENY on %s: %v", pair.db, err)
		if !reflect.DeepEqual(rows, [][]any{{int64(1)}}) {
			panic(fmt.Sprintf("unexpected rows after REVOKE DENY on %s: %v", pair.db, rows))
		}
	}
	fmt.Println("PLURAL DATABASE PRIVILEGE DIFFERENTIAL: PASS")
}

func cleanupNeo4j(ctx context.Context, driver neo4j.DriverWithContext, databases []string, role, user string) {
	for _, command := range []string{
		"DROP USER `" + user + "` IF EXISTS",
		"DROP ROLE `" + role + "` IF EXISTS",
	} {
		admin(ctx, driver, "system", command)
	}
	for _, database := range databases {
		admin(ctx, driver, "system", "DROP DATABASE `"+database+"` IF EXISTS WAIT")
	}
}

func inspectNeo4jFixtures(ctx context.Context, driver neo4j.DriverWithContext, databases []string, role, user string) {
	session := driver.NewSession(ctx, neo4j.SessionConfig{DatabaseName: "system"})
	defer session.Close(ctx)
	for _, probe := range []struct {
		statement string
		field     string
		values    []string
	}{
		{"SHOW DATABASES YIELD name WHERE name IN $names RETURN name ORDER BY name", "name", databases},
		{"SHOW ROLES YIELD role WHERE role = $name RETURN role", "role", []string{role}},
		{"SHOW USERS YIELD user WHERE user = $name RETURN user", "user", []string{user}},
	} {
		params := map[string]any{"names": probe.values, "name": probe.values[0]}
		result, err := session.Run(ctx, probe.statement, params)
		check("inspect exact temporary %s: %v", probe.field, err)
		for result.Next(ctx) {
			fmt.Printf("EXISTING TEMPORARY %s: %v\n", strings.ToUpper(probe.field), result.Record().Values[0])
		}
		check("read temporary %s: %v", probe.field, result.Err())
	}
}

func admin(ctx context.Context, driver neo4j.DriverWithContext, database, statement string) {
	session := driver.NewSession(ctx, neo4j.SessionConfig{DatabaseName: database, AccessMode: neo4j.AccessModeWrite})
	defer session.Close(ctx)
	result, err := session.Run(ctx, statement, nil)
	check("admin command %q: %v", statement, err)
	_, err = result.Consume(ctx)
	check("consume admin command %q: %v", statement, err)
}

func run(ctx context.Context, driver neo4j.DriverWithContext, database, statement string, parameters map[string]any) ([][]any, error) {
	session := driver.NewSession(ctx, neo4j.SessionConfig{DatabaseName: database, AccessMode: neo4j.AccessModeWrite})
	defer session.Close(ctx)
	result, err := session.Run(ctx, statement, parameters)
	if err != nil {
		return nil, err
	}
	var rows [][]any
	for result.Next(ctx) {
		rows = append(rows, result.Record().Values)
	}
	return rows, result.Err()
}

func runError(ctx context.Context, driver neo4j.DriverWithContext, database, statement string) error {
	_, err := run(ctx, driver, database, statement, nil)
	return err
}

func errorCode(err error) string {
	var neoErr *neo4j.Neo4jError
	if errors.As(err, &neoErr) {
		return neoErr.Code
	}
	if err == nil {
		return ""
	}
	return fmt.Sprintf("%T: %v", err, err)
}

func compareDenied(name, neoCode, gqlCode string) {
	if !strings.Contains(neoCode, "Security.Forbidden") || neoCode != gqlCode {
		panic(fmt.Sprintf("%s denial differs: Neo4j=%q GrafQLite=%q", name, neoCode, gqlCode))
	}
	fmt.Printf("PASS %s denial: %s\n", name, neoCode)
}

func consumeCommand(ctx context.Context, session neo4j.SessionWithContext, statement string) {
	result, err := session.Run(ctx, statement, nil)
	check("GrafQLite admin command %q: %v", statement, err)
	_, err = result.Consume(ctx)
	check("consume GrafQLite admin command %q: %v", statement, err)
}

func check(format string, args ...any) {
	for _, arg := range args {
		if err, ok := arg.(error); ok && err != nil {
			panic(fmt.Sprintf(format, args...))
		}
	}
}

func env(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}
