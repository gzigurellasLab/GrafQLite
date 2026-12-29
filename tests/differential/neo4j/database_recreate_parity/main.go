// database_recreate_parity compares dbms.recreateDatabase(clearData:true)
// over Bolt against Neo4j while GrafQLite uses its optional file-per-database
// manager backed by native single-file stores.
package main

import (
	"context"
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
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() error {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	uri := env("NEO4J_URI", "bolt://127.0.0.1:17688")
	user, password := env("NEO4J_USER", "neo4j"), env("NEO4J_PASSWORD", "password")
	neoDriver, err := neo4j.NewDriverWithContext(uri, neo4j.BasicAuth(user, password, ""))
	if err != nil {
		return err
	}
	defer neoDriver.Close(ctx)
	if err := neoDriver.VerifyConnectivity(ctx); err != nil {
		return fmt.Errorf("connect to Neo4j: %w", err)
	}

	suffix := strings.ReplaceAll(uuid.NewString(), "-", "")[:12]
	neoDatabase := "gqlite-recreate-" + suffix
	neoSystem := neoDriver.NewSession(ctx, neo4j.SessionConfig{DatabaseName: "system", AccessMode: neo4j.AccessModeWrite})
	created, err := neoSystem.Run(ctx, "CREATE DATABASE `"+neoDatabase+"` WAIT", nil)
	if err == nil {
		_, err = created.Consume(ctx)
	}
	if err != nil {
		_ = neoSystem.Close(ctx)
		return fmt.Errorf("create isolated Neo4j database: %w", err)
	}
	defer func() {
		result, dropErr := neoSystem.Run(ctx, "DROP DATABASE `"+neoDatabase+"` WAIT", nil)
		if dropErr == nil {
			_, dropErr = result.Consume(ctx)
		}
		if dropErr != nil {
			fmt.Fprintf(os.Stderr, "cleanup DROP DATABASE %s: %v\n", neoDatabase, dropErr)
		}
		_ = neoSystem.Close(ctx)
	}()

	root, err := os.MkdirTemp("", "gqlite-database-recreate-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(root)
	manager, err := db.OpenManager(filepath.Join(root, "catalog"))
	if err != nil {
		return err
	}
	defer manager.Close()
	localDatabase := "recreate_" + suffix
	if err := manager.Create(localDatabase); err != nil {
		return err
	}
	server := boltserver.NewServerWithManager(manager, "GrafQLite differential")
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	defer listener.Close()
	go func() { _ = server.Serve(listener) }()
	gqlDriver, err := neo4j.NewDriverWithContext("bolt://"+listener.Addr().String(), neo4j.BasicAuth("neo4j", "password", ""))
	if err != nil {
		return err
	}
	defer gqlDriver.Close(ctx)

	label, index := "RecreateParity_"+suffix, "recreate_parity_"+suffix
	fixture := fmt.Sprintf("CREATE (:%s {value: 23})", label)
	indexDDL := fmt.Sprintf("CREATE RANGE INDEX %s FOR (n:%s) ON (n.value)", index, label)
	if err := consume(ctx, neoDriver, neoDatabase, fixture); err != nil {
		return fmt.Errorf("seed Neo4j graph: %w", err)
	}
	if err := consume(ctx, neoDriver, neoDatabase, indexDDL); err != nil {
		return fmt.Errorf("create Neo4j index: %w", err)
	}
	if err := consume(ctx, gqlDriver, localDatabase, fixture); err != nil {
		return fmt.Errorf("seed GrafQLite graph: %w", err)
	}
	if err := consume(ctx, gqlDriver, localDatabase, indexDDL); err != nil {
		return fmt.Errorf("create GrafQLite index: %w", err)
	}

	// Neo4j administration procedures run from system; GrafQLite routes the
	// same DBMS operation through its optional manager context.
	if err := compareCall(ctx, neoDriver, "system", gqlDriver, "gql",
		"CALL dbms.recreateDatabase($database, {clearData: true})",
		map[string]any{"database": neoDatabase}, map[string]any{"database": localDatabase}); err != nil {
		return fmt.Errorf("clearData recreation result: %w", err)
	}
	if err := waitForDatabaseOnline(ctx, neoDriver, neoDatabase); err != nil {
		return fmt.Errorf("wait for recreated Neo4j database: %w", err)
	}
	for _, target := range []struct {
		name   string
		driver neo4j.DriverWithContext
		db     string
	}{{"Neo4j", neoDriver, neoDatabase}, {"GrafQLite", gqlDriver, localDatabase}} {
		count, err := scalarInt(ctx, target.driver, target.db, "MATCH (n:`"+label+"`) RETURN count(n) AS value")
		if err != nil || count != 0 {
			return fmt.Errorf("%s recreated node count=%d err=%v, want 0", target.name, count, err)
		}
		indexPresent, err := hasIndex(ctx, target.driver, target.db, index)
		if err != nil || indexPresent {
			return fmt.Errorf("%s recreated index present=%v err=%v, want false", target.name, indexPresent, err)
		}
	}
	for _, target := range []struct {
		name   string
		driver neo4j.DriverWithContext
		db     string
	}{{"Neo4j", neoDriver, neoDatabase}, {"GrafQLite", gqlDriver, localDatabase}} {
		if err := consume(ctx, target.driver, target.db, fixture); err != nil {
			return fmt.Errorf("reseed %s graph before invalid-option case: %w", target.name, err)
		}
		if err := consume(ctx, target.driver, target.db, indexDDL); err != nil {
			return fmt.Errorf("recreate %s index before invalid-option case: %w", target.name, err)
		}
	}
	failingQuery := "CALL dbms.recreateDatabase($database, {clearData: true}) RETURN 1 / 0"
	if err := compareCall(ctx, neoDriver, "system", gqlDriver, "gql", failingQuery,
		map[string]any{"database": neoDatabase}, map[string]any{"database": localDatabase}); err != nil {
		return fmt.Errorf("recreate followed by a failing caller query: %w", err)
	}
	for _, target := range []struct {
		name   string
		driver neo4j.DriverWithContext
		db     string
	}{{"Neo4j", neoDriver, neoDatabase}, {"GrafQLite", gqlDriver, localDatabase}} {
		count, err := scalarInt(ctx, target.driver, target.db, "MATCH (n:`"+label+"`) RETURN count(n) AS value")
		if err != nil || count != 1 {
			return fmt.Errorf("failed caller query changed %s graph: count=%d err=%v, want the original node retained", target.name, count, err)
		}
		indexPresent, err := hasIndex(ctx, target.driver, target.db, index)
		if err != nil || !indexPresent {
			return fmt.Errorf("failed caller query changed %s schema: index present=%v err=%v, want the original index retained", target.name, indexPresent, err)
		}
	}
	for _, tc := range []struct {
		name  string
		query string
		neoDB string
		gqlDB string
		neo   map[string]any
		gql   map[string]any
	}{
		{
			name:  "clearData false rejected",
			query: "CALL dbms.recreateDatabase($database, {clearData: false})",
			neoDB: "system", gqlDB: "gql",
			neo: map[string]any{"database": neoDatabase}, gql: map[string]any{"database": localDatabase},
		},
		{
			name:  "missing target rejected",
			query: "CALL dbms.recreateDatabase($database, {clearData: true})",
			neoDB: "system", gqlDB: "gql",
			neo: map[string]any{"database": "missing_" + suffix}, gql: map[string]any{"database": "missing_" + suffix},
		},
	} {
		if err := compareCall(ctx, neoDriver, tc.neoDB, gqlDriver, tc.gqlDB, tc.query, tc.neo, tc.gql); err != nil {
			return fmt.Errorf("%s: %w", tc.name, err)
		}
	}
	for _, target := range []struct {
		name   string
		driver neo4j.DriverWithContext
		db     string
	}{{"Neo4j", neoDriver, neoDatabase}, {"GrafQLite", gqlDriver, localDatabase}} {
		count, err := scalarInt(ctx, target.driver, target.db, "MATCH (n:`"+label+"`) RETURN count(n) AS value")
		if err != nil || count != 1 {
			return fmt.Errorf("invalid recreate request changed %s graph: count=%d err=%v, want one retained node", target.name, count, err)
		}
		indexPresent, err := hasIndex(ctx, target.driver, target.db, index)
		if err != nil || !indexPresent {
			return fmt.Errorf("invalid recreate request changed %s schema: index present=%v err=%v, want retained index", target.name, indexPresent, err)
		}
	}
	fmt.Println("DATABASE RECREATE BOLT DIFFERENTIAL: PASS (result shape, clear-data effects, caller failure rollback, invalid clearData option, and missing target)")
	return nil
}

type callOutcome struct {
	columns []string
	rows    [][]any
	code    string
	status  string
	detail  string
}

func compareCall(ctx context.Context, neoDriver neo4j.DriverWithContext, neoDatabase string, gqlDriver neo4j.DriverWithContext, gqlDatabase, query string, neoParams, gqlParams map[string]any) error {
	neo := runCall(ctx, neoDriver, neoDatabase, query, neoParams)
	gql := runCall(ctx, gqlDriver, gqlDatabase, query, gqlParams)
	if neo.code != gql.code || neo.status != gql.status || !reflect.DeepEqual(neo.columns, gql.columns) || !reflect.DeepEqual(neo.rows, gql.rows) {
		return fmt.Errorf("outcome mismatch\n Neo4j: %#v\n GrafQLite: %#v", neo, gql)
	}
	neoTarget, _ := neoParams["database"].(string)
	gqlTarget, _ := gqlParams["database"].(string)
	if neo.code != "" && normalizeErrorDetail(neo.detail, neoTarget) != normalizeErrorDetail(gql.detail, gqlTarget) {
		return fmt.Errorf("error detail mismatch\n Neo4j: %s\n GrafQLite: %s", neo.detail, gql.detail)
	}
	return nil
}

func normalizeErrorDetail(detail, database string) string {
	if database == "" {
		return detail
	}
	return strings.ReplaceAll(detail, database, "<database>")
}

func runCall(ctx context.Context, driver neo4j.DriverWithContext, database, query string, params map[string]any) callOutcome {
	session := driver.NewSession(ctx, neo4j.SessionConfig{DatabaseName: database, AccessMode: neo4j.AccessModeWrite})
	defer session.Close(ctx)
	result, err := session.Run(ctx, query, params)
	if err != nil {
		return callError(err)
	}
	columns, err := result.Keys()
	if err != nil {
		return callError(err)
	}
	out := callOutcome{columns: append([]string(nil), columns...)}
	for result.Next(ctx) {
		out.rows = append(out.rows, append([]any(nil), result.Record().Values...))
	}
	if err := result.Err(); err != nil {
		return callError(err)
	}
	return out
}

func callError(err error) callOutcome {
	out := callOutcome{detail: err.Error()}
	if neoErr, ok := err.(*neo4j.Neo4jError); ok {
		out.code, out.status = neoErr.Code, neoErr.GqlStatus
	}
	return out
}

func consume(ctx context.Context, driver neo4j.DriverWithContext, database, query string, params ...map[string]any) error {
	var parameters map[string]any
	if len(params) > 0 {
		parameters = params[0]
	}
	session := driver.NewSession(ctx, neo4j.SessionConfig{DatabaseName: database, AccessMode: neo4j.AccessModeWrite})
	defer session.Close(ctx)
	result, err := session.Run(ctx, query, parameters)
	if err != nil {
		return err
	}
	_, err = result.Consume(ctx)
	return err
}

func scalarInt(ctx context.Context, driver neo4j.DriverWithContext, database, query string, params ...map[string]any) (int64, error) {
	var parameters map[string]any
	if len(params) > 0 {
		parameters = params[0]
	}
	session := driver.NewSession(ctx, neo4j.SessionConfig{DatabaseName: database, AccessMode: neo4j.AccessModeRead})
	defer session.Close(ctx)
	result, err := session.Run(ctx, query, parameters)
	if err != nil {
		return 0, err
	}
	if !result.Next(ctx) {
		return 0, result.Err()
	}
	value, ok := result.Record().Get("value")
	count, valid := value.(int64)
	if !ok || !valid {
		return 0, fmt.Errorf("query returned non-integer count %T", value)
	}
	return count, result.Err()
}

func hasIndex(ctx context.Context, driver neo4j.DriverWithContext, database, index string) (bool, error) {
	session := driver.NewSession(ctx, neo4j.SessionConfig{DatabaseName: database, AccessMode: neo4j.AccessModeRead})
	defer session.Close(ctx)
	result, err := session.Run(ctx, "SHOW INDEXES YIELD name RETURN name", nil)
	if err != nil {
		return false, err
	}
	for result.Next(ctx) {
		if name, ok := result.Record().Get("name"); ok && name == index {
			return true, nil
		}
	}
	return false, result.Err()
}

func waitForDatabaseOnline(ctx context.Context, driver neo4j.DriverWithContext, database string) error {
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	var lastStatus string
	for {
		session := driver.NewSession(ctx, neo4j.SessionConfig{DatabaseName: "system", AccessMode: neo4j.AccessModeRead})
		result, err := session.Run(ctx,
			"SHOW DATABASES YIELD name, currentStatus WHERE name = $database RETURN currentStatus",
			map[string]any{"database": database},
		)
		if err == nil && result.Next(ctx) {
			if status, ok := result.Record().Get("currentStatus"); ok {
				lastStatus = fmt.Sprint(status)
			}
			err = result.Err()
			if err == nil && strings.EqualFold(fmt.Sprint(lastStatus), "online") {
				_ = session.Close(ctx)
				return nil
			}
		} else if err == nil {
			err = result.Err()
		}
		closeErr := session.Close(ctx)
		if err != nil {
			lastStatus = err.Error()
		} else if closeErr != nil {
			lastStatus = closeErr.Error()
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("database %q did not become online (last status %q): %w", database, lastStatus, ctx.Err())
		case <-ticker.C:
		}
	}
}

func env(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}
