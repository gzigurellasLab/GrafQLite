// transaction_batch_size_parity compares expression restrictions and scalar
// batch-size evaluation against Neo4j over Bolt. GrafQLite always uses one
// temporary standalone .gqlite file.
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

type outcome struct {
	rows [][]any
	code string
	err  error
}

func main() {
	uri := envOr("NEO4J_URI", "bolt://127.0.0.1:17688")
	user := envOr("NEO4J_USER", "neo4j")
	password := envOr("NEO4J_PASSWORD", "password")
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	tempDir, err := os.MkdirTemp("", "gqlite-batch-size-")
	check("create temporary directory: %v", err)
	defer os.RemoveAll(tempDir)
	database, err := db.OpenSingleFile(filepath.Join(tempDir, "batch-size.gqlite"))
	check("open standalone GrafQLite file: %v", err)
	defer database.Close()
	server := boltserver.NewServerWithAuth(database, "GrafQLite 1.0", "neo4j", password)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	check("listen for GrafQLite Bolt: %v", err)
	defer listener.Close()
	go func() { _ = server.Serve(listener) }()

	neoDriver, err := neo4j.NewDriverWithContext(uri, neo4j.BasicAuth(user, password, ""))
	check("connect to Neo4j: %v", err)
	defer neoDriver.Close(ctx)
	databaseName := "gqlite-batch-size-" + strings.ReplaceAll(uuid.NewString(), "-", "")[:12]
	system := neoDriver.NewSession(ctx, neo4j.SessionConfig{DatabaseName: "system", AccessMode: neo4j.AccessModeWrite})
	created, err := system.Run(ctx, "CREATE DATABASE `"+databaseName+"` WAIT", nil)
	if err == nil {
		_, err = created.Consume(ctx)
	}
	check("create isolated Neo4j database: %v", err)
	defer func() {
		if dropErr := dropDatabase(ctx, neoDriver, databaseName); dropErr != nil {
			fmt.Fprintf(os.Stderr, "cleanup DROP DATABASE %s: %v\n", databaseName, dropErr)
		}
	}()
	check("close Neo4j system session: %v", system.Close(ctx))

	localDriver, err := neo4j.NewDriverWithContext("bolt://"+listener.Addr().String(), neo4j.BasicAuth("neo4j", password, ""))
	check("connect to GrafQLite Bolt: %v", err)
	defer localDriver.Close(ctx)

	fixture := "CREATE (:BatchSizeProbe {age: 1}), (:BatchSizeProbe {age: 2}), " +
		"(:BatchSizeProbe)-[:BatchSizeRel {key: 1}]->(:BatchSizeProbe)"
	for _, engine := range []struct {
		name     string
		driver   neo4j.DriverWithContext
		database string
	}{{"Neo4j", neoDriver, databaseName}, {"GrafQLite", localDriver, ""}} {
		if result := run(ctx, engine.driver, engine.database, fixture, nil); result.err != nil {
			panic(fmt.Sprintf("%s fixture: %v", engine.name, result.err))
		}
	}

	cases := []struct {
		name   string
		query  string
		valid  bool
		params map[string]any
	}{
		{"node variable is forbidden", "MATCH (n:BatchSizeProbe) CALL { RETURN 1 AS value } IN TRANSACTIONS OF n ROWS RETURN value", false, nil},
		{"node property is forbidden", "MATCH (n:BatchSizeProbe) CALL { RETURN 1 AS value } IN TRANSACTIONS OF n.age ROWS RETURN value", false, nil},
		{"relationship property is forbidden", "MATCH ()-[r:BatchSizeRel]->() CALL { RETURN 1 AS value } IN TRANSACTIONS OF r.key ROWS RETURN value", false, nil},
		{"constant scalar expression is allowed", "UNWIND [1, 2] AS batchSize CALL { RETURN 1 AS value } IN TRANSACTIONS OF 1 + 1 ROWS RETURN batchSize, value ORDER BY batchSize", true, nil},
		{"parameter expression is allowed", "UNWIND [1, 2] AS batchSize CALL { RETURN 1 AS value } IN TRANSACTIONS OF $batchSize + 1 ROWS RETURN batchSize, value ORDER BY batchSize", true, map[string]any{"batchSize": int64(1)}},
		{"comprehension-local variable is allowed", "MATCH (n:BatchSizeProbe) CALL { RETURN 1 AS value } IN TRANSACTIONS OF size([n IN [1, 2] | n]) ROWS RETURN value", true, nil},
		{"retry duration outer variable is forbidden", "UNWIND [1] AS retryFor CALL { RETURN 1 AS value } IN TRANSACTIONS ON ERROR RETRY FOR retryFor SECONDS RETURN value", false, nil},
		{"retry duration parameter is allowed", "UNWIND [1] AS row CALL { RETURN 1 AS value } IN TRANSACTIONS ON ERROR RETRY FOR $retryFor SECONDS RETURN row, value", true, map[string]any{"retryFor": int64(1)}},
		{"legacy retry duration outer variable is forbidden", "UNWIND [1] AS retryFor CALL { RETURN 1 AS value } IN TRANSACTIONS ON ERROR RETRY retryFor SECONDS RETURN value", false, nil},
	}
	for _, test := range cases {
		neo := run(ctx, neoDriver, databaseName, test.query, test.params)
		gql := run(ctx, localDriver, "", test.query, test.params)
		if test.valid {
			if neo.err != nil || gql.err != nil || !reflect.DeepEqual(neo.rows, gql.rows) {
				panic(fmt.Sprintf("%s differs: Neo4j rows=%#v err=%v; GrafQLite rows=%#v err=%v", test.name, neo.rows, neo.err, gql.rows, gql.err))
			}
		} else if neo.err == nil || gql.err == nil {
			panic(fmt.Sprintf("%s: expected rejection from both engines; Neo4j err=%v, GrafQLite err=%v", test.name, neo.err, gql.err))
		} else if neo.code != gql.code {
			panic(fmt.Sprintf("%s error code differs: Neo4j=%q GrafQLite=%q (errors: %v / %v)", test.name, neo.code, gql.code, neo.err, gql.err))
		}
		fmt.Printf("PASS %s\n", test.name)
	}
	probe := "BatchCommitProbe_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:12]
	noReturnQuery := fmt.Sprintf(
		"UNWIND [1, 2, 3] AS value CALL (value) { CREATE (:%s {value: value}) } "+
			"IN TRANSACTIONS OF 1 ROW RETURN value ORDER BY value", probe)
	for _, engine := range []struct {
		name     string
		driver   neo4j.DriverWithContext
		database string
	}{{"Neo4j", neoDriver, databaseName}, {"GrafQLite", localDriver, ""}} {
		result := run(ctx, engine.driver, engine.database, noReturnQuery, nil)
		if result.err != nil || !reflect.DeepEqual(result.rows, [][]any{{int64(1)}, {int64(2)}, {int64(3)}}) {
			panic(fmt.Sprintf("%s no-RETURN transactional CALL rows=%#v err=%v", engine.name, result.rows, result.err))
		}
		count := run(ctx, engine.driver, engine.database, fmt.Sprintf("MATCH (n:%s) RETURN count(n)", probe), nil)
		if count.err != nil || !reflect.DeepEqual(count.rows, [][]any{{int64(3)}}) {
			panic(fmt.Sprintf("%s no-RETURN batch commit count=%#v err=%v", engine.name, count.rows, count.err))
		}
	}
	fmt.Println("PASS no-RETURN transactional CALL preserves outer rows and commits every batch")

	failingProbe := "BatchFailureProbe_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:12]
	failingQuery := fmt.Sprintf(
		"UNWIND [1, 0, 2] AS value CALL (value) { CREATE (:%s {value: value}) "+
			"RETURN 1 / value AS quotient } IN TRANSACTIONS OF 1 ROW RETURN quotient", failingProbe)
	for _, engine := range []struct {
		name     string
		driver   neo4j.DriverWithContext
		database string
	}{{"Neo4j", neoDriver, databaseName}, {"GrafQLite", localDriver, ""}} {
		result := run(ctx, engine.driver, engine.database, failingQuery, nil)
		if result.err == nil {
			panic(fmt.Sprintf("%s later-batch failure unexpectedly succeeded: %#v", engine.name, result.rows))
		}
		count := run(ctx, engine.driver, engine.database, fmt.Sprintf("MATCH (n:%s) RETURN count(n)", failingProbe), nil)
		if count.err != nil || !reflect.DeepEqual(count.rows, [][]any{{int64(1)}}) {
			panic(fmt.Sprintf("%s committed-prefix count=%#v after failure %v", engine.name, count.rows, result.err))
		}
	}
	fmt.Println("PASS later batch failure preserves only the independently committed prefix")
	fmt.Println("TRANSACTION BATCH-SIZE DIFFERENTIAL: PASS (GrafQLite OpenSingleFile)")
}

func run(ctx context.Context, driver neo4j.DriverWithContext, databaseName, query string, params map[string]any) outcome {
	session := driver.NewSession(ctx, neo4j.SessionConfig{DatabaseName: databaseName, AccessMode: neo4j.AccessModeWrite})
	defer session.Close(ctx)
	result, err := session.Run(ctx, query, params)
	if err == nil {
		var records []*neo4j.Record
		records, err = result.Collect(ctx)
		if err == nil {
			keys, keysErr := result.Keys()
			if keysErr != nil {
				return outcome{err: keysErr}
			}
			values := make([][]any, len(records))
			for index, record := range records {
				values[index] = make([]any, len(keys))
				for column, key := range keys {
					values[index][column], _ = record.Get(key)
				}
			}
			return outcome{rows: values}
		}
	}
	var neoError *neo4j.Neo4jError
	if errors.As(err, &neoError) {
		return outcome{code: neoError.Code, err: err}
	}
	return outcome{err: err}
}

func dropDatabase(ctx context.Context, driver neo4j.DriverWithContext, name string) error {
	session := driver.NewSession(ctx, neo4j.SessionConfig{DatabaseName: "system", AccessMode: neo4j.AccessModeWrite})
	defer session.Close(ctx)
	result, err := session.Run(ctx, "DROP DATABASE `"+name+"` IF EXISTS WAIT", nil)
	if err != nil {
		return err
	}
	_, err = result.Consume(ctx)
	return err
}

func envOr(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}

func check(format string, err error) {
	if err != nil {
		panic(fmt.Sprintf(format, err))
	}
}
