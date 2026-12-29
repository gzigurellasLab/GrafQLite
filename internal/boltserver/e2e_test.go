package boltserver

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	neo4j "github.com/neo4j/neo4j-go-driver/v5/neo4j"

	bolt "github.com/gzigurellasLab/GrafQLite/internal/bolt"
	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// startServer opens a fresh database, starts the Bolt server on an ephemeral localhost
// port, and returns the connectable bolt:// URI plus a cleanup function. It lets us drive a
// real neo4j driver against the in-process server for genuine wire-protocol interop.
func startServer(t *testing.T) (string, func()) {
	t.Helper()
	d, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	srv := NewServer(d, "graphdb 1.0")
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	go srv.Serve(ln)
	cleanup := func() { _ = ln.Close(); d.Close() }
	return fmt.Sprintf("bolt://127.0.0.1:%d", ln.Addr().(*net.TCPAddr).Port), cleanup
}

func TestBoltAgainstSingleFileDatabase(t *testing.T) {
	path := t.TempDir() + "/bolt.gqlite"
	d, err := db.OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	srv := NewServer(d, "graphdb 1.0")
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		_ = d.Close()
		t.Fatal(err)
	}
	go srv.Serve(ln)
	uri := fmt.Sprintf("bolt://127.0.0.1:%d", ln.Addr().(*net.TCPAddr).Port)
	drv := newDriver(t, uri)
	session := drv.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	if _, err := session.Run("CREATE (:SingleFile {ok: true})", nil); err != nil {
		t.Fatalf("single-file Bolt write: %v", err)
	}
	result, err := session.Run("MATCH (n:SingleFile) RETURN n.ok", nil)
	if err != nil {
		t.Fatalf("single-file Bolt read: %v", err)
	}
	records, err := result.Collect()
	if err != nil || len(records) != 1 || records[0].Values[0] != true {
		t.Fatalf("single-file Bolt result=%#v err=%v", records, err)
	}
	nestedUse, err := session.Run(`CYPHER 5 CALL { USE $database RETURN 11 AS value } RETURN value`, map[string]any{"database": "gql"})
	if err != nil {
		t.Fatalf("single-file nested USE over Bolt: %v", err)
	}
	nestedUseRecord, err := nestedUse.Single()
	if err != nil || nestedUseRecord.Values[0] != int64(11) {
		t.Fatalf("single-file nested USE Bolt result=%#v err=%v", nestedUseRecord, err)
	}
	currentUse, err := session.Run(`USE gql RETURN 12 AS value`, nil)
	if err != nil {
		t.Fatalf("single-file USE of its current database over Bolt: %v", err)
	}
	currentUseRecord, err := currentUse.Single()
	if err != nil || currentUseRecord.Values[0] != int64(12) {
		t.Fatalf("single-file USE of current database result=%#v err=%v", currentUseRecord, err)
	}
	wrongTopLevelUse, err := session.Run(`USE another RETURN 1 AS value`, nil)
	if err == nil {
		_, err = wrongTopLevelUse.Consume()
	}
	neo4jErr, ok := err.(*neo4j.Neo4jError)
	if !ok || neo4jErr.Code != "Neo.ClientError.Database.DatabaseNotFound" {
		t.Fatalf("single-file USE of another database error=%v, want DatabaseNotFound", err)
	}
	nestedBatch, err := session.Run(`CYPHER 5 UNWIND [1, 2] AS value
		CALL { USE gql CREATE (:SingleFileNestedUse {value: 1}) RETURN 9 AS written }
		IN TRANSACTIONS OF 1 ROW ON ERROR CONTINUE REPORT STATUS AS status
		RETURN written, status.committed ORDER BY written`, nil)
	if err != nil {
		t.Fatalf("single-file nested USE transactions over Bolt: %v", err)
	}
	nestedBatchRows, err := nestedBatch.Collect()
	wantNestedBatch := [][]any{{int64(9), true}, {int64(9), true}}
	if err != nil || len(nestedBatchRows) != len(wantNestedBatch) {
		t.Fatalf("single-file nested USE batch rows=%#v err=%v", nestedBatchRows, err)
	}
	for index := range wantNestedBatch {
		if !reflect.DeepEqual(nestedBatchRows[index].Values, wantNestedBatch[index]) {
			t.Errorf("single-file nested USE batch row %d=%#v, want %#v", index, nestedBatchRows[index].Values, wantNestedBatch[index])
		}
	}
	wrongNestedUse, err := session.Run(`CYPHER 5 CALL { USE another RETURN 1 AS value } RETURN value`, nil)
	if err == nil {
		_, err = wrongNestedUse.Consume()
	}
	if err == nil {
		t.Fatal("single-file Bolt nested USE routed an unknown database to the current file")
	}
	listWrite, err := session.Run(`CREATE (:BoltNumericList {values: [1, 2.5]})-[:HAS_VALUES {values: [1, 2.5]}]->(:BoltNumericList)`, nil)
	if err != nil {
		t.Fatalf("single-file Bolt mixed-numeric property-list write: %v", err)
	}
	if _, err := listWrite.Consume(); err != nil {
		t.Fatalf("consume single-file Bolt property-list write: %v", err)
	}
	listRead, err := session.Run(`MATCH (n:BoltNumericList)-[r:HAS_VALUES]->() RETURN n.values, r.values`, nil)
	if err != nil {
		t.Fatalf("single-file Bolt property-list read: %v", err)
	}
	listRecords, err := listRead.Collect()
	wantList := []any{float64(1), float64(2.5)}
	if err != nil || len(listRecords) != 1 || !reflect.DeepEqual(listRecords[0].Values, []any{wantList, wantList}) {
		t.Fatalf("single-file Bolt numeric property lists = %#v, err=%v", listRecords, err)
	}
	invalidList, err := session.Run(`CREATE (:BoltInvalidList {values: [1, "two"]})`, nil)
	if err == nil {
		_, err = invalidList.Consume()
	}
	if err == nil {
		t.Fatal("single-file Bolt accepted a heterogeneous property list")
	}
	invalidCount, err := session.Run(`MATCH (n:BoltInvalidList) RETURN count(n)`, nil)
	if err != nil {
		t.Fatalf("count nodes after rejected Bolt property list: %v", err)
	}
	invalidRecords, err := invalidCount.Collect()
	if err != nil || len(invalidRecords) != 1 || invalidRecords[0].Values[0] != int64(0) {
		t.Fatalf("rejected Bolt property list left stored data: %#v, err=%v", invalidRecords, err)
	}
	checkpoint, err := session.Run(`CALL db.checkpoint() YIELD success, message RETURN success, message`, nil)
	if err != nil {
		t.Fatalf("single-file Bolt checkpoint: %v", err)
	}
	checkpointRecord, err := checkpoint.Single()
	if err != nil || !reflect.DeepEqual(checkpointRecord.Values, []any{true, "Checkpoint completed."}) {
		t.Fatalf("single-file Bolt checkpoint result = %#v, err=%v", checkpointRecord, err)
	}
	catalog, err := session.Run("SHOW DATABASES", nil)
	if err != nil {
		t.Fatalf("single-file SHOW DATABASES: %v", err)
	}
	catalogRecords, err := catalog.Collect()
	if err != nil || len(catalogRecords) != 1 || catalogRecords[0].Values[0] != "gql" {
		t.Fatalf("single-file database catalog = %#v, err=%v; want only gql", catalogRecords, err)
	}
	useResult, err := session.Run("USE another RETURN 1", nil)
	if err == nil {
		_, err = useResult.Consume()
	}
	if err == nil {
		t.Fatal("single-file Bolt server silently routed USE another to its only graph")
	}
	for _, query := range []string{
		"CREATE DATABASE bolt_managed_database",
		"CREATE OR REPLACE DATABASE bolt_managed_replacement",
		"CREATE COMPOSITE DATABASE bolt_managed_composite",
	} {
		result, err := session.Run(query, nil)
		if err == nil {
			_, err = result.Consume()
		}
		if err == nil {
			t.Errorf("single-file Bolt server accepted catalog-only command %q", query)
		}
	}
	_ = session.Close()
	_ = drv.Close()
	_ = ln.Close()
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != filepath.Base(path) {
		t.Fatalf("standalone single-file workflow created sidecar/catalog entries: %v", entries)
	}
	reopened, err := db.OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close() //nolint:errcheck
	if err := reopened.CheckIntegrity(); err != nil {
		t.Fatal(err)
	}
	persistedNestedUse, err := reopened.Query(`MATCH (n:SingleFileNestedUse) RETURN n.value ORDER BY n.value`)
	if err != nil || !reflect.DeepEqual(persistedNestedUse.Rows, [][]any{{int64(1)}, {int64(1)}}) {
		t.Fatalf("single-file nested USE commits after reopen = %#v, err=%v", persistedNestedUse, err)
	}
}

func TestBoltDBMSListPoolsUsesStandaloneRuntimeMetrics(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pools.gqlite")
	database, err := db.OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	server := NewServer(database, "GrafQLite test")
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		_ = database.Close()
		t.Fatal(err)
	}
	go server.Serve(listener)
	defer func() {
		_ = listener.Close()
		_ = database.Close()
	}()

	driver := newDriver(t, "bolt://"+listener.Addr().String())
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer session.Close()
	result, err := session.Run("CALL dbms.listPools()", nil)
	if err != nil {
		t.Fatalf("CALL dbms.listPools(): %v", err)
	}
	columns, err := result.Keys()
	if err != nil {
		t.Fatalf("read dbms.listPools columns: %v", err)
	}
	records, err := result.Collect()
	if err != nil {
		t.Fatalf("consume dbms.listPools: %v", err)
	}
	wantColumns := []string{
		"pool", "databaseName", "heapMemoryUsed", "heapMemoryUsedBytes",
		"nativeMemoryUsed", "nativeMemoryUsedBytes", "freeMemory", "freeMemoryBytes",
		"totalPoolMemory", "totalPoolMemoryBytes",
	}
	if !reflect.DeepEqual(columns, wantColumns) || len(records) != 1 {
		t.Fatalf("Bolt listPools shape: columns=%v records=%#v", columns, records)
	}
	if records[0].Values[0] != "Go heap" || records[0].Values[1] != nil ||
		records[0].Values[4] != nil || records[0].Values[5] != nil {
		t.Fatalf("Bolt listPools should identify a process-wide heap and leave unmeasured fields null: %#v", records[0].Values)
	}
}

func TestBoltSingleFileConstraintCreationFailureIsAtomicAcrossReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "constraint-create-failure.gqlite")
	database, err := db.OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	server := NewServer(database, "graphdb 1.0")
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		_ = database.Close()
		t.Fatal(err)
	}
	go server.Serve(listener)
	driver := newDriver(t, fmt.Sprintf("bolt://127.0.0.1:%d", listener.Addr().(*net.TCPAddr).Port))
	active := true
	cleanup := func() {
		if !active {
			return
		}
		active = false
		_ = driver.Close()
		_ = listener.Close()
		_ = database.Close()
	}
	t.Cleanup(cleanup)
	run := func(statement string) error {
		t.Helper()
		session := driver.NewSession(neo4j.SessionConfig{AccessMode: neo4j.AccessModeWrite})
		defer session.Close()
		result, err := session.Run(statement, nil)
		if err == nil {
			_, err = result.Consume()
		}
		return err
	}
	boltRows := func(statement string) [][]any {
		t.Helper()
		session := driver.NewSession(neo4j.SessionConfig{AccessMode: neo4j.AccessModeRead})
		defer session.Close()
		result, err := session.Run(statement, nil)
		if err != nil {
			t.Fatal(err)
		}
		records, err := result.Collect()
		if err != nil {
			t.Fatal(err)
		}
		values := make([][]any, len(records))
		for index, record := range records {
			values[index] = record.Values
		}
		return values
	}
	if err := run(`CREATE (:BoltFileUniqueProbe {key: 'same'}), (:BoltFileUniqueProbe {key: 'same'})`); err != nil {
		t.Fatalf("seed duplicate values over Bolt: %v", err)
	}
	constraintsBefore := boltRows(`SHOW CONSTRAINTS`)
	createErr := run(`CREATE CONSTRAINT bolt_file_unique_probe FOR (n:BoltFileUniqueProbe) REQUIRE n.key IS UNIQUE`)
	if !hasNeo4jCode(createErr, "Neo.DatabaseError.Schema.ConstraintCreationFailed") {
		t.Fatalf("failed constraint creation over Bolt = %v; want Neo.DatabaseError.Schema.ConstraintCreationFailed", createErr)
	}
	if constraintsAfter := boltRows(`SHOW CONSTRAINTS`); !reflect.DeepEqual(constraintsBefore, constraintsAfter) {
		t.Fatalf("failed constraint creation changed Bolt-visible catalog: before=%#v after=%#v", constraintsBefore, constraintsAfter)
	}
	cleanup()

	reopened, err := db.OpenSingleFile(path)
	if err != nil {
		t.Fatalf("reopen after failed Bolt schema DDL: %v", err)
	}
	defer reopened.Close() //nolint:errcheck
	if err := reopened.CheckIntegrity(); err != nil {
		t.Fatalf("check single-file integrity after failed Bolt schema DDL: %v", err)
	}
	constraintsAfterReopen, err := reopened.Query(`SHOW CONSTRAINTS`)
	if err != nil || len(constraintsBefore) != 0 || len(constraintsAfterReopen.Rows) != 0 {
		t.Fatalf("constraint catalog after Bolt/file reopen = %#v, err=%v; want %#v", constraintsAfterReopen.Rows, err, constraintsBefore)
	}
	duplicates, err := reopened.Query(`MATCH (n:BoltFileUniqueProbe) RETURN count(n)`)
	if err != nil || !reflect.DeepEqual(duplicates.Rows, [][]any{{int64(2)}}) {
		t.Fatalf("duplicate seed data after failed Bolt DDL = %#v, err=%v; want two rows", duplicates.Rows, err)
	}
}

func TestShowTerminateShowTransactionsOverSingleFileBolt(t *testing.T) {
	path := filepath.Join(t.TempDir(), "transaction-chain.gqlite")
	database, err := db.OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	server := NewServer(database, "graphdb 1.0")
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		_ = database.Close()
		t.Fatal(err)
	}
	go server.Serve(listener)
	driver := newDriver(t, fmt.Sprintf("bolt://127.0.0.1:%d", listener.Addr().(*net.TCPAddr).Port))
	peer := driver.NewSession(neo4j.SessionConfig{AccessMode: neo4j.AccessModeWrite})
	observer := driver.NewSession(neo4j.SessionConfig{AccessMode: neo4j.AccessModeRead})
	tx, err := peer.BeginTransaction()
	if err != nil {
		t.Fatal(err)
	}
	write, err := tx.Run("CREATE (:MixedChainFileProbe {value: 1})", nil)
	if err != nil {
		t.Fatalf("start pending write on standalone file: %v", err)
	}
	if _, err := write.Consume(); err != nil {
		t.Fatalf("consume pending standalone-file write: %v", err)
	}
	rows, err := observer.Run("SHOW TRANSACTIONS", nil)
	if err != nil {
		t.Fatalf("list transactions on standalone file: %v", err)
	}
	transactionID := ""
	for rows.Next() {
		record := rows.Record()
		if query, _ := record.Get("currentQuery"); query == "CREATE (:MixedChainFileProbe {value: 1})" {
			if value, ok := record.Get("transactionId"); ok {
				transactionID, _ = value.(string)
			}
			break
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("consume standalone-file transaction list: %v", err)
	}
	if transactionID == "" {
		t.Fatal("pending peer transaction is not visible on standalone file")
	}
	query := "SHOW TRANSACTIONS YIELD transactionId AS txId, currentQuery AS queryText, username AS user " +
		"WHERE queryText = 'CREATE (:MixedChainFileProbe {value: 1})' " +
		"TERMINATE TRANSACTIONS txId YIELD message AS terminationMessage WHERE terminationMessage IS NOT NULL " +
		"SHOW TRANSACTIONS YIELD username AS otherUser, transactionId AS otherTxId " +
		"WHERE otherUser = user AND otherTxId <> txId " +
		"RETURN txId, terminationMessage, otherTxId"
	result, err := observer.Run(query, nil)
	if err != nil {
		t.Fatalf("SHOW→TERMINATE→SHOW on standalone file: %v", err)
	}
	resultRows, err := result.Collect()
	if err != nil || len(resultRows) == 0 {
		t.Fatalf("mixed transaction chain on standalone file returned %#v, err=%v", resultRows, err)
	}
	for _, row := range resultRows {
		if row.Values[0] != transactionID || row.Values[1] != "Transaction terminated." || row.Values[2] == transactionID {
			t.Fatalf("mixed transaction chain row = %#v", row.Values)
		}
	}
	if err := tx.Commit(); err == nil {
		t.Fatal("terminated transaction committed its pending standalone-file write")
	} else if neoErr, ok := err.(*neo4j.Neo4jError); !ok || neoErr.Code != "Neo.ClientError.Transaction.Terminated" {
		t.Fatalf("terminated standalone-file commit error = %T %v", err, err)
	}
	_ = peer.Close()
	_ = observer.Close()
	_ = driver.Close()
	_ = listener.Close()
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != filepath.Base(path) {
		t.Fatalf("transaction chain created standalone-file sidecars: %v", entries)
	}
	reopened, err := db.OpenSingleFile(path)
	if err != nil {
		t.Fatalf("reopen standalone file after transaction chain: %v", err)
	}
	defer reopened.Close() //nolint:errcheck
	if err := reopened.CheckIntegrity(); err != nil {
		t.Fatalf("standalone-file integrity after transaction chain: %v", err)
	}
	count, err := reopened.Query("MATCH (n:MixedChainFileProbe) RETURN count(n)")
	if err != nil || len(count.Rows) != 1 || count.Rows[0][0] != int64(0) {
		t.Fatalf("terminated write survived standalone-file reopen: rows=%#v err=%v", count.Rows, err)
	}
}

func TestRepeatedShowTerminateTransactionsOverSingleFileBolt(t *testing.T) {
	path := filepath.Join(t.TempDir(), "repeated-transaction-chain.gqlite")
	database, err := db.OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	server := NewServer(database, "graphdb 1.0")
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		_ = database.Close()
		t.Fatal(err)
	}
	go server.Serve(listener)
	driver := newDriver(t, fmt.Sprintf("bolt://127.0.0.1:%d", listener.Addr().(*net.TCPAddr).Port))
	peerOne := driver.NewSession(neo4j.SessionConfig{AccessMode: neo4j.AccessModeWrite})
	peerTwo := driver.NewSession(neo4j.SessionConfig{AccessMode: neo4j.AccessModeWrite})
	peerThree := driver.NewSession(neo4j.SessionConfig{AccessMode: neo4j.AccessModeWrite})
	observer := driver.NewSession(neo4j.SessionConfig{AccessMode: neo4j.AccessModeRead})
	transactions := make([]neo4j.Transaction, 0, 3)
	queries := []string{
		"CREATE (:RepeatedChainFileProbeOne {value: 1})",
		"RETURN 2",
		"RETURN 3",
	}
	for _, query := range queries {
		peer := peerOne
		if len(transactions) == 1 {
			peer = peerTwo
		} else if len(transactions) == 2 {
			peer = peerThree
		}
		tx, err := peer.BeginTransaction()
		if err != nil {
			t.Fatal(err)
		}
		transactions = append(transactions, tx)
		result, err := tx.Run(query, nil)
		if err != nil {
			t.Fatalf("start pending write %q on standalone file: %v", query, err)
		}
		if _, err := result.Consume(); err != nil {
			t.Fatalf("consume pending write %q: %v", query, err)
		}
	}
	listed, err := observer.Run("SHOW TRANSACTIONS", nil)
	if err != nil {
		t.Fatalf("list pending transactions on standalone file: %v", err)
	}
	listedRecords, err := listed.Collect()
	if err != nil {
		t.Fatal(err)
	}
	transactionIDs := make(map[string]string, len(queries))
	for _, record := range listedRecords {
		currentQuery, _ := record.Get("currentQuery")
		transactionID, _ := record.Get("transactionId")
		if queryText, ok := currentQuery.(string); ok {
			if id, ok := transactionID.(string); ok {
				transactionIDs[queryText] = id
			}
		}
	}
	for _, query := range queries {
		if transactionIDs[query] == "" {
			t.Fatalf("pending transaction %q is not visible on standalone file: %#v", query, listedRecords)
		}
	}
	query := "SHOW TRANSACTIONS YIELD transactionId AS firstId, currentQuery AS firstQuery, username AS firstUser " +
		"WHERE firstQuery = 'CREATE (:RepeatedChainFileProbeOne {value: 1})' " +
		"TERMINATE TRANSACTIONS firstId YIELD transactionId AS firstTermId, message AS firstMessage " +
		"SHOW TRANSACTIONS YIELD transactionId AS secondId, currentQuery AS secondQuery, username AS secondUser " +
		"WHERE secondQuery = 'RETURN 2' AND secondUser = firstUser " +
		"TERMINATE TRANSACTIONS secondId YIELD transactionId AS secondTermId " +
		"SHOW TRANSACTIONS YIELD transactionId AS thirdId, currentQuery AS thirdQuery, username AS thirdUser " +
		"WHERE thirdQuery = 'RETURN 3' AND thirdUser = firstUser " +
		"TERMINATE TRANSACTIONS thirdId YIELD transactionId AS thirdTermId, message AS thirdMessage " +
		"RETURN firstTermId, firstMessage, secondTermId, thirdTermId, thirdMessage"
	result, err := observer.Run(query, nil)
	if err != nil {
		t.Fatalf("SHOW→TERMINATE→SHOW→TERMINATE on standalone file: %v", err)
	}
	records, err := result.Collect()
	want := []any{
		transactionIDs[queries[0]], "Transaction terminated.", transactionIDs[queries[1]],
		transactionIDs[queries[2]], "Transaction terminated.",
	}
	if err != nil || len(records) != 1 || !reflect.DeepEqual(records[0].Values, want) {
		t.Fatalf("repeated transaction chain records=%#v want=%#v err=%v", records, want, err)
	}
	for index, tx := range transactions {
		if err := tx.Commit(); err == nil {
			t.Fatalf("terminated transaction %d committed its pending standalone-file write", index+1)
		} else if neoErr, ok := err.(*neo4j.Neo4jError); !ok || neoErr.Code != "Neo.ClientError.Transaction.Terminated" {
			t.Fatalf("terminated transaction %d commit error = %T %v", index+1, err, err)
		}
	}
	_ = peerOne.Close()
	_ = peerTwo.Close()
	_ = peerThree.Close()
	_ = observer.Close()
	_ = driver.Close()
	_ = listener.Close()
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil || len(entries) != 1 || entries[0].Name() != filepath.Base(path) {
		t.Fatalf("repeated transaction chain created standalone-file sidecars: entries=%v err=%v", entries, err)
	}
	reopened, err := db.OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close() //nolint:errcheck
	if err := reopened.CheckIntegrity(); err != nil {
		t.Fatal(err)
	}
	count, err := reopened.Query("MATCH (n:RepeatedChainFileProbeOne) RETURN count(n)")
	if err != nil || len(count.Rows) != 1 || count.Rows[0][0] != int64(0) {
		t.Fatalf("terminated writes survived standalone-file reopen: rows=%#v err=%v", count.Rows, err)
	}
}

func TestBoltExecutesCypher25PatternPredicatesAndRelationshipQuantifiers(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()
	driver := newDriver(t, uri)
	defer driver.Close()
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer session.Close()

	seed, err := session.Run(`CREATE (:Person {name: "A", age: 17})-[:KNOWS {since: 2010}]->(:Person {name: "B", age: 25})-[:KNOWS {since: 2020}]->(:Person {name: "C", age: 31})`, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := seed.Consume(); err != nil {
		t.Fatal(err)
	}
	query := `CYPHER 25 MATCH (a:Person WHERE a.age >= 17)-[r:KNOWS WHERE r.since >= 2010]->{1,2}(b:Person) RETURN a.name, b.name, size(r), "é" IS NORMALIZED, a IS LABELED Person ORDER BY a.name, b.name`
	result, err := session.Run(query, nil)
	if err != nil {
		t.Fatalf("Bolt RUN of Cypher 25 pattern predicates: %v", err)
	}
	records, err := result.Collect()
	if err != nil {
		t.Fatalf("collect Bolt pattern-predicate result: %v", err)
	}
	want := [][]any{
		{"A", "B", int64(1), true, true},
		{"A", "C", int64(2), true, true},
		{"B", "C", int64(1), true, true},
	}
	if len(records) != len(want) {
		t.Fatalf("Bolt Cypher 25 result count = %d, want %d: %#v", len(records), len(want), records)
	}
	for index, record := range records {
		if !reflect.DeepEqual(record.Values, want[index]) {
			t.Errorf("Bolt Cypher 25 row %d = %#v, want %#v", index, record.Values, want[index])
		}
	}
	for _, test := range []struct {
		name, query string
		want        [][]any
	}{
		{
			name:  "undirected open relationship quantifier",
			query: `CYPHER 25 MATCH (a:Person)-[:KNOWS]-+(b:Person) RETURN a.name, b.name ORDER BY a.name, b.name`,
			want:  [][]any{{"A", "B"}, {"A", "C"}, {"B", "A"}, {"B", "C"}, {"C", "A"}, {"C", "B"}},
		},
		{
			name:  "undirected bounded relationship quantifier",
			query: `CYPHER 25 MATCH (a:Person {name: "A"})-[:KNOWS]-{1,3}(b:Person {name: "C"}) RETURN a.name, b.name`,
			want:  [][]any{{"A", "C"}},
		},
	} {
		result, err := session.Run(test.query, nil)
		if err != nil {
			t.Errorf("Bolt %s: %v", test.name, err)
			continue
		}
		got, err := result.Collect()
		if err != nil {
			t.Errorf("collect Bolt %s: %v", test.name, err)
			continue
		}
		rows := make([][]any, len(got))
		for index, record := range got {
			rows[index] = record.Values
		}
		if !reflect.DeepEqual(rows, test.want) {
			t.Errorf("Bolt %s rows = %#v, want %#v", test.name, rows, test.want)
		}
	}
}

func TestBoltCypher25ExtendedSimpleCaseComparators(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()
	driver := newDriver(t, uri)
	defer driver.Close()
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer session.Close()

	query := `RETURN
		CASE 25 WHEN <= 13 THEN "child" WHEN < 30 THEN "young" ELSE "adult" END,
		CASE null WHEN IS NULL, IS NOT TYPED INTEGER | FLOAT THEN "unknown" ELSE "known" END,
		CASE 2 WHEN = 0, = 1, = 2 THEN "small" ELSE "large" END,
		CASE "alphabet" WHEN STARTS WITH "alpha" THEN "prefix" WHEN ENDS WITH "bet" THEN "suffix" ELSE "other" END,
		CASE "abc" WHEN =~ "a.*" THEN "regex" ELSE "other" END,
		CASE 42 WHEN IS TYPED INTEGER THEN "integer" WHEN IS NOT TYPED STRING THEN "not-string" END`
	cypher5Query := `CYPHER 5 RETURN
		CASE 25 WHEN <= 13 THEN "child" WHEN < 30 THEN "young" ELSE "adult" END,
		CASE null WHEN IS NULL, IS NOT TYPED INTEGER | FLOAT THEN "unknown" ELSE "known" END,
		CASE 2 WHEN = 0, = 1, = 2 THEN "small" ELSE "large" END,
		CASE "alphabet" WHEN STARTS WITH "alpha" THEN "prefix" WHEN ENDS WITH "bet" THEN "suffix" ELSE "other" END,
		CASE "abc" WHEN =~ "a.*" THEN "regex" ELSE "other" END,
		CASE 42 WHEN IS TYPED INTEGER THEN "integer" WHEN IS NOT TYPED STRING THEN "not-string" END,
		CASE "é" WHEN IS NORMALIZED THEN "normalized" ELSE "other" END`
	legacy, err := session.Run(cypher5Query, nil)
	if err != nil {
		t.Fatalf("run Cypher 5 simple CASE comparators over Bolt: %v", err)
	}
	legacyRecords, err := legacy.Collect()
	legacyWant := []any{"young", "unknown", "small", "prefix", "regex", "integer", "normalized"}
	if err != nil || len(legacyRecords) != 1 || !reflect.DeepEqual(legacyRecords[0].Values, legacyWant) {
		t.Fatalf("Cypher 5 simple CASE comparator Bolt row = %#v, want %#v; err=%v", legacyRecords, legacyWant, err)
	}
	for _, cypher25Only := range []string{
		`CYPHER 5 RETURN CASE 42 WHEN IS :: INTEGER THEN true ELSE false END`,
		`CYPHER 5 RETURN CASE null WHEN IS LABELED Person THEN true ELSE false END`,
	} {
		unsupported, runErr := session.Run(cypher25Only, nil)
		if runErr == nil {
			_, runErr = unsupported.Consume()
		}
		if runErr == nil || !strings.Contains(runErr.Error(), "requires Cypher 25") {
			t.Errorf("Cypher-25-only CASE comparator error = %v for %s", runErr, cypher25Only)
		}
	}

	result, err := session.Run(`CYPHER 25 `+query, nil)
	if err != nil {
		t.Fatalf("run extended simple CASE comparators over Bolt: %v", err)
	}
	records, err := result.Collect()
	want := []any{"young", "unknown", "small", "prefix", "regex", "integer"}
	if err != nil || len(records) != 1 || !reflect.DeepEqual(records[0].Values, want) {
		t.Fatalf("extended simple CASE comparator Bolt row = %#v, want %#v; err=%v", records, want, err)
	}
}

func TestBoltCypher25FormatZoneNames(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()
	driver := newDriver(t, uri)
	defer driver.Close()
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer session.Close()

	result, err := session.Run(`CYPHER 25 RETURN
		format(datetime('2024-01-15T12:00:00-08:00[America/Los_Angeles]'), 'zzzz'),
		format(datetime('2024-07-15T12:00:00-07:00[America/Los_Angeles]'), 'zzzz'),
		format(datetime('2024-01-15T12:00:00-08:00[America/Los_Angeles]'), 'v'),
		format(datetime('2024-01-15T12:00:00-08:00[America/Los_Angeles]'), 'vvvv')`, nil)
	if err != nil {
		t.Fatalf("run Cypher 25 zone-name formatting over Bolt: %v", err)
	}
	records, err := result.Collect()
	want := []any{"Pacific Standard Time", "Pacific Daylight Time", "PT", "Pacific Time"}
	if err != nil || len(records) != 1 || !reflect.DeepEqual(records[0].Values, want) {
		t.Fatalf("Cypher 25 zone names over Bolt = %#v, want %#v, err=%v", records, want, err)
	}
}

func TestBoltCypher25FormatSubdayFields(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()
	driver := newDriver(t, uri)
	defer driver.Close()
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer session.Close()

	result, err := session.Run(`CYPHER 25 RETURN
		format(datetime('1986-11-18T06:04:45.123456789+01:00[Europe/Berlin]'), 'A'),
		format(datetime('1986-11-18T06:04:45.123456789+01:00[Europe/Berlin]'), 'N'),
		format(datetime('1986-11-18T06:04:45.123456789+01:00[Europe/Berlin]'), 'n')`, nil)
	if err != nil {
		t.Fatalf("run sub-day temporal formatting over Bolt: %v", err)
	}
	records, err := result.Collect()
	want := []any{"21885123", "21885123456789", "123456789"}
	if err != nil || len(records) != 1 || !reflect.DeepEqual(records[0].Values, want) {
		t.Fatalf("sub-day temporal fields over Bolt = %#v, want %#v, err=%v", records, want, err)
	}
}

func TestBoltExecutesInsertInBothLanguages(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()
	driver := newDriver(t, uri)
	defer driver.Close()
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer session.Close()

	query := `CYPHER 25 INSERT (a:Person&Actor {name: 'Tom'})-[r:KNOWS]->(b:Person {name: 'Ada'}) RETURN a.name, labels(a), type(r), b.name`
	result, err := session.Run(query, nil)
	if err != nil {
		t.Fatalf("Bolt RUN of Cypher 25 INSERT: %v", err)
	}
	records, err := result.Collect()
	if err != nil {
		t.Fatalf("collect Cypher 25 INSERT result: %v", err)
	}
	if len(records) != 1 {
		t.Fatalf("Cypher 25 INSERT returned %d rows, want one: %#v", len(records), records)
	}
	values := records[0].Values
	if values[0] != "Tom" || values[2] != "KNOWS" || values[3] != "Ada" {
		t.Fatalf("Cypher 25 INSERT result = %#v", values)
	}
	labels, ok := values[1].([]any)
	if !ok || len(labels) != 2 || !slices.Contains(labels, "Person") || !slices.Contains(labels, "Actor") {
		t.Fatalf("Cypher 25 INSERT labels = %#v", values[1])
	}

	for _, legacy := range []string{
		`CYPHER 5 INSERT (:LegacyInsert)`,
		`CYPHER 5 INSERT (:Person&Actor)`,
	} {
		result, err := session.Run(legacy, nil)
		if err == nil {
			_, err = result.Consume()
		}
		if err != nil {
			t.Errorf("Cypher 5 INSERT %s: %v", legacy, err)
		}
	}
	check, err := session.Run(`MATCH (n:LegacyInsert) RETURN count(n)`, nil)
	if err != nil {
		t.Fatalf("count nodes created by INSERT: %v", err)
	}
	rows, err := check.Collect()
	if err != nil || len(rows) != 1 || rows[0].Values[0] != int64(1) {
		t.Fatalf("Cypher 5 INSERT stored %#v err=%v", rows, err)
	}
}

func TestBoltExecutesCypher25ShortestPathSelectors(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()
	driver := newDriver(t, uri)
	defer driver.Close()
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer session.Close()
	seed, err := session.Run(`CREATE (s:Start {name: 'S'}), (m:Mid), (d:Target {name: 'D'}), (e:Target {name: 'E'}), (s)-[:R]->(d), (s)-[:R]->(d), (s)-[:R]->(m), (m)-[:R]->(d), (s)-[:R]->(e), (m)-[:R]->(e)`, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := seed.Consume(); err != nil {
		t.Fatal(err)
	}
	deadEnds, err := session.Run(`MATCH (s:Start) UNWIND range(1, 48) AS i CREATE (s)-[:R]->(:DeadEnd)`, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := deadEnds.Consume(); err != nil {
		t.Fatal(err)
	}
	collect := func(selector string) [][]any {
		t.Helper()
		result, err := session.Run(`CYPHER 25 MATCH p = `+selector+` (s:Start)-[:R]->+(t:Target) RETURN t.name, length(p) ORDER BY t.name, length(p)`, nil)
		if err != nil {
			t.Fatalf("Bolt %s query: %v", selector, err)
		}
		records, err := result.Collect()
		if err != nil {
			t.Fatalf("collect Bolt %s result: %v", selector, err)
		}
		rows := make([][]any, len(records))
		for index, record := range records {
			rows[index] = record.Values
		}
		return rows
	}
	for selector, want := range map[string][][]any{
		"ANY":               {{"D", int64(1)}, {"E", int64(1)}},
		"SHORTEST 1":        {{"D", int64(1)}, {"E", int64(1)}},
		"ALL SHORTEST":      {{"D", int64(1)}, {"D", int64(1)}, {"E", int64(1)}},
		"SHORTEST 2 GROUPS": {{"D", int64(1)}, {"D", int64(1)}, {"D", int64(2)}, {"E", int64(1)}, {"E", int64(2)}},
	} {
		if got := collect(selector); !reflect.DeepEqual(got, want) {
			t.Errorf("Bolt %s rows = %#v, want %#v", selector, got, want)
		}
	}
	preFilterSeed, err := session.Run(`CREATE (:PreStart {id: 's'}), (:PreMiddle {id: 'x'}), (:PreMiddle {id: 'y'}), (:PreEnd {id: 't'})`, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := preFilterSeed.Consume(); err != nil {
		t.Fatal(err)
	}
	preFilterEdges, err := session.Run(`MATCH (s:PreStart {id: 's'}), (x:PreMiddle {id: 'x'}), (y:PreMiddle {id: 'y'}), (t:PreEnd {id: 't'}) CREATE (s)-[:PRE]->(t), (s)-[:PRE]->(x), (x)-[:PRE]->(y), (y)-[:PRE]->(t)`, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := preFilterEdges.Consume(); err != nil {
		t.Fatal(err)
	}
	preFiltered, err := session.Run(`CYPHER 25 MATCH p = SHORTEST 1 (q = (s:PreStart)-[:PRE]->+(t:PreEnd) WHERE length(q) > 2) RETURN length(p)`, nil)
	if err != nil {
		t.Fatalf("Bolt shortest subpath pre-filter: %v", err)
	}
	preFilteredRows, err := preFiltered.Collect()
	if err != nil || len(preFilteredRows) != 1 || !reflect.DeepEqual(preFilteredRows[0].Values, []any{int64(3)}) {
		t.Fatalf("Bolt shortest subpath pre-filter rows = %#v, err=%v; want [[3]]", preFilteredRows, err)
	}
	quantifiedPreFiltered, err := session.Run(`CYPHER 25 MATCH p = SHORTEST 1 (q = (s:PreStart) ((a)-[:PRE]->(b)){1,3} (t:PreEnd) WHERE length(q) > 2) RETURN length(p)`, nil)
	if err != nil {
		t.Fatalf("Bolt shortest quantified-subpath pre-filter: %v", err)
	}
	quantifiedPreFilteredRows, err := quantifiedPreFiltered.Collect()
	if err != nil || len(quantifiedPreFilteredRows) != 1 || !reflect.DeepEqual(quantifiedPreFilteredRows[0].Values, []any{int64(3)}) {
		t.Fatalf("Bolt shortest quantified-subpath pre-filter rows = %#v, err=%v; want [[3]]", quantifiedPreFilteredRows, err)
	}
	parameterized, err := session.Run(`CYPHER 25 MATCH p = SHORTEST $k (s:Start)-[:R]->+(t:Target) RETURN t.name, length(p) ORDER BY t.name, length(p)`, map[string]any{"k": int64(2)})
	if err != nil {
		t.Fatalf("Bolt parameterized SHORTEST: %v", err)
	}
	parameterizedRows, err := parameterized.Collect()
	if err != nil || len(parameterizedRows) != 4 {
		t.Fatalf("Bolt parameterized SHORTEST rows = %#v, err=%v; want four ranked paths", parameterizedRows, err)
	}
	bound, err := session.Run(`CYPHER 25 MATCH (s:Start), (t:Target {name: 'D'}) MATCH p = ALL SHORTEST (s)-[:R]->+(t) RETURN length(p)`, nil)
	if err != nil {
		t.Fatalf("Bolt bound-target ALL SHORTEST: %v", err)
	}
	boundRows, err := bound.Collect()
	if err != nil || len(boundRows) != 2 || !reflect.DeepEqual(boundRows[0].Values, []any{int64(1)}) || !reflect.DeepEqual(boundRows[1].Values, []any{int64(1)}) {
		t.Fatalf("Bolt bound-target shortest rows = %#v, err=%v; want two parallel one-hop paths", boundRows, err)
	}
	profiled, err := session.Run(`PROFILE CYPHER 25 MATCH (s:Start), (t:Target {name: 'D'}) MATCH p = ALL SHORTEST (s)-[:R]->+(t) RETURN length(p)`, nil)
	if err != nil {
		t.Fatalf("PROFILE Bolt bound-target shortest query: %v", err)
	}
	profileSummary, err := profiled.Consume()
	if err != nil {
		t.Fatalf("consume PROFILE Bolt bound-target shortest query: %v", err)
	}
	profile := profileSummary.Profile()
	if profile == nil || profile.DbHits() >= 96 {
		t.Fatalf("Bolt bound-target shortest profile dbHits = %v; want reverse-distance pruning below 96", profile)
	}
	ranked, err := session.Run(`CYPHER 25 MATCH (s:Start), (t:Target {name: 'D'}) MATCH p = SHORTEST 2 GROUPS (s)-[:R]->+(t) RETURN length(p) ORDER BY length(p)`, nil)
	if err != nil {
		t.Fatalf("Bolt bound-target SHORTEST 2 GROUPS: %v", err)
	}
	rankedRows, err := ranked.Collect()
	if err != nil || len(rankedRows) != 3 || rankedRows[0].Values[0] != int64(1) || rankedRows[1].Values[0] != int64(1) || rankedRows[2].Values[0] != int64(2) {
		t.Fatalf("Bolt bound-target SHORTEST 2 GROUPS rows = %#v, err=%v; want lengths [1,1,2]", rankedRows, err)
	}
	rankedProfile, err := session.Run(`PROFILE CYPHER 25 MATCH (s:Start), (t:Target {name: 'D'}) MATCH p = SHORTEST 2 GROUPS (s)-[:R]->+(t) RETURN length(p)`, nil)
	if err != nil {
		t.Fatalf("PROFILE Bolt bound-target SHORTEST 2 GROUPS: %v", err)
	}
	rankedProfileSummary, err := rankedProfile.Consume()
	if err != nil || rankedProfileSummary.Profile() == nil || rankedProfileSummary.Profile().DbHits() >= 96 {
		t.Fatalf("Bolt bound-target ranked shortest profile = %v, err=%v; want fewer than 96 DB hits", rankedProfileSummary, err)
	}

	// Exercise ranked cutoffs with unbound endpoints over Bolt. Every target
	// has two one-hop paths, while the layered component contributes tens of
	// thousands of longer candidates to an exhaustive traversal.
	setupQueries := []string{
		`CREATE (:RankStart), (:RankTarget {which: 1}), (:RankTarget {which: 2})`,
		`MATCH (s:RankStart), (t:RankTarget) CREATE (s)-[:RANK]->(t), (s)-[:RANK]->(t)`,
		`UNWIND range(0, 29) AS i CREATE (:RankDead {layer: toInteger(i / 5)})`,
		`MATCH (s:RankStart), (d:RankDead {layer: 0}) CREATE (s)-[:RANK]->(d)`,
		`MATCH (a:RankDead), (b:RankDead) WHERE b.layer = a.layer + 1 CREATE (a)-[:RANK]->(b)`,
		`MATCH (d:RankDead {layer: 5}), (t:RankTarget) CREATE (d)-[:RANK]->(t)`,
	}
	for _, query := range setupQueries {
		result, err := session.Run(query, nil)
		if err != nil {
			t.Fatalf("seed unbound ranked shortest graph with %q: %v", query, err)
		}
		if _, err := result.Consume(); err != nil {
			t.Fatalf("consume unbound ranked shortest setup %q: %v", query, err)
		}
	}
	rankedUnbound, err := session.Run(`CYPHER 25 MATCH p = SHORTEST 2 (s:RankStart)-[:RANK]->+(t:RankTarget) RETURN p`, nil)
	if err != nil {
		t.Fatalf("Bolt unbound SHORTEST 2 query: %v", err)
	}
	rankedUnboundRows, err := rankedUnbound.Collect()
	if err != nil || len(rankedUnboundRows) != 4 {
		t.Fatalf("Bolt unbound SHORTEST 2 rows = %d, err=%v; want four shortest paths", len(rankedUnboundRows), err)
	}
	profiledUnbound, err := session.Run(`PROFILE CYPHER 25 MATCH p = SHORTEST 2 (s:RankStart)-[:RANK]->+(t:RankTarget) RETURN p`, nil)
	if err != nil {
		t.Fatalf("PROFILE Bolt unbound SHORTEST 2 query: %v", err)
	}
	profiledUnboundSummary, err := profiledUnbound.Consume()
	if err != nil || profiledUnboundSummary.Profile() == nil {
		t.Fatalf("consume PROFILE Bolt unbound SHORTEST 2 query: profile=%v err=%v", profiledUnboundSummary, err)
	}
	exhaustiveUnbound, err := session.Run(`PROFILE CYPHER 25 MATCH p = (s:RankStart)-[:RANK]->+(t:RankTarget) RETURN p`, nil)
	if err != nil {
		t.Fatalf("PROFILE Bolt exhaustive unbound path query: %v", err)
	}
	exhaustiveUnboundSummary, err := exhaustiveUnbound.Consume()
	if err != nil || exhaustiveUnboundSummary.Profile() == nil {
		t.Fatalf("consume PROFILE Bolt exhaustive unbound path query: profile=%v err=%v", exhaustiveUnboundSummary, err)
	}
	if got, want := boltProfileTotalDbHits(profiledUnboundSummary.Profile()), boltProfileTotalDbHits(exhaustiveUnboundSummary.Profile()); got >= want {
		t.Fatalf("Bolt unbound SHORTEST 2 PROFILE total dbHits = %d, exhaustive = %d; want pruning", got, want)
	}
}

func TestBoltCypher25ConcatenationOperatorSemantics(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()
	driver := newDriver(t, uri)
	defer driver.Close()
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer session.Close()

	result, err := session.Run(`CYPHER 25 RETURN "neo" || "4j", [1, 2] || [3]`, nil)
	if err != nil {
		t.Fatalf("run Cypher 25 concatenation over Bolt: %v", err)
	}
	records, err := result.Collect()
	if err != nil || len(records) != 1 || !reflect.DeepEqual(records[0].Values, []any{"neo4j", []any{int64(1), int64(2), int64(3)}}) {
		t.Fatalf("Cypher 25 concatenation Bolt result = %#v, err=%v", records, err)
	}

	invalid, err := session.Run(`CYPHER 25 RETURN [1] || 2`, nil)
	assertTypeError := func(err error) {
		t.Helper()
		neoErr, ok := err.(*neo4j.Neo4jError)
		if !ok || neoErr.Code != "Neo.ClientError.Statement.SyntaxError" || !strings.Contains(err.Error(), "type mismatch for operator ||") {
			t.Fatalf("mixed list/scalar || error = %v, want Neo4j syntax/type error", err)
		}
	}
	if err != nil {
		assertTypeError(err)
		return // Some drivers surface RUN failures before a result is returned.
	}
	_, err = invalid.Consume()
	assertTypeError(err)
}

func TestBoltCypher25MapComprehensions(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()
	driver := newDriver(t, uri)
	defer driver.Close()
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer session.Close()

	result, err := session.Run(`CYPHER 25 RETURN
		{k: v IN {a: 1, b: 2} | k: v * 10},
		{v IN [1, 2, 3] WHERE v > 1 | toString(v): v * 2}`, nil)
	if err != nil {
		t.Fatalf("run Cypher 25 map comprehensions over Bolt: %v", err)
	}
	records, err := result.Collect()
	want := []any{
		map[string]any{"a": int64(10), "b": int64(20)},
		map[string]any{"2": int64(4), "3": int64(6)},
	}
	if err != nil || len(records) != 1 || !reflect.DeepEqual(records[0].Values, want) {
		t.Fatalf("map comprehensions over Bolt = %#v, want %#v, err=%v", records, want, err)
	}

	legacy, err := session.Run(`CYPHER 5 RETURN {v IN [1] | 'k': v}`, nil)
	if err == nil {
		_, err = legacy.Consume()
	}
	if err == nil || !strings.Contains(err.Error(), "requires Cypher 25") {
		t.Fatalf("Cypher 5 accepted map comprehension: %v", err)
	}
}

func TestBoltCypher25NamespacedStringFunctions(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()
	driver := newDriver(t, uri)
	defer driver.Close()
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer session.Close()

	result, err := session.Run(`CYPHER 25 RETURN
		string.indexOf("héllo", "l") AS found,
		string.indexOf("héllo", "z") AS missing,
		string.join(["one", "two", "three"], ", ") AS joined,
		string.regexReplace("abc123", "(?<letters>[a-z]+)([0-9]+)", "${letters}:$2") AS replaced,
		string.join([], ",") AS emptyJoin,
		string.indexOf(null, "x") AS nullInput`, nil)
	if err != nil {
		t.Fatalf("run Cypher 25 namespaced string functions over Bolt: %v", err)
	}
	records, err := result.Collect()
	want := []any{int64(2), int64(-1), "one, two, three", "abc:123", "", nil}
	if err != nil || len(records) != 1 || !reflect.DeepEqual(records[0].Values, want) {
		t.Fatalf("namespaced string functions over Bolt = %#v, want %#v, err=%v", records, want, err)
	}

	legacy, err := session.Run(`CYPHER 5 RETURN string.indexOf("abc", "b")`, nil)
	if err == nil {
		_, err = legacy.Consume()
	}
	if err == nil || !strings.Contains(err.Error(), "only available in Cypher 25") {
		t.Fatalf("Cypher 5 accepted the Cypher 25-only string.indexOf(): %v", err)
	}
}

func TestBoltCypher25StringInterpolationOnSingleFile(t *testing.T) {
	database, err := db.OpenSingleFile(filepath.Join(t.TempDir(), "interpolation.gqlite"))
	if err != nil {
		t.Fatal(err)
	}
	server := NewServer(database, "graphdb 1.0")
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		_ = database.Close()
		t.Fatal(err)
	}
	go server.Serve(listener)
	defer func() {
		_ = listener.Close()
		_ = database.Close()
	}()
	driver := newDriver(t, fmt.Sprintf("bolt://127.0.0.1:%d", listener.Addr().(*net.TCPAddr).Port))
	defer driver.Close()
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer session.Close()
	if _, err := session.Run(`CYPHER 25 CREATE (:Interpolation {name: 'Mia', age: 23})`, nil); err != nil {
		t.Fatalf("create single-file interpolation fixture over Bolt: %v", err)
	}
	result, err := session.Run(`CYPHER 25 MATCH (n:Interpolation) RETURN s"Hello, {n.name}! Age: {n.age}." AS greeting, S'Use \{braces\}' AS escaped, s"Nested: {s'Inner, {n.name}!'}" AS nested`, nil)
	if err != nil {
		t.Fatalf("interpolate values over single-file Bolt: %v", err)
	}
	records, err := result.Collect()
	want := []any{"Hello, Mia! Age: 23.", "Use {braces}", "Nested: Inner, Mia!"}
	if err != nil || len(records) != 1 || !reflect.DeepEqual(records[0].Values, want) {
		t.Fatalf("single-file Bolt interpolated strings = %#v, want %#v, err=%v", records, want, err)
	}
}

func TestBoltTransactionalSubqueryCommitsIndependentBatches(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()
	driver := newDriver(t, uri)
	defer driver.Close()
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer session.Close()

	result, err := session.Run(`UNWIND [1, 0, 2] AS value
		CALL (value) {
			CREATE (:IndependentBoltBatch {value: value})
			RETURN 1 / value AS quotient
		} IN TRANSACTIONS OF 1 ROW ON ERROR CONTINUE REPORT STATUS AS status
		RETURN value, quotient, status.committed, status.errorMessage ORDER BY value`, nil)
	if err != nil {
		t.Fatalf("run independent transactional batches over Bolt: %v", err)
	}
	records, err := result.Collect()
	want := [][]any{
		{int64(0), nil, false},
		{int64(1), int64(1), true},
		{int64(2), int64(0), true},
	}
	if err != nil || len(records) != len(want) {
		t.Fatalf("transactional batch rows = %#v, err=%v", records, err)
	}
	for index := range want {
		values := records[index].Values
		if len(values) != 4 || !reflect.DeepEqual(values[:3], want[index]) {
			t.Errorf("transactional batch row %d = %#v, want prefix %#v", index, values, want[index])
		}
		message, _ := values[3].(string)
		if want[index][2] == false && message == "" {
			t.Errorf("failed batch status has no error message: %#v", values)
		}
		if want[index][2] == true && message != "" {
			t.Errorf("committed batch status has error message %q", message)
		}
	}

	count, err := session.Run(`MATCH (n:IndependentBoltBatch) RETURN count(n)`, nil)
	if err != nil {
		t.Fatalf("verify committed batches over Bolt: %v", err)
	}
	countRecord, err := count.Single()
	if err != nil || countRecord.Values[0] != int64(2) {
		t.Fatalf("persisted batch node count = %#v, err=%v; want 2", countRecord, err)
	}
}

func TestBoltTransactionalSubqueryPublishesCommittedBatchToConcurrentReader(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bolt-visible-batches.gqlite")
	database, err := db.OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	server := NewServer(database, "graphdb 1.0")
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		_ = database.Close()
		t.Fatal(err)
	}
	go server.Serve(listener)
	defer func() {
		_ = listener.Close()
		_ = database.Close()
	}()
	driver := newDriver(t, fmt.Sprintf("bolt://127.0.0.1:%d", listener.Addr().(*net.TCPAddr).Port))
	defer driver.Close()

	const functionName = "tests.awaitSecondBoltTransactionalBatch"
	_ = cypher.UnregisterUserFunction(functionName)
	enteredSecondBatch := make(chan struct{})
	releaseSecondBatch := make(chan struct{})
	var enteredOnce, releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseSecondBatch) }) }
	defer release()
	if err := cypher.RegisterUserFunction(functionName, "Blocks the second transactional batch in a Bolt test.", "tests.awaitSecondBoltTransactionalBatch(value :: INTEGER) :: INTEGER", "INTEGER", 1, 1, nil, func(args []any) (any, error) {
		if args[0] == int64(2) {
			enteredOnce.Do(func() { close(enteredSecondBatch) })
			<-releaseSecondBatch
		}
		return args[0], nil
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cypher.UnregisterUserFunction(functionName) })

	type queryOutcome struct {
		records []*neo4j.Record
		err     error
	}
	writer := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql", AccessMode: neo4j.AccessModeWrite})
	defer writer.Close()
	finished := make(chan queryOutcome, 1)
	go func() {
		result, queryErr := writer.Run(`UNWIND [1, 2] AS value
			CALL (value) {
				CREATE (:BoltVisibleBatch {value: value})
				RETURN tests.awaitSecondBoltTransactionalBatch(value) AS result
			} IN TRANSACTIONS OF 1 ROW
			RETURN result`, nil)
		if queryErr != nil {
			finished <- queryOutcome{err: queryErr}
			return
		}
		records, queryErr := result.Collect()
		finished <- queryOutcome{records: records, err: queryErr}
	}()

	select {
	case <-enteredSecondBatch:
	case outcome := <-finished:
		t.Fatalf("Bolt query finished before pausing in batch 2: records=%#v err=%v", outcome.records, outcome.err)
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for the second Bolt batch to pause")
	}

	reader := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql", AccessMode: neo4j.AccessModeRead})
	result, err := reader.Run(`MATCH (n:BoltVisibleBatch) RETURN n.value ORDER BY n.value`, nil)
	if err != nil {
		_ = reader.Close()
		t.Fatalf("read committed prefix over a second Bolt session: %v", err)
	}
	visible, err := result.Collect()
	closeErr := reader.Close()
	if err != nil || closeErr != nil || len(visible) != 1 || !reflect.DeepEqual(visible[0].Values, []any{int64(1)}) {
		t.Fatalf("second Bolt session saw committed prefix %#v, collect err=%v close err=%v; want [[1]]", visible, err, closeErr)
	}

	release()
	select {
	case outcome := <-finished:
		if outcome.err != nil || len(outcome.records) != 2 {
			t.Fatalf("Bolt transactional writer = records %#v, err=%v; want both batches", outcome.records, outcome.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for Bolt transactional writer")
	}
	final, err := database.Query(`MATCH (n:BoltVisibleBatch) RETURN n.value ORDER BY n.value`)
	if err != nil || final.RowCount() != 2 || final.Rows[0][0] != int64(1) || final.Rows[1][0] != int64(2) {
		t.Fatalf("single-file final committed batches = %#v, err=%v; want [1, 2]", final, err)
	}
}

func TestBoltTransactionalSubqueryPersistsIndependentBatchesInSingleFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bolt-transaction-batches.gqlite")
	var retryAttempts atomic.Int64
	cypher.RegisterFn(&cypher.Procedure{
		Name: "test.singleFileTransientOnceForBolt",
		Args: []cypher.ProcParam{{Name: "value", Type: "INTEGER"}},
		Outs: []cypher.ProcOut{{Name: "value", Type: "INTEGER"}},
		Fn: func(_ *cypher.Tx, args []any) ([][]any, error) {
			if retryAttempts.Add(1) == 1 {
				return nil, &neo4j.Neo4jError{Code: "Neo.TransientError.Transaction.Outdated"}
			}
			return [][]any{{args[0]}}, nil
		},
	})
	func() {
		database, err := db.OpenSingleFile(path)
		if err != nil {
			t.Fatal(err)
		}
		defer database.Close() //nolint:errcheck
		server := NewServer(database, "graphdb 1.0")
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer listener.Close()
		go server.Serve(listener)
		driver := newDriver(t, fmt.Sprintf("bolt://127.0.0.1:%d", listener.Addr().(*net.TCPAddr).Port))
		defer driver.Close()
		session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
		defer session.Close()

		if _, err := session.Run(`CREATE (:BoltDisjointEndpoint {key: 'shared'}), (:BoltDisjointEndpoint {key: 'other'})`, nil); err != nil {
			t.Fatalf("create imported transactional write targets over single-file Bolt: %v", err)
		}
		disjointQuery := `CYPHER 25 UNWIND ['shared', 'other', 'shared'] AS key
			MATCH (node:BoltDisjointEndpoint {key: key})
			CALL (node) { SET node.counter = coalesce(node.counter, 0) + 1 RETURN node.counter AS counter }
			IN 2 CONCURRENT TRANSACTIONS OF 1 ROW DISJOINT BY AUTO
			RETURN key, counter ORDER BY key, counter`
		legacyQuery := strings.Replace(disjointQuery, "CYPHER 25", "CYPHER 5", 1)
		legacyQuery = strings.Replace(legacyQuery, "CALL (node) {", "CALL { WITH node", 1)
		legacyResult, err := session.Run(legacyQuery, nil)
		if err == nil {
			_, err = legacyResult.Consume()
		}
		if err == nil || !strings.Contains(err.Error(), "requires Cypher 25") {
			t.Fatalf("Bolt accepted DISJOINT BY under Cypher 5: %v", err)
		}
		explain, err := session.Run("EXPLAIN "+disjointQuery, nil)
		if err != nil {
			t.Fatalf("EXPLAIN imported-target DISJOINT BY AUTO over Bolt: %v", err)
		}
		explainSummary, err := explain.Consume()
		if err != nil {
			t.Fatalf("consume imported-target DISJOINT BY AUTO plan over Bolt: %v", err)
		}
		var inferredImportedLockKey bool
		var inspectPlan func(neo4j.Plan)
		inspectPlan = func(plan neo4j.Plan) {
			if plan == nil {
				return
			}
			if strings.Contains(fmt.Sprint(plan.Arguments()["Details"]), "DISJOINT BY (node)") {
				inferredImportedLockKey = true
			}
			for _, child := range plan.Children() {
				inspectPlan(child)
			}
		}
		inspectPlan(explainSummary.Plan())
		if !inferredImportedLockKey {
			t.Fatalf("Bolt EXPLAIN omitted the imported entity lock key: %#v", explainSummary.Plan())
		}
		disjoint, err := session.Run(disjointQuery, nil)
		if err != nil {
			t.Fatalf("run imported-target DISJOINT BY AUTO over Bolt: %v", err)
		}
		disjointRows, err := disjoint.Collect()
		wantDisjoint := [][]any{{"other", int64(1)}, {"shared", int64(1)}, {"shared", int64(2)}}
		if err != nil || len(disjointRows) != len(wantDisjoint) {
			t.Fatalf("concurrent DISJOINT BY AUTO Bolt rows = %#v, err=%v", disjointRows, err)
		}
		for index, record := range disjointRows {
			if !reflect.DeepEqual(record.Values, wantDisjoint[index]) {
				t.Errorf("concurrent DISJOINT BY AUTO Bolt row %d = %#v, want %#v", index, record.Values, wantDisjoint[index])
			}
		}
		serial, err := session.Run(`UNWIND ['shared', 'shared', 'other'] AS key
			MATCH (node:BoltDisjointEndpoint {key: key})
			CALL (node) { SET node.counter = node.counter + 1 RETURN node.counter AS counter }
			IN TRANSACTIONS OF 3 ROWS
			RETURN key, counter ORDER BY key, counter`, nil)
		if err != nil {
			t.Fatalf("run serial imported-target batches over single-file Bolt: %v", err)
		}
		serialRows, err := serial.Collect()
		wantSerial := [][]any{{"other", int64(2)}, {"shared", int64(3)}, {"shared", int64(4)}}
		if err != nil || len(serialRows) != len(wantSerial) {
			t.Fatalf("serial transactional subquery Bolt rows = %#v, err=%v", serialRows, err)
		}
		for index, record := range serialRows {
			if !reflect.DeepEqual(record.Values, wantSerial[index]) {
				t.Errorf("serial transactional subquery Bolt row %d = %#v, want %#v", index, record.Values, wantSerial[index])
			}
		}
		optional, err := session.Run(`UNWIND [1, 2] AS value
			OPTIONAL CALL (value) {
				WITH value WHERE value = 2
				CREATE (:BoltOptionalTransactionalBatch {value: value})
				RETURN value AS found
			} IN TRANSACTIONS OF 1 ROW
			RETURN value, found ORDER BY value`, nil)
		if err != nil {
			t.Fatalf("run OPTIONAL CALL IN TRANSACTIONS over single-file Bolt: %v", err)
		}
		optionalRows, err := optional.Collect()
		wantOptional := [][]any{{int64(1), nil}, {int64(2), int64(2)}}
		if err != nil || len(optionalRows) != len(wantOptional) {
			t.Fatalf("OPTIONAL CALL IN TRANSACTIONS Bolt rows = %#v, err=%v", optionalRows, err)
		}
		for index, record := range optionalRows {
			if !reflect.DeepEqual(record.Values, wantOptional[index]) {
				t.Errorf("OPTIONAL CALL IN TRANSACTIONS Bolt row %d = %#v, want %#v", index, record.Values, wantOptional[index])
			}
		}

		largeBatch, err := session.Run(`UNWIND [7, 8] AS value
			CALL (value) { CREATE (:SingleFileMaxBatchRecord {value: value}) RETURN value AS written }
			IN TRANSACTIONS OF 9223372036854775807 ROWS
			RETURN written ORDER BY written`, nil)
		if err != nil {
			t.Fatalf("run MaxInt64 batch over single-file Bolt: %v", err)
		}
		largeBatchRows, err := largeBatch.Collect()
		if err != nil || len(largeBatchRows) != 2 ||
			!reflect.DeepEqual(largeBatchRows[0].Values, []any{int64(7)}) ||
			!reflect.DeepEqual(largeBatchRows[1].Values, []any{int64(8)}) {
			t.Fatalf("MaxInt64 single-file Bolt batch rows = %#v, err=%v", largeBatchRows, err)
		}

		result, err := session.Run(`UNWIND [1, 0, 2] AS value
			CALL (value) {
				CREATE (:SingleFileBatchRecord {value: value})
				RETURN 1 / value AS quotient
			} IN TRANSACTIONS OF 1 ROW ON ERROR CONTINUE REPORT STATUS AS status
			RETURN value, quotient, status.started, status.committed ORDER BY value`, nil)
		if err != nil {
			t.Fatalf("run independent batches over single-file Bolt: %v", err)
		}
		records, err := result.Collect()
		want := [][]any{
			{int64(0), nil, true, false},
			{int64(1), int64(1), true, true},
			{int64(2), int64(0), true, true},
		}
		if err != nil || len(records) != len(want) {
			t.Fatalf("single-file CONTINUE rows = %#v, err=%v", records, err)
		}
		for index := range want {
			if !reflect.DeepEqual(records[index].Values, want[index]) {
				t.Errorf("single-file CONTINUE row %d = %#v, want %#v", index, records[index].Values, want[index])
			}
		}

		failed, err := session.Run(`UNWIND [3, 0, 4] AS value
			CALL (value) {
				CREATE (:SingleFileFailBatchRecord {value: value})
				RETURN 1 / value AS quotient
			} IN TRANSACTIONS OF 1 ROW RETURN value`, nil)
		if err == nil {
			_, err = failed.Consume()
		}
		if err == nil || !strings.Contains(strings.ToLower(err.Error()), "division by zero") {
			t.Fatalf("single-file FAIL error = %v, want division by zero after retaining earlier commits", err)
		}

		retried, err := session.Run(`UNWIND [5] AS value
			CALL (value) {
				CREATE (:SingleFileRetryRecord {value: value})
				CALL test.singleFileTransientOnceForBolt(value) YIELD value AS confirmed
				RETURN confirmed
			} IN TRANSACTIONS OF 1 ROW ON ERROR RETRY FOR 0 SECONDS REPORT STATUS AS status
			RETURN value, confirmed, status.started, status.committed`, nil)
		if err != nil {
			t.Fatalf("run transient retry over single-file Bolt: %v", err)
		}
		retriedRows, err := retried.Collect()
		if err != nil || retryAttempts.Load() != 2 || len(retriedRows) != 1 ||
			!reflect.DeepEqual(retriedRows[0].Values, []any{int64(5), int64(5), true, true}) {
			t.Fatalf("single-file retry attempts=%d rows=%#v err=%v; want one failed attempt, one committed retry row", retryAttempts.Load(), retriedRows, err)
		}
	}()

	reopened, err := db.OpenSingleFile(path)
	if err != nil {
		t.Fatalf("reopen single-file database after Bolt batches: %v", err)
	}
	defer reopened.Close() //nolint:errcheck
	disjointPersisted, err := reopened.Query(`MATCH (n:BoltDisjointEndpoint) RETURN n.key, n.counter ORDER BY n.key`)
	wantDisjointPersisted := [][]any{{"other", int64(2)}, {"shared", int64(4)}}
	if err != nil || !reflect.DeepEqual(disjointPersisted.Rows, wantDisjointPersisted) {
		t.Fatalf("DISJOINT BY AUTO Bolt values after single-file reopen = %#v, err=%v; want %#v", disjointPersisted.Rows, err, wantDisjointPersisted)
	}
	optionalPersisted, err := reopened.Query(`MATCH (n:BoltOptionalTransactionalBatch) RETURN n.value`)
	if err != nil || !reflect.DeepEqual(optionalPersisted.Rows, [][]any{{int64(2)}}) {
		t.Fatalf("OPTIONAL CALL transactional write after single-file reopen = %#v, err=%v; want only value 2", optionalPersisted.Rows, err)
	}
	largeBatchCommits, err := reopened.Query(`MATCH (n:SingleFileMaxBatchRecord) RETURN n.value ORDER BY n.value`)
	if err != nil || !reflect.DeepEqual(largeBatchCommits.Rows, [][]any{{int64(7)}, {int64(8)}}) {
		t.Fatalf("MaxInt64 batch commits after reopen = %#v, err=%v", largeBatchCommits.Rows, err)
	}
	committed, err := reopened.Query(`MATCH (n:SingleFileBatchRecord) RETURN n.value ORDER BY n.value`)
	if err != nil {
		t.Fatalf("read CONTINUE commits after reopen: %v", err)
	}
	if want := [][]any{{int64(1)}, {int64(2)}}; !reflect.DeepEqual(committed.Rows, want) {
		t.Fatalf("single-file CONTINUE commits after reopen = %#v, want %#v", committed.Rows, want)
	}
	failedCommits, err := reopened.Query(`MATCH (n:SingleFileFailBatchRecord) RETURN n.value ORDER BY n.value`)
	if err != nil {
		t.Fatalf("read FAIL prefix commits after reopen: %v", err)
	}
	if want := [][]any{{int64(3)}}; !reflect.DeepEqual(failedCommits.Rows, want) {
		t.Fatalf("single-file FAIL commits after reopen = %#v, want %#v", failedCommits.Rows, want)
	}
	retriedCommits, err := reopened.Query(`MATCH (n:SingleFileRetryRecord) RETURN n.value`)
	if err != nil || !reflect.DeepEqual(retriedCommits.Rows, [][]any{{int64(5)}}) {
		t.Fatalf("single-file retried batch after reopen = %#v, err=%v; want one persisted CREATE", retriedCommits, err)
	}
}

func TestBoltCypher25ValueTypeReportsNormalizedTypes(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()
	driver := newDriver(t, uri)
	defer driver.Close()
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer session.Close()

	result, err := session.Run(`CYPHER 25 RETURN
		valueType(42), valueType([date("2020-01-01")]), valueType([1, null]), valueType([]),
		valueType([[1], [true]]),
		valueType([vector([1.0, 2.0], 2, FLOAT32), vector([1, 2], 2, INTEGER8)]),
		valueType([vector([1, 2], 2, INTEGER8), vector([1.0, 2.0], 2, FLOAT32)])`, nil)
	if err != nil {
		t.Fatalf("run Cypher 25 valueType over Bolt: %v", err)
	}
	records, err := result.Collect()
	want := []any{
		"INTEGER NOT NULL", "LIST<DATE NOT NULL> NOT NULL", "LIST<INTEGER> NOT NULL", "LIST<NOTHING NOT NULL> NOT NULL",
		"LIST<LIST<BOOLEAN NOT NULL> NOT NULL | LIST<INTEGER NOT NULL> NOT NULL> NOT NULL",
		"LIST<VECTOR<INTEGER8>(2) NOT NULL | VECTOR<FLOAT32>(2) NOT NULL> NOT NULL",
		"LIST<VECTOR<INTEGER8>(2) NOT NULL | VECTOR<FLOAT32>(2) NOT NULL> NOT NULL",
	}
	if err != nil || len(records) != 1 || !reflect.DeepEqual(records[0].Values, want) {
		t.Fatalf("Cypher 25 valueType Bolt result = %#v, want %#v, err=%v", records, want, err)
	}
}

func TestBoltCypher25VectorTypePredicateIsVersionGatedOnSingleFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "vector-type-gate.gqlite")
	database, err := db.OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close() //nolint:errcheck
	server := NewServer(database, "graphdb 1.0")
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close() //nolint:errcheck
	go server.Serve(listener)
	driver := newDriver(t, fmt.Sprintf("bolt://127.0.0.1:%d", listener.Addr().(*net.TCPAddr).Port))
	defer driver.Close() //nolint:errcheck
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer session.Close() //nolint:errcheck

	result, err := session.Run(`CYPHER 25 RETURN [1, 2, 3] IS :: VECTOR AS isVector`, nil)
	if err != nil {
		t.Fatalf("Cypher 25 vector type predicate over standalone-file Bolt: %v", err)
	}
	records, err := result.Collect()
	if err != nil || len(records) != 1 || !reflect.DeepEqual(records[0].Values, []any{false}) {
		t.Fatalf("Cypher 25 vector type predicate Bolt result = %#v, err=%v; want [[false]]", records, err)
	}
	_, err = session.Run(`CYPHER 5 RETURN [1, 2, 3] IS :: VECTOR AS isVector`, nil)
	if err == nil || !strings.Contains(err.Error(), "requires Cypher 25") {
		t.Fatalf("Cypher 5 vector type predicate over standalone-file Bolt error = %v; want Cypher 25 version-gate error", err)
	}
}

func TestBoltExecutesAllReduceOverQuantifiedPathGroupVariable(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()
	driver := newDriver(t, uri)
	defer driver.Close()
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer session.Close()
	if _, err := session.Run(`CREATE (:Start {name: "S"})-[:LEADS]->(:Person {name: "A", age: 10})-[:KNOWS]->(:Person {name: "B", age: 20})-[:KNOWS]->(:Person {name: "C", age: 30})`, nil); err != nil {
		t.Fatalf("seed quantified path: %v", err)
	}
	query := `CYPHER 25 MATCH (root:Start)-[:LEADS]->(s:Person WHERE s.name = "A") (()-[:KNOWS]->(n:Person)){1,2}
		WHERE allReduce(acc = s.age, node IN n | acc + node.age, acc < 40)
		RETURN root.name, s.name, [node IN n | node.name] ORDER BY size(n)`
	result, err := session.Run(query, nil)
	if err != nil {
		t.Fatalf("run Bolt allReduce over group variable: %v", err)
	}
	records, err := result.Collect()
	if err != nil {
		t.Fatalf("collect Bolt allReduce rows: %v", err)
	}
	if len(records) != 1 || !reflect.DeepEqual(records[0].Values, []any{"S", "A", []any{"B"}}) {
		t.Fatalf("Bolt allReduce/group-variable rows = %#v; want [[S, A, [B]] ]", records)
	}
	mapAccumulator, err := session.Run(`CYPHER 25 RETURN allReduce(span = {}, value IN [2, 3, 4] | {previous: span.current, current: value}, span.previous IS NULL OR span.previous < span.current), allReduce(span = {}, value IN [2, 1] | {previous: span.current, current: value}, span.previous IS NULL OR span.previous < span.current)`, nil)
	if err != nil {
		t.Fatalf("run Bolt allReduce with a map accumulator: %v", err)
	}
	mapAccumulatorRecords, err := mapAccumulator.Collect()
	if err != nil || len(mapAccumulatorRecords) != 1 || !reflect.DeepEqual(mapAccumulatorRecords[0].Values, []any{true, false}) {
		t.Fatalf("Bolt allReduce map accumulator rows = %#v, err=%v; want [[true false]]", mapAccumulatorRecords, err)
	}
	if _, err := session.Run(`CYPHER 25 RETURN allReduce(acc = 0, value IN [1] | 'wrong type', true)`, nil); err == nil {
		t.Fatal("Bolt allReduce accepted a reducer result with a different type from its initial accumulator")
	}
	if _, err := session.Run(`CYPHER 25 RETURN allReduce(acc = [0], value IN [] | [item IN [value] | toString(item)], true)`, nil); err == nil {
		t.Fatal("Bolt allReduce accepted a list-comprehension reducer with a statically incompatible element type")
	}
	if _, err := session.Run(`CYPHER 25 WITH 0 AS seed RETURN allReduce(acc = seed, value IN [] | toString(value), true)`, nil); err == nil {
		t.Fatal("Bolt allReduce lost the accumulator type projected through WITH")
	}
	comprehensionResult, err := session.Run(`CYPHER 25 RETURN allReduce(acc = [''], value IN [] | [item IN [value] | toString(item)], true)`, nil)
	if err != nil {
		t.Fatalf("run Bolt allReduce with typed list-comprehension reducer: %v", err)
	}
	comprehensionRecords, err := comprehensionResult.Collect()
	if err != nil || len(comprehensionRecords) != 1 || !reflect.DeepEqual(comprehensionRecords[0].Values, []any{true}) {
		t.Fatalf("Bolt allReduce list-comprehension rows = %#v, err=%v; want [[true]]", comprehensionRecords, err)
	}
	aliasedResult, err := session.Run(`CYPHER 25 WITH 0 AS seed RETURN allReduce(acc = seed, value IN [] | seed, true)`, nil)
	if err != nil {
		t.Fatalf("run Bolt allReduce with a typed WITH alias: %v", err)
	}
	aliasedRecords, err := aliasedResult.Collect()
	if err != nil || len(aliasedRecords) != 1 || !reflect.DeepEqual(aliasedRecords[0].Values, []any{true}) {
		t.Fatalf("Bolt allReduce typed-alias rows = %#v, err=%v; want [[true]]", aliasedRecords, err)
	}
	optional, err := session.Run(`CYPHER 25 OPTIONAL MATCH (missing:Missing) (()-[:KNOWS]->(other:Person)){1,2} RETURN missing, other`, nil)
	if err != nil {
		t.Fatalf("run optional prefixed quantified path over Bolt: %v", err)
	}
	optionalRecords, err := optional.Collect()
	if err != nil || len(optionalRecords) != 1 || !reflect.DeepEqual(optionalRecords[0].Values, []any{nil, nil}) {
		t.Fatalf("optional prefixed quantified path rows = %#v, err=%v; want one null-extended row", optionalRecords, err)
	}
	if _, err := session.Run(`CREATE (:N {name: "QPA"})-[:QP_R]->(:N {name: "QPB"})-[:QP_S]->(:N {name: "QPC"})-[:QP_S]->(:N {name: "QPD"})`, nil); err != nil {
		t.Fatalf("seed adjacent quantified paths: %v", err)
	}
	concatenated, err := session.Run(`CYPHER 25 MATCH ((a:N)-[:QP_R]->(b:N)){1,2} ((x:N)-[:QP_S]->(y:N)){1,2} RETURN a[0].name, b[0].name, x[0].name, y[0].name, size(y) ORDER BY size(y)`, nil)
	if err != nil {
		t.Fatalf("run adjacent quantified paths over Bolt: %v", err)
	}
	concatenatedRows, err := concatenated.Collect()
	wantConcatenated := [][]any{{"QPA", "QPB", "QPB", "QPC", int64(1)}, {"QPA", "QPB", "QPB", "QPC", int64(2)}}
	if err != nil || len(concatenatedRows) != len(wantConcatenated) {
		t.Fatalf("Bolt adjacent quantified path records = %#v, err=%v", concatenatedRows, err)
	}
	for index := range wantConcatenated {
		if !reflect.DeepEqual(concatenatedRows[index].Values, wantConcatenated[index]) {
			t.Fatalf("Bolt adjacent quantified path row %d = %#v, want %#v", index, concatenatedRows[index].Values, wantConcatenated[index])
		}
	}
	suffix, err := session.Run(`PROFILE CYPHER 25 MATCH p = ((a:N {name: "QPA"})-[:QP_R]->(b:N)){1} ((x:N)-[:QP_S]->(y:N)){1} (tail:N)-[:QP_S]->(last:N) RETURN a[0].name, b[0].name, x[0].name, y[0].name, tail.name, last.name, length(p)`, nil)
	if err != nil {
		t.Fatalf("run fixed suffix after adjacent quantified paths over Bolt: %v", err)
	}
	suffixRows, err := suffix.Collect()
	wantSuffix := []any{"QPA", "QPB", "QPB", "QPC", "QPC", "QPD", int64(3)}
	if err != nil || len(suffixRows) != 1 || !reflect.DeepEqual(suffixRows[0].Values, wantSuffix) {
		t.Fatalf("Bolt quantified groups with fixed suffix = %#v, want %#v, err=%v", suffixRows, wantSuffix, err)
	}
	suffixSummary, err := suffix.Consume()
	if err != nil || boltFindProfileOperator(suffixSummary.Profile(), "Repeat(Trail)") == nil || boltFindProfileOperator(suffixSummary.Profile(), "Expand(All)") == nil {
		t.Fatalf("Bolt PROFILE omitted quantified group or fixed suffix expansion: %#v, err=%v", suffixSummary.Profile(), err)
	}
	if _, err := session.Run(`CREATE (:QPN {name: "QA"})-[:QPR]->(:QPN {name: "QB"})-[:QPR]->(:QPN {name: "QC"}), (:QPN {name: "QX"})-[:QPS]->(:QPN {name: "QY"})-[:QPS]->(:QPN {name: "QZ"})`, nil); err != nil {
		t.Fatalf("seed independent quantified paths: %v", err)
	}
	independent, err := session.Run(`PROFILE CYPHER 25 MATCH ((a:QPN)-[:QPR]->(b:QPN)){1,2}, ((x:QPN)-[:QPS]->(y:QPN)){1,2} RETURN a[0].name, x[0].name`, nil)
	if err != nil {
		t.Fatalf("run PROFILE for independent quantified paths: %v", err)
	}
	independentRows, err := independent.Collect()
	if err != nil || len(independentRows) != 9 {
		t.Fatalf("independent quantified path rows = %d, err=%v", len(independentRows), err)
	}
	independentSummary, err := independent.Consume()
	product := boltFindProfileOperator(independentSummary.Profile(), "CartesianProduct")
	if err != nil || product == nil || len(product.Children()) != 2 {
		t.Fatalf("Bolt PROFILE omitted quantified CartesianProduct: %#v, err=%v", independentSummary.Profile(), err)
	}
	for _, branch := range product.Children() {
		if !boltProfileContainsOperator(branch, "Repeat(Trail)") {
			t.Fatalf("Bolt CartesianProduct branch omitted its quantified expansion: %#v", product)
		}
	}
	retryResult, err := session.Run(`UNWIND [3, 4] AS value
		CALL (value) {
			CREATE (:RetryStatusBoltBatch {value: value})
			RETURN value AS written
		} IN TRANSACTIONS OF 1 ROW ON ERROR RETRY FOR 0 SECONDS REPORT STATUS AS status
		RETURN value, written, status.started, status.committed, status.errorMessage ORDER BY value`, nil)
	if err != nil {
		t.Fatalf("run RETRY REPORT STATUS batches over Bolt: %v", err)
	}
	retryRecords, err := retryResult.Collect()
	retryWant := [][]any{
		{int64(3), int64(3), true, true, nil},
		{int64(4), int64(4), true, true, nil},
	}
	if err != nil || len(retryRecords) != len(retryWant) {
		t.Fatalf("RETRY REPORT STATUS rows = %#v, err=%v", retryRecords, err)
	}
	for index := range retryWant {
		if !reflect.DeepEqual(retryRecords[index].Values, retryWant[index]) {
			t.Errorf("RETRY REPORT STATUS row %d = %#v, want %#v", index, retryRecords[index].Values, retryWant[index])
		}
	}
}

func TestBoltExplainReturnsPlanAndDoesNotExecuteWrites(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()
	driver := newDriver(t, uri)
	defer driver.Close()
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer session.Close()
	result, err := session.Run(`EXPLAIN CREATE (:ExplainOnly) RETURN 1 AS value`, nil)
	if err != nil {
		t.Fatal(err)
	}
	summary, err := result.Consume()
	if err != nil {
		t.Fatal(err)
	}
	plan := summary.Plan()
	if plan == nil || plan.Operator() != "ProduceResults" || len(plan.Children()) != 1 ||
		plan.Children()[0].Operator() != "Projection" || len(plan.Children()[0].Children()) != 1 ||
		plan.Children()[0].Children()[0].Operator() != "Create" {
		t.Fatalf("EXPLAIN plan = %#v", plan)
	}
	for key, want := range map[string]any{
		"planner": "COST", "planner-impl": "IDP", "runtime": "SLOTTED",
		"runtime-impl": "SLOTTED", "version": "CYPHER 5",
	} {
		if got := plan.Arguments()[key]; got != want {
			t.Errorf("Bolt EXPLAIN plan argument %q = %#v, want %#v", key, got, want)
		}
	}
	for _, runtime := range []string{"slotted", "pipelined"} {
		result, err := session.Run(`EXPLAIN CYPHER runtime=`+runtime+` RETURN 1 AS value`, nil)
		if err != nil {
			t.Fatalf("EXPLAIN with runtime=%s: %v", runtime, err)
		}
		summary, err := result.Consume()
		if err != nil {
			t.Fatalf("consume EXPLAIN runtime=%s: %v", runtime, err)
		}
		wantRuntime := strings.ToUpper(runtime)
		if got := summary.Plan().Arguments()["runtime"]; got != wantRuntime {
			t.Errorf("EXPLAIN runtime=%s metadata = %#v, want %s", runtime, got, wantRuntime)
		}
	}
	aliasedTopResult, err := session.Run(`EXPLAIN UNWIND [1, 2, 3] AS value RETURN value AS v ORDER BY v DESC LIMIT 2`, nil)
	if err != nil {
		t.Fatal(err)
	}
	aliasedTopSummary, err := aliasedTopResult.Consume()
	if err != nil {
		t.Fatal(err)
	}
	aliasedPlan := aliasedTopSummary.Plan()
	if aliasedPlan == nil || len(aliasedPlan.Children()) != 1 || aliasedPlan.Children()[0].Operator() != "Projection" {
		t.Fatalf("Bolt EXPLAIN omitted output projection around aliased Top: %#v", aliasedPlan)
	}
	outputProjection := aliasedPlan.Children()[0]
	if len(outputProjection.Children()) != 1 || outputProjection.Children()[0].Operator() != "Top" {
		t.Fatalf("Bolt EXPLAIN aliased output projection child = %#v", outputProjection)
	}
	topOperator := outputProjection.Children()[0]
	if topOperator.Arguments()["Details"] != "v DESC LIMIT 2" || len(topOperator.Children()) != 1 || topOperator.Children()[0].Operator() != "Projection" {
		t.Fatalf("Bolt EXPLAIN aliased Top operator = %#v", topOperator)
	}
	for _, test := range []struct {
		query, operator string
		wantRows        float64
	}{
		{`EXPLAIN UNWIND range(1, 100) AS value WITH value % 2 AS groupKey, count(value) AS total RETURN groupKey, total`, "EagerAggregation", math.Sqrt(10)},
		{`EXPLAIN UNWIND range(1, 100) AS value RETURN DISTINCT value`, "Distinct", 9.5},
	} {
		result, err := session.Run(test.query, nil)
		if err != nil {
			t.Fatalf("Bolt %s: %v", test.operator, err)
		}
		summary, err := result.Consume()
		if err != nil {
			t.Fatalf("consume Bolt %s: %v", test.operator, err)
		}
		operator := boltFindPlanOperator(summary.Plan(), test.operator)
		if operator == nil || operator.Arguments()["EstimatedRows"] != test.wantRows {
			t.Fatalf("Bolt %s estimated rows = %#v, want %v; plan=%#v", test.operator, operator, test.wantRows, summary.Plan())
		}
	}
	aliasedProfileResult, err := session.Run(`PROFILE UNWIND [1, 2, 3] AS value RETURN value AS v ORDER BY v DESC LIMIT 2`, nil)
	if err != nil {
		t.Fatal(err)
	}
	aliasedProfileSummary, err := aliasedProfileResult.Consume()
	if err != nil {
		t.Fatal(err)
	}
	aliasedProfile := aliasedProfileSummary.Profile()
	if aliasedProfile == nil || len(aliasedProfile.Children()) != 1 || aliasedProfile.Children()[0].Operator() != "Projection" {
		t.Fatalf("Bolt PROFILE omitted aliased output projection: %#v", aliasedProfile)
	}
	profiledOutput := aliasedProfile.Children()[0]
	profiledTop := profiledOutput.Children()[0]
	profiledInputProjection := profiledTop.Children()[0]
	if profiledOutput.Records() != 2 || profiledTop.Records() != 2 || profiledInputProjection.Records() != 3 {
		t.Fatalf("Bolt PROFILE alias/Top rows = output:%d top:%d input:%d", profiledOutput.Records(), profiledTop.Records(), profiledInputProjection.Records())
	}
	withAliasResult, err := session.Run(`EXPLAIN UNWIND [1, 2, 3] AS value WITH value AS v ORDER BY v DESC LIMIT 2 RETURN v`, nil)
	if err != nil {
		t.Fatalf("Bolt EXPLAIN WITH alias and Top: %v", err)
	}
	withAliasPlan, err := withAliasResult.Consume()
	if err != nil {
		t.Fatalf("consume Bolt EXPLAIN WITH alias and Top: %v", err)
	}
	withPlan := withAliasPlan.Plan()
	if withPlan == nil || len(withPlan.Children()) != 1 || withPlan.Children()[0].Operator() != "Projection" {
		t.Fatalf("Bolt EXPLAIN omitted WITH output projection: %#v", withPlan)
	}
	withTop := withPlan.Children()[0].Children()[0]
	if withTop.Operator() != "Top" || withTop.Arguments()["Details"] != "v DESC LIMIT 2" || len(withTop.Children()) != 1 || withTop.Children()[0].Operator() != "Projection" {
		t.Fatalf("Bolt EXPLAIN WITH alias/Top pipeline = %#v", withPlan)
	}
	withProfileResult, err := session.Run(`PROFILE UNWIND [1, 2, 3] AS value WITH value AS v ORDER BY v DESC LIMIT 2 RETURN v`, nil)
	if err != nil {
		t.Fatalf("Bolt PROFILE WITH alias and Top: %v", err)
	}
	withRows, err := withProfileResult.Collect()
	if err != nil {
		t.Fatalf("collect Bolt PROFILE WITH alias and Top results: %v", err)
	}
	if len(withRows) != 2 || withRows[0].Values[0] != int64(3) || withRows[1].Values[0] != int64(2) {
		t.Fatalf("Bolt WITH alias/Top rows = %#v, want [[3] [2]]", withRows)
	}
	withProfileSummary, err := withProfileResult.Consume()
	if err != nil {
		t.Fatalf("consume Bolt PROFILE WITH alias and Top: %v", err)
	}
	withProfile := withProfileSummary.Profile()
	if withProfile == nil || len(withProfile.Children()) != 1 || withProfile.Children()[0].Operator() != "Projection" {
		t.Fatalf("Bolt PROFILE omitted WITH output projection: %#v", withProfile)
	}
	withProfileTop := withProfile.Children()[0].Children()[0]
	if withProfileTop.Records() != 2 || len(withProfileTop.Children()) != 1 || withProfileTop.Children()[0].Records() != 3 {
		t.Fatalf("Bolt PROFILE WITH alias/Top rows = %#v", withProfile)
	}
	check, err := session.Run(`MATCH (n:ExplainOnly) RETURN count(n)`, nil)
	if err != nil {
		t.Fatal(err)
	}
	count, err := check.Single()
	if err != nil || count.Values[0] != int64(0) {
		t.Fatalf("EXPLAIN side effect check = %#v, err=%v", count, err)
	}
	profileResult, err := session.Run(`PROFILE RETURN 2 AS value`, nil)
	if err != nil {
		t.Fatal(err)
	}
	profileSummary, err := profileResult.Consume()
	if err != nil {
		t.Fatal(err)
	}
	profile := profileSummary.Profile()
	if profile == nil || profile.Operator() != "ProduceResults" || profile.Records() != 1 {
		t.Fatalf("Bolt PROFILE summary = %#v", profile)
	}
	seed, err := session.Run(`CREATE (:ProfileHit {value: 1}), (:ProfileHit {value: 2})`, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := seed.Consume(); err != nil {
		t.Fatal(err)
	}
	hitResult, err := session.Run(`PROFILE MATCH (n:ProfileHit) RETURN n.value AS value`, nil)
	if err != nil {
		t.Fatal(err)
	}
	hitSummary, err := hitResult.Consume()
	if err != nil {
		t.Fatal(err)
	}
	hitProfile := hitSummary.Profile()
	if hitProfile == nil || hitProfile.Operator() != "ProduceResults" || hitProfile.DbHits() != 0 || len(hitProfile.Children()) != 1 || hitProfile.Children()[0].Operator() != "Projection" || hitProfile.Children()[0].DbHits() != 2 {
		t.Fatalf("Bolt PROFILE dbHits summary = %#v", hitProfile)
	}
	if len(hitProfile.Children()[0].Children()) != 1 || hitProfile.Children()[0].Children()[0].Operator() != "NodeByLabelScan" {
		t.Fatalf("Bolt PROFILE omitted the source scan below the result projection: %#v", hitProfile)
	}
	pathSeed, err := session.Run(`CREATE (:PlanStart {name: "start"})-[:PLAN_LINK]->(:PlanEnd {name: "end"})`, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pathSeed.Consume(); err != nil {
		t.Fatal(err)
	}
	explained, err := session.Run(`EXPLAIN MATCH (a:PlanStart)-[r:PLAN_LINK]->(b:PlanEnd) RETURN b.name`, nil)
	if err != nil {
		t.Fatal(err)
	}
	explainSummary, err := explained.Consume()
	if err != nil {
		t.Fatal(err)
	}
	plan = explainSummary.Plan()
	if plan == nil || !boltPlanContainsOperator(plan, "DirectedRelationshipTypeScan") || !boltPlanContainsOperator(plan, "Filter") {
		t.Fatalf("Bolt EXPLAIN omitted fixed relationship type scan or endpoint filter: %#v", plan)
	}
	pathProfileResult, err := session.Run(`PROFILE MATCH (a:PlanStart)-[r:PLAN_LINK]->(b:PlanEnd) RETURN b.name`, nil)
	if err != nil {
		t.Fatal(err)
	}
	pathProfileSummary, err := pathProfileResult.Consume()
	if err != nil {
		t.Fatal(err)
	}
	pathProfile := pathProfileSummary.Profile()
	if pathProfile == nil || !boltProfileContainsOperator(pathProfile, "DirectedRelationshipTypeScan") || !boltProfileContainsOperator(pathProfile, "Filter") {
		t.Fatalf("Bolt PROFILE omitted fixed relationship type scan or endpoint filter: %#v", pathProfile)
	}
	productSeed, err := session.Run(`CREATE (:IndependentRoot {name: "first"}), (:IndependentRoot {name: "second"}), (:IndependentRoot {name: "linked"})-[:INDEPENDENT_LINK]->(:IndependentEnd {name: "end"})`, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := productSeed.Consume(); err != nil {
		t.Fatal(err)
	}
	independentQuery := `MATCH (p:IndependentRoot), (a:IndependentRoot)-[r:INDEPENDENT_LINK]->(b:IndependentEnd) RETURN p.name, a.name, b.name`
	productExplain, err := session.Run(`EXPLAIN `+independentQuery, nil)
	if err != nil {
		t.Fatalf("Bolt EXPLAIN disconnected relationship patterns: %v", err)
	}
	productExplainSummary, err := productExplain.Consume()
	if err != nil {
		t.Fatalf("consume Bolt EXPLAIN disconnected relationship patterns: %v", err)
	}
	productPlan := boltFindPlanOperator(productExplainSummary.Plan(), "CartesianProduct")
	if productPlan == nil || !boltPlanContainsOperator(productPlan, "DirectedRelationshipTypeScan") || !boltPlanContainsOperator(productPlan, "Filter") {
		t.Fatalf("Bolt EXPLAIN omitted the independent relationship scan/filter under CartesianProduct: %#v", productExplainSummary.Plan())
	}
	productProfileResult, err := session.Run(`PROFILE `+independentQuery, nil)
	if err != nil {
		t.Fatalf("Bolt PROFILE disconnected relationship patterns: %v", err)
	}
	productRows, err := productProfileResult.Collect()
	if err != nil || len(productRows) != 3 {
		t.Fatalf("Bolt PROFILE disconnected relationship rows = %#v, err=%v; want 3", productRows, err)
	}
	productProfileSummary, err := productProfileResult.Consume()
	if err != nil {
		t.Fatalf("consume Bolt PROFILE disconnected relationship patterns: %v", err)
	}
	profiledProduct := boltFindProfileOperator(productProfileSummary.Profile(), "CartesianProduct")
	profiledScan := boltFindProfileOperator(productProfileSummary.Profile(), "DirectedRelationshipTypeScan")
	profiledFilter := boltFindProfileOperator(productProfileSummary.Profile(), "Filter")
	if profiledProduct == nil || profiledProduct.Records() != 3 || profiledProduct.DbHits() != 0 || profiledScan == nil || profiledScan.DbHits() == 0 || profiledFilter == nil || profiledFilter.Records() != 1 {
		t.Fatalf("Bolt PROFILE omitted product cardinality, relationship-type scan, or endpoint-filter rows: %#v", productProfileSummary.Profile())
	}
	quantifiedSeed, err := session.Run(`CREATE (:PlanQuantified {name: "a"})-[:PLAN_NEXT]->(:PlanQuantified {name: "b"})-[:PLAN_NEXT]->(:PlanQuantified {name: "c"})`, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := quantifiedSeed.Consume(); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		query, operator string
	}{
		{`MATCH (a:PlanQuantified)-[r:PLAN_NEXT*1..2]->(b:PlanQuantified) RETURN b.name`, "VarLengthExpand(All)"},
		{`MATCH ((a:PlanQuantified)-[:PLAN_NEXT]->(b:PlanQuantified)){2} RETURN size(a)`, "Repeat(Trail)"},
	} {
		explained, err := session.Run(`EXPLAIN `+test.query, nil)
		if err != nil {
			t.Fatalf("Bolt EXPLAIN %s: %v", test.operator, err)
		}
		explainSummary, err := explained.Consume()
		if err != nil {
			t.Fatalf("consume Bolt EXPLAIN %s: %v", test.operator, err)
		}
		if plan := explainSummary.Plan(); plan == nil || !boltPlanContainsOperator(plan, test.operator) || !boltPlanContainsOperator(plan, "NodeByLabelScan") {
			t.Fatalf("Bolt EXPLAIN omitted %s or its source scan: %#v", test.operator, plan)
		}
		profiled, err := session.Run(`PROFILE `+test.query, nil)
		if err != nil {
			t.Fatalf("Bolt PROFILE %s: %v", test.operator, err)
		}
		profileSummary, err := profiled.Consume()
		if err != nil {
			t.Fatalf("consume Bolt PROFILE %s: %v", test.operator, err)
		}
		profile := profileSummary.Profile()
		if profile == nil || !boltProfileContainsOperator(profile, test.operator) || !boltProfileContainsOperator(profile, "NodeByLabelScan") {
			t.Fatalf("Bolt PROFILE omitted %s or its source scan: %#v", test.operator, profile)
		}
	}
	for _, test := range []struct {
		query, operator string
		rows            int64
		innerOperator   string
		innerRows       int64
	}{
		{query: `PROFILE RETURN 1 AS value UNION RETURN 2 AS value`, operator: "Union", rows: 2},
		{query: `PROFILE RETURN 1 AS value UNION ALL RETURN 2 AS value`, operator: "UnionAll", rows: 2},
		{query: `PROFILE CYPHER 25 { RETURN 1 AS value UNION DISTINCT RETURN 2 AS value } UNION ALL RETURN 3 AS value`, operator: "UnionAll", rows: 3, innerOperator: "Union", innerRows: 2},
	} {
		result, err := session.Run(test.query, nil)
		if err != nil {
			t.Fatalf("Bolt %s: %v", test.operator, err)
		}
		summary, err := result.Consume()
		if err != nil {
			t.Fatalf("consume Bolt %s: %v", test.operator, err)
		}
		profile := summary.Profile()
		if profile == nil || profile.Operator() != test.operator || profile.DbHits() != 0 || profile.Records() != test.rows {
			t.Errorf("Bolt %s profile root = %#v, want %d rows and zero graph hits", test.operator, profile, test.rows)
			continue
		}
		if test.innerOperator != "" {
			children := profile.Children()
			if len(children) != 2 || children[0].Operator() != test.innerOperator || children[0].Records() != test.innerRows {
				t.Errorf("Bolt nested %s profile = %#v, want %s with %d rows", test.operator, children, test.innerOperator, test.innerRows)
			}
		}
	}
	readUnion, err := session.Run(`PROFILE MATCH (n:ProfileHit) RETURN n.value AS value UNION MATCH (n:ProfileHit) RETURN n.value AS value`, nil)
	if err != nil {
		t.Fatal(err)
	}
	readUnionSummary, err := readUnion.Consume()
	if err != nil {
		t.Fatal(err)
	}
	readUnionProfile := readUnionSummary.Profile()
	var unionTreeHits func(neo4j.ProfiledPlan) int64
	unionTreeHits = func(plan neo4j.ProfiledPlan) int64 {
		total := plan.DbHits()
		for _, child := range plan.Children() {
			total += unionTreeHits(child)
		}
		return total
	}
	if readUnionProfile == nil || readUnionProfile.Operator() != "Union" || readUnionProfile.DbHits() != 0 || unionTreeHits(readUnionProfile) == 0 {
		t.Fatalf("Bolt read UNION profile counters are not attributed to child operators: %#v", readUnionProfile)
	}
}

func TestBoltPlanExposesFilterAndSortAboveProjection(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()
	driver := newDriver(t, uri)
	defer driver.Close()
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer session.Close()
	seed, err := session.Run(`CREATE (:PlanShape {age: 37}), (:PlanShape {age: 17})`, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := seed.Consume(); err != nil {
		t.Fatal(err)
	}
	query := `MATCH (n:PlanShape) WHERE n.age > 18 RETURN n.age AS age ORDER BY age`
	for _, mode := range []string{"EXPLAIN", "PROFILE"} {
		result, err := session.Run(mode+" "+query, nil)
		if err != nil {
			t.Fatalf("%s query: %v", mode, err)
		}
		summary, err := result.Consume()
		if err != nil {
			t.Fatalf("consume %s: %v", mode, err)
		}
		var chain []string
		if mode == "PROFILE" {
			profile := summary.Profile()
			if profile == nil {
				t.Fatal("Bolt PROFILE omitted profile tree")
			}
			sort := profile.Children()[0]
			projection := sort.Children()[0]
			filter := projection.Children()[0]
			scan := filter.Children()[0]
			if scan.Operator() != "NodeByLabelScan" || scan.Records() != 2 || scan.DbHits() != 3 || filter.Records() != 1 || filter.DbHits() != 2 {
				t.Fatalf("Bolt PROFILE scan/filter rows+hits = %s:%d/%d / %s:%d/%d, want 2/3 and 1/2", scan.Operator(), scan.Records(), scan.DbHits(), filter.Operator(), filter.Records(), filter.DbHits())
			}
			chain = append(chain, profile.Operator())
			children := profile.Children()
			for len(children) == 1 {
				chain = append(chain, children[0].Operator())
				children = children[0].Children()
			}
		} else {
			plan := summary.Plan()
			if plan == nil {
				t.Fatal("Bolt EXPLAIN omitted plan tree")
			}
			chain = append(chain, plan.Operator())
			children := plan.Children()
			for len(children) == 1 {
				chain = append(chain, children[0].Operator())
				children = children[0].Children()
			}
		}
		if want := []string{"ProduceResults", "Sort", "Projection", "Filter", "NodeByLabelScan"}; !reflect.DeepEqual(chain, want) {
			t.Fatalf("%s operator chain = %v, want %v", mode, chain, want)
		}
	}
}

func TestBoltExplainAndProfileEstimateInlineRelationshipPredicates(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()
	driver := newDriver(t, uri)
	defer driver.Close()
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer session.Close()

	seed, err := session.Run(`CREATE (a:Station)-[:KNOWS {weight: 1}]->(b:Station), (a)-[:KNOWS {weight: 7}]->(b), (a)-[:KNOWS {weight: 12}]->(b)`, nil)
	if err != nil {
		t.Fatalf("seed inline-predicate relationships: %v", err)
	}
	if _, err := seed.Consume(); err != nil {
		t.Fatalf("consume relationship seed: %v", err)
	}
	query := `CYPHER 25 MATCH ()-[r:KNOWS WHERE r.weight > 5]-() RETURN r`

	explained, err := session.Run("EXPLAIN "+query, nil)
	if err != nil {
		t.Fatalf("EXPLAIN inline relationship predicate: %v", err)
	}
	explainSummary, err := explained.Consume()
	if err != nil {
		t.Fatalf("consume inline-predicate EXPLAIN: %v", err)
	}
	explainExpansion := boltFindPlanOperator(explainSummary.Plan(), "Expand(All)")
	explainFilter := boltFindPlanOperator(explainSummary.Plan(), "Filter")
	if explainExpansion == nil || explainFilter == nil || explainExpansion.Arguments()["EstimatedRows"] != float64(4) || explainFilter.Arguments()["EstimatedRows"] != float64(4) {
		t.Fatalf("EXPLAIN inline-predicate estimates were missing or filtered twice: expand=%#v filter=%#v plan=%#v", explainExpansion, explainFilter, explainSummary.Plan())
	}

	profiled, err := session.Run("PROFILE "+query, nil)
	if err != nil {
		t.Fatalf("PROFILE inline relationship predicate: %v", err)
	}
	rows, err := profiled.Collect()
	if err != nil || len(rows) != 4 {
		t.Fatalf("inline relationship PROFILE rows=%d err=%v, want four undirected matches", len(rows), err)
	}
	profileSummary, err := profiled.Consume()
	if err != nil {
		t.Fatalf("consume inline-predicate PROFILE: %v", err)
	}
	profileExpansion := boltFindProfileOperator(profileSummary.Profile(), "Expand(All)")
	profileFilter := boltFindProfileOperator(profileSummary.Profile(), "Filter")
	if profileExpansion == nil || profileFilter == nil || profileExpansion.Records() != 4 || profileFilter.Records() != 4 {
		t.Fatalf("PROFILE inline-predicate rows were attributed incorrectly: expand=%#v filter=%#v plan=%#v", profileExpansion, profileFilter, profileSummary.Profile())
	}
}

func TestBoltUndirectedRelationshipTypeScanPreservesRowsAndProfile(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()
	driver := newDriver(t, uri)
	defer driver.Close()
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer session.Close()

	seed, err := session.Run(`CREATE (a:Station {name: 'A'})-[:KNOWS]->(b:Station {name: 'B'}), (b)-[:KNOWS]->(b), (c:Station {name: 'C'})-[:LIKES]->(:Station {name: 'D'}), (:Station {name: 'E'})-[:OTHER]->(:Station {name: 'F'})`, nil)
	if err != nil {
		t.Fatalf("seed undirected relationship scan: %v", err)
	}
	if _, err := seed.Consume(); err != nil {
		t.Fatalf("consume undirected scan seed: %v", err)
	}
	query := `CYPHER 25 MATCH (a:Station)-[:KNOWS]-(b:Station) RETURN a.name AS a, b.name AS b ORDER BY a, b`

	explained, err := session.Run("EXPLAIN "+query, nil)
	if err != nil {
		t.Fatalf("EXPLAIN undirected relationship scan: %v", err)
	}
	explainSummary, err := explained.Consume()
	if err != nil {
		t.Fatalf("consume undirected scan EXPLAIN: %v", err)
	}
	scan := boltFindPlanOperator(explainSummary.Plan(), "UndirectedRelationshipTypeScan")
	if scan == nil || scan.Arguments()["EstimatedRows"] != float64(6) {
		t.Fatalf("Bolt EXPLAIN undirected relationship scan = %#v, plan=%#v", scan, explainSummary.Plan())
	}

	profiled, err := session.Run("PROFILE "+query, nil)
	if err != nil {
		t.Fatalf("PROFILE undirected relationship scan: %v", err)
	}
	records, err := profiled.Collect()
	want := [][]any{{"A", "B"}, {"B", "A"}, {"B", "B"}}
	if err != nil || len(records) != len(want) {
		t.Fatalf("Bolt undirected scan returned %d rows, err=%v; want %d", len(records), err, len(want))
	}
	for index, record := range records {
		if !reflect.DeepEqual(record.Values, want[index]) {
			t.Fatalf("Bolt undirected scan row %d = %#v, want %#v", index, record.Values, want[index])
		}
	}
	profileSummary, err := profiled.Consume()
	if err != nil {
		t.Fatalf("consume undirected scan PROFILE: %v", err)
	}
	profile := boltFindProfileOperator(profileSummary.Profile(), "UndirectedRelationshipTypeScan")
	if profile == nil || profile.Records() != 3 || profile.DbHits() != 3 {
		t.Fatalf("Bolt PROFILE undirected scan metrics = %#v, want 3 oriented rows, 2 relationship reads, and 1 type-token lookup", profile)
	}

	unionQuery := `CYPHER 25 MATCH (a:Station)-[:KNOWS|LIKES]-(b:Station) RETURN a.name AS a, b.name AS b ORDER BY a, b`
	unionExplain, err := session.Run("EXPLAIN "+unionQuery, nil)
	if err != nil {
		t.Fatalf("EXPLAIN union relationship types: %v", err)
	}
	unionExplainSummary, err := unionExplain.Consume()
	if err != nil {
		t.Fatalf("consume union-type EXPLAIN: %v", err)
	}
	if boltCountPlanOperators(unionExplainSummary.Plan(), "UndirectedUnionRelationshipTypesScan") != 1 || boltFindPlanOperator(unionExplainSummary.Plan(), "Distinct") != nil {
		t.Fatalf("Bolt EXPLAIN union relationship types did not expose one union scan: %#v", unionExplainSummary.Plan())
	}
	unionProfiled, err := session.Run("PROFILE "+unionQuery, nil)
	if err != nil {
		t.Fatalf("PROFILE union relationship types: %v", err)
	}
	unionRecords, err := unionProfiled.Collect()
	unionWant := [][]any{{"A", "B"}, {"B", "A"}, {"B", "B"}, {"C", "D"}, {"D", "C"}}
	if err != nil || len(unionRecords) != len(unionWant) {
		t.Fatalf("Bolt union-type rows=%d err=%v; want %d", len(unionRecords), err, len(unionWant))
	}
	for index, record := range unionRecords {
		if !reflect.DeepEqual(record.Values, unionWant[index]) {
			t.Fatalf("Bolt union-type row %d = %#v, want %#v", index, record.Values, unionWant[index])
		}
	}
	unionSummary, err := unionProfiled.Consume()
	if err != nil {
		t.Fatalf("consume union-type PROFILE: %v", err)
	}
	unionProfile := boltFindProfileOperator(unionSummary.Profile(), "UndirectedUnionRelationshipTypesScan")
	if unionProfile == nil || unionProfile.Records() != 5 || unionProfile.DbHits() != 5 || boltFindProfileOperator(unionSummary.Profile(), "Distinct") != nil {
		t.Fatalf("Bolt union-type PROFILE = %#v; want 5 rows, 3 relationship reads, and 2 type-token lookups", unionProfile)
	}

	dynamicQuery := `CYPHER 25 MATCH (a:Station)-[r:$( $reltype )]-(b:Station) RETURN a.name AS a, b.name AS b ORDER BY a, b`
	dynamicProfiled, err := session.Run("PROFILE "+dynamicQuery, map[string]any{"reltype": "KNOWS"})
	if err != nil {
		t.Fatalf("PROFILE dynamic relationship type parameter: %v", err)
	}
	dynamicRecords, err := dynamicProfiled.Collect()
	dynamicWant := [][]any{{"A", "B"}, {"B", "A"}, {"B", "B"}}
	if err != nil || len(dynamicRecords) != len(dynamicWant) {
		t.Fatalf("Bolt dynamic-type rows=%d err=%v; want %d", len(dynamicRecords), err, len(dynamicWant))
	}
	for index, record := range dynamicRecords {
		if !reflect.DeepEqual(record.Values, dynamicWant[index]) {
			t.Fatalf("Bolt dynamic-type row %d = %#v, want %#v", index, record.Values, dynamicWant[index])
		}
	}
	dynamicSummary, err := dynamicProfiled.Consume()
	if err != nil {
		t.Fatalf("consume dynamic-type PROFILE: %v", err)
	}
	dynamicProfile := boltFindProfileOperator(dynamicSummary.Profile(), "UndirectedRelationshipTypeScan")
	if dynamicProfile == nil || dynamicProfile.Records() != 3 || dynamicProfile.DbHits() != 3 {
		t.Fatalf("Bolt dynamic-type PROFILE metrics = %#v", dynamicProfile)
	}
}

func TestBoltProfileReordersSharedVariableJoinsAndKeepsExpressionDependencies(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()
	driver := newDriver(t, uri)
	defer driver.Close()
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer session.Close()

	for index := 0; index < 12; index++ {
		seed, err := session.Run(`CREATE (common:CommonSource)-[:LINK]->(:JoinTarget {id: $id})`, map[string]any{"id": index})
		if err != nil {
			t.Fatalf("seed common join branch %d: %v", index, err)
		}
		if _, err := seed.Consume(); err != nil {
			t.Fatalf("consume common join seed %d: %v", index, err)
		}
	}
	seed, err := session.Run(`MATCH (target:JoinTarget {id: 0}) CREATE (:RareSource)-[:LINK]->(target)`, nil)
	if err != nil {
		t.Fatalf("seed rare join branch: %v", err)
	}
	if _, err := seed.Consume(); err != nil {
		t.Fatalf("consume rare join seed: %v", err)
	}

	joinQuery := `MATCH (common:CommonSource)-[:LINK]->(target), (rare:RareSource)-[:LINK]->(target) RETURN common, rare, target`
	joinResult, err := session.Run("PROFILE "+joinQuery, nil)
	if err != nil {
		t.Fatalf("PROFILE shared-variable join: %v", err)
	}
	joinRecords, err := joinResult.Collect()
	if err != nil || len(joinRecords) != 1 {
		t.Fatalf("shared-variable join rows=%d err=%v, want one result", len(joinRecords), err)
	}
	joinSummary, err := joinResult.Consume()
	if err != nil {
		t.Fatalf("consume shared-variable join profile: %v", err)
	}
	joinProfile := joinSummary.Profile()
	if joinProfile == nil {
		t.Fatal("Bolt PROFILE omitted shared-variable join plan")
	}
	var rareScan, commonScan neo4j.ProfiledPlan
	var scanDetails []string
	var profileTree []string
	var visit func(neo4j.ProfiledPlan)
	visit = func(plan neo4j.ProfiledPlan) {
		if plan == nil {
			return
		}
		profileTree = append(profileTree, fmt.Sprintf("%s %v rows=%d", plan.Operator(), plan.Arguments(), plan.Records()))
		if plan.Operator() == "NodeByLabelScan" {
			details := fmt.Sprint(plan.Arguments()["Details"])
			scanDetails = append(scanDetails, details)
			if strings.Contains(details, "rare:RareSource") {
				rareScan = plan
			}
			if strings.Contains(details, "common:CommonSource") {
				commonScan = plan
			}
		}
		for _, child := range plan.Children() {
			visit(child)
		}
	}
	visit(joinProfile)
	if rareScan == nil || commonScan != nil {
		t.Fatalf("Bolt PROFILE does not seed the shared-variable join from its selective rare label scan (rare=%#v details=%v tree=%v)", rareScan, scanDetails, profileTree)
	}

	for index := 0; index < 8; index++ {
		seed, err := session.Run(`CREATE (:MultiHopCommon)-[:FIRST]->(:MultiHopMiddle)-[:SECOND]->(:MultiHopTarget {id: $id})`, map[string]any{"id": index})
		if err != nil {
			t.Fatalf("seed multi-hop branch %d: %v", index, err)
		}
		if _, err := seed.Consume(); err != nil {
			t.Fatalf("consume multi-hop seed %d: %v", index, err)
		}
	}
	seed, err = session.Run(`MATCH (target:MultiHopTarget {id: 0}) CREATE (:MultiHopRare)-[:LINK]->(target)`, nil)
	if err != nil {
		t.Fatalf("seed rare multi-hop branch: %v", err)
	}
	if _, err := seed.Consume(); err != nil {
		t.Fatalf("consume rare multi-hop seed: %v", err)
	}
	multiHopResult, err := session.Run(`PROFILE MATCH (common:MultiHopCommon)-[:FIRST]->()-[:SECOND]->(target), (rare:MultiHopRare)-[:LINK]->(target) RETURN common, rare, target`, nil)
	if err != nil {
		t.Fatalf("PROFILE fixed multi-hop shared-variable join: %v", err)
	}
	multiHopRecords, err := multiHopResult.Collect()
	if err != nil || len(multiHopRecords) != 1 {
		t.Fatalf("multi-hop shared-variable join rows=%d err=%v, want one result", len(multiHopRecords), err)
	}
	multiHopSummary, err := multiHopResult.Consume()
	if err != nil || multiHopSummary.Profile() == nil {
		t.Fatalf("consume multi-hop shared-variable profile: summary=%v err=%v", multiHopSummary, err)
	}

	for index := 0; index < 10; index++ {
		seed, err := session.Run(`CREATE (:InteriorAnchorCommon)-[:LINK]->(:InteriorAnchorTarget {id: $id})`, map[string]any{"id": index})
		if err != nil {
			t.Fatalf("seed interior-anchor branch %d: %v", index, err)
		}
		if _, err := seed.Consume(); err != nil {
			t.Fatalf("consume interior-anchor seed %d: %v", index, err)
		}
	}
	seed, err = session.Run(`MATCH (target:InteriorAnchorTarget {id: 0}) CREATE (:InteriorAnchorRare)-[:FIRST]->(target)<-[:SECOND]-()`, nil)
	if err != nil {
		t.Fatalf("seed interior-anchor path: %v", err)
	}
	if _, err := seed.Consume(); err != nil {
		t.Fatalf("consume interior-anchor path seed: %v", err)
	}
	interiorResult, err := session.Run(`PROFILE MATCH (common:InteriorAnchorCommon)-[:LINK]->(target), (rare:InteriorAnchorRare)-[:FIRST]->(target)<-[:SECOND]-() RETURN common, rare, target`, nil)
	if err != nil {
		t.Fatalf("PROFILE shared interior-anchor join: %v", err)
	}
	interiorRecords, err := interiorResult.Collect()
	if err != nil || len(interiorRecords) != 1 {
		t.Fatalf("shared interior-anchor join rows=%d err=%v, want one result", len(interiorRecords), err)
	}
	interiorSummary, err := interiorResult.Consume()
	if err != nil || interiorSummary.Profile() == nil {
		t.Fatalf("consume interior-anchor profile: summary=%v err=%v", interiorSummary, err)
	}

	seed, err = session.Run(`CREATE (a:MultiAnchorNode {key: 'a'}), (b:MultiAnchorNode {key: 'b'}), (tail:MultiAnchorNode {key: 'tail'}), (rare:MultiAnchorRare)-[:ROUTE]->(a)-[:ROUTE]->(b)-[:ROUTE]->(tail)`, nil)
	if err != nil {
		t.Fatalf("seed multi-anchor rare path: %v", err)
	}
	if _, err := seed.Consume(); err != nil {
		t.Fatalf("consume multi-anchor rare path seed: %v", err)
	}
	for index := 0; index < 12; index++ {
		seed, err := session.Run(`MATCH (a:MultiAnchorNode {key: 'a'}) CREATE (:MultiAnchorBroad)-[:LINK]->(a)`, nil)
		if err != nil {
			t.Fatalf("seed multi-anchor broad branch %d: %v", index, err)
		}
		if _, err := seed.Consume(); err != nil {
			t.Fatalf("consume multi-anchor broad branch %d: %v", index, err)
		}
	}
	for index := 0; index < 6; index++ {
		seed, err := session.Run(`MATCH (b:MultiAnchorNode {key: 'b'}) CREATE (:MultiAnchorMedium)-[:LINK]->(b)`, nil)
		if err != nil {
			t.Fatalf("seed multi-anchor medium branch %d: %v", index, err)
		}
		if _, err := seed.Consume(); err != nil {
			t.Fatalf("consume multi-anchor medium branch %d: %v", index, err)
		}
	}
	multiAnchorResult, err := session.Run(`PROFILE MATCH (broad:MultiAnchorBroad)-[:LINK]->(a), (medium:MultiAnchorMedium)-[:LINK]->(b), (rare:MultiAnchorRare)-[:ROUTE]->(a)-[:ROUTE]->(b)-[:ROUTE]->() RETURN broad, medium, rare, a, b`, nil)
	if err != nil {
		t.Fatalf("PROFILE shared multi-anchor join: %v", err)
	}
	multiAnchorRecords, err := multiAnchorResult.Collect()
	if err != nil || len(multiAnchorRecords) != 72 {
		t.Fatalf("shared multi-anchor join rows=%d err=%v, want 12*6", len(multiAnchorRecords), err)
	}
	multiAnchorSummary, err := multiAnchorResult.Consume()
	if err != nil || multiAnchorSummary.Profile() == nil {
		t.Fatalf("consume shared multi-anchor profile: summary=%v err=%v", multiAnchorSummary, err)
	}
	var foundMultiAnchorRareScan bool
	var inspectMultiAnchorPlan func(neo4j.ProfiledPlan)
	inspectMultiAnchorPlan = func(plan neo4j.ProfiledPlan) {
		if plan == nil {
			return
		}
		if plan.Operator() == "NodeByLabelScan" && strings.Contains(fmt.Sprint(plan.Arguments()["Details"]), "rare:MultiAnchorRare") {
			foundMultiAnchorRareScan = true
		}
		for _, child := range plan.Children() {
			inspectMultiAnchorPlan(child)
		}
	}
	inspectMultiAnchorPlan(multiAnchorSummary.Profile())
	if !foundMultiAnchorRareScan {
		t.Fatalf("Bolt PROFILE omitted the selective scan for the shared multi-anchor path: %#v", multiAnchorSummary.Profile())
	}
	seed, err = session.Run(`CREATE (target:QuantifiedJoinTarget), (rare:QuantifiedJoinRare)-[:KNOWS]->(:QuantifiedJoinMiddle)-[:KNOWS]->(target)`, nil)
	if err != nil {
		t.Fatalf("seed quantified shared-endpoint path: %v", err)
	}
	if _, err := seed.Consume(); err != nil {
		t.Fatalf("consume quantified shared-endpoint seed: %v", err)
	}
	for index := 0; index < 10; index++ {
		seed, err := session.Run(`MATCH (target:QuantifiedJoinTarget) CREATE (:QuantifiedJoinCommon)-[:LINK]->(target)`, nil)
		if err != nil {
			t.Fatalf("seed quantified join common branch %d: %v", index, err)
		}
		if _, err := seed.Consume(); err != nil {
			t.Fatalf("consume quantified join common branch %d: %v", index, err)
		}
	}
	quantifiedJoin, err := session.Run(`PROFILE MATCH (common:QuantifiedJoinCommon)-[:LINK]->(target), (rare:QuantifiedJoinRare)-[:KNOWS]->{1,3}(target) RETURN common, rare, target`, nil)
	if err != nil {
		t.Fatalf("PROFILE shared-endpoint quantified relationship join: %v", err)
	}
	quantifiedRecords, err := quantifiedJoin.Collect()
	if err != nil || len(quantifiedRecords) != 10 {
		t.Fatalf("Bolt quantified shared-endpoint join rows=%d err=%v, want 10", len(quantifiedRecords), err)
	}
	quantifiedSummary, err := quantifiedJoin.Consume()
	if err != nil || quantifiedSummary.Profile() == nil {
		t.Fatalf("consume quantified shared-endpoint profile: summary=%v err=%v", quantifiedSummary, err)
	}
	var foundQuantifiedRareScan bool
	var inspectQuantifiedPlan func(neo4j.ProfiledPlan)
	inspectQuantifiedPlan = func(plan neo4j.ProfiledPlan) {
		if plan == nil {
			return
		}
		if plan.Operator() == "NodeByLabelScan" && strings.Contains(fmt.Sprint(plan.Arguments()["Details"]), "rare:QuantifiedJoinRare") {
			foundQuantifiedRareScan = true
		}
		for _, child := range plan.Children() {
			inspectQuantifiedPlan(child)
		}
	}
	inspectQuantifiedPlan(quantifiedSummary.Profile())
	if !foundQuantifiedRareScan {
		t.Fatalf("Bolt PROFILE omitted the selective quantified-path scan: %#v", quantifiedSummary.Profile())
	}

	seed, err = session.Run(`CREATE (:ThreeWayTarget)`, nil)
	if err != nil {
		t.Fatalf("seed three-way join target: %v", err)
	}
	if _, err := seed.Consume(); err != nil {
		t.Fatalf("consume three-way target seed: %v", err)
	}
	for _, branch := range []struct {
		label string
		count int
	}{{"ThreeWayBroad", 12}, {"ThreeWayMedium", 6}, {"ThreeWayRare", 1}} {
		for index := 0; index < branch.count; index++ {
			seed, err := session.Run(`MATCH (target:ThreeWayTarget) CREATE (source:`+branch.label+`)-[:LINK]->(target)`, nil)
			if err != nil {
				t.Fatalf("seed %s join branch %d: %v", branch.label, index, err)
			}
			if _, err := seed.Consume(); err != nil {
				t.Fatalf("consume %s join seed %d: %v", branch.label, index, err)
			}
		}
	}
	threeWay, err := session.Run(`PROFILE MATCH (broad:ThreeWayBroad)-[:LINK]->(target), (medium:ThreeWayMedium)-[:LINK]->(target), (rare:ThreeWayRare)-[:LINK]->(target) RETURN count(*)`, nil)
	if err != nil {
		t.Fatalf("PROFILE three-way endpoint join: %v", err)
	}
	threeWayRecord, err := threeWay.Single()
	if err != nil || !reflect.DeepEqual(threeWayRecord.Values, []any{int64(72)}) {
		t.Fatalf("Bolt three-way endpoint join result=%#v err=%v", threeWayRecord, err)
	}
	threeWaySummary, err := threeWay.Consume()
	if err != nil || threeWaySummary.Profile() == nil {
		t.Fatalf("consume three-way endpoint join profile: summary=%v err=%v", threeWaySummary, err)
	}

	seed, err = session.Run(`CREATE (:FanoutAnchor)`, nil)
	if err != nil {
		t.Fatalf("seed fanout join anchor: %v", err)
	}
	if _, err := seed.Consume(); err != nil {
		t.Fatalf("consume fanout anchor seed: %v", err)
	}
	for _, branch := range []struct {
		label string
		count int
	}{{"FanoutBroad", 12}, {"FanoutMedium", 6}} {
		for index := 0; index < branch.count; index++ {
			seed, err := session.Run(`MATCH (anchor:FanoutAnchor) CREATE (source:`+branch.label+`)-[:LINK]->(anchor)`, nil)
			if err != nil {
				t.Fatalf("seed %s fanout branch %d: %v", branch.label, index, err)
			}
			if _, err := seed.Consume(); err != nil {
				t.Fatalf("consume %s fanout seed %d: %v", branch.label, index, err)
			}
		}
	}
	seed, err = session.Run(`MATCH (anchor:FanoutAnchor) CREATE (:FanoutRare)-[:ROUTE]->(anchor)<-[:ROUTE]-()`, nil)
	if err != nil {
		t.Fatalf("seed selective fanout path: %v", err)
	}
	if _, err := seed.Consume(); err != nil {
		t.Fatalf("consume selective fanout seed: %v", err)
	}
	fanout, err := session.Run(`PROFILE MATCH (broad:FanoutBroad)-[:LINK]->(anchor), (medium:FanoutMedium)-[:LINK]->(anchor), (rare:FanoutRare)-[:ROUTE]->(anchor)<-[:ROUTE]-() RETURN count(*)`, nil)
	if err != nil {
		t.Fatalf("PROFILE multi-branch interior-anchor join: %v", err)
	}
	fanoutRecord, err := fanout.Single()
	if err != nil || !reflect.DeepEqual(fanoutRecord.Values, []any{int64(72)}) {
		t.Fatalf("Bolt interior-anchor fanout result=%#v err=%v", fanoutRecord, err)
	}
	fanoutSummary, err := fanout.Consume()
	if err != nil || fanoutSummary.Profile() == nil {
		t.Fatalf("consume interior-anchor fanout profile: summary=%v err=%v", fanoutSummary, err)
	}

	for index := 0; index < 10; index++ {
		create, err := session.Run(`CREATE (:DependencySource {key: "match"})`, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := create.Consume(); err != nil {
			t.Fatal(err)
		}
	}
	create, err := session.Run(`CREATE (:DependencyTarget {key: "match"})`, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := create.Consume(); err != nil {
		t.Fatal(err)
	}
	dependentQuery := `MATCH (source:DependencySource), (target:DependencyTarget {key: source.key}) RETURN source.key, target.key`
	dependentResult, err := session.Run("PROFILE "+dependentQuery, nil)
	if err != nil {
		t.Fatalf("PROFILE expression-dependent patterns: %v", err)
	}
	dependentRecords, err := dependentResult.Collect()
	if err != nil || len(dependentRecords) != 10 {
		t.Fatalf("expression-dependent result rows=%d err=%v, want 10", len(dependentRecords), err)
	}
	for index, record := range dependentRecords {
		if !reflect.DeepEqual(record.Values, []any{"match", "match"}) {
			t.Fatalf("expression-dependent Bolt row %d = %#v, want [match match]", index, record.Values)
		}
	}
	dependentSummary, err := dependentResult.Consume()
	if err != nil || dependentSummary.Profile() == nil {
		t.Fatalf("consume expression-dependent profile: summary=%v err=%v", dependentSummary, err)
	}
}

func TestBoltProfileReordersQuantifiedPathsBySharedGroupVariable(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()
	driver := newDriver(t, uri)
	defer driver.Close()
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer session.Close()
	seed, err := session.Run(`UNWIND range(0, 11) AS i CREATE (x:QPPPlannerAnchor {id: i}), (rare:QPPPlannerRareEnd) CREATE (x)-[:QPP_RARE]->(rare) WITH x UNWIND range(0, 19) AS j CREATE (common:QPPPlannerCommonEnd {id: x.id * 20 + j}) CREATE (x)-[:QPP_COMMON]->(common)`, nil)
	if err != nil {
		t.Fatalf("seed quantified group-variable planner graph: %v", err)
	}
	if _, err := seed.Consume(); err != nil {
		t.Fatalf("consume quantified group-variable planner seed: %v", err)
	}
	query := `CYPHER 25 MATCH ((x:QPPPlannerAnchor)-[:QPP_COMMON]->(common:QPPPlannerCommonEnd)){1,2}, ((x:QPPPlannerAnchor)-[:QPP_RARE]->(rare:QPPPlannerRareEnd)){1,2} RETURN x[0].id, common[0].id, size(rare) ORDER BY x[0].id, common[0].id`
	result, err := session.Run(`PROFILE `+query, nil)
	if err != nil {
		t.Fatalf("PROFILE quantified shared-group join over Bolt: %v", err)
	}
	records, err := result.Collect()
	if err != nil || len(records) != 240 {
		t.Fatalf("Bolt quantified shared-group join rows=%d err=%v; want 240", len(records), err)
	}
	summary, err := result.Consume()
	if err != nil || summary.Profile() == nil {
		t.Fatalf("consume quantified shared-group PROFILE: summary=%v err=%v", summary, err)
	}
	var repeatDetails []string
	var visit func(neo4j.ProfiledPlan)
	visit = func(plan neo4j.ProfiledPlan) {
		if plan == nil {
			return
		}
		if boltIsRepeatTrailOperator(plan.Operator()) {
			repeatDetails = append(repeatDetails, fmt.Sprint(plan.Arguments()["Details"]))
		}
		for _, child := range plan.Children() {
			visit(child)
		}
	}
	visit(summary.Profile())
	if len(repeatDetails) != 2 || !strings.Contains(repeatDetails[len(repeatDetails)-1], "QPP_RARE") {
		t.Fatalf("Bolt PROFILE did not seed the shared-group join from the selective QPP: %#v", repeatDetails)
	}
}

func TestBoltProfileExecutesSelectorQPPsWithPreboundSharedAnchor(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()
	driver := newDriver(t, uri)
	defer driver.Close()
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer session.Close()
	seed, err := session.Run(`UNWIND range(0, 7) AS i CREATE (x:SelectorQPPAnchor {id: i})-[:COMMON_PREFIX]->(:Bridge)-[:COMMON]->(:SelectorQPPCommonEnd), (x)-[:RARE_PREFIX]->(:Bridge)-[:RARE]->(:SelectorQPPRareEnd)`, nil)
	if err != nil {
		t.Fatalf("seed prebound selector-QPP planner graph: %v", err)
	}
	if _, err := seed.Consume(); err != nil {
		t.Fatalf("consume prebound selector-QPP planner seed: %v", err)
	}
	query := `CYPHER 25 gqlite_multi_path_selectors=true MATCH (x:SelectorQPPAnchor) MATCH p = ANY SHORTEST (x)-[:COMMON_PREFIX]->() (()-[:COMMON]->(a:SelectorQPPCommonEnd)){1,2}, q = ANY SHORTEST (x)-[:RARE_PREFIX]->() (()-[r:RARE]->(b:SelectorQPPRareEnd)){1,2} RETURN x.id, size(a), size(r) ORDER BY x.id, size(a), size(r)`
	result, err := session.Run(`PROFILE `+query, nil)
	if err != nil {
		t.Fatalf("PROFILE selector QPP join over Bolt: %v", err)
	}
	records, err := result.Collect()
	if err != nil || len(records) != 8 {
		t.Fatalf("Bolt selector QPP rows=%d err=%v; want eight", len(records), err)
	}
	for _, record := range records {
		if !reflect.DeepEqual(record.Values[1:], []any{int64(1), int64(1)}) {
			t.Fatalf("Bolt selector QPP returned unexpected group sizes: %#v", record.Values)
		}
	}
	summary, err := result.Consume()
	if err != nil || summary.Profile() == nil {
		t.Fatalf("consume selector-QPP PROFILE: summary=%v err=%v", summary, err)
	}
	var selectorDetails []string
	var repeatDetails []string
	var visit func(neo4j.ProfiledPlan)
	visit = func(plan neo4j.ProfiledPlan) {
		if plan == nil {
			return
		}
		switch plan.Operator() {
		case "StatefulShortestPath(All)":
			selectorDetails = append(selectorDetails, fmt.Sprint(plan.Arguments()["Details"]))
		case "Repeat(Trail)":
			repeatDetails = append(repeatDetails, fmt.Sprint(plan.Arguments()["Details"]))
		}
		for _, child := range plan.Children() {
			visit(child)
		}
	}
	visit(summary.Profile())
	if len(selectorDetails) != 2 || len(repeatDetails) != 2 || !strings.Contains(repeatDetails[0], "RARE") || !strings.Contains(selectorDetails[0], "RARE") {
		t.Fatalf("Bolt PROFILE omitted or misordered selector QPP operators: selectors=%#v repeats=%#v", selectorDetails, repeatDetails)
	}
	seed, err = session.Run(`CREATE (x:SelectorQPPUnmatchedAnchor {id: 8})-[:COMMON_PREFIX]->(:Bridge)-[:COMMON]->(:SelectorQPPCommonEnd)`, nil)
	if err != nil {
		t.Fatalf("seed unmatched optional selector-QPP anchor: %v", err)
	}
	if _, err := seed.Consume(); err != nil {
		t.Fatalf("consume unmatched optional selector-QPP seed: %v", err)
	}
	optionalQuery := `CYPHER 25 gqlite_multi_path_selectors=true MATCH (x:SelectorQPPUnmatchedAnchor) OPTIONAL MATCH p = ANY SHORTEST (x)-[:COMMON_PREFIX]->() (()-[:COMMON]->(a:SelectorQPPCommonEnd)){1,2}, q = ANY SHORTEST (x)-[:RARE_PREFIX]->() (()-[r:RARE]->(b:SelectorQPPRareEnd)){1,2} RETURN x.id, p, q, a, r`
	optionalResult, err := session.Run(`PROFILE `+optionalQuery, nil)
	if err != nil {
		t.Fatalf("PROFILE optional selector QPP join over Bolt: %v", err)
	}
	optionalRecords, err := optionalResult.Collect()
	if err != nil || len(optionalRecords) != 1 || optionalRecords[0].Values[0] != int64(8) {
		t.Fatalf("Bolt optional selector QPP rows=%#v err=%v; want one null-extended input row", optionalRecords, err)
	}
	for _, value := range optionalRecords[0].Values[1:] {
		if value != nil {
			t.Fatalf("OPTIONAL selector QPP leaked partial bindings after one selector failed: %#v", optionalRecords[0].Values)
		}
	}
	optionalSummary, err := optionalResult.Consume()
	if err != nil || optionalSummary.Profile() == nil {
		t.Fatalf("consume optional selector-QPP PROFILE: summary=%v err=%v", optionalSummary, err)
	}
	hasOptional := false
	var visitOptional func(neo4j.ProfiledPlan)
	visitOptional = func(plan neo4j.ProfiledPlan) {
		if plan == nil {
			return
		}
		hasOptional = hasOptional || plan.Operator() == "Optional"
		for _, child := range plan.Children() {
			visitOptional(child)
		}
	}
	visitOptional(optionalSummary.Profile())
	if !hasOptional {
		t.Fatalf("Bolt PROFILE omitted whole-clause OPTIONAL for selector QPPs: %#v", optionalSummary.Profile())
	}
}

func TestBoltProfileReordersQuantifiedPathsWithInlinePredicatesAndProperties(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()
	driver := newDriver(t, uri)
	defer driver.Close()
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer session.Close()
	seed, err := session.Run(`UNWIND range(0, 7) AS i CREATE (x:InlineQPPAnchor {id: i}), (rare:InlineQPPRareEnd) CREATE (x)-[:INLINE_RARE {active: true}]->(rare) WITH x UNWIND range(0, 11) AS j CREATE (common:InlineQPPCommonEnd {enabled: true}) CREATE (x)-[:INLINE_COMMON {weight: j + 1}]->(common)`, nil)
	if err != nil {
		t.Fatalf("seed inline quantified-path planner graph: %v", err)
	}
	if _, err := seed.Consume(); err != nil {
		t.Fatalf("consume inline quantified-path planner seed: %v", err)
	}
	query := `CYPHER 25 MATCH ((x:InlineQPPAnchor)-[:INLINE_COMMON {weight: 1}]->(common:InlineQPPCommonEnd) WHERE common.enabled = true){1,2}, ((x:InlineQPPAnchor)-[r:INLINE_RARE WHERE r.active = true]->(rare:InlineQPPRareEnd)){1,2} RETURN x[0].id, common[0].enabled, size(r) ORDER BY x[0].id`
	result, err := session.Run(`PROFILE `+query, nil)
	if err != nil {
		t.Fatalf("PROFILE quantified paths with inline predicates over Bolt: %v", err)
	}
	records, err := result.Collect()
	if err != nil || len(records) != 8 {
		t.Fatalf("Bolt inline quantified-path join rows=%d err=%v; want 8", len(records), err)
	}
	for index, record := range records {
		if record.Values[0] != int64(index) || record.Values[1] != true || record.Values[2] != int64(1) {
			t.Fatalf("Bolt inline quantified-path row %d = %#v", index, record.Values)
		}
	}
	summary, err := result.Consume()
	if err != nil || summary.Profile() == nil {
		t.Fatalf("consume inline quantified-path PROFILE: summary=%v err=%v", summary, err)
	}
	var repeatDetails []string
	var visit func(neo4j.ProfiledPlan)
	visit = func(plan neo4j.ProfiledPlan) {
		if plan == nil {
			return
		}
		if boltIsRepeatTrailOperator(plan.Operator()) {
			repeatDetails = append(repeatDetails, fmt.Sprint(plan.Arguments()["Details"]))
		}
		for _, child := range plan.Children() {
			visit(child)
		}
	}
	visit(summary.Profile())
	if len(repeatDetails) != 2 || !strings.Contains(repeatDetails[len(repeatDetails)-1], "INLINE_RARE") {
		t.Fatalf("Bolt PROFILE did not seed the inline quantified join from the selective QPP: %#v", repeatDetails)
	}
}

func TestBoltProfileReordersQuantifiedPathsBySharedFixedPrefixEndpoint(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()
	driver := newDriver(t, uri)
	defer driver.Close()
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer session.Close()
	seed, err := session.Run(`UNWIND range(0, 39) AS i CREATE (root:FixedQPPJoinRoot {id: i})-[:PREFIX]->(:Bridge)-[:ANCHOR]->(x) WITH root, x UNWIND range(0, 7) AS j CREATE (x)-[:COMMON]->(:Common)`, nil)
	if err != nil {
		t.Fatalf("seed shared fixed-endpoint quantified-path planner graph: %v", err)
	}
	if _, err := seed.Consume(); err != nil {
		t.Fatalf("consume fixed-endpoint quantified-path planner seed: %v", err)
	}
	seed, err = session.Run(`MATCH (root:FixedQPPJoinRoot {id: 0}) SET root:FixedQPPJoinRareRoot CREATE (root)-[:PREFIX]->(:Bridge)-[:ANCHOR]->()-[:RARE]->()`, nil)
	if err != nil {
		t.Fatalf("seed rare shared fixed-endpoint quantified path: %v", err)
	}
	if _, err := seed.Consume(); err != nil {
		t.Fatalf("consume rare fixed-endpoint quantified-path seed: %v", err)
	}
	query := `CYPHER 25 MATCH (root:FixedQPPJoinRoot)-[:PREFIX]->() (()-[:ANCHOR]->(x)-[:COMMON]->(a)){1,2}, (root:FixedQPPJoinRareRoot)-[:PREFIX]->() (()-[:ANCHOR]->(y)-[r:RARE]->(b)){1,2} RETURN root.id, size(a), size(r)`
	result, err := session.Run(`PROFILE `+query, nil)
	if err != nil {
		t.Fatalf("PROFILE shared fixed-endpoint quantified paths over Bolt: %v", err)
	}
	records, err := result.Collect()
	if err != nil || len(records) != 8 {
		t.Fatalf("Bolt shared fixed-endpoint QPP rows=%d err=%v; want eight common branches", len(records), err)
	}
	for _, record := range records {
		if record.Values[0] != int64(0) || record.Values[1] != int64(1) || record.Values[2] != int64(1) {
			t.Fatalf("Bolt shared fixed-endpoint QPP returned unexpected bindings: %#v", record.Values)
		}
	}
	summary, err := result.Consume()
	if err != nil || summary.Profile() == nil {
		t.Fatalf("consume fixed-endpoint quantified-path PROFILE: summary=%v err=%v", summary, err)
	}
	var repeatDetails []string
	joinCount := 0
	var visit func(neo4j.ProfiledPlan)
	visit = func(plan neo4j.ProfiledPlan) {
		if plan == nil {
			return
		}
		if plan.Operator() == "Repeat(Trail)" {
			repeatDetails = append(repeatDetails, fmt.Sprint(plan.Arguments()["Details"]))
		}
		if plan.Operator() == "ValueHashJoin" {
			joinCount++
		}
		for _, child := range plan.Children() {
			visit(child)
		}
	}
	visit(summary.Profile())
	if len(repeatDetails) != 2 || !strings.Contains(repeatDetails[0], "RARE") || joinCount != 1 {
		t.Fatalf("Bolt PROFILE did not expose the selective QPP as the seed and a hash join: repeats=%#v joins=%d", repeatDetails, joinCount)
	}
}

func TestBoltProfilePlansConnectedQuantifiedPrefixSuffixGroupJoin(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()
	driver := newDriver(t, uri)
	defer driver.Close()
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer session.Close()
	seed, err := session.Run(`CREATE (seedA:PlanSeedA)-[:PLAN_PREFIX]->(:PlanBridgeA)-[:PLAN_ANCHOR]->(x:PlanAnchor {id: 7}), (seedB:PlanSeedB)-[:PLAN_PREFIX]->(:PlanBridgeB)-[:PLAN_ANCHOR]->(x) CREATE (x)-[:PLAN_COMMON]->(commonA:PlanCommon)-[:PLAN_NEXT]->(:PlanTerminal), (x)-[:PLAN_COMMON]->(commonB:PlanCommon)-[:PLAN_NEXT]->(:PlanTerminal), (x)-[:PLAN_RARE]->(:PlanRare)-[:PLAN_NEXT]->(:PlanTerminal) CREATE (commonA)-[:PLAN_TERTIARY]->(:PlanTertiary)-[:PLAN_NEXT]->(:PlanTerminal), (commonB)-[:PLAN_TERTIARY]->(:PlanTertiary)-[:PLAN_NEXT]->(:PlanTerminal)`, nil)
	if err != nil {
		t.Fatalf("seed quantified prefix/suffix planner graph: %v", err)
	}
	if _, err := seed.Consume(); err != nil {
		t.Fatalf("consume quantified prefix/suffix planner seed: %v", err)
	}
	query := `MATCH (:PlanSeedA)-[:PLAN_PREFIX]->() (()-[:PLAN_ANCHOR]->(x:PlanAnchor)-[:PLAN_COMMON]->(a:PlanCommon)){1,2} (tailA:PlanCommon)-[:PLAN_NEXT]->(endA:PlanTerminal), (:PlanSeedB)-[:PLAN_PREFIX]->() (()-[:PLAN_ANCHOR]->(x:PlanAnchor)-[r:PLAN_RARE]->(b:PlanRare)){1,2} (tailB:PlanRare)-[:PLAN_NEXT]->(endB:PlanTerminal), ((a:PlanCommon)-[:PLAN_TERTIARY]->(c:PlanTertiary)){1} (tailC:PlanTertiary)-[:PLAN_NEXT]->(endC:PlanTerminal) WITH * RETURN x[0].id, a[0], size(r), endA, endB, endC`
	result, err := session.Run(`PROFILE `+query, nil)
	if err != nil {
		t.Fatalf("PROFILE quantified prefix/suffix group join over Bolt: %v", err)
	}
	records, err := result.Collect()
	if err != nil || len(records) != 2 {
		t.Fatalf("Bolt connected quantified prefix/suffix join rows=%d err=%v; want two common matches", len(records), err)
	}
	for index, record := range records {
		if len(record.Values) != 6 || record.Values[0] != int64(7) || record.Values[1] == nil || record.Values[2] != int64(1) || record.Values[3] == nil || record.Values[4] == nil || record.Values[5] == nil {
			t.Fatalf("Bolt connected quantified prefix/suffix row %d lost a group or suffix binding: %#v", index, record.Values)
		}
	}
	summary, err := result.Consume()
	if err != nil || summary.Profile() == nil {
		t.Fatalf("consume quantified prefix/suffix PROFILE: summary=%v err=%v", summary, err)
	}
	counts := map[string]int{}
	var visit func(neo4j.ProfiledPlan)
	visit = func(plan neo4j.ProfiledPlan) {
		if plan == nil {
			return
		}
		counts[plan.Operator()]++
		for _, child := range plan.Children() {
			visit(child)
		}
	}
	visit(summary.Profile())
	if counts["ValueHashJoin"] != 2 || counts["Repeat(Trail)"]+counts["Repeat(All, Trail)"] != 3 || counts["Expand(All)"] < 5 {
		t.Fatalf("Bolt PROFILE omitted a connected group join or fixed prefix/suffix expansions: %#v", counts)
	}
}

func TestBoltCypher25QuantifiedRelationshipDirections(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()
	driver := newDriver(t, uri)
	defer driver.Close()
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer session.Close()
	seed, err := session.Run(`CREATE (:QuantifierNode {name: 'A'})-[:QUANTIFIER_REL]->(:QuantifierNode {name: 'B'})-[:QUANTIFIER_REL]->(:QuantifierNode {name: 'C'})`, nil)
	if err != nil {
		t.Fatalf("seed quantified relationship chain: %v", err)
	}
	if _, err := seed.Consume(); err != nil {
		t.Fatalf("consume quantified relationship seed: %v", err)
	}
	cases := []struct {
		name  string
		query string
		want  [][]any
	}{
		{
			name:  "undirected plus",
			query: `CYPHER 25 MATCH p = (a:QuantifierNode)-[:QUANTIFIER_REL]-+(b:QuantifierNode) RETURN a.name, b.name, length(p) ORDER BY a.name, b.name`,
			want: [][]any{
				{"A", "B", int64(1)}, {"A", "C", int64(2)},
				{"B", "A", int64(1)}, {"B", "C", int64(1)},
				{"C", "A", int64(2)}, {"C", "B", int64(1)},
			},
		},
		{
			name:  "undirected bounded",
			query: `CYPHER 25 MATCH p = (a:QuantifierNode)-[:QUANTIFIER_REL]-{1,3}(b:QuantifierNode) RETURN a.name, b.name, length(p) ORDER BY a.name, b.name`,
			want: [][]any{
				{"A", "B", int64(1)}, {"A", "C", int64(2)},
				{"B", "A", int64(1)}, {"B", "C", int64(1)},
				{"C", "A", int64(2)}, {"C", "B", int64(1)},
			},
		},
		{
			name:  "incoming bounded",
			query: `CYPHER 25 MATCH p = (a:QuantifierNode)<-[:QUANTIFIER_REL]-{1,2}(b:QuantifierNode) RETURN a.name, b.name, length(p) ORDER BY a.name, b.name`,
			want:  [][]any{{"B", "A", int64(1)}, {"C", "A", int64(2)}, {"C", "B", int64(1)}},
		},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			result, err := session.Run(test.query, nil)
			if err != nil {
				t.Fatalf("run through Bolt: %v", err)
			}
			records, err := result.Collect()
			if err != nil {
				t.Fatalf("collect Bolt records: %v", err)
			}
			actual := make([][]any, len(records))
			for index, record := range records {
				actual[index] = record.Values
			}
			if !reflect.DeepEqual(actual, test.want) {
				t.Fatalf("Bolt quantified relationship rows = %#v, want %#v", actual, test.want)
			}
		})
	}
	groupJoin, err := session.Run(`CYPHER 25 MATCH REPEATABLE ELEMENTS ((a:QuantifierNode)-[r:QUANTIFIER_REL]->(b:QuantifierNode)){1,2}, ((c:QuantifierNode)-[r:QUANTIFIER_REL]->(d:QuantifierNode)){1,2} RETURN a[0].name, b[size(b)-1].name, c[0].name, d[size(d)-1].name, size(r) ORDER BY size(r), a[0].name`, nil)
	if err != nil {
		t.Fatalf("run repeated QPP relationship group-variable join over Bolt: %v", err)
	}
	groupRecords, err := groupJoin.Collect()
	wantGroups := [][]any{{"A", "B", "A", "B", int64(1)}, {"B", "C", "B", "C", int64(1)}, {"A", "C", "A", "C", int64(2)}}
	actualGroups := make([][]any, len(groupRecords))
	for index, record := range groupRecords {
		actualGroups[index] = record.Values
	}
	if err != nil || !reflect.DeepEqual(actualGroups, wantGroups) {
		t.Fatalf("Bolt repeated QPP group-variable results = %#v, err=%v; want %#v", actualGroups, err, wantGroups)
	}
}

func TestBoltSingleFileCypher25QuantifiedRelationshipsSurviveReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "quantified.gqlite")
	want := [][]any{
		{"A", "B", int64(1)}, {"A", "C", int64(2)},
		{"B", "A", int64(1)}, {"B", "C", int64(1)},
		{"C", "A", int64(2)}, {"C", "B", int64(1)},
	}
	queries := []string{
		`CYPHER 25 MATCH p = (a:QuantifierNode WHERE a.age > 18)-[:QUANTIFIER_REL]-+(b:QuantifierNode WHERE b.age > 18) RETURN a.name, b.name, length(p) ORDER BY a.name, b.name`,
		`CYPHER 25 MATCH p = (a:QuantifierNode WHERE a.age > 18)-[:QUANTIFIER_REL]-{1,3}(b:QuantifierNode WHERE b.age > 18) RETURN a.name, b.name, length(p) ORDER BY a.name, b.name`,
	}
	verify := func(database *db.DB, seed bool) {
		t.Helper()
		server := NewServer(database, "graphdb 1.0")
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		go server.Serve(listener)
		uri := fmt.Sprintf("bolt://127.0.0.1:%d", listener.Addr().(*net.TCPAddr).Port)
		driver := newDriver(t, uri)
		session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
		if seed {
			result, err := session.Run(`CREATE (:QuantifierNode {name: 'A', age: 30})-[:QUANTIFIER_REL]->(:QuantifierNode {name: 'B', age: 19})-[:QUANTIFIER_REL]->(:QuantifierNode {name: 'C', age: 40})`, nil)
			if err != nil {
				t.Fatalf("seed single-file quantified path: %v", err)
			}
			if _, err := result.Consume(); err != nil {
				t.Fatalf("consume single-file quantified-path seed: %v", err)
			}
		}
		for _, query := range queries {
			result, err := session.Run(query, nil)
			if err != nil {
				t.Fatalf("run standalone-file quantified relationship query %q: %v", query, err)
			}
			records, err := result.Collect()
			if err != nil {
				t.Fatalf("collect standalone-file quantified relationship query: %v", err)
			}
			actual := make([][]any, len(records))
			for index, record := range records {
				actual[index] = record.Values
			}
			if !reflect.DeepEqual(actual, want) {
				t.Fatalf("standalone-file quantified rows = %#v, want %#v", actual, want)
			}
			profiled, err := session.Run("PROFILE "+query, nil)
			if err != nil {
				t.Fatalf("PROFILE standalone-file quantified relationship query: %v", err)
			}
			if _, err := profiled.Collect(); err != nil {
				t.Fatalf("collect standalone-file quantified PROFILE: %v", err)
			}
			summary, err := profiled.Consume()
			if err != nil || summary.Profile() == nil || !boltProfileContainsOperator(summary.Profile(), "VarLengthExpand(All)") {
				t.Fatalf("standalone-file quantified PROFILE omitted VarLengthExpand(All): summary=%#v err=%v", summary, err)
			}
		}
		if err := session.Close(); err != nil {
			t.Fatal(err)
		}
		if err := driver.Close(); err != nil {
			t.Fatal(err)
		}
		if err := listener.Close(); err != nil {
			t.Fatal(err)
		}
	}
	database, err := db.OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	verify(database, true)
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	database, err = db.OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	verify(database, false)
}

func TestBoltProfileAttributesTransactionalSubqueryMetricsToInnerOperator(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()
	driver := newDriver(t, uri)
	defer driver.Close()
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer session.Close()

	result, err := session.Run(`PROFILE CYPHER 25 UNWIND [1, 2] AS x CALL (x) { CREATE (:ProfileBatch {value: x}) RETURN x AS value } IN TRANSACTIONS OF 1 ROW RETURN value`, nil)
	if err != nil {
		t.Fatal(err)
	}
	records, err := result.Collect()
	if err != nil {
		t.Fatalf("collect transactional PROFILE rows over Bolt: %v", err)
	}
	if len(records) != 2 {
		t.Fatalf("Bolt transactional PROFILE returned %d rows, want 2", len(records))
	}
	summary, err := result.Consume()
	if err != nil {
		t.Fatalf("consume transactional PROFILE summary over Bolt: %v", err)
	}
	profile := summary.Profile()
	apply := boltFindProfileOperator(profile, "TransactionApply")
	create := boltFindProfileOperator(profile, "Create")
	if apply == nil || create == nil {
		t.Fatalf("Bolt PROFILE omitted TransactionApply or its inner Create: %#v", profile)
	}
	if apply.DbHits() != 0 || apply.Time() != 0 || create.Records() != 2 || create.DbHits() == 0 {
		t.Fatalf("Bolt PROFILE metrics were not attributed to the batched inner Create: apply=%#v create=%#v plan=%#v", apply, create, profile)
	}
}

func TestBoltPlanRetainsResidualFilterAfterIndexSeek(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()
	driver := newDriver(t, uri)
	defer driver.Close()
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer session.Close()
	for _, query := range []string{
		`CREATE (:IndexedFilter {id: 1, age: 25}), (:IndexedFilter {id: 2, age: 17})`,
		`CREATE RANGE INDEX indexed_filter_id FOR (n:IndexedFilter) ON (n.id)`,
	} {
		result, err := session.Run(query, nil)
		if err != nil {
			t.Fatalf("run setup query %q: %v", query, err)
		}
		if _, err := result.Consume(); err != nil {
			t.Fatalf("consume setup query %q: %v", query, err)
		}
	}
	query := `MATCH (n:IndexedFilter) WHERE n.id = 1 AND n.age > 18 RETURN n.age AS age`
	for _, mode := range []string{"EXPLAIN", "PROFILE"} {
		result, err := session.Run(mode+" "+query, nil)
		if err != nil {
			t.Fatalf("%s query: %v", mode, err)
		}
		summary, err := result.Consume()
		if err != nil {
			t.Fatalf("consume %s: %v", mode, err)
		}
		chain := []string{}
		if mode == "PROFILE" {
			profile := summary.Profile()
			if profile == nil {
				t.Fatal("Bolt PROFILE omitted profile tree")
			}
			chain = append(chain, profile.Operator())
			children := profile.Children()
			for len(children) == 1 {
				chain = append(chain, children[0].Operator())
				children = children[0].Children()
			}
		} else {
			plan := summary.Plan()
			if plan == nil {
				t.Fatal("Bolt EXPLAIN omitted plan tree")
			}
			chain = append(chain, plan.Operator())
			children := plan.Children()
			for len(children) == 1 {
				chain = append(chain, children[0].Operator())
				children = children[0].Children()
			}
		}
		if want := []string{"ProduceResults", "Projection", "Filter", "NodeIndexSeek"}; !reflect.DeepEqual(chain, want) {
			t.Fatalf("%s operator chain = %v, want %v", mode, chain, want)
		}
	}
}

func TestBoltRangeIndexOrderPlanAndProfile(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()
	driver := newDriver(t, uri)
	defer driver.Close()
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer session.Close()

	for _, query := range []string{
		`CREATE (:BoltOrder {age: 1}), (:BoltOrder {age: 3}), (:BoltOrder {age: 2})`,
		`CREATE RANGE INDEX bolt_order_age FOR (n:BoltOrder) ON (n.age)`,
		`CREATE (a:BoltOptionalQuantifiedOrder {age: 3})-[:KNOWS]->(b:BoltOptionalQuantifiedOrder {age: 1})-[:KNOWS]->(:BoltOptionalQuantifiedOrder {age: 0}), (a)-[:KNOWS]->(c:BoltOptionalQuantifiedOrder {age: 2})-[:KNOWS]->(:BoltOptionalQuantifiedOrder {age: 0}), (d:BoltOptionalQuantifiedOrder {age: 4})-[:KNOWS]->(:BoltOptionalQuantifiedOrder {age: 0}), (:BoltOptionalQuantifiedOrder {age: 5})`,
		`CREATE RANGE INDEX bolt_optional_quantified_order_age FOR (n:BoltOptionalQuantifiedOrder) ON (n.age)`,
		`UNWIND range(1, 8) AS id CREATE (:BoltPlace {id: id})`,
		`UNWIND range(1, 4) AS id CREATE (:BoltRegion {id: id})`,
		`CREATE (:BoltRelPlace {id: 9})-[:BOLT_IN]->(:BoltRelRegion {id: 9})`,
		`CREATE (:BoltComposite {tenant: 'acme', age: 20, score: 1}), (:BoltComposite {tenant: 'acme', age: 20, score: 2}), (:BoltComposite {tenant: 'acme', age: 21, score: 0})`,
		`CREATE RANGE INDEX bolt_composite_tenant_age_score FOR (n:BoltComposite) ON (n.tenant, n.age, n.score)`,
		`CREATE (a:BoltOrderExpand {age: 3})-[:EDGE]->(:BoltTarget)-[:NEXT]->(:BoltLeaf), (b:BoltOrderExpand {age: 1})-[:EDGE]->(:BoltTarget)-[:NEXT]->(:BoltLeaf), (c:BoltOrderExpand {age: 2})-[:EDGE]->(:BoltTarget)-[:NEXT]->(:BoltLeaf), (d:BoltOrderExpand {age: 1})-[:EDGE]->(:BoltTarget)-[:NEXT]->(:BoltLeaf), (e:BoltOrderExpand {age: 3})-[:EDGE]->(:BoltTarget)-[:NEXT]->(:BoltLeaf), (f:BoltOrderExpand {age: 2})-[:EDGE]->(:BoltTarget)-[:NEXT]->(:BoltLeaf), (:BoltOrderExpand {age: 4})`,
		`CREATE RANGE INDEX bolt_order_expand_age FOR (n:BoltOrderExpand) ON (n.age)`,
		`CREATE (a:BoltOrderMulti {age: 3})-[:EDGE]->(:BoltMultiTarget)-[:NEXT]->(:BoltMultiLeaf), (b:BoltOrderMulti {age: 1})-[:EDGE]->(:BoltMultiTarget)-[:NEXT]->(:BoltMultiLeaf), (c:BoltOrderMulti {age: 2})-[:EDGE]->(:BoltMultiTarget)-[:NEXT]->(:BoltMultiLeaf), (d:BoltOrderMulti {age: 1})-[:EDGE]->(:BoltMultiTarget)-[:NEXT]->(:BoltMultiLeaf), (e:BoltOrderMulti {age: 3})-[:EDGE]->(:BoltMultiTarget)-[:NEXT]->(:BoltMultiLeaf), (f:BoltOrderMulti {age: 2})-[:EDGE]->(:BoltMultiTarget)-[:NEXT]->(:BoltMultiLeaf)`,
		`CREATE RANGE INDEX bolt_order_multi_age FOR (n:BoltOrderMulti) ON (n.age)`,
		`CREATE (:BoltAggregateOrder {age: 4}), (:BoltAggregateOrder {age: 2}), (:BoltAggregateOrder {age: 1}), (:BoltAggregateOrder {age: 2}), (:BoltAggregateOrder {age: 4}), (:BoltAggregateOrder {age: 3})`,
		`CREATE RANGE INDEX bolt_aggregate_order_age FOR (n:BoltAggregateOrder) ON (n.age)`,
		`CREATE (:BoltTrig {value: -2}), (:BoltTrig {value: -1}), (:BoltTrig {value: 0}), (:BoltTrig {value: 1}), (:BoltTrig {value: 2})`,
		`CREATE RANGE INDEX bolt_trig_value_order FOR (n:BoltTrig) ON (n.value)`,
		`CREATE (:BoltPowerOrder {age: -2}), (:BoltPowerOrder {age: 1}), (:BoltPowerOrder {age: 3})`,
		`CREATE RANGE INDEX bolt_power_order_age FOR (n:BoltPowerOrder) ON (n.age)`,
		`UNWIND [40, 20, 30] AS age CREATE (n:BoltFramedOrder {age: age})-[:PREFIX]->(:BoltFramedMiddle)-[:REPEAT]->(:BoltFramedLeaf)-[:REPEAT]->(:BoltFramedLeaf)`,
		`CREATE RANGE INDEX bolt_framed_order_age FOR (n:BoltFramedOrder) ON (n.age)`,
		`UNWIND range(1, 5000) AS age CREATE (:BoltSort {age: 5001 - age})`,
	} {
		result, err := session.Run(query, nil)
		if err != nil {
			t.Fatalf("setup query %q: %v", query, err)
		}
		if _, err := result.Consume(); err != nil {
			t.Fatalf("consume setup query %q: %v", query, err)
		}
	}

	query := `MATCH (n:BoltOrder) WHERE n.age >= 1 RETURN n.age AS age ORDER BY age DESC`
	explained, err := session.Run(`EXPLAIN `+query, nil)
	if err != nil {
		t.Fatal(err)
	}
	explainSummary, err := explained.Consume()
	if err != nil {
		t.Fatal(err)
	}
	plan := explainSummary.Plan()
	if plan == nil || boltPlanContainsOperator(plan, "Sort") || !boltPlanContainsOperator(plan, "NodeIndexSeekByRange") {
		t.Fatalf("Bolt EXPLAIN plan did not expose ordered range seek without Sort: %#v", plan)
	}

	profiled, err := session.Run(`PROFILE `+query, nil)
	if err != nil {
		t.Fatal(err)
	}
	var ages []int64
	for profiled.Next() {
		ages = append(ages, profiled.Record().Values[0].(int64))
	}
	if err := profiled.Err(); err != nil {
		t.Fatal(err)
	}
	profileSummary, err := profiled.Consume()
	if err != nil {
		t.Fatal(err)
	}
	if len(ages) != 3 || ages[0] != 3 || ages[1] != 2 || ages[2] != 1 {
		t.Fatalf("Bolt PROFILE rows are not descending: %v", ages)
	}
	profile := profileSummary.Profile()
	if profile == nil || boltProfileContainsOperator(profile, "Sort") || !boltProfileContainsOperator(profile, "NodeIndexSeekByRange") || !boltProfilePageCacheMetricsAreZero(profile) {
		t.Fatalf("Bolt PROFILE did not expose ordered range seek without Sort: %#v", profile)
	}
	powerQuery := `MATCH (n:BoltPowerOrder) WHERE n.age >= -2 RETURN n.age ^ 3 AS value ORDER BY value`
	powerExplain, err := session.Run(`EXPLAIN `+powerQuery, nil)
	if err != nil {
		t.Fatalf("EXPLAIN odd-power ordered projection: %v", err)
	}
	powerExplainSummary, err := powerExplain.Consume()
	if err != nil {
		t.Fatal(err)
	}
	powerPlan := powerExplainSummary.Plan()
	if powerPlan == nil || boltPlanContainsOperator(powerPlan, "Sort") || !boltPlanContainsOperator(powerPlan, "NodeIndexSeekByRange") {
		t.Fatalf("odd-power EXPLAIN did not preserve index order without a redundant Sort: %#v", powerPlan)
	}
	powerProfile, err := session.Run(`PROFILE `+powerQuery, nil)
	if err != nil {
		t.Fatalf("PROFILE odd-power ordered projection: %v", err)
	}
	var powerValues []float64
	for powerProfile.Next() {
		value, ok := powerProfile.Record().Values[0].(float64)
		if !ok {
			t.Fatalf("odd-power value type = %T, want float64", powerProfile.Record().Values[0])
		}
		powerValues = append(powerValues, value)
	}
	if err := powerProfile.Err(); err != nil {
		t.Fatal(err)
	}
	powerSummary, err := powerProfile.Consume()
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(powerValues, []float64{float64(-8), float64(1), float64(27)}) ||
		powerSummary.Profile() == nil || boltProfileContainsOperator(powerSummary.Profile(), "Sort") || !boltProfileContainsOperator(powerSummary.Profile(), "NodeIndexSeekByRange") {
		t.Fatalf("odd-power PROFILE order/plan = %v %#v", powerValues, powerSummary.Profile())
	}
	relationshipQuery := `MATCH (n:BoltOrder) WHERE n.age >= 1 MATCH (m:BoltRelPlace)-[:BOLT_IN]->(r:BoltRelRegion) RETURN n.age AS age ORDER BY age`
	relationshipExplain, err := session.Run(`EXPLAIN `+relationshipQuery, nil)
	if err != nil {
		t.Fatalf("EXPLAIN ordered range through disconnected relationship scan: %v", err)
	}
	relationshipExplainSummary, err := relationshipExplain.Consume()
	if err != nil {
		t.Fatal(err)
	}
	relationshipPlan := relationshipExplainSummary.Plan()
	if relationshipPlan == nil || boltPlanContainsOperator(relationshipPlan, "Sort") ||
		!boltPlanContainsOperator(relationshipPlan, "DirectedRelationshipTypeScan") ||
		!boltPlanContainsOperator(relationshipPlan, "Apply") {
		t.Fatalf("Bolt EXPLAIN did not expose relationship scan under Apply without Sort: %#v", relationshipPlan)
	}
	relationshipProfile, err := session.Run(`PROFILE `+relationshipQuery, nil)
	if err != nil {
		t.Fatalf("PROFILE ordered range through disconnected relationship scan: %v", err)
	}
	var relationshipAges []int64
	for relationshipProfile.Next() {
		relationshipAges = append(relationshipAges, relationshipProfile.Record().Values[0].(int64))
	}
	if err := relationshipProfile.Err(); err != nil {
		t.Fatal(err)
	}
	relationshipSummary, err := relationshipProfile.Consume()
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(relationshipAges, []int64{1, 2, 3}) || relationshipSummary.Profile() == nil ||
		boltProfileContainsOperator(relationshipSummary.Profile(), "Sort") ||
		!boltProfileContainsOperator(relationshipSummary.Profile(), "DirectedRelationshipTypeScan") ||
		!boltProfileContainsOperator(relationshipSummary.Profile(), "Apply") {
		t.Fatalf("Bolt PROFILE relationship scan order or plan = %v / %#v", relationshipAges, relationshipSummary.Profile())
	}
	productQuery := `MATCH (n:BoltOrder) WHERE n.age >= 1 MATCH (m:BoltPlace), (r:BoltRegion) RETURN n.age AS age ORDER BY age`
	productExplain, err := session.Run(`EXPLAIN `+productQuery, nil)
	if err != nil {
		t.Fatalf("EXPLAIN ordered range through disconnected product: %v", err)
	}
	productExplainSummary, err := productExplain.Consume()
	if err != nil {
		t.Fatal(err)
	}
	productPlan := productExplainSummary.Plan()
	if productPlan == nil || boltPlanContainsOperator(productPlan, "Sort") ||
		!boltPlanContainsOperator(productPlan, "NodeIndexSeek") || !boltPlanContainsOperator(productPlan, "NodeByLabelScan") {
		t.Fatalf("Bolt EXPLAIN did not preserve index order through disconnected product: %#v", productPlan)
	}
	productProfile, err := session.Run(`PROFILE `+productQuery, nil)
	if err != nil {
		t.Fatalf("PROFILE ordered range through disconnected product: %v", err)
	}
	var productAges []int64
	for productProfile.Next() {
		productAges = append(productAges, productProfile.Record().Values[0].(int64))
	}
	if err := productProfile.Err(); err != nil {
		t.Fatal(err)
	}
	productSummary, err := productProfile.Consume()
	if err != nil {
		t.Fatal(err)
	}
	if want := []int64{
		1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1,
		2, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2,
		3, 3, 3, 3, 3, 3, 3, 3, 3, 3, 3, 3, 3, 3, 3, 3, 3, 3, 3, 3, 3, 3, 3, 3, 3, 3, 3, 3, 3, 3, 3, 3,
	}; !reflect.DeepEqual(productAges, want) || productSummary.Profile() == nil ||
		boltProfileContainsOperator(productSummary.Profile(), "Sort") ||
		!boltProfileContainsOperator(productSummary.Profile(), "NodeByLabelScan") {
		t.Fatalf("Bolt PROFILE disconnected product rows/order or plan = %v / %#v", productAges, productSummary.Profile())
	}
	independentOptionalQuery := `MATCH (n:BoltOrder) WHERE n.age >= 1 OPTIONAL MATCH (m:BoltMissing) RETURN n.age AS age, m ORDER BY age`
	independentOptionalExplain, err := session.Run(`EXPLAIN `+independentOptionalQuery, nil)
	if err != nil {
		t.Fatalf("EXPLAIN ordered range through disconnected OPTIONAL MATCH: %v", err)
	}
	independentOptionalExplainSummary, err := independentOptionalExplain.Consume()
	if err != nil {
		t.Fatal(err)
	}
	independentOptionalPlan := independentOptionalExplainSummary.Plan()
	if independentOptionalPlan == nil || boltPlanContainsOperator(independentOptionalPlan, "Sort") ||
		!boltPlanContainsOperator(independentOptionalPlan, "Optional") {
		t.Fatalf("Bolt EXPLAIN did not preserve Optional null-extension without a redundant Sort: %#v", independentOptionalPlan)
	}
	independentOptionalProfile, err := session.Run(`PROFILE `+independentOptionalQuery, nil)
	if err != nil {
		t.Fatalf("PROFILE ordered range through disconnected OPTIONAL MATCH: %v", err)
	}
	var independentOptionalAges []int64
	for independentOptionalProfile.Next() {
		record := independentOptionalProfile.Record()
		independentOptionalAges = append(independentOptionalAges, record.Values[0].(int64))
		if record.Values[1] != nil {
			t.Fatalf("OPTIONAL MATCH without candidates returned %v", record.Values[1])
		}
	}
	if err := independentOptionalProfile.Err(); err != nil {
		t.Fatal(err)
	}
	independentOptionalSummary, err := independentOptionalProfile.Consume()
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(independentOptionalAges, []int64{1, 2, 3}) || independentOptionalSummary.Profile() == nil ||
		boltProfileContainsOperator(independentOptionalSummary.Profile(), "Sort") ||
		!boltProfileContainsOperator(independentOptionalSummary.Profile(), "Optional") {
		t.Fatalf("Bolt PROFILE optional rows/order or plan = %v / %#v", independentOptionalAges, independentOptionalSummary.Profile())
	}
	optionalRelQuantifiedQuery := `CYPHER 25 MATCH (n:BoltOptionalQuantifiedOrder) WHERE n.age >= 3 OPTIONAL MATCH (n)-[rs:KNOWS]->{1,2}(m:BoltOptionalQuantifiedOrder) RETURN n.age AS age, size(rs) AS hops ORDER BY age`
	optionalRelQuantifiedExplain, err := session.Run(`EXPLAIN `+optionalRelQuantifiedQuery, nil)
	if err != nil {
		t.Fatalf("EXPLAIN ordered range through optional quantified relationship: %v", err)
	}
	optionalRelQuantifiedExplainSummary, err := optionalRelQuantifiedExplain.Consume()
	if err != nil {
		t.Fatal(err)
	}
	if plan := optionalRelQuantifiedExplainSummary.Plan(); plan == nil || boltPlanContainsOperator(plan, "Sort") ||
		!boltPlanContainsOperator(plan, "NodeIndexSeek") || !boltPlanContainsOperator(plan, "Optional") {
		t.Fatalf("Bolt EXPLAIN did not preserve ordered range through optional quantified relationship (sort=%v seek=%v optional=%v operators=%v): %#v", boltPlanContainsOperator(plan, "Sort"), boltPlanContainsOperator(plan, "NodeIndexSeek"), boltPlanContainsOperator(plan, "Optional"), boltPlanOperatorList(plan), plan)
	}
	optionalRelQuantifiedProfile, err := session.Run(`PROFILE `+optionalRelQuantifiedQuery, nil)
	if err != nil {
		t.Fatalf("PROFILE ordered range through optional quantified relationship: %v", err)
	}
	var optionalRelQuantifiedRows [][]any
	for optionalRelQuantifiedProfile.Next() {
		record := optionalRelQuantifiedProfile.Record()
		optionalRelQuantifiedRows = append(optionalRelQuantifiedRows, []any{record.Values[0], record.Values[1]})
	}
	if err := optionalRelQuantifiedProfile.Err(); err != nil {
		t.Fatal(err)
	}
	optionalRelQuantifiedSummary, err := optionalRelQuantifiedProfile.Consume()
	if err != nil {
		t.Fatal(err)
	}
	wantOptionalQuantifiedRows := [][]any{
		{int64(3), int64(1)}, {int64(3), int64(1)}, {int64(3), int64(2)}, {int64(3), int64(2)},
		{int64(4), int64(1)}, {int64(5), nil},
	}
	if !reflect.DeepEqual(optionalRelQuantifiedRows, wantOptionalQuantifiedRows) || optionalRelQuantifiedSummary.Profile() == nil ||
		boltProfileContainsOperator(optionalRelQuantifiedSummary.Profile(), "Sort") ||
		!boltProfileContainsOperator(optionalRelQuantifiedSummary.Profile(), "Optional") {
		t.Fatalf("Bolt PROFILE optional relationship-quantified rows/order or plan = %v / %#v", optionalRelQuantifiedRows, optionalRelQuantifiedSummary.Profile())
	}
	absQuery := `MATCH (n:BoltOrderExpand) WHERE n.age >= 1 RETURN abs(n.age) AS value ORDER BY value`
	absExplain, err := session.Run(`EXPLAIN `+absQuery, nil)
	if err != nil {
		t.Fatalf("EXPLAIN monotonic abs range order: %v", err)
	}
	absExplainSummary, err := absExplain.Consume()
	if err != nil {
		t.Fatal(err)
	}
	if plan := absExplainSummary.Plan(); plan == nil || boltPlanContainsOperator(plan, "Sort") || !boltPlanContainsOperator(plan, "NodeIndexSeek") {
		t.Fatalf("Bolt EXPLAIN did not expose sign-proven abs range order: %#v", plan)
	}
	absProfile, err := session.Run(`PROFILE `+absQuery, nil)
	if err != nil {
		t.Fatalf("PROFILE monotonic abs range order: %v", err)
	}
	var absValues []int64
	for absProfile.Next() {
		absValues = append(absValues, absProfile.Record().Values[0].(int64))
	}
	if err := absProfile.Err(); err != nil {
		t.Fatal(err)
	}
	absProfileSummary, err := absProfile.Consume()
	if err != nil {
		t.Fatal(err)
	}
	if want := []int64{1, 1, 2, 2, 3, 3, 4}; !reflect.DeepEqual(absValues, want) ||
		absProfileSummary.Profile() == nil || boltProfileContainsOperator(absProfileSummary.Profile(), "Sort") {
		t.Fatalf("Bolt PROFILE abs range rows/order or plan = %v / %#v", absValues, absProfileSummary.Profile())
	}
	for _, aliasQuery := range []string{
		`MATCH (n:BoltOrderExpand) WHERE n.age >= 1 WITH abs(n.age) AS value RETURN value ORDER BY value`,
		`CYPHER 25 MATCH (n:BoltOrderExpand) WHERE n.age >= 1 LET value = abs(n.age) RETURN value ORDER BY value`,
	} {
		aliasProfile, err := session.Run(`PROFILE `+aliasQuery, nil)
		if err != nil {
			t.Fatalf("PROFILE aliased abs range order %q: %v", aliasQuery, err)
		}
		var aliasValues []int64
		for aliasProfile.Next() {
			aliasValues = append(aliasValues, aliasProfile.Record().Values[0].(int64))
		}
		if err := aliasProfile.Err(); err != nil {
			t.Fatal(err)
		}
		aliasSummary, err := aliasProfile.Consume()
		if err != nil {
			t.Fatal(err)
		}
		if want := []int64{1, 1, 2, 2, 3, 3, 4}; !reflect.DeepEqual(aliasValues, want) ||
			aliasSummary.Profile() == nil || boltProfileContainsOperator(aliasSummary.Profile(), "Sort") {
			t.Fatalf("Bolt PROFILE aliased abs rows/order or plan for %q = %v / %#v", aliasQuery, aliasValues, aliasSummary.Profile())
		}
	}
	degrees := func(value float64) float64 { return value * 180 / math.Pi }
	radians := func(value float64) float64 { return value * math.Pi / 180 }
	for _, mathQuery := range []struct {
		query string
		want  [][]any
	}{
		{`MATCH (n:BoltOrderExpand) WHERE n.age >= 1 RETURN sqrt(n.age) AS value ORDER BY value`, [][]any{{math.Sqrt(1)}, {math.Sqrt(1)}, {math.Sqrt(2)}, {math.Sqrt(2)}, {math.Sqrt(3)}, {math.Sqrt(3)}, {math.Sqrt(4)}}},
		{`CYPHER 25 MATCH (n:BoltOrderExpand) WHERE n.age >= 1 RETURN cosh(n.age) AS value ORDER BY value`, [][]any{{math.Cosh(1)}, {math.Cosh(1)}, {math.Cosh(2)}, {math.Cosh(2)}, {math.Cosh(3)}, {math.Cosh(3)}, {math.Cosh(4)}}},
		{`MATCH (n:BoltOrderExpand) WHERE n.age >= 1 RETURN atan(n.age) AS value ORDER BY value`, [][]any{{math.Atan(1)}, {math.Atan(1)}, {math.Atan(2)}, {math.Atan(2)}, {math.Atan(3)}, {math.Atan(3)}, {math.Atan(4)}}},
		{`MATCH (n:BoltOrderExpand) WHERE n.age >= 1 RETURN degrees(n.age) AS value ORDER BY value`, [][]any{{degrees(1)}, {degrees(1)}, {degrees(2)}, {degrees(2)}, {degrees(3)}, {degrees(3)}, {degrees(4)}}},
		{`MATCH (n:BoltOrderExpand) WHERE n.age >= 1 RETURN radians(n.age) AS value ORDER BY value`, [][]any{{radians(1)}, {radians(1)}, {radians(2)}, {radians(2)}, {radians(3)}, {radians(3)}, {radians(4)}}},
		{`CYPHER 25 MATCH (n:BoltOrderExpand) WHERE n.age >= 1 RETURN sinh(n.age) AS value ORDER BY value`, [][]any{{math.Sinh(1)}, {math.Sinh(1)}, {math.Sinh(2)}, {math.Sinh(2)}, {math.Sinh(3)}, {math.Sinh(3)}, {math.Sinh(4)}}},
		{`CYPHER 25 MATCH (n:BoltOrderExpand) WHERE n.age >= 1 RETURN tanh(n.age) AS value ORDER BY value`, [][]any{{math.Tanh(1)}, {math.Tanh(1)}, {math.Tanh(2)}, {math.Tanh(2)}, {math.Tanh(3)}, {math.Tanh(3)}, {math.Tanh(4)}}},
		{`MATCH (n:BoltOrderExpand) WHERE n.age >= 1 RETURN exp(n.age) AS value ORDER BY value`, [][]any{{math.Exp(1)}, {math.Exp(1)}, {math.Exp(2)}, {math.Exp(2)}, {math.Exp(3)}, {math.Exp(3)}, {math.Exp(4)}}},
	} {
		mathProfile, err := session.Run(`PROFILE `+mathQuery.query, nil)
		if err != nil {
			t.Fatalf("PROFILE monotonic mathematical range order %q: %v", mathQuery.query, err)
		}
		var mathRows [][]any
		for mathProfile.Next() {
			mathRows = append(mathRows, append([]any(nil), mathProfile.Record().Values...))
		}
		if err := mathProfile.Err(); err != nil {
			t.Fatal(err)
		}
		mathSummary, err := mathProfile.Consume()
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(mathRows, mathQuery.want) || mathSummary.Profile() == nil || boltProfileContainsOperator(mathSummary.Profile(), "Sort") {
			t.Fatalf("Bolt PROFILE mathematical range rows/order or plan for %q = %#v / %#v", mathQuery.query, mathRows, mathSummary.Profile())
		}
	}
	for _, trig := range []struct {
		name, function string
		want           []float64
	}{
		{"asin", "asin", []float64{math.Asin(-1), math.Asin(0), math.Asin(1)}},
		{"acos", "acos", []float64{math.Acos(1), math.Acos(0), math.Acos(-1)}},
	} {
		query := `MATCH (n:BoltTrig) WHERE n.value >= -1 AND n.value <= 1 RETURN ` + trig.function + `(n.value) AS value ORDER BY value`
		explained, err := session.Run(`EXPLAIN `+query, nil)
		if err != nil {
			t.Fatalf("EXPLAIN bounded %s range order: %v", trig.name, err)
		}
		explainSummary, err := explained.Consume()
		if err != nil || explainSummary.Plan() == nil || !boltPlanContainsOperator(explainSummary.Plan(), "Sort") {
			t.Fatalf("Bolt EXPLAIN omitted Neo4j-compatible bounded %s Sort: %#v, err=%v", trig.name, explainSummary, err)
		}
		profiled, err := session.Run(`PROFILE `+query, nil)
		if err != nil {
			t.Fatalf("PROFILE bounded %s range order: %v", trig.name, err)
		}
		var got []float64
		for profiled.Next() {
			got = append(got, profiled.Record().Values[0].(float64))
		}
		if err := profiled.Err(); err != nil {
			t.Fatal(err)
		}
		profileSummary, err := profiled.Consume()
		if err != nil || !reflect.DeepEqual(got, trig.want) || profileSummary.Profile() == nil || !boltProfileContainsOperator(profileSummary.Profile(), "Sort") {
			t.Fatalf("Bolt PROFILE bounded %s rows/order or Neo4j-compatible Sort = %v / %#v, err=%v", trig.name, got, profileSummary, err)
		}
	}
	boundedRange := `MATCH (n:BoltTrig) WHERE n.value >= -1 AND n.value <= 1 RETURN n.value AS value ORDER BY value`
	explainedBoundedRange, err := session.Run(`EXPLAIN `+boundedRange, nil)
	if err != nil {
		t.Fatalf("EXPLAIN two-sided range seek: %v", err)
	}
	boundedExplainSummary, err := explainedBoundedRange.Consume()
	if err != nil || boundedExplainSummary.Plan() == nil || !boltPlanContainsOperator(boundedExplainSummary.Plan(), "NodeIndexSeekByRange") || boltPlanContainsOperator(boundedExplainSummary.Plan(), "Filter") {
		t.Fatalf("Bolt EXPLAIN did not consume both range bounds in the seek: %#v err=%v", boundedExplainSummary, err)
	}
	profiledBoundedRange, err := session.Run(`PROFILE `+boundedRange, nil)
	if err != nil {
		t.Fatalf("PROFILE two-sided range seek: %v", err)
	}
	var boundedValues []any
	for profiledBoundedRange.Next() {
		boundedValues = append(boundedValues, profiledBoundedRange.Record().Values[0])
	}
	if err := profiledBoundedRange.Err(); err != nil {
		t.Fatal(err)
	}
	boundedProfileSummary, err := profiledBoundedRange.Consume()
	if err != nil || !reflect.DeepEqual(boundedValues, []any{int64(-1), int64(0), int64(1)}) || boundedProfileSummary.Profile() == nil || !boltProfileContainsOperator(boundedProfileSummary.Profile(), "NodeIndexSeekByRange") || boltProfileContainsOperator(boundedProfileSummary.Profile(), "Filter") {
		t.Fatalf("Bolt PROFILE did not execute both range bounds in the seek: rows=%v profile=%#v err=%v", boundedValues, boundedProfileSummary, err)
	}
	for _, logCase := range []struct {
		query string
		want  []float64
	}{
		{`MATCH (n:BoltTrig) WHERE n.value >= 0 RETURN log(n.value) AS value ORDER BY value`, []float64{math.Inf(-1), math.Log(1), math.Log(2)}},
		{`MATCH (n:BoltTrig) WHERE n.value >= 0 RETURN log10(n.value) AS value ORDER BY value`, []float64{math.Inf(-1), math.Log10(1), math.Log10(2)}},
		{`CYPHER 25 MATCH (n:BoltTrig) WHERE n.value >= 0 RETURN ln(n.value) AS value ORDER BY value`, []float64{math.Inf(-1), math.Log(1), math.Log(2)}},
	} {
		profiled, err := session.Run(`PROFILE `+logCase.query, nil)
		if err != nil {
			t.Fatalf("PROFILE non-negative logarithm range order: %v", err)
		}
		var got []float64
		for profiled.Next() {
			got = append(got, profiled.Record().Values[0].(float64))
		}
		if err := profiled.Err(); err != nil {
			t.Fatal(err)
		}
		summary, err := profiled.Consume()
		if err != nil || !reflect.DeepEqual(got, logCase.want) || summary.Profile() == nil || boltProfileContainsOperator(summary.Profile(), "Sort") {
			t.Fatalf("Bolt PROFILE logarithm rows/order or plan for %q = %v / %#v, err=%v", logCase.query, got, summary, err)
		}
	}
	for _, atan2Case := range []struct {
		query string
		want  []float64
	}{
		{`MATCH (n:BoltTrig) WHERE n.value >= -2 RETURN atan2(n.value, 1) AS value ORDER BY value`, []float64{math.Atan2(-2, 1), math.Atan2(-1, 1), 0, math.Atan2(1, 1), math.Atan2(2, 1)}},
		{`MATCH (n:BoltTrig) WHERE n.value > 0 RETURN atan2(n.value, -1) AS value ORDER BY value DESC`, []float64{math.Atan2(1, -1), math.Atan2(2, -1)}},
	} {
		for _, prefix := range []string{"EXPLAIN ", "PROFILE "} {
			result, err := session.Run(prefix+atan2Case.query, nil)
			if err != nil {
				t.Fatalf("%satan2 range query: %v", prefix, err)
			}
			if prefix == "EXPLAIN " {
				summary, err := result.Consume()
				if err != nil || summary.Plan() == nil || !boltPlanContainsOperator(summary.Plan(), "Sort") {
					t.Fatalf("Bolt EXPLAIN omitted Neo4j-compatible atan2 Sort: %#v err=%v", summary, err)
				}
				continue
			}
			var got []float64
			for result.Next() {
				got = append(got, result.Record().Values[0].(float64))
			}
			if err := result.Err(); err != nil {
				t.Fatal(err)
			}
			summary, err := result.Consume()
			if err != nil || !reflect.DeepEqual(got, atan2Case.want) || summary.Profile() == nil || !boltProfileContainsOperator(summary.Profile(), "Sort") {
				t.Fatalf("Bolt PROFILE atan2 rows/order or Neo4j-compatible Sort for %q = %v / %#v err=%v", atan2Case.query, got, summary, err)
			}
		}
	}
	unsafeAtan2 := `MATCH (n:BoltTrig) WHERE n.value >= 0 RETURN atan2(n.value, -1) AS value ORDER BY value`
	for _, prefix := range []string{"EXPLAIN ", "PROFILE "} {
		result, err := session.Run(prefix+unsafeAtan2, nil)
		if err != nil {
			t.Fatalf("%satan2 crossing discontinuity: %v", prefix, err)
		}
		if prefix == "EXPLAIN " {
			summary, err := result.Consume()
			if err != nil || summary.Plan() == nil || !boltPlanContainsOperator(summary.Plan(), "Sort") {
				t.Fatalf("Bolt EXPLAIN removed atan2 discontinuity Sort: %#v err=%v", summary, err)
			}
		} else {
			summary, err := result.Consume()
			if err != nil || summary.Profile() == nil || !boltProfileContainsOperator(summary.Profile(), "Sort") {
				t.Fatalf("Bolt PROFILE removed atan2 discontinuity Sort: %#v err=%v", summary, err)
			}
		}
	}
	unsafeTrigQuery := `MATCH (n:BoltTrig) WHERE n.value >= -2 AND n.value <= 1 RETURN asin(n.value) AS value ORDER BY value`
	for _, prefix := range []string{"EXPLAIN ", "PROFILE "} {
		unsafeTrig, err := session.Run(prefix+unsafeTrigQuery, nil)
		if err != nil {
			t.Fatalf("%sunsafe asin domain query: %v", prefix, err)
		}
		unsafeTrigSummary, err := unsafeTrig.Consume()
		if err != nil {
			t.Fatal(err)
		}
		hasSort := false
		if prefix == "PROFILE " {
			profile := unsafeTrigSummary.Profile()
			hasSort = profile != nil && boltProfileContainsOperator(profile, "Sort")
		} else {
			plan := unsafeTrigSummary.Plan()
			hasSort = plan != nil && boltPlanContainsOperator(plan, "Sort")
		}
		if !hasSort {
			t.Fatalf("Bolt %s omitted Sort without proving asin's domain: %#v", prefix, unsafeTrigSummary)
		}
	}
	unsafeLogQuery := `MATCH (n:BoltTrig) WHERE n.value >= -2 AND n.value <= 1 RETURN log(n.value) AS value ORDER BY value`
	for _, prefix := range []string{"EXPLAIN ", "PROFILE "} {
		unsafeLog, err := session.Run(prefix+unsafeLogQuery, nil)
		if err != nil {
			t.Fatalf("%sunsafe logarithm domain query: %v", prefix, err)
		}
		summary, err := unsafeLog.Consume()
		if err != nil {
			t.Fatal(err)
		}
		hasSort := false
		if prefix == "PROFILE " {
			profile := summary.Profile()
			hasSort = profile != nil && boltProfileContainsOperator(profile, "Sort")
		} else {
			plan := summary.Plan()
			hasSort = plan != nil && boltPlanContainsOperator(plan, "Sort")
		}
		if !hasSort {
			t.Fatalf("Bolt %s removed Sort without proving log's input domain: %#v", prefix, summary)
		}
	}

	expansionQuery := `MATCH (n:BoltOrderExpand) WHERE n.age >= 1 MATCH (n)-[:EDGE]->(m) RETURN n.age AS age ORDER BY age`
	expansionExplain, err := session.Run(`EXPLAIN `+expansionQuery, nil)
	if err != nil {
		t.Fatalf("EXPLAIN range order through bound MATCH expansion: %v", err)
	}
	expansionExplainSummary, err := expansionExplain.Consume()
	if err != nil {
		t.Fatal(err)
	}
	if plan := expansionExplainSummary.Plan(); plan == nil || boltPlanContainsOperator(plan, "Sort") ||
		!boltPlanContainsOperator(plan, "NodeIndexSeek") || !boltPlanContainsOperator(plan, "Expand(All)") {
		t.Fatalf("Bolt EXPLAIN failed to preserve range order through bound MATCH expansion: %#v", plan)
	}
	expansionProfile, err := session.Run(`PROFILE `+expansionQuery, nil)
	if err != nil {
		t.Fatalf("PROFILE range order through bound MATCH expansion: %v", err)
	}
	var expandedAges []int64
	for expansionProfile.Next() {
		expandedAges = append(expandedAges, expansionProfile.Record().Values[0].(int64))
	}
	if err := expansionProfile.Err(); err != nil {
		t.Fatal(err)
	}
	expansionProfileSummary, err := expansionProfile.Consume()
	if err != nil {
		t.Fatal(err)
	}
	if want := []int64{1, 1, 2, 2, 3, 3}; !reflect.DeepEqual(expandedAges, want) ||
		expansionProfileSummary.Profile() == nil || boltProfileContainsOperator(expansionProfileSummary.Profile(), "Sort") {
		t.Fatalf("Bolt PROFILE bound expansion rows/order or plan = %v / %#v", expandedAges, expansionProfileSummary.Profile())
	}
	optionalQuery := `MATCH (n:BoltOrderExpand) WHERE n.age >= 1 OPTIONAL MATCH (n)-[:EDGE]->(m) RETURN n.age AS age ORDER BY age`
	optionalExplain, err := session.Run(`EXPLAIN `+optionalQuery, nil)
	if err != nil {
		t.Fatalf("EXPLAIN range order through OPTIONAL MATCH expansion: %v", err)
	}
	optionalExplainSummary, err := optionalExplain.Consume()
	if err != nil {
		t.Fatal(err)
	}
	if plan := optionalExplainSummary.Plan(); plan == nil || boltPlanContainsOperator(plan, "Sort") ||
		!boltPlanContainsOperator(plan, "NodeIndexSeek") || !boltPlanContainsOperator(plan, "OptionalExpand(All)") {
		t.Fatalf("Bolt EXPLAIN failed to preserve range order through OPTIONAL MATCH: %#v", plan)
	}
	optionalProfile, err := session.Run(`PROFILE `+optionalQuery, nil)
	if err != nil {
		t.Fatalf("PROFILE range order through OPTIONAL MATCH expansion: %v", err)
	}
	var optionalAges []int64
	for optionalProfile.Next() {
		optionalAges = append(optionalAges, optionalProfile.Record().Values[0].(int64))
	}
	if err := optionalProfile.Err(); err != nil {
		t.Fatal(err)
	}
	optionalSummary, err := optionalProfile.Consume()
	if err != nil {
		t.Fatal(err)
	}
	if want := []int64{1, 1, 2, 2, 3, 3, 4}; !reflect.DeepEqual(optionalAges, want) ||
		optionalSummary.Profile() == nil || boltProfileContainsOperator(optionalSummary.Profile(), "Sort") {
		t.Fatalf("Bolt PROFILE optional expansion rows/order or plan = %v / %#v", optionalAges, optionalSummary.Profile())
	}
	optionalMultiHopQuery := `MATCH (n:BoltOrderExpand) WHERE n.age >= 1 OPTIONAL MATCH (n)-[:EDGE]->(:BoltTarget)-[:NEXT]->(:BoltLeaf) RETURN n.age AS age ORDER BY age`
	optionalMultiHopExplain, err := session.Run(`EXPLAIN `+optionalMultiHopQuery, nil)
	if err != nil {
		t.Fatalf("EXPLAIN optional multi-hop range order: %v", err)
	}
	optionalMultiHopExplainSummary, err := optionalMultiHopExplain.Consume()
	if err != nil {
		t.Fatal(err)
	}
	if plan := optionalMultiHopExplainSummary.Plan(); plan == nil || boltPlanContainsOperator(plan, "Sort") ||
		!boltPlanContainsOperator(plan, "NodeIndexSeek") || !boltPlanContainsOperator(plan, "OptionalExpand(All)") {
		t.Fatalf("Bolt EXPLAIN failed to preserve range order through optional multi-hop MATCH: %#v", plan)
	}
	optionalMultiHopProfile, err := session.Run(`PROFILE `+optionalMultiHopQuery, nil)
	if err != nil {
		t.Fatalf("PROFILE optional multi-hop range order: %v", err)
	}
	var optionalMultiHopAges []int64
	for optionalMultiHopProfile.Next() {
		optionalMultiHopAges = append(optionalMultiHopAges, optionalMultiHopProfile.Record().Values[0].(int64))
	}
	if err := optionalMultiHopProfile.Err(); err != nil {
		t.Fatal(err)
	}
	optionalMultiHopSummary, err := optionalMultiHopProfile.Consume()
	if err != nil {
		t.Fatal(err)
	}
	if want := []int64{1, 1, 2, 2, 3, 3, 4}; !reflect.DeepEqual(optionalMultiHopAges, want) ||
		optionalMultiHopSummary.Profile() == nil || boltProfileContainsOperator(optionalMultiHopSummary.Profile(), "Sort") {
		t.Fatalf("Bolt PROFILE optional multi-hop rows/order or plan = %v / %#v", optionalMultiHopAges, optionalMultiHopSummary.Profile())
	}
	optionalShortestQuery := `CYPHER 25 MATCH (n:BoltOrderExpand) WHERE n.age >= 1 OPTIONAL MATCH p = SHORTEST 1 (n)-[:EDGE]->(:BoltTarget)-[:NEXT]->(:BoltLeaf) RETURN n.age AS age, length(p) AS hops ORDER BY age`
	optionalShortestProfile, err := session.Run(`PROFILE `+optionalShortestQuery, nil)
	if err != nil {
		t.Fatalf("PROFILE optional shortest-path range order: %v", err)
	}
	var optionalShortestRows [][]any
	for optionalShortestProfile.Next() {
		optionalShortestRows = append(optionalShortestRows, append([]any(nil), optionalShortestProfile.Record().Values...))
	}
	if err := optionalShortestProfile.Err(); err != nil {
		t.Fatal(err)
	}
	optionalShortestSummary, err := optionalShortestProfile.Consume()
	if err != nil {
		t.Fatal(err)
	}
	shortestWant := [][]any{
		{int64(1), int64(2)}, {int64(1), int64(2)},
		{int64(2), int64(2)}, {int64(2), int64(2)},
		{int64(3), int64(2)}, {int64(3), int64(2)},
		{int64(4), nil},
	}
	if !reflect.DeepEqual(optionalShortestRows, shortestWant) || optionalShortestSummary.Profile() == nil || boltProfileContainsOperator(optionalShortestSummary.Profile(), "Sort") {
		t.Fatalf("Bolt PROFILE optional shortest-path rows/order or plan = %#v / %#v", optionalShortestRows, optionalShortestSummary.Profile())
	}
	optionalQuantifiedQuery := `CYPHER 25 MATCH (n:BoltOrderExpand) WHERE n.age >= 1 LET age = n.age OPTIONAL MATCH p = SHORTEST 1 ((n)-[:EDGE]->(m:BoltTarget)){1,2} RETURN age, length(p) ORDER BY age`
	optionalQuantifiedProfile, err := session.Run(`PROFILE `+optionalQuantifiedQuery, nil)
	if err != nil {
		t.Fatalf("PROFILE optional quantified range order: %v", err)
	}
	var optionalQuantifiedRows [][]any
	for optionalQuantifiedProfile.Next() {
		optionalQuantifiedRows = append(optionalQuantifiedRows, append([]any(nil), optionalQuantifiedProfile.Record().Values...))
	}
	if err := optionalQuantifiedProfile.Err(); err != nil {
		t.Fatal(err)
	}
	optionalQuantifiedSummary, err := optionalQuantifiedProfile.Consume()
	if err != nil {
		t.Fatal(err)
	}
	quantifiedWant := [][]any{
		{int64(1), int64(1)}, {int64(1), int64(1)},
		{int64(2), int64(1)}, {int64(2), int64(1)},
		{int64(3), int64(1)}, {int64(3), int64(1)},
		{int64(4), nil},
	}
	if !reflect.DeepEqual(optionalQuantifiedRows, quantifiedWant) || optionalQuantifiedSummary.Profile() == nil || boltProfileContainsOperator(optionalQuantifiedSummary.Profile(), "Sort") {
		t.Fatalf("Bolt PROFILE optional quantified rows/order or plan = %#v / %#v", optionalQuantifiedRows, optionalQuantifiedSummary.Profile())
	}
	optionalMultiplePatternsQuery := `MATCH (n:BoltOrderExpand) WHERE n.age >= 1 OPTIONAL MATCH (n)-[:EDGE]->(m), (n)-[:EDGE]->(k) RETURN n.age AS age ORDER BY age`
	optionalMultiplePatternsProfile, err := session.Run(`PROFILE `+optionalMultiplePatternsQuery, nil)
	if err != nil {
		t.Fatalf("PROFILE optional multiple-pattern range order: %v", err)
	}
	var optionalMultiplePatternsAges []int64
	for optionalMultiplePatternsProfile.Next() {
		optionalMultiplePatternsAges = append(optionalMultiplePatternsAges, optionalMultiplePatternsProfile.Record().Values[0].(int64))
	}
	if err := optionalMultiplePatternsProfile.Err(); err != nil {
		t.Fatal(err)
	}
	optionalMultiplePatternsSummary, err := optionalMultiplePatternsProfile.Consume()
	if err != nil {
		t.Fatal(err)
	}
	if want := []int64{1, 1, 2, 2, 3, 3, 4}; !reflect.DeepEqual(optionalMultiplePatternsAges, want) || optionalMultiplePatternsSummary.Profile() == nil {
		t.Fatalf("Bolt PROFILE optional multiple-pattern rows/order = %v / %#v", optionalMultiplePatternsAges, optionalMultiplePatternsSummary.Profile())
	}
	if boltProfileContainsOperator(optionalMultiplePatternsSummary.Profile(), "Sort") {
		t.Fatalf("Bolt PROFILE optional multiple-pattern retained Sort: %#v", optionalMultiplePatternsSummary.Profile())
	}
	optionalConnectedPatternsQuery := `MATCH (n:BoltOrderExpand) WHERE n.age >= 1 OPTIONAL MATCH (n)-[:EDGE]->(m), (m)-[:NEXT]->(:BoltLeaf) RETURN n.age AS age ORDER BY age`
	optionalConnectedPatternsProfile, err := session.Run(`PROFILE `+optionalConnectedPatternsQuery, nil)
	if err != nil {
		t.Fatalf("PROFILE optional connected-pattern range order: %v", err)
	}
	var optionalConnectedPatternsAges []int64
	for optionalConnectedPatternsProfile.Next() {
		optionalConnectedPatternsAges = append(optionalConnectedPatternsAges, optionalConnectedPatternsProfile.Record().Values[0].(int64))
	}
	if err := optionalConnectedPatternsProfile.Err(); err != nil {
		t.Fatal(err)
	}
	optionalConnectedPatternsSummary, err := optionalConnectedPatternsProfile.Consume()
	if err != nil {
		t.Fatal(err)
	}
	if want := []int64{1, 1, 2, 2, 3, 3, 4}; !reflect.DeepEqual(optionalConnectedPatternsAges, want) ||
		optionalConnectedPatternsSummary.Profile() == nil || boltProfileContainsOperator(optionalConnectedPatternsSummary.Profile(), "Sort") {
		t.Fatalf("Bolt PROFILE optional connected-pattern rows/order or plan = %v / %#v", optionalConnectedPatternsAges, optionalConnectedPatternsSummary.Profile())
	}
	optionalVariableLengthQuery := `MATCH (n:BoltOrderExpand) WHERE n.age >= 1 OPTIONAL MATCH (n)-[:EDGE*1..2]->(m) RETURN n.age AS age ORDER BY age`
	optionalVariableLengthProfile, err := session.Run(`PROFILE `+optionalVariableLengthQuery, nil)
	if err != nil {
		t.Fatalf("PROFILE optional variable-length range order: %v", err)
	}
	var optionalVariableLengthAges []int64
	for optionalVariableLengthProfile.Next() {
		optionalVariableLengthAges = append(optionalVariableLengthAges, optionalVariableLengthProfile.Record().Values[0].(int64))
	}
	if err := optionalVariableLengthProfile.Err(); err != nil {
		t.Fatal(err)
	}
	optionalVariableLengthSummary, err := optionalVariableLengthProfile.Consume()
	if err != nil {
		t.Fatal(err)
	}
	if want := []int64{1, 1, 2, 2, 3, 3, 4}; !reflect.DeepEqual(optionalVariableLengthAges, want) ||
		optionalVariableLengthSummary.Profile() == nil || boltProfileContainsOperator(optionalVariableLengthSummary.Profile(), "Sort") {
		t.Fatalf("Bolt PROFILE optional variable-length rows/order or plan = %v / %#v", optionalVariableLengthAges, optionalVariableLengthSummary.Profile())
	}
	optionalVariableLengthChainQuery := `MATCH (n:BoltOrderExpand) WHERE n.age >= 1 OPTIONAL MATCH (n)-[:EDGE*1..2]->(m), (m)-[:NEXT]->(:BoltLeaf) RETURN n.age AS age ORDER BY age`
	optionalVariableLengthChainProfile, err := session.Run(`PROFILE `+optionalVariableLengthChainQuery, nil)
	if err != nil {
		t.Fatalf("PROFILE optional variable-length chain order: %v", err)
	}
	var optionalVariableLengthChainAges []int64
	for optionalVariableLengthChainProfile.Next() {
		optionalVariableLengthChainAges = append(optionalVariableLengthChainAges, optionalVariableLengthChainProfile.Record().Values[0].(int64))
	}
	if err := optionalVariableLengthChainProfile.Err(); err != nil {
		t.Fatal(err)
	}
	optionalVariableLengthChainSummary, err := optionalVariableLengthChainProfile.Consume()
	if err != nil {
		t.Fatal(err)
	}
	if want := []int64{1, 1, 2, 2, 3, 3, 4}; !reflect.DeepEqual(optionalVariableLengthChainAges, want) ||
		optionalVariableLengthChainSummary.Profile() == nil || boltProfileContainsOperator(optionalVariableLengthChainSummary.Profile(), "Sort") {
		t.Fatalf("Bolt PROFILE optional variable-length chain rows/order or plan = %v / %#v", optionalVariableLengthChainAges, optionalVariableLengthChainSummary.Profile())
	}

	multiHopQuery := `MATCH (n:BoltOrderMulti)-[:EDGE]->(:BoltMultiTarget)-[:NEXT]->(:BoltMultiLeaf) WHERE n.age >= 1 RETURN n.age AS age ORDER BY age`
	multiHopExplain, err := session.Run(`EXPLAIN `+multiHopQuery, nil)
	if err != nil {
		t.Fatalf("EXPLAIN multi-hop range-index expansion: %v", err)
	}
	multiHopExplainSummary, err := multiHopExplain.Consume()
	if err != nil {
		t.Fatal(err)
	}
	if plan := multiHopExplainSummary.Plan(); plan == nil || boltPlanContainsOperator(plan, "Sort") ||
		!boltPlanContainsOperator(plan, "NodeIndexSeek") || !boltPlanContainsOperator(plan, "Expand(All)") {
		t.Fatalf("Bolt EXPLAIN failed to preserve range order through a multi-hop MATCH: %#v", plan)
	}
	multiHopProfile, err := session.Run(`PROFILE `+multiHopQuery, nil)
	if err != nil {
		t.Fatalf("PROFILE multi-hop range-index expansion: %v", err)
	}
	var multiHopAges []int64
	for multiHopProfile.Next() {
		multiHopAges = append(multiHopAges, multiHopProfile.Record().Values[0].(int64))
	}
	if err := multiHopProfile.Err(); err != nil {
		t.Fatal(err)
	}
	multiHopSummary, err := multiHopProfile.Consume()
	if err != nil {
		t.Fatal(err)
	}
	if want := []int64{1, 1, 2, 2, 3, 3}; !reflect.DeepEqual(multiHopAges, want) ||
		multiHopSummary.Profile() == nil || boltProfileContainsOperator(multiHopSummary.Profile(), "Sort") {
		t.Fatalf("Bolt PROFILE multi-hop rows/order or plan = %v / %#v", multiHopAges, multiHopSummary.Profile())
	}

	for _, test := range []struct {
		name  string
		query string
		want  [][]any
	}{
		{
			name:  "grouped aggregate",
			query: `MATCH (n:BoltAggregateOrder) WHERE n.age >= 1 RETURN n.age AS age, count(*) AS total ORDER BY age`,
			want:  [][]any{{int64(1), int64(1)}, {int64(2), int64(2)}, {int64(3), int64(1)}, {int64(4), int64(2)}},
		},
		{
			name:  "distinct",
			query: `MATCH (n:BoltAggregateOrder) WHERE n.age >= 1 RETURN DISTINCT n.age AS age ORDER BY age`,
			want:  [][]any{{int64(1)}, {int64(2)}, {int64(3)}, {int64(4)}},
		},
		{
			name:  "aggregate through with",
			query: `MATCH (n:BoltAggregateOrder) WHERE n.age >= 1 WITH n.age AS age, count(*) AS total RETURN age, total ORDER BY age`,
			want:  [][]any{{int64(1), int64(1)}, {int64(2), int64(2)}, {int64(3), int64(1)}, {int64(4), int64(2)}},
		},
		{
			name:  "distinct through with",
			query: `MATCH (n:BoltAggregateOrder) WHERE n.age >= 1 WITH DISTINCT n.age AS age RETURN age ORDER BY age`,
			want:  [][]any{{int64(1)}, {int64(2)}, {int64(3)}, {int64(4)}},
		},
		{
			name:  "reversed aggregate through with",
			query: `MATCH (n:BoltAggregateOrder) WHERE n.age >= 1 WITH -n.age AS age, count(*) AS total RETURN age, total ORDER BY age DESC`,
			want:  [][]any{{int64(-1), int64(1)}, {int64(-2), int64(2)}, {int64(-3), int64(1)}, {int64(-4), int64(2)}},
		},
		{
			name:  "explicit group by alias through with",
			query: `CYPHER 25 MATCH (n:BoltAggregateOrder) WHERE n.age >= 1 WITH n.age AS age, count(*) AS total GROUP BY age RETURN age, total ORDER BY age`,
			want:  [][]any{{int64(1), int64(1)}, {int64(2), int64(2)}, {int64(3), int64(1)}, {int64(4), int64(2)}},
		},
		{
			name:  "monotonic computed explicit group key",
			query: `CYPHER 25 MATCH (n:BoltAggregateOrder) WHERE n.age >= 1 WITH n.age + 10 AS age, count(*) AS total GROUP BY age RETURN age, total ORDER BY age`,
			want:  [][]any{{int64(11), int64(1)}, {int64(12), int64(2)}, {int64(13), int64(1)}, {int64(14), int64(2)}},
		},
	} {
		explained, err := session.Run(`EXPLAIN `+test.query, nil)
		if err != nil {
			t.Fatalf("EXPLAIN %s using a range order: %v", test.name, err)
		}
		explainSummary, err := explained.Consume()
		if err != nil {
			t.Fatal(err)
		}
		if plan := explainSummary.Plan(); plan == nil || boltPlanContainsOperator(plan, "Sort") ||
			!boltPlanContainsOperator(plan, "NodeIndexSeek") {
			t.Fatalf("Bolt EXPLAIN %s did not use index-provided grouping order: %#v", test.name, plan)
		}
		profiled, err := session.Run(`PROFILE `+test.query, nil)
		if err != nil {
			t.Fatalf("PROFILE %s using a range order: %v", test.name, err)
		}
		var rows [][]any
		for profiled.Next() {
			rows = append(rows, append([]any(nil), profiled.Record().Values...))
		}
		if err := profiled.Err(); err != nil {
			t.Fatal(err)
		}
		profileSummary, err := profiled.Consume()
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(rows, test.want) || profileSummary.Profile() == nil ||
			boltProfileContainsOperator(profileSummary.Profile(), "Sort") {
			t.Fatalf("Bolt PROFILE %s rows/order or plan = %v / %#v", test.name, rows, profileSummary.Profile())
		}
	}
	unsafeAggregation := `MATCH (n:BoltAggregateOrder) WHERE n.age >= 1 WITH n.age AS age, count(*) AS total RETURN total ORDER BY total`
	unsafeExplain, err := session.Run(`EXPLAIN `+unsafeAggregation, nil)
	if err != nil {
		t.Fatal(err)
	}
	unsafeSummary, err := unsafeExplain.Consume()
	if err != nil {
		t.Fatal(err)
	}
	if plan := unsafeSummary.Plan(); plan == nil || !boltPlanContainsOperator(plan, "Sort") {
		t.Fatalf("Bolt EXPLAIN removed Sort for a non-index aggregate key: %#v", plan)
	}
	for _, test := range []struct {
		name  string
		query string
		want  [][]any
	}{
		{
			name:  "composite aggregate through with",
			query: `MATCH (n:BoltComposite) WHERE n.tenant = 'acme' AND n.age >= 20 WITH n.age AS age, n.score AS score, count(*) AS total RETURN age, score, total ORDER BY age, score`,
			want:  [][]any{{int64(20), int64(1), int64(1)}, {int64(20), int64(2), int64(1)}, {int64(21), int64(0), int64(1)}},
		},
		{
			name:  "composite distinct through with",
			query: `MATCH (n:BoltComposite) WHERE n.tenant = 'acme' AND n.age >= 20 WITH DISTINCT n.age AS age, n.score AS score RETURN age, score ORDER BY age, score`,
			want:  [][]any{{int64(20), int64(1)}, {int64(20), int64(2)}, {int64(21), int64(0)}},
		},
		{
			name:  "composite explicit group by aliases",
			query: `CYPHER 25 MATCH (n:BoltComposite) WHERE n.tenant = 'acme' AND n.age >= 20 WITH n.age AS age, n.score AS score, count(*) AS total GROUP BY age, score RETURN age, score, total ORDER BY age, score`,
			want:  [][]any{{int64(20), int64(1), int64(1)}, {int64(20), int64(2), int64(1)}, {int64(21), int64(0), int64(1)}},
		},
	} {
		explained, err := session.Run(`EXPLAIN `+test.query, nil)
		if err != nil {
			t.Fatalf("EXPLAIN %s: %v", test.name, err)
		}
		explainSummary, err := explained.Consume()
		if err != nil {
			t.Fatal(err)
		}
		if plan := explainSummary.Plan(); plan == nil || !boltPlanContainsOperator(plan, "Sort") ||
			!boltPlanContainsOperator(plan, "NodeIndexSeek") {
			t.Fatalf("Bolt EXPLAIN %s must retain Sort over the composite index seek: %#v", test.name, plan)
		}
		profiled, err := session.Run(`PROFILE `+test.query, nil)
		if err != nil {
			t.Fatalf("PROFILE %s: %v", test.name, err)
		}
		var rows [][]any
		for profiled.Next() {
			rows = append(rows, append([]any(nil), profiled.Record().Values...))
		}
		if err := profiled.Err(); err != nil {
			t.Fatal(err)
		}
		profileSummary, err := profiled.Consume()
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(rows, test.want) || profileSummary.Profile() == nil ||
			!boltProfileContainsOperator(profileSummary.Profile(), "Sort") {
			t.Fatalf("Bolt PROFILE %s rows/order or plan = %v / %#v", test.name, rows, profileSummary.Profile())
		}
	}

	monotoneQuery := `MATCH (n:BoltOrder) WHERE n.age >= 1 RETURN floor(n.age / 2.0) AS bucket ORDER BY bucket`
	monotoneExplain, err := session.Run(`EXPLAIN `+monotoneQuery, nil)
	if err != nil {
		t.Fatalf("EXPLAIN monotonic function projection over range index: %v", err)
	}
	monotoneExplainSummary, err := monotoneExplain.Consume()
	if err != nil {
		t.Fatal(err)
	}
	if plan := monotoneExplainSummary.Plan(); plan == nil || boltPlanContainsOperator(plan, "Sort") || !boltPlanContainsOperator(plan, "NodeIndexSeek") {
		t.Fatalf("Bolt EXPLAIN failed to propagate index order through floor(): %#v", plan)
	}
	monotoneProfile, err := session.Run(`PROFILE `+monotoneQuery, nil)
	if err != nil {
		t.Fatalf("PROFILE monotonic function projection over range index: %v", err)
	}
	var buckets []float64
	for monotoneProfile.Next() {
		buckets = append(buckets, monotoneProfile.Record().Values[0].(float64))
	}
	if err := monotoneProfile.Err(); err != nil {
		t.Fatal(err)
	}
	monotoneProfileSummary, err := monotoneProfile.Consume()
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(buckets, []float64{0, 1, 1}) || monotoneProfileSummary.Profile() == nil ||
		boltProfileContainsOperator(monotoneProfileSummary.Profile(), "Sort") {
		t.Fatalf("Bolt PROFILE floor() rows/order or plan = %v / %#v", buckets, monotoneProfileSummary.Profile())
	}

	filterQuery := `CYPHER 25 MATCH (n:BoltOrder) FILTER n.age >= 2 RETURN n.age AS age ORDER BY age`
	filterExplain, err := session.Run(`EXPLAIN `+filterQuery, nil)
	if err != nil {
		t.Fatalf("EXPLAIN standalone FILTER with range index: %v", err)
	}
	filterExplainSummary, err := filterExplain.Consume()
	if err != nil {
		t.Fatal(err)
	}
	filterPlan := filterExplainSummary.Plan()
	if filterPlan == nil || boltPlanContainsOperator(filterPlan, "Sort") ||
		!boltPlanContainsOperator(filterPlan, "NodeIndexSeek") || !boltPlanContainsOperator(filterPlan, "Filter") {
		t.Fatalf("Bolt EXPLAIN did not retain FILTER over an ordered range seek: %#v", filterPlan)
	}
	filterProfile, err := session.Run(`PROFILE `+filterQuery, nil)
	if err != nil {
		t.Fatalf("PROFILE standalone FILTER with range index: %v", err)
	}
	var filteredAges []int64
	for filterProfile.Next() {
		filteredAges = append(filteredAges, filterProfile.Record().Values[0].(int64))
	}
	if err := filterProfile.Err(); err != nil {
		t.Fatal(err)
	}
	filterProfileSummary, err := filterProfile.Consume()
	if err != nil {
		t.Fatal(err)
	}
	filterProfileTree := filterProfileSummary.Profile()
	if !reflect.DeepEqual(filteredAges, []int64{2, 3}) || filterProfileTree == nil ||
		boltProfileContainsOperator(filterProfileTree, "Sort") ||
		!boltProfileContainsOperator(filterProfileTree, "NodeIndexSeek") ||
		!boltProfileContainsOperator(filterProfileTree, "Filter") {
		t.Fatalf("Bolt PROFILE standalone FILTER rows=%v plan=%#v", filteredAges, filterProfileTree)
	}

	parameterQuery := `MATCH (n:BoltOrder) WHERE n.age >= 1 RETURN n.age * $scale + $offset AS value ORDER BY value`
	parameterValues := map[string]any{"scale": int64(2), "offset": int64(10)}
	parameterExplain, err := session.Run(`EXPLAIN `+parameterQuery, parameterValues)
	if err != nil {
		t.Fatalf("EXPLAIN parameterized monotonic projection: %v", err)
	}
	parameterExplainSummary, err := parameterExplain.Consume()
	if err != nil {
		t.Fatal(err)
	}
	if plan := parameterExplainSummary.Plan(); plan == nil || boltPlanContainsOperator(plan, "Sort") || !boltPlanContainsOperator(plan, "NodeIndexSeek") {
		t.Fatalf("Bolt EXPLAIN did not use the parameter-ordered range seek: %#v", plan)
	}
	parameterProfile, err := session.Run(`PROFILE `+parameterQuery, parameterValues)
	if err != nil {
		t.Fatalf("PROFILE parameterized monotonic projection: %v", err)
	}
	var parameterRows []int64
	for parameterProfile.Next() {
		parameterRows = append(parameterRows, parameterProfile.Record().Values[0].(int64))
	}
	if err := parameterProfile.Err(); err != nil {
		t.Fatal(err)
	}
	parameterProfileSummary, err := parameterProfile.Consume()
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(parameterRows, []int64{12, 14, 16}) {
		t.Fatalf("Bolt PROFILE parameterized projection rows = %v, want [12 14 16]", parameterRows)
	}
	if profile := parameterProfileSummary.Profile(); profile == nil || boltProfileContainsOperator(profile, "Sort") || !boltProfileContainsOperator(profile, "NodeIndexSeek") {
		t.Fatalf("Bolt PROFILE did not retain parameter-ordered range seek: %#v", profile)
	}

	mixedQuery := `MATCH (n:BoltComposite) WHERE n.tenant = 'acme' AND n.age >= 20 RETURN n.age AS age, n.score AS score ORDER BY age, score DESC`
	mixedExplain, err := session.Run(`EXPLAIN `+mixedQuery, nil)
	if err != nil {
		t.Fatal(err)
	}
	mixedExplainSummary, err := mixedExplain.Consume()
	if err != nil {
		t.Fatal(err)
	}
	if plan := mixedExplainSummary.Plan(); plan == nil || !boltPlanContainsOperator(plan, "Sort") || !boltPlanContainsOperator(plan, "NodeIndexSeek") {
		t.Fatalf("Bolt EXPLAIN did not retain Sort above the mixed-direction composite index seek (sort=%v seek=%v): %#v", boltPlanContainsOperator(plan, "Sort"), boltPlanContainsOperator(plan, "NodeIndexSeek"), plan)
	}
	mixedProfiled, err := session.Run(`PROFILE `+mixedQuery, nil)
	if err != nil {
		t.Fatal(err)
	}
	var mixedRows [][]int64
	for mixedProfiled.Next() {
		mixedRows = append(mixedRows, []int64{mixedProfiled.Record().Values[0].(int64), mixedProfiled.Record().Values[1].(int64)})
	}
	if err := mixedProfiled.Err(); err != nil {
		t.Fatal(err)
	}
	mixedSummary, err := mixedProfiled.Consume()
	if err != nil {
		t.Fatal(err)
	}
	mixedWant := [][]int64{{20, 2}, {20, 1}, {21, 0}}
	if !reflect.DeepEqual(mixedRows, mixedWant) {
		t.Fatalf("Bolt mixed-direction composite order = %v, want %v", mixedRows, mixedWant)
	}
	if profile := mixedSummary.Profile(); profile == nil || !boltProfileContainsOperator(profile, "Sort") || !boltProfileContainsOperator(profile, "NodeIndexSeek") {
		t.Fatalf("Bolt PROFILE did not expose Sort above the mixed-direction composite index seek: %#v", profile)
	}

	framedQPP := `MATCH (n:BoltFramedOrder) WHERE n.age >= 20 MATCH (n)-[:PREFIX]->() (()-[:REPEAT]->(m:BoltFramedLeaf)){1,2} RETURN n.age ORDER BY n.age`
	framedExplain, err := session.Run(`EXPLAIN `+framedQPP, nil)
	if err != nil {
		t.Fatalf("Bolt EXPLAIN ordered fixed-prefix/QPP expansion: %v", err)
	}
	framedExplainSummary, err := framedExplain.Consume()
	if err != nil || framedExplainSummary.Plan() == nil ||
		boltPlanContainsOperator(framedExplainSummary.Plan(), "Sort") ||
		!boltPlanContainsOperator(framedExplainSummary.Plan(), "NodeIndexSeek") {
		t.Fatalf("Bolt EXPLAIN did not retain ordered range access through fixed-prefix/QPP expansion: %#v, err=%v", framedExplainSummary, err)
	}
	framedProfile, err := session.Run(`PROFILE `+framedQPP, nil)
	if err != nil {
		t.Fatalf("Bolt PROFILE ordered fixed-prefix/QPP expansion: %v", err)
	}
	var framedAges []int64
	for framedProfile.Next() {
		framedAges = append(framedAges, framedProfile.Record().Values[0].(int64))
	}
	if err := framedProfile.Err(); err != nil {
		t.Fatal(err)
	}
	framedProfileSummary, err := framedProfile.Consume()
	if err != nil || !reflect.DeepEqual(framedAges, []int64{20, 20, 30, 30, 40, 40}) ||
		framedProfileSummary.Profile() == nil ||
		boltProfileContainsOperator(framedProfileSummary.Profile(), "Sort") {
		t.Fatalf("Bolt PROFILE fixed-prefix/QPP order or plan = %v / %#v, err=%v", framedAges, framedProfileSummary, err)
	}

	sortResult, err := session.Run(`PROFILE MATCH (n:BoltSort) RETURN n.age AS age ORDER BY age`, nil)
	if err != nil {
		t.Fatal(err)
	}
	sortSummary, err := sortResult.Consume()
	if err != nil {
		t.Fatal(err)
	}
	sortProfile := sortSummary.Profile()
	if sortProfile == nil {
		t.Fatal("Bolt PROFILE omitted its profile tree")
	}
	if sortTime, ok := boltProfileOperatorTime(sortProfile, "Sort"); !ok || sortTime <= 0 {
		t.Fatalf("Bolt PROFILE did not return measured Sort time: %#v (time=%d, found=%v)", sortProfile, sortTime, ok)
	}
}

func TestBoltThreeAnchorRangeAndBoundExpansionProfileCounters(t *testing.T) {
	database, err := db.OpenSingleFile(filepath.Join(t.TempDir(), "three-anchor-range-profile.gqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close() //nolint:errcheck
	server := NewServerWithAuth(database, "GrafQLite 1.0", "neo4j", "password")
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go server.Serve(listener)
	defer listener.Close()
	driver, err := neo4j.NewDriver(fmt.Sprintf("bolt://127.0.0.1:%d", listener.Addr().(*net.TCPAddr).Port), neo4j.BasicAuth("neo4j", "password", ""))
	if err != nil {
		t.Fatal(err)
	}
	defer driver.Close()
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer session.Close()

	setup := []string{
		`CREATE RANGE INDEX person_age_profile FOR (a:ProfilePerson) ON (a.age)`,
		`CREATE (:ProfileRoot), (:ProfilePerson {age: 40}), (:ProfilePerson {age: 20}), (:ProfilePerson {age: 30}), (:ProfilePerson {age: 25})`,
		`MATCH (a:ProfilePerson), (root:ProfileRoot) WHERE a.age IN [20, 30, 40] CREATE (root)-[:ProfileS]->(a)`,
		`MATCH (a:ProfilePerson) WHERE a.age < 100 CREATE (a)-[:ProfileM]->(:ProfileCompanion)`,
		`MATCH (a:ProfilePerson)-[:ProfileM]->(b:ProfileCompanion) WHERE a.age IN [20, 30, 40] CREATE (b)-[:ProfileR]->(:ProfileTarget), (b)-[:ProfileR]->(:ProfileTarget)`,
		`MATCH (target:ProfileTarget) CREATE (target)-[:ProfileSinkEdge]->(:ProfileSink)`,
	}
	for _, statement := range setup {
		result, runErr := session.Run(statement, nil)
		if runErr == nil {
			_, runErr = result.Consume()
		}
		if runErr != nil {
			t.Fatalf("create Bolt three-anchor fixture with %q: %v", statement, runErr)
		}
	}
	await, err := session.Run(`CALL db.awaitIndexes(30000)`, nil)
	if err == nil {
		_, err = await.Consume()
	}
	if err != nil {
		t.Fatal(err)
	}
	for _, warmup := range []string{
		`PROFILE MATCH (n:ProfileRoot) RETURN n`,
		`PROFILE MATCH (n:ProfileTarget) RETURN n`,
		`PROFILE MATCH (a:ProfilePerson) WITH a ORDER BY id(a) LIMIT 100 MATCH (a)<-[:ProfileS]-(n:ProfileRoot) RETURN n`,
		`PROFILE MATCH (b:ProfileCompanion) WITH b ORDER BY id(b) LIMIT 100 MATCH (b)-[:ProfileR]->(n:ProfileTarget) RETURN n`,
		`PROFILE MATCH (a:ProfilePerson) WHERE a.age >= 20 MATCH (a)-[:ProfileM]->(b) WITH a,b ORDER BY a.age LIMIT 100 MATCH (:ProfileRoot)-[:ProfileS]->(a)-[:ProfileM]->(b)-[:ProfileR]->(:ProfileTarget) RETURN a.age ORDER BY a.age`,
		`PROFILE MATCH (a:ProfilePerson) WHERE a.age >= 20 MATCH (a)-[:ProfileM]->(b) WITH a,b ORDER BY a.age LIMIT 100 OPTIONAL MATCH (:ProfileRoot)-[:ProfileS]->(a)-[:ProfileM]->(b)-[:ProfileR]->(:ProfileTarget) RETURN a.age ORDER BY a.age`,
		`PROFILE MATCH (a:ProfilePerson) WHERE a.age >= 20 MATCH (a)-[:ProfileM]->(b) WITH a,b ORDER BY a.age LIMIT 100 OPTIONAL MATCH path=(:ProfileRoot)-[:ProfileS]->(a)-[:ProfileM]->(b)-[:ProfileR]->(:ProfileTarget) RETURN a.age, length(path) ORDER BY a.age`,
	} {
		result, err := session.Run(warmup, nil)
		if err != nil {
			t.Fatalf("PROFILE warmup before three-anchor probe: %v", err)
		}
		if _, err := result.Consume(); err != nil {
			t.Fatalf("consume PROFILE warmup before three-anchor probe: %v", err)
		}
	}
	query := `PROFILE MATCH (a:ProfilePerson) WHERE a.age >= 20 MATCH (a)-[:ProfileM]->(b) MATCH (b)-[:ProfileR]->(c:ProfileTarget) ` +
		`WITH a,b,c ORDER BY a.age LIMIT 100 MATCH (:ProfileRoot)-[:ProfileS]->(a)-[:ProfileM]->(b)-[:ProfileR]->(c)-[:ProfileSinkEdge]->(:ProfileSink) RETURN a.age ORDER BY a.age`
	result, err := session.Run(query, nil)
	if err != nil {
		t.Fatal(err)
	}
	records, err := result.Collect()
	if err != nil || len(records) != 6 {
		t.Fatalf("Bolt three-anchor result rows=%d err=%v", len(records), err)
	}
	summary, err := result.Consume()
	if err != nil {
		t.Fatal(err)
	}
	profile := summary.Profile()
	seek := boltFindProfileOperator(profile, "NodeIndexSeekByRange")
	var boundRExpansion neo4j.ProfiledPlan
	var findR func(neo4j.ProfiledPlan)
	findR = func(operator neo4j.ProfiledPlan) {
		if operator == nil {
			return
		}
		if operator.Operator() == "Expand(All)" && strings.Contains(fmt.Sprint(operator.Arguments()["Details"]), "(b)-[:ProfileR]->(c)") {
			boundRExpansion = operator
		}
		for _, child := range operator.Children() {
			findR(child)
		}
	}
	findR(profile)
	if seek == nil || seek.Records() != 4 || seek.DbHits() != 5 {
		t.Errorf("Bolt NodeIndexSeekByRange rows/dbHits=%v/%v, want 4/5", profileRecords(seek), profileHits(seek))
	}
	if boundRExpansion == nil || boundRExpansion.Records() != 6 || boundRExpansion.DbHits() != 14 {
		t.Errorf("Bolt bound R Expand(All) rows/dbHits=%v/%v, want 6/14", profileRecords(boundRExpansion), profileHits(boundRExpansion))
	}
}

func profileRecords(plan neo4j.ProfiledPlan) int64 {
	if plan == nil {
		return -1
	}
	return plan.Records()
}

func profileHits(plan neo4j.ProfiledPlan) int64 {
	if plan == nil {
		return -1
	}
	return plan.DbHits()
}

func TestBoltOptionalMatchPlannerKeepsBoundInputAndNullExtension(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()
	driver := newDriver(t, uri)
	defer driver.Close()
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer session.Close()
	seed, err := session.Run(`CREATE (:Person {name: "Ada"})-[:KNOWS {since: 2010}]->(:Person {name: "Max"}), (:Person {name: "Lin"})`, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := seed.Consume(); err != nil {
		t.Fatal(err)
	}
	interiorQuery := `MATCH (m:Person {name: "Max"}) OPTIONAL MATCH (a:Person)-[:KNOWS]->(m)-[:WORKS_WITH]->(b:Person) RETURN m.name, a, b`
	interiorExplain, err := session.Run(`EXPLAIN `+interiorQuery, nil)
	if err != nil {
		t.Fatal(err)
	}
	interiorExplainSummary, err := interiorExplain.Consume()
	if err != nil || !boltPlanContainsOperator(interiorExplainSummary.Plan(), "Optional") || boltCountPlanOperators(interiorExplainSummary.Plan(), "Expand(All)") != 2 {
		t.Fatalf("Bolt EXPLAIN did not retain both interior-anchored expansions under Optional: operators=%v, plan=%#v, err=%v", boltPlanOperatorList(interiorExplainSummary.Plan()), interiorExplainSummary.Plan(), err)
	}
	interiorResult, err := session.Run(`PROFILE `+interiorQuery, nil)
	if err != nil {
		t.Fatal(err)
	}
	interiorRows, err := interiorResult.Collect()
	if err != nil || len(interiorRows) != 1 || !reflect.DeepEqual(interiorRows[0].Values, []any{"Max", nil, nil}) {
		t.Fatalf("Bolt OPTIONAL MATCH with a missing continuation rows = %#v, err=%v", interiorRows, err)
	}
	interiorProfileSummary, err := interiorResult.Consume()
	if err != nil {
		t.Fatal(err)
	}
	if optional := boltFindProfileOperator(interiorProfileSummary.Profile(), "Optional"); optional == nil || optional.Records() != 1 {
		t.Fatalf("Bolt PROFILE did not retain the input row after a partial interior-anchored match: %#v", interiorProfileSummary.Profile())
	}
	if _, err := session.Run(`CREATE (:N {name: "A"})-[:R]->(:N {name: "B"})-[:R]->(:N {name: "C"})-[:R]->(:N {name: "D"})-[:R]->(:N {name: "E"})`, nil); err != nil {
		t.Fatal(err)
	}
	multipleAnchors := `MATCH (b:N {name: "B"}), (d:N {name: "D"}) OPTIONAL MATCH (a:N)-[:R]->(b)-[:R]->(c:N)-[:R]->(d)-[:R]->(e:N) RETURN a.name, b.name, c.name, d.name, e.name`
	multipleAnchorExplain, err := session.Run(`EXPLAIN `+multipleAnchors, nil)
	if err != nil {
		t.Fatal(err)
	}
	multipleAnchorSummary, err := multipleAnchorExplain.Consume()
	if err != nil || !boltPlanContainsOperator(multipleAnchorSummary.Plan(), "Optional") || !boltPlanContainsOperator(multipleAnchorSummary.Plan(), "Apply") || !boltPlanContainsOperator(multipleAnchorSummary.Plan(), "Argument") || !boltPlanContainsOperator(multipleAnchorSummary.Plan(), "Expand(Into)") || !boltPlanContainsOperator(multipleAnchorSummary.Plan(), "Expand(All)") {
		t.Fatalf("Bolt EXPLAIN did not represent the optional multi-anchor Apply: operators=%v, err=%v", boltPlanOperatorList(multipleAnchorSummary.Plan()), err)
	}
	multipleAnchorResult, err := session.Run(multipleAnchors, nil)
	if err != nil {
		t.Fatal(err)
	}
	multipleAnchorRows, err := multipleAnchorResult.Collect()
	if err != nil || len(multipleAnchorRows) != 1 || !reflect.DeepEqual(multipleAnchorRows[0].Values, []any{"A", "B", "C", "D", "E"}) {
		t.Fatalf("Bolt multiple-interior-anchor rows = %#v, err=%v", multipleAnchorRows, err)
	}
	sharedAnchors := `MATCH REPEATABLE ELEMENTS (b:N {name: "B"})-[:R]->(c:N)-[:R]->(d:N {name: "D"}), (x:N)-[:R]->(b)-[:R]->(c)-[:R]->(d)-[:R]->(y:N) RETURN x.name, b.name, c.name, d.name, y.name`
	sharedAnchorExplain, err := session.Run(`EXPLAIN `+sharedAnchors, nil)
	if err != nil {
		t.Fatal(err)
	}
	sharedAnchorSummary, err := sharedAnchorExplain.Consume()
	if err != nil || boltCountPlanOperators(sharedAnchorSummary.Plan(), "Expand(Into)") < 2 {
		t.Fatalf("Bolt EXPLAIN omitted multiple shared-interior joins: %#v, err=%v", sharedAnchorSummary.Plan(), err)
	}
	sharedAnchorResult, err := session.Run(sharedAnchors, nil)
	if err != nil {
		t.Fatal(err)
	}
	sharedAnchorRows, err := sharedAnchorResult.Collect()
	if err != nil || len(sharedAnchorRows) != 1 || !reflect.DeepEqual(sharedAnchorRows[0].Values, []any{"A", "B", "C", "D", "E"}) {
		t.Fatalf("Bolt multiple shared-interior rows = %#v, err=%v", sharedAnchorRows, err)
	}
	query := `MATCH (a:Person) OPTIONAL MATCH (a)-[r:KNOWS WHERE r.since > 2015]->(b:Person WHERE b.name = "Max") RETURN a.name, b.name ORDER BY a.name`
	explained, err := session.Run(`EXPLAIN `+query, nil)
	if err != nil {
		t.Fatal(err)
	}
	explainSummary, err := explained.Consume()
	if err != nil {
		t.Fatal(err)
	}
	optional := boltFindPlanOperator(explainSummary.Plan(), "OptionalExpand(All)")
	if optional == nil || !strings.Contains(optional.Arguments()["Details"].(string), "since > 2015") || boltPlanContainsOperator(explainSummary.Plan(), "Filter") {
		t.Fatalf("Bolt EXPLAIN optional pattern placement = %#v", explainSummary.Plan())
	}
	profiled, err := session.Run(`PROFILE `+query, nil)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := profiled.Collect()
	if err != nil || len(rows) != 3 || !reflect.DeepEqual(rows[0].Values, []any{"Ada", nil}) || !reflect.DeepEqual(rows[1].Values, []any{"Lin", nil}) || !reflect.DeepEqual(rows[2].Values, []any{"Max", nil}) {
		t.Fatalf("Bolt OPTIONAL MATCH rows = %#v, err=%v", rows, err)
	}
	profileSummary, err := profiled.Consume()
	if err != nil {
		t.Fatal(err)
	}
	profile := profileSummary.Profile()
	optionalProfile := boltFindProfileOperator(profile, "OptionalExpand(All)")
	if optionalProfile == nil || optionalProfile.Records() != 3 || optionalProfile.DbHits() == 0 || boltProfileContainsOperator(profile, "Filter") {
		if optionalProfile == nil {
			t.Fatalf("Bolt PROFILE omitted OptionalExpand(All): %#v", profile)
		}
		t.Fatalf("Bolt PROFILE optional expansion metrics/placement: records=%d dbHits=%d hasFilter=%v profile=%#v", optionalProfile.Records(), optionalProfile.DbHits(), boltProfileContainsOperator(profile, "Filter"), profile)
	}
	initialOptional, err := session.Run(`PROFILE OPTIONAL MATCH (n:DefinitelyMissing) RETURN n`, nil)
	if err != nil {
		t.Fatal(err)
	}
	initialRows, err := initialOptional.Collect()
	if err != nil || len(initialRows) != 1 || !reflect.DeepEqual(initialRows[0].Values, []any{nil}) {
		t.Fatalf("Bolt initial OPTIONAL MATCH rows = %#v, err=%v", initialRows, err)
	}
	initialSummary, err := initialOptional.Consume()
	if err != nil {
		t.Fatal(err)
	}
	initialProfile := boltFindProfileOperator(initialSummary.Profile(), "Optional")
	initialScanProfile := boltFindProfileOperator(initialSummary.Profile(), "NodeByLabelScan")
	if initialProfile == nil || initialProfile.Records() != 1 || initialProfile.DbHits() != 0 || initialScanProfile == nil || initialScanProfile.Records() != 0 {
		t.Fatalf("Bolt PROFILE omitted initial Optional null-extension: %#v", initialSummary.Profile())
	}
	initialPath, err := session.Run(`PROFILE OPTIONAL MATCH (a:Person)-[r:DOES_NOT_EXIST]->(b) RETURN a, r, b`, nil)
	if err != nil {
		t.Fatal(err)
	}
	initialPathRows, err := initialPath.Collect()
	if err != nil || len(initialPathRows) != 1 || !reflect.DeepEqual(initialPathRows[0].Values, []any{nil, nil, nil}) {
		t.Fatalf("Bolt initial optional path rows = %#v, err=%v", initialPathRows, err)
	}
	initialPathSummary, err := initialPath.Consume()
	if err != nil {
		t.Fatal(err)
	}
	initialPathProfile := boltFindProfileOperator(initialPathSummary.Profile(), "Optional")
	initialPathExpandProfile := boltFindProfileOperator(initialPathSummary.Profile(), "DirectedRelationshipTypeScan")
	if initialPathProfile == nil || initialPathProfile.Records() != 1 || initialPathProfile.DbHits() != 0 || initialPathExpandProfile == nil || initialPathExpandProfile.Records() != 0 {
		t.Fatalf("Bolt PROFILE omitted initial optional path null-extension: %#v", initialPathSummary.Profile())
	}
	initialQuantified, err := session.Run(`PROFILE OPTIONAL MATCH ((a:Person)-[r:DOES_NOT_EXIST]->(b:Person)){2} RETURN a, r, b`, nil)
	if err != nil {
		t.Fatal(err)
	}
	initialQuantifiedRows, err := initialQuantified.Collect()
	if err != nil || len(initialQuantifiedRows) != 1 || !reflect.DeepEqual(initialQuantifiedRows[0].Values, []any{nil, nil, nil}) {
		t.Fatalf("Bolt initial optional quantified-path rows = %#v, err=%v", initialQuantifiedRows, err)
	}
	initialQuantifiedSummary, err := initialQuantified.Consume()
	if err != nil {
		t.Fatal(err)
	}
	initialQuantifiedProfile := boltFindProfileOperator(initialQuantifiedSummary.Profile(), "Optional")
	if initialQuantifiedProfile == nil || initialQuantifiedProfile.Records() != 1 || initialQuantifiedProfile.DbHits() != 0 || !boltProfileContainsOperator(initialQuantifiedSummary.Profile(), "Repeat(Trail)") {
		t.Fatalf("Bolt PROFILE omitted initial optional quantified-path plan: %#v", initialQuantifiedSummary.Profile())
	}
	initialPrefixQuantified, err := session.Run(`PROFILE OPTIONAL MATCH (a:Person)-[p:KNOWS]->(b:Person) ((b:Person)-[r:KNOWS]->(c:Person)){1} RETURN a, p, b, r, c`, nil)
	if err != nil {
		t.Fatal(err)
	}
	initialPrefixQuantifiedRows, err := initialPrefixQuantified.Collect()
	if err != nil || len(initialPrefixQuantifiedRows) != 1 || !reflect.DeepEqual(initialPrefixQuantifiedRows[0].Values, []any{nil, nil, nil, nil, nil}) {
		t.Fatalf("Bolt initial optional prefix/quantified-path rows = %#v, err=%v", initialPrefixQuantifiedRows, err)
	}
	initialPrefixQuantifiedSummary, err := initialPrefixQuantified.Consume()
	if err != nil {
		t.Fatal(err)
	}
	initialPrefixOptionalProfile := boltFindProfileOperator(initialPrefixQuantifiedSummary.Profile(), "Optional")
	if initialPrefixOptionalProfile == nil || initialPrefixOptionalProfile.Records() != 1 || initialPrefixOptionalProfile.DbHits() != 0 || !boltProfileContainsOperator(initialPrefixQuantifiedSummary.Profile(), "Repeat(Trail)") {
		t.Fatalf("Bolt PROFILE omitted initial optional prefix/quantified-path plan: %#v", initialPrefixQuantifiedSummary.Profile())
	}
	commaOptional, err := session.Run(`PROFILE OPTIONAL MATCH (a:Person), (missing:DefinitelyMissing) RETURN a.name, missing`, nil)
	if err != nil {
		t.Fatal(err)
	}
	commaOptionalRows, err := commaOptional.Collect()
	if err != nil || len(commaOptionalRows) != 1 || !reflect.DeepEqual(commaOptionalRows[0].Values, []any{nil, nil}) {
		t.Fatalf("Bolt comma-pattern OPTIONAL MATCH rows = %#v, err=%v", commaOptionalRows, err)
	}
	commaOptionalSummary, err := commaOptional.Consume()
	if err != nil {
		t.Fatal(err)
	}
	commaOptionalProfile := boltFindProfileOperator(commaOptionalSummary.Profile(), "Optional")
	if commaOptionalProfile == nil || commaOptionalProfile.Records() != 1 || commaOptionalProfile.DbHits() != 0 {
		t.Fatalf("Bolt PROFILE omitted comma-pattern Optional null-extension: operator=%v rows=%d hits=%d profile=%#v", commaOptionalProfile, commaOptionalProfile.Records(), commaOptionalProfile.DbHits(), commaOptionalSummary.Profile())
	}
	boundCommaQuery := `MATCH (seed:Person {name: "Ada"}) OPTIONAL MATCH (a:DefinitelyMissing), (b:DefinitelyMissing) RETURN seed.name, a, b`
	boundCommaExplain, err := session.Run(`EXPLAIN `+boundCommaQuery, nil)
	if err != nil {
		t.Fatal(err)
	}
	boundCommaExplainSummary, err := boundCommaExplain.Consume()
	if err != nil {
		t.Fatal(err)
	}
	boundCommaPlan := boundCommaExplainSummary.Plan()
	if !boltPlanContainsOperator(boundCommaPlan, "Optional") || !boltPlanContainsOperator(boundCommaPlan, "Apply") || !boltPlanContainsOperator(boundCommaPlan, "CartesianProduct") {
		t.Fatalf("Bolt EXPLAIN omitted bound multi-pattern optional apply: %#v", boundCommaPlan)
	}
	boundComma, err := session.Run(`PROFILE `+boundCommaQuery, nil)
	if err != nil {
		t.Fatal(err)
	}
	boundCommaRows, err := boundComma.Collect()
	if err != nil || len(boundCommaRows) != 1 || !reflect.DeepEqual(boundCommaRows[0].Values, []any{"Ada", nil, nil}) {
		t.Fatalf("Bolt bound multi-pattern OPTIONAL MATCH rows = %#v, err=%v", boundCommaRows, err)
	}
	boundCommaSummary, err := boundComma.Consume()
	if err != nil {
		t.Fatal(err)
	}
	boundCommaOptionalProfile := boltFindProfileOperator(boundCommaSummary.Profile(), "Optional")
	if boundCommaOptionalProfile == nil || boundCommaOptionalProfile.Records() != 1 {
		t.Fatalf("Bolt PROFILE omitted bound multi-pattern Optional row: %#v", boundCommaSummary.Profile())
	}
	dependentCommaQuery := `MATCH (a:Person {name: "Ada"}) OPTIONAL MATCH (a)-[r:KNOWS]->(b:Person), (b)-[s:WORKS_WITH]->(c:Person) RETURN a.name, b, c`
	dependentCommaExplain, err := session.Run(`EXPLAIN `+dependentCommaQuery, nil)
	if err != nil {
		t.Fatal(err)
	}
	dependentCommaExplainSummary, err := dependentCommaExplain.Consume()
	if err != nil {
		t.Fatal(err)
	}
	dependentCommaPlan := dependentCommaExplainSummary.Plan()
	if !boltPlanContainsOperator(dependentCommaPlan, "Optional") || boltCountPlanOperators(dependentCommaPlan, "Expand(All)") != 2 {
		t.Fatalf("Bolt EXPLAIN omitted dependent optional expansions: %#v", dependentCommaPlan)
	}
	dependentComma, err := session.Run(`PROFILE `+dependentCommaQuery, nil)
	if err != nil {
		t.Fatal(err)
	}
	dependentCommaRows, err := dependentComma.Collect()
	if err != nil || len(dependentCommaRows) != 1 || !reflect.DeepEqual(dependentCommaRows[0].Values, []any{"Ada", nil, nil}) {
		t.Fatalf("Bolt dependent-pattern OPTIONAL MATCH rows = %#v, err=%v", dependentCommaRows, err)
	}
	dependentCommaSummary, err := dependentComma.Consume()
	if err != nil {
		t.Fatal(err)
	}
	dependentCommaOptionalProfile := boltFindProfileOperator(dependentCommaSummary.Profile(), "Optional")
	if dependentCommaOptionalProfile == nil || dependentCommaOptionalProfile.Records() != 1 {
		t.Fatalf("Bolt PROFILE omitted dependent-pattern Optional row: %#v", dependentCommaSummary.Profile())
	}
	if _, err := session.Run(`CREATE (:OptionalJoinAnchor {name: "populated"}), (:OptionalJoinAnchor {name: "empty"})`, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := session.Run(`UNWIND range(1, 12) AS i MATCH (anchor:OptionalJoinAnchor {name: "populated"}) CREATE (:OptionalJoinBroad)-[:LINK]->(anchor)`, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := session.Run(`MATCH (anchor:OptionalJoinAnchor {name: "populated"}) CREATE (:OptionalJoinRare)-[:ROUTE]->(anchor)`, nil); err != nil {
		t.Fatal(err)
	}
	selectiveOptionalQuery := `MATCH (anchor:OptionalJoinAnchor) OPTIONAL MATCH (broad:OptionalJoinBroad)-[:LINK]->(anchor), (rare:OptionalJoinRare)-[:ROUTE]->(anchor) RETURN anchor.name, broad IS NULL, rare IS NULL ORDER BY anchor.name`
	selectiveOptionalExplain, err := session.Run(`EXPLAIN `+selectiveOptionalQuery, nil)
	if err != nil {
		t.Fatal(err)
	}
	selectiveOptionalExplainSummary, err := selectiveOptionalExplain.Consume()
	if err != nil {
		t.Fatal(err)
	}
	if !boltPlanContainsOperator(selectiveOptionalExplainSummary.Plan(), "Optional") || boltCountPlanOperators(selectiveOptionalExplainSummary.Plan(), "Expand(All)") != 2 {
		t.Fatalf("Bolt EXPLAIN lost optional shared-endpoint expansion: %#v", selectiveOptionalExplainSummary.Plan())
	}
	selectiveOptional, err := session.Run(`PROFILE `+selectiveOptionalQuery, nil)
	if err != nil {
		t.Fatal(err)
	}
	selectiveOptionalRows, err := selectiveOptional.Collect()
	if err != nil || len(selectiveOptionalRows) != 13 {
		t.Fatalf("Bolt selective OPTIONAL MATCH returned %d rows, want 13: %#v err=%v", len(selectiveOptionalRows), selectiveOptionalRows, err)
	}
	if !reflect.DeepEqual(selectiveOptionalRows[0].Values, []any{"empty", true, true}) {
		t.Fatalf("Bolt OPTIONAL MATCH did not null-extend its unbound anchor: %#v", selectiveOptionalRows[0].Values)
	}
	for index, row := range selectiveOptionalRows[1:] {
		if !reflect.DeepEqual(row.Values, []any{"populated", false, false}) {
			t.Fatalf("Bolt optional join row %d lost a branch binding: %#v", index, row.Values)
		}
	}
	selectiveOptionalSummary, err := selectiveOptional.Consume()
	if err != nil {
		t.Fatal(err)
	}
	if optional := boltFindProfileOperator(selectiveOptionalSummary.Profile(), "Optional"); optional == nil || optional.Records() != 13 {
		t.Fatalf("Bolt PROFILE omitted selective OPTIONAL null-extension cardinality: %#v", selectiveOptionalSummary.Profile())
	}
	boundQuantifiedQuery := `MATCH (a:Person {name: "Ada"}) OPTIONAL MATCH ((a)-[:KNOWS]->(b:Person)){2} RETURN a.name, b`
	boundQuantifiedExplain, err := session.Run(`EXPLAIN `+boundQuantifiedQuery, nil)
	if err != nil {
		t.Fatal(err)
	}
	boundQuantifiedExplainSummary, err := boundQuantifiedExplain.Consume()
	if err != nil {
		t.Fatal(err)
	}
	boundQuantifiedPlan := boundQuantifiedExplainSummary.Plan()
	if !boltPlanContainsOperator(boundQuantifiedPlan, "Optional") || !boltPlanContainsOperator(boundQuantifiedPlan, "Repeat(Trail)") || boltCountPlanOperators(boundQuantifiedPlan, "NodeByLabelScan") != 1 {
		t.Fatalf("Bolt EXPLAIN replanned the bound quantified path as an independent scan: %#v", boundQuantifiedPlan)
	}
	boundQuantified, err := session.Run(`PROFILE `+boundQuantifiedQuery, nil)
	if err != nil {
		t.Fatal(err)
	}
	boundQuantifiedRows, err := boundQuantified.Collect()
	if err != nil || len(boundQuantifiedRows) != 1 || !reflect.DeepEqual(boundQuantifiedRows[0].Values, []any{"Ada", nil}) {
		t.Fatalf("Bolt bound quantified OPTIONAL MATCH rows = %#v, err=%v", boundQuantifiedRows, err)
	}
	boundQuantifiedSummary, err := boundQuantified.Consume()
	if err != nil {
		t.Fatal(err)
	}
	boundQuantifiedOptionalProfile := boltFindProfileOperator(boundQuantifiedSummary.Profile(), "Optional")
	if boundQuantifiedOptionalProfile == nil || boundQuantifiedOptionalProfile.Records() != 1 {
		t.Fatalf("Bolt PROFILE omitted bound quantified Optional row: %#v", boundQuantifiedSummary.Profile())
	}
	boundPrefixQuantifiedQuery := `MATCH (a:Person {name: "Ada"}) OPTIONAL MATCH (a)-[:KNOWS]->(b:Person) ((b)-[:WORKS_WITH]->(c:Person)){1} RETURN a.name, b, c`
	boundPrefixQuantified, err := session.Run(`PROFILE `+boundPrefixQuantifiedQuery, nil)
	if err != nil {
		t.Fatal(err)
	}
	boundPrefixQuantifiedRows, err := boundPrefixQuantified.Collect()
	if err != nil || len(boundPrefixQuantifiedRows) != 1 || !reflect.DeepEqual(boundPrefixQuantifiedRows[0].Values, []any{"Ada", nil, nil}) {
		t.Fatalf("Bolt bound prefix/quantified OPTIONAL MATCH rows = %#v, err=%v", boundPrefixQuantifiedRows, err)
	}
	boundPrefixQuantifiedSummary, err := boundPrefixQuantified.Consume()
	if err != nil {
		t.Fatal(err)
	}
	boundPrefixQuantifiedOptionalProfile := boltFindProfileOperator(boundPrefixQuantifiedSummary.Profile(), "Optional")
	if boundPrefixQuantifiedOptionalProfile == nil || boundPrefixQuantifiedOptionalProfile.Records() != 1 || !boltProfileContainsOperator(boundPrefixQuantifiedSummary.Profile(), "Repeat(Trail)") {
		t.Fatalf("Bolt PROFILE omitted bound prefix/quantified Optional plan: %#v", boundPrefixQuantifiedSummary.Profile())
	}
	boundVariableRelationshipQuery := `MATCH (a:Person {name: "Ada"}) OPTIONAL MATCH (a)-[r:KNOWS WHERE r.since > 9999]->{1,3}(b:Person) RETURN a.name, r, b`
	boundVariableRelationshipExplain, err := session.Run(`EXPLAIN `+boundVariableRelationshipQuery, nil)
	if err != nil {
		t.Fatal(err)
	}
	boundVariableRelationshipExplainSummary, err := boundVariableRelationshipExplain.Consume()
	if err != nil {
		t.Fatal(err)
	}
	boundVariableRelationshipPlan := boundVariableRelationshipExplainSummary.Plan()
	if !boltPlanContainsOperator(boundVariableRelationshipPlan, "Optional") || !boltPlanContainsOperator(boundVariableRelationshipPlan, "VarLengthExpand(All)") || boltCountPlanOperators(boundVariableRelationshipPlan, "NodeByLabelScan") != 1 {
		t.Fatalf("Bolt EXPLAIN replanned a bound quantified relationship as an independent scan (optional=%v expansion=%v scans=%d operators=%v): %#v", boltPlanContainsOperator(boundVariableRelationshipPlan, "Optional"), boltPlanContainsOperator(boundVariableRelationshipPlan, "VarLengthExpand(All)"), boltCountPlanOperators(boundVariableRelationshipPlan, "NodeByLabelScan"), boltPlanOperatorList(boundVariableRelationshipPlan), boundVariableRelationshipPlan)
	}
	boundVariableRelationship, err := session.Run(`PROFILE `+boundVariableRelationshipQuery, nil)
	if err != nil {
		t.Fatal(err)
	}
	boundVariableRelationshipRows, err := boundVariableRelationship.Collect()
	if err != nil || len(boundVariableRelationshipRows) != 1 || !reflect.DeepEqual(boundVariableRelationshipRows[0].Values, []any{"Ada", nil, nil}) {
		t.Fatalf("Bolt bound quantified-relationship OPTIONAL MATCH rows = %#v, err=%v", boundVariableRelationshipRows, err)
	}
	boundVariableRelationshipSummary, err := boundVariableRelationship.Consume()
	if err != nil {
		t.Fatal(err)
	}
	boundVariableRelationshipOptionalProfile := boltFindProfileOperator(boundVariableRelationshipSummary.Profile(), "Optional")
	if boundVariableRelationshipOptionalProfile == nil || boundVariableRelationshipOptionalProfile.Records() != 1 {
		t.Fatalf("Bolt PROFILE omitted bound quantified-relationship Optional row: %#v", boundVariableRelationshipSummary.Profile())
	}
	variableRelationshipChainQuery := `MATCH (a:Person {name: "Ada"}) OPTIONAL MATCH (a)-[:KNOWS]->{1,3}(b:Person), (b)-[:WORKS_WITH]->(c:Person) RETURN a.name, b, c`
	variableRelationshipChainExplain, err := session.Run(`EXPLAIN `+variableRelationshipChainQuery, nil)
	if err != nil {
		t.Fatal(err)
	}
	variableRelationshipChainExplainSummary, err := variableRelationshipChainExplain.Consume()
	if err != nil {
		t.Fatal(err)
	}
	variableRelationshipChainPlan := variableRelationshipChainExplainSummary.Plan()
	if !boltPlanContainsOperator(variableRelationshipChainPlan, "Optional") || !boltPlanContainsOperator(variableRelationshipChainPlan, "VarLengthExpand(All)") || !boltPlanContainsOperator(variableRelationshipChainPlan, "Expand(All)") || boltCountPlanOperators(variableRelationshipChainPlan, "NodeByLabelScan") != 1 {
		t.Fatalf("Bolt EXPLAIN omitted quantified-relationship continuation plan: %#v", variableRelationshipChainPlan)
	}
	variableRelationshipChain, err := session.Run(`PROFILE `+variableRelationshipChainQuery, nil)
	if err != nil {
		t.Fatal(err)
	}
	variableRelationshipChainRows, err := variableRelationshipChain.Collect()
	if err != nil || len(variableRelationshipChainRows) != 1 || !reflect.DeepEqual(variableRelationshipChainRows[0].Values, []any{"Ada", nil, nil}) {
		t.Fatalf("Bolt quantified-relationship chain OPTIONAL MATCH rows = %#v, err=%v", variableRelationshipChainRows, err)
	}
	variableRelationshipChainSummary, err := variableRelationshipChain.Consume()
	if err != nil {
		t.Fatal(err)
	}
	variableRelationshipChainOptionalProfile := boltFindProfileOperator(variableRelationshipChainSummary.Profile(), "Optional")
	if variableRelationshipChainOptionalProfile == nil || variableRelationshipChainOptionalProfile.Records() != 1 {
		t.Fatalf("Bolt PROFILE omitted quantified-relationship chain Optional row: %#v", variableRelationshipChainSummary.Profile())
	}
	reverseVariableRelationshipQuery := `MATCH (b:Person {name: "Max"}) OPTIONAL MATCH (a:Person)-[:KNOWS]->{1,3}(b) RETURN a.name, b.name`
	reverseVariableRelationshipExplain, err := session.Run(`EXPLAIN `+reverseVariableRelationshipQuery, nil)
	if err != nil {
		t.Fatal(err)
	}
	reverseVariableRelationshipExplainSummary, err := reverseVariableRelationshipExplain.Consume()
	if err != nil {
		t.Fatal(err)
	}
	reverseVariableRelationshipPlan := reverseVariableRelationshipExplainSummary.Plan()
	if !boltPlanContainsOperator(reverseVariableRelationshipPlan, "Optional") || !boltPlanContainsOperator(reverseVariableRelationshipPlan, "VarLengthExpand(All)") || boltCountPlanOperators(reverseVariableRelationshipPlan, "NodeByLabelScan") != 1 {
		t.Fatalf("Bolt EXPLAIN failed to reverse-expand a quantified relationship from its bound end: %#v", reverseVariableRelationshipPlan)
	}
	reverseVariableRelationship, err := session.Run(`PROFILE `+reverseVariableRelationshipQuery, nil)
	if err != nil {
		t.Fatal(err)
	}
	reverseVariableRelationshipRows, err := reverseVariableRelationship.Collect()
	if err != nil || len(reverseVariableRelationshipRows) != 1 || !reflect.DeepEqual(reverseVariableRelationshipRows[0].Values, []any{"Ada", "Max"}) {
		t.Fatalf("Bolt reverse quantified-relationship OPTIONAL MATCH rows = %#v, err=%v", reverseVariableRelationshipRows, err)
	}
}

func TestBoltSingleFileDisconnectedOptionalQuantifiedPlanComposition(t *testing.T) {
	path := filepath.Join(t.TempDir(), "disconnected-optional-quantified-plan.gqlite")
	database, err := db.OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close() //nolint:errcheck
	if _, err := database.Query(`CREATE
		(:BoltPlanPerson {age: 30}), (:BoltPlanPerson {age: 10}),
		(:BoltPlanPerson {age: 40}), (:BoltPlanPerson {age: 20}),
		(:BoltPlanOther {id: 1})-[:BOLT_PLAN_HOP]->(:BoltPlanOther {id: 2})-[:BOLT_PLAN_HOP]->(:BoltPlanOther {id: 3})`); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Query(`CREATE RANGE INDEX bolt_plan_person_age FOR (n:BoltPlanPerson) ON (n.age)`); err != nil {
		t.Fatal(err)
	}
	server := NewServer(database, "graphdb 1.0")
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go server.Serve(listener)
	defer listener.Close()
	address := listener.Addr().String()
	driver := newDriver(t, fmt.Sprintf("bolt://%s", address))
	defer driver.Close()
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer session.Close()

	for _, test := range []struct {
		name, query string
		wantRows    [][]any
		profileRows map[string]int64
		profileHits map[string]int64
	}{
		{
			name:        "matching expansion",
			query:       `MATCH (n:BoltPlanPerson) WHERE n.age >= 0 OPTIONAL MATCH (x:BoltPlanOther)-[:BOLT_PLAN_HOP]->{1,2}(y) RETURN n.age AS age ORDER BY age`,
			profileRows: map[string]int64{"NodeIndexSeekByRange": 4, "Apply": 12, "Optional": 12, "NodeByLabelScan": 12, "VarLengthExpand(All)": 12},
			profileHits: map[string]int64{"NodeIndexSeekByRange": 5, "Apply": 0, "Optional": 0, "NodeByLabelScan": 16, "VarLengthExpand(All)": 24},
			wantRows: [][]any{
				{int64(10)}, {int64(10)}, {int64(10)},
				{int64(20)}, {int64(20)}, {int64(20)},
				{int64(30)}, {int64(30)}, {int64(30)},
				{int64(40)}, {int64(40)}, {int64(40)},
			},
		},
		{
			name:        "null extension",
			query:       `MATCH (n:BoltPlanPerson) WHERE n.age >= 0 OPTIONAL MATCH (x:BoltPlanMissing)-[:BOLT_PLAN_HOP]->{1,2}(y) RETURN n.age AS age ORDER BY age`,
			profileRows: map[string]int64{"NodeIndexSeekByRange": 4, "Apply": 4, "Optional": 4, "NodeByLabelScan": 0, "VarLengthExpand(All)": 0},
			profileHits: map[string]int64{"NodeIndexSeekByRange": 5, "Apply": 0, "Optional": 0, "VarLengthExpand(All)": 0},
			wantRows:    [][]any{{int64(10)}, {int64(20)}, {int64(30)}, {int64(40)}},
		},
		{
			name:  "decorated endpoints",
			query: `MATCH (n:BoltPlanPerson) WHERE n.age >= 0 OPTIONAL MATCH (x:BoltPlanOther)-[:BOLT_PLAN_HOP]->{1,2}(y:BoltPlanOther) RETURN n.age AS age ORDER BY age`,
			wantRows: [][]any{
				{int64(10)}, {int64(10)}, {int64(10)},
				{int64(20)}, {int64(20)}, {int64(20)},
				{int64(30)}, {int64(30)}, {int64(30)},
				{int64(40)}, {int64(40)}, {int64(40)},
			},
			profileRows: map[string]int64{"NodeIndexSeekByRange": 4, "Apply": 12, "Optional": 12, "NodeByLabelScan": 12, "VarLengthExpand(All)": 12},
			profileHits: map[string]int64{"NodeIndexSeekByRange": 5, "Apply": 0, "Optional": 0, "NodeByLabelScan": 16, "VarLengthExpand(All)": 24},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			explainSummary := rawBoltSummary(t, address, "EXPLAIN", test.query)
			plan, _ := explainSummary["plan"].(map[string]any)
			var apply map[string]any
			var findApply func(map[string]any)
			findApply = func(operator map[string]any) {
				if operator == nil || apply != nil {
					return
				}
				if operator["operatorType"] == "Apply" {
					apply = operator
					return
				}
				children, _ := operator["children"].([]any)
				for _, child := range children {
					if nested, ok := child.(map[string]any); ok {
						findApply(nested)
					}
				}
			}
			findApply(plan)
			var children []any
			if apply != nil {
				children, _ = apply["children"].([]any)
			}
			if plan == nil || apply == nil || len(children) != 2 ||
				!containsRawPlanOperator(asPlanMap(children[0]), "NodeIndexSeekByRange") ||
				!containsRawPlanOperator(asPlanMap(children[1]), "Optional") ||
				countRawPlanOperator(plan, "Optional") != 1 ||
				containsRawPlanOperator(plan, "Sort") || containsRawPlanOperator(plan, "OptionalExpand(All)") {
				t.Fatalf("Bolt EXPLAIN did not preserve Apply(ordered seek, Optional) without Sort: %#v", explainSummary)
			}

			profiled, err := session.Run("PROFILE "+test.query, nil)
			if err != nil {
				t.Fatalf("Bolt PROFILE: %v", err)
			}
			records, err := profiled.Collect()
			if err != nil {
				t.Fatalf("collect Bolt PROFILE results: %v", err)
			}
			rows := make([][]any, len(records))
			for index, record := range records {
				rows[index] = record.Values
			}
			if !reflect.DeepEqual(rows, test.wantRows) {
				t.Fatalf("Bolt PROFILE rows = %#v, want %#v", rows, test.wantRows)
			}
			if _, err := profiled.Consume(); err != nil {
				t.Fatalf("consume Bolt PROFILE: %v", err)
			}
			profileSummary := rawBoltSummary(t, address, "PROFILE", test.query)
			profile, _ := profileSummary["profile"].(map[string]any)
			if profile == nil || !containsRawPlanOperator(profile, "Apply") ||
				!containsRawPlanOperator(profile, "NodeIndexSeekByRange") ||
				countRawPlanOperator(profile, "Optional") != 1 || containsRawPlanOperator(profile, "Sort") {
				t.Fatalf("Bolt PROFILE did not preserve Apply/seek/Optional tree without Sort: %#v", profileSummary)
			}
			for operator, want := range test.profileRows {
				if got, ok := rawProfileOperatorRows(profile, operator); !ok || got != want {
					t.Errorf("Bolt PROFILE %s rows = %d (present=%v), want %d; profile=%#v", operator, got, ok, want, profile)
				}
			}
			for operator, want := range test.profileHits {
				if got, ok := rawProfileOperatorDBHits(profile, operator); !ok || got != want {
					t.Errorf("Bolt PROFILE %s dbHits = %d (present=%v), want %d; profile=%#v", operator, got, ok, want, profile)
				}
			}
		})
	}
}

func asPlanMap(value any) map[string]any {
	plan, _ := value.(map[string]any)
	return plan
}

func boltPlanContainsOperator(plan interface {
	Operator() string
	Children() []neo4j.Plan
}, operator string) bool {
	if plan == nil {
		return false
	}
	if boltPlanOperatorMatchesExpected(plan.Operator(), operator) {
		return true
	}
	for _, child := range plan.Children() {
		if boltPlanContainsOperator(child, operator) {
			return true
		}
	}
	return false
}

func boltPlanOperatorList(plan interface {
	Operator() string
	Children() []neo4j.Plan
}) []string {
	if plan == nil {
		return nil
	}
	operators := []string{plan.Operator()}
	for _, child := range plan.Children() {
		operators = append(operators, boltPlanOperatorList(child)...)
	}
	return operators
}

func boltCountPlanOperators(plan interface {
	Operator() string
	Children() []neo4j.Plan
}, operator string) int {
	if plan == nil {
		return 0
	}
	count := 0
	if boltPlanOperatorMatchesExpected(plan.Operator(), operator) {
		count++
	}
	for _, child := range plan.Children() {
		count += boltCountPlanOperators(child, operator)
	}
	return count
}

func boltCountProfileOperators(plan neo4j.ProfiledPlan, operator string) int {
	count := 0
	if plan == nil {
		return count
	}
	if boltPlanOperatorMatchesExpected(plan.Operator(), operator) {
		count++
	}
	for _, child := range plan.Children() {
		count += boltCountProfileOperators(child, operator)
	}
	return count
}

func boltFindPlanOperator(plan neo4j.Plan, operator string) neo4j.Plan {
	if plan == nil {
		return nil
	}
	if boltPlanOperatorMatchesExpected(plan.Operator(), operator) {
		return plan
	}
	for _, child := range plan.Children() {
		if found := boltFindPlanOperator(child, operator); found != nil {
			return found
		}
	}
	return nil
}

func boltProfileContainsOperator(plan neo4j.ProfiledPlan, operator string) bool {
	if plan == nil {
		return false
	}
	if boltPlanOperatorMatchesExpected(plan.Operator(), operator) {
		return true
	}
	for _, child := range plan.Children() {
		if boltProfileContainsOperator(child, operator) {
			return true
		}
	}
	return false
}

func boltPlanOperatorMatchesExpected(actual, expected string) bool {
	if actual == expected {
		return true
	}
	switch expected {
	case "NodeIndexSeek":
		return actual == "NodeIndexSeekByRange"
	case "RelationshipIndexSeek":
		return actual == "RelationshipIndexSeekByRange" || actual == "DirectedRelationshipIndexSeekByRange" || actual == "UndirectedRelationshipIndexSeekByRange"
	case "RelationshipIndexSeekByRange":
		return actual == "DirectedRelationshipIndexSeekByRange" || actual == "UndirectedRelationshipIndexSeekByRange"
	}
	return expected == "Repeat(Trail)" && actual == "Repeat(All, Trail)"
}

func boltIsRepeatTrailOperator(operator string) bool {
	return boltPlanOperatorMatchesExpected(operator, "Repeat(Trail)")
}

func boltProfilePageCacheMetricsAreZero(plan neo4j.ProfiledPlan) bool {
	if plan == nil || plan.PageCacheHits() != 0 || plan.PageCacheMisses() != 0 || plan.PageCacheHitRatio() != 0 {
		return plan == nil
	}
	for _, child := range plan.Children() {
		if !boltProfilePageCacheMetricsAreZero(child) {
			return false
		}
	}
	return true
}

func boltProfileTotalDbHits(plan neo4j.ProfiledPlan) int64 {
	if plan == nil {
		return 0
	}
	total := plan.DbHits()
	for _, child := range plan.Children() {
		total += boltProfileTotalDbHits(child)
	}
	return total
}

func boltFindProfileOperator(plan neo4j.ProfiledPlan, operator string) neo4j.ProfiledPlan {
	if plan == nil {
		return nil
	}
	if plan.Operator() == operator {
		return plan
	}
	for _, child := range plan.Children() {
		if found := boltFindProfileOperator(child, operator); found != nil {
			return found
		}
	}
	return nil
}

func boltProfileOperatorTime(plan neo4j.ProfiledPlan, operator string) (int64, bool) {
	if plan == nil {
		return 0, false
	}
	if plan.Operator() == operator {
		return plan.Time(), true
	}
	for _, child := range plan.Children() {
		if elapsed, ok := boltProfileOperatorTime(child, operator); ok {
			return elapsed, true
		}
	}
	return 0, false
}

func TestBoltPropertyTypeConstraintsEnforceAndShowNormalizedTypes(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()
	driver := newDriver(t, uri)
	defer driver.Close()
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer session.Close()

	for _, query := range []string{
		`CREATE CONSTRAINT bolt_alias_union FOR (n:BoltAliasUnion) REQUIRE n.value IS :: ANY<INTEGER | STRING>`,
		`CREATE CONSTRAINT bolt_property_value FOR (n:BoltPropertyValue) REQUIRE n.value IS :: ANY PROPERTY VALUE`,
	} {
		result, err := session.Run(query, nil)
		if err != nil {
			t.Fatalf("create property-type constraint over Bolt (%s): %v", query, err)
		}
		if _, err := result.Consume(); err != nil {
			t.Fatalf("consume property-type constraint DDL over Bolt (%s): %v", query, err)
		}
	}

	shown, err := session.Run(`SHOW CONSTRAINTS YIELD name, propertyType WHERE name STARTS WITH 'bolt_' RETURN name, propertyType ORDER BY name`, nil)
	if err != nil {
		t.Fatalf("SHOW property-type constraints over Bolt: %v", err)
	}
	constraints, err := shown.Collect()
	if err != nil || len(constraints) != 2 || constraints[0].Values[0] != "bolt_alias_union" || constraints[0].Values[1] != "STRING | INTEGER" || constraints[1].Values[0] != "bolt_property_value" || constraints[1].Values[1] != "ANY" {
		t.Fatalf("SHOW property-type constraints over Bolt = %#v, err=%v", constraints, err)
	}
	filtered, err := session.Run(`SHOW NODE PROPERTY TYPE CONSTRAINTS YIELD name RETURN name ORDER BY name`, nil)
	if err != nil {
		t.Fatalf("SHOW NODE PROPERTY TYPE constraints over Bolt: %v", err)
	}
	filteredConstraints, err := filtered.Collect()
	if err != nil || len(filteredConstraints) != 2 || filteredConstraints[0].Values[0] != "bolt_alias_union" || filteredConstraints[1].Values[0] != "bolt_property_value" {
		t.Fatalf("filtered SHOW property-type constraints over Bolt = %#v, err=%v", filteredConstraints, err)
	}

	for _, query := range []string{
		`CREATE (:BoltAliasUnion {value: 42})`,
		`CREATE (:BoltAliasUnion {value: 'forty-two'})`,
		`CREATE (:BoltPropertyValue {value: true})`,
	} {
		result, err := session.Run(query, nil)
		if err != nil {
			t.Fatalf("valid property-type write rejected over Bolt (%s): %v", query, err)
		}
		if _, err := result.Consume(); err != nil {
			t.Fatalf("consume valid property-type write over Bolt (%s): %v", query, err)
		}
	}
	invalidWrite, err := session.Run(`CREATE (:BoltAliasUnion {value: true})`, nil)
	if err == nil {
		_, err = invalidWrite.Consume()
	}
	if err == nil {
		t.Fatal("property-type constraint accepted BOOLEAN outside INTEGER | STRING over Bolt")
	}
}

func TestBoltGraphTypeDDLShowAndEnforcement(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()
	driver := newDriver(t, uri)
	defer driver.Close()
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer session.Close()
	seedConstraint, err := session.Run(`CREATE CONSTRAINT bolt_old_name FOR (n:BoltOld) REQUIRE n.name IS UNIQUE`, nil)
	if err != nil {
		t.Fatalf("create pre-existing constraint over Bolt: %v", err)
	}
	if _, err := seedConstraint.Consume(); err != nil {
		t.Fatalf("consume pre-existing constraint DDL over Bolt: %v", err)
	}
	baseline, err := session.Run(`SHOW CURRENT GRAPH TYPE YIELD specification RETURN specification`, nil)
	if err != nil {
		t.Fatalf("read graph type before malformed DDL over Bolt: %v", err)
	}
	baselineRecord, err := baseline.Single()
	if err != nil {
		t.Fatalf("consume graph type before malformed DDL over Bolt: %v", err)
	}
	malformed, err := session.Run(`CYPHER 25 ALTER CURRENT GRAPH TYPE SET { (:BoltPerson => :BoltEntity&&:Other {name :: STRING}) }`, nil)
	if err == nil {
		_, err = malformed.Consume()
	}
	if !hasNeo4jCode(err, "Neo.ClientError.Statement.SyntaxError") {
		t.Fatalf("graph type DDL with an empty implied-label member error = %v; want syntax error", err)
	}
	unchanged, err := session.Run(`SHOW CURRENT GRAPH TYPE YIELD specification RETURN specification`, nil)
	if err != nil {
		t.Fatalf("show graph type after malformed DDL over Bolt: %v", err)
	}
	unchangedRecord, err := unchanged.Single()
	if err != nil || unchangedRecord.Values[0] != baselineRecord.Values[0] {
		t.Fatalf("malformed graph type DDL changed catalog over Bolt: %#v, err=%v", unchangedRecord, err)
	}
	for _, query := range []string{
		`CYPHER 25 ALTER CURRENT GRAPH TYPE SET {, (:BoltOther)}`,
		`CYPHER 25 ALTER CURRENT GRAPH TYPE SET { (:BoltOther),, (:BoltAnother) }`,
		`CYPHER 25 ALTER CURRENT GRAPH TYPE SET { (:BoltOther), }`,
	} {
		malformed, err := session.Run(query, nil)
		if err == nil {
			_, err = malformed.Consume()
		}
		if !hasNeo4jCode(err, "Neo.ClientError.Statement.SyntaxError") {
			t.Errorf("graph type DDL with an empty element item %q error = %v; want syntax error", query, err)
		}
		unchanged, err := session.Run(`SHOW CURRENT GRAPH TYPE YIELD specification RETURN specification`, nil)
		if err != nil {
			t.Fatalf("show graph type after rejected empty item over Bolt: %v", err)
		}
		unchangedRecord, err := unchanged.Single()
		if err != nil || unchangedRecord.Values[0] != baselineRecord.Values[0] {
			t.Fatalf("empty-item graph type DDL %q changed catalog over Bolt: %#v, err=%v", query, unchangedRecord, err)
		}
	}

	ddl := `ALTER CURRENT GRAPH TYPE SET {
		(:BoltPerson => :BoltEntity {name :: STRING NOT NULL, employeeId :: INTEGER IS KEY}),
		(:BoltPerson)-[:BOLT_KNOWS => {since :: INTEGER NOT NULL}]->(:BoltPerson)
	}`
	result, err := session.Run(ddl, nil)
	if err != nil {
		t.Fatalf("set graph type over Bolt: %v", err)
	}
	if _, err := result.Consume(); err != nil {
		t.Fatalf("consume graph type DDL over Bolt: %v", err)
	}
	replacedConstraint, err := session.Run(`CREATE (:BoltOld {name: "duplicate"}), (:BoltOld {name: "duplicate"})`, nil)
	if err != nil {
		t.Fatalf("graph type SET retained standalone constraint over Bolt: %v", err)
	}
	if _, err := replacedConstraint.Consume(); err != nil {
		t.Fatalf("consume writes after standalone constraint replacement over Bolt: %v", err)
	}
	for _, query := range []string{
		`CREATE (:BoltPerson:BoltEntity {name: "Ada", employeeId: 7}), (:BoltPerson:BoltEntity {name: "Grace", employeeId: 8})`,
		`MATCH (a:BoltPerson {employeeId: 7}), (b:BoltPerson {employeeId: 8}) CREATE (a)-[:BOLT_KNOWS {since: 2020}]->(b)`,
	} {
		result, err := session.Run(query, nil)
		if err != nil {
			t.Fatalf("valid graph type write over Bolt (%s): %v", query, err)
		}
		if _, err := result.Consume(); err != nil {
			t.Fatalf("consume valid graph type write over Bolt (%s): %v", query, err)
		}
	}
	for _, query := range []string{
		`CREATE (:BoltPerson:BoltEntity {employeeId: 9})`,
		`CREATE (:BoltPerson:BoltEntity {name: "Duplicate", employeeId: 7})`,
		`CREATE (:BoltPerson:BoltEntity {name: 10, employeeId: 10})`,
	} {
		result, err := session.Run(query, nil)
		if err == nil {
			_, err = result.Consume()
		}
		if err == nil {
			t.Errorf("invalid graph type write succeeded over Bolt: %s", query)
		}
	}
	shown, err := session.Run(`SHOW CURRENT GRAPH TYPE YIELD specification RETURN specification`, nil)
	if err != nil {
		t.Fatalf("show graph type over Bolt: %v", err)
	}
	record, err := shown.Single()
	if err != nil || !strings.Contains(record.Values[0].(string), "BoltPerson") || !strings.Contains(record.Values[0].(string), "BOLT_KNOWS") {
		t.Fatalf("shown graph type over Bolt = %#v, err=%v", record, err)
	}
	pipeline, err := session.Run(`CYPHER 25 SHOW CURRENT GRAPH TYPE YIELD specification LET present = size(specification) > 0 FOR value IN [present, false, true] FILTER value RETURN value ORDER BY value`, nil)
	if err != nil {
		t.Fatalf("continue graph type YIELD through Cypher 25 clauses over Bolt: %v", err)
	}
	pipelineRows, err := pipeline.Collect()
	if err != nil || len(pipelineRows) != 2 || pipelineRows[0].Values[0] != true || pipelineRows[1].Values[0] != true {
		t.Fatalf("graph type YIELD Cypher 25 pipeline rows = %#v, err=%v", pipelineRows, err)
	}
	matched, err := session.Run(`CYPHER 25 SHOW CURRENT GRAPH TYPE YIELD specification MATCH (n:BoltPerson) RETURN n.name AS name, specification IS NOT NULL AS hasSpecification ORDER BY name`, nil)
	if err != nil {
		t.Fatalf("MATCH continuation after graph type SHOW over Bolt: %v", err)
	}
	matchedRows, err := matched.Collect()
	if err != nil || len(matchedRows) != 2 || matchedRows[0].Values[0] != "Ada" || matchedRows[1].Values[0] != "Grace" || matchedRows[0].Values[1] != true {
		t.Fatalf("graph type SHOW MATCH continuation rows = %#v, err=%v", matchedRows, err)
	}
	created, err := session.Run(`CYPHER 25 SHOW CURRENT GRAPH TYPE YIELD specification CREATE (n:BoltAfterShow) SET n.specification = specification RETURN labels(n) AS labels, n.specification IS NOT NULL AS saved`, nil)
	if err != nil {
		t.Fatalf("write continuation after graph type SHOW over Bolt: %v", err)
	}
	createdRows, err := created.Collect()
	if err != nil || len(createdRows) != 1 || !reflect.DeepEqual(createdRows[0].Values[0], []any{"BoltAfterShow"}) || createdRows[0].Values[1] != true {
		t.Fatalf("graph type SHOW write continuation rows = %#v, err=%v", createdRows, err)
	}
	for _, test := range []struct {
		query  string
		column string
	}{
		{`CYPHER 25 SHOW CURRENT GRAPH TYPE YIELD specification WITH specification RETURN specification`, "specification"},
		{`CYPHER 25 SHOW CURRENT GRAPH TYPE AS GRAPH YIELD nodes WITH nodes RETURN nodes`, "nodes"},
	} {
		continued, err := session.Run(test.query, nil)
		if err != nil {
			t.Fatalf("continue graph-type SHOW explicit projection over Bolt: %v", err)
		}
		rows, err := continued.Collect()
		if err != nil || len(rows) != 1 || rows[0].Keys[0] != test.column {
			t.Errorf("graph-type SHOW explicit projection rows = %#v, err=%v; want one %s row", rows, err, test.column)
		}
	}
	for _, test := range []struct {
		query  string
		column string
	}{
		{"CYPHER 25 SHOW CURRENT GRAPH TYPE YIELD * WITH specification RETURN specification", "specification"},
		{"CYPHER 25 SHOW CURRENT GRAPH TYPE YIELD * WHERE specification <> '' RETURN specification", "specification"},
		{"CYPHER 25 SHOW CURRENT GRAPH TYPE AS GRAPH YIELD * WITH nodes RETURN nodes", "nodes"},
	} {
		continued, err := session.Run(test.query, nil)
		if err != nil {
			t.Fatalf("graph-type wildcard continuation over Bolt %q: %v", test.query, err)
		}
		rows, err := continued.Collect()
		if err != nil || len(rows) != 1 || rows[0].Keys[0] != test.column {
			t.Fatalf("graph-type wildcard continuation rows = %#v, err=%v; want one %s row", rows, err, test.column)
		}
		explained, err := session.Run("EXPLAIN "+test.query, nil)
		if err != nil {
			t.Fatalf("EXPLAIN graph-type wildcard continuation: %v", err)
		}
		explainedSummary, err := explained.Consume()
		if err != nil || boltFindPlanOperator(explainedSummary.Plan(), "ShowCurrentGraphType") == nil {
			t.Fatalf("EXPLAIN graph-type wildcard continuation plan = %#v, err=%v", explainedSummary.Plan(), err)
		}
		profiled, err := session.Run("PROFILE "+test.query, nil)
		if err != nil {
			t.Fatalf("PROFILE graph-type wildcard continuation: %v", err)
		}
		profileSummary, err := profiled.Consume()
		if err != nil || boltFindProfileOperator(profileSummary.Profile(), "ShowCurrentGraphType") == nil {
			t.Fatalf("PROFILE graph-type wildcard continuation plan = %#v, err=%v", profileSummary.Profile(), err)
		}
	}
	virtual, err := session.Run(`SHOW CURRENT GRAPH TYPE AS GRAPH`, nil)
	if err != nil {
		t.Fatalf("show graph type as virtual graph over Bolt: %v", err)
	}
	virtualRecord, err := virtual.Single()
	if err != nil {
		t.Fatalf("read graph type virtual graph over Bolt: %v", err)
	}
	virtualNodes, ok := virtualRecord.Values[0].([]any)
	if !ok || len(virtualNodes) == 0 {
		t.Fatalf("graph type virtual nodes over Bolt = %#v (%T)", virtualRecord.Values[0], virtualRecord.Values[0])
	}
	virtualRelationships, ok := virtualRecord.Values[1].([]any)
	if !ok || len(virtualRelationships) == 0 {
		t.Fatalf("graph type virtual relationships over Bolt = %#v (%T)", virtualRecord.Values[1], virtualRecord.Values[1])
	}
	var nodeElementType, relationshipElementType, virtualKeyProperty bool
	for _, value := range virtualNodes {
		node, ok := value.(neo4j.Node)
		if !ok {
			t.Fatalf("virtual node decoded over Bolt as %T, want neo4j.Node", value)
		}
		if node.Props["label"] == "BoltPerson" {
			nodeElementType = containsStringExact(node.Labels, "NodeElementType")
			if properties, ok := node.Props["properties"].([]any); ok {
				var employeeID string
				for _, property := range properties {
					if value, ok := property.(string); ok && strings.HasPrefix(value, "employeeId ::") {
						employeeID = value
					}
				}
				virtualKeyProperty = employeeID == "employeeId :: INTEGER"
			}
		}
	}
	for _, value := range virtualRelationships {
		relationship, ok := value.(neo4j.Relationship)
		if !ok {
			t.Fatalf("virtual relationship decoded over Bolt as %T, want neo4j.Relationship", value)
		}
		if relationship.Props["relationshipType"] == "BOLT_KNOWS" {
			relationshipElementType = relationship.Type == "RELATIONSHIP_ELEMENT_TYPE" && relationship.StartElementId != "" && relationship.EndElementId != ""
		}
	}
	if !nodeElementType || !relationshipElementType || !virtualKeyProperty {
		t.Fatalf("graph type virtual entities lost their type metadata over Bolt: nodes=%#v relationships=%#v", virtualNodes, virtualRelationships)
	}
	continued, err := session.Run(`CYPHER 25 SHOW CURRENT GRAPH TYPE AS GRAPH YIELD nodes
		UNWIND nodes AS n
		RETURN n.label AS label, labels(n)[0] AS kind
		ORDER BY label`, nil)
	if err != nil {
		t.Fatalf("continue graph type virtual graph through UNWIND over Bolt: %v", err)
	}
	continuedRows, err := continued.Collect()
	if err != nil || len(continuedRows) == 0 {
		t.Fatalf("graph type virtual graph Bolt continuation rows = %#v, err=%v", continuedRows, err)
	}
	for _, row := range continuedRows {
		if len(row.Values) != 2 || row.Values[1] == nil {
			t.Fatalf("graph type virtual graph Bolt continuation row = %#v", row.Values)
		}
	}
	continuedRelationships, err := session.Run(`CYPHER 25 SHOW CURRENT GRAPH TYPE AS GRAPH YIELD relationships
		UNWIND relationships AS r
		WITH r WHERE r.relationshipType = 'BOLT_KNOWS'
		RETURN type(r) AS kind, startNode(r).label AS source, endNode(r).label AS target`, nil)
	if err != nil {
		t.Fatalf("continue graph type virtual relationships through Bolt: %v", err)
	}
	relationshipRows, err := continuedRelationships.Collect()
	if err != nil || len(relationshipRows) != 1 || !reflect.DeepEqual(relationshipRows[0].Values, []any{"RELATIONSHIP_ELEMENT_TYPE", "BoltPerson", "BoltPerson"}) {
		t.Fatalf("graph type virtual relationship Bolt continuation rows = %#v, err=%v", relationshipRows, err)
	}
	virtualWrite, err := session.Run(`CYPHER 25 SHOW CURRENT GRAPH TYPE AS GRAPH YIELD nodes
		UNWIND nodes AS virtualNode
		CREATE (:BoltVirtualWriteTarget {source: virtualNode})`, nil)
	if err == nil {
		_, err = virtualWrite.Consume()
	}
	if err == nil {
		t.Fatal("Bolt query persisted a virtual graph-type node as a stored property")
	}
	virtualWriteCount, err := session.Run(`MATCH (n:BoltVirtualWriteTarget) RETURN count(n)`, nil)
	if err != nil {
		t.Fatalf("check graph after rejected virtual write over Bolt: %v", err)
	}
	virtualWriteRows, err := virtualWriteCount.Collect()
	if err != nil || len(virtualWriteRows) != 1 || virtualWriteRows[0].Values[0] != int64(0) {
		t.Fatalf("rejected virtual graph write left persisted nodes over Bolt: %#v, err=%v", virtualWriteRows, err)
	}
}

func TestBoltRelationshipKeyAndPropertyTypeConstraints(t *testing.T) {
	type boltRuntime struct {
		database *db.DB
		listener net.Listener
		driver   neo4j.Driver
		session  neo4j.Session
	}
	databasePath := filepath.Join(t.TempDir(), "relationship-constraints.gqlite")
	start := func() *boltRuntime {
		database, err := db.OpenSingleFile(databasePath)
		if err != nil {
			t.Fatalf("open single-file database: %v", err)
		}
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			_ = database.Close()
			t.Fatalf("listen for Bolt: %v", err)
		}
		go NewServer(database, "graphdb 1.0").Serve(listener)
		uri := fmt.Sprintf("bolt://127.0.0.1:%d", listener.Addr().(*net.TCPAddr).Port)
		driver := newDriver(t, uri)
		return &boltRuntime{
			database: database,
			listener: listener,
			driver:   driver,
			session:  driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"}),
		}
	}
	stop := func(runtime *boltRuntime) {
		if runtime == nil {
			return
		}
		if err := runtime.session.Close(); err != nil {
			t.Errorf("close Bolt session: %v", err)
		}
		if err := runtime.driver.Close(); err != nil {
			t.Errorf("close Bolt driver: %v", err)
		}
		if err := runtime.listener.Close(); err != nil {
			t.Errorf("close Bolt listener: %v", err)
		}
		if err := runtime.database.Close(); err != nil {
			t.Errorf("close single-file database: %v", err)
		}
	}
	runtime := start()
	defer func() { stop(runtime) }()
	run := func(query string) error {
		result, err := runtime.session.Run(query, nil)
		if err == nil {
			_, err = result.Consume()
		}
		return err
	}
	for _, ddl := range []string{
		`CREATE CONSTRAINT bolt_owns_key FOR ()-[r:BOLT_OWNS]-() REQUIRE r.id IS RELATIONSHIP KEY`,
		`CREATE CONSTRAINT bolt_owns_weight_type FOR ()-[r:BOLT_OWNS]-() REQUIRE r.weight IS :: INTEGER`,
		`CREATE CONSTRAINT bolt_access_key FOR ()-[r:BOLT_ACCESS]-() REQUIRE (r.user, r.asset) IS RELATIONSHIP KEY`,
		`CREATE CONSTRAINT bolt_uuid_type FOR (n:BoltUuid) REQUIRE n.value IS :: UUID`,
		`CREATE CONSTRAINT bolt_uuid_list_type FOR (n:BoltUuidList) REQUIRE n.values IS :: LIST<UUID NOT NULL>`,
	} {
		if err := run(ddl); err != nil {
			t.Fatalf("create relationship constraint over Bolt (%s): %v", ddl, err)
		}
	}
	for _, query := range []string{
		`CREATE (:User)-[:BOLT_OWNS {id: 'one', weight: 7}]->(:Asset)`,
		`CREATE (:User)-[:BOLT_ACCESS {user: 'ada', asset: 'one'}]->(:Asset)`,
		`CYPHER 25 CREATE (:BoltUuid {value: uuid('550e8400-e29b-41d4-a716-446655440000')})`,
		`CYPHER 25 CREATE (:BoltUuidList {values: [uuid('550e8400-e29b-41d4-a716-446655440000'), uuid('550e8400-e29b-41d4-a716-446655440001')]})`,
	} {
		if err := run(query); err != nil {
			t.Fatalf("valid relationship constraint write over Bolt (%s): %v", query, err)
		}
	}
	for _, test := range []struct {
		query, code, gqlStatus, descriptionPrefix string
		descriptionParts                          []string
	}{
		{`CREATE (:User)-[:BOLT_OWNS {weight: 8}]->(:Asset)`, "Neo.ClientError.Schema.ConstraintValidationFailed", "22N77", "property presence verification failed.", []string{"RELATIONSHIP (", ") with type 'BOLT_OWNS' must have the following properties: `id`."}},
		{`CREATE (:User)-[:BOLT_OWNS {id: 'two', weight: 'heavy'}]->(:Asset)`, "Neo.ClientError.Schema.ConstraintValidationFailed", "22N78", "property type verification failed.", []string{"RELATIONSHIP (", ") with type 'BOLT_OWNS' must have the property `weight` with value type INTEGER."}},
		{`CREATE (:User)-[:BOLT_OWNS {id: 'one', weight: 9}]->(:Asset)`, "Neo.ClientError.Schema.ConstraintValidationFailed", "22N79", "property uniqueness constraint violated.", []string{"Property uniqueness constraint violated: Relationship(", ") already exists with type `BOLT_OWNS` and property `id` = 'one'."}},
		{`MATCH ()-[r:BOLT_OWNS {id: 'one'}]-() SET r.weight = 'heavy'`, "Neo.ClientError.Schema.ConstraintValidationFailed", "22N78", "property type verification failed.", []string{"RELATIONSHIP (", ") with type 'BOLT_OWNS' must have the property `weight` with value type INTEGER."}},
		{`CREATE (:User)-[:BOLT_ACCESS {user: 'ada'}]->(:Asset)`, "Neo.ClientError.Schema.ConstraintValidationFailed", "22N77", "property presence verification failed.", []string{"RELATIONSHIP (", ") with type 'BOLT_ACCESS' must have the following properties: `user`, `asset`."}},
		{`CREATE (:User)-[:BOLT_ACCESS {user: 'ada', asset: 'one'}]->(:Asset)`, "Neo.ClientError.Schema.ConstraintValidationFailed", "22N79", "property uniqueness constraint violated.", []string{"Property uniqueness constraint violated: Relationship(", ") already exists with type `BOLT_ACCESS` and properties `user` = 'ada', `asset` = 'one'."}},
		{`CYPHER 25 CREATE (:BoltUuidList {values: ['not-a-uuid', 'also-not-a-uuid']})`, "Neo.ClientError.Schema.ConstraintValidationFailed", "22N78", "property type verification failed.", []string{"NODE (", "with label 'BoltUuidList' must have the property `values` with value type LIST<UUID NOT NULL>."}},
	} {
		if err := run(test.query); err == nil {
			t.Errorf("invalid relationship constraint write succeeded over Bolt: %s", test.query)
		} else if !hasNeo4jCode(err, test.code) {
			t.Errorf("invalid relationship constraint write %q returned %v; want %s", test.query, err, test.code)
		} else if neoErr, ok := err.(*neo4j.Neo4jError); !ok || neoErr.GqlStatus != test.gqlStatus || !strings.Contains(neoErr.GqlStatusDescription, test.descriptionPrefix) {
			t.Errorf("invalid relationship constraint write %q GQL status = %#v; want %s with description containing %q", test.query, err, test.gqlStatus, test.descriptionPrefix)
		} else {
			for _, part := range test.descriptionParts {
				if !strings.Contains(neoErr.GqlStatusDescription, part) {
					t.Errorf("invalid relationship constraint write %q GQL description %q does not contain %q", test.query, neoErr.GqlStatusDescription, part)
				}
			}
			wantDiagnostic := map[string]any{
				"_classification": "CLIENT_ERROR",
				"OPERATION":       "",
				"OPERATION_CODE":  "0",
				"CURRENT_SCHEMA":  "/",
			}
			if !reflect.DeepEqual(neoErr.GqlDiagnosticRecord, wantDiagnostic) {
				t.Errorf("invalid relationship constraint write %q diagnostic record = %#v; want %#v", test.query, neoErr.GqlDiagnosticRecord, wantDiagnostic)
			}
		}
	}
	for _, test := range []struct {
		query string
		want  []string
	}{
		{`SHOW RELATIONSHIP KEY CONSTRAINTS YIELD name RETURN name ORDER BY name`, []string{"bolt_access_key", "bolt_owns_key"}},
		{`SHOW RELATIONSHIP PROPERTY TYPE CONSTRAINTS YIELD name RETURN name ORDER BY name`, []string{"bolt_owns_weight_type"}},
	} {
		result, err := runtime.session.Run(test.query, nil)
		if err != nil {
			t.Fatalf("show relationship constraints over Bolt (%s): %v", test.query, err)
		}
		rows, err := result.Collect()
		if err != nil {
			t.Fatalf("collect relationship constraints over Bolt (%s): %v", test.query, err)
		}
		if len(rows) != len(test.want) {
			t.Fatalf("relationship constraint rows for %s = %#v, want names %v", test.query, rows, test.want)
		}
		for index, row := range rows {
			if row.Values[0] != test.want[index] {
				t.Errorf("relationship constraint row %d for %s = %#v, want %q", index, test.query, row.Values, test.want[index])
			}
		}
	}
	stop(runtime)
	runtime = start()
	for _, test := range []struct {
		query string
		want  []string
	}{
		{`SHOW RELATIONSHIP KEY CONSTRAINTS YIELD name RETURN name ORDER BY name`, []string{"bolt_access_key", "bolt_owns_key"}},
		{`SHOW RELATIONSHIP PROPERTY TYPE CONSTRAINTS YIELD name RETURN name ORDER BY name`, []string{"bolt_owns_weight_type"}},
	} {
		result, err := runtime.session.Run(test.query, nil)
		if err != nil {
			t.Fatalf("show persisted relationship constraints over Bolt (%s): %v", test.query, err)
		}
		rows, err := result.Collect()
		if err != nil || len(rows) != len(test.want) {
			t.Fatalf("persisted relationship constraint rows for %s = %#v, err=%v; want %v", test.query, rows, err, test.want)
		}
		for index, row := range rows {
			if row.Values[0] != test.want[index] {
				t.Errorf("persisted relationship constraint row %d for %s = %#v, want %q", index, test.query, row.Values, test.want[index])
			}
		}
	}
	for _, query := range []string{
		`CREATE (:User)-[:BOLT_OWNS {id: 'after-restart', weight: 'heavy'}]->(:Asset)`,
		`CREATE (:User)-[:BOLT_OWNS {id: 'one', weight: 10}]->(:Asset)`,
	} {
		if err := run(query); err == nil {
			t.Errorf("persisted relationship constraint did not reject write over Bolt: %s", query)
		}
	}
	for _, ddl := range []string{
		`DROP CONSTRAINT bolt_owns_weight_type`,
		`DROP CONSTRAINT bolt_owns_key`,
		`DROP CONSTRAINT bolt_access_key`,
	} {
		if err := run(ddl); err != nil {
			t.Fatalf("drop relationship constraint over Bolt (%s): %v", ddl, err)
		}
	}
	for _, query := range []string{
		`CREATE (:User)-[:BOLT_OWNS {id: 'after-drop', weight: 'heavy'}]->(:Asset)`,
		`CREATE (:User)-[:BOLT_ACCESS {user: 'ada'}]->(:Asset)`,
	} {
		if err := run(query); err != nil {
			t.Errorf("write still blocked after dropping relationship constraint over Bolt (%s): %v", query, err)
		}
	}
}

func TestBoltExplainProfileGraphTypeDDLOnSingleFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "graph-type-plan.gqlite")
	database, err := db.OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	server := NewServer(database, "graphdb 1.0")
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		_ = database.Close()
		t.Fatal(err)
	}
	go server.Serve(listener)
	driver := newDriver(t, fmt.Sprintf("bolt://127.0.0.1:%d", listener.Addr().(*net.TCPAddr).Port))
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	t.Cleanup(func() {
		_ = session.Close()
		_ = driver.Close()
		_ = listener.Close()
		_ = database.Close()
	})
	for _, show := range []string{`SHOW CURRENT GRAPH TYPE`, `SHOW CURRENT GRAPH TYPE AS GRAPH`} {
		explained, err := session.Run(`EXPLAIN CYPHER 25 `+show, nil)
		if err != nil {
			t.Fatalf("Bolt EXPLAIN %s: %v", show, err)
		}
		explainedSummary, err := explained.Consume()
		if err != nil || boltFindPlanOperator(explainedSummary.Plan(), "ShowCurrentGraphType") == nil {
			t.Fatalf("Bolt EXPLAIN %s plan = %#v, err=%v", show, explainedSummary.Plan(), err)
		}
		profiled, err := session.Run(`PROFILE CYPHER 25 `+show, nil)
		if err != nil {
			t.Fatalf("Bolt PROFILE %s: %v", show, err)
		}
		profileSummary, err := profiled.Consume()
		if err != nil || boltFindProfileOperator(profileSummary.Profile(), "ShowCurrentGraphType") == nil {
			t.Fatalf("Bolt PROFILE %s plan = %#v, err=%v", show, profileSummary.Profile(), err)
		}
	}
	for _, show := range []string{
		`SHOW CURRENT GRAPH TYPE YIELD specification RETURN specification`,
		`SHOW CURRENT GRAPH TYPE YIELD specification WHERE specification <> '' RETURN specification`,
		`SHOW CURRENT GRAPH TYPE AS GRAPH YIELD nodes UNWIND nodes AS node RETURN node.name`,
	} {
		explained, err := session.Run(`EXPLAIN CYPHER 25 `+show, nil)
		if err != nil {
			t.Fatalf("Bolt EXPLAIN composed %s: %v", show, err)
		}
		explainedSummary, err := explained.Consume()
		if err != nil || boltFindPlanOperator(explainedSummary.Plan(), "ShowCurrentGraphType") == nil {
			t.Fatalf("Bolt EXPLAIN composed %s plan = %#v, err=%v", show, explainedSummary.Plan(), err)
		}
		profiled, err := session.Run(`PROFILE CYPHER 25 `+show, nil)
		if err != nil {
			t.Fatalf("Bolt PROFILE composed %s: %v", show, err)
		}
		profileSummary, err := profiled.Consume()
		if err != nil || boltFindProfileOperator(profileSummary.Profile(), "ShowCurrentGraphType") == nil {
			t.Fatalf("Bolt PROFILE composed %s plan = %#v, err=%v", show, profileSummary.Profile(), err)
		}
	}
	explained, err := session.Run(`EXPLAIN CYPHER 25 ALTER CURRENT GRAPH TYPE SET { (:BoltPlanPerson => {name :: STRING NOT NULL}) }`, nil)
	if err != nil {
		t.Fatal(err)
	}
	explainedSummary, err := explained.Consume()
	if err != nil || boltFindPlanOperator(explainedSummary.Plan(), "AlterCurrentGraphTypeSet") == nil {
		t.Fatalf("Bolt EXPLAIN graph-type plan = %#v, err=%v", explainedSummary.Plan(), err)
	}
	shown, err := session.Run(`SHOW CURRENT GRAPH TYPE`, nil)
	if err != nil {
		t.Fatal(err)
	}
	shownRecord, err := shown.Single()
	if err != nil || shownRecord.Values[0] != "{}" {
		t.Fatalf("Bolt EXPLAIN changed graph type: %#v, err=%v", shownRecord, err)
	}
	profiled, err := session.Run(`PROFILE CYPHER 25 ALTER CURRENT GRAPH TYPE SET { (:BoltPlanPerson => {name :: STRING NOT NULL}) }`, nil)
	if err != nil {
		t.Fatal(err)
	}
	profileSummary, err := profiled.Consume()
	if err != nil || boltFindProfileOperator(profileSummary.Profile(), "AlterCurrentGraphTypeSet") == nil {
		t.Fatalf("Bolt PROFILE graph-type plan = %#v, err=%v", profileSummary.Profile(), err)
	}
	_ = listener.Close()
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	database, err = db.OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	if _, err := database.Query(`CREATE (:BoltPlanPerson)`); err == nil || !strings.Contains(err.Error(), "requires property") {
		t.Fatalf("PROFILE DDL enforcement did not survive standalone-file reopen: %v", err)
	}
}

func TestBoltGraphTypeContinuationEnforcesGraphPrivileges(t *testing.T) {
	database, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	server := NewServerWithUsers(database, "graphdb 1.0", map[string]User{
		"admin":   {Password: "admin-secret", Roles: []string{"admin"}},
		"limited": {Password: "limited-secret", Roles: []string{"graph_type_viewer"}},
	})
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		_ = database.Close()
		t.Fatal(err)
	}
	go server.Serve(listener)
	uri := fmt.Sprintf("bolt://127.0.0.1:%d", listener.Addr().(*net.TCPAddr).Port)
	defer func() {
		_ = listener.Close()
		_ = database.Close()
	}()

	connect := func(username, password string) (neo4j.DriverWithContext, neo4j.SessionWithContext) {
		driver, err := neo4j.NewDriverWithContext(uri, neo4j.BasicAuth(username, password, ""))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = driver.Close(context.Background()) })
		session := driver.NewSession(context.Background(), neo4j.SessionConfig{DatabaseName: "gql"})
		t.Cleanup(func() { _ = session.Close(context.Background()) })
		return driver, session
	}
	_, admin := connect("admin", "admin-secret")
	for _, query := range []string{
		`CREATE ROLE graph_type_viewer`,
		`GRANT SHOW CONSTRAINT ON DATABASE gql TO graph_type_viewer`,
		`DENY CREATE ON GRAPH gql NODES * TO graph_type_viewer`,
		`ALTER CURRENT GRAPH TYPE SET { (:Protected => {name :: STRING}) }`,
		`CREATE (:ProtectedSearch {embedding: [1.0, 0.0]})`,
		`CREATE VECTOR INDEX protected_search FOR (n:ProtectedSearch) ON (n.embedding) OPTIONS {indexConfig: {'vector.dimensions': 2}}`,
	} {
		result, err := admin.Run(context.Background(), query, nil)
		if err != nil {
			t.Fatalf("admin setup query %q: %v", query, err)
		}
		if _, err := result.Consume(context.Background()); err != nil {
			t.Fatalf("consume admin setup query %q: %v", query, err)
		}
	}
	_, limited := connect("limited", "limited-secret")
	read, err := limited.Run(context.Background(), `SHOW CURRENT GRAPH TYPE YIELD specification RETURN specification`, nil)
	if err != nil {
		t.Fatalf("user with SHOW CONSTRAINT could not read graph type: %v", err)
	}
	if _, err := read.Consume(context.Background()); err != nil {
		t.Fatalf("consume graph type read: %v", err)
	}
	graphRead, err := limited.Run(context.Background(), `SHOW CURRENT GRAPH TYPE YIELD specification MATCH (n:Protected) RETURN n`, nil)
	if err == nil {
		_, err = graphRead.Consume(context.Background())
	}
	if err == nil {
		t.Fatal("SHOW CONSTRAINT privilege implicitly authorized a graph read continuation")
	}
	search, err := limited.Run(context.Background(), `CYPHER 25 SHOW CURRENT GRAPH TYPE YIELD specification MATCH (n:ProtectedSearch) SEARCH n IN (VECTOR INDEX protected_search FOR [1.0, 0.0] LIMIT 1) RETURN n`, nil)
	if err == nil {
		_, err = search.Consume(context.Background())
	}
	if err == nil {
		t.Fatal("SHOW CONSTRAINT privilege implicitly authorized a SEARCH continuation")
	}
	write, err := limited.Run(context.Background(), `CYPHER 25 SHOW CURRENT GRAPH TYPE YIELD specification CREATE (:ProtectedWrite) RETURN specification`, nil)
	if err == nil {
		_, err = write.Consume(context.Background())
	}
	if err == nil {
		t.Fatal("graph-type SHOW continuation bypassed DENY CREATE over Bolt")
	}

	check, err := admin.Run(context.Background(), `MATCH (n:ProtectedWrite) RETURN count(n)`, nil)
	if err != nil {
		t.Fatalf("check for unauthorized continuation write: %v", err)
	}
	rows, err := check.Collect(context.Background())
	if err != nil || len(rows) != 1 || rows[0].Values[0] != int64(0) {
		t.Fatalf("unauthorized graph-type continuation changed data: rows=%#v err=%v", rows, err)
	}
}

func TestBoltGraphTypeDDLRequiresConstraintAndNamePrivileges(t *testing.T) {
	database, err := db.OpenSingleFile(filepath.Join(t.TempDir(), "graph-type-privileges.gqlite"))
	if err != nil {
		t.Fatal(err)
	}
	server := NewServerWithUsers(database, "graphdb 1.0", map[string]User{
		"admin": {Password: "admin-secret", Roles: []string{"admin"}},
	})
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		_ = database.Close()
		t.Fatal(err)
	}
	go server.Serve(listener)
	uri := fmt.Sprintf("bolt://127.0.0.1:%d", listener.Addr().(*net.TCPAddr).Port)
	t.Cleanup(func() {
		_ = listener.Close()
		_ = database.Close()
	})

	connect := func(username, password string) (neo4j.DriverWithContext, neo4j.SessionWithContext) {
		driver, err := neo4j.NewDriverWithContext(uri, neo4j.BasicAuth(username, password, ""))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = driver.Close(context.Background()) })
		session := driver.NewSession(context.Background(), neo4j.SessionConfig{DatabaseName: "gql"})
		t.Cleanup(func() { _ = session.Close(context.Background()) })
		return driver, session
	}
	_, admin := connect("admin", "admin-secret")
	runAdmin := func(query string) {
		t.Helper()
		result, err := admin.Run(context.Background(), query, nil)
		if err != nil {
			t.Fatalf("admin query %q: %v", query, err)
		}
		if _, err := result.Consume(context.Background()); err != nil {
			t.Fatalf("consume admin query %q: %v", query, err)
		}
	}
	runAdmin(`CREATE (:Existing {name: 'seed'})`)
	runAdmin(`CREATE ROLE graph_type_operator`)
	runAdmin(`CREATE USER graph_type_user SET PASSWORD 'schema-secret' CHANGE NOT REQUIRED`)
	runAdmin(`GRANT ROLE graph_type_operator TO graph_type_user`)
	_, operator := connect("graph_type_user", "schema-secret")
	runOperator := func(query string, wantSuccess bool) {
		t.Helper()
		result, err := operator.Run(context.Background(), query, nil)
		if err == nil {
			_, err = result.Consume(context.Background())
		}
		if (err == nil) != wantSuccess {
			t.Fatalf("graph-type query %q success=%v, want %v (err=%v)", query, err == nil, wantSuccess, err)
		}
	}

	const existingTokens = `CYPHER 25 ALTER CURRENT GRAPH TYPE SET { (:Existing => {name :: STRING}) }`
	const clearType = `CYPHER 25 ALTER CURRENT GRAPH TYPE SET { }`
	const newTokenSet = `CYPHER 25 ALTER CURRENT GRAPH TYPE SET { (:NewLabel => {freshProperty :: INTEGER}) }`
	const addNewType = `CYPHER 25 ALTER CURRENT GRAPH TYPE ADD { (:Added => {created :: STRING}) }`
	const alterType = `CYPHER 25 ALTER CURRENT GRAPH TYPE ALTER { (:Added => {created :: STRING, changed :: INTEGER}) }`
	const dropType = `CYPHER 25 ALTER CURRENT GRAPH TYPE DROP { (:Added =>) }`
	const deniedAdd = `CYPHER 25 ALTER CURRENT GRAPH TYPE ADD { (:Denied => {property :: STRING}) }`

	runOperator(existingTokens, false)
	runAdmin(`GRANT CREATE CONSTRAINT ON DATABASE gql TO graph_type_operator`)
	runOperator(existingTokens, true) // Adding constraints requires CREATE, not DROP.
	runOperator(clearType, false)     // Replacing existing constraints requires DROP.
	runAdmin(`GRANT DROP CONSTRAINT ON DATABASE gql TO graph_type_operator`)
	runOperator(clearType, true)
	runOperator(existingTokens, true)
	runOperator(newTokenSet, false)
	runOperator(addNewType, false)
	runAdmin(`GRANT NAME MANAGEMENT ON DATABASE gql TO graph_type_operator`)
	runOperator(newTokenSet, true)
	runOperator(addNewType, true)
	runOperator(alterType, true)
	runAdmin(`REVOKE GRANT DROP CONSTRAINT ON DATABASE gql FROM graph_type_operator`)
	runOperator(`CYPHER 25 ALTER CURRENT GRAPH TYPE ALTER { (:Added => {created :: STRING, changed :: INTEGER, extra :: STRING}) }`, true)
	runOperator(`CYPHER 25 ALTER CURRENT GRAPH TYPE ALTER { (:Added => {created :: STRING, extra :: STRING}) }`, false)
	runOperator(dropType, false) // DROP must not be authorized by CREATE CONSTRAINT alone.
	runAdmin(`GRANT DROP CONSTRAINT ON DATABASE gql TO graph_type_operator`)
	runOperator(dropType, true)
	runAdmin(`DENY CREATE CONSTRAINT ON DATABASE gql TO graph_type_operator`)
	runOperator(deniedAdd, false)
	runAdmin(`REVOKE DENY CREATE CONSTRAINT ON DATABASE gql FROM graph_type_operator`)
	runOperator(deniedAdd, true)

	const createStandardUnique = `CREATE CONSTRAINT standard_unique_privilege FOR (n:StandardUniquePrivilege) REQUIRE n.email IS UNIQUE`
	runAdmin(`REVOKE GRANT CREATE CONSTRAINT ON DATABASE gql FROM graph_type_operator`)
	runAdmin(`REVOKE GRANT DROP CONSTRAINT ON DATABASE gql FROM graph_type_operator`)
	runOperator(createStandardUnique, false)
	runAdmin(`GRANT CREATE CONSTRAINT ON DATABASE gql TO graph_type_operator`)
	runOperator(createStandardUnique, true)
	runAdmin(`REVOKE GRANT CREATE CONSTRAINT ON DATABASE gql FROM graph_type_operator`)
	runOperator(`DROP CONSTRAINT standard_unique_privilege`, false)
	runAdmin(`GRANT DROP CONSTRAINT ON DATABASE gql TO graph_type_operator`)
	runOperator(`DROP CONSTRAINT standard_unique_privilege`, true)
}

func TestBoltConstraintFamiliesRequireCreateAndDropPrivileges(t *testing.T) {
	database, err := db.OpenSingleFile(filepath.Join(t.TempDir(), "constraint-family-privileges.gqlite"))
	if err != nil {
		t.Fatal(err)
	}
	server := NewServerWithUsers(database, "graphdb 1.0", map[string]User{
		"admin": {Password: "admin-secret", Roles: []string{"admin"}},
	})
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		_ = database.Close()
		t.Fatal(err)
	}
	go server.Serve(listener)
	uri := fmt.Sprintf("bolt://127.0.0.1:%d", listener.Addr().(*net.TCPAddr).Port)
	t.Cleanup(func() {
		_ = listener.Close()
		_ = database.Close()
	})
	connect := func(username, password string) neo4j.Session {
		driver, err := neo4j.NewDriver(uri, neo4j.BasicAuth(username, password, ""))
		if err != nil {
			t.Fatalf("connect Bolt driver as %s: %v", username, err)
		}
		t.Cleanup(func() { _ = driver.Close() })
		session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
		t.Cleanup(func() { _ = session.Close() })
		return session
	}
	admin := connect("admin", "admin-secret")
	runAdmin := func(query string) {
		t.Helper()
		result, err := admin.Run(query, nil)
		if err == nil {
			_, err = result.Consume()
		}
		if err != nil {
			t.Fatalf("admin query %q: %v", query, err)
		}
	}
	runAdmin(`CREATE ROLE constraint_operator`)
	runAdmin(`CREATE USER constraint_operator_user SET PASSWORD 'constraint-secret' CHANGE NOT REQUIRED`)
	runAdmin(`GRANT ROLE constraint_operator TO constraint_operator_user`)
	operator := connect("constraint_operator_user", "constraint-secret")
	runOperator := func(query string, wantSuccess bool) {
		t.Helper()
		result, err := operator.Run(query, nil)
		if err == nil {
			_, err = result.Consume()
		}
		if (err == nil) != wantSuccess {
			t.Fatalf("operator query %q success=%v, want %v (err=%v)", query, err == nil, wantSuccess, err)
		}
	}
	constraints := []struct {
		name, create string
	}{
		{"node_unique", `CREATE CONSTRAINT privilege_node_unique FOR (n:PrivilegeNodeUnique) REQUIRE n.value IS UNIQUE`},
		{"node_key", `CREATE CONSTRAINT privilege_node_key FOR (n:PrivilegeNodeKey) REQUIRE n.value IS NODE KEY`},
		{"node_exists", `CREATE CONSTRAINT privilege_node_exists FOR (n:PrivilegeNodeExists) REQUIRE n.value IS NOT NULL`},
		{"node_type", `CREATE CONSTRAINT privilege_node_type FOR (n:PrivilegeNodeType) REQUIRE n.value IS :: STRING`},
		{"relationship_unique", `CREATE CONSTRAINT privilege_relationship_unique FOR ()-[r:PRIVILEGE_REL_UNIQUE]-() REQUIRE r.value IS UNIQUE`},
		{"relationship_key", `CREATE CONSTRAINT privilege_relationship_key FOR ()-[r:PRIVILEGE_REL_KEY]-() REQUIRE r.value IS RELATIONSHIP KEY`},
		{"relationship_exists", `CREATE CONSTRAINT privilege_relationship_exists FOR ()-[r:PRIVILEGE_REL_EXISTS]-() REQUIRE r.value IS NOT NULL`},
		{"relationship_type", `CREATE CONSTRAINT privilege_relationship_type FOR ()-[r:PRIVILEGE_REL_TYPE]-() REQUIRE r.value IS :: STRING`},
	}
	for _, constraint := range constraints {
		t.Logf("checking %s constraint", constraint.name)
		drop := "DROP CONSTRAINT privilege_" + constraint.name
		runOperator(constraint.create, false)
		runAdmin(`GRANT CREATE CONSTRAINT ON DATABASE gql TO constraint_operator`)
		runAdmin(`DENY CREATE CONSTRAINT ON DATABASE gql TO constraint_operator`)
		runOperator(constraint.create, false)
		runAdmin(`REVOKE DENY CREATE CONSTRAINT ON DATABASE gql FROM constraint_operator`)
		runOperator(constraint.create, true)
		runAdmin(`REVOKE GRANT CREATE CONSTRAINT ON DATABASE gql FROM constraint_operator`)
		runOperator(drop, false)
		runAdmin(`GRANT DROP CONSTRAINT ON DATABASE gql TO constraint_operator`)
		runAdmin(`DENY DROP CONSTRAINT ON DATABASE gql TO constraint_operator`)
		runOperator(drop, false)
		runAdmin(`REVOKE DENY DROP CONSTRAINT ON DATABASE gql FROM constraint_operator`)
		runOperator(drop, true)
		runAdmin(`REVOKE GRANT DROP CONSTRAINT ON DATABASE gql FROM constraint_operator`)
	}
	runAdmin(`GRANT ALL DATABASE PRIVILEGES ON DATABASE gql TO constraint_operator`)
	runAdmin(`DENY CREATE CONSTRAINT ON DATABASE gql TO constraint_operator`)
	runOperator(constraints[0].create, false)
	runAdmin(`REVOKE DENY CREATE CONSTRAINT ON DATABASE gql FROM constraint_operator`)
	for _, constraint := range constraints {
		runOperator(constraint.create, true)
	}
	runAdmin(`DENY DROP CONSTRAINT ON DATABASE gql TO constraint_operator`)
	runOperator("DROP CONSTRAINT privilege_node_unique", false)
	runAdmin(`REVOKE DENY DROP CONSTRAINT ON DATABASE gql FROM constraint_operator`)
	for _, constraint := range constraints {
		runOperator("DROP CONSTRAINT privilege_"+constraint.name, true)
	}
	runAdmin(`REVOKE GRANT ALL DATABASE PRIVILEGES ON DATABASE gql FROM constraint_operator`)
}

func TestBoltTrimFunctionsSupportNeo4jSyntax(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()
	driver := newDriver(t, uri)
	defer driver.Close()
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer session.Close()
	result, err := session.Run(`RETURN btrim('xxyyhelloxyxy', 'xy'), ltrim('xxyyhelloxyxy', 'xy'), rtrim('xxyyhelloxyxy', 'xy'), trim(LEADING 'xy' FROM 'xxyyhelloxyxy'), trim(TRAILING 'xy' FROM 'xxyyhelloxyxy'), trim(' hello ')`, nil)
	if err != nil {
		t.Fatalf("trim syntax over Bolt: %v", err)
	}
	record, err := result.Single()
	want := []any{"hello", "helloxyxy", "xxyyhello", "helloxyxy", "xxyyhello", "hello"}
	if err != nil || !reflect.DeepEqual(record.Values, want) {
		t.Fatalf("trim functions over Bolt = %#v, err=%v; want %#v", record, err, want)
	}
}

func TestBoltShowSettingsAuthorizationAndPipeline(t *testing.T) {
	database, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	server := NewServerWithUsers(database, "graphdb 1.0", map[string]User{
		"admin":  {Password: "secret", Roles: []string{"admin"}},
		"viewer": {Password: "secret", Roles: []string{"viewer"}},
	})
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		_ = database.Close()
		t.Fatal(err)
	}
	go server.Serve(listener)
	uri := fmt.Sprintf("bolt://127.0.0.1:%d", listener.Addr().(*net.TCPAddr).Port)
	defer func() {
		_ = listener.Close()
		_ = database.Close()
	}()

	adminDriver, err := neo4j.NewDriver(uri, neo4j.BasicAuth("admin", "secret", ""))
	if err != nil {
		t.Fatal(err)
	}
	defer adminDriver.Close()
	adminSession := adminDriver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer adminSession.Close()
	defer func() {
		for _, setting := range []string{"dbms.cypher.transactions.default_subquery_retry_timeout", "dbms.cypher.transactions.default_subquery_batch_strategy"} {
			reset, resetErr := adminSession.Run("CALL dbms.setConfigValue('"+setting+"', '')", nil)
			if resetErr == nil {
				_, resetErr = reset.Consume()
			}
			if resetErr != nil {
				t.Errorf("reset dynamic config %s: %v", setting, resetErr)
			}
		}
	}()
	viewerDriver, err := neo4j.NewDriver(uri, neo4j.BasicAuth("viewer", "secret", ""))
	if err != nil {
		t.Fatal(err)
	}
	defer viewerDriver.Close()
	viewerSession := viewerDriver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer viewerSession.Close()
	createRole, err := adminSession.Run("CREATE ROLE viewer", nil)
	if err != nil {
		t.Fatalf("create viewer role: %v", err)
	}
	if _, err := createRole.Consume(); err != nil {
		t.Fatal(err)
	}
	commentedDatabaseQueries := []string{
		"/* leading comment */ SHOW DATABASES",
		"SHOW/* between keywords */ DATABASES",
		"CYPHER 25 /* after prefix */ SHOW DATABASES",
		"CYPHER 25 /* after prefix */ SHOW DATABASES YIELD name RETURN name",
	}
	for _, query := range commentedDatabaseQueries {
		result, runErr := viewerSession.Run(query, nil)
		if runErr == nil {
			_, runErr = result.Consume()
		}
		if runErr == nil {
			t.Fatalf("viewer ran comment-prefixed %q without SHOW DATABASE privilege", query)
		}
	}
	grantShowDatabase, err := adminSession.Run("GRANT SHOW DATABASE ON DBMS TO viewer", nil)
	if err != nil {
		t.Fatalf("grant SHOW DATABASE: %v", err)
	}
	if _, err := grantShowDatabase.Consume(); err != nil {
		t.Fatal(err)
	}
	for _, query := range commentedDatabaseQueries {
		result, runErr := viewerSession.Run(query, nil)
		if runErr != nil {
			t.Fatalf("matching SHOW DATABASE grant rejected comment-prefixed %q: %v", query, runErr)
		}
		rows, consumeErr := result.Collect()
		if consumeErr != nil || len(rows) != 1 {
			t.Fatalf("comment-prefixed %q returned %d rows, err=%v; want one", query, len(rows), consumeErr)
		}
	}
	denyShowDatabase, err := adminSession.Run("DENY SHOW DATABASE ON DBMS TO viewer", nil)
	if err != nil {
		t.Fatalf("deny SHOW DATABASE: %v", err)
	}
	if _, err := denyShowDatabase.Consume(); err != nil {
		t.Fatal(err)
	}
	for _, query := range commentedDatabaseQueries {
		result, runErr := viewerSession.Run(query, nil)
		if runErr == nil {
			_, runErr = result.Consume()
		}
		if runErr == nil {
			t.Fatalf("DENY SHOW DATABASE failed to block comment-prefixed %q", query)
		}
	}
	if _, err := viewerSession.Run("SHOW SETTINGS", nil); err == nil {
		t.Fatal("viewer executed SHOW SETTINGS without SHOW SETTING privilege")
	}
	unauthorizedConfig, unauthorizedConfigErr := viewerSession.Run(`CALL dbms.setConfigValue('dbms.cypher.transactions.default_subquery_retry_timeout', '1s')`, nil)
	if unauthorizedConfigErr == nil {
		_, unauthorizedConfigErr = unauthorizedConfig.Consume()
	}
	if unauthorizedConfigErr == nil {
		t.Fatal("viewer changed a DBMS setting without EXECUTE ADMIN PROCEDURES")
	}
	grant, err := adminSession.Run("GRANT SHOW SETTING db.checkpoint ON DBMS TO viewer", nil)
	if err != nil {
		t.Fatalf("grant SHOW SETTING: %v", err)
	}
	if _, err := grant.Consume(); err != nil {
		t.Fatal(err)
	}
	privileges, err := adminSession.Run(`SHOW ROLE viewer PRIVILEGES AS COMMANDS`, nil)
	if err != nil {
		t.Fatalf("show setting grant command: %v", err)
	}
	privilegeRows, err := privileges.Collect()
	if err != nil {
		t.Fatal(err)
	}
	foundSettingGrant := false
	for _, row := range privilegeRows {
		if command, ok := row.Values[0].(string); ok && command == "GRANT SHOW SETTING db.checkpoint ON DBMS TO viewer" {
			foundSettingGrant = true
			break
		}
	}
	if !foundSettingGrant {
		values := make([]any, 0, len(privilegeRows))
		for _, row := range privilegeRows {
			values = append(values, row.Values)
		}
		t.Fatalf("SHOW SETTING glob privilege did not round-trip as command: %#v", values)
	}
	result, err := viewerSession.Run("SHOW SETTINGS $name YIELD name, value", map[string]any{"name": "db.checkpoint"})
	if err != nil {
		t.Fatal(err)
	}
	rows, err := result.Collect()
	if err != nil || len(rows) != 1 || !reflect.DeepEqual(rows[0].Values, []any{"db.checkpoint", "PERIODIC"}) {
		t.Fatalf("authorized SHOW SETTINGS over Bolt = %#v, err=%v", rows, err)
	}
	allRows, err := viewerSession.Run(`SHOW SETTINGS YIELD name`, nil)
	if err != nil {
		t.Fatalf("SHOW SETTINGS with a scoped grant: %v", err)
	}
	visibleSettings, err := allRows.Collect()
	if err != nil || len(visibleSettings) != 1 || visibleSettings[0].Values[0] != "db.checkpoint" {
		t.Fatalf("scoped SHOW SETTING output = %#v, err=%v", visibleSettings, err)
	}
	validationQuery := `SHOW SETTINGS YIELD name, value WHERE name = 'db.checkpoint' CALL dbms.checkConfigValue(name, value) YIELD valid, message RETURN name, valid, message`
	if _, err := viewerSession.Run(validationQuery, nil); err == nil {
		t.Fatal("SHOW SETTINGS validation bypassed EXECUTE ADMIN PROCEDURES authorization")
	}
	grantConfigValidation, err := adminSession.Run("GRANT EXECUTE ADMIN PROCEDURES ON DBMS TO viewer", nil)
	if err != nil {
		t.Fatalf("grant config-validation procedure: %v", err)
	}
	if _, err := grantConfigValidation.Consume(); err != nil {
		t.Fatal(err)
	}
	validatedResult, err := viewerSession.Run(validationQuery, nil)
	if err != nil {
		t.Fatalf("SHOW SETTINGS validation pipeline over Bolt: %v", err)
	}
	validated, err := validatedResult.Collect()
	if err != nil || len(validated) != 1 || !reflect.DeepEqual(validated[0].Values, []any{"db.checkpoint", true, "requires restart"}) {
		t.Fatalf("SHOW SETTINGS validation result = %#v, err=%v", validated, err)
	}
	const retryTimeoutSetting = "dbms.cypher.transactions.default_subquery_retry_timeout"
	grantRetryTimeoutSetting, err := adminSession.Run("GRANT SHOW SETTING "+retryTimeoutSetting+" ON DBMS TO viewer", nil)
	if err != nil {
		t.Fatalf("grant SHOW SETTING for retry timeout: %v", err)
	}
	if _, err := grantRetryTimeoutSetting.Consume(); err != nil {
		t.Fatal(err)
	}
	setRetryTimeout, err := viewerSession.Run(`CALL dbms.setConfigValue('dbms.cypher.transactions.default_subquery_retry_timeout', '250ms')`, nil)
	if err != nil {
		t.Fatalf("set retry timeout over Bolt with admin-procedure privilege: %v", err)
	}
	if _, err := setRetryTimeout.Consume(); err != nil {
		t.Fatalf("consume set retry timeout: %v", err)
	}
	showRetryTimeout, err := viewerSession.Run("SHOW SETTINGS '"+retryTimeoutSetting+"' YIELD name, value, isDynamic, isExplicitlySet RETURN name, value, isDynamic, isExplicitlySet", nil)
	if err != nil {
		t.Fatalf("SHOW configured retry timeout over Bolt: %v", err)
	}
	shownRetryTimeout, err := showRetryTimeout.Collect()
	if err != nil || len(shownRetryTimeout) != 1 || !reflect.DeepEqual(shownRetryTimeout[0].Values, []any{retryTimeoutSetting, "250ms", true, true}) {
		t.Fatalf("configured retry timeout over Bolt = %#v, err=%v", shownRetryTimeout, err)
	}
	const batchStrategySetting = "dbms.cypher.transactions.default_subquery_batch_strategy"
	grantBatchStrategySetting, err := adminSession.Run("GRANT SHOW SETTING "+batchStrategySetting+" ON DBMS TO viewer", nil)
	if err != nil {
		t.Fatalf("grant SHOW SETTING for batch strategy: %v", err)
	}
	if _, err := grantBatchStrategySetting.Consume(); err != nil {
		t.Fatal(err)
	}
	setBatchStrategy, err := viewerSession.Run(`CALL dbms.setConfigValue('dbms.cypher.transactions.default_subquery_batch_strategy', 'AUTO')`, nil)
	if err != nil {
		t.Fatalf("set batch strategy over Bolt: %v", err)
	}
	if _, err := setBatchStrategy.Consume(); err != nil {
		t.Fatalf("consume set batch strategy: %v", err)
	}
	showBatchStrategy, err := viewerSession.Run("SHOW SETTINGS '"+batchStrategySetting+"' YIELD name, value, isDynamic, isExplicitlySet RETURN name, value, isDynamic, isExplicitlySet", nil)
	if err != nil {
		t.Fatalf("SHOW configured batch strategy over Bolt: %v", err)
	}
	shownBatchStrategy, err := showBatchStrategy.Collect()
	if err != nil || len(shownBatchStrategy) != 1 || !reflect.DeepEqual(shownBatchStrategy[0].Values, []any{batchStrategySetting, "AUTO", true, true}) {
		t.Fatalf("configured batch strategy over Bolt = %#v, err=%v", shownBatchStrategy, err)
	}
	grantAll, err := adminSession.Run("GRANT SHOW SETTING * ON DBMS TO viewer", nil)
	if err != nil {
		t.Fatalf("grant all SHOW SETTINGS: %v", err)
	}
	if _, err := grantAll.Consume(); err != nil {
		t.Fatal(err)
	}
	denyOne, err := adminSession.Run("DENY SHOW SETTING db.checkpoint ON DBMS TO viewer", nil)
	if err != nil {
		t.Fatalf("deny one SHOW SETTING: %v", err)
	}
	if _, err := denyOne.Consume(); err != nil {
		t.Fatal(err)
	}
	deniedRows, err := viewerSession.Run(`SHOW SETTINGS 'db.checkpoint'`, nil)
	if err != nil {
		t.Fatalf("SHOW SETTINGS with a matching DENY: %v", err)
	}
	deniedSettings, err := deniedRows.Collect()
	if err != nil || len(deniedSettings) != 0 {
		t.Fatalf("DENY SHOW SETTING leaked a configuration value: %#v, err=%v", deniedSettings, err)
	}
}

func TestBoltShowUsersAsCommandsCredentialsPrivilegeAndReplay(t *testing.T) {
	database, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	server := NewServerWithUsers(database, "gql", map[string]User{
		"admin":  {Password: "admin-secret", Roles: []string{"admin"}},
		"viewer": {Password: "viewer-secret", Roles: []string{"viewer"}},
	})
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		_ = database.Close()
		t.Fatal(err)
	}
	go server.Serve(listener)
	uri := fmt.Sprintf("bolt://127.0.0.1:%d", listener.Addr().(*net.TCPAddr).Port)
	defer func() {
		_ = listener.Close()
		_ = database.Close()
	}()
	connect := func(username, password string) neo4j.Session {
		driver, err := neo4j.NewDriver(uri, neo4j.BasicAuth(username, password, ""))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = driver.Close() })
		return driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	}
	admin := connect("admin", "admin-secret")
	defer admin.Close()
	viewer := connect("viewer", "viewer-secret")
	defer viewer.Close()
	run := func(session neo4j.Session, query string) []*neo4j.Record {
		result, err := session.Run(query, nil)
		if err != nil {
			t.Fatalf("Bolt query %q: %v", query, err)
		}
		rows, err := result.Collect()
		if err != nil {
			t.Fatalf("Bolt collect %q: %v", query, err)
		}
		return rows
	}
	run(admin, "CREATE USER alice SET PASSWORD 'alice-secret' CHANGE REQUIRED SET STATUS SUSPENDED SET TAGS ['ops']")
	run(admin, "CREATE ROLE viewer")
	if _, err := viewer.Run("SHOW USERS AS COMMANDS", nil); err == nil {
		t.Fatal("SHOW USERS AS COMMANDS succeeded without SHOW USER and SHOW USER CREDENTIALS")
	}
	run(admin, "GRANT SHOW USER ON DBMS TO viewer")
	if _, err := viewer.Run("SHOW USERS AS COMMANDS", nil); err == nil {
		t.Fatal("SHOW USER alone authorized encrypted credential export")
	}
	run(admin, "GRANT SHOW USER CREDENTIAL ON DBMS TO viewer")
	privileges := run(admin, "SHOW ROLE viewer PRIVILEGES AS COMMANDS YIELD command RETURN command")
	foundCanonicalCredentialGrant := false
	for _, row := range privileges {
		if row.Values[0] == "GRANT SHOW USER CREDENTIALS ON DBMS TO viewer" {
			foundCanonicalCredentialGrant = true
		}
	}
	if !foundCanonicalCredentialGrant {
		t.Fatalf("singular credential privilege did not canonicalize in SHOW ROLE: %#v", privileges)
	}
	rows := run(viewer, "SHOW USERS AS COMMANDS YIELD user, command WHERE user = 'alice' RETURN command")
	if len(rows) != 1 {
		t.Fatalf("Bolt command export rows=%#v", rows)
	}
	command, _ := rows[0].Values[0].(string)
	if !strings.Contains(command, "SET ENCRYPTED PASSWORD 'gql2,") || !strings.Contains(command, "SET STATUS SUSPENDED") || strings.Contains(command, "SET TAGS") {
		t.Fatalf("Bolt command export omitted local account state: %q", command)
	}
	run(admin, "GRANT SHOW USER METADATA ON DBMS TO viewer")
	rows = run(viewer, "SHOW USERS AS COMMANDS YIELD user, command WHERE user = 'alice' RETURN command")
	command, _ = rows[0].Values[0].(string)
	if !strings.Contains(command, "SET TAGS ['ops']") {
		t.Fatalf("SHOW USER METADATA grant did not include tags in exported command: %q", command)
	}
	withAuth := run(viewer, "SHOW USERS WITH AUTH AS COMMANDS YIELD user, provider, auth WHERE user = 'alice' RETURN provider, auth")
	if len(withAuth) != 1 || withAuth[0].Values[0] != "native" {
		t.Fatalf("Bolt WITH AUTH command export=%#v", withAuth)
	}
	run(admin, "DROP USER alice")
	run(admin, command)
	recreated, ok := server.lookupUser("alice")
	if !ok || !verifyPassword(recreated, "alice-secret") || !recreated.PasswordChangeRequired || !recreated.Suspended || !reflect.DeepEqual(recreated.Tags, []string{"ops"}) {
		t.Fatalf("Bolt replay did not restore account: %#v", recreated)
	}
}

func TestBoltUnfilteredPatternPrivilegeSelectors(t *testing.T) {
	database, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	server := NewServerWithUsers(database, "graphdb 1.0", map[string]User{
		"admin": {Password: "secret", Roles: []string{"admin"}},
	})
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		_ = database.Close()
		t.Fatal(err)
	}
	go server.Serve(listener)
	uri := fmt.Sprintf("bolt://127.0.0.1:%d", listener.Addr().(*net.TCPAddr).Port)
	defer func() {
		_ = listener.Close()
		_ = database.Close()
	}()

	driver, err := neo4j.NewDriver(uri, neo4j.BasicAuth("admin", "secret", ""))
	if err != nil {
		t.Fatal(err)
	}
	defer driver.Close()
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer session.Close()
	for _, statement := range []string{
		"CREATE ROLE pattern_reader",
		"GRANT MATCH ON GRAPH gql FOR (n:Person) TO pattern_reader",
		"GRANT TRAVERSE ON GRAPH gql FOR ()-[r:KNOWS]-() TO pattern_reader",
		"GRANT MATCH ON HOME GRAPH FOR (n:Person) TO pattern_reader",
	} {
		result, err := session.Run(statement, nil)
		if err != nil {
			t.Fatalf("Bolt statement %q: %v", statement, err)
		}
		if _, err := result.Consume(); err != nil {
			t.Fatalf("consume Bolt statement %q: %v", statement, err)
		}
	}
	result, err := session.Run("SHOW ROLE pattern_reader PRIVILEGES AS COMMANDS YIELD command RETURN command", nil)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := result.Collect()
	want := [][]any{
		{"GRANT MATCH ON GRAPH gql NODE Person TO pattern_reader"},
		{"GRANT MATCH ON HOME GRAPH NODE Person TO pattern_reader"},
		{"GRANT TRAVERSE ON GRAPH gql RELATIONSHIP KNOWS TO pattern_reader"},
	}
	if err != nil || len(rows) != len(want) {
		t.Fatalf("Bolt SHOW ROLE rows=%#v err=%v", rows, err)
	}
	for i := range want {
		if !reflect.DeepEqual(rows[i].Values, want[i]) {
			t.Fatalf("Bolt SHOW ROLE row %d=%#v, want %#v", i, rows[i].Values, want[i])
		}
	}
}

func TestBoltGraphPropertyPrivilegesEnforceExactSelectors(t *testing.T) {
	database, err := db.OpenSingleFile(filepath.Join(t.TempDir(), "graph-property-privileges.gqlite"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Query(`CREATE (:Person {name: 'Ada', email: 'ada@example.test'})-[:KNOWS {since: 2020, secret: 'private'}]->(:Person {name: 'Grace'}), (:Other {name: 'Other'})`); err != nil {
		_ = database.Close()
		t.Fatal(err)
	}
	server := NewServerWithUsers(database, "gql", map[string]User{
		"admin": {Password: "admin-secret", Roles: []string{"admin"}},
	})
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		_ = database.Close()
		t.Fatal(err)
	}
	go server.Serve(listener)
	defer func() {
		_ = listener.Close()
		_ = database.Close()
	}()
	uri := fmt.Sprintf("bolt://127.0.0.1:%d", listener.Addr().(*net.TCPAddr).Port)
	open := func(username, password string) neo4j.Driver {
		driver, err := neo4j.NewDriver(uri, neo4j.BasicAuth(username, password, ""))
		if err != nil {
			t.Fatalf("new %s driver: %v", username, err)
		}
		if err := driver.VerifyConnectivity(); err != nil {
			_ = driver.Close()
			t.Fatalf("connect %s: %v", username, err)
		}
		return driver
	}
	adminDriver := open("admin", "admin-secret")
	defer adminDriver.Close()
	admin := adminDriver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer admin.Close()
	run := func(session neo4j.Session, query string) error {
		result, err := session.Run(query, nil)
		if err == nil {
			_, err = result.Consume()
		}
		return err
	}
	for _, query := range []string{
		"CREATE ROLE scoped_reader",
		"CREATE USER scoped_alice SET PASSWORD 'alice-secret' CHANGE NOT REQUIRED",
		"GRANT ROLE scoped_reader TO scoped_alice",
		"GRANT ACCESS ON DATABASE gql TO scoped_reader",
		"GRANT TRAVERSE ON GRAPH another_database NODES Person TO scoped_reader",
		"GRANT TRAVERSE ON GRAPH gql NODES Other TO scoped_reader",
		"GRANT READ {email} ON GRAPH gql NODES Person TO scoped_reader",
	} {
		if err := run(admin, query); err != nil {
			t.Fatalf("admin %q: %v", query, err)
		}
	}
	readerDriver := open("scoped_alice", "alice-secret")
	defer readerDriver.Close()
	reader := readerDriver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer reader.Close()
	const query = "MATCH (n:Person {email: 'ada@example.test'}) RETURN n.name AS name"
	expectNoRows := func(stage string) {
		t.Helper()
		result, err := reader.Run(query, nil)
		if err != nil {
			t.Fatalf("%s query: %v", stage, err)
		}
		rows, err := result.Collect()
		if err != nil || len(rows) != 0 {
			t.Fatalf("%s rows = %#v err=%v, want no visible rows", stage, rows, err)
		}
	}
	expectAda := func(stage string) {
		t.Helper()
		result, err := reader.Run(query, nil)
		if err != nil {
			t.Fatalf("%s query: %v", stage, err)
		}
		record, err := result.Single()
		if err != nil || record.Values[0] != "Ada" {
			t.Fatalf("%s query result = %#v, err=%v; want Ada", stage, record, err)
		}
	}
	expectMaskedNull := func(stage string) {
		t.Helper()
		result, err := reader.Run(query, nil)
		if err != nil {
			t.Fatalf("%s query: %v", stage, err)
		}
		record, err := result.Single()
		if err != nil || record.Values[0] != nil {
			t.Fatalf("%s query result = %#v err=%v; want the denied property masked to null", stage, record, err)
		}
	}
	expectNoRows("wrong node-label traversal selector")
	if err := run(admin, "GRANT TRAVERSE ON GRAPH gql NODES Person TO scoped_reader"); err != nil {
		t.Fatalf("grant matching node-label selector: %v", err)
	}
	expectMaskedNull("wrong property selector")
	if err := run(admin, "GRANT READ {name} ON GRAPH another_database NODES Person TO scoped_reader"); err != nil {
		t.Fatalf("grant property selector on unrelated graph: %v", err)
	}
	expectMaskedNull("wrong graph-name selector")
	if err := run(admin, "GRANT READ {name} ON GRAPH gql NODES Person TO scoped_reader"); err != nil {
		t.Fatalf("grant matching property selector: %v", err)
	}
	expectAda("matching label and property selectors")
	if err := run(admin, "DENY READ {name} ON GRAPH gql NODES Person TO scoped_reader"); err != nil {
		t.Fatalf("deny matching property selector: %v", err)
	}
	expectMaskedNull("DENY masks the exact property")
	introspected, err := reader.Run(
		"MATCH (n:Person) WHERE n.email = 'ada@example.test' "+
			"RETURN keys(n) AS keys, properties(n) AS properties",
		nil,
	)
	if err != nil {
		t.Fatalf("read node properties through keys()/properties(): %v", err)
	}
	introspectedRow, err := introspected.Single()
	if err != nil || !reflect.DeepEqual(introspectedRow.Values, []any{
		[]any{"email"}, map[string]any{"email": "ada@example.test"},
	}) {
		t.Fatalf("node property introspection = %#v err=%v; denied name must be absent", introspectedRow, err)
	}
	nestedNodeProperties, err := reader.Run(
		"MATCH (n:Person) WHERE n.email = 'ada@example.test' "+
			"RETURN collect(properties(n)), [item IN [n] | properties(item)]",
		nil,
	)
	if err != nil {
		t.Fatalf("read nested node properties(): %v", err)
	}
	nestedNodeRow, err := nestedNodeProperties.Single()
	wantVisibleNode := map[string]any{"email": "ada@example.test"}
	if err != nil || !reflect.DeepEqual(nestedNodeRow.Values, []any{
		[]any{wantVisibleNode}, []any{wantVisibleNode},
	}) {
		t.Fatalf("nested node properties() = %#v err=%v; denied name must stay absent", nestedNodeRow, err)
	}
	for _, test := range []struct {
		name  string
		query string
		count int
	}{
		{
			name:  "equality on denied property",
			query: "MATCH (n:Person) WHERE n.email = 'ada@example.test' AND n.name = 'Ada' RETURN n.name",
			count: 0,
		},
		{
			name:  "null check on denied property",
			query: "MATCH (n:Person) WHERE n.email = 'ada@example.test' AND n.name IS NULL RETURN count(n)",
			count: 1,
		},
		{
			name:  "aggregation over denied property",
			query: "MATCH (n:Person) WHERE n.email = 'ada@example.test' RETURN count(n.name)",
			count: 0,
		},
	} {
		result, err := reader.Run(test.query, nil)
		if err != nil {
			t.Fatalf("%s query: %v", test.name, err)
		}
		records, err := result.Collect()
		if err != nil {
			t.Fatalf("collect %s: %v", test.name, err)
		}
		if test.name == "equality on denied property" {
			if len(records) != test.count {
				t.Fatalf("%s returned %d rows, want %d", test.name, len(records), test.count)
			}
		} else if len(records) != 1 || records[0].Values[0] != int64(test.count) {
			t.Fatalf("%s rows = %#v, want [[%d]]", test.name, records, test.count)
		}
	}
	collected, err := reader.Run("MATCH (n:Person) WHERE n.email = 'ada@example.test' RETURN collect(n.name)", nil)
	if err != nil {
		t.Fatalf("collect denied property: %v", err)
	}
	collectedRows, err := collected.Collect()
	if err != nil || len(collectedRows) != 1 || !reflect.DeepEqual(collectedRows[0].Values[0], []any{}) {
		t.Fatalf("collect over denied property = %#v err=%v; want one empty list", collectedRows, err)
	}
	projected, err := reader.Run("MATCH (n:Person) RETURN n{.name, .email} ORDER BY n.email", nil)
	if err != nil {
		t.Fatalf("project denied property: %v", err)
	}
	projectedRows, err := projected.Collect()
	wantProjected := []map[string]any{
		{"name": nil, "email": "ada@example.test"},
		{"name": nil, "email": nil},
	}
	if err != nil || len(projectedRows) != len(wantProjected) {
		t.Fatalf("map projection over denied property = %#v err=%v; want %#v", projectedRows, err, wantProjected)
	}
	for i, want := range wantProjected {
		if !reflect.DeepEqual(projectedRows[i].Values[0], want) {
			t.Errorf("map projection row %d = %#v; want %#v", i, projectedRows[i].Values[0], want)
		}
	}
	if err := run(admin, "REVOKE DENY READ {name} ON GRAPH gql NODES Person FROM scoped_reader"); err != nil {
		t.Fatalf("revoke matching property DENY: %v", err)
	}
	expectAda("query after property DENY revoke")
	if err := run(admin, "REVOKE GRANT READ {name} ON GRAPH gql NODES Person FROM scoped_reader"); err != nil {
		t.Fatalf("revoke matching property grant: %v", err)
	}
	expectMaskedNull("query after property grant revoke")

	const relationshipQuery = "MATCH (a:Person)-[r:KNOWS]->(b:Person) RETURN r.since AS since"
	expectRelationshipNoRows := func(stage string) {
		t.Helper()
		result, err := reader.Run(relationshipQuery, nil)
		if err != nil {
			t.Fatalf("%s relationship query: %v", stage, err)
		}
		rows, err := result.Collect()
		if err != nil || len(rows) != 0 {
			t.Fatalf("%s relationship rows = %#v err=%v; want no visible paths", stage, rows, err)
		}
	}
	expectRelationship := func(stage string) {
		t.Helper()
		result, err := reader.Run(relationshipQuery, nil)
		if err != nil {
			t.Fatalf("%s relationship query: %v", stage, err)
		}
		record, err := result.Single()
		if err != nil || record.Values[0] != int64(2020) {
			t.Fatalf("%s relationship query result = %#v, err=%v; want 2020", stage, record, err)
		}
	}
	expectRelationshipNull := func(stage string) {
		t.Helper()
		result, err := reader.Run(relationshipQuery, nil)
		if err != nil {
			t.Fatalf("%s relationship query: %v", stage, err)
		}
		record, err := result.Single()
		if err != nil || record.Values[0] != nil {
			t.Fatalf("%s relationship query result = %#v err=%v; want masked null", stage, record, err)
		}
	}
	if err := run(admin, "GRANT TRAVERSE ON GRAPH gql FOR ()-[r:LIKES]-() TO scoped_reader"); err != nil {
		t.Fatalf("grant wrong relationship-type selector: %v", err)
	}
	if err := run(admin, "GRANT READ {since} ON GRAPH gql FOR ()-[r:KNOWS]-() TO scoped_reader"); err != nil {
		t.Fatalf("grant relationship property selector: %v", err)
	}
	expectRelationshipNoRows("wrong relationship-type selector")
	if err := run(admin, "GRANT TRAVERSE ON GRAPH gql FOR ()-[r:KNOWS]-() TO scoped_reader"); err != nil {
		t.Fatalf("grant matching relationship-type selector: %v", err)
	}
	if err := run(admin, "REVOKE GRANT READ {since} ON GRAPH gql FOR ()-[r:KNOWS]-() FROM scoped_reader"); err != nil {
		t.Fatalf("revoke relationship property selector: %v", err)
	}
	if err := run(admin, "GRANT READ {secret} ON GRAPH gql FOR ()-[r:KNOWS]-() TO scoped_reader"); err != nil {
		t.Fatalf("grant wrong relationship-property selector: %v", err)
	}
	expectRelationshipNull("wrong relationship-property selector")
	if err := run(admin, "GRANT READ {since} ON GRAPH gql FOR ()-[r:KNOWS]-() TO scoped_reader"); err != nil {
		t.Fatalf("re-grant matching relationship property selector: %v", err)
	}
	if err := run(admin, "REVOKE GRANT READ {secret} ON GRAPH gql FOR ()-[r:KNOWS]-() FROM scoped_reader"); err != nil {
		t.Fatalf("revoke wrong relationship property selector: %v", err)
	}
	expectRelationship("matching relationship type and property selectors")
	relationshipProperties, err := reader.Run(
		"MATCH (:Person)-[r:KNOWS]->(:Person) "+
			"RETURN keys(r) AS keys, properties(r) AS properties",
		nil,
	)
	if err != nil {
		t.Fatalf("read relationship properties through keys()/properties(): %v", err)
	}
	relationshipRow, err := relationshipProperties.Single()
	if err != nil || !reflect.DeepEqual(relationshipRow.Values, []any{
		[]any{"since"}, map[string]any{"since": int64(2020)},
	}) {
		t.Fatalf("relationship property introspection = %#v err=%v; denied secret must be absent", relationshipRow, err)
	}
	nestedRelationshipProperties, err := reader.Run(
		"MATCH (n:Person {email: 'ada@example.test'})-[r:KNOWS]->(m:Person) "+
			"RETURN collect(properties(r)), [item IN [r] | properties(item)]",
		nil,
	)
	if err != nil {
		t.Fatalf("read nested relationship properties(): %v", err)
	}
	nestedRelationshipRow, err := nestedRelationshipProperties.Single()
	wantVisibleRelationship := map[string]any{"since": int64(2020)}
	if err != nil || !reflect.DeepEqual(nestedRelationshipRow.Values, []any{
		[]any{wantVisibleRelationship}, []any{wantVisibleRelationship},
	}) {
		t.Fatalf("nested relationship properties() = %#v err=%v; denied secret must stay absent", nestedRelationshipRow, err)
	}
	if err := run(admin, "DENY READ {since} ON GRAPH gql FOR ()-[r:KNOWS]-() TO scoped_reader"); err != nil {
		t.Fatalf("deny matching relationship property selector: %v", err)
	}
	expectRelationshipNull("DENY masks the relationship property")
	if err := run(admin, "REVOKE DENY READ {since} ON GRAPH gql FOR ()-[r:KNOWS]-() FROM scoped_reader"); err != nil {
		t.Fatalf("revoke relationship property DENY: %v", err)
	}
	expectRelationship("relationship query after DENY revoke")
}

func TestBoltConditionalTraversalDenyOverridesGrant(t *testing.T) {
	database, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Query(`CREATE (:ConditionalNode {name: 'Ada', classification: 'public'}), (:ConditionalNode {name: 'Lin', classification: 'private'})`); err != nil {
		_ = database.Close()
		t.Fatal(err)
	}
	server := NewServerWithUsers(database, "gql", map[string]User{
		"admin": {Password: "admin-secret", Roles: []string{"admin"}},
	})
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		_ = database.Close()
		t.Fatal(err)
	}
	go server.Serve(listener)
	defer func() {
		_ = listener.Close()
		_ = database.Close()
	}()
	uri := fmt.Sprintf("bolt://127.0.0.1:%d", listener.Addr().(*net.TCPAddr).Port)
	open := func(username, password string) neo4j.Driver {
		driver, err := neo4j.NewDriver(uri, neo4j.BasicAuth(username, password, ""))
		if err != nil {
			t.Fatalf("new %s driver: %v", username, err)
		}
		if err := driver.VerifyConnectivity(); err != nil {
			_ = driver.Close()
			t.Fatalf("connect %s: %v", username, err)
		}
		return driver
	}
	adminDriver := open("admin", "admin-secret")
	defer adminDriver.Close()
	admin := adminDriver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer admin.Close()
	for _, query := range []string{
		"CREATE ROLE conditional_reader",
		"CREATE USER conditional_alice SET PASSWORD 'alice-secret' CHANGE NOT REQUIRED",
		"GRANT ROLE conditional_reader TO conditional_alice",
		"GRANT ACCESS ON DATABASE gql TO conditional_reader",
		"GRANT TRAVERSE ON GRAPH gql FOR (n:ConditionalNode) WHERE n.classification = 'public' TO conditional_reader",
		"GRANT READ {name} ON GRAPH gql NODES ConditionalNode TO conditional_reader",
	} {
		result, err := admin.Run(query, nil)
		if err == nil {
			_, err = result.Consume()
		}
		if err != nil {
			t.Fatalf("admin %q: %v", query, err)
		}
	}
	readerDriver := open("conditional_alice", "alice-secret")
	defer readerDriver.Close()
	reader := readerDriver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer reader.Close()
	readNames := func(stage string, expected []any) {
		t.Helper()
		result, err := reader.Run("MATCH (n:ConditionalNode) RETURN n.name ORDER BY n.name", nil)
		if err != nil {
			t.Fatalf("%s query: %v", stage, err)
		}
		records, err := result.Collect()
		if err != nil {
			t.Fatalf("collect %s: %v", stage, err)
		}
		var names []any
		for _, record := range records {
			names = append(names, record.Values[0])
		}
		if !reflect.DeepEqual(names, expected) {
			t.Fatalf("%s visible nodes = %#v, want %#v", stage, names, expected)
		}
	}
	readNames("conditional GRANT", []any{"Ada"})
	deny := "DENY TRAVERSE ON GRAPH gql FOR (n:ConditionalNode) WHERE n.classification = 'public' TO conditional_reader"
	if result, err := admin.Run(deny, nil); err != nil {
		t.Fatalf("deny conditional traversal: %v", err)
	} else if _, err := result.Consume(); err != nil {
		t.Fatalf("consume conditional traversal DENY: %v", err)
	}
	readNames("DENY overrides conditional GRANT", nil)
	revoke := "REVOKE DENY TRAVERSE ON GRAPH gql FOR (n:ConditionalNode) WHERE n.classification = 'public' FROM conditional_reader"
	if result, err := admin.Run(revoke, nil); err != nil {
		t.Fatalf("revoke conditional traversal DENY: %v", err)
	} else if _, err := result.Consume(); err != nil {
		t.Fatalf("consume conditional traversal DENY revoke: %v", err)
	}
	readNames("REVOKE DENY", []any{"Ada"})
}

func TestBoltGraphTraversalPrivilegeSelectorsAreCaseSensitive(t *testing.T) {
	database, err := db.OpenSingleFile(filepath.Join(t.TempDir(), "graph-traversal-case.gqlite"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Query(`CREATE (:CaseLabel)-[:Knows]->(:CaseLabel), (:CaseLabel)-[:knows]->(:CaseLabel), (:caselabel)`); err != nil {
		_ = database.Close()
		t.Fatal(err)
	}
	server := NewServerWithUsers(database, "gql", map[string]User{
		"admin": {Password: "admin-secret", Roles: []string{"admin"}},
	})
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		_ = database.Close()
		t.Fatal(err)
	}
	go server.Serve(listener)
	defer func() {
		_ = listener.Close()
		_ = database.Close()
	}()
	uri := fmt.Sprintf("bolt://127.0.0.1:%d", listener.Addr().(*net.TCPAddr).Port)
	open := func(username, password string) neo4j.Driver {
		driver, err := neo4j.NewDriver(uri, neo4j.BasicAuth(username, password, ""))
		if err != nil {
			t.Fatalf("new %s driver: %v", username, err)
		}
		if err := driver.VerifyConnectivity(); err != nil {
			_ = driver.Close()
			t.Fatalf("connect %s: %v", username, err)
		}
		return driver
	}
	adminDriver := open("admin", "admin-secret")
	defer adminDriver.Close()
	admin := adminDriver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer admin.Close()
	for _, statement := range []string{
		"CREATE ROLE case_reader",
		"CREATE USER case_alice SET PASSWORD 'alice-secret' CHANGE NOT REQUIRED",
		"GRANT ROLE case_reader TO case_alice",
		"GRANT ACCESS ON DATABASE gql TO case_reader",
		"GRANT TRAVERSE ON GRAPH gql NODES CaseLabel TO case_reader",
		"GRANT TRAVERSE ON GRAPH gql RELATIONSHIPS Knows TO case_reader",
	} {
		result, err := admin.Run(statement, nil)
		if err == nil {
			_, err = result.Consume()
		}
		if err != nil {
			t.Fatalf("admin %q: %v", statement, err)
		}
	}
	readerDriver := open("case_alice", "alice-secret")
	defer readerDriver.Close()
	reader := readerDriver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer reader.Close()
	for _, test := range []struct {
		query string
		want  int64
	}{
		{query: "MATCH (n:CaseLabel) RETURN count(n) AS n", want: 4},
		{query: "MATCH (n:caselabel) RETURN count(n) AS n", want: 0},
		{query: "MATCH (:CaseLabel)-[r:Knows]->(:CaseLabel) RETURN count(r) AS n", want: 1},
		{query: "MATCH (:CaseLabel)-[r:knows]->(:CaseLabel) RETURN count(r) AS n", want: 0},
	} {
		result, err := reader.Run(test.query, nil)
		if err != nil {
			t.Fatalf("run %q: %v", test.query, err)
		}
		record, err := result.Single()
		if err != nil || record.Values[0] != test.want {
			t.Fatalf("query %q result=%#v err=%v, want count %d", test.query, record, err, test.want)
		}
	}
}

func TestBoltGraphPrivilegeSelectorsAreCaseSensitiveOnSingleFile(t *testing.T) {
	database, err := db.OpenSingleFile(filepath.Join(t.TempDir(), "case-sensitive-privileges.gqlite"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Query(`CREATE (:Person {name: 'Ada', Name: 'Ada Uppercase'})-[:KNOWS {since: 2020}]->(:Person {name: 'Grace'}), (:person {name: 'lower'})-[:knows {since: 2021}]->(:person {name: 'lowercase'})`); err != nil {
		_ = database.Close()
		t.Fatal(err)
	}
	server := NewServerWithUsers(database, "gql", map[string]User{
		"alice": {Password: "alice-secret", Roles: []string{"case_reader"}},
	})
	server.rolePrivileges["case_reader"] = []Privilege{
		{Effect: "GRANT", Scope: "DATABASE", Action: "ACCESS", Graph: "gql"},
		{Effect: "GRANT", Scope: "GRAPH", Action: "TRAVERSE", Graph: "gql", EntityKind: "NODE", Elements: []string{"Person"}},
		{Effect: "GRANT", Scope: "GRAPH", Action: "READ", Graph: "gql", EntityKind: "NODE", Elements: []string{"Person"}, Properties: []string{"name"}},
		{Effect: "GRANT", Scope: "GRAPH", Action: "TRAVERSE", Graph: "gql", EntityKind: "RELATIONSHIP", Elements: []string{"KNOWS"}},
		{Effect: "GRANT", Scope: "GRAPH", Action: "READ", Graph: "gql", EntityKind: "RELATIONSHIP", Elements: []string{"KNOWS"}, Properties: []string{"since"}},
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		_ = database.Close()
		t.Fatal(err)
	}
	go server.Serve(listener)
	defer func() {
		_ = listener.Close()
		_ = database.Close()
	}()
	uri := fmt.Sprintf("bolt://127.0.0.1:%d", listener.Addr().(*net.TCPAddr).Port)
	driver, err := neo4j.NewDriver(uri, neo4j.BasicAuth("alice", "alice-secret", ""))
	if err != nil {
		t.Fatal(err)
	}
	defer driver.Close()
	if err := driver.VerifyConnectivity(); err != nil {
		t.Fatalf("connect restricted reader: %v", err)
	}
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer session.Close()

	for _, query := range []string{
		`MATCH (n:Person) RETURN n.name`,
		`MATCH (:Person)-[r:KNOWS]->(:Person) RETURN r.since`,
	} {
		result, err := session.Run(query, nil)
		if err != nil {
			t.Fatalf("exact-case selector query %q was rejected: %v", query, err)
		}
		if _, err := result.Consume(); err != nil {
			t.Fatalf("consume exact-case selector query %q: %v", query, err)
		}
	}
	for _, query := range []string{
		`MATCH (n:person) RETURN n.name`,
		`MATCH (:Person)-[r:knows]->(:Person) RETURN r.since`,
	} {
		result, err := session.Run(query, nil)
		if err != nil {
			t.Fatalf("case-distinct selector query %q: %v", query, err)
		}
		records, err := result.Collect()
		if err != nil || len(records) != 0 {
			t.Errorf("case-distinct selector query %q rows=%#v err=%v, want no visible rows", query, records, err)
		}
	}
	property, err := session.Run(`MATCH (n:Person {name: 'Ada'}) RETURN n.Name`, nil)
	if err != nil {
		t.Fatalf("case-distinct property selector query: %v", err)
	}
	propertyRows, err := property.Collect()
	if err != nil || len(propertyRows) != 1 || propertyRows[0].Values[0] != nil {
		t.Errorf("case-distinct property selector rows = %#v err=%v, want one masked null", propertyRows, err)
	}
}

func TestBoltGraphWritePrivilegesEnforceActionAndPropertySelectors(t *testing.T) {
	const conditionalFunction = "app.conditionalAuthorizationProbe"
	var conditionalFunctionCalls atomic.Int64
	cypher.UnregisterUserFunction(conditionalFunction)
	t.Cleanup(func() { cypher.UnregisterUserFunction(conditionalFunction) })
	if err := cypher.RegisterUserFunctionWithRoles(
		conditionalFunction,
		"Probe function authorization in selected conditional branches.",
		conditionalFunction+"() :: STRING",
		"STRING",
		0,
		0,
		[]string{"property_writer"},
		nil,
		func([]any) (any, error) {
			conditionalFunctionCalls.Add(1)
			return "called", nil
		},
	); err != nil {
		t.Fatal(err)
	}
	database, err := db.OpenSingleFile(filepath.Join(t.TempDir(), "graph-write-privileges.gqlite"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Query(`CREATE (n:Person {name: 'Ada', email: 'old@example.test', Email: 'seed@example.test'})-[:KNOWS {since: 2020, secret: 'private'}]->(n), (:person {name: 'lower', email: 'lower@example.test'})-[:knows {since: 2021}]->(:person {name: 'lowercase'}), (:Disposable), (:OTHERLABEL)`); err != nil {
		_ = database.Close()
		t.Fatal(err)
	}
	server := NewServerWithUsers(database, "gql", map[string]User{
		"admin": {Password: "admin-secret", Roles: []string{"admin"}},
	})
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		_ = database.Close()
		t.Fatal(err)
	}
	go server.Serve(listener)
	defer func() {
		_ = listener.Close()
		_ = database.Close()
	}()
	uri := fmt.Sprintf("bolt://127.0.0.1:%d", listener.Addr().(*net.TCPAddr).Port)
	open := func(username, password string) neo4j.Driver {
		driver, err := neo4j.NewDriver(uri, neo4j.BasicAuth(username, password, ""))
		if err != nil {
			t.Fatalf("new %s driver: %v", username, err)
		}
		if err := driver.VerifyConnectivity(); err != nil {
			_ = driver.Close()
			t.Fatalf("connect %s: %v", username, err)
		}
		return driver
	}
	adminDriver := open("admin", "admin-secret")
	defer adminDriver.Close()
	admin := adminDriver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer admin.Close()
	run := func(session neo4j.Session, query string) error {
		result, err := session.Run(query, nil)
		if err == nil {
			_, err = result.Consume()
		}
		return err
	}
	runWithParams := func(session neo4j.Session, query string, params map[string]any) error {
		result, err := session.Run(query, params)
		if err == nil {
			_, err = result.Consume()
		}
		return err
	}
	for _, query := range []string{
		"CREATE ROLE property_writer",
		"CREATE USER property_alice SET PASSWORD 'alice-secret' CHANGE NOT REQUIRED",
		"GRANT ROLE property_writer TO property_alice",
		"GRANT ACCESS ON DATABASE gql TO property_writer",
		"GRANT TRAVERSE ON GRAPH gql NODES Person TO property_writer",
		"GRANT SET PROPERTY {email} ON GRAPH gql NODES Person TO property_writer",
	} {
		if err := run(admin, query); err != nil {
			t.Fatalf("admin %q: %v", query, err)
		}
	}
	if err := run(admin, "REVOKE GRANT EXECUTE USER DEFINED FUNCTION * ON DBMS FROM PUBLIC"); err != nil {
		t.Fatalf("revoke default PUBLIC UDF execution before conditional authorization: %v", err)
	}
	writerDriver := open("property_alice", "alice-secret")
	defer writerDriver.Close()
	writer := writerDriver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer writer.Close()
	expectForbidden := func(stage, query string) {
		t.Helper()
		result, err := writer.Run(query, nil)
		if err == nil {
			_, err = result.Consume()
		}
		neo4jErr, ok := err.(*neo4j.Neo4jError)
		if !ok || neo4jErr.Code != "Neo.ClientError.Security.Forbidden" {
			t.Fatalf("%s error = %v, want Security.Forbidden", stage, err)
		}
	}
	expectForbiddenWithParams := func(stage, query string, params map[string]any) {
		t.Helper()
		result, err := writer.Run(query, params)
		if err == nil {
			_, err = result.Consume()
		}
		neo4jErr, ok := err.(*neo4j.Neo4jError)
		if !ok || neo4jErr.Code != "Neo.ClientError.Security.Forbidden" {
			t.Fatalf("%s error = %v, want Security.Forbidden", stage, err)
		}
	}
	if err := run(writer, "MATCH (n:Person) RETURN count(n)"); err != nil {
		t.Fatalf("exact case graph selector should authorize traversal: %v", err)
	}
	caseDistinct, err := writer.Run("MATCH (n:person) RETURN count(n)", nil)
	if err != nil {
		t.Fatalf("case-distinct label selector: %v", err)
	}
	caseDistinctRecord, err := caseDistinct.Single()
	if err != nil || caseDistinctRecord.Values[0] != int64(0) {
		t.Fatalf("case-distinct label selector result=%#v err=%v, want zero visible rows", caseDistinctRecord, err)
	}
	expectForbidden("case-distinct property key must not inherit SET PROPERTY", `MATCH (n:Person) SET n.Email = 'case-distinct@example.test'`)
	if err := run(admin, "GRANT SET PROPERTY {Email} ON GRAPH gql NODES Person TO property_writer"); err != nil {
		t.Fatalf("grant case-distinct Email property: %v", err)
	}
	if err := run(admin, "REVOKE GRANT SET PROPERTY {email} ON GRAPH gql NODES Person FROM property_writer"); err != nil {
		t.Fatalf("revoke only lower-case email property grant: %v", err)
	}
	if err := run(writer, `MATCH (n:Person) SET n.Email = 'case-distinct@example.test'`); err != nil {
		t.Fatalf("case-distinct Email write after revoking email grant: %v", err)
	}
	expectForbidden("case-distinct revoke must preserve only the exact Email grant", `MATCH (n:Person) SET n.email = 'lower-case-denied@example.test'`)
	if err := run(admin, "GRANT SET PROPERTY {email} ON GRAPH gql NODES Person TO property_writer"); err != nil {
		t.Fatalf("restore lower-case email property grant: %v", err)
	}
	if err := run(admin, "GRANT TRAVERSE ON GRAPH gql NODES person TO property_writer"); err != nil {
		t.Fatalf("grant traversal for lower-case node write check: %v", err)
	}
	expectForbidden("case-distinct node label must not inherit SET PROPERTY", `MATCH (n:person) SET n.email = 'changed@example.test'`)
	if err := run(admin, "GRANT SET PROPERTY {since} ON GRAPH gql RELATIONSHIPS KNOWS TO property_writer"); err != nil {
		t.Fatalf("grant relationship SET PROPERTY for case check: %v", err)
	}
	if err := run(admin, "GRANT TRAVERSE ON GRAPH gql RELATIONSHIPS knows TO property_writer"); err != nil {
		t.Fatalf("grant traversal for lower-case relationship write check: %v", err)
	}
	expectForbidden("case-distinct relationship type must not inherit SET PROPERTY", `MATCH ()-[r:knows]->() SET r.since = 2022`)
	countInsertedEmail := func(email string) int64 {
		t.Helper()
		result, err := admin.Run("MATCH (n:Person {email: $email}) RETURN count(n)", map[string]any{"email": email})
		if err != nil {
			t.Fatalf("count INSERT privilege fixture %q: %v", email, err)
		}
		record, err := result.Single()
		if err != nil {
			t.Fatalf("read INSERT privilege count for %q: %v", email, err)
		}
		count, ok := record.Values[0].(int64)
		if !ok {
			t.Fatalf("INSERT privilege count has type %T, want int64", record.Values[0])
		}
		return count
	}
	insertPerson := func(email string) string {
		return fmt.Sprintf("CYPHER 25 INSERT (:Person {email: '%s'}) RETURN 1 AS inserted", email)
	}
	expectForbidden("Cypher 25 INSERT requires CREATE", insertPerson("insert-denied@example.test"))
	if count := countInsertedEmail("insert-denied@example.test"); count != 0 {
		t.Fatalf("denied INSERT created %d nodes, want 0", count)
	}
	if err := run(admin, "GRANT CREATE ON GRAPH gql NODES Person TO property_writer"); err != nil {
		t.Fatalf("grant CREATE for Cypher 25 INSERT: %v", err)
	}
	if err := run(admin, "REVOKE GRANT SET PROPERTY {email} ON GRAPH gql NODES Person FROM property_writer"); err != nil {
		t.Fatalf("revoke SET PROPERTY for Cypher 25 INSERT: %v", err)
	}
	expectForbidden("Cypher 25 INSERT requires SET PROPERTY for mapped keys", insertPerson("insert-property-denied@example.test"))
	if count := countInsertedEmail("insert-property-denied@example.test"); count != 0 {
		t.Fatalf("INSERT without SET PROPERTY created %d nodes, want 0", count)
	}
	if err := run(admin, "GRANT SET PROPERTY {email} ON GRAPH gql NODES Person TO property_writer"); err != nil {
		t.Fatalf("restore SET PROPERTY for Cypher 25 INSERT: %v", err)
	}
	if err := run(writer, insertPerson("insert-granted@example.test")); err != nil {
		t.Fatalf("Cypher 25 INSERT with matching CREATE and property grants: %v", err)
	}
	if count := countInsertedEmail("insert-granted@example.test"); count != 1 {
		t.Fatalf("granted INSERT created %d nodes, want 1", count)
	}
	if err := run(admin, "DENY CREATE ON GRAPH gql NODES Person TO property_writer"); err != nil {
		t.Fatalf("deny CREATE for Cypher 25 INSERT: %v", err)
	}
	expectForbidden("DENY CREATE blocks Cypher 25 INSERT", insertPerson("insert-denied-by-deny@example.test"))
	if count := countInsertedEmail("insert-denied-by-deny@example.test"); count != 0 {
		t.Fatalf("denied INSERT created %d nodes, want 0", count)
	}
	if err := run(admin, "REVOKE DENY CREATE ON GRAPH gql NODES Person FROM property_writer"); err != nil {
		t.Fatalf("revoke CREATE denial for Cypher 25 INSERT: %v", err)
	}
	if err := run(writer, insertPerson("insert-after-revoke@example.test")); err != nil {
		t.Fatalf("Cypher 25 INSERT after DENY revoke: %v", err)
	}
	if count := countInsertedEmail("insert-after-revoke@example.test"); count != 1 {
		t.Fatalf("INSERT after DENY revoke created %d nodes, want 1", count)
	}
	if err := run(admin, "REVOKE GRANT CREATE ON GRAPH gql NODES Person FROM property_writer"); err != nil {
		t.Fatalf("revoke INSERT CREATE fixture grant: %v", err)
	}
	if err := run(admin, `MATCH (n:Person) WHERE n.email IN [
		'insert-granted@example.test', 'insert-after-revoke@example.test'
	] DETACH DELETE n`); err != nil {
		t.Fatalf("clean up Cypher 25 INSERT privilege fixtures: %v", err)
	}
	const setEmail = "MATCH (n:Person) SET n.email = 'new@example.test' RETURN count(n) AS changed"
	const setName = "MATCH (n:Person) SET n.name = 'Grace' RETURN count(n) AS changed"
	if err := run(writer, setEmail); err != nil {
		t.Fatalf("SET PROPERTY email with matching grant: %v", err)
	}
	sameQueryWriteRead, err := writer.Run(
		"MATCH (n:Person) SET n.email = 'same-query@example.test' RETURN n.email",
		nil,
	)
	if err != nil {
		t.Fatalf("SET PROPERTY with unreadable same-query RETURN: %v", err)
	}
	sameQueryRows, err := sameQueryWriteRead.Collect()
	if err != nil || len(sameQueryRows) != 1 || sameQueryRows[0].Values[0] != "same-query@example.test" {
		t.Fatalf("same-query RETURN did not expose the authorized write: rows=%#v err=%v", sameQueryRows, err)
	}
	persistedWrite, err := admin.Run("MATCH (n:Person) RETURN n.email", nil)
	if err != nil {
		t.Fatalf("read property changed by restricted writer: %v", err)
	}
	persistedWriteRow, err := persistedWrite.Single()
	if err != nil || persistedWriteRow.Values[0] != "same-query@example.test" {
		t.Fatalf("unreadable same-query RETURN prevented the authorized write: row=%#v err=%v", persistedWriteRow, err)
	}
	if err := run(admin, "DENY READ {email} ON GRAPH gql NODES Person TO property_writer"); err != nil {
		t.Fatalf("DENY READ email: %v", err)
	}
	deniedReadWrite, err := writer.Run("MATCH (n:Person) SET n.email = 'masked-write@example.test' RETURN n.email", nil)
	if err != nil {
		t.Fatalf("SET PROPERTY with DENY READ and same-query RETURN: %v", err)
	}
	deniedReadRows, err := deniedReadWrite.Collect()
	if err != nil || len(deniedReadRows) != 1 || deniedReadRows[0].Values[0] != "masked-write@example.test" {
		t.Fatalf("DENY READ hid the writer's own same-query value: rows=%#v err=%v", deniedReadRows, err)
	}
	if err := run(admin, "REVOKE DENY READ {email} ON GRAPH gql NODES Person FROM property_writer"); err != nil {
		t.Fatalf("REVOKE DENY READ email: %v", err)
	}
	if err := run(admin, "MATCH (n:Person) SET n.email = 'same-query@example.test'"); err != nil {
		t.Fatalf("restore same-query property after DENY regression: %v", err)
	}
	const setDynamicProperty = "MATCH (n:Person) SET n[$property] = $value RETURN count(n) AS changed"
	expectForbiddenWithParams("dynamic SET PROPERTY outside the granted property selector", setDynamicProperty, map[string]any{
		"property": "private", "value": "must-not-write",
	})
	if err := runWithParams(writer, setDynamicProperty, map[string]any{
		"property": "email", "value": "dynamic@example.test",
	}); err != nil {
		t.Fatalf("dynamic SET PROPERTY with matching grant: %v", err)
	}
	const mergeProperties = "MATCH (n:Person) SET n += $props RETURN count(n) AS changed"
	if err := runWithParams(writer, mergeProperties, map[string]any{
		"props": map[string]any{"email": "merged@example.test"},
	}); err != nil {
		t.Fatalf("SET += parameter map with matching property grant: %v", err)
	}
	expectForbiddenWithParams("SET += parameter map containing an ungranted property", mergeProperties, map[string]any{
		"props": map[string]any{"email": "must-not-commit@example.test", "private": "secret"},
	})
	unchangedEmail, err := admin.Run("MATCH (n:Person {name: 'Ada'}) RETURN n.email", nil)
	if err != nil {
		t.Fatalf("read email after denied SET += parameter map: %v", err)
	}
	unchangedEmailRow, err := unchangedEmail.Single()
	if err != nil || unchangedEmailRow.Values[0] != "merged@example.test" {
		t.Fatalf("denied SET += parameter map partially changed email: row=%#v err=%v", unchangedEmailRow, err)
	}
	const mappedNewProperty = "mappedSetNewPropertyToken"
	newPropertyMap := map[string]any{"props": map[string]any{mappedNewProperty: "mapped-value"}}
	expectForbiddenWithParams("SET += new property key requires SET PROPERTY", mergeProperties, newPropertyMap)
	if err := run(admin, "GRANT SET PROPERTY {"+mappedNewProperty+"} ON GRAPH gql NODES Person TO property_writer"); err != nil {
		t.Fatalf("grant SET PROPERTY for mapped new token: %v", err)
	}
	expectForbiddenWithParams("SET += new property key also requires CREATE NEW PROPERTY NAME", mergeProperties, newPropertyMap)
	if err := run(admin, "GRANT CREATE NEW PROPERTY NAME ON DATABASE gql TO property_writer"); err != nil {
		t.Fatalf("grant CREATE NEW PROPERTY NAME for SET += map: %v", err)
	}
	expectForbiddenWithParams("exact SET PROPERTY selector does not apply before the mapped token exists", mergeProperties, newPropertyMap)
	if err := run(admin, "CALL db.createProperty('"+mappedNewProperty+"')"); err != nil {
		t.Fatalf("pre-create mapped property token: %v", err)
	}
	if err := runWithParams(writer, mergeProperties, newPropertyMap); err != nil {
		t.Fatalf("SET += new property key with graph and database grants: %v", err)
	}
	if err := run(admin, "REVOKE GRANT CREATE NEW PROPERTY NAME ON DATABASE gql FROM property_writer"); err != nil {
		t.Fatalf("revoke CREATE NEW PROPERTY NAME after SET += map test: %v", err)
	}
	const dynamicNewProperty = "dynamicSetNewPropertyToken"
	expectForbiddenWithParams("dynamic SET new key requires SET PROPERTY", setDynamicProperty, map[string]any{
		"property": dynamicNewProperty, "value": "dynamic-value",
	})
	if err := run(admin, "GRANT SET PROPERTY {"+dynamicNewProperty+"} ON GRAPH gql NODES Person TO property_writer"); err != nil {
		t.Fatalf("grant SET PROPERTY for dynamic new token: %v", err)
	}
	expectForbiddenWithParams("dynamic SET new key also requires CREATE NEW PROPERTY NAME", setDynamicProperty, map[string]any{
		"property": dynamicNewProperty, "value": "dynamic-value",
	})
	if err := run(admin, "GRANT CREATE NEW PROPERTY NAME ON DATABASE gql TO property_writer"); err != nil {
		t.Fatalf("grant CREATE NEW PROPERTY NAME for dynamic SET: %v", err)
	}
	expectForbiddenWithParams("exact SET PROPERTY selector does not apply before the dynamic token exists", setDynamicProperty, map[string]any{
		"property": dynamicNewProperty, "value": "dynamic-value",
	})
	if err := run(admin, "CALL db.createProperty('"+dynamicNewProperty+"')"); err != nil {
		t.Fatalf("pre-create dynamic property token: %v", err)
	}
	if err := runWithParams(writer, setDynamicProperty, map[string]any{
		"property": dynamicNewProperty, "value": "dynamic-value",
	}); err != nil {
		t.Fatalf("dynamic SET new key with graph and database grants: %v", err)
	}
	if err := run(admin, "REVOKE GRANT CREATE NEW PROPERTY NAME ON DATABASE gql FROM property_writer"); err != nil {
		t.Fatalf("revoke CREATE NEW PROPERTY NAME after dynamic SET test: %v", err)
	}
	expectForbidden("SET PROPERTY outside the granted property selector", setName)
	if err := run(admin, "GRANT SET PROPERTY {name} ON GRAPH gql NODES Person TO property_writer"); err != nil {
		t.Fatalf("grant SET PROPERTY name: %v", err)
	}
	if err := run(writer, setName); err != nil {
		t.Fatalf("SET PROPERTY name with matching grant: %v", err)
	}
	if err := run(admin, "DENY SET PROPERTY {name} ON GRAPH gql NODES Person TO property_writer"); err != nil {
		t.Fatalf("deny SET PROPERTY name: %v", err)
	}
	expectForbidden("DENY SET PROPERTY overrides matching grant", "MATCH (n:Person) SET n.name = 'Blocked' RETURN count(n) AS changed")
	expectForbidden("DENY SET PROPERTY is enforced inside FOREACH",
		"MATCH (n:Person) FOREACH (item IN [1] | SET n.name = 'Blocked') RETURN count(n) AS changed")
	nameAfterDeniedWrite, err := admin.Run("MATCH (n:Person) RETURN n.name", nil)
	if err != nil {
		t.Fatalf("read name after denied write: %v", err)
	}
	nameRecord, err := nameAfterDeniedWrite.Single()
	if err != nil || nameRecord.Values[0] != "Grace" {
		t.Fatalf("DENY SET PROPERTY mutated the node: record=%#v err=%v", nameRecord, err)
	}
	if err := run(admin, "REVOKE DENY SET PROPERTY {name} ON GRAPH gql NODES Person FROM property_writer"); err != nil {
		t.Fatalf("revoke SET PROPERTY name denial: %v", err)
	}
	if err := run(writer, setName); err != nil {
		t.Fatalf("SET PROPERTY after DENY revoke: %v", err)
	}
	const removeEmail = "MATCH (n:Person) REMOVE n.email RETURN count(n) AS changed"
	if err := run(writer, removeEmail); err != nil {
		t.Fatalf("REMOVE PROPERTY with matching SET PROPERTY grant: %v", err)
	}
	if err := run(admin, "MATCH (n:Person) SET n.email = 'before-denied-remove'"); err != nil {
		t.Fatalf("restore email before DENY regression: %v", err)
	}
	if err := run(admin, "DENY SET PROPERTY {email} ON GRAPH gql NODES Person TO property_writer"); err != nil {
		t.Fatalf("deny SET PROPERTY email: %v", err)
	}
	expectForbidden("DENY SET PROPERTY blocks REMOVE PROPERTY", removeEmail)
	emailAfterDeniedRemove, err := admin.Run("MATCH (n:Person) RETURN n.email", nil)
	if err != nil {
		t.Fatalf("read email after denied removal: %v", err)
	}
	emailRecord, err := emailAfterDeniedRemove.Single()
	if err != nil || emailRecord.Values[0] != "before-denied-remove" {
		t.Fatalf("DENY SET PROPERTY mutated the email: record=%#v err=%v", emailRecord, err)
	}
	if err := run(admin, "REVOKE DENY SET PROPERTY {email} ON GRAPH gql NODES Person FROM property_writer"); err != nil {
		t.Fatalf("revoke SET PROPERTY email denial: %v", err)
	}
	if err := run(writer, removeEmail); err != nil {
		t.Fatalf("REMOVE PROPERTY after DENY revoke: %v", err)
	}
	result, err := admin.Run("MATCH (n:Person) RETURN n.name AS name, n.email AS email", nil)
	if err != nil {
		t.Fatalf("verify graph after scoped writes: %v", err)
	}
	rows, err := result.Collect()
	if err != nil || len(rows) != 1 || !reflect.DeepEqual(rows[0].Values, []any{"Grace", nil}) {
		t.Fatalf("scoped graph writes produced %#v, err=%v; want Grace with no email", rows, err)
	}

	const createPerson = "CREATE (:Person)"
	expectForbidden("CREATE without CREATE grant", createPerson)
	if err := run(admin, "GRANT CREATE ON GRAPH gql NODES Person TO property_writer"); err != nil {
		t.Fatalf("grant CREATE Person: %v", err)
	}
	if err := run(admin, "DENY CREATE ON GRAPH gql NODES Person TO property_writer"); err != nil {
		t.Fatalf("deny CREATE Person: %v", err)
	}
	expectForbidden("DENY CREATE overrides matching grant", createPerson)
	if err := run(admin, "REVOKE DENY CREATE ON GRAPH gql NODES Person FROM property_writer"); err != nil {
		t.Fatalf("revoke CREATE Person denial: %v", err)
	}
	if err := run(writer, createPerson); err != nil {
		t.Fatalf("CREATE Person after DENY revoke: %v", err)
	}
	const freshScopedLabel = "CREATE (:FreshScopedToken)"
	if err := run(admin, "GRANT CREATE NEW NODE LABEL ON DATABASE gql TO property_writer"); err != nil {
		t.Fatalf("grant CREATE NEW NODE LABEL for fresh scoped token: %v", err)
	}
	if err := run(admin, "GRANT CREATE ON GRAPH gql NODES FreshScopedToken TO property_writer"); err != nil {
		t.Fatalf("grant label-scoped CREATE for fresh token: %v", err)
	}
	expectForbidden("fresh token requires wildcard CREATE in addition to scoped CREATE", freshScopedLabel)
	if err := run(admin, "GRANT CREATE ON GRAPH gql NODES * TO property_writer"); err != nil {
		t.Fatalf("grant wildcard CREATE for fresh token: %v", err)
	}
	if err := run(writer, freshScopedLabel); err != nil {
		t.Fatalf("CREATE fresh token with wildcard graph and database grants: %v", err)
	}
	if err := run(admin, "REVOKE GRANT CREATE ON GRAPH gql NODES * FROM property_writer"); err != nil {
		t.Fatalf("revoke wildcard CREATE after fresh-token test: %v", err)
	}
	if err := run(admin, "REVOKE GRANT CREATE NEW NODE LABEL ON DATABASE gql FROM property_writer"); err != nil {
		t.Fatalf("revoke CREATE NEW NODE LABEL after fresh-token test: %v", err)
	}
	const createNewLabel = "CREATE (n:NewTokenLabel) RETURN count(n) AS created"
	if err := run(admin, "GRANT CREATE ON GRAPH gql NODES * TO property_writer"); err != nil {
		t.Fatalf("grant wildcard CREATE for new label: %v", err)
	}
	expectForbidden("new label token requires a database privilege", createNewLabel)
	if err := run(admin, "GRANT CREATE NEW NODE LABEL ON DATABASE gql TO property_writer"); err != nil {
		t.Fatalf("grant CREATE NEW NODE LABEL: %v", err)
	}
	if err := run(writer, createNewLabel); err != nil {
		t.Fatalf("CREATE with graph and new-label privileges: %v", err)
	}
	if err := run(admin, "REVOKE GRANT CREATE ON GRAPH gql NODES * FROM property_writer"); err != nil {
		t.Fatalf("revoke wildcard CREATE before transactional token test: %v", err)
	}
	if err := run(admin, "REVOKE GRANT CREATE NEW NODE LABEL ON DATABASE gql FROM property_writer"); err != nil {
		t.Fatalf("revoke CREATE NEW NODE LABEL before transactional token test: %v", err)
	}
	const transactionalNewLabel = `UNWIND [1, 2] AS item CALL (item) {
		CREATE (:TransactionalNewLabel) RETURN item AS created
	} IN TRANSACTIONS OF 1 ROW RETURN created ORDER BY created`
	expectForbidden("transactional CREATE new label requires graph CREATE", transactionalNewLabel)
	if err := run(admin, "GRANT CREATE ON GRAPH gql NODES * TO property_writer"); err != nil {
		t.Fatalf("grant transactional CREATE on a new label: %v", err)
	}
	expectForbidden("transactional CREATE new label still requires its database token grant", transactionalNewLabel)
	if err := run(admin, "GRANT CREATE NEW NODE LABEL ON DATABASE gql TO property_writer"); err != nil {
		t.Fatalf("regrant CREATE NEW NODE LABEL for transactional test: %v", err)
	}
	if err := run(writer, transactionalNewLabel); err != nil {
		t.Fatalf("transactional CREATE with graph and new-label grants: %v", err)
	}
	transactionalNewLabelCount, err := admin.Run("MATCH (n:TransactionalNewLabel) RETURN count(n)", nil)
	if err != nil {
		t.Fatalf("read transactional new-label count: %v", err)
	}
	transactionalNewLabelRecord, err := transactionalNewLabelCount.Single()
	if err != nil || transactionalNewLabelRecord.Values[0] != int64(2) {
		t.Fatalf("transactional new-label node count = %#v, err=%v; want 2", transactionalNewLabelRecord, err)
	}
	if err := run(admin, "DENY CREATE ON GRAPH gql NODES TransactionalNewLabel TO property_writer"); err != nil {
		t.Fatalf("deny transactional CREATE on the new label: %v", err)
	}
	expectForbidden("DENY CREATE blocks transactional new-label batches", transactionalNewLabel)
	transactionalNewLabelCount, err = admin.Run("MATCH (n:TransactionalNewLabel) RETURN count(n)", nil)
	if err != nil {
		t.Fatalf("read transactional new-label count after DENY: %v", err)
	}
	transactionalNewLabelRecord, err = transactionalNewLabelCount.Single()
	if err != nil || transactionalNewLabelRecord.Values[0] != int64(2) {
		t.Fatalf("denied transactional CREATE changed new-label node count: %#v, err=%v", transactionalNewLabelRecord, err)
	}
	if err := run(admin, "REVOKE DENY CREATE ON GRAPH gql NODES TransactionalNewLabel FROM property_writer"); err != nil {
		t.Fatalf("revoke transactional new-label CREATE denial: %v", err)
	}
	if err := run(writer, transactionalNewLabel); err != nil {
		t.Fatalf("transactional CREATE after DENY revoke: %v", err)
	}
	const createWithNewProperty = "CREATE (n:Person {NewPropertyToken: 'x'}) RETURN count(n) AS created"
	expectForbidden("CREATE property map requires SET PROPERTY", createWithNewProperty)
	if err := run(admin, "GRANT SET PROPERTY {NewPropertyToken} ON GRAPH gql NODES Person TO property_writer"); err != nil {
		t.Fatalf("grant SET PROPERTY for a new property token: %v", err)
	}
	expectForbidden("new property token requires a database privilege", createWithNewProperty)
	if err := run(admin, "GRANT CREATE NEW PROPERTY NAME ON DATABASE gql TO property_writer"); err != nil {
		t.Fatalf("grant CREATE NEW PROPERTY NAME: %v", err)
	}
	expectForbidden("exact SET PROPERTY selector does not apply before its property token exists", createWithNewProperty)
	if err := run(admin, "CALL db.createProperty('NewPropertyToken')"); err != nil {
		t.Fatalf("pre-create property token before applying its exact selector: %v", err)
	}
	if err := run(writer, createWithNewProperty); err != nil {
		t.Fatalf("CREATE with graph, property, and new-property privileges: %v", err)
	}
	const wildcardNewProperty = "CREATE (n:Person {WildcardNewPropertyToken: 'x'}) RETURN count(n) AS created"
	if err := run(admin, "GRANT SET PROPERTY {*} ON GRAPH gql NODES Person TO property_writer"); err != nil {
		t.Fatalf("grant wildcard SET PROPERTY for a new property token: %v", err)
	}
	if err := run(writer, wildcardNewProperty); err != nil {
		t.Fatalf("CREATE with wildcard graph and new-property privileges: %v", err)
	}
	if err := run(admin, "MATCH (n:Person {NewPropertyToken: 'x'}) DELETE n"); err != nil {
		t.Fatalf("cleanup new-property token regression node: %v", err)
	}
	if err := run(admin, "MATCH (n:Person {WildcardNewPropertyToken: 'x'}) DELETE n"); err != nil {
		t.Fatalf("cleanup wildcard new-property token regression node: %v", err)
	}
	if err := run(admin, "GRANT TRAVERSE ON GRAPH gql NODES Disposable TO property_writer"); err != nil {
		t.Fatalf("grant TRAVERSE Disposable: %v", err)
	}
	const deleteDisposable = "MATCH (n:Disposable) DELETE n"
	expectForbidden("DELETE without DELETE grant", deleteDisposable)
	if err := run(admin, "GRANT DELETE ON GRAPH gql NODES Disposable TO property_writer"); err != nil {
		t.Fatalf("grant DELETE Disposable: %v", err)
	}
	if err := run(admin, "DENY DELETE ON GRAPH gql NODES Disposable TO property_writer"); err != nil {
		t.Fatalf("deny DELETE Disposable: %v", err)
	}
	expectForbidden("DENY DELETE overrides matching grant", deleteDisposable)
	if err := run(admin, "REVOKE DENY DELETE ON GRAPH gql NODES Disposable FROM property_writer"); err != nil {
		t.Fatalf("revoke DELETE Disposable denial: %v", err)
	}
	if err := run(writer, deleteDisposable); err != nil {
		t.Fatalf("DELETE Disposable after DENY revoke: %v", err)
	}
	const setLabel = "MATCH (n:Person) SET n:Existing RETURN count(n) AS changed"
	if err := run(admin, "CALL db.createLabel('Existing')"); err != nil {
		t.Fatalf("seed SET LABEL token before checking its exact selector: %v", err)
	}
	if err := run(admin, "GRANT SET LABEL OTHERLABEL ON GRAPH gql NODES Person TO property_writer"); err != nil {
		t.Fatalf("grant SET LABEL for another label: %v", err)
	}
	expectForbidden("SET LABEL outside the granted label selector", setLabel)
	if err := run(admin, "GRANT SET LABEL Existing ON GRAPH gql NODES Person TO property_writer"); err != nil {
		t.Fatalf("grant SET LABEL Existing: %v", err)
	}
	if err := run(admin, "MATCH (n:Person) SET n:existing REMOVE n:existing"); err != nil {
		t.Fatalf("seed case-distinct SET LABEL token: %v", err)
	}
	expectForbidden("case-distinct label must not inherit SET LABEL", "MATCH (n:Person) SET n:existing")
	if err := run(writer, setLabel); err != nil {
		t.Fatalf("SET LABEL Existing with matching grant: %v", err)
	}
	const removeLabel = "MATCH (n:Person) REMOVE n:Existing RETURN count(n) AS changed"
	expectForbidden("REMOVE LABEL without its own action grant", removeLabel)
	if err := run(admin, "GRANT REMOVE LABEL Existing ON GRAPH gql NODES Person TO property_writer"); err != nil {
		t.Fatalf("grant REMOVE LABEL Existing: %v", err)
	}
	if err := run(writer, removeLabel); err != nil {
		t.Fatalf("REMOVE LABEL Existing with matching grant: %v", err)
	}
	const transactionalLabel = "TransactionalLabel"
	if err := run(admin, "CALL db.createLabel('TransactionalLabel')"); err != nil {
		t.Fatalf("seed transactional label token: %v", err)
	}
	if err := run(admin, "GRANT READ {name} ON GRAPH gql NODES Person TO property_writer"); err != nil {
		t.Fatalf("grant read for transactional label selector: %v", err)
	}
	if err := run(admin, "GRANT TRAVERSE ON GRAPH gql NODES TransactionalLabel TO property_writer"); err != nil {
		t.Fatalf("grant traverse for transactional label selector: %v", err)
	}
	const transactionalSetLabel = `UNWIND [1] AS item CALL (item) {
		MATCH (n:Person {name: 'Grace'}) SET n:TransactionalLabel RETURN n.name AS name
	} IN TRANSACTIONS OF 1 ROW RETURN name`
	expectForbidden("transactional SET LABEL without its action grant", transactionalSetLabel)
	readTransactionalLabelCount := func() int64 {
		t.Helper()
		result, err := admin.Run("MATCH (n:Person:TransactionalLabel) RETURN count(n)", nil)
		if err != nil {
			t.Fatalf("read transactional label count: %v", err)
		}
		record, err := result.Single()
		if err != nil {
			t.Fatalf("consume transactional label count: %v", err)
		}
		count, ok := record.Values[0].(int64)
		if !ok {
			t.Fatalf("transactional label count type = %T, value %#v", record.Values[0], record.Values[0])
		}
		return count
	}
	if count := readTransactionalLabelCount(); count != 0 {
		t.Fatalf("denied transactional SET LABEL changed %d nodes", count)
	}
	if err := run(admin, "GRANT SET LABEL TransactionalLabel ON GRAPH gql NODES Person TO property_writer"); err != nil {
		t.Fatalf("grant transactional SET LABEL: %v", err)
	}
	if err := run(writer, transactionalSetLabel); err != nil {
		t.Fatalf("transactional SET LABEL with matching grant: %v", err)
	}
	if count := readTransactionalLabelCount(); count != 1 {
		t.Fatalf("granted transactional SET LABEL changed %d nodes; want 1", count)
	}
	if err := run(admin, "DENY SET LABEL TransactionalLabel ON GRAPH gql NODES Person TO property_writer"); err != nil {
		t.Fatalf("deny transactional SET LABEL: %v", err)
	}
	if err := run(admin, "MATCH (n:Person) REMOVE n:TransactionalLabel"); err != nil {
		t.Fatalf("clear label before transactional SET LABEL DENY check: %v", err)
	}
	expectForbidden("DENY SET LABEL blocks transactional batches", transactionalSetLabel)
	if count := readTransactionalLabelCount(); count != 0 {
		t.Fatalf("denied transactional SET LABEL mutated %d nodes", count)
	}
	if err := run(admin, "REVOKE DENY SET LABEL TransactionalLabel ON GRAPH gql NODES Person FROM property_writer"); err != nil {
		t.Fatalf("revoke transactional SET LABEL denial: %v", err)
	}
	if err := run(writer, transactionalSetLabel); err != nil {
		t.Fatalf("transactional SET LABEL after DENY revoke: %v", err)
	}
	if count := readTransactionalLabelCount(); count != 1 {
		t.Fatalf("transactional SET LABEL after DENY revoke changed %d nodes; want 1", count)
	}
	const transactionalRemoveLabel = `UNWIND [1] AS item CALL (item) {
		MATCH (n:Person {name: 'Grace'}) REMOVE n:TransactionalLabel RETURN n.name AS name
	} IN TRANSACTIONS OF 1 ROW RETURN name`
	expectForbidden("transactional REMOVE LABEL requires its own action grant", transactionalRemoveLabel)
	if count := readTransactionalLabelCount(); count != 1 {
		t.Fatalf("denied transactional REMOVE LABEL changed %d nodes; want 1", count)
	}
	if err := run(admin, "GRANT REMOVE LABEL TransactionalLabel ON GRAPH gql NODES Person TO property_writer"); err != nil {
		t.Fatalf("grant transactional REMOVE LABEL: %v", err)
	}
	if err := run(writer, transactionalRemoveLabel); err != nil {
		t.Fatalf("transactional REMOVE LABEL with matching grant: %v", err)
	}
	if count := readTransactionalLabelCount(); count != 0 {
		t.Fatalf("granted transactional REMOVE LABEL left %d nodes labeled; want 0", count)
	}
	if err := run(admin, "MATCH (n:Person {name: 'Grace'}) SET n:TransactionalLabel"); err != nil {
		t.Fatalf("restore transactional label before DENY check: %v", err)
	}
	if err := run(admin, "DENY REMOVE LABEL TransactionalLabel ON GRAPH gql NODES Person TO property_writer"); err != nil {
		t.Fatalf("deny transactional REMOVE LABEL: %v", err)
	}
	expectForbidden("DENY REMOVE LABEL blocks transactional batches", transactionalRemoveLabel)
	if count := readTransactionalLabelCount(); count != 1 {
		t.Fatalf("denied transactional REMOVE LABEL changed %d nodes; want 1", count)
	}
	if err := run(admin, "REVOKE DENY REMOVE LABEL TransactionalLabel ON GRAPH gql NODES Person FROM property_writer"); err != nil {
		t.Fatalf("revoke transactional REMOVE LABEL denial: %v", err)
	}
	if err := run(writer, transactionalRemoveLabel); err != nil {
		t.Fatalf("transactional REMOVE LABEL after DENY revoke: %v", err)
	}
	if count := readTransactionalLabelCount(); count != 0 {
		t.Fatalf("transactional REMOVE LABEL after DENY revoke left %d nodes labeled; want 0", count)
	}
	const setDynamicLabel = "MATCH (n:Person) SET n:$(toUpper($label)) RETURN count(n) AS changed"
	expectForbiddenWithParams("dynamic SET LABEL outside the granted selector", setDynamicLabel, map[string]any{"label": "private"})
	if err := runWithParams(writer, setDynamicLabel, map[string]any{"label": "otherlabel"}); err != nil {
		t.Fatalf("dynamic SET LABEL with matching normalized grant: %v", err)
	}
	verifiedDynamicLabel, err := admin.Run("MATCH (n:Person:OTHERLABEL) RETURN count(n) AS count", nil)
	if err != nil {
		t.Fatalf("verify dynamic label write: %v", err)
	}
	dynamicRows, err := verifiedDynamicLabel.Collect()
	if err != nil || len(dynamicRows) != 1 || dynamicRows[0].Values[0] != int64(2) {
		var values [][]any
		for _, row := range dynamicRows {
			values = append(values, row.Values)
		}
		t.Fatalf("dynamic label write produced %#v, err=%v; want both Person nodes labeled OTHERLABEL", values, err)
	}

	const setRelationshipSince = "MATCH (a:Person)-[r:KNOWS]->(a) SET r.since = 2021 RETURN count(r) AS changed"
	if err := run(admin, "GRANT TRAVERSE ON GRAPH gql RELATIONSHIPS LIKES TO property_writer"); err != nil {
		t.Fatalf("grant TRAVERSE for another relationship type: %v", err)
	}
	if err := run(admin, "GRANT SET PROPERTY {since} ON GRAPH gql RELATIONSHIPS KNOWS TO property_writer"); err != nil {
		t.Fatalf("grant SET PROPERTY for KNOWS.since: %v", err)
	}
	expectForbidden("relationship write with wrong TRAVERSE type", setRelationshipSince)
	if err := run(admin, "GRANT TRAVERSE ON GRAPH gql RELATIONSHIPS KNOWS TO property_writer"); err != nil {
		t.Fatalf("grant TRAVERSE KNOWS: %v", err)
	}
	if err := run(writer, setRelationshipSince); err != nil {
		t.Fatalf("SET KNOWS.since with matching relationship grants: %v", err)
	}
	if err := run(admin, "REVOKE GRANT TRAVERSE ON GRAPH gql RELATIONSHIPS knows FROM property_writer"); err != nil {
		t.Fatalf("revoke case-distinct relationship traversal: %v", err)
	}
	if err := run(writer, setRelationshipSince); err != nil {
		t.Fatalf("case-distinct revoke removed exact KNOWS traversal grant: %v", err)
	}
	const setDynamicRelationshipProperty = "MATCH (a:Person)-[r:KNOWS]->(a) SET r[$property] = $value RETURN count(r) AS changed"
	expectForbiddenWithParams("dynamic relationship SET PROPERTY outside the granted selector", setDynamicRelationshipProperty, map[string]any{
		"property": "private", "value": int64(1),
	})
	if err := runWithParams(writer, setDynamicRelationshipProperty, map[string]any{
		"property": "since", "value": int64(2022),
	}); err != nil {
		t.Fatalf("dynamic SET KNOWS.since with matching relationship grant: %v", err)
	}
	const setRelationshipSecret = "MATCH (a:Person)-[r:KNOWS]->(a) SET r.secret = 'changed' RETURN count(r) AS changed"
	expectForbidden("relationship SET PROPERTY outside the granted property selector", setRelationshipSecret)
	if err := run(admin, "GRANT SET PROPERTY {secret} ON GRAPH gql RELATIONSHIPS KNOWS TO property_writer"); err != nil {
		t.Fatalf("grant SET PROPERTY KNOWS.secret: %v", err)
	}
	if err := run(writer, setRelationshipSecret); err != nil {
		t.Fatalf("SET KNOWS.secret with matching property grant: %v", err)
	}
	const removeRelationshipSecret = "MATCH (a:Person)-[r:KNOWS]->(a) REMOVE r.secret RETURN count(r) AS changed"
	if err := run(writer, removeRelationshipSecret); err != nil {
		t.Fatalf("REMOVE KNOWS.secret with matching SET PROPERTY grant: %v", err)
	}
	if err := run(admin, "MATCH (:Person)-[r:KNOWS]->(:Person) SET r.secret = 'before-denied-remove'"); err != nil {
		t.Fatalf("restore relationship secret before DENY regression: %v", err)
	}
	if err := run(admin, "DENY SET PROPERTY {secret} ON GRAPH gql RELATIONSHIPS KNOWS TO property_writer"); err != nil {
		t.Fatalf("deny SET PROPERTY KNOWS.secret: %v", err)
	}
	expectForbidden("DENY SET PROPERTY blocks relationship REMOVE PROPERTY", removeRelationshipSecret)
	secretAfterDeniedRemove, err := admin.Run("MATCH (:Person)-[r:KNOWS]->(:Person) RETURN r.secret", nil)
	if err != nil {
		t.Fatalf("read relationship secret after denied removal: %v", err)
	}
	secretRecord, err := secretAfterDeniedRemove.Single()
	if err != nil || secretRecord.Values[0] != "before-denied-remove" {
		t.Fatalf("DENY SET PROPERTY mutated the relationship secret: record=%#v err=%v", secretRecord, err)
	}
	if err := run(admin, "REVOKE DENY SET PROPERTY {secret} ON GRAPH gql RELATIONSHIPS KNOWS FROM property_writer"); err != nil {
		t.Fatalf("revoke SET PROPERTY KNOWS.secret denial: %v", err)
	}
	if err := run(writer, removeRelationshipSecret); err != nil {
		t.Fatalf("REMOVE KNOWS.secret after DENY revoke: %v", err)
	}
	relationshipState, err := admin.Run("MATCH (:Person)-[r:KNOWS]->(:Person) RETURN r.since AS since, r.secret AS secret", nil)
	if err != nil {
		t.Fatalf("verify relationship-scoped property writes: %v", err)
	}
	relationshipRows, err := relationshipState.Collect()
	if err != nil || len(relationshipRows) != 1 || !reflect.DeepEqual(relationshipRows[0].Values, []any{int64(2022), nil}) {
		var values [][]any
		for _, row := range relationshipRows {
			values = append(values, row.Values)
		}
		t.Fatalf("relationship writes produced %#v, err=%v; want since=2022 and no secret", values, err)
	}
	const createLikes = "MATCH (n:Person) CREATE (n)-[:LIKES]->(n)"
	expectForbidden("relationship CREATE without CREATE grant", createLikes)
	if err := run(admin, "GRANT CREATE ON GRAPH gql RELATIONSHIPS LIKES TO property_writer"); err != nil {
		t.Fatalf("grant CREATE LIKES: %v", err)
	}
	expectForbidden("new relationship type requires a database privilege", createLikes)
	if err := run(admin, "GRANT CREATE NEW RELATIONSHIP TYPE ON DATABASE gql TO property_writer"); err != nil {
		t.Fatalf("grant CREATE NEW RELATIONSHIP TYPE: %v", err)
	}
	if err := run(writer, createLikes); err != nil {
		t.Fatalf("CREATE LIKES with graph and new-type privileges: %v", err)
	}
	if err := run(admin, "REVOKE GRANT CREATE NEW PROPERTY NAME ON DATABASE gql FROM property_writer"); err != nil {
		t.Fatalf("revoke property-token privilege before relationship CREATE test: %v", err)
	}
	const createLikesWithNewProperty = "MATCH (n:Person) CREATE (n)-[r:LIKES {NewRelationshipProperty: 'x'}]->(n) RETURN count(r) AS created"
	expectForbidden("relationship CREATE property map requires SET PROPERTY", createLikesWithNewProperty)
	if err := run(admin, "GRANT SET PROPERTY {*} ON GRAPH gql RELATIONSHIPS LIKES TO property_writer"); err != nil {
		t.Fatalf("grant SET PROPERTY for LIKES relationship map: %v", err)
	}
	expectForbidden("new relationship property token requires a database privilege", createLikesWithNewProperty)
	if err := run(admin, "GRANT CREATE NEW PROPERTY NAME ON DATABASE gql TO property_writer"); err != nil {
		t.Fatalf("grant new relationship property token: %v", err)
	}
	if err := run(writer, createLikesWithNewProperty); err != nil {
		t.Fatalf("CREATE LIKES with graph, property, and token grants: %v", err)
	}
	if err := run(admin, "MATCH (:Person)-[r:LIKES {NewRelationshipProperty: 'x'}]->(:Person) DELETE r"); err != nil {
		t.Fatalf("cleanup relationship property-token regression: %v", err)
	}
	const mergeWithNewProperty = "MERGE (n:Person {MergePropertyToken: 'merge'}) RETURN count(n) AS merged"
	for _, grant := range []string{
		"GRANT READ {MergePropertyToken} ON GRAPH gql NODES Person TO property_writer",
		"GRANT SET PROPERTY {MergePropertyToken} ON GRAPH gql NODES Person TO property_writer",
	} {
		if err := run(admin, grant); err != nil {
			t.Fatalf("grant MERGE property selector (%s): %v", grant, err)
		}
	}
	if err := run(admin, "REVOKE GRANT CREATE NEW PROPERTY NAME ON DATABASE gql FROM property_writer"); err != nil {
		t.Fatalf("revoke new-property token privilege before MERGE: %v", err)
	}
	expectForbidden("MERGE property map requires new-property token privilege", mergeWithNewProperty)
	mergeBeforeGrant, err := admin.Run("MATCH (n:Person {MergePropertyToken: 'merge'}) RETURN count(n)", nil)
	if err != nil {
		t.Fatalf("verify denied MERGE did not write: %v", err)
	}
	mergeBeforeRecord, err := mergeBeforeGrant.Single()
	if err != nil || mergeBeforeRecord.Values[0] != int64(0) {
		t.Fatalf("denied MERGE left data behind: row=%#v err=%v", mergeBeforeRecord, err)
	}
	if err := run(admin, "GRANT CREATE NEW PROPERTY NAME ON DATABASE gql TO property_writer"); err != nil {
		t.Fatalf("grant new-property token privilege for MERGE: %v", err)
	}
	if err := run(writer, mergeWithNewProperty); err != nil {
		t.Fatalf("MERGE property map with graph and token privileges: %v", err)
	}
	if err := run(admin, "MATCH (n:Person {MergePropertyToken: 'merge'}) DELETE n"); err != nil {
		t.Fatalf("cleanup MERGE property-token regression: %v", err)
	}
	const transactionalMerge = `UNWIND ['tx-merge-1', 'tx-merge-2'] AS item CALL (item) {
		MERGE (n:Person {email: item}) RETURN n.email AS email
	} IN TRANSACTIONS OF 1 ROW RETURN email ORDER BY email`
	expectForbidden("transactional MERGE requires READ and CREATE privileges", transactionalMerge)
	for _, grant := range []string{
		"GRANT READ {email} ON GRAPH gql NODES Person TO property_writer",
		"GRANT CREATE ON GRAPH gql NODES Person TO property_writer",
	} {
		if err := run(admin, grant); err != nil {
			t.Fatalf("grant transactional MERGE privilege (%s): %v", grant, err)
		}
	}
	if err := run(writer, transactionalMerge); err != nil {
		t.Fatalf("transactional MERGE with matching graph/property grants: %v", err)
	}
	const transactionalMergeCount = "MATCH (n:Person) WHERE n.email IN ['tx-merge-1', 'tx-merge-2'] RETURN count(n) AS count"
	readTransactionalMergeCount := func() int64 {
		t.Helper()
		result, err := admin.Run(transactionalMergeCount, nil)
		if err != nil {
			t.Fatalf("read transactional MERGE result: %v", err)
		}
		record, err := result.Single()
		if err != nil {
			t.Fatalf("read transactional MERGE count: %v", err)
		}
		count, ok := record.Values[0].(int64)
		if !ok {
			t.Fatalf("transactional MERGE count has type %T, want int64", record.Values[0])
		}
		return count
	}
	if count := readTransactionalMergeCount(); count != 2 {
		t.Fatalf("granted transactional MERGE created %d rows, want 2", count)
	}
	const deniedTransactionalMerge = `UNWIND ['tx-denied-1', 'tx-denied-2'] AS item CALL (item) {
		MERGE (n:Person {email: item}) RETURN n.email AS email
	} IN TRANSACTIONS OF 1 ROW RETURN email ORDER BY email`
	if err := run(admin, "DENY CREATE ON GRAPH gql NODES Person TO property_writer"); err != nil {
		t.Fatalf("deny transactional MERGE CREATE: %v", err)
	}
	expectForbidden("DENY CREATE blocks transactional MERGE batches", deniedTransactionalMerge)
	if count := readTransactionalMergeCount(); count != 2 {
		t.Fatalf("denied transactional MERGE changed row count to %d, want 2", count)
	}
	deniedRows, err := admin.Run("MATCH (n:Person) WHERE n.email IN ['tx-denied-1', 'tx-denied-2'] RETURN count(n)", nil)
	if err != nil {
		t.Fatalf("verify denied transactional MERGE created no rows: %v", err)
	}
	deniedRecord, err := deniedRows.Single()
	if err != nil || deniedRecord.Values[0] != int64(0) {
		t.Fatalf("denied transactional MERGE left rows: record=%#v err=%v", deniedRecord, err)
	}
	if err := run(admin, "REVOKE DENY CREATE ON GRAPH gql NODES Person FROM property_writer"); err != nil {
		t.Fatalf("revoke transactional MERGE CREATE denial: %v", err)
	}
	if err := run(writer, deniedTransactionalMerge); err != nil {
		t.Fatalf("transactional MERGE after DENY revoke: %v", err)
	}
	if count := readTransactionalMergeCount(); count != 2 {
		t.Fatalf("transactional MERGE after revoke changed original row count to %d, want 2", count)
	}
	deniedRows, err = admin.Run("MATCH (n:Person) WHERE n.email IN ['tx-denied-1', 'tx-denied-2'] RETURN count(n)", nil)
	if err != nil {
		t.Fatalf("verify transactional MERGE after revoke: %v", err)
	}
	deniedRecord, err = deniedRows.Single()
	if err != nil || deniedRecord.Values[0] != int64(2) {
		t.Fatalf("transactional MERGE after revoke created unexpected rows: record=%#v err=%v", deniedRecord, err)
	}
	for _, grant := range []string{
		"GRANT READ {name} ON GRAPH gql NODES Person TO property_writer",
		"GRANT READ {since} ON GRAPH gql RELATIONSHIPS KNOWS TO property_writer",
	} {
		if err := run(admin, grant); err != nil {
			t.Fatalf("grant relationship MERGE match access (%s): %v", grant, err)
		}
	}
	adaRows, err := admin.Run("MATCH (n:Person {name: 'Grace'}) RETURN count(n)", nil)
	if err != nil {
		t.Fatalf("verify relationship MERGE endpoint fixture: %v", err)
	}
	adaRecord, err := adaRows.Single()
	if err != nil || adaRecord.Values[0] != int64(1) {
		t.Fatalf("relationship MERGE endpoint fixture missing: record=%#v err=%v", adaRecord, err)
	}
	const mergeKnows2027 = `MATCH (n:Person {name: 'Grace'})
		MERGE (n)-[r:KNOWS {since: 2027}]->(n) RETURN r.since AS since`
	expectForbidden("relationship MERGE requires CREATE on the relationship type", mergeKnows2027)
	if err := run(admin, "GRANT CREATE ON GRAPH gql RELATIONSHIPS KNOWS TO property_writer"); err != nil {
		t.Fatalf("grant CREATE KNOWS for relationship MERGE: %v", err)
	}
	mergeResult, err := writer.Run(mergeKnows2027, nil)
	if err != nil {
		t.Fatalf("relationship MERGE with scoped relationship grants: %v", err)
	}
	mergeRows, err := mergeResult.Collect()
	if err != nil || len(mergeRows) != 1 || mergeRows[0].Values[0] != int64(2027) {
		t.Fatalf("relationship MERGE returned rows %#v, err=%v; want since=2027", mergeRows, err)
	}
	readAllKnowsSince := func() []any {
		t.Helper()
		result, err := admin.Run("MATCH ()-[r:KNOWS]->() RETURN r.since ORDER BY r.since", nil)
		if err != nil {
			t.Fatalf("read all KNOWS relationship properties: %v", err)
		}
		rows, err := result.Collect()
		if err != nil {
			t.Fatalf("collect KNOWS relationship properties: %v", err)
		}
		values := make([]any, len(rows))
		for index, row := range rows {
			values[index] = row.Values[0]
		}
		return values
	}
	readMergedKnowsCount := func() int64 {
		t.Helper()
		var count int64
		for _, value := range readAllKnowsSince() {
			if value == int64(2027) || value == int64(2028) || value == int64(2029) {
				count++
			}
		}
		return count
	}
	if count := readMergedKnowsCount(); count != 1 {
		t.Fatalf("scoped relationship MERGE created %d target edges, want 1", count)
	}
	if err := run(admin, "DENY SET PROPERTY {since} ON GRAPH gql RELATIONSHIPS KNOWS TO property_writer"); err != nil {
		t.Fatalf("deny SET PROPERTY KNOWS.since for relationship MERGE: %v", err)
	}
	const mergeKnows2028 = `MATCH (n:Person {name: 'Grace'})
		MERGE (n)-[r:KNOWS {since: 2028}]->(n) RETURN r.since AS since`
	expectForbidden("DENY SET PROPERTY blocks relationship MERGE", mergeKnows2028)
	if count := readMergedKnowsCount(); count != 1 {
		t.Fatalf("denied relationship property MERGE changed target edge count to %d, want 1", count)
	}
	if err := run(admin, "REVOKE DENY SET PROPERTY {since} ON GRAPH gql RELATIONSHIPS KNOWS FROM property_writer"); err != nil {
		t.Fatalf("revoke SET PROPERTY KNOWS.since denial: %v", err)
	}
	if err := run(writer, mergeKnows2028); err != nil {
		t.Fatalf("relationship MERGE after SET PROPERTY DENY revoke: %v", err)
	}
	if count := readMergedKnowsCount(); count != 2 {
		t.Fatalf("relationship MERGE after property-deny revoke created %d target edges, want 2", count)
	}
	if err := run(admin, "DENY CREATE ON GRAPH gql RELATIONSHIPS KNOWS TO property_writer"); err != nil {
		t.Fatalf("deny CREATE KNOWS for relationship MERGE: %v", err)
	}
	const mergeKnows2029 = `MATCH (n:Person {name: 'Grace'})
		MERGE (n)-[r:KNOWS {since: 2029}]->(n) RETURN r.since AS since`
	expectForbidden("DENY CREATE blocks relationship MERGE", mergeKnows2029)
	if count := readMergedKnowsCount(); count != 2 {
		t.Fatalf("denied relationship CREATE MERGE changed target edge count to %d, want 2", count)
	}
	if err := run(admin, "REVOKE DENY CREATE ON GRAPH gql RELATIONSHIPS KNOWS FROM property_writer"); err != nil {
		t.Fatalf("revoke CREATE KNOWS denial: %v", err)
	}
	if err := run(writer, mergeKnows2029); err != nil {
		t.Fatalf("relationship MERGE after DENY revoke: %v", err)
	}
	if count := readMergedKnowsCount(); count != 3 {
		t.Fatalf("relationship MERGE after revoke created %d target edges, want 3; all KNOWS since values=%#v", count, readAllKnowsSince())
	}
	if err := run(admin, "REVOKE GRANT CREATE ON GRAPH gql RELATIONSHIPS KNOWS FROM property_writer"); err != nil {
		t.Fatalf("revoke CREATE KNOWS after relationship MERGE regressions: %v", err)
	}
	if err := run(admin, "REVOKE GRANT CREATE ON GRAPH gql NODES * FROM property_writer"); err != nil {
		t.Fatalf("revoke wildcard CREATE before conditional authorization: %v", err)
	}
	if err := run(admin, "REVOKE GRANT CREATE NEW NODE LABEL ON DATABASE gql FROM property_writer"); err != nil {
		t.Fatalf("revoke CREATE NEW NODE LABEL before conditional authorization: %v", err)
	}
	const unselectedFunctionCall = `CYPHER 25 WHEN true THEN {
		RETURN 'selected' AS result
	} ELSE {
		RETURN app.conditionalAuthorizationProbe() AS result
	}`
	if err := run(writer, unselectedFunctionCall); err != nil {
		t.Fatalf("unselected UDF branch was authorized as if invoked: %v", err)
	}
	if got := conditionalFunctionCalls.Load(); got != 0 {
		t.Fatalf("unselected UDF branch invoked callback %d times, want zero", got)
	}
	if err := run(writer, "RETURN app.conditionalAuthorizationProbe()"); err == nil || !strings.Contains(err.Error(), "EXECUTE USER DEFINED FUNCTION") {
		t.Fatalf("direct UDF call without EXECUTE grant error = %v, want function privilege denial", err)
	}
	const selectedFunctionCall = `CYPHER 25 WHEN true THEN {
		RETURN app.conditionalAuthorizationProbe() AS result
	} ELSE {
		RETURN 'unselected' AS result
	}`
	if err := run(writer, selectedFunctionCall); err == nil || !strings.Contains(err.Error(), "EXECUTE USER DEFINED FUNCTION") {
		t.Fatalf("selected UDF branch without EXECUTE grant error = %v, want function privilege denial", err)
	}
	if err := run(admin, "GRANT EXECUTE USER DEFINED FUNCTION app.conditionalAuthorizationProbe ON DBMS TO property_writer"); err != nil {
		t.Fatalf("grant conditional UDF execution: %v", err)
	}
	if err := run(writer, selectedFunctionCall); err != nil {
		t.Fatalf("selected UDF branch with EXECUTE grant: %v", err)
	}
	if err := run(admin, "REVOKE GRANT EXECUTE USER DEFINED FUNCTION app.conditionalAuthorizationProbe ON DBMS FROM property_writer"); err != nil {
		t.Fatalf("revoke conditional UDF execution: %v", err)
	}
	const conditionalWrite = `CYPHER 25 WHEN true THEN {
		CREATE (:Person) RETURN 'person' AS result
	} ELSE {
		CREATE (:Disposable) RETURN 'disposable' AS result
	}`
	countPersonNodes := func() int64 {
		t.Helper()
		result, err := admin.Run("MATCH (n:Person) RETURN count(n)", nil)
		if err != nil {
			t.Fatalf("count Person nodes around conditional authorization: %v", err)
		}
		record, err := result.Single()
		if err != nil {
			t.Fatalf("read Person count around conditional authorization: %v", err)
		}
		count, ok := record.Values[0].(int64)
		if !ok {
			t.Fatalf("Person count has type %T, want int64", record.Values[0])
		}
		return count
	}
	personCountBeforeConditional := countPersonNodes()
	if err := run(writer, conditionalWrite); err != nil {
		t.Fatalf("conditional write rejected despite the selected Person grant: %v", err)
	}
	if count := countPersonNodes(); count != personCountBeforeConditional+1 {
		t.Fatalf("selected conditional write created %d Person nodes, want 1", count-personCountBeforeConditional)
	}
	if err := run(admin, "GRANT CREATE ON GRAPH gql NODES Disposable TO property_writer"); err != nil {
		t.Fatalf("grant CREATE Disposable for conditional write: %v", err)
	}
	if err := run(writer, conditionalWrite); err != nil {
		t.Fatalf("conditional write rejected by its granted but unselected ELSE branch: %v", err)
	}
	if count := countPersonNodes(); count != personCountBeforeConditional+2 {
		t.Fatalf("conditional writes before and after granting the unselected ELSE branch created %d Person nodes, want 2", count-personCountBeforeConditional)
	}
	if err := run(admin, "DENY CREATE ON GRAPH gql NODES Disposable TO property_writer"); err != nil {
		t.Fatalf("deny unselected Disposable conditional branch: %v", err)
	}
	personCountBeforeConditional = countPersonNodes()
	if err := run(writer, conditionalWrite); err != nil {
		t.Fatalf("DENY on unselected conditional branch blocked the selected THEN arm: %v", err)
	}
	if count := countPersonNodes(); count != personCountBeforeConditional+1 {
		t.Fatalf("conditional THEN arm created %d Person nodes under unselected ELSE DENY, want 1", count-personCountBeforeConditional)
	}
	if err := run(admin, "REVOKE DENY CREATE ON GRAPH gql NODES Disposable FROM property_writer"); err != nil {
		t.Fatalf("revoke unselected conditional branch denial: %v", err)
	}
	const conditionalElseWrite = `CYPHER 25 WHEN false THEN {
		CREATE (:Person) RETURN 'person' AS result
	} ELSE {
		CREATE (:Disposable) RETURN 'disposable' AS result
	}`
	disposableCount := func() int64 {
		t.Helper()
		result, err := admin.Run("MATCH (n:Disposable) RETURN count(n)", nil)
		if err != nil {
			t.Fatalf("count Disposable nodes around conditional authorization: %v", err)
		}
		record, err := result.Single()
		if err != nil {
			t.Fatalf("read Disposable count around conditional authorization: %v", err)
		}
		count, ok := record.Values[0].(int64)
		if !ok {
			t.Fatalf("Disposable count has type %T, want int64", record.Values[0])
		}
		return count
	}
	disposableCountBeforeConditional := disposableCount()
	if err := run(writer, conditionalElseWrite); err != nil {
		t.Fatalf("conditional ELSE write after granting both branches: %v", err)
	}
	if count := disposableCount(); count != disposableCountBeforeConditional+1 {
		t.Fatalf("selected ELSE branch created %d Disposable nodes, want 1", count-disposableCountBeforeConditional)
	}
	if err := run(admin, "DENY CREATE ON GRAPH gql NODES Person TO property_writer"); err != nil {
		t.Fatalf("deny unselected Person conditional branch: %v", err)
	}
	disposableCountBeforeConditional = disposableCount()
	if err := run(writer, conditionalElseWrite); err != nil {
		t.Fatalf("DENY on unselected THEN branch blocked the selected ELSE arm: %v", err)
	}
	if count := disposableCount(); count != disposableCountBeforeConditional+1 {
		t.Fatalf("conditional ELSE arm created %d Disposable nodes under unselected THEN DENY, want 1", count-disposableCountBeforeConditional)
	}
	if err := run(admin, "REVOKE DENY CREATE ON GRAPH gql NODES Person FROM property_writer"); err != nil {
		t.Fatalf("revoke unselected THEN branch denial: %v", err)
	}
	const createDynamicRelationship = "MATCH (n:Person) CREATE (n)-[r:$(toUpper($type))]->(n) RETURN count(r) AS changed"
	expectForbiddenWithParams("dynamic relationship CREATE outside the granted type selector", createDynamicRelationship, map[string]any{"type": "knows"})
	if err := runWithParams(writer, createDynamicRelationship, map[string]any{"type": "likes"}); err != nil {
		t.Fatalf("dynamic CREATE LIKES with matching relationship grant: %v", err)
	}
	const deleteLikes = "MATCH (n:Person)-[r:LIKES]->(n) DELETE r"
	expectForbidden("relationship DELETE without DELETE grant", deleteLikes)
	if err := run(admin, "GRANT DELETE ON GRAPH gql RELATIONSHIPS LIKES TO property_writer"); err != nil {
		t.Fatalf("grant DELETE LIKES: %v", err)
	}
	if err := run(writer, deleteLikes); err != nil {
		t.Fatalf("DELETE LIKES with matching relationship grant: %v", err)
	}
	if err := run(admin, "CREATE (:TransactionalDelete {batchKey: 1}), (:TransactionalDelete {batchKey: 2})"); err != nil {
		t.Fatalf("seed single-file transactional DELETE fixture: %v", err)
	}
	for _, grant := range []string{
		"GRANT TRAVERSE ON GRAPH gql NODES TransactionalDelete TO property_writer",
		"GRANT READ {batchKey} ON GRAPH gql NODES TransactionalDelete TO property_writer",
	} {
		if err := run(admin, grant); err != nil {
			t.Fatalf("grant transactional DELETE match access (%s): %v", grant, err)
		}
	}
	const transactionalDelete = `UNWIND [1, 2] AS item CALL (item) {
		MATCH (n:TransactionalDelete {batchKey: item}) DELETE n RETURN item AS batchKey
	} IN TRANSACTIONS OF 1 ROW RETURN batchKey ORDER BY batchKey`
	expectForbidden("transactional DELETE without graph grant", transactionalDelete)
	if err := run(admin, "GRANT DELETE ON GRAPH gql NODES TransactionalDelete TO property_writer"); err != nil {
		t.Fatalf("grant transactional DELETE: %v", err)
	}
	if err := run(writer, transactionalDelete); err != nil {
		t.Fatalf("transactional DELETE with graph grant: %v", err)
	}
	if err := run(admin, "CREATE (:TransactionalDelete {batchKey: 1}), (:TransactionalDelete {batchKey: 2})"); err != nil {
		t.Fatalf("restore single-file transactional DELETE fixture: %v", err)
	}
	if err := run(admin, "DENY DELETE ON GRAPH gql NODES TransactionalDelete TO property_writer"); err != nil {
		t.Fatalf("deny transactional DELETE: %v", err)
	}
	expectForbidden("DENY blocks single-file transactional DELETE", transactionalDelete)
	remainingDeletes, err := admin.Run("MATCH (n:TransactionalDelete) RETURN count(n)", nil)
	if err != nil {
		t.Fatalf("read transactional DELETE fixture after DENY: %v", err)
	}
	remainingDeleteRecord, err := remainingDeletes.Single()
	if err != nil || remainingDeleteRecord.Values[0] != int64(2) {
		t.Fatalf("DENY partially deleted the single-file fixture: record=%#v err=%v", remainingDeleteRecord, err)
	}
	if err := run(admin, "REVOKE DENY DELETE ON GRAPH gql NODES TransactionalDelete FROM property_writer"); err != nil {
		t.Fatalf("revoke transactional DELETE denial: %v", err)
	}
	if err := run(writer, transactionalDelete); err != nil {
		t.Fatalf("transactional DELETE after DENY revoke: %v", err)
	}
}

func TestBoltABACListMembershipSkipsMissingAndScalarProperties(t *testing.T) {
	database, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Query(`CREATE (:NonEURegion {name: 'wrong-region', regions: ['US']}), (:NonEURegion {name: 'europe', regions: ['EU']}), (:NonEURegion {name: 'scalar-region', regions: 'US'}), (:NonEURegion {name: 'missing-region'})`); err != nil {
		_ = database.Close()
		t.Fatal(err)
	}
	server := NewServerWithUsers(database, "gql", map[string]User{
		"admin": {Password: "admin-secret", Roles: []string{"admin"}},
	})
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		_ = database.Close()
		t.Fatal(err)
	}
	go server.Serve(listener)
	defer func() {
		_ = listener.Close()
		_ = database.Close()
	}()
	uri := fmt.Sprintf("bolt://127.0.0.1:%d", listener.Addr().(*net.TCPAddr).Port)
	adminDriver, err := neo4j.NewDriver(uri, neo4j.BasicAuth("admin", "admin-secret", ""))
	if err != nil {
		t.Fatal(err)
	}
	defer adminDriver.Close()
	admin := adminDriver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer admin.Close()
	for _, statement := range []string{
		"CREATE ROLE region_reader",
		"CREATE USER region_alice SET PASSWORD 'alice-secret' CHANGE NOT REQUIRED",
		"GRANT ROLE region_reader TO region_alice",
		"GRANT MATCH ON GRAPH gql FOR (n:NonEURegion) WHERE NOT 'EU' IN n.regions TO region_reader",
	} {
		result, err := admin.Run(statement, nil)
		if err != nil {
			t.Fatalf("Bolt admin %q: %v", statement, err)
		}
		if _, err := result.Consume(); err != nil {
			t.Fatalf("consume Bolt admin %q: %v", statement, err)
		}
	}
	readerDriver, err := neo4j.NewDriver(uri, neo4j.BasicAuth("region_alice", "alice-secret", ""))
	if err != nil {
		t.Fatal(err)
	}
	defer readerDriver.Close()
	reader := readerDriver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer reader.Close()
	result, err := reader.Run("MATCH (n:NonEURegion) RETURN n.name ORDER BY n.name", nil)
	if err != nil {
		t.Fatalf("Bolt query with missing/scalar ABAC list properties: %v", err)
	}
	rows, err := result.Collect()
	if err != nil || len(rows) != 1 || rows[0].Values[0] != "wrong-region" {
		t.Fatalf("Bolt ABAC rows=%#v err=%v, want only the present list without EU", rows, err)
	}
}

func TestBoltSingleHopPathPrivilegeSelectorPreservesStringLiterals(t *testing.T) {
	database, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Query(`CREATE (:Person {name: 'Ada'})-[:KNOWS {since: 2022}]->(:Company {region: 'EU'}), (:Person {name: 'Grace'})-[:KNOWS {since: 2023}]->(:Company {region: 'EU'}), (:Person {name: 'Lin'})-[:KNOWS {since: 2024}]->(:Company {region: 'US'})`); err != nil {
		_ = database.Close()
		t.Fatal(err)
	}
	server := NewServerWithUsers(database, "gql", map[string]User{
		"admin": {Password: "secret", Roles: []string{"admin"}},
	})
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		_ = database.Close()
		t.Fatal(err)
	}
	go server.Serve(listener)
	defer func() {
		_ = listener.Close()
		_ = database.Close()
	}()
	uri := fmt.Sprintf("bolt://127.0.0.1:%d", listener.Addr().(*net.TCPAddr).Port)
	adminDriver, err := neo4j.NewDriver(uri, neo4j.BasicAuth("admin", "secret", ""))
	if err != nil {
		t.Fatal(err)
	}
	defer adminDriver.Close()
	admin := adminDriver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer admin.Close()
	for _, statement := range []string{
		"CREATE ROLE single_hop_reader",
		"CREATE USER path_alice SET PASSWORD 'secret-password' CHANGE NOT REQUIRED",
		"GRANT ROLE single_hop_reader TO path_alice",
		"GRANT MATCH ON GRAPH gql FOR (a:Person {name: 'Ada'})-[r:KNOWS]->(b:Company {region: 'EU'}) TO single_hop_reader",
	} {
		result, err := admin.Run(statement, nil)
		if err != nil {
			t.Fatalf("Bolt administration %q: %v", statement, err)
		}
		if _, err := result.Consume(); err != nil {
			t.Fatalf("consume Bolt administration %q: %v", statement, err)
		}
	}
	userDriver, err := neo4j.NewDriver(uri, neo4j.BasicAuth("path_alice", "secret-password", ""))
	if err != nil {
		t.Fatal(err)
	}
	defer userDriver.Close()
	userSession := userDriver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer userSession.Close()
	result, err := userSession.Run(`MATCH (a:Person)-[r:KNOWS]->(b:Company) RETURN a.name, r.since, b.region ORDER BY r.since`, nil)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := result.Collect()
	want := [][]any{{"Ada", int64(2022), "EU"}}
	if err != nil || len(rows) != 1 || !reflect.DeepEqual(rows[0].Values, want[0]) {
		t.Fatalf("Bolt single-hop selector rows=%#v err=%v, want %#v", rows, err, want)
	}
}

func TestBoltConjunctiveLabelPrivilegeSelectorFiltersRows(t *testing.T) {
	database, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Query(`CREATE (:Person:Employee {name: 'Ada', active: true}), (:Person:Employee {name: 'Kim', active: false}), (:Person:Employee:Contractor {name: 'Hal', active: true}), (:Person {name: 'Lin', active: true})`); err != nil {
		_ = database.Close()
		t.Fatal(err)
	}
	server := NewServerWithUsers(database, "gql", map[string]User{
		"admin": {Password: "secret", Roles: []string{"admin"}},
	})
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		_ = database.Close()
		t.Fatal(err)
	}
	go server.Serve(listener)
	uri := fmt.Sprintf("bolt://127.0.0.1:%d", listener.Addr().(*net.TCPAddr).Port)
	defer func() {
		_ = listener.Close()
		_ = database.Close()
	}()

	adminDriver, err := neo4j.NewDriver(uri, neo4j.BasicAuth("admin", "secret", ""))
	if err != nil {
		t.Fatal(err)
	}
	defer adminDriver.Close()
	adminSession := adminDriver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer adminSession.Close()
	for _, command := range []string{
		"CREATE ROLE analyst",
		"CREATE USER alice SET PASSWORD 'secret-password' CHANGE NOT REQUIRED",
		"GRANT MATCH ON GRAPH gql FOR (n:Person&Employee&!Contractor) TO analyst",
		"DENY MATCH ON GRAPH gql FOR (n:Person&Employee&!Contractor {active: false}) TO analyst",
		"GRANT ROLE analyst TO alice",
	} {
		result, err := adminSession.Run(command, nil)
		if err != nil {
			t.Fatalf("Bolt admin command %q: %v", command, err)
		}
		if _, err := result.Consume(); err != nil {
			t.Fatalf("consume Bolt admin command %q: %v", command, err)
		}
	}

	aliceDriver, err := neo4j.NewDriver(uri, neo4j.BasicAuth("alice", "secret-password", ""))
	if err != nil {
		t.Fatal(err)
	}
	defer aliceDriver.Close()
	aliceSession := aliceDriver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer aliceSession.Close()
	result, err := aliceSession.Run(`MATCH (n:Person) RETURN n.name ORDER BY n.name`, nil)
	if err != nil {
		t.Fatalf("run filtered query over Bolt: %v", err)
	}
	records, err := result.Collect()
	if err != nil || len(records) != 1 || records[0].Values[0] != "Ada" {
		t.Fatalf("conjunctive-label selector Bolt rows=%#v err=%v, want Ada only", records, err)
	}
}

func TestBoltUserMetadataManagementPrivilege(t *testing.T) {
	database, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	server := NewServerWithUsers(database, "graphdb 1.0", map[string]User{
		"admin":   {Password: "secret", Roles: []string{"admin"}},
		"manager": {Password: "secret", Roles: []string{"metadata_manager"}},
	})
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		_ = database.Close()
		t.Fatal(err)
	}
	go server.Serve(listener)
	uri := fmt.Sprintf("bolt://127.0.0.1:%d", listener.Addr().(*net.TCPAddr).Port)
	defer func() {
		_ = listener.Close()
		_ = database.Close()
	}()

	adminDriver, err := neo4j.NewDriver(uri, neo4j.BasicAuth("admin", "secret", ""))
	if err != nil {
		t.Fatal(err)
	}
	defer adminDriver.Close()
	managerDriver, err := neo4j.NewDriver(uri, neo4j.BasicAuth("manager", "secret", ""))
	if err != nil {
		t.Fatal(err)
	}
	defer managerDriver.Close()
	admin := adminDriver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer admin.Close()
	manager := managerDriver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer manager.Close()

	for _, query := range []string{
		"CREATE ROLE metadata_manager",
		"GRANT CREATE USER ON DBMS TO metadata_manager",
		"GRANT SHOW USER ON DBMS TO metadata_manager",
		"GRANT USER METADATA MANAGEMENT ON DBMS TO metadata_manager",
	} {
		result, runErr := admin.Run(query, nil)
		if runErr != nil {
			t.Fatalf("admin %q: %v", query, runErr)
		}
		if _, consumeErr := result.Consume(); consumeErr != nil {
			t.Fatalf("consume admin %q: %v", query, consumeErr)
		}
	}
	result, err := manager.Run("CREATE USER tagged SET PASSWORD 'tagged-secret' SET TAGS ['finance']", nil)
	if err != nil {
		t.Fatalf("USER METADATA MANAGEMENT did not authorize tag creation over Bolt: %v", err)
	}
	if _, err := result.Consume(); err != nil {
		t.Fatal(err)
	}
	result, err = manager.Run("SHOW USERS YIELD user, tags WHERE user = 'tagged' RETURN tags", nil)
	if err != nil {
		t.Fatalf("USER METADATA MANAGEMENT did not authorize tag visibility over Bolt: %v", err)
	}
	rows, err := result.Collect()
	if err != nil || len(rows) != 1 || !reflect.DeepEqual(rows[0].Values, []any{[]any{"finance"}}) {
		t.Fatalf("metadata visible through Bolt = %#v, err=%v", rows, err)
	}
	result, err = manager.Run("CREATE USER tagged2 SET PASSWORD 'tagged2-secret' SET TAGS ['engineering']", nil)
	if err != nil {
		t.Fatalf("USER MANAGEMENT did not authorize a second tagged user: %v", err)
	}
	if _, err := result.Consume(); err != nil {
		t.Fatal(err)
	}
	result, err = manager.Run("ALTER USERS tagged, tagged2 ADD TAGS ['reviewed']", nil)
	if err == nil {
		_, err = result.Consume()
	}
	if err == nil {
		t.Fatal("ALTER USERS tag batch bypassed ALTER USER privilege")
	}
	result, err = manager.Run("ALTER USER tagged ADD TAGS ['single-user']", nil)
	if err == nil {
		_, err = result.Consume()
	}
	if err != nil {
		t.Fatalf("SET USER METADATA should authorize a single-user tag change: %v", err)
	}
	if _, err := result.Consume(); err != nil {
		t.Fatal(err)
	}
	grant, err := admin.Run("GRANT ALTER USER ON DBMS TO metadata_manager", nil)
	if err != nil {
		t.Fatalf("grant ALTER USER for tag batches: %v", err)
	}
	if _, err := grant.Consume(); err != nil {
		t.Fatal(err)
	}
	result, err = manager.Run("ALTER USERS tagged, tagged2 ADD TAGS ['reviewed']", nil)
	if err != nil {
		t.Fatalf("ALTER USERS with both user and metadata privileges over Bolt: %v", err)
	}
	if _, err := result.Consume(); err != nil {
		t.Fatal(err)
	}
	result, err = manager.Run("ALTER USER tagged ADD TAGS ['reviewed'] SET STATUS SUSPENDED", nil)
	if err != nil {
		t.Fatalf("ALTER USER with both user and metadata privileges over Bolt: %v", err)
	}
	if _, err := result.Consume(); err != nil {
		t.Fatal(err)
	}
	result, err = manager.Run("SHOW USERS YIELD user, tags WHERE user IN ['tagged', 'tagged2'] RETURN user, tags ORDER BY user", nil)
	if err != nil {
		t.Fatalf("show batch-updated user tags over Bolt: %v", err)
	}
	rows, err = result.Collect()
	wantTags := [][]any{{"tagged", []any{"finance", "single-user", "reviewed"}}, {"tagged2", []any{"engineering", "reviewed"}}}
	gotTags := make([][]any, len(rows))
	for index, row := range rows {
		gotTags[index] = row.Values
	}
	if err != nil || !reflect.DeepEqual(gotTags, wantTags) {
		t.Fatalf("ALTER USERS Bolt results = %#v, err=%v", gotTags, err)
	}
}

func TestManagerBoltAlterUserTagsUseMetadataPrivilege(t *testing.T) {
	manager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	server := NewServerWithManagerUsers(manager, "graphdb test", map[string]User{
		"admin": {Password: "admin-secret", Roles: []string{"admin"}},
	})
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		_ = manager.Close()
		t.Fatal(err)
	}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() {
		_ = listener.Close()
		_ = manager.Close()
	})
	uri := fmt.Sprintf("bolt://127.0.0.1:%d", listener.Addr().(*net.TCPAddr).Port)
	adminDriver, err := neo4j.NewDriver(uri, neo4j.BasicAuth("admin", "admin-secret", ""))
	if err != nil {
		t.Fatal(err)
	}
	defer adminDriver.Close()
	adminSession := adminDriver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer adminSession.Close()
	for _, query := range []string{
		"CREATE ROLE tag_editor",
		"CREATE USER tag_operator SET PASSWORD 'operator-secret' CHANGE NOT REQUIRED",
		"CREATE USER tag_target SET PASSWORD 'target-secret' CHANGE NOT REQUIRED",
		"GRANT ACCESS ON DATABASE gql TO tag_editor",
		"GRANT ROLE tag_editor TO tag_operator",
		"GRANT SET USER METADATA ON DBMS TO tag_editor",
	} {
		result, runErr := adminSession.Run(query, nil)
		if runErr == nil {
			_, runErr = result.Consume()
		}
		if runErr != nil {
			t.Fatalf("admin %q: %v", query, runErr)
		}
	}
	operatorDriver, err := neo4j.NewDriver(uri, neo4j.BasicAuth("tag_operator", "operator-secret", ""))
	if err != nil {
		t.Fatal(err)
	}
	defer operatorDriver.Close()
	operatorSession := operatorDriver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer operatorSession.Close()
	alterTags := "ALTER USER `tag_target` ADD TAGS ['finance']"
	result, err := operatorSession.Run(alterTags, nil)
	if err == nil {
		_, err = result.Consume()
	}
	if err != nil {
		t.Fatalf("SET USER METADATA alone should authorize changing another user's tags: %v", err)
	}
	result, err = adminSession.Run("SHOW USERS YIELD user, tags WHERE user = 'tag_target' RETURN tags", nil)
	if err != nil {
		t.Fatalf("show quoted target tags: %v", err)
	}
	rows, err := result.Collect()
	if err != nil || len(rows) != 1 || !reflect.DeepEqual(rows[0].Values, []any{[]any{"finance"}}) {
		t.Fatalf("quoted target tags = %#v, err=%v", rows, err)
	}
	result, err = operatorSession.Run("ALTER USER tag_target ADD TAGS ['second']", nil)
	if err == nil {
		_, err = result.Consume()
	}
	if err != nil {
		t.Fatalf("unquoted metadata-only tag update: %v", err)
	}
	result, err = adminSession.Run("DENY ALTER USER ON DBMS TO tag_editor", nil)
	if err != nil {
		_, err = result.Consume()
	}
	if err != nil {
		t.Fatalf("deny ALTER USER: %v", err)
	}
	result, err = operatorSession.Run(alterTags, nil)
	if err == nil {
		_, err = result.Consume()
	}
	if err != nil {
		t.Fatalf("DENY ALTER USER must not override SET USER METADATA for tags: %v", err)
	}
	result, err = adminSession.Run("DENY SET USER METADATA ON DBMS TO tag_editor", nil)
	if err == nil {
		_, err = result.Consume()
	}
	if err != nil {
		t.Fatalf("deny SET USER METADATA: %v", err)
	}
	result, err = operatorSession.Run("ALTER USER `tag_target` ADD TAGS ['blocked']", nil)
	if err == nil {
		_, err = result.Consume()
	}
	if err == nil {
		t.Fatal("DENY SET USER METADATA failed to block quoted tag changes")
	}
}

func TestBoltWildcardLabelPredicates(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()
	driver := newDriver(t, uri)
	defer driver.Close()
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer session.Close()
	seed, err := session.Run(`CREATE (:A:B), (:A), (), ()-[:R]->()`, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := seed.Consume(); err != nil {
		t.Fatal(err)
	}
	result, err := session.Run(`MATCH (n) RETURN count(CASE WHEN n:% THEN 1 END) AS labeled, count(CASE WHEN n:!% THEN 1 END) AS unlabeled`, nil)
	if err != nil {
		t.Fatal(err)
	}
	record, err := result.Single()
	if err != nil || !reflect.DeepEqual(record.Values, []any{int64(2), int64(3)}) {
		t.Fatalf("Bolt wildcard node-label result=%#v err=%v", record, err)
	}
	dynamic, err := session.Run(`CYPHER 25 MATCH (n) WHERE n:$any(["A", "B"]) RETURN count(n)`, nil)
	if err != nil {
		t.Fatal(err)
	}
	record, err = dynamic.Single()
	if err != nil || !reflect.DeepEqual(record.Values, []any{int64(2)}) {
		t.Fatalf("Bolt dynamic label predicate result=%#v err=%v", record, err)
	}
	pattern, err := session.Run(`CYPHER 25 MATCH (n:$any(["A", "B"])) RETURN count(n)`, nil)
	if err != nil {
		t.Fatal(err)
	}
	record, err = pattern.Single()
	if err != nil || !reflect.DeepEqual(record.Values, []any{int64(2)}) {
		t.Fatalf("Bolt dynamic pattern-label result=%#v err=%v", record, err)
	}
	wildcardPattern, err := session.Run(`MATCH (n:%) RETURN count(n)`, nil)
	if err != nil {
		t.Fatal(err)
	}
	record, err = wildcardPattern.Single()
	if err != nil || !reflect.DeepEqual(record.Values, []any{int64(2)}) {
		t.Fatalf("Bolt wildcard pattern-label result=%#v err=%v", record, err)
	}
	relationship, err := session.Run(`MATCH ()-[r]->() RETURN r:%`, nil)
	if err != nil {
		t.Fatal(err)
	}
	record, err = relationship.Single()
	if err != nil || !reflect.DeepEqual(record.Values, []any{true}) {
		t.Fatalf("Bolt wildcard relationship-type result=%#v err=%v", record, err)
	}
	nullResult, err := session.Run(`CYPHER 25 RETURN null IS LABELED %, null IS NOT LABELED %`, nil)
	if err != nil {
		t.Fatal(err)
	}
	record, err = nullResult.Single()
	if err != nil || !reflect.DeepEqual(record.Values, []any{nil, nil}) {
		t.Fatalf("Bolt null wildcard predicate result=%#v err=%v", record, err)
	}
}

func TestBoltCypherModernPatternPredicatesAndQuantifiers(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()
	driver := newDriver(t, uri)
	defer driver.Close()
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer session.Close()

	seed, err := session.Run(`CREATE (:Person:Employee {name: "A", age: 17})-[:KNOWS {since: 2010}]->(:Person {name: "B", age: 25})-[:KNOWS {since: 2020}]->(:Person {name: "C", age: 31})`, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := seed.Consume(); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name  string
		query string
		want  []any
	}{
		{
			name:  "inline node predicate",
			query: `MATCH (n:Person WHERE n.age > 18) RETURN n.name ORDER BY n.name`,
			want:  []any{"B", "C"},
		},
		{
			name:  "inline relationship predicate",
			query: `MATCH (a:Person)-[r:KNOWS WHERE r.since >= 2020]->(b) RETURN a.name`,
			want:  []any{"B"},
		},
		{
			name:  "unbounded quantified relationship",
			query: `MATCH (a:Person)-[:KNOWS]-+(b:Person) RETURN count(*)`,
			want:  []any{int64(6)},
		},
		{
			name:  "bounded quantified relationship",
			query: `MATCH p = (a:Person)-[:KNOWS]-{1,3}(b:Person) RETURN length(p) ORDER BY length(p)`,
			want:  []any{int64(1), int64(1), int64(1), int64(1), int64(2), int64(2)},
		},
		{
			name:  "quantified path group variables",
			query: `MATCH ((a:Person)-[:KNOWS]->(b:Person))+ RETURN a[0].name, b[-1].name ORDER BY a[0].name, b[-1].name`,
			want:  []any{"A", "B", "A", "C", "B", "C"},
		},
		{
			name:  "label predicate",
			query: `CYPHER 25 MATCH (n:Person) WHERE n IS LABELED (Person&Employee) RETURN n.name ORDER BY n.name`,
			want:  []any{"A"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			result, err := session.Run(tc.query, nil)
			if err != nil {
				t.Fatalf("query %q: %v", tc.query, err)
			}
			rows, err := result.Collect()
			if err != nil {
				t.Fatalf("collect %q: %v", tc.query, err)
			}
			var got []any
			for _, row := range rows {
				got = append(got, row.Values...)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("query %q rows = %#v, want %#v", tc.query, got, tc.want)
			}
		})
	}

	normalized, err := session.Run(`RETURN "é" IS NFC NORMALIZED, "é" IS NOT NFC NORMALIZED`, nil)
	if err != nil {
		t.Fatal(err)
	}
	normalizedRow, err := normalized.Single()
	if err != nil || !reflect.DeepEqual(normalizedRow.Values, []any{true, true}) {
		t.Fatalf("Bolt Unicode normalization predicates = %#v, err=%v", normalizedRow, err)
	}
}

func TestBoltGraphTypeCommandsRequireCypher25AndHonorPrefix(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()
	driver := newDriver(t, uri)
	defer driver.Close()
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer session.Close()

	result, err := session.Run(`CYPHER 5 ALTER CURRENT GRAPH TYPE SET { (:Person => {name :: STRING}) }`, nil)
	if err == nil {
		_, err = result.Consume()
	}
	if err == nil || !strings.Contains(err.Error(), "only available in Cypher 25") {
		t.Fatalf("Cypher 5 graph type DDL error = %v", err)
	}
	result, err = session.Run(`CYPHER 25 ALTER CURRENT GRAPH TYPE SET { (:Person => {name :: STRING}) }`, nil)
	if err != nil {
		t.Fatalf("Cypher 25 graph type DDL RUN: %v", err)
	}
	if _, err := result.Consume(); err != nil {
		t.Fatalf("Cypher 25 graph type DDL consume: %v", err)
	}
	result, err = session.Run(`CYPHER 25 SHOW CURRENT GRAPH TYPE YIELD specification RETURN specification`, nil)
	if err != nil {
		t.Fatalf("Cypher 25 graph type SHOW: %v", err)
	}
	if row, err := result.Single(); err != nil || row.Values[0] == "" {
		t.Fatalf("Cypher 25 graph type SHOW row = %#v, err=%v", row, err)
	}
}

func TestBoltCypher25ClausesAreVersionGatedAndExecute(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()
	driver := newDriver(t, uri)
	defer driver.Close()
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer session.Close()

	cases := []struct {
		clause  string
		rows    [][]any
		cypher5 bool // Neo4j 5.26 accepts it under Cypher 5 too
	}{
		{clause: `LET value = 1 RETURN value`, rows: [][]any{{int64(1)}}},
		{clause: `FOR value IN [1] RETURN value`, rows: [][]any{{int64(1)}}},
		{clause: `FILTER true RETURN 1`, rows: [][]any{{int64(1)}}},
		{clause: `FOR value IN [1, 2] FILTER WHERE value > 1 RETURN value`, rows: [][]any{{int64(2)}}},
		{clause: `CREATE (node:Ephemeral) WITH node NODETACH DELETE node RETURN 1 AS result`, rows: [][]any{{int64(1)}}, cypher5: true},
		{clause: `FOR value IN [3, 1, 2] ORDER BY value RETURN value`, rows: [][]any{{int64(1)}, {int64(2)}, {int64(3)}}},
		{clause: `FOR value IN [3, 1, 2] OFFSET 1 LIMIT 1 RETURN value`, rows: [][]any{{int64(1)}}},
		{clause: `UNWIND [1, 1, 2] AS value RETURN ALL value ORDER BY value`, rows: [][]any{{int64(1)}, {int64(1)}, {int64(2)}}},
		{clause: `UNWIND [1, 1, 2] AS value WITH ALL value RETURN value ORDER BY value`, rows: [][]any{{int64(1)}, {int64(1)}, {int64(2)}}},
		{clause: `FOR value IN [3, 1, 2] RETURN value AS n NEXT RETURN n * 10 AS scaled ORDER BY scaled`, rows: [][]any{{int64(10)}, {int64(20)}, {int64(30)}}},
		{clause: `FOR value IN [2, 1, 2, 1, 2] RETURN value AS n NEXT RETURN n, count(*) AS occurrences ORDER BY n`, rows: [][]any{{int64(1), int64(2)}, {int64(2), int64(3)}}},
		{clause: `FOR n IN [1, 2] RETURN n NEXT RETURN n AS value UNION ALL RETURN n + 10 AS value`, rows: [][]any{{int64(1)}, {int64(2)}, {int64(11)}, {int64(12)}}},
		{clause: `RETURN 1 AS n UNION ALL RETURN 2 AS n NEXT RETURN n * 10 AS value ORDER BY value`, rows: [][]any{{int64(10)}, {int64(20)}}},
		{clause: `RETURN 1 AS value UNION DISTINCT RETURN 1 AS value`, rows: [][]any{{int64(1)}}, cypher5: true},
		{clause: `{ RETURN 1 AS value UNION DISTINCT RETURN 2 AS value } UNION ALL RETURN 3 AS value`, rows: [][]any{{int64(1)}, {int64(2)}, {int64(3)}}},
		{clause: `RETURN 1 AS value NEXT RETURN value`, rows: [][]any{{int64(1)}}},
		{clause: `FINISH`, rows: [][]any{}, cypher5: true},
		{clause: `WHEN false THEN { RETURN 1 AS value } ELSE { RETURN 2 AS value }`, rows: [][]any{{int64(2)}}},
		{clause: `{ WHEN true THEN RETURN 3 AS value } UNION ALL { WHEN false THEN RETURN 4 AS value ELSE RETURN 5 AS value }`, rows: [][]any{{int64(3)}, {int64(5)}}},
		{clause: `UNWIND [1, 2] AS age CALL (age) { WHEN age > 1 THEN { RETURN "older" AS band } ELSE { RETURN "younger" AS band } } RETURN band ORDER BY band`, rows: [][]any{{"older"}, {"younger"}}},
		{clause: `RETURN EXISTS { WHEN true THEN { RETURN 1 AS value } ELSE { RETURN 2 AS value } } AS found, COUNT { WHEN false THEN { RETURN 1 AS value } ELSE { RETURN 2 AS value } } AS count, COLLECT { WHEN true THEN { RETURN 7 AS value } ELSE { RETURN 8 AS value } } AS values`, rows: [][]any{{true, int64(1), []any{int64(7)}}}},
	}
	for _, tc := range cases {
		t.Run(tc.clause, func(t *testing.T) {
			cypher5, err := session.Run(`CYPHER 5 `+tc.clause, nil)
			if err == nil {
				_, err = cypher5.Consume()
			}
			if tc.cypher5 {
				if err != nil {
					t.Fatalf("Cypher 5 rejected %q over Bolt: %v", tc.clause, err)
				}
			} else if err == nil || !strings.Contains(err.Error(), "requires Cypher 25") {
				t.Fatalf("Cypher 5 accepted %q over Bolt: %v", tc.clause, err)
			}

			cypher25, err := session.Run(`CYPHER 25 `+tc.clause, nil)
			if err != nil {
				t.Fatalf("Cypher 25 RUN %q over Bolt: %v", tc.clause, err)
			}
			rows, err := cypher25.Collect()
			if err != nil {
				t.Fatalf("Cypher 25 consume %q over Bolt: %v", tc.clause, err)
			}
			got := make([][]any, len(rows))
			for i, row := range rows {
				got[i] = row.Values
			}
			if !reflect.DeepEqual(got, tc.rows) {
				t.Fatalf("Cypher 25 %q rows = %#v, want %#v", tc.clause, got, tc.rows)
			}
		})
	}
}

func TestBoltCypher25NextPreservesPropertyAuthorizationAcrossEntityAlias(t *testing.T) {
	database, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	if _, err := database.Query(`CREATE (:Person {name: "Ada", secret: "classified"})`); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Query(`CREATE (:Pet {name: "Milo", secret: "pet-classified"})`); err != nil {
		t.Fatal(err)
	}
	server := NewServerWithUsers(database, "gql", map[string]User{
		"reader": {Password: "reader-secret", Roles: []string{"reader"}},
	})
	server.rolePrivileges["reader"] = append(server.rolePrivileges["reader"], Privilege{
		Effect: "DENY", Action: "READ", Scope: "GRAPH", Graph: "*",
		EntityKind: "NODE", Elements: []string{"Person"}, Properties: []string{"secret"},
	})
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go server.Serve(listener)
	defer listener.Close()
	driver, err := neo4j.NewDriver(fmt.Sprintf("bolt://127.0.0.1:%d", listener.Addr().(*net.TCPAddr).Port), neo4j.BasicAuth("reader", "reader-secret", ""))
	if err != nil {
		t.Fatal(err)
	}
	defer driver.Close()
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer session.Close()
	allowed, err := session.Run(`CYPHER 25 MATCH (p:Person) RETURN p AS author NEXT RETURN author.name AS name`, nil)
	if err != nil {
		t.Fatalf("NEXT alias lost allowed property authorization: %v", err)
	}
	allowedRows, err := allowed.Collect()
	if err != nil || len(allowedRows) != 1 || allowedRows[0].Values[0] != "Ada" {
		t.Fatalf("allowed NEXT property rows = %#v, err=%v", allowedRows, err)
	}
	letAliasAllowed, err := session.Run(`CYPHER 25 MATCH (p:Person) LET author = p RETURN author NEXT RETURN author.name AS name`, nil)
	if err != nil {
		t.Fatalf("NEXT LET alias lost allowed property authorization: %v", err)
	}
	letAliasAllowedRows, err := letAliasAllowed.Collect()
	if err != nil || len(letAliasAllowedRows) != 1 || letAliasAllowedRows[0].Values[0] != "Ada" {
		t.Fatalf("NEXT LET alias allowed-property rows = %#v, err=%v", letAliasAllowedRows, err)
	}
	denied, err := session.Run(`CYPHER 25 MATCH (p:Person) RETURN p AS author NEXT RETURN author.secret AS secret`, nil)
	if err != nil {
		t.Fatalf("NEXT should mask DENY READ rather than reject the query: %v", err)
	}
	deniedRows, err := denied.Collect()
	if err != nil || len(deniedRows) != 1 || deniedRows[0].Values[0] != nil {
		t.Fatalf("NEXT denied-property rows = %#v err=%v; want one masked null", deniedRows, err)
	}
	letAliasDenied, err := session.Run(`CYPHER 25 MATCH (p:Person) LET author = p RETURN author NEXT RETURN author.secret AS secret`, nil)
	if err != nil {
		t.Fatalf("NEXT LET alias should mask DENY READ rather than reject the query: %v", err)
	}
	letAliasDeniedRows, err := letAliasDenied.Collect()
	if err != nil || len(letAliasDeniedRows) != 1 || letAliasDeniedRows[0].Values[0] != nil {
		t.Fatalf("NEXT LET alias denied-property rows = %#v err=%v; want one masked null", letAliasDeniedRows, err)
	}
	unionLetAliasDenied, err := session.Run(`CYPHER 25 MATCH (p:Person) LET author = p RETURN author UNION MATCH (p:Person) LET author = p RETURN author NEXT RETURN author.secret AS secret`, nil)
	if err != nil {
		t.Fatalf("UNION NEXT LET alias should mask DENY READ rather than reject the query: %v", err)
	}
	unionLetAliasDeniedRows, err := unionLetAliasDenied.Collect()
	if err != nil || len(unionLetAliasDeniedRows) != 1 || unionLetAliasDeniedRows[0].Values[0] != nil {
		t.Fatalf("UNION NEXT LET alias denied-property rows = %#v err=%v; want one masked null", unionLetAliasDeniedRows, err)
	}
	unionDifferentLabels, err := session.Run(`CYPHER 25 MATCH (p:Person) LET author = p RETURN author UNION MATCH (p:Pet) LET author = p RETURN author NEXT RETURN author.secret AS secret ORDER BY secret`, nil)
	if err != nil {
		t.Fatalf("UNION NEXT LET aliases with distinct labels should preserve each row's read policy: %v", err)
	}
	differentLabelRows, err := unionDifferentLabels.Collect()
	gotDifferentLabels := make([][]any, len(differentLabelRows))
	for index, record := range differentLabelRows {
		gotDifferentLabels[index] = record.Values
	}
	if err != nil || !reflect.DeepEqual(gotDifferentLabels, [][]any{{"pet-classified"}, {nil}}) {
		t.Fatalf("UNION NEXT LET distinct-label properties = %#v err=%v; want [[pet-classified] [nil]]", gotDifferentLabels, err)
	}
}

// newDriver connects a real neo4j driver and forces the handshake + HELLO now, so any setup
// failure surfaces here rather than mid-query.
func newDriver(t *testing.T, uri string) neo4j.Driver {
	t.Helper()
	drv, err := neo4j.NewDriver(uri, neo4j.BasicAuth("neo4j", "password", ""))
	if err != nil {
		t.Fatalf("new driver: %v", err)
	}
	if err := drv.VerifyConnectivity(); err != nil {
		t.Fatalf("connect (handshake/HELLO failed): %v", err)
	}
	session := drv.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	result, err := session.Run("RETURN 1", nil)
	if err != nil {
		t.Fatalf("server info probe: %v", err)
	}
	summary, err := result.Consume()
	_ = session.Close()
	if err != nil {
		t.Fatalf("consume server info probe: %v", err)
	}
	info := summary.Server()
	if !strings.HasPrefix(info.Agent(), "Neo4j/") {
		t.Fatalf("Bolt HELLO server agent = %q, want Neo4j-compatible prefix", info.Agent())
	}
	return drv
}

func startAuthServer(t *testing.T) (string, func()) {
	t.Helper()
	d, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	srv := NewServerWithAuth(d, "graphdb 1.0", "gql", "secret")
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		d.Close()
		t.Fatalf("listen: %v", err)
	}
	go srv.Serve(ln)
	return fmt.Sprintf("bolt://127.0.0.1:%d", ln.Addr().(*net.TCPAddr).Port), func() {
		_ = ln.Close()
		_ = d.Close()
	}
}

func TestSingleFileBoltAccessDenyReturnsForbidden(t *testing.T) {
	database, err := db.OpenSingleFile(filepath.Join(t.TempDir(), "access-denied.gqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	server := NewServerWithUsers(database, "graphdb 1.0", map[string]User{
		"alice": {Password: "secret", Roles: []string{"analyst"}},
	})
	server.rolePrivileges["analyst"] = []Privilege{{
		Effect: "DENY", Scope: "DATABASE", Action: "ACCESS", Graph: "gql",
	}}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go server.Serve(listener)
	t.Cleanup(func() { _ = listener.Close() })
	uri := fmt.Sprintf("bolt://127.0.0.1:%d", listener.Addr().(*net.TCPAddr).Port)
	driver, err := neo4j.NewDriver(uri, neo4j.BasicAuth("alice", "secret", ""))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = driver.Close() })
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	t.Cleanup(func() { _ = session.Close() })
	result, err := session.Run("RETURN 1", nil)
	if err == nil {
		_, err = result.Consume()
	}
	neoErr, ok := err.(*neo4j.Neo4jError)
	wantMessage := "ACCESS on database 'gql' is not allowed for user 'alice' with roles [PUBLIC, analyst]."
	if !ok || neoErr.Code != "Neo.ClientError.Security.Forbidden" || !strings.Contains(err.Error(), wantMessage) {
		t.Fatalf("single-file ACCESS denial = %T/%v, want Security.Forbidden and %q", err, err, wantMessage)
	}
}

func TestStandaloneSchedulerProceduresExecuteOverBoltWithAdminGrant(t *testing.T) {
	database, err := db.OpenSingleFile(filepath.Join(t.TempDir(), "scheduler-procedures.gqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	server := NewServerWithUsers(database, "graphdb 1.0", map[string]User{
		"alice": {Password: "secret", Roles: []string{"operator"}},
	})
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go server.Serve(listener)
	t.Cleanup(func() { _ = listener.Close() })
	driver, err := neo4j.NewDriver(fmt.Sprintf("bolt://127.0.0.1:%d", listener.Addr().(*net.TCPAddr).Port), neo4j.BasicAuth("alice", "secret", ""))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = driver.Close() })
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	t.Cleanup(func() { _ = session.Close() })

	denied, err := session.Run("CALL dbms.scheduler.groups()", nil)
	if err == nil {
		_, err = denied.Consume()
	}
	if neoErr, ok := err.(*neo4j.Neo4jError); !ok || neoErr.Code != "Neo.ClientError.Security.Forbidden" {
		t.Fatalf("scheduler procedure without admin grant returned %v, want Security.Forbidden", err)
	}
	server.rolePrivileges["operator"] = []Privilege{{Effect: "GRANT", Scope: "DBMS", Action: "EXECUTE ADMIN PROCEDURES"}}
	for _, query := range []string{
		"CALL dbms.scheduler.groups() YIELD group, threads RETURN group, threads",
		"CALL dbms.scheduler.jobs() YIELD jobId RETURN jobId",
		"CALL dbms.scheduler.failedJobs() YIELD jobId RETURN jobId",
	} {
		result, err := session.Run(query, nil)
		if err != nil {
			t.Fatalf("authorized Bolt query %q failed: %v", query, err)
		}
		rows, err := result.Collect()
		if err != nil || len(rows) != 0 {
			t.Fatalf("authorized Bolt query %q rows=%#v err=%v; want empty scheduler state", query, rows, err)
		}
	}
}

func TestBoltAuthentication(t *testing.T) {
	uri, cleanup := startAuthServer(t)
	defer cleanup()

	bad, err := neo4j.NewDriver(uri, neo4j.BasicAuth("gql", "wrong", ""))
	if err != nil {
		t.Fatalf("new bad-auth driver: %v", err)
	}
	if err := bad.VerifyConnectivity(); err == nil {
		t.Fatal("bad credentials unexpectedly authenticated")
	} else if neoErr, ok := err.(*neo4j.Neo4jError); !ok || neoErr.Code != "Neo.ClientError.Security.Unauthorized" {
		t.Fatalf("bad credentials returned error %T with code %q, want Neo.ClientError.Security.Unauthorized", err, func() string {
			if neoErr, ok := err.(*neo4j.Neo4jError); ok {
				return neoErr.Code
			}
			return ""
		}())
	}
	_ = bad.Close()

	good, err := neo4j.NewDriver(uri, neo4j.BasicAuth("gql", "secret", ""))
	if err != nil {
		t.Fatalf("new good-auth driver: %v", err)
	}
	defer good.Close()
	if err := good.VerifyConnectivity(); err != nil {
		t.Fatalf("valid credentials rejected: %v", err)
	}
}

func TestBoltRejectsNonStructMessage(t *testing.T) {
	d, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	srv := NewServer(d, "graphdb 1.0")
	serverConn, clientConn := net.Pipe()
	defer clientConn.Close()
	go srv.serveConn(serverConn)

	handshake := make([]byte, 20)
	copy(handshake[:4], []byte{0x60, 0x60, 0xb0, 0x17})
	handshake[7] = 5 // offer Bolt 5.0 in the first slot
	if _, err := clientConn.Write(handshake); err != nil {
		t.Fatal(err)
	}
	var response [4]byte
	if _, err := io.ReadFull(clientConn, response[:]); err != nil {
		t.Fatal(err)
	}

	writer := bufio.NewWriter(clientConn)
	packer := bolt.NewPacker()
	packer.PackString("not-a-bolt-struct")
	if err := bolt.WriteChunk(writer, packer.Bytes()); err != nil {
		t.Fatal(err)
	}
	if err := bolt.WriteEmptyChunk(writer); err != nil {
		t.Fatal(err)
	}
	message, err := bolt.ReadMessage(bufio.NewReader(clientConn))
	if err != nil {
		t.Fatal(err)
	}
	value, err := bolt.NewUnpacker(message).ReadValue()
	if err != nil {
		t.Fatal(err)
	}
	failure, ok := value.(*bolt.PackStruct)
	if !ok || failure.Tag != msgFailure {
		t.Fatalf("response = %#v, want FAILURE struct", value)
	}
	fields, ok := fieldAt(failure, 0).(map[string]any)
	if !ok || fields["code"] != "Neo.ClientError.Request.Invalid" {
		t.Fatalf("failure fields = %#v, want invalid-request code", fieldAt(failure, 0))
	}
}

func TestBoltWirePlanRetainsOrderedRelationshipApply(t *testing.T) {
	d, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	for _, query := range []string{
		`CREATE (:BoltWireOrder {age: 3}), (:BoltWireOrder {age: 1}), (:BoltWireOrder {age: 2})`,
		`CREATE RANGE INDEX bolt_wire_order_age FOR (n:BoltWireOrder) ON (n.age)`,
		`CREATE (:BoltWirePlace)-[:BOLT_WIRE_IN]->(:BoltWireRegion)`,
	} {
		if _, err := d.Query(query); err != nil {
			t.Fatalf("setup %q: %v", query, err)
		}
	}

	serverConn, clientConn := net.Pipe()
	defer clientConn.Close()
	go NewServer(d, "graphdb 1.0").serveConn(serverConn)
	clientReader := bufio.NewReader(clientConn)
	clientWriter := bufio.NewWriter(clientConn)
	handshake := make([]byte, 20)
	copy(handshake[:4], handshakeMagic[:])
	handshake[7] = 5 // offer Bolt 5.0
	if _, err := clientConn.Write(handshake); err != nil {
		t.Fatal(err)
	}
	var version [4]byte
	if _, err := io.ReadFull(clientConn, version[:]); err != nil {
		t.Fatal(err)
	}

	exchange := func(tag byte, fields ...any) *bolt.PackStruct {
		t.Helper()
		packer := bolt.NewPacker()
		packer.PackStructStart(tag, len(fields))
		for _, field := range fields {
			bolt.EncodeValue(packer, field)
		}
		if err := bolt.WriteChunk(clientWriter, packer.Bytes()); err != nil {
			t.Fatalf("write Bolt message 0x%02x: %v", tag, err)
		}
		if err := bolt.WriteEmptyChunk(clientWriter); err != nil {
			t.Fatalf("terminate Bolt message 0x%02x: %v", tag, err)
		}
		if err := clientWriter.Flush(); err != nil {
			t.Fatalf("flush Bolt message 0x%02x: %v", tag, err)
		}
		message, err := bolt.ReadMessage(clientReader)
		if err != nil {
			t.Fatalf("read Bolt response to 0x%02x: %v", tag, err)
		}
		value, err := bolt.NewUnpacker(message).ReadValue()
		if err != nil {
			t.Fatalf("decode Bolt response to 0x%02x: %v", tag, err)
		}
		response, ok := value.(*bolt.PackStruct)
		if !ok || response.Tag != msgSuccess {
			t.Fatalf("response to Bolt message 0x%02x = %#v, want SUCCESS", tag, value)
		}
		return response
	}
	if response := exchange(msgHello, map[string]any{"scheme": "none", "user_agent": "raw-plan-test"}); response.Tag != msgSuccess {
		t.Fatal("HELLO did not succeed")
	}
	query := `EXPLAIN MATCH (n:BoltWireOrder) WHERE n.age >= 1 MATCH (m:BoltWirePlace)-[:BOLT_WIRE_IN]->(r:BoltWireRegion) RETURN n.age AS age ORDER BY age`
	exchange(msgRun, query, map[string]any{}, map[string]any{"db": "gql"})
	response := exchange(msgPullAll)
	metadata, ok := fieldAt(response, 0).(map[string]any)
	if !ok {
		t.Fatalf("PULL summary metadata = %#v", fieldAt(response, 0))
	}
	plan, ok := metadata["plan"].(map[string]any)
	if !ok {
		t.Fatalf("PULL summary omitted a plan: %#v", metadata)
	}
	var contains func(map[string]any, string) bool
	contains = func(operator map[string]any, name string) bool {
		if operator["operatorType"] == name {
			return true
		}
		children, _ := operator["children"].([]any)
		for _, child := range children {
			if nested, ok := child.(map[string]any); ok && contains(nested, name) {
				return true
			}
		}
		return false
	}
	if contains(plan, "Sort") || !contains(plan, "Apply") {
		t.Fatalf("raw Bolt plan = %#v; want Apply without Sort", plan)
	}
	var apply map[string]any
	var locateApply func(map[string]any)
	locateApply = func(operator map[string]any) {
		if operator["operatorType"] == "Apply" {
			apply = operator
			return
		}
		children, _ := operator["children"].([]any)
		for _, child := range children {
			if nested, ok := child.(map[string]any); ok && apply == nil {
				locateApply(nested)
			}
		}
	}
	locateApply(plan)
	children, _ := apply["children"].([]any)
	if apply == nil || len(children) != 2 {
		t.Fatalf("raw Bolt Apply children = %#v, want two correlated inputs", apply)
	}
	outer, outerOK := children[0].(map[string]any)
	inner, innerOK := children[1].(map[string]any)
	if !outerOK || !innerOK || !contains(outer, "NodeIndexSeekByRange") || !contains(inner, "DirectedRelationshipTypeScan") {
		t.Fatalf("raw Bolt Apply branches = %#v; want ordered NodeIndexSeek and relationship type scan", children)
	}
}

func TestAuthenticatedStandaloneShowDatabases(t *testing.T) {
	uri, cleanup := startAuthServer(t)
	defer cleanup()
	drv, err := neo4j.NewDriver(uri, neo4j.BasicAuth("gql", "secret", ""))
	if err != nil {
		t.Fatalf("new driver: %v", err)
	}
	defer drv.Close()
	session := drv.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer session.Close()
	result, err := session.Run("SHOW DATABASES", nil)
	if err != nil {
		t.Fatalf("SHOW DATABASES rejected: %v", err)
	}
	records, err := result.Collect()
	if err != nil {
		t.Fatalf("SHOW DATABASES consume failed: %v", err)
	}
	if len(records) != 1 || records[0].Values[0] != "gql" {
		t.Fatalf("SHOW DATABASES = %#v, want one gql row", records)
	}
}

func TestDatabaseNameFromElementIDOverBoltHonorsDatabaseVisibility(t *testing.T) {
	manager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	if err := manager.Create("analytics"); err != nil {
		t.Fatal(err)
	}
	seed, err := manager.QueryParams("analytics", "CREATE (n:Visible) RETURN elementId(n) AS id", nil)
	if err != nil || seed.RowCount() != 1 {
		t.Fatalf("seed analytics element id: rows=%#v err=%v", seed.Rows, err)
	}
	id := seed.Rows[0][0].(string)
	srv := NewServerWithManagerUsers(manager, "graphdb 1.0", map[string]User{
		"alice": {Password: "secret", Roles: []string{"reader"}},
	})
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go srv.Serve(listener)
	defer listener.Close()
	uri := fmt.Sprintf("bolt://127.0.0.1:%d", listener.Addr().(*net.TCPAddr).Port)
	driver, err := neo4j.NewDriver(uri, neo4j.BasicAuth("alice", "secret", ""))
	if err != nil {
		t.Fatal(err)
	}
	defer driver.Close()
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer session.Close()
	query := "CYPHER 25 RETURN db.nameFromElementId($id) AS name"
	readName := func() any {
		result, err := session.Run(query, map[string]any{"id": id})
		if err != nil {
			t.Fatalf("run name visibility query: %v", err)
		}
		record, err := result.Single()
		if err != nil {
			t.Fatalf("consume name visibility query: %v", err)
		}
		return record.Values[0]
	}
	if got := readName(); got != "analytics" {
		t.Fatalf("built-in reader ACCESS should expose analytics, got %v", got)
	}
	srv.rolePrivileges = map[string][]Privilege{"analyst": {{
		Effect: "GRANT", Scope: "DATABASE", Action: "ACCESS", Graph: "analytics",
	}}}
	srv.rolePrivileges["reader"] = append(srv.rolePrivileges["reader"], Privilege{
		Effect: "DENY", Scope: "DATABASE", Action: "ACCESS", Graph: "analytics",
	})
	if got := readName(); got != nil {
		t.Fatalf("database ACCESS deny did not override built-in reader grant: %#v", got)
	}
}

func TestCypherUseRoutesQueryOverBoltWithoutChangingSessionDatabase(t *testing.T) {
	manager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	if err := manager.Create("analytics"); err != nil {
		t.Fatal(err)
	}
	server := NewServerWithManager(manager, "graphdb 1.0")
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go server.Serve(listener)
	defer listener.Close()
	uri := fmt.Sprintf("bolt://127.0.0.1:%d", listener.Addr().(*net.TCPAddr).Port)
	driver, err := neo4j.NewDriver(uri, neo4j.BasicAuth("alice", "alice-secret", ""))
	if err != nil {
		t.Fatalf("create Alice Bolt driver: %v", err)
	}
	defer driver.Close()
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer session.Close()

	if _, err := session.Run("CREATE (:BoltDefaultOnly)", nil); err != nil {
		t.Fatalf("create in Bolt session database: %v", err)
	}
	if _, err := session.Run("USE analytics CREATE (:BoltAnalyticsOnly)", nil); err != nil {
		t.Fatalf("route Bolt query with USE: %v", err)
	}
	for _, tc := range []struct {
		query string
		want  int64
	}{
		{"MATCH (n:BoltDefaultOnly) RETURN count(n)", 1},
		{"MATCH (n:BoltAnalyticsOnly) RETURN count(n)", 0},
		{"USE analytics MATCH (n:BoltAnalyticsOnly) RETURN count(n)", 1},
	} {
		result, err := session.Run(tc.query, nil)
		if err != nil {
			t.Fatalf("run Bolt query %q: %v", tc.query, err)
		}
		record, err := result.Single()
		if err != nil || record.Values[0] != tc.want {
			t.Fatalf("Bolt query %q = %#v, %v; want %d", tc.query, record, err, tc.want)
		}
	}
}

func TestShowProceduresCatalogUsesDatabaseAccessOverBolt(t *testing.T) {
	d, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	srv := NewServerWithUsers(d, "graphdb 1.0", map[string]User{
		"admin":     {Password: "secret", Roles: []string{"admin"}},
		"alice":     {Password: "secret", Roles: []string{"catalog_reader"}},
		"no_access": {Password: "secret", Roles: []string{"catalog_denied"}},
	})
	admin := &connState{principal: "admin", roles: []string{"admin"}, database: "gql"}
	for _, command := range []string{
		"CREATE ROLE catalog_reader",
		"CREATE ROLE catalog_denied",
		"GRANT ACCESS ON DATABASE gql TO catalog_reader",
		"DENY ACCESS ON DATABASE gql TO catalog_denied",
	} {
		if _, handled, err := srv.executeAdminQueryWithParams(admin, command, nil); err != nil || !handled {
			t.Fatalf("admin command %q: handled=%v err=%v", command, handled, err)
		}
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go srv.Serve(listener)
	defer listener.Close()
	uri := fmt.Sprintf("bolt://127.0.0.1:%d", listener.Addr().(*net.TCPAddr).Port)
	newDriver := func(username string) neo4j.Driver {
		driver, err := neo4j.NewDriver(uri, neo4j.BasicAuth(username, "secret", ""))
		if err != nil {
			t.Fatalf("connect as %s: %v", username, err)
		}
		return driver
	}
	readerDriver := newDriver("alice")
	readerSession := readerDriver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	for _, kind := range []string{"PROCEDURES", "FUNCTIONS"} {
		result, err := readerSession.Run("SHOW "+kind+" YIELD name RETURN count(name) AS n", nil)
		if err != nil {
			t.Fatalf("SHOW %s with database ACCESS over Bolt: %v", kind, err)
		}
		record, err := result.Single()
		if err != nil || record.Values[0].(int64) == 0 {
			t.Fatalf("SHOW %s result=%#v err=%v; expected catalog rows", kind, record, err)
		}
	}
	_ = readerSession.Close()
	_ = readerDriver.Close()

	deniedDriver := newDriver("no_access")
	deniedSession := deniedDriver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	for _, kind := range []string{"PROCEDURES", "FUNCTIONS"} {
		denied, runErr := deniedSession.Run("SHOW "+kind, nil)
		if runErr == nil {
			_, runErr = denied.Consume()
		}
		if runErr == nil {
			t.Errorf("SHOW %s succeeded without database ACCESS", kind)
		}
	}
	_ = deniedSession.Close()
	_ = deniedDriver.Close()
}

func TestShowFunctionsExecutableByUserOverBolt(t *testing.T) {
	d, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	srv := NewServerWithUsers(d, "graphdb 1.0", map[string]User{
		"admin": {Password: "secret", Roles: []string{"admin"}},
		"alice": {Password: "secret", Roles: []string{"analyst"}},
	})
	admin := &connState{principal: "admin", roles: []string{"admin"}, database: "gql"}
	if _, handled, err := srv.executeAdminQueryWithParams(admin, "CREATE ROLE analyst", nil); err != nil || !handled {
		t.Fatalf("create analyst role: handled=%v err=%v", handled, err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go srv.Serve(listener)
	defer listener.Close()
	uri := fmt.Sprintf("bolt://127.0.0.1:%d", listener.Addr().(*net.TCPAddr).Port)
	newAliceDriver := func() neo4j.Driver {
		driver, err := neo4j.NewDriver(uri, neo4j.BasicAuth("alice", "secret", ""))
		if err != nil {
			t.Fatalf("connect as alice: %v", err)
		}
		return driver
	}
	query := "SHOW FUNCTIONS EXECUTABLE BY alice YIELD name, rolesExecution RETURN name, rolesExecution"
	deniedDriver := newAliceDriver()
	deniedSession := deniedDriver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	currentFunctions, err := deniedSession.Run("SHOW FUNCTIONS EXECUTABLE BY CURRENT USER YIELD name", nil)
	if err != nil {
		t.Fatalf("current-user function listing should not require SHOW USER: %v", err)
	}
	currentFunctionRecords, err := currentFunctions.Collect()
	if err != nil || len(currentFunctionRecords) == 0 {
		t.Fatalf("current-user function rows=%#v err=%v", currentFunctionRecords, err)
	}
	currentProcedures, err := deniedSession.Run("SHOW PROCEDURES EXECUTABLE BY CURRENT USER YIELD name", nil)
	if err != nil {
		t.Fatalf("current-user procedure listing should not require SHOW USER: %v", err)
	}
	currentProcedureRecords, err := currentProcedures.Collect()
	if err != nil || len(currentProcedureRecords) == 0 {
		t.Fatalf("current-user procedure rows=%#v err=%v", currentProcedureRecords, err)
	}
	// The self-catalog exemption applies only to the SHOW source. A YIELD
	// continuation is ordinary Cypher and must still enforce graph privileges.
	for _, query := range []string{
		"SHOW FUNCTIONS EXECUTABLE BY CURRENT USER YIELD name MATCH (n) RETURN n",
		"SHOW FUNCTIONS EXECUTABLE BY CURRENT USER YIELD name CREATE (:ExecutableCatalogPrivilegeBypass)",
		"SHOW PROCEDURES EXECUTABLE BY CURRENT USER YIELD name MATCH (n) RETURN n",
		"SHOW PROCEDURES EXECUTABLE BY CURRENT USER YIELD name CREATE (:ExecutableCatalogPrivilegeBypass)",
		"SHOW FUNCTIONS EXECUTABLE YIELD name MATCH (n) RETURN n",
		"SHOW FUNCTIONS EXECUTABLE YIELD name CREATE (:ExecutableCatalogPrivilegeBypass)",
		"SHOW PROCEDURES EXECUTABLE YIELD name MATCH (n) RETURN n",
		"SHOW PROCEDURES EXECUTABLE YIELD name CREATE (:ExecutableCatalogPrivilegeBypass)",
	} {
		result, queryErr := deniedSession.Run(query, nil)
		if queryErr == nil {
			_, queryErr = result.Consume()
		}
		if queryErr == nil {
			t.Errorf("current-user executable catalog continuation unexpectedly succeeded without graph privileges: %s", query)
		}
	}
	denied, err := deniedSession.Run(query, nil)
	if err == nil {
		_, err = denied.Consume()
	}
	_ = deniedSession.Close()
	_ = deniedDriver.Close()
	if err == nil {
		t.Fatal("named-user function listing succeeded without SHOW USER")
	}
	deniedProcedureDriver := newAliceDriver()
	deniedProcedureSession := deniedProcedureDriver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	deniedProcedures, err := deniedProcedureSession.Run("SHOW PROCEDURES EXECUTABLE BY alice YIELD name", nil)
	if err == nil {
		_, err = deniedProcedures.Consume()
	}
	_ = deniedProcedureSession.Close()
	_ = deniedProcedureDriver.Close()
	if err == nil {
		t.Fatal("named-user procedure listing succeeded without SHOW USER")
	}
	if _, handled, err := srv.executeAdminQueryWithParams(admin, "GRANT SHOW USER ON DBMS TO analyst", nil); err != nil || !handled {
		t.Fatalf("grant SHOW USER: handled=%v err=%v", handled, err)
	}
	driver := newAliceDriver()
	defer driver.Close()
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer session.Close()
	result, err := session.Run(query, nil)
	if err != nil {
		t.Fatalf("named-user executable function query over Bolt: %v", err)
	}
	records, err := result.Collect()
	if err != nil || len(records) == 0 {
		t.Fatalf("named-user function records=%#v err=%v", records, err)
	}
	if value := records[0].Values[1]; value != nil {
		t.Fatalf("rolesExecution visible without SHOW ROLE: %#v", value)
	}
	procedureQuery := "SHOW PROCEDURES EXECUTABLE BY alice YIELD name, rolesExecution RETURN name, rolesExecution"
	procedureResult, err := session.Run(procedureQuery, nil)
	if err != nil {
		t.Fatalf("named-user executable procedure query over Bolt: %v", err)
	}
	procedureRecords, err := procedureResult.Collect()
	if err != nil || len(procedureRecords) == 0 || procedureRecords[0].Values[1] != nil {
		t.Fatalf("named-user procedure records=%#v err=%v", procedureRecords, err)
	}
}

func TestCreateOrReplaceAuthRuleAuthorizationOverBolt(t *testing.T) {
	database, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	server := NewServerWithUsers(database, "gql", map[string]User{
		"admin":  {Password: "admin-secret", Roles: []string{"admin"}},
		"editor": {Password: "editor-secret", Roles: []string{"rule_editor"}},
	})
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go server.Serve(listener)
	defer listener.Close()
	uri := fmt.Sprintf("bolt://127.0.0.1:%d", listener.Addr().(*net.TCPAddr).Port)
	open := func(username, password string) neo4j.Driver {
		t.Helper()
		driver, err := neo4j.NewDriver(uri, neo4j.BasicAuth(username, password, ""))
		if err != nil {
			t.Fatalf("create %s driver: %v", username, err)
		}
		return driver
	}
	adminDriver := open("admin", "admin-secret")
	defer adminDriver.Close()
	admin := adminDriver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer admin.Close()
	for _, query := range []string{
		"CREATE ROLE rule_editor",
		"CREATE AUTH RULE finance SET CONDITION true",
		"GRANT ROLE reader TO AUTH RULE finance",
	} {
		result, err := admin.Run(query, nil)
		if err != nil {
			t.Fatalf("admin RUN %q: %v", query, err)
		}
		if _, err := result.Consume(); err != nil {
			t.Fatalf("admin consume %q: %v", query, err)
		}
	}
	editorDriver := open("editor", "editor-secret")
	defer editorDriver.Close()
	editor := editorDriver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer editor.Close()
	query := "CREATE OR REPLACE AUTH RULE finance SET CONDITION false SET ENABLED true"
	denied, err := editor.Run(query, nil)
	if err == nil {
		_, err = denied.Consume()
	}
	if err == nil {
		t.Fatal("CREATE OR REPLACE AUTH RULE over Bolt bypassed CREATE AUTH RULE authorization")
	}
	if roles := server.authRules["finance"].Roles; len(roles) != 1 || roles[0] != "reader" {
		t.Fatalf("unauthorized auth-rule replacement changed assignments: %#v", roles)
	}
	grant, err := admin.Run("GRANT CREATE AUTH RULE ON DBMS TO rule_editor", nil)
	if err != nil {
		t.Fatalf("grant CREATE AUTH RULE: %v", err)
	}
	if _, err := grant.Consume(); err != nil {
		t.Fatalf("consume CREATE AUTH RULE grant: %v", err)
	}
	stillDenied, err := editor.Run(query, nil)
	if err == nil {
		_, err = stillDenied.Consume()
	}
	if err == nil {
		t.Fatal("CREATE AUTH RULE grant alone authorized OR REPLACE without DROP AUTH RULE")
	}
	if roles := server.authRules["finance"].Roles; len(roles) != 1 || roles[0] != "reader" {
		t.Fatalf("replacement without DROP AUTH RULE changed assignments: %#v", roles)
	}
	grantDrop, err := admin.Run("GRANT DROP AUTH RULE ON DBMS TO rule_editor", nil)
	if err != nil {
		t.Fatalf("grant DROP AUTH RULE: %v", err)
	}
	if _, err := grantDrop.Consume(); err != nil {
		t.Fatalf("consume DROP AUTH RULE grant: %v", err)
	}
	replaced, err := editor.Run(query, nil)
	if err != nil {
		t.Fatalf("authorized auth-rule replacement over Bolt: %v", err)
	}
	if _, err := replaced.Consume(); err != nil {
		t.Fatalf("consume authorized auth-rule replacement: %v", err)
	}
	if rule := server.authRules["finance"]; rule.Condition != "false" || !rule.Enabled || len(rule.Roles) != 0 {
		t.Fatalf("Bolt OR REPLACE did not replace rule and clear assignments: %#v", rule)
	}
}

func TestNativeAuthRulesOverBolt(t *testing.T) {
	d, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	srv := NewServerWithUsers(d, "graphdb 1.0", map[string]User{
		"admin": {Password: "admin-secret", Roles: []string{"admin"}},
		"alice": {Password: "alice-secret"},
		"bob":   {Password: "bob-secret"},
	})
	if err := srv.ConfigureABACAuthorizationProviders("native"); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go srv.Serve(listener)
	defer listener.Close()
	uri := fmt.Sprintf("bolt://127.0.0.1:%d", listener.Addr().(*net.TCPAddr).Port)
	open := func(username, password string) neo4j.Driver {
		t.Helper()
		driver, err := neo4j.NewDriver(uri, neo4j.BasicAuth(username, password, ""))
		if err != nil {
			t.Fatalf("create %s driver: %v", username, err)
		}
		if err := driver.VerifyConnectivity(); err != nil {
			_ = driver.Close()
			t.Fatalf("connect %s over Bolt: %v", username, err)
		}
		return driver
	}
	adminDriver := open("admin", "admin-secret")
	defer adminDriver.Close()
	adminSession := adminDriver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer adminSession.Close()
	setup := []struct {
		query  string
		params map[string]any
	}{
		{query: "CREATE AUTH RULE finance SET CONDITION 'finance' IN abac.native.user_tags() AND datetime.transaction('UTC').year >= 1 SET ENABLED true"},
		{query: "GRANT ROLE reader TO AUTH RULE finance"},
		{query: "ALTER USER alice SET TAGS $tags", params: map[string]any{"tags": []string{"finance"}}},
		{query: "CREATE USER carol SET PASSWORD 'carol-secret' CHANGE NOT REQUIRED SET TAGS $tags", params: map[string]any{"tags": []string{"finance", "auditor"}}},
		{query: "CREATE ROLE finance_analyst"},
		{query: "CREATE ROLE compliance_auditor"},
		{query: "CREATE ROLE auth_rule_inspector"},
		{query: "GRANT ROLES finance_analyst, compliance_auditor TO alice, carol"},
		{query: "GRANT SHOW ROLE ON DBMS TO auth_rule_inspector"},
		{query: "GRANT ROLE auth_rule_inspector TO bob"},
	}
	for _, item := range setup {
		result, err := adminSession.Run(item.query, item.params)
		if err != nil {
			t.Fatalf("Bolt admin query %q: %v", item.query, err)
		}
		if _, err := result.Consume(); err != nil {
			t.Fatalf("consume Bolt admin query %q: %v", item.query, err)
		}
	}
	parameterizedRules, err := adminSession.Run(
		"SHOW AUTH RULES YIELD name, condition, enabled WHERE name = $ruleName RETURN name, condition, enabled",
		map[string]any{"ruleName": "finance"},
	)
	if err != nil {
		t.Fatalf("SHOW AUTH RULES parameterized WHERE over Bolt: %v", err)
	}
	parameterizedRuleRecords, err := parameterizedRules.Collect()
	wantFinanceCondition := "'finance' IN abac.native.user_tags() AND datetime.transaction('UTC').year >= 1"
	if err != nil || len(parameterizedRuleRecords) != 1 ||
		parameterizedRuleRecords[0].Values[0] != "finance" ||
		parameterizedRuleRecords[0].Values[1] != wantFinanceCondition ||
		parameterizedRuleRecords[0].Values[2] != true {
		t.Fatalf("SHOW AUTH RULES parameterized WHERE records=%#v err=%v", parameterizedRuleRecords, err)
	}
	invalidRule, err := adminSession.Run("CREATE AUTH RULE invalid_boolean SET CONDITION NOT 1", nil)
	if err != nil {
		t.Fatalf("Bolt CREATE AUTH RULE rejected deferred non-boolean condition: %v", err)
	}
	if _, err := invalidRule.Consume(); err != nil {
		t.Fatalf("consume CREATE AUTH RULE with deferred condition: %v", err)
	}
	invalidAlter, err := adminSession.Run("ALTER AUTH RULE invalid_boolean SET CONDITION true AND 1", nil)
	if err != nil {
		t.Fatalf("Bolt ALTER AUTH RULE rejected deferred non-boolean condition: %v", err)
	}
	if _, err := invalidAlter.Consume(); err != nil {
		t.Fatalf("consume ALTER AUTH RULE with deferred condition: %v", err)
	}
	ruleAfterAlter, err := adminSession.Run("SHOW AUTH RULES YIELD name, condition WHERE name = 'invalid_boolean' RETURN condition", nil)
	if err != nil {
		t.Fatalf("SHOW auth rule after deferred alteration: %v", err)
	}
	ruleAfterAlterRecord, err := ruleAfterAlter.Single()
	if err != nil || ruleAfterAlterRecord.Values[0] != "true AND 1" {
		t.Fatalf("ALTER AUTH RULE did not store deferred condition: record=%#v err=%v", ruleAfterAlterRecord, err)
	}
	if authRuleMatchesContext(AuthRule{Condition: "true AND 1", Enabled: true}, nil, nil) {
		t.Fatal("non-boolean auth-rule condition did not fail closed")
	}
	invalidRuleDrop, err := adminSession.Run("DROP AUTH RULE invalid_boolean", nil)
	if err != nil {
		t.Fatalf("DROP temporary auth rule after deferred-evaluation check: %v", err)
	}
	if _, err := invalidRuleDrop.Consume(); err != nil {
		t.Fatalf("consume DROP temporary auth rule: %v", err)
	}
	implicitYieldRules, err := adminSession.Run("SHOW AUTH RULES WHERE name = 'finance'", nil)
	if err != nil {
		t.Fatalf("SHOW AUTH RULES with WHERE and no YIELD over Bolt: %v", err)
	}
	implicitYieldRecords, err := implicitYieldRules.Collect()
	if err != nil || len(implicitYieldRecords) != 1 || implicitYieldRecords[0].Values[0] != "finance" {
		t.Fatalf("SHOW AUTH RULES implicit-YIELD rows = %#v, err=%v", implicitYieldRecords, err)
	}
	commandFilter, err := adminSession.Run("SHOW AUTH RULES AS COMMANDS WHERE command CONTAINS 'finance'", nil)
	if err != nil {
		t.Fatalf("SHOW AUTH RULES AS COMMANDS with WHERE and no YIELD over Bolt: %v", err)
	}
	commandRecords, err := commandFilter.Collect()
	if err != nil || len(commandRecords) != 1 || !strings.Contains(commandRecords[0].Values[0].(string), "finance") {
		t.Fatalf("SHOW AUTH RULES AS COMMANDS implicit-YIELD rows = %#v, err=%v", commandRecords, err)
	}
	authRulePrivileges, err := adminSession.Run("SHOW AUTH RULE finance PRIVILEGES YIELD authRule, role, action WHERE role = 'reader' AND action = 'match' RETURN authRule, role, action", nil)
	if err != nil {
		t.Fatalf("SHOW AUTH RULE PRIVILEGES over Bolt: %v", err)
	}
	authRulePrivilegeRecords, err := authRulePrivileges.Collect()
	if err != nil || len(authRulePrivilegeRecords) == 0 {
		t.Fatalf("SHOW AUTH RULE PRIVILEGES Bolt records=%#v err=%v", authRulePrivilegeRecords, err)
	}
	for _, record := range authRulePrivilegeRecords {
		if !reflect.DeepEqual(record.Values, []any{"finance", "reader", "match"}) {
			t.Fatalf("SHOW AUTH RULE PRIVILEGES Bolt row = %#v", record.Values)
		}
	}
	authRuleCommands, err := adminSession.Run("SHOW AUTH RULE finance PRIVILEGES AS COMMANDS", nil)
	if err != nil {
		t.Fatalf("SHOW AUTH RULE PRIVILEGES AS COMMANDS over Bolt: %v", err)
	}
	authRuleCommandRecords, err := authRuleCommands.Collect()
	wantAuthRuleCommandKeys := []string{"command", "authRules"}
	if err != nil || len(authRuleCommandRecords) == 0 || !reflect.DeepEqual(authRuleCommandRecords[0].Keys, wantAuthRuleCommandKeys) {
		t.Fatalf("SHOW AUTH RULE PRIVILEGES AS COMMANDS Bolt records=%#v err=%v; want keys %v", authRuleCommandRecords, err, wantAuthRuleCommandKeys)
	}
	authRuleDetails, err := adminSession.Run("SHOW AUTH RULE finance PRIVILEGES AS COMMANDS YIELD *", nil)
	if err != nil {
		t.Fatalf("SHOW AUTH RULE PRIVILEGES AS COMMANDS YIELD * over Bolt: %v", err)
	}
	authRuleDetailRecords, err := authRuleDetails.Collect()
	wantAuthRuleDetailKeys := []string{"command", "access", "action", "roles", "immutable", "authRules"}
	if err != nil || len(authRuleDetailRecords) == 0 || !reflect.DeepEqual(authRuleDetailRecords[0].Keys, wantAuthRuleDetailKeys) {
		t.Fatalf("SHOW AUTH RULE PRIVILEGES AS COMMANDS YIELD * Bolt records=%#v err=%v; want keys %v", authRuleDetailRecords, err, wantAuthRuleDetailKeys)
	}
	roleRows, err := adminSession.Run("SHOW USERS YIELD user, roles WHERE user IN ['alice', 'carol'] RETURN user, roles ORDER BY user", nil)
	if err != nil {
		t.Fatalf("multi-user GRANT ROLE over Bolt: %v", err)
	}
	roleRecords, err := roleRows.Collect()
	if err != nil || len(roleRecords) != 2 {
		t.Fatalf("multi-user role assignment rows=%#v err=%v", roleRecords, err)
	}
	for _, record := range roleRecords {
		roles, ok := record.Values[1].([]any)
		if !ok || len(roles) != 2 || roles[0] != "compliance_auditor" || roles[1] != "finance_analyst" {
			t.Fatalf("multi-user Bolt role assignment for %v = %#v", record.Values[0], record.Values[1])
		}
	}

	inspectorDriver := open("bob", "bob-secret")
	defer inspectorDriver.Close()
	inspectorSession := inspectorDriver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer inspectorSession.Close()
	unauthorizedAssignments, err := inspectorSession.Run("SHOW ROLES WITH AUTH RULES", nil)
	if err == nil {
		_, err = unauthorizedAssignments.Consume()
	}
	if err == nil {
		t.Fatal("SHOW ROLES WITH AUTH RULES succeeded with SHOW ROLE but without SHOW AUTH RULE")
	}
	grantAuthRuleVisibility, err := adminSession.Run("GRANT SHOW AUTH RULE ON DBMS TO auth_rule_inspector", nil)
	if err != nil {
		t.Fatalf("grant SHOW AUTH RULE over Bolt: %v", err)
	}
	if _, err := grantAuthRuleVisibility.Consume(); err != nil {
		t.Fatalf("consume SHOW AUTH RULE grant: %v", err)
	}
	assignments, err := inspectorSession.Run("SHOW POPULATED ROLES WITH AUTH RULES YIELD role, authRule WHERE authRule = 'finance' RETURN role, authRule ORDER BY role", nil)
	if err != nil {
		t.Fatalf("SHOW ROLES WITH AUTH RULES over Bolt: %v", err)
	}
	assignmentRecords, err := assignments.Collect()
	if err != nil || len(assignmentRecords) != 1 || !reflect.DeepEqual(assignmentRecords[0].Values, []any{"reader", "finance"}) {
		t.Fatalf("SHOW ROLES WITH AUTH RULES Bolt rows=%#v err=%v", assignmentRecords, err)
	}
	updateRule, err := adminSession.Run("ALTER AUTH RULE finance SET CONDITION size(abac.native.user_tags()) > 0 AND allReduce(total = 0, tag IN abac.native.user_tags() | total + size(tag), total >= 7)", nil)
	if err != nil {
		t.Fatalf("ALTER AUTH RULE with allReduce over Bolt: %v", err)
	}
	if _, err := updateRule.Consume(); err != nil {
		t.Fatalf("consume ALTER AUTH RULE with allReduce: %v", err)
	}

	for _, credentials := range [][2]string{{"alice", "alice-secret"}, {"bob", "bob-secret"}, {"carol", "carol-secret"}} {
		username, password := credentials[0], credentials[1]
		driver := open(username, password)
		session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
		result, err := session.Run("SHOW INDEXES", nil)
		if username == "alice" || username == "carol" {
			if err != nil {
				t.Fatalf("tag-matched alice could not run SHOW INDEXES over Bolt: %v", err)
			}
			if _, err := result.Consume(); err != nil {
				t.Fatalf("consume Alice SHOW INDEXES: %v", err)
			}
		} else {
			if err == nil {
				_, err = result.Consume()
			}
			if err == nil {
				t.Fatal("untagged Bob unexpectedly ran SHOW INDEXES over Bolt")
			}
		}
		_ = session.Close()
		_ = driver.Close()
	}
}

func TestNativeAuthRuleTagChangesRefreshRolesOnOpenBoltSession(t *testing.T) {
	d, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	srv := NewServerWithUsers(d, "graphdb 1.0", map[string]User{
		"admin": {Password: "admin-secret", Roles: []string{"admin"}},
		"alice": {Password: "alice-secret"},
	})
	if err := srv.ConfigureABACAuthorizationProviders("native"); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go srv.Serve(listener)
	defer listener.Close()
	uri := fmt.Sprintf("bolt://127.0.0.1:%d", listener.Addr().(*net.TCPAddr).Port)
	open := func(username, password string) neo4j.Driver {
		t.Helper()
		driver, err := neo4j.NewDriver(uri, neo4j.BasicAuth(username, password, ""))
		if err != nil {
			t.Fatalf("create %s driver: %v", username, err)
		}
		if err := driver.VerifyConnectivity(); err != nil {
			_ = driver.Close()
			t.Fatalf("connect %s over Bolt: %v", username, err)
		}
		return driver
	}
	adminDriver := open("admin", "admin-secret")
	defer adminDriver.Close()
	adminSession := adminDriver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer adminSession.Close()
	for _, query := range []string{
		"CREATE AUTH RULE finance SET CONDITION 'finance' IN abac.native.user_tags()",
		"GRANT ROLE reader TO AUTH RULE finance",
		"ALTER USER alice SET TAGS ['finance']",
	} {
		result, err := adminSession.Run(query, nil)
		if err != nil {
			t.Fatalf("setup query %q: %v", query, err)
		}
		if _, err := result.Consume(); err != nil {
			t.Fatalf("consume setup query %q: %v", query, err)
		}
	}

	aliceDriver := open("alice", "alice-secret")
	defer aliceDriver.Close()
	aliceSession := aliceDriver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer aliceSession.Close()
	runAlice := func(wantSuccess bool, phase string) {
		t.Helper()
		result, err := aliceSession.Run("SHOW INDEXES", nil)
		if err == nil {
			_, err = result.Consume()
		}
		if wantSuccess && err != nil {
			t.Fatalf("%s: authorized query failed on the existing Bolt session: %v", phase, err)
		}
		if !wantSuccess && err == nil {
			t.Fatalf("%s: revoked role remained active on the existing Bolt session", phase)
		}
	}
	runAlice(true, "initial finance tag")

	for _, update := range []struct {
		query       string
		wantSuccess bool
		phase       string
	}{
		{"ALTER USER alice SET TAGS ['engineering']", false, "tag removal takes effect at next transaction"},
		{"ALTER USER alice ADD TAGS ['finance']", true, "tag addition takes effect at next transaction"},
	} {
		result, err := adminSession.Run(update.query, nil)
		if err != nil {
			t.Fatalf("%s: %v", update.phase, err)
		}
		if _, err := result.Consume(); err != nil {
			t.Fatalf("consume %s: %v", update.phase, err)
		}
		runAlice(update.wantSuccess, update.phase)
	}
}

func TestShowIndexGeneralCypherPipelineOverBolt(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()
	driver := newDriver(t, uri)
	defer driver.Close()
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer session.Close()

	if result, err := session.Run(`CREATE RANGE INDEX person_name FOR (n:Person) ON (n.name)`, nil); err != nil {
		t.Fatal(err)
	} else if _, err := result.Consume(); err != nil {
		t.Fatal(err)
	}
	result, err := session.Run(`SHOW RANGE INDEXES YIELD name AS indexName WITH indexName UNWIND [indexName, indexName + "-copy"] AS expanded RETURN expanded ORDER BY expanded`, nil)
	if err != nil {
		t.Fatalf("run SHOW general pipeline over Bolt: %v", err)
	}
	records, err := result.Collect()
	if err != nil || len(records) != 2 || records[0].Values[0] != "person_name" || records[1].Values[0] != "person_name-copy" {
		t.Fatalf("SHOW pipeline Bolt rows = %#v, err=%v", records, err)
	}
	wildcard, err := session.Run(`SHOW INDEXES YIELD * RETURN name ORDER BY name LIMIT 1`, nil)
	if err != nil {
		t.Fatalf("SHOW INDEXES YIELD * general pipeline over Bolt: %v", err)
	}
	wildcardRecord, err := wildcard.Single()
	if err != nil || wildcardRecord.Values[0] == nil {
		t.Fatalf("SHOW INDEXES YIELD * result = %#v err=%v", wildcardRecord, err)
	}
	write, err := session.Run(`SHOW INDEXES YIELD name CREATE (:Injected {indexName: name})`, nil)
	if err != nil {
		t.Fatalf("SHOW INDEXES graph continuation over Bolt: %v", err)
	}
	if _, err := write.Consume(); err != nil {
		t.Fatalf("consume SHOW INDEXES graph continuation: %v", err)
	}
	check, err := session.Run(`MATCH (n:Injected) RETURN count(n)`, nil)
	if err != nil {
		t.Fatal(err)
	}
	count, err := check.Single()
	if err != nil || count.Values[0].(int64) <= 0 {
		t.Fatalf("SHOW pipeline did not execute its graph continuation: %#v err=%v", count, err)
	}
}

func TestLoadCSVPrivilegesEnforceAllDataAndCIDROverBolt(t *testing.T) {
	database, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	csvPath := filepath.Join(t.TempDir(), "load.csv")
	if err := os.WriteFile(csvPath, []byte("name\nAda\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	file := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "name\nAda\n")
	}))
	defer file.Close()
	server := NewServerWithUsers(database, "graphdb 1.0", map[string]User{
		"admin":      {Password: "admin-secret", Roles: []string{"admin"}},
		"fileloader": {Password: "file-secret", Roles: []string{"file_loader"}},
		"cidrloader": {Password: "cidr-secret", Roles: []string{"cidr_loader"}},
	})
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go server.Serve(listener)
	defer listener.Close()
	uri := fmt.Sprintf("bolt://127.0.0.1:%d", listener.Addr().(*net.TCPAddr).Port)
	open := func(user, password string) neo4j.Driver {
		t.Helper()
		driver, err := neo4j.NewDriver(uri, neo4j.BasicAuth(user, password, ""))
		if err != nil {
			t.Fatalf("create %s Bolt driver: %v", user, err)
		}
		return driver
	}
	adminDriver := open("admin", "admin-secret")
	defer adminDriver.Close()
	admin := adminDriver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer admin.Close()
	for _, query := range []string{"CREATE ROLE file_loader", "CREATE ROLE cidr_loader"} {
		result, err := admin.Run(query, nil)
		if err != nil {
			t.Fatalf("admin RUN %q: %v", query, err)
		}
		if _, err := result.Consume(); err != nil {
			t.Fatalf("admin consume %q: %v", query, err)
		}
	}

	fileDriver := open("fileloader", "file-secret")
	defer fileDriver.Close()
	fileSession := fileDriver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer fileSession.Close()
	query := "LOAD CSV WITH HEADERS FROM $source AS row RETURN row.name AS name"
	assertLoad := func(session neo4j.Session, source string, wantError bool) {
		t.Helper()
		result, runErr := session.Run(query, map[string]any{"source": source})
		var records []*neo4j.Record
		if runErr == nil {
			records, runErr = result.Collect()
		}
		if (runErr != nil) != wantError {
			t.Fatalf("LOAD CSV source %q error=%v, wantError=%v", source, runErr, wantError)
		}
		if !wantError {
			if len(records) != 1 || records[0].Values[0] != "Ada" {
				t.Fatalf("LOAD CSV source %q records=%#v", source, records)
			}
		}
	}
	assertLoad(fileSession, csvPath, false) // PUBLIC has LOAD ON ALL DATA by default.
	publicPrivileges, err := admin.Run("SHOW ROLE PUBLIC PRIVILEGES AS COMMANDS", nil)
	if err != nil {
		t.Fatalf("show PUBLIC privileges: %v", err)
	}
	publicCommands, err := publicPrivileges.Collect()
	if err != nil {
		t.Fatal(err)
	}
	wantPublicCommands := map[string]bool{
		"GRANT ACCESS ON HOME DATABASE TO public":                 false,
		"GRANT EXECUTE PROCEDURE * ON DBMS TO public":             false,
		"GRANT EXECUTE USER DEFINED FUNCTION * ON DBMS TO public": false,
		"GRANT LOAD ON ALL DATA TO public":                        false,
	}
	for _, record := range publicCommands {
		command, _ := record.Values[0].(string)
		if _, exists := wantPublicCommands[command]; exists {
			wantPublicCommands[command] = true
		}
	}
	if len(publicCommands) != len(wantPublicCommands) {
		t.Fatalf("unexpected default PUBLIC privilege: %#v", publicCommands)
	}
	for command, seen := range wantPublicCommands {
		if !seen {
			t.Errorf("PUBLIC privileges omitted %q: %#v", command, publicCommands)
		}
	}
	userPrivileges, err := admin.Run("SHOW USERS fileloader PRIVILEGES AS COMMANDS", nil)
	if err != nil {
		t.Fatalf("show user privileges: %v", err)
	}
	effectiveCommands, err := userPrivileges.Collect()
	if err != nil {
		t.Fatal(err)
	}
	for _, record := range effectiveCommands {
		command, _ := record.Values[0].(string)
		if _, exists := wantPublicCommands[command]; exists {
			wantPublicCommands[command] = true
		}
	}
	for command, seen := range wantPublicCommands {
		if !seen {
			t.Errorf("PUBLIC privilege missing from user privilege view: %q in %#v", command, effectiveCommands)
		}
	}
	revokePublic, err := admin.Run("REVOKE GRANT LOAD ON ALL DATA FROM PUBLIC", nil)
	if err != nil {
		t.Fatalf("revoke PUBLIC LOAD grant: %v", err)
	}
	if _, err := revokePublic.Consume(); err != nil {
		t.Fatal(err)
	}
	assertLoad(fileSession, csvPath, true)
	grantAll, err := admin.Run("GRANT LOAD ON ALL DATA TO file_loader", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := grantAll.Consume(); err != nil {
		t.Fatal(err)
	}
	assertLoad(fileSession, csvPath, false)
	denyAll, err := admin.Run("DENY LOAD ON ALL DATA TO file_loader", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := denyAll.Consume(); err != nil {
		t.Fatal(err)
	}
	assertLoad(fileSession, csvPath, true)

	cidrDriver := open("cidrloader", "cidr-secret")
	defer cidrDriver.Close()
	cidrSession := cidrDriver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer cidrSession.Close()
	assertLoad(cidrSession, file.URL, true)
	grantCIDR, err := admin.Run("GRANT LOAD ON CIDR '127.0.0.1/32' TO cidr_loader", nil)
	if err != nil {
		t.Fatalf("grant CIDR LOAD privilege: %v", err)
	}
	if _, err := grantCIDR.Consume(); err != nil {
		t.Fatal(err)
	}
	rolePrivileges, err := admin.Run("SHOW ROLE cidr_loader PRIVILEGES AS COMMANDS", nil)
	if err != nil {
		t.Fatalf("show CIDR privilege command: %v", err)
	}
	privilegeRecords, err := rolePrivileges.Collect()
	if err != nil {
		t.Fatal(err)
	}
	if len(privilegeRecords) != 1 || privilegeRecords[0].Values[0] != "GRANT LOAD ON CIDR '127.0.0.1/32' TO cidr_loader" {
		t.Fatalf("unexpected rendered CIDR privilege: %#v", privilegeRecords)
	}
	assertLoad(cidrSession, file.URL, false)
	assertLoad(cidrSession, "http://192.0.2.1/not-fetched.csv", true)
	denyCIDR, err := admin.Run("DENY LOAD ON CIDR '127.0.0.1/32' TO cidr_loader", nil)
	if err != nil {
		t.Fatalf("deny CIDR LOAD privilege: %v", err)
	}
	if _, err := denyCIDR.Consume(); err != nil {
		t.Fatal(err)
	}
	assertLoad(cidrSession, file.URL, true)
	revokeDeny, err := admin.Run("REVOKE DENY LOAD ON CIDR '127.0.0.1/32' FROM cidr_loader", nil)
	if err != nil {
		t.Fatalf("revoke CIDR LOAD deny: %v", err)
	}
	if _, err := revokeDeny.Consume(); err != nil {
		t.Fatal(err)
	}
	assertLoad(cidrSession, file.URL, false)
	revokeGrant, err := admin.Run("REVOKE GRANT LOAD ON CIDR '127.0.0.1/32' FROM cidr_loader", nil)
	if err != nil {
		t.Fatalf("revoke CIDR LOAD grant: %v", err)
	}
	if _, err := revokeGrant.Consume(); err != nil {
		t.Fatal(err)
	}
	assertLoad(cidrSession, file.URL, true)
	reopened := NewServerWithUsers(database, "graphdb 1.0", map[string]User{
		"admin":      {Password: "admin-secret", Roles: []string{"admin"}},
		"fileloader": {Password: "file-secret", Roles: []string{"file_loader"}},
		"cidrloader": {Password: "cidr-secret", Roles: []string{"cidr_loader"}},
	})
	if _, err := reopened.authorizeLoadCSVSource(&connState{principal: "cidrloader", roles: []string{"reader", "cidr_loader"}}, file.URL); err == nil {
		t.Fatal("revoked PUBLIC LOAD grant was restored after auth catalog reopen")
	}
}

func TestAuthenticatedDynamicTokenAuthorization(t *testing.T) {
	d, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := d.Query(`CREATE (:Existing {name: "Ada"})-[:KnownType]->(:Existing), (:ExistingExpr)`); err != nil {
		t.Fatal(err)
	}
	srv := NewServerWithUsers(d, "graphdb 1.0", map[string]User{
		"editor":    {Password: "secret", Roles: []string{"editor"}},
		"publisher": {Password: "publisher-secret", Roles: []string{"publisher"}},
	})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go srv.Serve(ln)
	defer ln.Close()
	drv, err := neo4j.NewDriver(fmt.Sprintf("bolt://127.0.0.1:%d", ln.Addr().(*net.TCPAddr).Port), neo4j.BasicAuth("editor", "secret", ""))
	if err != nil {
		t.Fatal(err)
	}
	defer drv.Close()
	if err := drv.VerifyConnectivity(); err != nil {
		t.Fatal(err)
	}
	session := drv.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer session.Close()
	if _, err := session.Run(
		"WITH $label AS label, $typ AS typ CREATE (a:$(label))-[:$(typ)]->(b:$(label))",
		map[string]any{"label": "Existing", "typ": "KnownType"},
	); err != nil {
		t.Fatalf("existing dynamic tokens rejected: %v", err)
	}
	result, err := session.Run(
		`CYPHER 25 WITH $prefix AS prefix CREATE (n:$(toString(prefix) || "Expr")) RETURN labels(n) AS labels`,
		map[string]any{"prefix": "Existing"},
	)
	if err != nil {
		t.Fatalf("computed dynamic token expression rejected: %v", err)
	}
	records, err := result.Collect()
	if err != nil || len(records) != 1 || !reflect.DeepEqual(records[0].Values[0], []any{"ExistingExpr"}) {
		t.Fatalf("computed dynamic token result = %#v, err=%v; want ExistingExpr", records, err)
	}
	if _, err := session.Run(
		"WITH $label AS label CREATE (n:$(label))",
		map[string]any{"label": "NewDynamic"},
	); err == nil {
		t.Fatal("editor unexpectedly created a new dynamic label")
	}
	if _, err := session.Run(`MATCH (n:Existing) SET n[$key] = $value`, map[string]any{"key": "name", "value": "Grace"}); err != nil {
		t.Fatalf("editor could not update a pre-existing dynamic property key: %v", err)
	}
	if _, err := session.Run(`MATCH (n:Existing) SET n[$key] = $value`, map[string]any{"key": "newDynamicKey", "value": "blocked"}); err == nil {
		t.Fatal("editor unexpectedly introduced a new dynamic property key")
	}
	verify, err := session.Run(`MATCH (n:Existing) RETURN n.name, n.newDynamicKey`, nil)
	if err != nil {
		t.Fatal(err)
	}
	verified, err := verify.Collect()
	if err != nil || len(verified) != 4 {
		t.Fatalf("verify dynamic-property authorization: rows=%#v err=%v", verified, err)
	}
	for _, record := range verified {
		if record.Values[0] != "Grace" || record.Values[1] != nil {
			t.Fatalf("dynamic-property authorization mutated unexpected values: %#v", record.Values)
		}
	}
	publisherDriver, err := neo4j.NewDriver(fmt.Sprintf("bolt://127.0.0.1:%d", ln.Addr().(*net.TCPAddr).Port), neo4j.BasicAuth("publisher", "publisher-secret", ""))
	if err != nil {
		t.Fatal(err)
	}
	defer publisherDriver.Close()
	publisherSession := publisherDriver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer publisherSession.Close()
	if _, err := publisherSession.Run(`MATCH (n:Existing) SET n[$key] = $value`, map[string]any{"key": "newDynamicKey", "value": "publisher"}); err != nil {
		t.Fatalf("publisher could not introduce a dynamic property key: %v", err)
	}
}

func TestBoltLoadCSVAuthorizationPreflightReusesAuthorizedBytes(t *testing.T) {
	database, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	var csvRequests atomic.Int32
	csvServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/labels.csv" {
			http.NotFound(w, r)
			return
		}
		csvRequests.Add(1)
		_, _ = io.WriteString(w, "label\nKnownCSVLabel\n")
	}))
	defer csvServer.Close()

	server := NewServerWithUsers(database, "graphdb 1.0", map[string]User{
		"admin":      {Password: "admin-secret", Roles: []string{"admin"}},
		"csv-editor": {Password: "editor-secret", Roles: []string{"editor"}},
	})
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go server.Serve(listener)
	defer listener.Close()
	uri := fmt.Sprintf("bolt://127.0.0.1:%d", listener.Addr().(*net.TCPAddr).Port)
	open := func(user, password string) neo4j.Driver {
		t.Helper()
		driver, err := neo4j.NewDriver(uri, neo4j.BasicAuth(user, password, ""))
		if err != nil {
			t.Fatalf("create %s Bolt driver: %v", user, err)
		}
		return driver
	}
	adminDriver := open("admin", "admin-secret")
	defer adminDriver.Close()
	admin := adminDriver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer admin.Close()
	seed, err := admin.Run(`CREATE (:KnownCSVLabel)`, nil)
	if err != nil {
		t.Fatalf("seed known dynamic label: %v", err)
	}
	if _, err := seed.Consume(); err != nil {
		t.Fatal(err)
	}

	editorDriver := open("csv-editor", "editor-secret")
	defer editorDriver.Close()
	editor := editorDriver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer editor.Close()
	result, err := editor.Run(`LOAD CSV WITH HEADERS FROM $source AS row CREATE (n:$(row.label)) RETURN labels(n), file()`, map[string]any{"source": csvServer.URL + "/labels.csv"})
	if err != nil {
		t.Fatalf("editor dynamic-label LOAD CSV query: %v", err)
	}
	records, err := result.Collect()
	if err != nil || len(records) != 1 || !reflect.DeepEqual(records[0].Values[0], []any{"KnownCSVLabel"}) {
		t.Fatalf("editor LOAD CSV result = %#v, err=%v", records, err)
	}
	cachedPath, ok := records[0].Values[1].(string)
	if !ok || !filepath.IsAbs(cachedPath) || cachedPath == csvServer.URL+"/labels.csv" {
		t.Fatalf("editor LOAD CSV file() = %#v, want absolute cached file path", records[0].Values[1])
	}
	if _, err := os.Stat(cachedPath); !os.IsNotExist(err) {
		t.Fatalf("authorized CSV cache remains after query: stat err=%v", err)
	}
	if got := csvRequests.Load(); got != 1 {
		t.Fatalf("authorized CSV source fetched %d times during preflight and execution, want exactly once", got)
	}
}

func TestDynamicTokenScopedPrivilegesOverBolt(t *testing.T) {
	d, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := d.Query(`CREATE (:Existing)`); err != nil {
		t.Fatal(err)
	}
	srv := NewServerWithUsers(d, "gql", map[string]User{
		"admin": {Password: "secret", Roles: []string{"admin"}},
		"alice": {Password: "secret", Roles: []string{"analyst"}},
	})
	admin := &connState{principal: "admin", roles: []string{"admin"}, database: "gql"}
	for _, statement := range []string{
		"CREATE ROLE analyst",
		"GRANT TRAVERSE ON GRAPH gql NODES Existing TO analyst",
		"GRANT SET LABEL ON GRAPH gql NODES OTHER TO analyst",
		"GRANT CREATE ON GRAPH gql NODES * TO analyst",
		"GRANT CREATE ON GRAPH gql RELATIONSHIPS KNOWS TO analyst",
	} {
		if _, handled, err := srv.executeAdminQueryWithParams(admin, statement, nil); err != nil || !handled {
			t.Fatalf("admin statement %q handled=%v err=%v", statement, handled, err)
		}
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go srv.Serve(listener)
	defer listener.Close()
	uri := fmt.Sprintf("bolt://127.0.0.1:%d", listener.Addr().(*net.TCPAddr).Port)
	driver, err := neo4j.NewDriver(uri, neo4j.BasicAuth("alice", "secret", ""))
	if err != nil {
		t.Fatal(err)
	}
	defer driver.Close()
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer session.Close()

	allowed, err := session.Run(`MATCH (n:Existing) SET n:$(toUpper($label))`, map[string]any{"label": "other"})
	if err != nil {
		t.Fatalf("parameter-derived SET LABEL over Bolt: %v", err)
	}
	if _, err := allowed.Consume(); err != nil {
		t.Fatalf("consume allowed SET LABEL over Bolt: %v", err)
	}
	denied, err := session.Run(`MATCH (n:Existing) SET n:$(toUpper($label))`, map[string]any{"label": "secret"})
	if err == nil {
		_, err = denied.Consume()
	}
	if err == nil {
		t.Fatal("ungranted dynamic label write succeeded over Bolt")
	}
	created, err := session.Run(`CREATE ()-[:$(toUpper($typ))]->()`, map[string]any{"typ": "knows"})
	if err != nil {
		t.Fatalf("parameter-derived relationship type over Bolt: %v", err)
	}
	if _, err := created.Consume(); err != nil {
		t.Fatalf("consume allowed relationship type over Bolt: %v", err)
	}
}

func TestMergeCompoundPrivilegeEnforcementOverBolt(t *testing.T) {
	d, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := d.Query(`CREATE (:Person {name: 'seed', email: 'seed@example.test'})`); err != nil {
		t.Fatal(err)
	}
	server := NewServerWithUsers(d, "gql", map[string]User{
		"admin":  {Password: "admin-secret", Roles: []string{"admin"}},
		"writer": {Password: "writer-secret", Roles: []string{"merge_writer"}},
	})
	admin := &connState{principal: "admin", roles: []string{"admin"}, database: "gql"}
	for _, statement := range []string{
		"CREATE ROLE merge_writer",
		"GRANT MERGE {*} ON GRAPH gql NODES Person TO merge_writer",
		"DENY SET PROPERTY {email} ON GRAPH gql NODES Person TO merge_writer",
	} {
		if _, handled, err := server.executeAdminQueryWithParams(admin, statement, nil); err != nil || !handled {
			t.Fatalf("admin statement %q handled=%v err=%v", statement, handled, err)
		}
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go server.Serve(listener)
	defer listener.Close()
	uri := fmt.Sprintf("bolt://127.0.0.1:%d", listener.Addr().(*net.TCPAddr).Port)
	driver, err := neo4j.NewDriver(uri, neo4j.BasicAuth("writer", "writer-secret", ""))
	if err != nil {
		t.Fatal(err)
	}
	defer driver.Close()
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer session.Close()

	for _, query := range []string{
		`MATCH (n:Person {name: 'seed'}) RETURN n.name`,
		`CREATE (:Person {name: 'created'})`,
		`MERGE (n:Person {name: 'merged'}) RETURN n.name`,
	} {
		result, err := session.Run(query, nil)
		if err != nil {
			t.Fatalf("MERGE compound grant rejected %q: %v", query, err)
		}
		if _, err := result.Consume(); err != nil {
			t.Fatalf("MERGE compound grant query %q: %v", query, err)
		}
	}
	denied, err := session.Run(`MERGE (n:Person {email: 'blocked@example.test'}) RETURN n.email`, nil)
	if err == nil {
		_, err = denied.Consume()
	}
	if err == nil {
		t.Fatal("DENY SET PROPERTY email did not block MERGE's email property")
	}
	blocked, err := d.Query(`MATCH (n:Person {email: 'blocked@example.test'}) RETURN count(n)`)
	if err != nil || blocked.RowCount() != 1 || blocked.Rows[0][0] != int64(0) {
		t.Fatalf("denied MERGE wrote data: result=%#v err=%v", blocked, err)
	}
}

func TestManagedRemoteAllocationRoutesQueriesAndTransactions(t *testing.T) {
	remoteManager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer remoteManager.Close()
	remoteServer := NewServerWithManagerAndAuth(remoteManager, "remote worker", "worker", "secret")
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go remoteServer.Serve(listener)
	defer listener.Close()
	remoteAddress := fmt.Sprintf("bolt://127.0.0.1:%d", listener.Addr().(*net.TCPAddr).Port)

	managerRoot := t.TempDir()
	manager, err := db.OpenManager(managerRoot)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = manager.Close() }()
	for _, name := range []string{"archive", "analytics", "reports"} {
		if err := manager.Create(name); err != nil {
			t.Fatal(err)
		}
	}
	workerID, err := manager.CreateServer("worker", remoteAddress)
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.EnableServer(workerID, map[string]any{
		"modeConstraint": "PRIMARY", "allowedDatabases": []any{"gql"},
		"username": "worker", "password": "secret",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.ReallocateDatabases(false); err != nil {
		t.Fatal(err)
	}
	var gqlHost string
	for _, row := range manager.ShowServers().Rows {
		hosting, _ := row[5].([]any)
		for _, database := range hosting {
			if database == "gql" {
				gqlHost = row[1].(string)
			}
		}
	}
	if gqlHost != "worker" {
		t.Fatalf("gql allocation host = %q, want worker; servers=%#v", gqlHost, manager.ShowServers().Rows)
	}
	catalogBytes, err := os.ReadFile(filepath.Join(managerRoot, "topology.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(catalogBytes), "secret") {
		t.Fatal("managed server password was persisted in plaintext")
	}
	// Verify that allocation credentials survive loading the persistent topology,
	// and that they remain usable for the subsequent Bolt forwarding checks.
	if err := manager.Close(); err != nil {
		t.Fatal(err)
	}
	manager, err = db.OpenManager(managerRoot)
	if err != nil {
		t.Fatal(err)
	}

	if !manager.IsRemoteAlias("gql") {
		t.Fatal("remote allocation was not exposed to the transaction router")
	}
	frontend := NewServerWithManager(manager, "allocation frontend")
	frontListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go frontend.Serve(frontListener)
	defer frontListener.Close()
	driver, err := neo4j.NewDriver(fmt.Sprintf("bolt://127.0.0.1:%d", frontListener.Addr().(*net.TCPAddr).Port), neo4j.NoAuth())
	if err != nil {
		t.Fatal(err)
	}
	defer driver.Close()
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer session.Close()
	result, err := session.Run(`CREATE (:ManagedAllocation {kind: 'autocommit'})`, nil)
	if err != nil {
		t.Fatalf("query through Bolt frontend to remote allocation: %v", err)
	}
	if _, err := result.Consume(); err != nil {
		t.Fatalf("consume query through remote allocation: %v", err)
	}
	remoteRows, err := remoteManager.QueryParams("gql", `MATCH (n:ManagedAllocation) RETURN n.kind`, nil)
	if err != nil || !reflect.DeepEqual(remoteRows.Rows, [][]any{{"autocommit"}}) {
		t.Fatalf("remote allocated database rows=%#v err=%v", remoteRows, err)
	}
	localRows, err := manager.Get("gql")
	if err != nil {
		t.Fatal(err)
	}
	localResult, err := localRows.Query(`MATCH (n:ManagedAllocation) RETURN n`)
	if err != nil || localResult.RowCount() != 0 {
		t.Fatalf("allocated query also mutated local database: %#v err=%v", localResult, err)
	}

	transaction, err := session.BeginTransaction()
	if err != nil {
		t.Fatalf("begin Bolt transaction on remote allocation: %v", err)
	}
	if _, err := transaction.Run(`CREATE (:ManagedAllocation {kind: 'transaction'})`, nil); err != nil {
		_ = transaction.Rollback()
		t.Fatalf("write through remote allocation transaction: %v", err)
	}
	if err := transaction.Commit(); err != nil {
		t.Fatalf("commit remote allocation transaction: %v", err)
	}
	remoteRows, err = remoteManager.QueryParams("gql", `MATCH (n:ManagedAllocation) RETURN n.kind ORDER BY n.kind`, nil)
	if err != nil || !reflect.DeepEqual(remoteRows.Rows, [][]any{{"autocommit"}, {"transaction"}}) {
		t.Fatalf("remote allocated transaction rows=%#v err=%v", remoteRows, err)
	}
}

func TestManagerRecoversInterruptedTopologyMovesOnOpen(t *testing.T) {
	remoteManager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer remoteManager.Close()
	for _, name := range []string{"committed", "uncommitted", "unverified"} {
		if err := remoteManager.Create(name); err != nil {
			t.Fatal(err)
		}
	}
	remoteServer := NewServerWithManagerAndAuth(remoteManager, "worker", "worker", "secret")
	remoteListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go remoteServer.Serve(remoteListener)
	defer remoteListener.Close()
	remoteURI := fmt.Sprintf("bolt://127.0.0.1:%d", remoteListener.Addr().(*net.TCPAddr).Port)

	root := t.TempDir()
	manager, err := db.OpenManager(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"committed", "uncommitted", "unverified"} {
		if err := manager.Create(name); err != nil {
			t.Fatal(err)
		}
		if _, err := manager.QueryParams(name, `CREATE (:RecoveryFixture {database: $name})`, map[string]any{"name": name}); err != nil {
			t.Fatal(err)
		}
	}
	if err := manager.SetAccess("committed", true); err != nil {
		t.Fatalf("set committed fixture READ ONLY before move: %v", err)
	}
	remoteID, err := manager.CreateServer("worker", remoteURI)
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.EnableServer(remoteID, map[string]any{"username": "worker", "password": "secret"}); err != nil {
		t.Fatal(err)
	}
	placement, err := manager.DeallocateDatabaseFromServer("local", "committed", false)
	if err != nil || placement.RowCount() != 1 {
		t.Fatalf("move committed fixture to worker = %#v, err=%v", placement, err)
	}
	servers := manager.ShowServers()
	var localID string
	for _, row := range servers.Rows {
		if row[1] == "local" {
			localID = row[0].(string)
		}
	}
	if localID == "" {
		t.Fatal("local server ID missing from SHOW SERVERS")
	}
	localCommitted, err := manager.Get("committed")
	if err != nil {
		t.Fatal(err)
	}
	// Simulate stale data left by an older server that did not fence a moved
	// source; recovery must still remove it before retaining read-only access.
	if err := localCommitted.SetReadOnly(false); err != nil {
		t.Fatal(err)
	}
	if _, err := localCommitted.Query(`CREATE (:StaleCopy {value: 1})`); err != nil {
		t.Fatal(err)
	}
	if _, err := remoteManager.QueryParams("uncommitted", `CREATE (:StaleCopy {value: 1})`, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := remoteManager.QueryParams("unverified", `CREATE (:IndependentData {value: 1})`, nil); err != nil {
		t.Fatal(err)
	}
	if err := manager.Close(); err != nil {
		t.Fatal(err)
	}
	// The committed database's catalog points to the worker, so its stale local
	// source must be removed. The uncommitted fixture instead keeps its local
	// placement and must have its copied remote destination removed.
	committedJournal := []byte(fmt.Sprintf(`{"database":"committed","fromServerId":%q,"toServerId":%q,"transferComplete":true}`, localID, remoteID))
	if err := os.WriteFile(filepath.Join(root, "topology-move.json"), committedJournal, 0o600); err != nil {
		t.Fatal(err)
	}
	manager, err = db.OpenManager(root)
	if err != nil {
		t.Fatalf("recover committed topology move: %v", err)
	}
	defer manager.Close()
	localCommitted, err = manager.Get("committed")
	if err != nil || localCommitted.Stats().Nodes != 0 {
		t.Fatalf("stale local copy after recovery = %+v, err=%v", localCommitted.Stats(), err)
	}
	if !localCommitted.ReadOnly() {
		t.Fatal("recovery did not fence the cleared committed source as read-only")
	}
	remoteCount, err := remoteManager.QueryParams("committed", `MATCH (n:RecoveryFixture) RETURN count(n)`, nil)
	if err != nil || remoteCount.Rows[0][0] != int64(1) {
		t.Fatalf("committed remote copy after recovery = %#v, err=%v", remoteCount.Rows, err)
	}
	remoteCommitted, err := remoteManager.Get("committed")
	if err != nil || !remoteCommitted.ReadOnly() {
		t.Fatalf("recovery did not apply the committed logical READ ONLY mode: database=%v err=%v", remoteCommitted != nil && remoteCommitted.ReadOnly(), err)
	}
	if _, err := remoteCommitted.Query(`CREATE (:MustRemainReadOnlyAfterRecovery)`); err == nil || !strings.Contains(strings.ToLower(err.Error()), "read-only") {
		t.Fatalf("recovered remote primary accepted a write: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "topology-move.json")); !os.IsNotExist(err) {
		t.Fatalf("recovered topology journal still exists: %v", err)
	}
	if err := manager.Close(); err != nil {
		t.Fatal(err)
	}
	uncommittedJournal := []byte(fmt.Sprintf(`{"database":"uncommitted","fromServerId":%q,"toServerId":%q,"transferComplete":true}`, localID, remoteID))
	if err := os.WriteFile(filepath.Join(root, "topology-move.json"), uncommittedJournal, 0o600); err != nil {
		t.Fatal(err)
	}
	manager, err = db.OpenManager(root)
	if err != nil {
		t.Fatalf("recover uncommitted topology move: %v", err)
	}
	localUncommitted, err := manager.QueryParams("uncommitted", `MATCH (n:RecoveryFixture) RETURN count(n)`, nil)
	if err != nil || localUncommitted.Rows[0][0] != int64(1) {
		t.Fatalf("uncommitted local source after recovery = %#v, err=%v", localUncommitted.Rows, err)
	}
	remoteUncommitted, err := remoteManager.QueryParams("uncommitted", `MATCH (n:StaleCopy) RETURN count(n)`, nil)
	if err != nil || remoteUncommitted.Rows[0][0] != int64(0) {
		t.Fatalf("uncommitted remote destination after recovery = %#v, err=%v", remoteUncommitted.Rows, err)
	}
	if err := manager.Close(); err != nil {
		t.Fatal(err)
	}
	// Without a durable completion marker, recovery cannot distinguish a
	// partial copy from independent destination data and must preserve it.
	unverifiedJournal := []byte(fmt.Sprintf(`{"database":"unverified","fromServerId":%q,"toServerId":%q}`, localID, remoteID))
	if err := os.WriteFile(filepath.Join(root, "topology-move.json"), unverifiedJournal, 0o600); err != nil {
		t.Fatal(err)
	}
	manager, err = db.OpenManager(root)
	if err != nil {
		t.Fatalf("recover incomplete topology move: %v", err)
	}
	remoteUnverified, err := remoteManager.QueryParams("unverified", `MATCH (n:IndependentData) RETURN count(n)`, nil)
	if err != nil || remoteUnverified.Rows[0][0] != int64(1) {
		t.Fatalf("unverified remote data after recovery = %#v, err=%v", remoteUnverified.Rows, err)
	}
}

func TestReallocationPersistsCompletedMovesBeforeLaterFailure(t *testing.T) {
	remoteManager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer remoteManager.Close()
	if err := remoteManager.Create("analytics"); err != nil {
		t.Fatal(err)
	}
	if err := remoteManager.Create("zebra"); err != nil {
		t.Fatal(err)
	}
	if _, err := remoteManager.QueryParams("zebra", `CREATE (:PreexistingTarget)`, nil); err != nil {
		t.Fatal(err)
	}
	remoteServer := NewServerWithManagerAndAuth(remoteManager, "remote worker", "worker", "secret")
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go remoteServer.Serve(listener)
	defer listener.Close()
	address := fmt.Sprintf("bolt://127.0.0.1:%d", listener.Addr().(*net.TCPAddr).Port)

	manager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	for _, name := range []string{"analytics", "zebra"} {
		if err := manager.Create(name); err != nil {
			t.Fatal(err)
		}
		if _, err := manager.QueryParams(name, `CREATE (:SourceData {database: $name})`, map[string]any{"name": name}); err != nil {
			t.Fatal(err)
		}
	}
	// Cordoning local leaves its current placements valid while ensuring the
	// worker is the only eligible primary destination for this reallocation.
	if err := manager.CordonServer("local"); err != nil {
		t.Fatal(err)
	}
	workerID, err := manager.CreateServer("worker", address)
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.EnableServer(workerID, map[string]any{
		"modeConstraint": "PRIMARY", "allowedDatabases": []any{"analytics", "gql", "zebra"},
		"username": "worker", "password": "secret",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.ReallocateDatabases(false); err == nil || !strings.Contains(err.Error(), "target database is not empty") {
		t.Fatalf("reallocation with occupied final target error = %v", err)
	}
	if manager.IsRemoteAlias("analytics") == false || manager.IsRemoteAlias("gql") == false || manager.IsRemoteAlias("zebra") {
		t.Fatalf("completed and pending placements after partial failure = %#v", manager.ShowServers().Rows)
	}
	rows, err := remoteManager.QueryParams("analytics", `MATCH (n:SourceData) RETURN n.database`, nil)
	if err != nil || rows.RowCount() != 1 {
		t.Fatalf("committed remote copy for analytics = %#v, err=%v", rows, err)
	}
	localZebra, err := manager.Get("zebra")
	if err != nil {
		t.Fatal(err)
	}
	if rows, err := localZebra.Query(`MATCH (n:SourceData) RETURN n`); err != nil || rows.RowCount() != 1 {
		t.Fatalf("source for failed zebra move = %#v, err=%v", rows, err)
	}

	if _, err := remoteManager.QueryParams("zebra", `MATCH (n) DETACH DELETE n`, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.ReallocateDatabases(false); err != nil {
		t.Fatalf("retry after removing the occupied target: %v", err)
	}
	if !manager.IsRemoteAlias("zebra") {
		t.Fatal("retry did not publish zebra's remote placement")
	}
	if rows, err := localZebra.Query(`MATCH (n:SourceData) RETURN n`); err != nil || rows.RowCount() != 0 {
		t.Fatalf("source graph remained after successful retry = %#v, err=%v", rows, err)
	}
}

func TestAuthenticatedCurrentUserProcedure(t *testing.T) {
	uri, cleanup := startAuthServer(t)
	defer cleanup()
	drv, err := neo4j.NewDriver(uri, neo4j.BasicAuth("gql", "secret", ""))
	if err != nil {
		t.Fatalf("new driver: %v", err)
	}
	if err := drv.VerifyConnectivity(); err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer drv.Close()
	session := drv.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer session.Close()
	result, err := session.Run("CALL dbms.showCurrentUser()", nil)
	if err != nil {
		t.Fatalf("dbms.showCurrentUser rejected: %v", err)
	}
	records, err := result.Collect()
	if err != nil || len(records) != 1 {
		t.Fatalf("dbms.showCurrentUser records=%#v err=%v", records, err)
	}
	if records[0].Values[0] != "gql" {
		t.Fatalf("current username=%#v, want gql", records[0].Values[0])
	}
	if got, want := records[0].Values[1], []any{"admin", "PUBLIC"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("current roles=%#v, want %#v", got, want)
	}
}

func TestManagerCurrentUserProcedureIncludesEnterpriseRoles(t *testing.T) {
	manager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = manager.Close() })
	server := NewServerWithManagerUsers(manager, "graphdb 1.0", map[string]User{
		"alice": {Password: "secret", Roles: []string{"reader", "admin"}},
	})
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go server.Serve(listener)
	driver, err := neo4j.NewDriver(fmt.Sprintf("bolt://127.0.0.1:%d", listener.Addr().(*net.TCPAddr).Port), neo4j.BasicAuth("alice", "secret", ""))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = driver.Close() })
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	t.Cleanup(func() { _ = session.Close() })
	result, err := session.Run("CALL dbms.showCurrentUser()", nil)
	if err != nil {
		t.Fatal(err)
	}
	record, err := result.Single()
	if err != nil {
		t.Fatal(err)
	}
	if got, want := record.Values[1], []any{"admin", "reader", "PUBLIC"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("manager current roles = %#v, want %#v", got, want)
	}
}

func TestBoltSessionRecoversAfterFailure(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()
	drv := newDriver(t, uri)
	defer drv.Close()
	session := drv.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer session.Close()

	failed, err := session.Run("RETURN duration.inYears(date('2020-01-01'), date('2021-01-01')) AS invalid", nil)
	if err == nil {
		_, err = failed.Consume()
	}
	if err == nil {
		t.Fatal("unsupported function unexpectedly succeeded")
	}

	recovered, err := session.Run("RETURN 42 AS answer", nil)
	if err != nil {
		t.Fatalf("session did not recover after RESET: %v", err)
	}
	record, err := recovered.Single()
	if err != nil {
		t.Fatalf("recovery result failed: %v", err)
	}
	if got := record.Values[0]; got != int64(42) {
		t.Fatalf("recovery answer=%#v, want 42", got)
	}
}

// Roles and suspended follow Neo4j Enterprise: visible with SHOW USER METADATA,
// null without it. Neo4j Community always returns null for both.
func TestShowCurrentUserRolesAndSuspendedRequireUserMetadataPrivilegeOverBolt(t *testing.T) {
	database, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	server := NewServerWithUsers(database, "gql", map[string]User{
		"admin": {Password: "admin-secret", Roles: []string{"admin"}},
		"alice": {Password: "alice-secret", Roles: []string{"reader"}},
	})
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go server.Serve(listener)
	defer listener.Close()
	uri := fmt.Sprintf("bolt://127.0.0.1:%d", listener.Addr().(*net.TCPAddr).Port)
	for _, tc := range []struct {
		user string
		want []any
	}{
		{"admin", []any{"admin", []any{"admin", "PUBLIC"}, false, false, nil}},
		{"alice", []any{"alice", nil, false, nil, nil}},
	} {
		t.Run(tc.user, func(t *testing.T) {
			driver, err := neo4j.NewDriver(uri, neo4j.BasicAuth(tc.user, tc.user+"-secret", ""))
			if err != nil {
				t.Fatal(err)
			}
			defer driver.Close()
			session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
			defer session.Close()
			result, err := session.Run("SHOW CURRENT USER", nil)
			if err != nil {
				t.Fatal(err)
			}
			record, err := result.Single()
			if err != nil {
				t.Fatal(err)
			}
			if wantKeys := []string{"user", "roles", "passwordChangeRequired", "suspended", "home"}; !reflect.DeepEqual(record.Keys, wantKeys) {
				t.Fatalf("columns = %v, want %v", record.Keys, wantKeys)
			}
			if !reflect.DeepEqual(record.Values, tc.want) {
				t.Fatalf("row = %#v, want %#v", record.Values, tc.want)
			}
		})
	}
}

func TestShowCurrentUserDoesNotRequireShowUserPrivilegeOverBolt(t *testing.T) {
	database, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	server := NewServerWithUsers(database, "gql", map[string]User{
		"admin": {Password: "admin-secret", Roles: []string{"admin"}},
		"alice": {Password: "alice-secret", Roles: []string{"reader"}, Tags: []string{"team-a"}},
	})
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go server.Serve(listener)
	defer listener.Close()
	uri := fmt.Sprintf("bolt://127.0.0.1:%d", listener.Addr().(*net.TCPAddr).Port)
	driver, err := neo4j.NewDriver(uri, neo4j.BasicAuth("alice", "alice-secret", ""))
	if err != nil {
		t.Fatalf("create Alice Bolt driver: %v", err)
	}
	defer driver.Close()
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer session.Close()
	current, err := session.Run("SHOW CURRENT USER YIELD user RETURN user", nil)
	if err != nil {
		t.Fatalf("SHOW CURRENT USER should not require SHOW USER: %v", err)
	}
	currentRecord, err := current.Single()
	if err != nil || currentRecord.Values[0] != "alice" {
		t.Fatalf("SHOW CURRENT USER row=%#v err=%v", currentRecord, err)
	}
	redacted, err := session.Run("SHOW CURRENT USER YIELD tags RETURN tags", nil)
	if err != nil {
		t.Fatalf("SHOW CURRENT USER tags should be available as redacted metadata: %v", err)
	}
	redactedRecord, err := redacted.Single()
	if err != nil || redactedRecord.Values[0] != nil {
		t.Fatalf("SHOW CURRENT USER tags without SHOW USER METADATA = %#v, err=%v; want null", redactedRecord, err)
	}
	wildcard, err := session.Run("SHOW CURRENT USER YIELD * RETURN user, tags", nil)
	if err != nil {
		t.Fatalf("SHOW CURRENT USER YIELD * without metadata privilege: %v", err)
	}
	wildcardRecord, err := wildcard.Single()
	if err != nil || !reflect.DeepEqual(wildcardRecord.Values, []any{"alice", nil}) {
		t.Fatalf("SHOW CURRENT USER YIELD * redacted row = %#v, err=%v; want [alice, null]", wildcardRecord, err)
	}
	unsupportedContinuation, err := session.Run("SHOW CURRENT USER YIELD user WITH user MATCH (n) RETURN n", nil)
	if err == nil {
		_, err = unsupportedContinuation.Consume()
	}
	if neoErr, ok := err.(*neo4j.Neo4jError); !ok || neoErr.Code != "Neo.ClientError.Statement.SyntaxError" || neoErr.GqlStatus != "42001" {
		t.Fatalf("unsupported SHOW CURRENT USER continuation error = %v; want SyntaxError/42001", err)
	}
	adminDriver, err := neo4j.NewDriver(uri, neo4j.BasicAuth("admin", "admin-secret", ""))
	if err != nil {
		t.Fatalf("create admin Bolt driver: %v", err)
	}
	defer adminDriver.Close()
	adminSession := adminDriver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer adminSession.Close()
	grant, err := adminSession.Run("GRANT SHOW USER METADATA ON DBMS TO reader", nil)
	if err != nil {
		t.Fatalf("grant SHOW USER METADATA: %v", err)
	}
	if _, err := grant.Consume(); err != nil {
		t.Fatalf("consume SHOW USER METADATA grant: %v", err)
	}
	visible, err := session.Run("SHOW CURRENT USER YIELD * RETURN tags", nil)
	if err != nil {
		t.Fatalf("SHOW CURRENT USER YIELD * after metadata grant: %v", err)
	}
	visibleRecord, err := visible.Single()
	if err != nil || !reflect.DeepEqual(visibleRecord.Values[0], []any{"team-a"}) {
		t.Fatalf("SHOW CURRENT USER tags with SHOW USER METADATA = %#v, err=%v; want [team-a]", visibleRecord, err)
	}
	aliased, err := session.Run("SHOW CURRENT USER YIELD tags AS userTags RETURN userTags", nil)
	if err != nil {
		t.Fatalf("SHOW CURRENT USER aliased tags after metadata grant: %v", err)
	}
	aliasedRecord, err := aliased.Single()
	if err != nil || !reflect.DeepEqual(aliasedRecord.Values[0], []any{"team-a"}) {
		t.Fatalf("SHOW CURRENT USER aliased tags = %#v, err=%v; want [team-a]", aliasedRecord, err)
	}
	deny, err := adminSession.Run("DENY SHOW USER METADATA ON DBMS TO reader", nil)
	if err != nil {
		t.Fatalf("deny SHOW USER METADATA: %v", err)
	}
	if _, err := deny.Consume(); err != nil {
		t.Fatalf("consume SHOW USER METADATA deny: %v", err)
	}
	deniedTags, err := session.Run("SHOW CURRENT USER YIELD tags RETURN tags", nil)
	if err != nil {
		t.Fatalf("SHOW CURRENT USER after metadata deny: %v", err)
	}
	deniedTagsRecord, err := deniedTags.Single()
	if err != nil || deniedTagsRecord.Values[0] != nil {
		t.Fatalf("DENY SHOW USER METADATA did not redact tags: %#v, err=%v; want null", deniedTagsRecord, err)
	}
	revoke, err := adminSession.Run("REVOKE DENY SHOW USER METADATA ON DBMS FROM reader", nil)
	if err != nil {
		t.Fatalf("revoke SHOW USER METADATA deny: %v", err)
	}
	if _, err := revoke.Consume(); err != nil {
		t.Fatalf("consume SHOW USER METADATA deny revoke: %v", err)
	}
	restoredTags, err := session.Run("SHOW CURRENT USER YIELD tags RETURN tags", nil)
	if err != nil {
		t.Fatalf("SHOW CURRENT USER after metadata deny revoke: %v", err)
	}
	restoredTagsRecord, err := restoredTags.Single()
	if err != nil || !reflect.DeepEqual(restoredTagsRecord.Values[0], []any{"team-a"}) {
		t.Fatalf("REVOKE DENY SHOW USER METADATA did not restore tags: %#v, err=%v; want [team-a]", restoredTagsRecord, err)
	}
	others, err := session.Run("SHOW USERS", nil)
	if err == nil {
		_, err = others.Consume()
	}
	if err == nil {
		t.Fatal("SHOW USERS unexpectedly succeeded without SHOW USER")
	}
}

func TestAuthenticatedShowCurrentUser(t *testing.T) {
	uri, cleanup := startAuthServer(t)
	defer cleanup()
	drv, err := neo4j.NewDriver(uri, neo4j.BasicAuth("gql", "secret", ""))
	if err != nil {
		t.Fatalf("new driver: %v", err)
	}
	defer drv.Close()
	session := drv.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer session.Close()
	result, err := session.Run("SHOW CURRENT USER", nil)
	if err != nil {
		t.Fatalf("SHOW CURRENT USER rejected: %v", err)
	}
	records, err := result.Collect()
	if err != nil || len(records) != 1 {
		t.Fatalf("SHOW CURRENT USER records=%#v err=%v", records, err)
	}
	if got := records[0].Values[0]; got != "gql" {
		t.Fatalf("SHOW CURRENT USER username=%#v, want gql", got)
	}
	if len(records[0].Values) != 5 || !reflect.DeepEqual(records[0].Values[1], []any{"admin", "PUBLIC"}) || records[0].Values[3] != false || records[0].Values[4] != nil {
		t.Fatalf("SHOW CURRENT USER row=%#v, want Enterprise role/status metadata and null home", records[0].Values)
	}
	filtered, err := session.Run("SHOW CURRENT USER WHERE user = 'gql'", nil)
	if err != nil {
		t.Fatalf("filtered SHOW CURRENT USER rejected: %v", err)
	}
	filteredRecords, err := filtered.Collect()
	if err != nil || len(filteredRecords) != 1 || filteredRecords[0].Values[0] != "gql" {
		t.Fatalf("filtered SHOW CURRENT USER records=%#v err=%v", filteredRecords, err)
	}
	filteredOut, err := session.Run("SHOW CURRENT USER WHERE user = 'nobody'", nil)
	if err != nil {
		t.Fatalf("nonmatching SHOW CURRENT USER rejected: %v", err)
	}
	filteredOutRecords, err := filteredOut.Collect()
	if err != nil || len(filteredOutRecords) != 0 {
		t.Fatalf("nonmatching SHOW CURRENT USER records=%#v err=%v", filteredOutRecords, err)
	}
}

func TestAuthenticatedShowRolesAndPrivilegesWhereFilters(t *testing.T) {
	uri, cleanup := startAuthServer(t)
	defer cleanup()
	driver, err := neo4j.NewDriver(uri, neo4j.BasicAuth("gql", "secret", ""))
	if err != nil {
		t.Fatalf("new driver: %v", err)
	}
	defer driver.Close()
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer session.Close()

	for _, test := range []struct {
		query  string
		column int
		want   string
	}{
		{query: `SHOW ROLES WHERE role = 'admin'`, column: 0, want: "admin"},
		{query: `SHOW PRIVILEGES WHERE role = 'admin'`, column: 5, want: "admin"},
		{query: `SHOW PRIVILEGES AS COMMANDS WHERE command CONTAINS 'DBMS'`, column: 0, want: "DBMS"},
	} {
		result, err := session.Run(test.query, nil)
		if err != nil {
			t.Fatalf("Bolt RUN %q: %v", test.query, err)
		}
		records, err := result.Collect()
		if err != nil || len(records) == 0 || !strings.Contains(fmt.Sprint(records[0].Values[test.column]), test.want) {
			t.Fatalf("Bolt %q rows=%#v err=%v, want %q in column %d", test.query, records, err, test.want, test.column)
		}
	}
	filteredOut, err := session.Run(`SHOW ROLES WHERE role = 'not_a_role'`, nil)
	if err != nil {
		t.Fatalf("Bolt nonmatching SHOW ROLES: %v", err)
	}
	filteredOutRows, err := filteredOut.Collect()
	if err != nil || len(filteredOutRows) != 0 {
		t.Fatalf("Bolt nonmatching SHOW ROLES rows=%#v err=%v", filteredOutRows, err)
	}
}

func TestAuthenticatedShowUsersYieldProjection(t *testing.T) {
	uri, cleanup := startAuthServer(t)
	defer cleanup()
	drv, err := neo4j.NewDriver(uri, neo4j.BasicAuth("gql", "secret", ""))
	if err != nil {
		t.Fatalf("new driver: %v", err)
	}
	defer drv.Close()
	session := drv.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer session.Close()
	result, err := session.Run("SHOW USERS YIELD user RETURN user ORDER BY user", nil)
	if err != nil {
		t.Fatalf("SHOW USERS projection rejected: %v", err)
	}
	records, err := result.Collect()
	if err != nil || len(records) != 1 || records[0].Values[0] != "gql" {
		t.Fatalf("SHOW USERS projection records=%#v err=%v", records, err)
	}
	for _, query := range []string{
		`SHOW USERS WHERE user = 'gql'`,
		`SHOW USERS WITH AUTH WHERE user = 'gql'`,
	} {
		filtered, err := session.Run(query, nil)
		if err != nil {
			t.Fatalf("Bolt %q: %v", query, err)
		}
		filteredRecords, err := filtered.Collect()
		if err != nil || len(filteredRecords) != 1 || filteredRecords[0].Values[0] != "gql" {
			t.Fatalf("Bolt %q rows=%#v err=%v", query, filteredRecords, err)
		}
	}
	commands, err := session.Run(`SHOW USERS AS COMMANDS WHERE command CONTAINS 'gql'`, nil)
	if err != nil {
		t.Fatalf("Bolt filtered SHOW USERS AS COMMANDS: %v", err)
	}
	commandRecords, err := commands.Collect()
	if err != nil || len(commandRecords) != 1 || !strings.Contains(fmt.Sprint(commandRecords[0].Values[0]), "gql") {
		t.Fatalf("Bolt filtered SHOW USERS AS COMMANDS records=%#v err=%v", commandRecords, err)
	}
}

func TestRoleChangesApplyToExistingBoltSession(t *testing.T) {
	d, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	srv := NewServerWithUsers(d, "graphdb 1.0", map[string]User{
		"admin": {Password: "secret", Roles: []string{"admin"}},
		"alice": {Password: "secret", Roles: nil},
	})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go srv.Serve(ln)
	uri := fmt.Sprintf("bolt://127.0.0.1:%d", ln.Addr().(*net.TCPAddr).Port)
	admin, err := neo4j.NewDriver(uri, neo4j.BasicAuth("admin", "secret", ""))
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	alice, err := neo4j.NewDriver(uri, neo4j.BasicAuth("alice", "secret", ""))
	if err != nil {
		t.Fatal(err)
	}
	defer alice.Close()
	if err := admin.VerifyConnectivity(); err != nil {
		t.Fatal(err)
	}
	if err := alice.VerifyConnectivity(); err != nil {
		t.Fatal(err)
	}
	adminSession := admin.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer adminSession.Close()
	aliceSession := alice.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer aliceSession.Close()
	if result, err := aliceSession.Run("MATCH (n) RETURN n", nil); err == nil {
		if _, consumeErr := result.Consume(); consumeErr == nil {
			t.Fatal("PUBLIC-only session unexpectedly matched graph data")
		}
	}
	if result, err := adminSession.Run("GRANT ROLE reader TO alice", nil); err != nil {
		t.Fatal(err)
	} else if _, err := result.Consume(); err != nil {
		t.Fatal(err)
	}
	if result, err := aliceSession.Run("RETURN 1", nil); err != nil {
		t.Fatalf("granted reader role rejected on existing session: %v", err)
	} else if _, err := result.Single(); err != nil {
		t.Fatalf("granted reader role failed on existing session: %v", err)
	}
	if result, err := adminSession.Run("REVOKE ROLE reader FROM alice", nil); err != nil {
		t.Fatal(err)
	} else if _, err := result.Consume(); err != nil {
		t.Fatal(err)
	}
	if result, err := aliceSession.Run("MATCH (n) RETURN n", nil); err == nil {
		if _, consumeErr := result.Consume(); consumeErr == nil {
			t.Fatal("revoked reader role still permits graph reads on existing session")
		}
	}
}

func TestBoltPluralTransactionPrivilegeActionAliases(t *testing.T) {
	database, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	srv := NewServerWithUsers(database, "gql", map[string]User{
		"admin": {Password: "secret", Roles: []string{"admin"}},
		"alice": {Password: "secret", Roles: []string{"reader"}},
	})
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	go srv.Serve(listener)
	uri := fmt.Sprintf("bolt://127.0.0.1:%d", listener.Addr().(*net.TCPAddr).Port)
	driver, err := neo4j.NewDriver(uri, neo4j.BasicAuth("admin", "secret", ""))
	if err != nil {
		t.Fatal(err)
	}
	defer driver.Close()
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer session.Close()
	for _, grant := range []string{
		"GRANT SHOW TRANSACTIONS (alice) ON DATABASE gql TO reader",
		"GRANT TERMINATE TRANSACTIONS (alice) ON DATABASE gql TO reader",
	} {
		result, err := session.Run(grant, nil)
		if err != nil {
			t.Fatalf("Bolt RUN %q: %v", grant, err)
		}
		if _, err := result.Consume(); err != nil {
			t.Fatalf("Bolt consume %q: %v", grant, err)
		}
	}
	shown, err := session.Run("SHOW ROLE reader PRIVILEGES AS COMMANDS", nil)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := shown.Collect()
	if err != nil {
		t.Fatal(err)
	}
	commands := map[string]bool{}
	for _, row := range rows {
		if len(row.Values) > 0 {
			commands[fmt.Sprint(row.Values[0])] = true
		}
	}
	for _, test := range []struct{ want string }{
		{"GRANT SHOW TRANSACTION (alice) ON DATABASE gql TO reader"},
		{"GRANT TERMINATE TRANSACTION (alice) ON DATABASE gql TO reader"},
	} {
		if !commands[test.want] {
			t.Errorf("SHOW ROLE omitted canonical command %q; got %v", test.want, commands)
		}
	}
}

func TestBoltShowPipelineAndUnion(t *testing.T) {
	database, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	srv := NewServerWithUsers(database, "gql", map[string]User{
		"admin": {Password: "secret", Roles: []string{"admin"}},
	})
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	go srv.Serve(listener)
	uri := fmt.Sprintf("bolt://127.0.0.1:%d", listener.Addr().(*net.TCPAddr).Port)
	driver, err := neo4j.NewDriver(uri, neo4j.BasicAuth("admin", "secret", ""))
	if err != nil {
		t.Fatal(err)
	}
	defer driver.Close()
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer session.Close()
	result, err := session.Run(`SHOW DATABASES YIELD name CALL db.ping() YIELD success RETURN name, success`, nil)
	if err != nil {
		t.Fatalf("Bolt SHOW DATABASES procedure continuation: %v", err)
	}
	rows, err := result.Collect()
	want := [][]any{{"gql", true}}
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != len(want) || !reflect.DeepEqual(rows[0].Values, want[0]) {
		t.Fatalf("Bolt SHOW DATABASES procedure rows = %#v; want %#v", rows, want)
	}
	union, err := session.Run(`SHOW PROCEDURES YIELD name RETURN name UNION ALL SHOW FUNCTIONS YIELD name RETURN name`, nil)
	if err != nil {
		t.Fatalf("Bolt SHOW UNION: %v", err)
	}
	unionRows, err := union.Collect()
	if err != nil {
		t.Fatalf("collect Bolt SHOW UNION: %v", err)
	}
	if len(unionRows) == 0 {
		t.Fatal("Bolt SHOW UNION returned no procedure/function rows")
	}
	aggregate, err := session.Run(`SHOW SUPPORTED PRIVILEGES YIELD action RETURN count(action) AS total`, nil)
	if err != nil {
		t.Fatalf("Bolt SHOW privilege aggregation: %v", err)
	}
	aggregateRows, err := aggregate.Collect()
	if err != nil || len(aggregateRows) != 1 || aggregateRows[0].Values[0].(int64) == 0 {
		t.Fatalf("Bolt SHOW privilege aggregation rows = %#v, err=%v", aggregateRows, err)
	}
	filteredPrivileges, err := session.Run(`SHOW SUPPORTED PRIVILEGES WHERE target = 'dbms'`, nil)
	if err != nil {
		t.Fatalf("Bolt SHOW SUPPORTED PRIVILEGES WHERE: %v", err)
	}
	filteredPrivilegeRows, err := filteredPrivileges.Collect()
	if err != nil || len(filteredPrivilegeRows) == 0 {
		t.Fatalf("Bolt filtered supported privilege rows = %#v, err=%v", filteredPrivilegeRows, err)
	}
	for _, row := range filteredPrivilegeRows {
		if row.Values[2] != "dbms" {
			t.Errorf("Bolt supported privilege filter returned target %#v", row.Values[2])
		}
	}
}

func TestIndexMaintenanceProceduresOverBolt(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()
	driver := newDriver(t, uri)
	defer driver.Close()
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer session.Close()

	created, err := session.Run("CREATE RANGE INDEX resample_probe FOR (n:ResampleProbe) ON (n.key)", nil)
	if err != nil {
		t.Fatalf("create index for resampling: %v", err)
	}
	if _, err := created.Consume(); err != nil {
		t.Fatal(err)
	}
	for _, call := range []struct {
		query string
		args  map[string]any
	}{
		{"CALL db.resampleIndex($indexName)", map[string]any{"indexName": "resample_probe"}},
		{"CALL db.resampleOutdatedIndexes()", nil},
		{"CALL db.prepareForReplanning()", nil},
		{"CALL db.prepareForReplanning(0)", nil},
	} {
		result, err := session.Run(call.query, call.args)
		if err != nil {
			t.Fatalf("%s: %v", call.query, err)
		}
		rows, err := result.Collect()
		if err != nil || len(rows) != 0 {
			t.Fatalf("%s rows=%#v err=%v, want no rows", call.query, rows, err)
		}
	}
	tx, err := session.BeginTransaction()
	if err != nil {
		t.Fatal(err)
	}
	resampleInTx, err := tx.Run("CALL db.resampleIndex('resample_probe')", nil)
	if err != nil {
		_ = tx.Rollback()
		t.Fatalf("CALL db.resampleIndex in explicit transaction: %v", err)
	}
	if rows, err := resampleInTx.Collect(); err != nil || len(rows) != 0 {
		_ = tx.Rollback()
		t.Fatalf("explicit-transaction resample rows=%#v err=%v", rows, err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit explicit transaction after resampling: %v", err)
	}

	missing, err := session.Run("CALL db.resampleIndex('missing_resample_probe')", nil)
	if err == nil {
		_, err = missing.Consume()
	}
	neoErr, ok := err.(*neo4j.Neo4jError)
	if !ok || neoErr.Code != "Neo.ClientError.Schema.IndexNotFound" {
		t.Fatalf("missing index error=%T %v, want Neo.ClientError.Schema.IndexNotFound", err, err)
	}
}

func TestSystemUpgradeProceduresOverBolt(t *testing.T) {
	manager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	server := NewServerWithManagerUsers(manager, "graphdb 1.0", map[string]User{
		"admin":  {Password: "admin-secret", Roles: []string{"admin"}},
		"reader": {Password: "reader-secret", Roles: []string{"reader"}},
	})
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go server.Serve(listener)
	defer listener.Close()
	uri := fmt.Sprintf("bolt://127.0.0.1:%d", listener.Addr().(*net.TCPAddr).Port)
	newAuthenticatedDriver := func(user, password string) neo4j.Driver {
		t.Helper()
		driver, err := neo4j.NewDriver(uri, neo4j.BasicAuth(user, password, ""))
		if err != nil {
			t.Fatal(err)
		}
		return driver
	}
	adminDriver := newAuthenticatedDriver("admin", "admin-secret")
	defer adminDriver.Close()
	system := adminDriver.NewSession(neo4j.SessionConfig{DatabaseName: "system"})
	defer system.Close()
	for _, test := range []struct {
		query   string
		columns []string
		values  []any
	}{
		{"CALL dbms.upgradeStatus()", []string{"status", "description", "resolution"}, []any{"CURRENT", "The sub-graph is already at the current version", "nothing to do"}},
		{"CALL dbms.upgrade()", []string{"status", "upgradeResult"}, []any{"CURRENT", "nothing to do"}},
	} {
		result, err := system.Run(test.query, nil)
		if err != nil {
			t.Fatalf("RUN %q on system: %v", test.query, err)
		}
		if got, err := result.Single(); err != nil || !reflect.DeepEqual(got.Keys, test.columns) || !reflect.DeepEqual(got.Values, test.values) {
			t.Fatalf("%s record keys=%v values=%#v err=%v", test.query, got.Keys, got.Values, err)
		}
	}
	notified, err := system.Run("CALL dbms.upgradeStatus()", nil)
	if err != nil {
		t.Fatal(err)
	}
	notificationSummary, err := notified.Consume()
	if err != nil {
		t.Fatal(err)
	}
	deprecatedWarning := false
	for _, notification := range notificationSummary.Notifications() {
		if strings.Contains(notification.Description(), "dbms.upgradeStatus") && strings.Contains(notification.Description(), "Automatic upgrade") {
			deprecatedWarning = true
		}
	}
	if !deprecatedWarning {
		t.Fatalf("deprecated procedure notification missing: %#v", notificationSummary.Notifications())
	}
	yielded, err := system.Run("CALL dbms.upgradeStatus() YIELD status RETURN status", nil)
	if err != nil {
		t.Fatalf("upgradeStatus YIELD on system: %v", err)
	}
	if record, err := yielded.Single(); err != nil || len(record.Values) != 1 || record.Values[0] != "CURRENT" {
		t.Fatalf("upgradeStatus YIELD record=%#v err=%v", record, err)
	}

	defaultSession := adminDriver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	wrongDatabase, err := defaultSession.Run("CALL dbms.upgradeStatus()", nil)
	if err == nil {
		_, err = wrongDatabase.Consume()
	}
	_ = defaultSession.Close()
	if err == nil || !strings.Contains(err.Error(), "executed against the system database") {
		t.Fatalf("upgradeStatus outside system database error = %v", err)
	}

	readerDriver := newAuthenticatedDriver("reader", "reader-secret")
	defer readerDriver.Close()
	readerSession := readerDriver.NewSession(neo4j.SessionConfig{DatabaseName: "system"})
	defer readerSession.Close()
	denied, err := readerSession.Run("CALL dbms.upgradeStatus()", nil)
	if err == nil {
		_, err = denied.Consume()
	}
	if err == nil {
		t.Fatal("non-admin user executed dbms.upgradeStatus")
	}
}

func TestTopologyGraphConfigProceduresOverBolt(t *testing.T) {
	manager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	server := NewServerWithManagerUsers(manager, "graphdb 1.0", map[string]User{
		"admin":  {Password: "admin-secret", Roles: []string{"admin"}},
		"reader": {Password: "reader-secret", Roles: []string{"reader"}},
	})
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go server.Serve(listener)
	defer listener.Close()
	uri := fmt.Sprintf("bolt://127.0.0.1:%d", listener.Addr().(*net.TCPAddr).Port)
	adminDriver, err := neo4j.NewDriver(uri, neo4j.BasicAuth("admin", "admin-secret", ""))
	if err != nil {
		t.Fatal(err)
	}
	defer adminDriver.Close()
	system := adminDriver.NewSession(neo4j.SessionConfig{DatabaseName: "system"})
	defer system.Close()

	show, err := system.Run(`CALL dbms.showTopologyGraphConfig() YIELD allocator, defaultPrimariesCount, defaultSecondariesCount, defaultDatabase, autoEnableFreeServers, propertyShardReplicas RETURN allocator, defaultPrimariesCount, defaultSecondariesCount, defaultDatabase, autoEnableFreeServers, propertyShardReplicas`, nil)
	if err != nil {
		t.Fatalf("show topology config over Bolt: %v", err)
	}
	if record, err := show.Single(); err != nil || !reflect.DeepEqual(record.Values, []any{"EQUAL_NUMBERS", int64(1), int64(0), "gql", false, int64(1)}) {
		t.Fatalf("initial topology config record=%#v err=%v", record, err)
	}
	set, err := system.Run(`CALL dbms.setDefaultAllocationNumbers(1, 0, 1)`, nil)
	if err != nil {
		t.Fatalf("set topology config over Bolt: %v", err)
	}
	if records, err := set.Collect(); err != nil || len(records) != 0 {
		t.Fatalf("set topology config rows=%#v err=%v", records, err)
	}
	updated, err := system.Run(`CALL dbms.showTopologyGraphConfig() YIELD defaultPrimariesCount, defaultSecondariesCount, propertyShardReplicas RETURN defaultPrimariesCount, defaultSecondariesCount, propertyShardReplicas`, nil)
	if err != nil {
		t.Fatalf("read updated topology config over Bolt: %v", err)
	}
	if record, err := updated.Single(); err != nil || !reflect.DeepEqual(record.Values, []any{int64(1), int64(0), int64(1)}) {
		t.Fatalf("updated topology config record=%#v err=%v", record, err)
	}

	readerDriver, err := neo4j.NewDriver(uri, neo4j.BasicAuth("reader", "reader-secret", ""))
	if err != nil {
		t.Fatal(err)
	}
	defer readerDriver.Close()
	readerSystem := readerDriver.NewSession(neo4j.SessionConfig{DatabaseName: "system"})
	defer readerSystem.Close()
	denied, err := readerSystem.Run(`CALL dbms.showTopologyGraphConfig()`, nil)
	if err == nil {
		_, err = denied.Consume()
	}
	if err == nil {
		t.Fatal("non-admin inspected manager topology graph configuration over Bolt")
	}
}

func TestSchemaIfNotExistsNotificationOverBolt(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()
	driver := newDriver(t, uri)
	defer driver.Close()
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer session.Close()

	for _, tc := range []struct {
		create, query, schemaName, existingLabel string
	}{
		{
			create:     `CREATE RANGE INDEX bolt_notice_idx FOR (n:Notice) ON (n.value)`,
			query:      `CREATE RANGE INDEX bolt_notice_idx IF NOT EXISTS FOR (n:Notice) ON (n.value)`,
			schemaName: "bolt_notice_idx",
		},
		{
			create:        `CREATE RANGE INDEX bolt_name_conflict FOR (n:Original) ON (n.value)`,
			query:         `CREATE RANGE INDEX bolt_name_conflict IF NOT EXISTS FOR (n:Different) ON (n.other)`,
			schemaName:    "bolt_name_conflict",
			existingLabel: "Original",
		},
		{
			create:     `CREATE CONSTRAINT bolt_notice_unique FOR (n:Notice) REQUIRE n.id IS UNIQUE`,
			query:      `CREATE CONSTRAINT bolt_notice_unique IF NOT EXISTS FOR (n:Notice) REQUIRE n.id IS UNIQUE`,
			schemaName: "bolt_notice_unique",
		},
		{
			create:     `CREATE CONSTRAINT bolt_relationship_key FOR ()-[r:NOTICE]-() REQUIRE r.id IS RELATIONSHIP KEY`,
			query:      `CREATE CONSTRAINT bolt_relationship_key IF NOT EXISTS FOR ()-[r:NOTICE]-() REQUIRE r.id IS RELATIONSHIP KEY`,
			schemaName: "bolt_relationship_key",
		},
		{
			create:     `CREATE CONSTRAINT bolt_value_type FOR (n:Notice) REQUIRE n.value IS :: STRING`,
			query:      `CREATE CONSTRAINT bolt_value_type IF NOT EXISTS FOR (n:Notice) REQUIRE n.value IS :: STRING`,
			schemaName: "bolt_value_type",
		},
		{
			create:        `CREATE CONSTRAINT bolt_unique_conflict FOR (n:Original) REQUIRE n.value IS UNIQUE`,
			query:         `CREATE CONSTRAINT bolt_unique_conflict IF NOT EXISTS FOR (n:Different) REQUIRE n.other IS UNIQUE`,
			schemaName:    "bolt_unique_conflict",
			existingLabel: "Original",
		},
		{
			create:     `CREATE POINT INDEX bolt_notice_point FOR (n:Notice) ON (n.location)`,
			query:      `CREATE POINT INDEX bolt_notice_point IF NOT EXISTS FOR (n:Notice) ON (n.location)`,
			schemaName: "bolt_notice_point",
		},
		{
			create:     `CREATE TEXT INDEX bolt_notice_text FOR (n:Notice) ON (n.text)`,
			query:      `CREATE TEXT INDEX bolt_notice_text IF NOT EXISTS FOR (n:Notice) ON (n.text)`,
			schemaName: "bolt_notice_text",
		},
		{
			create:     `CREATE FULLTEXT INDEX bolt_notice_fulltext FOR (n:Notice) ON EACH [n.title, n.body]`,
			query:      `CREATE FULLTEXT INDEX bolt_notice_fulltext IF NOT EXISTS FOR (n:Notice) ON EACH [n.title, n.body]`,
			schemaName: "bolt_notice_fulltext",
		},
		{
			create:     `CREATE VECTOR INDEX bolt_notice_vector FOR (n:Notice) ON (n.embedding) OPTIONS {indexConfig: {'vector.dimensions': 2}}`,
			query:      `CREATE VECTOR INDEX bolt_notice_vector IF NOT EXISTS FOR (n:Notice) ON (n.embedding) OPTIONS {indexConfig: {'vector.dimensions': 2}}`,
			schemaName: "bolt_notice_vector",
		},
		{
			query:      `CREATE LOOKUP INDEX gql_lookup_node IF NOT EXISTS FOR (n) ON EACH labels(n)`,
			schemaName: "gql_lookup_node",
		},
	} {
		if tc.create != "" {
			created, err := session.Run(tc.create, nil)
			if err != nil {
				t.Fatalf("create schema object %q: %v", tc.create, err)
			}
			if _, err := created.Consume(); err != nil {
				t.Fatalf("consume schema object %q: %v", tc.create, err)
			}
		}
		result, err := session.Run(tc.query, nil)
		if err != nil {
			t.Fatalf("IF NOT EXISTS %q: %v", tc.query, err)
		}
		summary, err := result.Consume()
		if err != nil {
			t.Fatalf("consume IF NOT EXISTS %q: %v", tc.query, err)
		}
		found := false
		for _, status := range summary.GqlStatusObjects() {
			if status.IsNotification() && strings.Contains(status.StatusDescription(), tc.schemaName) {
				found = true
				break
			}
		}
		if !found {
			var details []string
			for _, status := range summary.GqlStatusObjects() {
				details = append(details, fmt.Sprintf("%s notification=%t: %s", status.GqlStatus(), status.IsNotification(), status.StatusDescription()))
			}
			t.Fatalf("Bolt summary lacks schema already-exists notification for %q: %v", tc.query, details)
		}
		notifications := summary.Notifications()
		if len(notifications) != 1 {
			t.Fatalf("notifications for %q = %#v, want one", tc.query, notifications)
		}
		notification := notifications[0]
		if tc.existingLabel != "" && !strings.Contains(notification.Description(), tc.existingLabel) {
			t.Errorf("name-conflict notification description = %q, want existing definition containing %q", notification.Description(), tc.existingLabel)
		}
		if notification.Code() != "Neo.ClientNotification.Schema.IndexOrConstraintAlreadyExists" ||
			!strings.Contains(notification.Title(), "has no effect") || !strings.Contains(notification.Description(), tc.schemaName) ||
			notification.RawSeverityLevel() != "INFORMATION" || notification.RawCategory() != "SCHEMA" {
			t.Errorf("notification for %q = code %q title %q description %q severity %q category %q",
				tc.query, notification.Code(), notification.Title(), notification.Description(), notification.RawSeverityLevel(), notification.RawCategory())
		}
	}
}

func TestSchemaIfNotExistsNotificationsMatchNeo4jEnterprise(t *testing.T) {
	neoURI := os.Getenv("NEO4J_ENTERPRISE_URI")
	if neoURI == "" {
		t.Skip("set NEO4J_ENTERPRISE_URI to run the schema-notification differential")
	}
	neoUser := os.Getenv("NEO4J_ENTERPRISE_USER")
	if neoUser == "" {
		neoUser = "neo4j"
	}
	neoPassword := os.Getenv("NEO4J_ENTERPRISE_PASSWORD")
	if neoPassword == "" {
		neoPassword = "password"
	}
	neoDriver, err := neo4j.NewDriver(neoURI, neo4j.BasicAuth(neoUser, neoPassword, ""))
	if err != nil {
		t.Fatalf("connect Neo4j Enterprise oracle: %v", err)
	}
	defer neoDriver.Close()
	if err := neoDriver.VerifyConnectivity(); err != nil {
		t.Fatalf("verify Neo4j Enterprise oracle: %v", err)
	}
	localURI, cleanup := startServer(t)
	defer cleanup()
	localDriver := newDriver(t, localURI)
	defer localDriver.Close()

	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	type notificationSnapshot struct {
		code, title, description, severity, category, gqlStatus string
		position                                                string
	}
	type schemaProbe struct {
		name, objectKind, create, noop string
	}
	probes := []schemaProbe{
		{"notify_range_" + suffix, "INDEX", `CREATE RANGE INDEX %s FOR (n:%s) ON (n.value)`, `CREATE RANGE INDEX %s IF NOT EXISTS FOR (n:%s) ON (n.value)`},
		{"notify_point_" + suffix, "INDEX", `CREATE POINT INDEX %s FOR (n:%s) ON (n.location)`, `CREATE POINT INDEX %s IF NOT EXISTS FOR (n:%s) ON (n.location)`},
		{"notify_text_" + suffix, "INDEX", `CREATE TEXT INDEX %s FOR (n:%s) ON (n.text)`, `CREATE TEXT INDEX %s IF NOT EXISTS FOR (n:%s) ON (n.text)`},
		{"notify_fulltext_" + suffix, "INDEX", `CREATE FULLTEXT INDEX %s FOR (n:%s) ON EACH [n.title, n.body]`, `CREATE FULLTEXT INDEX %s IF NOT EXISTS FOR (n:%s) ON EACH [n.title, n.body]`},
		{"notify_vector_" + suffix, "INDEX", "CREATE VECTOR INDEX %s FOR (n:%s) ON (n.embedding) OPTIONS {indexConfig: {`vector.dimensions`: 2}}", "CREATE VECTOR INDEX %s IF NOT EXISTS FOR (n:%s) ON (n.embedding) OPTIONS {indexConfig: {`vector.dimensions`: 2}}"},
		{"notify_unique_" + suffix, "CONSTRAINT", `CREATE CONSTRAINT %s FOR (n:%s) REQUIRE n.email IS UNIQUE`, `CREATE CONSTRAINT %s IF NOT EXISTS FOR (n:%s) REQUIRE n.email IS UNIQUE`},
		{"notify_rel_key_" + suffix, "CONSTRAINT", `CREATE CONSTRAINT %s FOR ()-[r:%s]-() REQUIRE r.id IS RELATIONSHIP KEY`, `CREATE CONSTRAINT %s IF NOT EXISTS FOR ()-[r:%s]-() REQUIRE r.id IS RELATIONSHIP KEY`},
		{"notify_property_type_" + suffix, "CONSTRAINT", `CREATE CONSTRAINT %s FOR (n:%s) REQUIRE n.value IS :: STRING`, `CREATE CONSTRAINT %s IF NOT EXISTS FOR (n:%s) REQUIRE n.value IS :: STRING`},
		{"notify_existence_" + suffix, "CONSTRAINT", `CREATE CONSTRAINT %s FOR (n:%s) REQUIRE n.value IS NOT NULL`, `CREATE CONSTRAINT %s IF NOT EXISTS FOR (n:%s) REQUIRE n.value IS NOT NULL`},
	}
	cleanupSchemas := func(driver neo4j.Driver, database string) {
		for _, probe := range probes {
			query := "DROP " + probe.objectKind + " " + probe.name + " IF EXISTS"
			if session := driver.NewSession(neo4j.SessionConfig{DatabaseName: database}); session != nil {
				if result, runErr := session.Run(query, nil); runErr == nil {
					_, _ = result.Consume()
				}
				session.Close()
			}
		}
	}
	defer cleanupSchemas(neoDriver, "neo4j")
	defer cleanupSchemas(localDriver, "gql")
	run := func(driver neo4j.Driver, database, query string) (notificationSnapshot, error) {
		session := driver.NewSession(neo4j.SessionConfig{DatabaseName: database})
		defer session.Close()
		result, err := session.Run(query, nil)
		if err != nil {
			return notificationSnapshot{}, err
		}
		summary, err := result.Consume()
		if err != nil {
			return notificationSnapshot{}, err
		}
		notifications := summary.Notifications()
		if len(notifications) != 1 {
			return notificationSnapshot{}, fmt.Errorf("got %d notifications, want one: %#v", len(notifications), notifications)
		}
		notification := notifications[0]
		snapshot := notificationSnapshot{
			code: notification.Code(), title: notification.Title(), description: notification.Description(),
			severity: notification.RawSeverityLevel(), category: notification.RawCategory(),
		}
		for _, status := range summary.GqlStatusObjects() {
			if status.IsNotification() {
				snapshot.gqlStatus = status.GqlStatus()
				break
			}
		}
		if position := notification.Position(); position != nil {
			snapshot.position = fmt.Sprintf("%d:%d:%d", position.Offset(), position.Line(), position.Column())
		}
		return snapshot, nil
	}
	for index, probe := range probes {
		label := "Notify" + suffix + "N" + fmt.Sprint(index)
		if strings.Contains(probe.create, "-[r:") {
			label = "NotifyRel" + suffix + "R" + fmt.Sprint(index)
		}
		create := fmt.Sprintf(probe.create, probe.name, label)
		noop := fmt.Sprintf(probe.noop, probe.name, label)
		for _, endpoint := range []struct {
			name, database string
			driver         neo4j.Driver
		}{{"neo4j", "neo4j", neoDriver}, {"gql", "gql", localDriver}} {
			session := endpoint.driver.NewSession(neo4j.SessionConfig{DatabaseName: endpoint.database})
			result, err := session.Run(create, nil)
			if err == nil {
				_, err = result.Consume()
			}
			session.Close()
			if err != nil {
				t.Fatalf("%s CREATE %s: %v", endpoint.name, create, err)
			}
		}
		neoNotification, err := run(neoDriver, "neo4j", noop)
		if err != nil {
			t.Fatalf("Neo4j notification for %q: %v", noop, err)
		}
		localNotification, err := run(localDriver, "gql", noop)
		if err != nil {
			t.Fatalf("GrafQLite notification for %q: %v", noop, err)
		}
		if neoNotification != localNotification {
			t.Errorf("notification parity for %q differs:\n  Neo4j:   %+v\n  gql:     %+v", noop, neoNotification, localNotification)
		}
	}
}

func TestSystemUpgradeProceduresOnStandaloneBoltServer(t *testing.T) {
	database, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	server := NewServerWithUsers(database, "graphdb 1.0", map[string]User{
		"admin":  {Password: "admin-secret", Roles: []string{"admin"}},
		"reader": {Password: "reader-secret", Roles: []string{"reader"}},
	})
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go server.Serve(listener)
	defer listener.Close()
	uri := fmt.Sprintf("bolt://127.0.0.1:%d", listener.Addr().(*net.TCPAddr).Port)
	driverFor := func(user, password string) neo4j.Driver {
		t.Helper()
		driver, err := neo4j.NewDriver(uri, neo4j.BasicAuth(user, password, ""))
		if err != nil {
			t.Fatal(err)
		}
		return driver
	}
	admin := driverFor("admin", "admin-secret")
	defer admin.Close()
	system := admin.NewSession(neo4j.SessionConfig{DatabaseName: "system"})
	defer system.Close()
	for _, query := range []string{"CALL dbms.upgradeStatus()", "CALL dbms.upgrade()"} {
		result, err := system.Run(query, nil)
		if err != nil {
			t.Fatalf("RUN %q on standalone virtual system database: %v", query, err)
		}
		if _, err := result.Consume(); err != nil {
			t.Fatalf("consume %q on standalone virtual system database: %v", query, err)
		}
	}
	if result, err := system.Run("RETURN 1", nil); err == nil {
		_, err = result.Consume()
		if err == nil {
			t.Fatal("ordinary graph query was executed against the standalone server's system catalog")
		}
	}
	defaultSession := admin.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer defaultSession.Close()
	if result, err := defaultSession.Run("CALL dbms.upgradeStatus()", nil); err == nil {
		_, err = result.Consume()
		if err == nil || !strings.Contains(err.Error(), "executed against the system database") {
			t.Fatalf("upgradeStatus outside system returned error %v", err)
		}
	}
	reader := driverFor("reader", "reader-secret")
	defer reader.Close()
	readerSystem := reader.NewSession(neo4j.SessionConfig{DatabaseName: "system"})
	defer readerSystem.Close()
	if result, err := readerSystem.Run("CALL dbms.upgradeStatus()", nil); err == nil {
		_, err = result.Consume()
		if err == nil {
			t.Fatal("reader executed the administrative system upgrade procedure")
		}
	}
}

func TestListConnectionsReportsCurrentBoltSession(t *testing.T) {
	uri, cleanup := startAuthServer(t)
	defer cleanup()
	drv, err := neo4j.NewDriver(uri, neo4j.BasicAuth("gql", "secret", ""))
	if err != nil {
		t.Fatalf("new driver: %v", err)
	}
	if err := drv.VerifyConnectivity(); err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer drv.Close()
	peer, err := neo4j.NewDriver(uri, neo4j.BasicAuth("gql", "secret", ""))
	if err != nil {
		t.Fatalf("new peer driver: %v", err)
	}
	defer peer.Close()
	if err := peer.VerifyConnectivity(); err != nil {
		t.Fatalf("peer connect: %v", err)
	}
	peerSession := peer.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer peerSession.Close()
	peerResult, err := peerSession.Run("RETURN 1", nil)
	if err != nil {
		t.Fatalf("peer session: %v", err)
	}
	if _, err := peerResult.Consume(); err != nil {
		t.Fatalf("peer session result: %v", err)
	}
	session := drv.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer session.Close()
	result, err := session.Run("CALL dbms.listConnections()", nil)
	if err != nil {
		t.Fatalf("dbms.listConnections rejected: %v", err)
	}
	records, err := result.Collect()
	if err != nil || len(records) < 2 || len(records[0].Values) != 7 {
		t.Fatalf("dbms.listConnections records=%#v err=%v", records, err)
	}
	if records[0].Values[3] != "gql" || records[0].Values[2] != "bolt" {
		t.Fatalf("connection metadata=%#v", records[0].Values)
	}
	if records[0].Values[4] == "" {
		t.Fatalf("connection user agent is empty: %#v", records[0].Values)
	}
}

func TestBoltKillConnectionTerminatesPeerAndRollsBackTransaction(t *testing.T) {
	d, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	server := NewServerWithUsers(d, "graphdb 1.0", map[string]User{
		"admin":   {Password: "admin-secret", Roles: []string{"admin"}},
		"peer":    {Password: "peer-secret", Roles: []string{"publisher"}},
		"monitor": {Password: "monitor-secret", Roles: []string{"monitor"}},
	})
	server.rolePrivileges["monitor"] = []Privilege{
		{Effect: "GRANT", Scope: "DATABASE", Graph: "gql", Action: "SHOW TRANSACTION", Users: []string{"peer"}},
		{Effect: "GRANT", Scope: "DATABASE", Graph: "gql", Action: "TERMINATE TRANSACTION", Users: []string{"peer"}},
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		_ = d.Close()
		t.Fatal(err)
	}
	go server.Serve(listener)
	t.Cleanup(func() {
		_ = listener.Close()
		_ = d.Close()
	})
	uri := fmt.Sprintf("bolt://127.0.0.1:%d", listener.Addr().(*net.TCPAddr).Port)
	newAuthDriver := func(username, password string) neo4j.Driver {
		t.Helper()
		driver, err := neo4j.NewDriver(uri, neo4j.BasicAuth(username, password, ""))
		if err != nil {
			t.Fatal(err)
		}
		if err := driver.VerifyConnectivity(); err != nil {
			t.Fatal(err)
		}
		return driver
	}

	peerDriver := newAuthDriver("peer", "peer-secret")
	defer peerDriver.Close()
	peer := peerDriver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer peer.Close()
	tx, err := peer.BeginTransaction()
	if err != nil {
		t.Fatal(err)
	}
	write, err := tx.Run("CREATE (:KilledConnectionProbe)", nil)
	if err != nil {
		t.Fatalf("write in peer transaction: %v", err)
	}
	if _, err := write.Consume(); err != nil {
		t.Fatalf("consume peer transaction write: %v", err)
	}

	var targetID string
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		server.connectionsMu.RLock()
		for id, state := range server.connectionStates {
			if state.txn != nil {
				targetID = id
				break
			}
		}
		server.connectionsMu.RUnlock()
		if targetID != "" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if targetID == "" {
		t.Fatal("peer Bolt connection with an active transaction was not registered")
	}

	adminDriver := newAuthDriver("admin", "admin-secret")
	defer adminDriver.Close()
	admin := adminDriver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer admin.Close()
	adminProbe, err := admin.Run("RETURN 1", nil)
	if err != nil {
		t.Fatalf("open admin Bolt connection: %v", err)
	}
	if _, err := adminProbe.Consume(); err != nil {
		t.Fatal(err)
	}
	var adminID string
	server.connectionsMu.RLock()
	for id, state := range server.connectionStates {
		if state.principal == "admin" {
			adminID = id
			break
		}
	}
	server.connectionsMu.RUnlock()
	if adminID == "" {
		t.Fatal("admin Bolt connection was not registered")
	}
	monitorDriver := newAuthDriver("monitor", "monitor-secret")
	defer monitorDriver.Close()
	monitor := monitorDriver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer monitor.Close()
	listed, err := monitor.Run("CALL dbms.listTransactions() YIELD username RETURN username", nil)
	if err != nil {
		t.Fatalf("target-user-scoped dbms.listTransactions: %v", err)
	}
	listedRows, err := listed.Collect()
	if err != nil {
		t.Fatalf("consume target-user-scoped dbms.listTransactions: %v", err)
	}
	var visiblePeer bool
	var visibleMonitor bool
	for _, row := range listedRows {
		if len(row.Values) == 1 && row.Values[0] == "peer" {
			visiblePeer = true
		}
		if len(row.Values) == 1 && row.Values[0] == "monitor" {
			visibleMonitor = true
		}
	}
	if !visiblePeer || !visibleMonitor {
		t.Fatalf("SHOW TRANSACTION (peer) visibility: peer=%v monitor=%v rows=%#v; expected scoped peer plus monitor's own transaction", visiblePeer, visibleMonitor, listedRows)
	}
	showTransactions, err := monitor.Run("SHOW TRANSACTIONS YIELD username RETURN username", nil)
	if err != nil {
		t.Fatalf("target-user-scoped SHOW TRANSACTIONS: %v", err)
	}
	showRows, err := showTransactions.Collect()
	if err != nil {
		t.Fatalf("consume target-user-scoped SHOW TRANSACTIONS: %v", err)
	}
	visiblePeer = false
	visibleMonitor = false
	for _, row := range showRows {
		if len(row.Values) == 1 && row.Values[0] == "peer" {
			visiblePeer = true
		}
		if len(row.Values) == 1 && row.Values[0] == "monitor" {
			visibleMonitor = true
		}
	}
	if !visiblePeer || !visibleMonitor {
		t.Fatalf("SHOW TRANSACTION (peer) visibility through SHOW TRANSACTIONS: peer=%v monitor=%v rows=%#v; expected scoped peer plus monitor's own transaction", visiblePeer, visibleMonitor, showRows)
	}
	readerDriver := newAuthDriver("peer", "peer-secret")
	defer readerDriver.Close()
	reader := readerDriver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer reader.Close()
	denied, err := reader.Run("CALL dbms.killConnection($id)", map[string]any{"id": adminID})
	if err == nil {
		_, err = denied.Consume()
	}
	if err == nil {
		t.Fatal("reader unexpectedly terminated another user's connection")
	}
	server.connectionsMu.RLock()
	adminState := server.connectionStates[adminID]
	server.connectionsMu.RUnlock()
	if adminState == nil || adminState.terminated.Load() {
		t.Fatal("unauthorized termination changed the admin connection")
	}
	kill, err := admin.Run("CALL dbms.killConnection($id)", map[string]any{"id": targetID})
	if err != nil {
		t.Fatalf("CALL dbms.killConnection: %v", err)
	}
	rows, err := kill.Collect()
	if err != nil || len(rows) != 1 || len(rows[0].Values) != 3 || rows[0].Values[0] != targetID || rows[0].Values[2] != "Connection found" {
		t.Fatalf("kill result=%#v err=%v", rows, err)
	}
	if err := tx.Commit(); err == nil {
		t.Fatal("commit on killed connection unexpectedly succeeded")
	}

	countResult, err := admin.Run("MATCH (n:KilledConnectionProbe) RETURN count(n)", nil)
	if err != nil {
		t.Fatalf("check killed transaction rollback: %v", err)
	}
	countRows, err := countResult.Collect()
	if err != nil || len(countRows) != 1 || countRows[0].Values[0] != int64(0) {
		t.Fatalf("killed transaction left data behind: rows=%#v err=%v", countRows, err)
	}

	legacyPeer := peerDriver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer legacyPeer.Close()
	legacyTx, err := legacyPeer.BeginTransaction()
	if err != nil {
		t.Fatal(err)
	}
	defer legacyTx.Rollback()
	legacyWrite, err := legacyTx.Run("CREATE (:KilledLegacyTransactionProbe)", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := legacyWrite.Consume(); err != nil {
		t.Fatal(err)
	}
	var legacyTargetID string
	legacyDeadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(legacyDeadline) {
		server.connectionsMu.RLock()
		for id, state := range server.connectionStates {
			if state.principal == "peer" && state.txn != nil && id != targetID {
				legacyTargetID = id
				break
			}
		}
		server.connectionsMu.RUnlock()
		if legacyTargetID != "" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if legacyTargetID == "" {
		t.Fatal("peer Bolt connection for the legacy transaction procedure was not registered")
	}
	transactionID := "gql-transaction-" + legacyTargetID
	legacyKill, err := monitor.Run("CALL dbms.killTransaction($id) YIELD transactionId, username, message RETURN transactionId, username, message", map[string]any{"id": transactionID})
	if err != nil {
		t.Fatalf("CALL dbms.killTransaction: %v", err)
	}
	legacyRows, err := legacyKill.Collect()
	if err != nil || len(legacyRows) != 1 || legacyRows[0].Values[0] != transactionID || legacyRows[0].Values[2] != "Transaction found" {
		var values any
		if len(legacyRows) > 0 {
			values = legacyRows[0].Values
		}
		t.Fatalf("legacy transaction kill rows=%#v values=%#v err=%v", legacyRows, values, err)
	}
	if err := legacyTx.Commit(); err == nil {
		t.Fatal("commit on legacy-terminated transaction unexpectedly succeeded")
	}
	legacyCount, err := admin.Run("MATCH (n:KilledLegacyTransactionProbe) RETURN count(n)", nil)
	if err != nil {
		t.Fatal(err)
	}
	legacyCountRows, err := legacyCount.Collect()
	if err != nil || len(legacyCountRows) != 1 || legacyCountRows[0].Values[0] != int64(0) {
		t.Fatalf("legacy-terminated transaction left data behind: rows=%#v err=%v", legacyCountRows, err)
	}

	pluralPeer := peerDriver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer pluralPeer.Close()
	pluralTx, err := pluralPeer.BeginTransaction()
	if err != nil {
		t.Fatal(err)
	}
	defer pluralTx.Rollback()
	pluralWrite, err := pluralTx.Run("CREATE (:KilledLegacyPluralProbe)", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pluralWrite.Consume(); err != nil {
		t.Fatal(err)
	}
	var pluralTargetID string
	pluralDeadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(pluralDeadline) {
		server.connectionsMu.RLock()
		for id, state := range server.connectionStates {
			if state.principal == "peer" && state.txn != nil && id != targetID && id != legacyTargetID {
				pluralTargetID = id
				break
			}
		}
		server.connectionsMu.RUnlock()
		if pluralTargetID != "" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if pluralTargetID == "" {
		t.Fatal("peer Bolt connection for dbms.killTransactions was not registered")
	}
	pluralTransactionID := "gql-transaction-" + pluralTargetID
	killTransactions, err := admin.Run("CALL dbms.killTransactions($ids) YIELD transactionId, username, message RETURN transactionId, username, message", map[string]any{"ids": []string{pluralTransactionID}})
	if err != nil {
		t.Fatalf("CALL dbms.killTransactions: %v", err)
	}
	killTransactionRows, err := killTransactions.Collect()
	if err != nil || len(killTransactionRows) != 1 || killTransactionRows[0].Values[0] != pluralTransactionID || killTransactionRows[0].Values[2] != "Transaction found" {
		t.Fatalf("dbms.killTransactions rows=%#v err=%v", killTransactionRows, err)
	}
	if err := pluralTx.Commit(); err == nil {
		t.Fatal("commit on transaction terminated by dbms.killTransactions unexpectedly succeeded")
	}
	pluralCount, err := admin.Run("MATCH (n:KilledLegacyPluralProbe) RETURN count(n)", nil)
	if err != nil {
		t.Fatal(err)
	}
	pluralCountRows, err := pluralCount.Collect()
	if err != nil || len(pluralCountRows) != 1 || pluralCountRows[0].Values[0] != int64(0) {
		t.Fatalf("dbms.killTransactions did not roll back the target transaction: rows=%#v err=%v", pluralCountRows, err)
	}

	plural, err := admin.Run("CALL dbms.killConnections($ids)", map[string]any{"ids": []string{"missing-connection-id"}})
	if err != nil {
		t.Fatalf("CALL dbms.killConnections: %v", err)
	}
	pluralRows, err := plural.Collect()
	if err != nil || len(pluralRows) != 1 || pluralRows[0].Values[0] != "missing-connection-id" || pluralRows[0].Values[1] != "n/a" || pluralRows[0].Values[2] != "No connection found with this id" {
		t.Fatalf("plural kill result=%#v err=%v", pluralRows, err)
	}
}

func TestBoltRoleAuthorization(t *testing.T) {
	t.Helper()
	const testFunction = "app.boltEcho"
	const testAggregate = "app.boltTotal"
	cypher.UnregisterUserFunction(testFunction)
	cypher.UnregisterUserAggregateFunction(testAggregate)
	t.Cleanup(func() {
		cypher.UnregisterUserFunction(testFunction)
		cypher.UnregisterUserAggregateFunction(testAggregate)
	})
	if err := cypher.RegisterUserFunctionWithRoles(testFunction, "Echoes its argument.", "app.boltEcho(value :: STRING) :: STRING", "STRING", 1, 1, nil, []string{"publisher"}, func(args []any) (any, error) {
		return args[0], nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := cypher.RegisterUserAggregateFunction(testAggregate, "Sums integer values.", "app.boltTotal(value :: INTEGER) :: INTEGER", "INTEGER", 1, 1, nil, nil,
		func() any { return int64(0) },
		func(state any, args []any) (any, error) { return state.(int64) + args[0].(int64), nil },
		func(state any) (any, error) { return state, nil },
	); err != nil {
		t.Fatal(err)
	}
	m, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	remoteManager, err := db.OpenManager(t.TempDir())
	if err != nil {
		_ = m.Close()
		t.Fatal(err)
	}
	remoteServer := NewServerWithManager(remoteManager, "allocation target")
	remoteListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		_ = remoteManager.Close()
		_ = m.Close()
		t.Fatal(err)
	}
	go remoteServer.Serve(remoteListener)
	defer func() {
		_ = remoteListener.Close()
		_ = remoteManager.Close()
	}()
	srv := NewServerWithManagerUsers(m, "graphdb 1.0", map[string]User{
		"admin":    {Password: "admin-pass", Roles: []string{"admin"}},
		"writer":   {Password: "writer-pass", Roles: []string{"writer"}},
		"reader":   {Password: "reader-pass", Roles: []string{"reader"}},
		"operator": {Password: "operator-pass", Roles: []string{"operator", "reader"}},
	})
	var tlsReloadCalls atomic.Int64
	srv.SetTLSReloader(func() error {
		tlsReloadCalls.Add(1)
		return nil
	})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		m.Close()
		t.Fatal(err)
	}
	go srv.Serve(ln)
	defer func() { _ = ln.Close(); _ = m.Close() }()
	uri := fmt.Sprintf("bolt://127.0.0.1:%d", ln.Addr().(*net.TCPAddr).Port)
	open := func(name, password string) neo4j.Driver {
		driver, err := neo4j.NewDriver(uri, neo4j.BasicAuth(name, password, ""))
		if err != nil {
			t.Fatalf("new %s driver: %v", name, err)
		}
		if err := driver.VerifyConnectivity(); err != nil {
			driver.Close()
			t.Fatalf("connect %s: %v", name, err)
		}
		return driver
	}

	reader := open("reader", "reader-pass")
	defer reader.Close()
	readSession := reader.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	if result, err := readSession.Run("RETURN 1 AS value", nil); err != nil {
		t.Fatalf("reader read rejected: %v", err)
	} else if _, err := result.Consume(); err != nil {
		t.Fatalf("reader read consume failed: %v", err)
	}
	aggregateResult, err := readSession.Run("UNWIND [1, 2, 3] AS value RETURN app.boltTotal(value) AS total", nil)
	if err != nil {
		t.Fatalf("reader aggregate UDF rejected over Bolt: %v", err)
	}
	aggregateRecord, err := aggregateResult.Single()
	if err != nil || aggregateRecord.Values[0] != int64(6) {
		t.Fatalf("reader aggregate UDF result = %#v err=%v", aggregateRecord, err)
	}
	writeResult, err := readSession.Run("CREATE (:ReaderBlocked)", nil)
	if err == nil {
		_, err = writeResult.Consume()
	}
	readSession.Close()
	if neoErr, ok := err.(*neo4j.Neo4jError); !ok || neoErr.Code != "Neo.ClientError.Security.Forbidden" {
		t.Fatalf("reader write error = %v, want Security.Forbidden", err)
	}

	writer := open("writer", "writer-pass")
	defer writer.Close()
	writerSession := writer.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	if _, err := writerSession.Run("CREATE (:WriterAllowed)", nil); err != nil {
		t.Fatalf("writer mutation rejected: %v", err)
	}
	adminResult, err := writerSession.Run("SHOW DATABASES", nil)
	if err == nil {
		_, err = adminResult.Consume()
	}
	if neoErr, ok := err.(*neo4j.Neo4jError); !ok || neoErr.Code != "Neo.ClientError.Security.Forbidden" {
		t.Fatalf("writer admin error = %v, want Security.Forbidden", err)
	}
	infoResult, err := writerSession.Run("CALL dbms.info()", nil)
	if err != nil {
		t.Fatalf("writer dbms.info rejected: %v", err)
	}
	if _, err := infoResult.Consume(); err != nil {
		t.Fatalf("writer dbms.info consume failed: %v", err)
	}
	configResult, err := writerSession.Run("CALL dbms.listConfig()", nil)
	if err == nil {
		_, err = configResult.Consume()
	}
	if neoErr, ok := err.(*neo4j.Neo4jError); !ok || neoErr.Code != "Neo.ClientError.Security.Forbidden" {
		t.Fatalf("writer admin procedure error = %v, want Security.Forbidden", err)
	}
	poolsResult, err := writerSession.Run("CALL dbms.listPools()", nil)
	if err == nil {
		_, err = poolsResult.Consume()
	}
	if neoErr, ok := err.(*neo4j.Neo4jError); !ok || neoErr.Code != "Neo.ClientError.Security.Forbidden" {
		t.Fatalf("writer memory-pool procedure error = %v, want Security.Forbidden", err)
	}
	reloadResult, err := writerSession.Run("CALL dbms.reloadProcedures()", nil)
	if err == nil {
		_, err = reloadResult.Consume()
	}
	if neoErr, ok := err.(*neo4j.Neo4jError); !ok || neoErr.Code != "Neo.ClientError.Security.Forbidden" {
		t.Fatalf("writer procedure-reload error = %v, want Security.Forbidden", err)
	}
	reloadFunctionsResult, err := writerSession.Run("CALL dbms.reloadFunctions()", nil)
	if err == nil {
		_, err = reloadFunctionsResult.Consume()
	}
	if neoErr, ok := err.(*neo4j.Neo4jError); !ok || neoErr.Code != "Neo.ClientError.Security.Forbidden" {
		t.Fatalf("writer function-reload error = %v, want Security.Forbidden", err)
	}
	nestedResult, err := writerSession.Run("MATCH (n) CALL dbms.listConfig() YIELD name RETURN name", nil)
	if err == nil {
		_, err = nestedResult.Consume()
	}
	if neoErr, ok := err.(*neo4j.Neo4jError); !ok || neoErr.Code != "Neo.ClientError.Security.Forbidden" {
		t.Fatalf("nested writer admin procedure error = %v, want Security.Forbidden", err)
	}
	for _, query := range []string{
		"CALL dbms.security.clearAuthCache()",
		"CALL dbms.security.reloadTLS()",
		"MATCH (n) CALL dbms.listPools() YIELD pool RETURN pool",
		`CYPHER 25 { CALL dbms.listConfig() YIELD name RETURN name UNION ALL CALL dbms.listConfig() YIELD name RETURN name } UNION ALL RETURN 'after' AS name`,
		`CYPHER 25 WHEN true THEN { CALL dbms.listConfig() YIELD name RETURN name } ELSE { RETURN 'after' AS name }`,
	} {
		result, queryErr := writerSession.Run(query, nil)
		if queryErr == nil {
			_, queryErr = result.Consume()
		}
		if neoErr, ok := queryErr.(*neo4j.Neo4jError); !ok || neoErr.Code != "Neo.ClientError.Security.Forbidden" {
			t.Errorf("writer procedure authorization for query %q = %v, want Security.Forbidden", query, queryErr)
		}
	}
	udfResult, err := writerSession.Run("RETURN app.boltEcho('public') AS value", nil)
	if err != nil {
		t.Fatalf("PUBLIC user-function grant rejected: %v", err)
	}
	udfRecords, err := udfResult.Collect()
	if err != nil || len(udfRecords) != 1 || udfRecords[0].Values[0] != "public" {
		t.Fatalf("PUBLIC user-function result = %#v err=%v", udfRecords, err)
	}
	writerSession.Close()

	admin := open("admin", "admin-pass")
	defer admin.Close()
	adminSession := admin.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	if _, err := adminSession.Run("SHOW DATABASES", nil); err != nil {
		t.Fatalf("admin query rejected: %v", err)
	}
	reloadedProcedures, err := adminSession.Run("CALL dbms.reloadProcedures()", nil)
	if err != nil {
		t.Fatalf("admin procedure reload rejected over Bolt: %v", err)
	}
	if rows, err := reloadedProcedures.Collect(); err != nil || len(rows) != 0 {
		t.Fatalf("admin procedure reload rows = %#v, err=%v; want empty when no file-backed WASM plugins are loaded", rows, err)
	}
	reloadedFunctions, err := adminSession.Run("CALL dbms.reloadFunctions()", nil)
	if err != nil {
		t.Fatalf("admin function reload rejected over Bolt: %v", err)
	}
	if rows, err := reloadedFunctions.Collect(); err != nil || len(rows) != 0 {
		t.Fatalf("admin function reload rows = %#v, err=%v; want empty when no file-backed WASM functions are loaded", rows, err)
	}
	pools, err := adminSession.Run("CALL dbms.listPools() YIELD pool, databaseName, heapMemoryUsedBytes, nativeMemoryUsedBytes RETURN pool, databaseName, heapMemoryUsedBytes, nativeMemoryUsedBytes", nil)
	if err != nil {
		t.Fatalf("admin listPools query rejected: %v", err)
	}
	poolRows, err := pools.Collect()
	if err != nil || len(poolRows) != 1 || poolRows[0].Values[0] != "Go heap" || poolRows[0].Values[1] != nil || poolRows[0].Values[3] != nil {
		t.Fatalf("admin listPools rows = %#v err=%v", poolRows, err)
	}
	for _, query := range []string{
		"DENY EXECUTE PROCEDURE dbms.info ON DBMS TO PUBLIC",
		"DENY EXECUTE USER DEFINED FUNCTION app.boltEcho ON DBMS TO PUBLIC",
	} {
		result, err := adminSession.Run(query, nil)
		if err != nil {
			t.Fatalf("deny PUBLIC execute privilege %q: %v", query, err)
		}
		if _, err := result.Consume(); err != nil {
			t.Fatalf("consume PUBLIC execute deny %q: %v", query, err)
		}
	}
	publicDenied := writer.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	for _, query := range []string{"CALL dbms.info()", "RETURN app.boltEcho('denied')"} {
		result, queryErr := publicDenied.Run(query, nil)
		if queryErr == nil {
			_, queryErr = result.Consume()
		}
		if neoErr, ok := queryErr.(*neo4j.Neo4jError); !ok || neoErr.Code != "Neo.ClientError.Security.Forbidden" {
			t.Errorf("PUBLIC execute deny %q returned %v, want Security.Forbidden", query, queryErr)
		}
	}
	publicDenied.Close()
	for _, query := range []string{
		"REVOKE DENY EXECUTE PROCEDURE dbms.info ON DBMS FROM PUBLIC",
		"REVOKE DENY EXECUTE USER DEFINED FUNCTION app.boltEcho ON DBMS FROM PUBLIC",
	} {
		result, err := adminSession.Run(query, nil)
		if err != nil {
			t.Fatalf("revoke PUBLIC execute deny %q: %v", query, err)
		}
		if _, err := result.Consume(); err != nil {
			t.Fatalf("consume PUBLIC execute revoke %q: %v", query, err)
		}
	}
	for _, query := range []string{
		"GRANT EXECUTE PROCEDURE dbms.list* ON DBMS TO writer",
		"GRANT EXECUTE FUNCTION app.boltEcho ON DBMS TO writer",
		"CREATE ROLE operator",
		"GRANT EXECUTE ADMIN PROCEDURES ON DBMS TO operator",
	} {
		result, err := adminSession.Run(query, nil)
		if err != nil {
			t.Fatalf("admin procedure grant %q rejected: %v", query, err)
		}
		if _, err := result.Consume(); err != nil {
			t.Fatalf("admin procedure grant %q consume failed: %v", query, err)
		}
	}
	adminSession.Close()
	writerSession = writer.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	udfResult, err = writerSession.Run("RETURN app.boltEcho('allowed') AS value", nil)
	if err != nil {
		t.Fatalf("granted user function rejected over Bolt: %v", err)
	}
	udfRecords, err = udfResult.Collect()
	if err != nil || len(udfRecords) != 1 || udfRecords[0].Values[0] != "allowed" {
		t.Fatalf("granted user function over Bolt = %#v err=%v", udfRecords, err)
	}
	functionsResult, err := writerSession.Run("SHOW USER DEFINED FUNCTIONS EXECUTABLE BY CURRENT USER YIELD name WHERE name = 'app.boltEcho' RETURN name", nil)
	if err != nil {
		t.Fatalf("show executable user-defined functions over Bolt: %v", err)
	}
	functions, err := functionsResult.Collect()
	if err != nil || len(functions) != 1 || functions[0].Values[0] != testFunction {
		t.Fatalf("executable user-defined functions = %#v err=%v", functions, err)
	}
	roleMetadata, err := writerSession.Run("SHOW USER DEFINED FUNCTIONS EXECUTABLE BY CURRENT USER YIELD name, rolesBoostedExecution WHERE name = 'app.boltEcho' RETURN rolesBoostedExecution", nil)
	if err != nil {
		t.Fatalf("read hidden boosted-role metadata: %v", err)
	}
	metadataRecords, err := roleMetadata.Collect()
	if err != nil || len(metadataRecords) != 1 || metadataRecords[0].Values[0] != nil {
		t.Fatalf("boosted role metadata without SHOW ROLE = %#v err=%v", metadataRecords, err)
	}
	adminSession = admin.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	showRoleGrant, err := adminSession.Run("GRANT SHOW ROLE ON DBMS TO writer", nil)
	if err != nil {
		t.Fatalf("grant SHOW ROLE for function metadata: %v", err)
	}
	if _, err := showRoleGrant.Consume(); err != nil {
		t.Fatalf("consume SHOW ROLE grant for function metadata: %v", err)
	}
	adminSession.Close()
	roleMetadata, err = writerSession.Run("SHOW USER DEFINED FUNCTIONS EXECUTABLE BY CURRENT USER YIELD name, rolesBoostedExecution WHERE name = 'app.boltEcho' RETURN rolesBoostedExecution", nil)
	if err != nil {
		t.Fatalf("read visible boosted-role metadata: %v", err)
	}
	metadataRecords, err = roleMetadata.Collect()
	if err != nil || len(metadataRecords) != 1 || !reflect.DeepEqual(metadataRecords[0].Values[0], []any{"publisher"}) {
		var values []any
		if len(metadataRecords) > 0 {
			values = metadataRecords[0].Values
		}
		t.Fatalf("boosted role metadata with SHOW ROLE = %#v err=%v", values, err)
	}
	result, err := writerSession.Run("CALL dbms.listConfig()", nil)
	if err == nil {
		_, err = result.Consume()
	}
	if err == nil {
		t.Fatal("procedure ran with EXECUTE PROCEDURE but without EXECUTE BOOSTED PROCEDURE")
	}
	adminSession = admin.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	result, err = adminSession.Run("GRANT EXECUTE BOOSTED PROCEDURES dbms.listConfig, dbms.components ON DBMS TO writer", nil)
	if err != nil {
		t.Fatalf("grant EXECUTE BOOSTED PROCEDURE: %v", err)
	}
	if _, err := result.Consume(); err != nil {
		t.Fatalf("consume EXECUTE BOOSTED PROCEDURE grant: %v", err)
	}
	result, err = writerSession.Run("CALL dbms.listConfig()", nil)
	if err != nil {
		t.Fatalf("admin procedure rejected with both matching grants: %v", err)
	}
	if _, err := result.Consume(); err != nil {
		t.Fatalf("consume admin procedure with both grants: %v", err)
	}
	result, err = writerSession.Run("MATCH (n) CALL dbms.listConfig() YIELD name RETURN name", nil)
	if err != nil {
		t.Fatalf("nested admin procedure rejected with both matching grants: %v", err)
	}
	if _, err := result.Consume(); err != nil {
		t.Fatalf("consume nested admin procedure with both grants: %v", err)
	}
	writerSession.Close()
	operator := open("operator", "operator-pass")
	defer operator.Close()
	operatorSession := operator.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	result, err = operatorSession.Run("CALL dbms.listConfig()", nil)
	if err != nil {
		t.Fatalf("admin procedure rejected with EXECUTE ADMIN PROCEDURES: %v", err)
	}
	if _, err := result.Consume(); err != nil {
		t.Fatalf("consume admin procedure with EXECUTE ADMIN PROCEDURES: %v", err)
	}
	result, err = operatorSession.Run("CALL dbms.security.reloadTLS()", nil)
	if err != nil {
		t.Fatalf("TLS reload rejected with EXECUTE ADMIN PROCEDURES: %v", err)
	}
	if _, err := result.Consume(); err != nil {
		t.Fatalf("consume TLS reload with EXECUTE ADMIN PROCEDURES: %v", err)
	}
	if got := tlsReloadCalls.Load(); got != 1 {
		t.Fatalf("TLS reload callback calls = %d, want exactly one authorized invocation", got)
	}
	result, err = operatorSession.Run("CALL dbms.security.clearAuthCache()", nil)
	if err != nil {
		t.Fatalf("clear auth cache rejected with EXECUTE ADMIN PROCEDURES: %v", err)
	}
	if _, err := result.Consume(); err != nil {
		t.Fatalf("consume clear auth cache with EXECUTE ADMIN PROCEDURES: %v", err)
	}
	adminSession = admin.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	deniedShowServers, err := operatorSession.Run(`SHOW SERVERS`, nil)
	if err == nil {
		_, err = deniedShowServers.Consume()
	}
	if neoErr, ok := err.(*neo4j.Neo4jError); !ok || neoErr.Code != "Neo.ClientError.Security.Forbidden" {
		t.Fatalf("SHOW SERVERS without SHOW SERVERS privilege error = %v, want Security.Forbidden", err)
	}
	deniedFilteredServers, err := operatorSession.Run(`SHOW SERVERS WHERE name = 'local'`, nil)
	if err == nil {
		_, err = deniedFilteredServers.Consume()
	}
	if neoErr, ok := err.(*neo4j.Neo4jError); !ok || neoErr.Code != "Neo.ClientError.Security.Forbidden" {
		t.Fatalf("SHOW SERVERS WHERE without SHOW SERVERS privilege error = %v, want Security.Forbidden", err)
	}
	result, err = adminSession.Run(`GRANT SHOW SERVERS ON DBMS TO operator`, nil)
	if err != nil {
		t.Fatalf("grant SHOW SERVERS: %v", err)
	}
	if _, err := result.Consume(); err != nil {
		t.Fatalf("consume SHOW SERVERS grant: %v", err)
	}
	defaultServerCatalog, err := operatorSession.Run(`SHOW SERVERS`, nil)
	if err != nil {
		t.Fatalf("SHOW SERVERS default view over Bolt: %v", err)
	}
	defaultServerRecords, err := defaultServerCatalog.Collect()
	if err != nil || len(defaultServerRecords) == 0 || !reflect.DeepEqual(defaultServerRecords[0].Keys, []string{"name", "address", "state", "health", "hosting"}) {
		t.Fatalf("SHOW SERVERS default Bolt records=%#v err=%v", defaultServerRecords, err)
	}
	fullServerCatalog, err := operatorSession.Run(`SHOW SERVERS YIELD *`, nil)
	if err != nil {
		t.Fatalf("SHOW SERVERS YIELD * over Bolt: %v", err)
	}
	fullServerRecords, err := fullServerCatalog.Collect()
	if err != nil || len(fullServerRecords) == 0 || !reflect.DeepEqual(fullServerRecords[0].Keys, []string{"serverId", "name", "address", "httpAddress", "httpsAddress", "state", "health", "hosting", "requestedHosting", "tags", "allowedDatabases", "deniedDatabases", "modeConstraint", "version"}) {
		t.Fatalf("SHOW SERVERS YIELD * Bolt records=%#v err=%v", fullServerRecords, err)
	}
	serverCatalog, err := operatorSession.Run(`SHOW SERVERS YIELD name RETURN name`, nil)
	if err != nil {
		t.Fatalf("SHOW SERVERS with dedicated privilege over Bolt: %v", err)
	}
	if rows, err := serverCatalog.Collect(); err != nil || len(rows) == 0 {
		t.Fatalf("SHOW SERVERS rows with dedicated privilege = %v, err=%v", rows, err)
	}
	serverCatalog, err = operatorSession.Run(`SHOW SERVERS WHERE name = 'local'`, nil)
	if err != nil {
		t.Fatalf("SHOW SERVERS WHERE with dedicated privilege over Bolt: %v", err)
	}
	if rows, err := serverCatalog.Collect(); err != nil || len(rows) != 1 {
		t.Fatalf("SHOW SERVERS WHERE rows with dedicated privilege = %v, err=%v", rows, err)
	}
	serverCatalog, err = operatorSession.Run(`SHOW SERVER YIELD name RETURN name`, nil)
	if err != nil {
		t.Fatalf("legacy SHOW SERVER alias with dedicated privilege over Bolt: %v", err)
	}
	if rows, err := serverCatalog.Collect(); err != nil || len(rows) == 0 {
		t.Fatalf("SHOW SERVER alias rows with dedicated privilege = %v, err=%v", rows, err)
	}
	for _, query := range []string{`CREATE SERVER 'cordon-bolt' OPTIONS {address: 'http://localhost:7690'}`, `ENABLE SERVER 'cordon-bolt'`} {
		result, err = adminSession.Run(query, nil)
		if err != nil {
			t.Fatalf("prepare cordonServer over Bolt with %q: %v", query, err)
		}
		if _, err := result.Consume(); err != nil {
			t.Fatalf("consume %q: %v", query, err)
		}
	}
	deniedCordon, err := operatorSession.Run(`CALL dbms.cluster.cordonServer($server)`, map[string]any{"server": "cordon-bolt"})
	if err == nil {
		_, err = deniedCordon.Consume()
	}
	if neoErr, ok := err.(*neo4j.Neo4jError); !ok || neoErr.Code != "Neo.ClientError.Security.Forbidden" {
		t.Fatalf("cordonServer without SERVER MANAGEMENT error = %v, want Security.Forbidden", err)
	}
	result, err = adminSession.Run("GRANT SERVER MANAGEMENT ON DBMS TO operator", nil)
	if err != nil {
		t.Fatalf("grant SERVER MANAGEMENT: %v", err)
	}
	if _, err := result.Consume(); err != nil {
		t.Fatalf("consume SERVER MANAGEMENT grant: %v", err)
	}
	cordonResult, err := operatorSession.Run(`CALL dbms.cluster.cordonServer($server)`, map[string]any{"server": "cordon-bolt"})
	if err != nil {
		t.Fatalf("cordonServer with SERVER MANAGEMENT over Bolt: %v", err)
	}
	if _, err := cordonResult.Consume(); err != nil {
		t.Fatalf("consume cordonServer call: %v", err)
	}
	servers, err := adminSession.Run(`SHOW SERVERS YIELD name, state WHERE name = 'cordon-bolt' RETURN state`, nil)
	if err != nil {
		t.Fatalf("SHOW SERVERS after cordonServer: %v", err)
	}
	serverRows, err := servers.Collect()
	if err != nil || len(serverRows) != 1 || serverRows[0].Values[0] != "Cordoned" {
		t.Fatalf("cordonServer Bolt state = %#v err=%v", serverRows, err)
	}
	uncordonResult, err := operatorSession.Run(`CALL dbms.cluster.uncordonServer($server)`, map[string]any{"server": "cordon-bolt"})
	if err != nil {
		t.Fatalf("uncordonServer with SERVER MANAGEMENT over Bolt: %v", err)
	}
	if _, err := uncordonResult.Consume(); err != nil {
		t.Fatalf("consume uncordonServer call: %v", err)
	}
	result, err = operatorSession.Run(`CALL dbms.cluster.setAutomaticallyEnableFreeServers(true)`, nil)
	if err != nil {
		t.Fatalf("enable automatic free-server lifecycle over Bolt: %v", err)
	}
	if _, err := result.Consume(); err != nil {
		t.Fatalf("consume automatic free-server lifecycle setting: %v", err)
	}
	result, err = adminSession.Run(`CREATE SERVER 'automatic-bolt' OPTIONS {address: 'http://localhost:7691', modeConstraint: 'PRIMARY', allowedDatabases: ['gql'], tags: ['zone-bolt']}`, nil)
	if err != nil {
		t.Fatalf("create automatically enabled server over Bolt: %v", err)
	}
	if _, err := result.Consume(); err != nil {
		t.Fatalf("consume automatic server creation: %v", err)
	}
	automaticState, err := adminSession.Run(`SHOW SERVERS YIELD name, state, modeConstraint, allowedDatabases, tags WHERE name = 'automatic-bolt' RETURN state, modeConstraint, allowedDatabases, tags`, nil)
	if err != nil {
		t.Fatalf("SHOW automatically enabled server: %v", err)
	}
	automaticRows, err := automaticState.Collect()
	if err != nil || len(automaticRows) != 1 || automaticRows[0].Values[0] != "Enabled" || automaticRows[0].Values[1] != "PRIMARY" || !reflect.DeepEqual(automaticRows[0].Values[2], []any{"gql"}) || !reflect.DeepEqual(automaticRows[0].Values[3], []any{"zone-bolt"}) {
		t.Fatalf("automatic server state over Bolt = %#v err=%v", automaticRows, err)
	}
	result, err = operatorSession.Run(`CALL dbms.cluster.setAutomaticallyEnableFreeServers(false)`, nil)
	if err != nil {
		t.Fatalf("disable automatic free-server lifecycle over Bolt: %v", err)
	}
	if _, err := result.Consume(); err != nil {
		t.Fatalf("consume automatic free-server disable: %v", err)
	}
	result, err = adminSession.Run(`CREATE SERVER 'manual-bolt' ADDRESS 'http://localhost:7692'`, nil)
	if err != nil {
		t.Fatalf("create manually enabled server over Bolt: %v", err)
	}
	if _, err := result.Consume(); err != nil {
		t.Fatalf("consume manual server creation: %v", err)
	}
	manualState, err := adminSession.Run(`SHOW SERVERS YIELD name, state WHERE name = 'manual-bolt' RETURN state`, nil)
	if err != nil {
		t.Fatalf("SHOW manually enabled server: %v", err)
	}
	manualRows, err := manualState.Collect()
	if err != nil || len(manualRows) != 1 || manualRows[0].Values[0] != "Free" {
		t.Fatalf("manual server state over Bolt = %#v err=%v", manualRows, err)
	}
	result, err = adminSession.Run(`ENABLE SERVER 'cordon-bolt'`, nil)
	if err != nil {
		t.Fatalf("re-enable cordoned server: %v", err)
	}
	if _, err := result.Consume(); err != nil {
		t.Fatalf("consume re-enable server: %v", err)
	}
	for _, query := range []string{`CREATE SERVER 'deallocate-bolt' ADDRESS '` + remoteListener.Addr().String() + `'`, `ENABLE SERVER 'deallocate-bolt'`} {
		result, err = adminSession.Run(query, nil)
		if err != nil {
			t.Fatalf("prepare single-database deallocation with %q: %v", query, err)
		}
		if _, err := result.Consume(); err != nil {
			t.Fatalf("consume %q: %v", query, err)
		}
	}
	singleReallocation, err := operatorSession.Run(`CALL dbms.cluster.reallocateDatabase('gql', true)`, nil)
	if err != nil {
		t.Fatalf("single-database reallocation dry run over Bolt: %v", err)
	}
	if _, err := singleReallocation.Consume(); err != nil {
		t.Fatalf("consume single-database reallocation dry run: %v", err)
	}
	limitedReallocation, err := operatorSession.Run(`CALL dbms.cluster.reallocateNumberOfDatabases(1, true) YIELD database, toServerName RETURN database, toServerName`, nil)
	if err != nil {
		t.Fatalf("limited reallocation dry run over Bolt: %v", err)
	}
	if _, err := limitedReallocation.Consume(); err != nil {
		t.Fatalf("consume limited reallocation dry run: %v", err)
	}
	limitedReallocation, err = operatorSession.Run(`CALL dbms.cluster.reallocateNumberOfDatabases(1)`, nil)
	if err != nil {
		t.Fatalf("limited reallocation over Bolt: %v", err)
	}
	if _, err := limitedReallocation.Consume(); err != nil {
		t.Fatalf("consume limited reallocation: %v", err)
	}
	sourceServer := ""
	sourceState := ""
	for _, row := range m.ShowServers().Rows {
		for _, hosted := range row[5].([]any) {
			if hosted == "gql" {
				sourceServer, sourceState = row[1].(string), row[3].(string)
			}
		}
	}
	if sourceServer == "" {
		t.Fatalf("no server hosts gql after reallocation: %#v", m.ShowServers().Rows)
	}
	dryRunResult, err := operatorSession.Run(`CALL dbms.cluster.deallocateNumberOfDatabases($server, 1, true)`, map[string]any{"server": sourceServer})
	if err != nil {
		t.Fatalf("deallocateNumberOfDatabases dry run over Bolt: %v", err)
	}
	dryRunRows, err := dryRunResult.Collect()
	if err != nil || len(dryRunRows) != 1 || dryRunRows[0].Values[0] != "gql" || dryRunRows[0].Values[1] != sourceServer {
		t.Fatalf("deallocateNumberOfDatabases dry-run rows=%#v err=%v", dryRunRows, err)
	}
	moveResult, err := operatorSession.Run(`CALL dbms.cluster.deallocateNumberOfDatabases($server, 1)`, map[string]any{"server": sourceServer})
	if err != nil {
		t.Fatalf("deallocateNumberOfDatabases commit over Bolt: %v", err)
	}
	moveRows, err := moveResult.Collect()
	if err != nil || len(moveRows) != 1 || moveRows[0].Values[0] != "gql" {
		t.Fatalf("deallocateNumberOfDatabases commit rows=%#v err=%v", moveRows, err)
	}
	for _, row := range m.ShowServers().Rows {
		if row[1] == sourceServer && (row[3] != sourceState || len(row[5].([]any)) != 0) {
			t.Fatalf("per-database deallocation changed server state or kept the placement: %#v", row)
		}
	}
	// This fixture exercises a second local-to-remote move. Clear the old
	// remote copy first so it models a fresh destination, not a divergent copy.
	remoteCopy, err := remoteManager.Get("gql")
	if err != nil {
		t.Fatalf("open remote test copy before preparing second move: %v", err)
	}
	if err := remoteCopy.SetReadOnly(false); err != nil {
		t.Fatalf("make remote test copy writable before preparing second move: %v", err)
	}
	if _, err := remoteManager.QueryParams("gql", `MATCH (n) DETACH DELETE n`, nil); err != nil {
		t.Fatalf("clear remote test copy before multi-server move: %v", err)
	}
	multiSource := ""
	for _, row := range m.ShowServers().Rows {
		for _, hosted := range row[5].([]any) {
			if hosted == "gql" {
				multiSource = row[1].(string)
			}
		}
	}
	if multiSource == "" {
		t.Fatalf("no server hosts gql before multi-server deallocation: %#v", m.ShowServers().Rows)
	}
	multiDryRun, err := operatorSession.Run(`CALL dbms.cluster.deallocateDatabaseFromServers($servers, 'gql', true)`, map[string]any{"servers": []any{multiSource}})
	if err != nil {
		t.Fatalf("deallocateDatabaseFromServers dry run over Bolt: %v", err)
	}
	multiDryRunRows, err := multiDryRun.Collect()
	if err != nil || len(multiDryRunRows) != 1 || multiDryRunRows[0].Values[0] != "gql" || multiDryRunRows[0].Values[1] != multiSource {
		t.Fatalf("deallocateDatabaseFromServers dry-run rows=%#v err=%v", multiDryRunRows, err)
	}
	multiMove, err := operatorSession.Run(`CALL dbms.cluster.deallocateDatabaseFromServers($servers, 'gql')`, map[string]any{"servers": []any{multiSource}})
	if err != nil {
		t.Fatalf("deallocateDatabaseFromServers commit over Bolt: %v", err)
	}
	multiMoveRows, err := multiMove.Collect()
	if err != nil || len(multiMoveRows) != 1 || multiMoveRows[0].Values[0] != "gql" {
		t.Fatalf("deallocateDatabaseFromServers commit rows=%#v err=%v", multiMoveRows, err)
	}
	for _, row := range m.ShowServers().Rows {
		if row[1] == multiSource && len(row[5].([]any)) != 0 {
			t.Fatalf("multi-server deallocation kept placement on selected server: %#v", row)
		}
	}
	adminSession.Close()
	operatorSession.Close()
}

func TestBoltBoostedUserFunctionReadsOnlyPassedEntityProperties(t *testing.T) {
	const functionName = "app.readPassedSecret"
	const legacyFunctionName = "app.legacyReadPassedSecret"
	const procedureName = "app.boostedRoleProcedure"
	const regularProcedureName = "app.contextualRoleProcedure"
	cypher.ResetProcedures()
	t.Cleanup(cypher.ResetProcedures)
	cypher.UnregisterUserFunction(functionName)
	t.Cleanup(func() { cypher.UnregisterUserFunction(functionName) })
	cypher.UnregisterUserFunction(legacyFunctionName)
	t.Cleanup(func() { cypher.UnregisterUserFunction(legacyFunctionName) })
	if err := cypher.RegisterContextualUserFunction(functionName, "Reads a property from its entity argument.", "app.readPassedSecret(entity :: ANY) :: STRING", "STRING", 1, 1, nil, []string{"boosted_reader"},
		func(ctx cypher.UserFunctionContext, args []any) (any, error) {
			value, exists, err := ctx.Property(args[0], "secret")
			if err != nil || !exists {
				return nil, err
			}
			return value, nil
		}); err != nil {
		t.Fatal(err)
	}
	if err := cypher.RegisterUserFunctionWithRoles(legacyFunctionName, "Reads a property directly from its entity argument.", "app.legacyReadPassedSecret(entity :: ANY) :: STRING", "STRING", 1, 1, nil, []string{"boosted_reader"},
		func(args []any) (any, error) {
			entity, ok := args[0].(*graph.Node)
			if !ok {
				return nil, fmt.Errorf("legacy function received %T, want *graph.Node", args[0])
			}
			entity.Props["localMutation"] = "must not persist"
			return entity.Props["secret"], nil
		}); err != nil {
		t.Fatal(err)
	}
	var procedureCalls atomic.Int64
	cypher.RegisterContextualProcedure(&cypher.Procedure{
		Name: procedureName, Admin: true, RolesBoostedExecution: []string{"boosted_reader"},
		Args: []cypher.ProcParam{{Name: "entity", Type: "ANY"}},
		Outs: []cypher.ProcOut{{Name: "value", Type: "STRING"}},
	}, func(ctx cypher.ProcedureContext, args []any) ([][]any, error) {
		if !ctx.IsBoosted() {
			return nil, fmt.Errorf("administrative procedure did not receive authorized boosted context")
		}
		value, exists, err := ctx.Property(args[0], "secret")
		if err != nil || !exists {
			return nil, err
		}
		procedureCalls.Add(1)
		return [][]any{{value}}, nil
	})
	cypher.RegisterContextualProcedure(&cypher.Procedure{
		Name: regularProcedureName, RolesBoostedExecution: []string{"boosted_reader"},
		Args: []cypher.ProcParam{{Name: "entity", Type: "ANY"}},
		Outs: []cypher.ProcOut{{Name: "value", Type: "STRING"}, {Name: "boosted", Type: "BOOLEAN"}},
	}, func(ctx cypher.ProcedureContext, args []any) ([][]any, error) {
		value, exists, err := ctx.Property(args[0], "secret")
		if err != nil {
			return nil, err
		}
		if !exists {
			value = nil
		}
		return [][]any{{value, ctx.IsBoosted()}}, nil
	})
	manager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	server := NewServerWithManagerUsers(manager, "test", map[string]User{
		"admin":   {Password: "admin-pass", Roles: []string{"admin"}},
		"limited": {Password: "limited-pass", Roles: []string{"limited_reader"}},
	})
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		_ = manager.Close()
		t.Fatal(err)
	}
	go server.Serve(listener)
	t.Cleanup(func() { _ = listener.Close(); _ = manager.Close() })
	uri := fmt.Sprintf("bolt://127.0.0.1:%d", listener.Addr().(*net.TCPAddr).Port)
	open := func(user, password string) neo4j.Driver {
		driver, err := neo4j.NewDriver(uri, neo4j.BasicAuth(user, password, ""))
		if err != nil {
			t.Fatalf("open %s driver: %v", user, err)
		}
		if err := driver.VerifyConnectivity(); err != nil {
			_ = driver.Close()
			t.Fatalf("verify %s driver connectivity: %v", user, err)
		}
		return driver
	}
	admin := open("admin", "admin-pass")
	defer admin.Close()
	adminSession := admin.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	for _, query := range []string{
		`CREATE (:Document {secret: 'classified'})`,
		`CREATE ROLE limited_reader`,
		`CREATE ROLE boosted_reader`,
		`GRANT TRAVERSE ON GRAPH gql NODES Document TO limited_reader`,
		`GRANT EXECUTE USER DEFINED FUNCTION app.* ON DBMS TO limited_reader`,
		`GRANT EXECUTE PROCEDURE app.boostedRoleProcedure ON DBMS TO limited_reader`,
		`GRANT EXECUTE BOOSTED PROCEDURE app.boostedRoleProcedure ON DBMS TO limited_reader`,
		`GRANT EXECUTE PROCEDURE app.contextualRoleProcedure ON DBMS TO limited_reader`,
		`GRANT EXECUTE BOOSTED PROCEDURE app.contextualRoleProcedure ON DBMS TO limited_reader`,
	} {
		result, err := adminSession.Run(query, nil)
		if err != nil {
			t.Fatalf("admin query %q: %v", query, err)
		}
		if _, err := result.Consume(); err != nil {
			t.Fatalf("consume admin query %q: %v", query, err)
		}
	}
	adminSession.Close()
	limited := open("limited", "limited-pass")
	defer limited.Close()
	session := limited.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer session.Close()
	read := func(want any) {
		t.Helper()
		result, err := session.Run(`MATCH (n:Document) RETURN app.readPassedSecret(n) AS secret`, nil)
		if err != nil {
			t.Fatalf("run contextual UDF: %v", err)
		}
		record, err := result.Single()
		if err != nil || !reflect.DeepEqual(record.Values, []any{want}) {
			t.Fatalf("contextual UDF record = %#v err=%v; want secret %#v", record, err, want)
		}
	}
	read(nil)
	readLegacy := func(want any) {
		t.Helper()
		result, err := session.Run(`MATCH (n:Document) RETURN app.legacyReadPassedSecret(n) AS secret`, nil)
		if err != nil {
			t.Fatalf("run legacy UDF: %v", err)
		}
		record, err := result.Single()
		if err != nil || !reflect.DeepEqual(record.Values, []any{want}) {
			t.Fatalf("legacy UDF record=%#v err=%v; want secret %#v", record, err, want)
		}
	}
	readLegacy(nil)
	callContextualProcedure := func(wantValue any, wantBoost bool) {
		t.Helper()
		result, runErr := session.Run(`MATCH (n:Document) CALL app.contextualRoleProcedure(n) YIELD value, boosted RETURN value, boosted`, nil)
		if runErr != nil {
			t.Fatalf("run contextual non-admin procedure: %v", runErr)
		}
		record, runErr := result.Single()
		if runErr != nil || !reflect.DeepEqual(record.Values, []any{wantValue, wantBoost}) {
			t.Fatalf("contextual procedure = %#v err=%v; want (%#v, %t)", record, runErr, wantValue, wantBoost)
		}
	}
	callContextualProcedure(nil, false)
	callProcedure := func(wantSuccess bool) {
		t.Helper()
		result, runErr := session.Run(`MATCH (n:Document) CALL app.boostedRoleProcedure(n) YIELD value RETURN value`, nil)
		if runErr == nil {
			var record *neo4j.Record
			record, runErr = result.Single()
			if wantSuccess && runErr == nil && !reflect.DeepEqual(record.Values, []any{"classified"}) {
				t.Fatalf("boosted procedure property result = %#v; want classified", record.Values)
			}
		}
		if wantSuccess && runErr != nil {
			t.Fatalf("call admin procedure with allowed boosted role: %v", runErr)
		}
		if !wantSuccess && runErr == nil {
			t.Fatal("admin procedure was callable without a declared boosted role")
		}
	}
	callProcedure(false)
	if calls := procedureCalls.Load(); calls != 0 {
		t.Fatalf("procedure callback ran %d times before boosted-role authorization", calls)
	}
	adminSession = admin.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	grant, err := adminSession.Run(`GRANT EXECUTE BOOSTED USER DEFINED FUNCTION app.*PassedSecret ON DBMS TO limited_reader`, nil)
	if err != nil {
		t.Fatalf("grant boosted UDF execution: %v", err)
	}
	if _, err := grant.Consume(); err != nil {
		t.Fatalf("consume boosted UDF grant: %v", err)
	}
	adminSession.Close()
	read(nil)
	adminSession = admin.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	assignBoostedRole, err := adminSession.Run(`GRANT ROLE boosted_reader TO limited`, nil)
	if err != nil {
		t.Fatalf("grant boosted execution role: %v", err)
	}
	if _, err := assignBoostedRole.Consume(); err != nil {
		t.Fatalf("consume boosted execution role grant: %v", err)
	}
	adminSession.Close()
	read("classified")
	readLegacy("classified")
	database, err := manager.Get("gql")
	if err != nil {
		t.Fatal(err)
	}
	entityCheck, err := database.Query(`MATCH (n:Document) RETURN n.localMutation AS mutation`)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(entityCheck.Rows, [][]any{{nil}}) {
		t.Fatalf("legacy UDF entity mutation escaped its snapshot: %#v", entityCheck.Rows)
	}
	callContextualProcedure("classified", true)
	callProcedure(true)
	if calls := procedureCalls.Load(); calls != 1 {
		t.Fatalf("procedure callback ran %d times after authorization, want 1", calls)
	}
	adminSession = admin.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	deny, err := adminSession.Run(`DENY EXECUTE BOOSTED USER DEFINED FUNCTION app.readPassedSecret ON DBMS TO limited_reader`, nil)
	if err != nil {
		t.Fatalf("deny boosted UDF execution: %v", err)
	}
	if _, err := deny.Consume(); err != nil {
		t.Fatalf("consume boosted UDF deny: %v", err)
	}
	legacyDeny, err := adminSession.Run(`DENY EXECUTE BOOSTED USER DEFINED FUNCTION app.legacyReadPassedSecret ON DBMS TO limited_reader`, nil)
	if err != nil {
		t.Fatalf("deny boosted legacy UDF execution: %v", err)
	}
	if _, err := legacyDeny.Consume(); err != nil {
		t.Fatalf("consume boosted legacy UDF deny: %v", err)
	}
	adminSession.Close()
	read(nil)
	readLegacy(nil)
	adminSession = admin.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	denyProcedureBoost, err := adminSession.Run(`DENY EXECUTE BOOSTED PROCEDURE app.contextualRoleProcedure ON DBMS TO limited_reader`, nil)
	if err != nil {
		t.Fatalf("deny contextual procedure boost: %v", err)
	}
	if _, err := denyProcedureBoost.Consume(); err != nil {
		t.Fatalf("consume contextual procedure boost deny: %v", err)
	}
	adminSession.Close()
	callContextualProcedure(nil, false)
}

func TestBoltRoutingTableProcedureUsesManagedTopology(t *testing.T) {
	manager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	server := NewServerWithManager(manager, "graphdb 1.0")
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		manager.Close()
		t.Fatal(err)
	}
	go server.Serve(listener)
	defer func() { _ = listener.Close(); _ = manager.Close() }()
	address := fmt.Sprintf("127.0.0.1:%d", listener.Addr().(*net.TCPAddr).Port)
	uri := "bolt://" + address
	driver, err := neo4j.NewDriver(uri, neo4j.NoAuth())
	if err != nil {
		t.Fatal(err)
	}
	defer driver.Close()
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer session.Close()
	result, err := session.Run(`CALL dbms.routing.getRoutingTable({address: $address}, $database) YIELD ttl, servers RETURN ttl, servers`, map[string]any{"address": address, "database": "gql"})
	if err != nil {
		t.Fatal(err)
	}
	records, err := result.Collect()
	if err != nil || len(records) != 1 || records[0].Values[0] != int64(300) {
		t.Fatalf("routing table result = %#v err=%v", records, err)
	}
	groups, ok := records[0].Values[1].([]any)
	if !ok || len(groups) != 3 {
		t.Fatalf("routing groups = %#v", records[0].Values[1])
	}
	wantRoles := []string{"ROUTE", "READ", "WRITE"}
	for index, role := range wantRoles {
		group, ok := groups[index].(map[string]any)
		if !ok || group["role"] != role {
			t.Fatalf("routing group %d = %#v, want role %s", index, groups[index], role)
		}
		addresses, ok := group["addresses"].([]any)
		if !ok || len(addresses) != 1 || addresses[0] != address {
			t.Fatalf("routing group %s addresses = %#v", role, group["addresses"])
		}
	}
	result, err = session.Run(`CALL dbms.cluster.routing.getRoutingTable({address: $address}) YIELD ttl RETURN ttl`, map[string]any{"address": address})
	if err != nil {
		t.Fatalf("deprecated Cypher 5 routing procedure: %v", err)
	}
	records, err = result.Collect()
	if err != nil || len(records) != 1 || records[0].Values[0] != int64(300) {
		t.Fatalf("deprecated routing result = %#v err=%v", records, err)
	}
	result, err = session.Run(`CYPHER 25 CALL dbms.cluster.routing.getRoutingTable({address: $address})`, map[string]any{"address": address})
	if err == nil {
		_, err = result.Consume()
	}
	if err == nil {
		t.Fatal("deprecated cluster routing procedure was accepted by Cypher 25")
	}
}

func TestNeo4jSchemeUsesNativeBoltRouteMessage(t *testing.T) {
	manager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.Create("analytics"); err != nil {
		manager.Close()
		t.Fatal(err)
	}
	server := NewServerWithManager(manager, "graphdb 1.0")
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		manager.Close()
		t.Fatal(err)
	}
	go server.Serve(listener)
	defer func() { _ = listener.Close(); _ = manager.Close() }()
	address := fmt.Sprintf("127.0.0.1:%d", listener.Addr().(*net.TCPAddr).Port)
	driver, err := neo4j.NewDriver("neo4j://"+address, neo4j.NoAuth())
	if err != nil {
		t.Fatal(err)
	}
	defer driver.Close()
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "analytics"})
	defer session.Close()
	result, err := session.Run(`RETURN 'native-route' AS value`, nil)
	if err != nil {
		t.Fatalf("query through neo4j:// routing discovery: %v", err)
	}
	record, err := result.Single()
	if err != nil || record.Values[0] != "native-route" {
		t.Fatalf("query through native Bolt ROUTE returned %#v, err=%v", record, err)
	}
}

func TestNeo4jSchemeRoutesThroughManagedRemotePrimaryAndReplica(t *testing.T) {
	manager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	if err := manager.Create("analytics"); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.QueryParams("analytics", `CREATE (:ManagedRoutingProbe {value: 42})`, nil); err != nil {
		t.Fatalf("seed managed routing database: %v", err)
	}

	primaryManager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer primaryManager.Close()
	primaryListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	primaryServer := NewServerWithManagerAndAuth(primaryManager, "managed-primary", "replicator", "cluster-secret")
	go primaryServer.Serve(primaryListener)
	defer primaryListener.Close()
	primaryAddress := fmt.Sprintf("bolt://127.0.0.1:%d", primaryListener.Addr().(*net.TCPAddr).Port)
	primaryID, err := manager.CreateServer("managed-primary", primaryAddress)
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.EnableServer(primaryID, map[string]any{
		"modeConstraint":   "PRIMARY",
		"allowedDatabases": []any{"analytics"},
		"username":         "replicator",
		"password":         "cluster-secret",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.DeallocateDatabaseFromServer("local", "analytics", false); err != nil {
		t.Fatalf("move database to managed primary: %v", err)
	}

	replicaManager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer replicaManager.Close()
	replicaListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	replicaServer := NewServerWithManagerAndAuth(replicaManager, "managed-replica", "replicator", "cluster-secret")
	go replicaServer.Serve(replicaListener)
	defer replicaListener.Close()
	replicaListenAddress := replicaListener.Addr().String()
	replicaAddress := "bolt://" + replicaListenAddress
	replicaID, err := primaryManager.CreateServer("managed-replica", replicaAddress)
	if err != nil {
		t.Fatal(err)
	}
	if err := primaryManager.EnableServer(replicaID, map[string]any{
		"modeConstraint":   "SECONDARY",
		"allowedDatabases": []any{"analytics"},
		"username":         "replicator",
		"password":         "cluster-secret",
	}); err != nil {
		t.Fatal(err)
	}
	if err := primaryManager.AddSecondaryReplica("analytics", replicaID); err != nil {
		t.Fatalf("add managed secondary replica: %v", err)
	}

	router := NewServerWithManager(manager, "router")
	routerListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go router.Serve(routerListener)
	defer routerListener.Close()
	routerAddress := fmt.Sprintf("127.0.0.1:%d", routerListener.Addr().(*net.TCPAddr).Port)
	driver, err := neo4j.NewDriver("neo4j://"+routerAddress, neo4j.BasicAuth("replicator", "cluster-secret", ""))
	if err != nil {
		t.Fatal(err)
	}
	defer driver.Close()
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "analytics"})
	defer session.Close()
	result, err := session.Run(`MATCH (n:ManagedRoutingProbe) RETURN n.value AS value`, nil)
	if err != nil {
		t.Fatalf("query through managed multi-server Bolt routing: %v", err)
	}
	record, err := result.Single()
	if err != nil || !reflect.DeepEqual(record.Values, []any{int64(42)}) {
		t.Fatalf("query through managed multi-server routing = %#v, err=%v", record, err)
	}
	write, err := session.Run(`CREATE (:ManagedRoutingProbe {value: 84})`, nil)
	if err != nil {
		t.Fatalf("write through managed multi-server routing: %v", err)
	}
	if _, err := write.Consume(); err != nil {
		t.Fatalf("consume routed write: %v", err)
	}
	replicaResult, err := replicaManager.QueryParams("analytics", `MATCH (n:ManagedRoutingProbe) RETURN count(n)`, nil)
	if err != nil || !reflect.DeepEqual(replicaResult.Rows, [][]any{{int64(2)}}) {
		t.Fatalf("routed Bolt write was not replicated to the advertised secondary: %#v, err=%v", replicaResult, err)
	}
	routedRead, err := session.Run(`MATCH (n:ManagedRoutingProbe) RETURN count(n) AS count`, nil)
	if err != nil {
		t.Fatalf("read after routed replicated write: %v", err)
	}
	routedRecord, err := routedRead.Single()
	if err != nil || !reflect.DeepEqual(routedRecord.Values, []any{int64(2)}) {
		t.Fatalf("read after routed replicated write = %#v, err=%v", routedRecord, err)
	}
	if err := replicaListener.Close(); err != nil {
		t.Fatal(err)
	}
	failedWrite, writeErr := session.Run(`CREATE (:ManagedRoutingProbe {value: 126})`, nil)
	if writeErr == nil {
		_, writeErr = failedWrite.Consume()
	}
	if writeErr == nil {
		t.Fatal("write reported success while its configured replica was unavailable")
	}
	primaryRows, err := primaryManager.QueryParams("analytics", `MATCH (n:ManagedRoutingProbe) RETURN count(n)`, nil)
	if err != nil || !reflect.DeepEqual(primaryRows.Rows, [][]any{{int64(3)}}) {
		t.Fatalf("failed replication did not expose the already-committed primary write: %#v, err=%v", primaryRows, err)
	}
	for _, row := range primaryManager.ShowServers().Rows {
		if row[0] == replicaID && row[4] != "Unavailable" {
			t.Fatalf("stale replica health = %#v, want Unavailable", row[4])
		}
	}
	if _, routes, err := primaryManager.RoutingTable("analytics", "127.0.0.1:7687"); err != nil {
		t.Fatalf("route table with stale replica: %v", err)
	} else if !reflect.DeepEqual(routes[1]["addresses"], []any{"127.0.0.1:7687"}) {
		t.Fatalf("stale replica remains in READ routing: %#v", routes[1]["addresses"])
	}
	restartedListener, err := net.Listen("tcp", replicaListenAddress)
	if err != nil {
		t.Fatalf("restart replica listener: %v", err)
	}
	defer restartedListener.Close()
	go replicaServer.Serve(restartedListener)
	if err := primaryManager.SyncSecondaryReplicas("analytics"); err != nil {
		t.Fatalf("repair replica after reconnect: %v", err)
	}
	replicaRows, err := replicaManager.QueryParams("analytics", `MATCH (n:ManagedRoutingProbe) RETURN count(n)`, nil)
	if err != nil || !reflect.DeepEqual(replicaRows.Rows, [][]any{{int64(3)}}) {
		t.Fatalf("reconnected replica did not catch up: %#v, err=%v", replicaRows, err)
	}
	for _, row := range primaryManager.ShowServers().Rows {
		if row[0] == replicaID && row[4] != "Available" {
			t.Fatalf("repaired replica health = %#v, want Available", row[4])
		}
	}
}

func TestNativeBoltRouteHonorsDatabaseAccessVisibility(t *testing.T) {
	manager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"analytics", "secret"} {
		if err := manager.Create(name); err != nil {
			manager.Close()
			t.Fatal(err)
		}
	}
	server := NewServerWithManagerUsers(manager, "graphdb 1.0", map[string]User{
		"alice":   {Password: "pw", HomeDatabase: "analytics"},
		"blocked": {Password: "pw", HomeDatabase: "analytics", Roles: []string{"no_access"}},
	})
	server.rolePrivileges["no_access"] = []Privilege{{
		Effect: "DENY", Scope: "DATABASE", Action: "ACCESS", Graph: "HOME",
	}}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		manager.Close()
		t.Fatal(err)
	}
	go server.Serve(listener)
	defer func() { _ = listener.Close(); _ = manager.Close() }()
	address := fmt.Sprintf("127.0.0.1:%d", listener.Addr().(*net.TCPAddr).Port)
	driver, err := neo4j.NewDriver("neo4j://"+address, neo4j.BasicAuth("alice", "pw", ""))
	if err != nil {
		t.Fatal(err)
	}
	defer driver.Close()
	allowed := driver.NewSession(neo4j.SessionConfig{DatabaseName: "analytics"})
	result, err := allowed.Run(`RETURN 1 AS value`, nil)
	if err != nil {
		allowed.Close()
		t.Fatalf("home database ROUTE was rejected: %v", err)
	}
	if record, err := result.Single(); err != nil || record.Values[0] != int64(1) {
		allowed.Close()
		t.Fatalf("home database route query = %#v, err=%v", record, err)
	}
	if err := allowed.Close(); err != nil {
		t.Fatal(err)
	}
	blockedDriver, err := neo4j.NewDriver("neo4j://"+address, neo4j.BasicAuth("blocked", "pw", ""))
	if err != nil {
		t.Fatal(err)
	}
	defer blockedDriver.Close()
	blockedSession := blockedDriver.NewSession(neo4j.SessionConfig{DatabaseName: "analytics"})
	result, err = blockedSession.Run(`RETURN 1 AS value`, nil)
	if err == nil {
		_, err = result.Consume()
	}
	_ = blockedSession.Close()
	if err == nil {
		t.Fatal("native Bolt ROUTE exposed the home-database endpoint despite DENY ACCESS")
	}
	denied := driver.NewSession(neo4j.SessionConfig{DatabaseName: "secret"})
	result, err = denied.Run(`RETURN 1 AS value`, nil)
	if err == nil {
		_, err = result.Consume()
	}
	_ = denied.Close()
	if err == nil {
		t.Fatal("ROUTE leaked a database address without ACCESS or management privileges")
	}
}

func TestShowPointIndexPrivilegeOverBolt(t *testing.T) {
	d, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE POINT INDEX place_location FOR (n:Place) ON (n.location)`); err != nil {
		_ = d.Close()
		t.Fatal(err)
	}
	srv := NewServerWithUsers(d, "gql", map[string]User{
		"admin":   {Password: "admin-pass", Roles: []string{"admin"}},
		"auditor": {Password: "auditor-pass", Roles: []string{"index_auditor"}},
	})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		_ = d.Close()
		t.Fatal(err)
	}
	go srv.Serve(ln)
	defer func() { _ = ln.Close(); _ = d.Close() }()
	uri := fmt.Sprintf("bolt://127.0.0.1:%d", ln.Addr().(*net.TCPAddr).Port)
	open := func(username, password string) neo4j.Driver {
		driver, err := neo4j.NewDriver(uri, neo4j.BasicAuth(username, password, ""))
		if err != nil {
			t.Fatalf("new %s driver: %v", username, err)
		}
		if err := driver.VerifyConnectivity(); err != nil {
			_ = driver.Close()
			t.Fatalf("connect %s: %v", username, err)
		}
		return driver
	}
	adminDriver := open("admin", "admin-pass")
	defer adminDriver.Close()
	adminSession := adminDriver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer adminSession.Close()
	for _, query := range []string{
		"CREATE ROLE index_auditor",
		"GRANT SHOW INDEX ON DATABASE gql TO index_auditor",
		"GRANT SHOW DATABASE ON DBMS TO index_auditor",
		"GRANT SHOW ROLE ON DBMS TO index_auditor",
		"GRANT SHOW PRIVILEGE ON DBMS TO index_auditor",
	} {
		result, err := adminSession.Run(query, nil)
		if err != nil {
			t.Fatalf("admin %q: %v", query, err)
		}
		if _, err := result.Consume(); err != nil {
			t.Fatalf("consume admin %q: %v", query, err)
		}
	}
	auditorDriver := open("auditor", "auditor-pass")
	defer auditorDriver.Close()
	session := auditorDriver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer session.Close()
	result, err := session.Run("SHOW POINT INDEXES YIELD name RETURN name", nil)
	if err != nil {
		t.Fatalf("SHOW POINT INDEXES over Bolt: %v", err)
	}
	records, err := result.Collect()
	if err != nil || len(records) != 1 || records[0].Values[0] != "place_location" {
		t.Fatalf("SHOW POINT INDEXES Bolt rows=%#v err=%v", records, err)
	}
	write, err := session.Run("SHOW INDEXES YIELD name CREATE (:Injected {indexName: name})", nil)
	if err == nil {
		_, err = write.Consume()
	}
	if err == nil {
		t.Fatal("SHOW INDEXES continuation wrote without graph CREATE privilege")
	}
	adminViewWrite, err := session.Run("SHOW ROLE index_auditor PRIVILEGES YIELD action CREATE (:InjectedFromAdminShow {action: action})", nil)
	if err == nil {
		_, err = adminViewWrite.Consume()
	}
	if err == nil {
		t.Fatal("administrative SHOW continuation wrote without graph CREATE privilege")
	}
	if result, err := adminSession.Run("GRANT CREATE ON GRAPH gql NODES * TO index_auditor", nil); err != nil {
		t.Fatalf("grant graph CREATE: %v", err)
	} else if _, err := result.Consume(); err != nil {
		t.Fatalf("consume graph CREATE grant: %v", err)
	}
	for _, grant := range []string{
		"GRANT CREATE NEW NODE LABEL ON DATABASE gql TO index_auditor",
		"GRANT CREATE NEW PROPERTY NAME ON DATABASE gql TO index_auditor",
		"GRANT SET PROPERTY {*} ON GRAPH gql TO index_auditor",
	} {
		if result, err := adminSession.Run(grant, nil); err != nil {
			t.Fatalf("grant schema token privilege %q: %v", grant, err)
		} else if _, err := result.Consume(); err != nil {
			t.Fatalf("consume schema token privilege %q: %v", grant, err)
		}
	}
	write, err = session.Run("SHOW INDEXES YIELD name CREATE (:Injected {indexName: name})", nil)
	if err != nil {
		t.Fatalf("SHOW INDEXES continuation after graph CREATE grant: %v", err)
	}
	if _, err := write.Consume(); err != nil {
		t.Fatalf("consume authorized SHOW INDEXES continuation: %v", err)
	}
	databaseWrite, err := session.Run("SHOW DATABASES YIELD name CREATE (:InjectedFromShowDb {database: name})", nil)
	if err == nil {
		_, err = databaseWrite.Consume()
	}
	if err != nil {
		t.Fatalf("SHOW DATABASES continuation with graph CREATE grant: %v", err)
	}
	adminViewWrite, err = session.Run("SHOW ROLE index_auditor PRIVILEGES YIELD action CREATE (:InjectedFromAdminShow {action: action})", nil)
	if err != nil {
		t.Fatalf("administrative SHOW continuation after graph CREATE grant: %v", err)
	}
	if _, err := adminViewWrite.Consume(); err != nil {
		t.Fatalf("consume authorized administrative SHOW continuation: %v", err)
	}
}

func TestBoltTypedIndexDDLRequiresIndexPrivileges(t *testing.T) {
	d, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	srv := NewServerWithUsers(d, "gql", map[string]User{
		"admin":    {Password: "admin-pass", Roles: []string{"admin"}},
		"operator": {Password: "operator-pass", Roles: []string{"index_operator"}},
	})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		_ = d.Close()
		t.Fatal(err)
	}
	go srv.Serve(ln)
	defer func() { _ = ln.Close(); _ = d.Close() }()
	uri := fmt.Sprintf("bolt://127.0.0.1:%d", ln.Addr().(*net.TCPAddr).Port)
	open := func(username, password string) neo4j.Driver {
		driver, err := neo4j.NewDriver(uri, neo4j.BasicAuth(username, password, ""))
		if err != nil {
			t.Fatalf("new %s driver: %v", username, err)
		}
		if err := driver.VerifyConnectivity(); err != nil {
			_ = driver.Close()
			t.Fatalf("connect %s: %v", username, err)
		}
		return driver
	}
	adminDriver := open("admin", "admin-pass")
	defer adminDriver.Close()
	admin := adminDriver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer admin.Close()
	for _, query := range []string{
		"CREATE ROLE index_operator",
		"GRANT ACCESS ON DATABASE gql TO index_operator",
	} {
		if result, err := admin.Run(query, nil); err != nil {
			t.Fatalf("admin %q: %v", query, err)
		} else if _, err := result.Consume(); err != nil {
			t.Fatalf("consume admin %q: %v", query, err)
		}
	}
	operatorDriver := open("operator", "operator-pass")
	defer operatorDriver.Close()
	operator := operatorDriver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer operator.Close()
	run := func(session neo4j.Session, query string) error {
		result, err := session.Run(query, nil)
		if err == nil {
			_, err = result.Consume()
		}
		return err
	}
	createPoint := "CREATE POINT INDEX operator_point FOR (n:Place) ON (n.location)"
	if err := run(operator, createPoint); err == nil {
		t.Fatal("CREATE POINT INDEX succeeded with ACCESS but without CREATE INDEX")
	}
	createUnnamedPoint := "CREATE POINT INDEX FOR (n:UnnamedPlace) ON (n.location)"
	if err := run(operator, createUnnamedPoint); err == nil {
		t.Fatal("unnamed CREATE POINT INDEX succeeded with ACCESS but without CREATE INDEX")
	}
	if err := run(admin, "GRANT CREATE INDEX ON DATABASE another_database TO index_operator"); err != nil {
		t.Fatalf("grant CREATE INDEX on unrelated database: %v", err)
	}
	if err := run(operator, createUnnamedPoint); err == nil {
		t.Fatal("CREATE POINT INDEX succeeded with CREATE INDEX scoped to another database")
	}
	if err := run(admin, "GRANT CREATE INDEX ON DATABASE gql TO index_operator"); err != nil {
		t.Fatalf("grant CREATE INDEX: %v", err)
	}
	if err := run(operator, createPoint); err != nil {
		t.Fatalf("CREATE POINT INDEX rejected with CREATE INDEX grant: %v", err)
	}
	if err := run(operator, createUnnamedPoint); err != nil {
		t.Fatalf("unnamed CREATE POINT INDEX rejected with CREATE INDEX grant: %v", err)
	}
	if err := run(admin, "REVOKE GRANT CREATE INDEX ON DATABASE gql FROM index_operator"); err != nil {
		t.Fatalf("revoke CREATE INDEX: %v", err)
	}
	if err := run(operator, "CREATE RANGE INDEX FOR (n:RevokedIndex) ON (n.value)"); err == nil {
		t.Fatal("CREATE RANGE INDEX succeeded after CREATE INDEX was revoked")
	}
	if err := run(admin, "GRANT CREATE INDEX ON DATABASE gql TO index_operator"); err != nil {
		t.Fatalf("re-grant CREATE INDEX: %v", err)
	}
	pointOptions := map[string]any{
		"indexProvider": "point-1.0",
		"indexConfig": map[string]any{
			"spatial.cartesian.min": []any{-50, -25},
			"spatial.cartesian.max": []any{50.0, 25.0},
		},
	}
	parameterizedPoint, err := operator.Run(
		"CREATE POINT INDEX operator_parameterized_point FOR (n:ParameterizedPlace) ON (n.location) OPTIONS $opts",
		map[string]any{"opts": pointOptions},
	)
	if err != nil {
		t.Fatalf("parameterized CREATE POINT INDEX over Bolt: %v", err)
	}
	if _, err := parameterizedPoint.Consume(); err != nil {
		t.Fatalf("consume parameterized CREATE POINT INDEX over Bolt: %v", err)
	}
	if err := run(admin, "GRANT SHOW INDEXES ON DATABASE gql TO index_operator"); err != nil {
		t.Fatalf("grant SHOW INDEXES: %v", err)
	}
	shownPoint, err := operator.Run(
		"SHOW POINT INDEXES YIELD name, options WHERE name = 'operator_parameterized_point' RETURN options",
		nil,
	)
	if err != nil {
		t.Fatalf("SHOW parameterized point-index configuration over Bolt: %v", err)
	}
	pointRecords, err := shownPoint.Collect()
	if err != nil || len(pointRecords) != 1 {
		t.Fatalf("parameterized point-index configuration records=%#v err=%v", pointRecords, err)
	}
	shownOptions, ok := pointRecords[0].Values[0].(map[string]any)
	shownConfig, configOK := shownOptions["indexConfig"].(map[string]any)
	if !ok || !configOK || !reflect.DeepEqual(shownConfig["spatial.cartesian.min"], []any{float64(-50), float64(-25)}) ||
		!reflect.DeepEqual(shownConfig["spatial.cartesian.max"], []any{float64(50), float64(25)}) {
		t.Fatalf("Bolt point-index options = %#v", pointRecords[0].Values[0])
	}
	dropPoint := "DROP INDEX operator_point"
	if err := run(operator, dropPoint); err == nil {
		t.Fatal("DROP POINT INDEX succeeded without DROP INDEX")
	}
	if err := run(admin, "GRANT DROP INDEX ON DATABASE gql TO index_operator"); err != nil {
		t.Fatalf("grant DROP INDEX: %v", err)
	}
	if err := run(operator, "CYPHER 25 "+dropPoint); err != nil {
		t.Fatalf("DROP POINT INDEX rejected with DROP INDEX grant: %v", err)
	}
	if err := run(operator, "DROP INDEX operator_parameterized_point"); err != nil {
		t.Fatalf("DROP parameterized point index: %v", err)
	}
	if err := run(operator, "DROP LOOKUP INDEX gql_lookup_node"); err != nil {
		t.Fatalf("DROP default node lookup index: %v", err)
	}
	if err := run(operator, "CREATE LOOKUP INDEX operator_lookup FOR (n) ON EACH labels(n)"); err != nil {
		t.Fatalf("CREATE LOOKUP INDEX rejected with CREATE INDEX grant: %v", err)
	}
	if err := run(operator, "DROP LOOKUP INDEX operator_lookup"); err != nil {
		t.Fatalf("DROP LOOKUP INDEX rejected with DROP INDEX grant: %v", err)
	}
}

func TestBoltNodeAndRelationshipIndexFamiliesEnforceCreateDropPrivileges(t *testing.T) {
	database, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	server := NewServerWithUsers(database, "gql", map[string]User{
		"admin":    {Password: "admin-pass", Roles: []string{"admin"}},
		"operator": {Password: "operator-pass", Roles: []string{"schema_operator"}},
	})
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		_ = database.Close()
		t.Fatal(err)
	}
	go server.Serve(listener)
	defer func() { _ = listener.Close(); _ = database.Close() }()
	uri := fmt.Sprintf("bolt://127.0.0.1:%d", listener.Addr().(*net.TCPAddr).Port)
	open := func(username, password string) neo4j.Driver {
		driver, err := neo4j.NewDriver(uri, neo4j.BasicAuth(username, password, ""))
		if err != nil {
			t.Fatalf("new %s driver: %v", username, err)
		}
		if err := driver.VerifyConnectivity(); err != nil {
			_ = driver.Close()
			t.Fatalf("connect %s: %v", username, err)
		}
		return driver
	}
	adminDriver := open("admin", "admin-pass")
	defer adminDriver.Close()
	admin := adminDriver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer admin.Close()
	for _, statement := range []string{
		"CREATE ROLE schema_operator",
		"GRANT ACCESS ON DATABASE gql TO schema_operator",
	} {
		result, err := admin.Run(statement, nil)
		if err != nil {
			t.Fatalf("admin %q: %v", statement, err)
		}
		if _, err := result.Consume(); err != nil {
			t.Fatalf("consume admin %q: %v", statement, err)
		}
	}
	operatorDriver := open("operator", "operator-pass")
	defer operatorDriver.Close()
	operator := operatorDriver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer operator.Close()
	run := func(session neo4j.Session, statement string) error {
		t.Helper()
		result, err := session.Run(statement, nil)
		if err == nil {
			_, err = result.Consume()
		}
		return err
	}
	if err := run(admin, "DROP LOOKUP INDEX gql_lookup_node"); err != nil {
		t.Fatalf("remove built-in node lookup index for isolated privilege test: %v", err)
	}
	if err := run(admin, "DROP LOOKUP INDEX gql_lookup_relationship"); err != nil {
		t.Fatalf("remove built-in relationship lookup index for isolated privilege test: %v", err)
	}
	createStatements := []string{
		"CREATE RANGE INDEX privilege_node_range FOR (n:PrivilegeNodeRange) ON (n.value)",
		"CREATE TEXT INDEX privilege_node_text FOR (n:PrivilegeNodeText) ON (n.value)",
		"CREATE POINT INDEX privilege_node_point FOR (n:PrivilegeNodePoint) ON (n.location)",
		"CREATE FULLTEXT INDEX privilege_node_fulltext FOR (n:PrivilegeNodeFulltext) ON EACH [n.value]",
		"CREATE VECTOR INDEX privilege_node_vector FOR (n:PrivilegeNodeVector) ON (n.embedding) OPTIONS {indexConfig: {`vector.dimensions`: 2}}",
		"CREATE RANGE INDEX privilege_rel_range FOR ()-[r:PRIVILEGE_RANGE]-() ON (r.value)",
		"CREATE TEXT INDEX privilege_rel_text FOR ()-[r:PRIVILEGE_TEXT]-() ON (r.value)",
		"CREATE POINT INDEX privilege_rel_point FOR ()-[r:PRIVILEGE_POINT]-() ON (r.location)",
		"CREATE FULLTEXT INDEX privilege_rel_fulltext FOR ()-[r:PRIVILEGE_FULLTEXT]-() ON EACH [r.value]",
		"CREATE VECTOR INDEX privilege_rel_vector FOR ()-[r:PRIVILEGE_VECTOR]-() ON (r.embedding) OPTIONS {indexConfig: {`vector.dimensions`: 2}}",
		"CREATE LOOKUP INDEX privilege_node_lookup FOR (n) ON EACH labels(n)",
		"CREATE LOOKUP INDEX privilege_rel_lookup FOR ()-[r]-() ON EACH type(r)",
	}
	for _, statement := range createStatements {
		if err := run(operator, statement); !hasNeo4jCode(err, "Neo.ClientError.Security.Forbidden") {
			t.Fatalf("%s without CREATE INDEX returned %v", statement, err)
		}
	}
	grantCreate, err := admin.Run("GRANT CREATE INDEX ON DATABASE gql TO schema_operator", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := grantCreate.Consume(); err != nil {
		t.Fatal(err)
	}
	for _, statement := range createStatements {
		if err := run(operator, statement); err != nil {
			t.Fatalf("%s with CREATE INDEX: %v", statement, err)
		}
	}
	for _, statement := range []string{
		"DENY CREATE INDEX ON DATABASE gql TO schema_operator",
	} {
		result, err := admin.Run(statement, nil)
		if err != nil {
			t.Fatalf("admin %q: %v", statement, err)
		}
		if _, err := result.Consume(); err != nil {
			t.Fatalf("consume admin %q: %v", statement, err)
		}
	}
	if err := run(operator, "CREATE RANGE INDEX privilege_denied_create FOR (n:PrivilegeDeniedCreate) ON (n.value)"); !hasNeo4jCode(err, "Neo.ClientError.Security.Forbidden") {
		t.Fatalf("CREATE INDEX ignored DENY: %v", err)
	}
	for _, statement := range []string{
		"REVOKE DENY CREATE INDEX ON DATABASE gql FROM schema_operator",
		"REVOKE GRANT CREATE INDEX ON DATABASE gql FROM schema_operator",
	} {
		result, err := admin.Run(statement, nil)
		if err != nil {
			t.Fatalf("admin %q: %v", statement, err)
		}
		if _, err := result.Consume(); err != nil {
			t.Fatalf("consume admin %q: %v", statement, err)
		}
	}
	dropStatements := make([]string, len(createStatements))
	for index, create := range createStatements {
		fields := strings.Fields(create)
		kind := fields[1]
		nameIndex := 2
		if kind != "INDEX" {
			nameIndex = 3
		}
		switch kind {
		case "RANGE", "POINT", "TEXT":
			dropStatements[index] = "DROP INDEX " + fields[nameIndex] // these have no form with a type
		default:
			dropStatements[index] = "DROP " + kind + " INDEX " + fields[nameIndex]
		}
	}
	for _, statement := range dropStatements {
		if err := run(operator, statement); !hasNeo4jCode(err, "Neo.ClientError.Security.Forbidden") {
			t.Fatalf("%s without DROP INDEX returned %v", statement, err)
		}
	}
	grantDrop, err := admin.Run("GRANT DROP INDEX ON DATABASE gql TO schema_operator", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := grantDrop.Consume(); err != nil {
		t.Fatal(err)
	}
	denyDrop, err := admin.Run("DENY DROP INDEX ON DATABASE gql TO schema_operator", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := denyDrop.Consume(); err != nil {
		t.Fatal(err)
	}
	if err := run(operator, dropStatements[0]); !hasNeo4jCode(err, "Neo.ClientError.Security.Forbidden") {
		t.Fatalf("%s ignored DENY DROP INDEX: %v", dropStatements[0], err)
	}
	revokeDenyDrop, err := admin.Run("REVOKE DENY DROP INDEX ON DATABASE gql FROM schema_operator", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := revokeDenyDrop.Consume(); err != nil {
		t.Fatal(err)
	}
	for _, statement := range dropStatements {
		if err := run(operator, statement); err != nil {
			t.Fatalf("%s with DROP INDEX: %v", statement, err)
		}
	}
}

func TestShowUserPrivilegesOverBolt(t *testing.T) {
	m, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	srv := NewServerWithManagerUsers(m, "graphdb 1.0", map[string]User{
		"admin": {Password: "admin-pass", Roles: []string{"admin"}},
		"alice": {Password: "alice-pass", Roles: []string{"reader"}},
		"bob":   {Password: "bob-pass", Roles: []string{"reader"}},
		"carol": {Password: "carol-pass"},
	})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		m.Close()
		t.Fatal(err)
	}
	go srv.Serve(ln)
	defer func() { _ = ln.Close(); _ = m.Close() }()
	uri := fmt.Sprintf("bolt://127.0.0.1:%d", ln.Addr().(*net.TCPAddr).Port)
	open := func(username, password string) neo4j.Driver {
		driver, err := neo4j.NewDriver(uri, neo4j.BasicAuth(username, password, ""))
		if err != nil {
			t.Fatalf("new %s driver: %v", username, err)
		}
		if err := driver.VerifyConnectivity(); err != nil {
			driver.Close()
			t.Fatalf("connect %s: %v", username, err)
		}
		return driver
	}
	admin := open("admin", "admin-pass")
	defer admin.Close()
	adminSession := admin.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	allPrivileges, err := adminSession.Run("SHOW ALL PRIVILEGES YIELD role, action RETURN role, action", nil)
	if err != nil {
		t.Fatalf("SHOW ALL PRIVILEGES over Bolt: %v", err)
	}
	allPrivilegeRecords, err := allPrivileges.Collect()
	if err != nil || len(allPrivilegeRecords) == 0 {
		t.Fatalf("SHOW ALL PRIVILEGES over Bolt records=%#v err=%v", allPrivilegeRecords, err)
	}
	standardPrivileges, err := adminSession.Run("SHOW PRIVILEGES", nil)
	if err != nil {
		t.Fatalf("SHOW PRIVILEGES standard view over Bolt: %v", err)
	}
	standardPrivilegeRecords, err := standardPrivileges.Collect()
	wantPrivilegeKeys := []string{"access", "action", "resource", "graph", "segment", "role", "immutable"}
	if err != nil || len(standardPrivilegeRecords) == 0 || !reflect.DeepEqual(standardPrivilegeRecords[0].Keys, wantPrivilegeKeys) {
		t.Fatalf("SHOW PRIVILEGES Bolt keys=%v records=%#v err=%v; want %v", func() []string {
			if len(standardPrivilegeRecords) == 0 {
				return nil
			}
			return standardPrivilegeRecords[0].Keys
		}(), standardPrivilegeRecords, err, wantPrivilegeKeys)
	}
	commandPrivileges, err := adminSession.Run("SHOW ROLE reader PRIVILEGES AS COMMANDS", nil)
	if err != nil {
		t.Fatalf("SHOW ROLE PRIVILEGES AS COMMANDS over Bolt: %v", err)
	}
	commandPrivilegeRecords, err := commandPrivileges.Collect()
	wantCommandKeys := []string{"command"}
	if err != nil || len(commandPrivilegeRecords) == 0 || !reflect.DeepEqual(commandPrivilegeRecords[0].Keys, wantCommandKeys) {
		t.Fatalf("SHOW ROLE PRIVILEGES AS COMMANDS Bolt records=%#v err=%v; want keys %v", commandPrivilegeRecords, err, wantCommandKeys)
	}
	commandDetails, err := adminSession.Run("SHOW ROLE reader PRIVILEGES AS COMMANDS YIELD *", nil)
	if err != nil {
		t.Fatalf("SHOW ROLE PRIVILEGES AS COMMANDS YIELD * over Bolt: %v", err)
	}
	commandDetailRecords, err := commandDetails.Collect()
	wantCommandDetailKeys := []string{"command", "access", "action", "roles", "immutable"}
	if err != nil || len(commandDetailRecords) == 0 || !reflect.DeepEqual(commandDetailRecords[0].Keys, wantCommandDetailKeys) {
		t.Fatalf("SHOW ROLE PRIVILEGES AS COMMANDS YIELD * Bolt records=%#v err=%v; want keys %v", commandDetailRecords, err, wantCommandDetailKeys)
	}
	for _, query := range []string{
		"CREATE ROLE auditor",
		"GRANT SHOW PRIVILEGE ON DBMS TO auditor",
		"GRANT ROLE auditor TO alice",
	} {
		result, err := adminSession.Run(query, nil)
		if err != nil {
			t.Fatalf("admin setup %q: %v", query, err)
		}
		if _, err := result.Consume(); err != nil {
			t.Fatalf("admin setup consume %q: %v", query, err)
		}
	}
	alice := open("alice", "alice-pass")
	defer alice.Close()
	aliceSession := alice.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	bob := open("bob", "bob-pass")
	defer bob.Close()
	bobSession := bob.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	deniedAllPrivileges, err := bobSession.Run("SHOW ALL PRIVILEGES", nil)
	if err == nil {
		_, err = deniedAllPrivileges.Consume()
	}
	if neoErr, ok := err.(*neo4j.Neo4jError); !ok || neoErr.Code != "Neo.ClientError.Security.Forbidden" {
		t.Fatalf("SHOW ALL PRIVILEGES without SHOW PRIVILEGE error=%v, want Security.Forbidden", err)
	}
	result, err := aliceSession.Run("SHOW USER alice PRIVILEGES AS REVOKE COMMANDS YIELD command RETURN command", nil)
	if err != nil {
		t.Fatalf("SHOW USER own privileges over Bolt: %v", err)
	}
	if _, err := result.Consume(); err != nil {
		t.Fatalf("consume own privileges over Bolt: %v", err)
	}
	result, err = aliceSession.Run("SHOW USER alice PRIVILEGES AS COMMANDS", nil)
	if err != nil {
		t.Fatalf("SHOW USER own privileges as commands over Bolt: %v", err)
	}
	userCommandRecords, err := result.Collect()
	wantUserCommandKeys := []string{"command", "users"}
	if err != nil || len(userCommandRecords) == 0 || !reflect.DeepEqual(userCommandRecords[0].Keys, wantUserCommandKeys) {
		t.Fatalf("SHOW USER own privileges command Bolt records=%#v err=%v; want keys %v", userCommandRecords, err, wantUserCommandKeys)
	}
	userCommandDetails, err := aliceSession.Run("SHOW USER alice PRIVILEGES AS COMMANDS YIELD *", nil)
	if err != nil {
		t.Fatalf("SHOW USER own privileges as commands YIELD * over Bolt: %v", err)
	}
	userCommandDetailRecords, err := userCommandDetails.Collect()
	wantUserCommandDetailKeys := []string{"command", "access", "action", "roles", "immutable", "users"}
	if err != nil || len(userCommandDetailRecords) == 0 || !reflect.DeepEqual(userCommandDetailRecords[0].Keys, wantUserCommandDetailKeys) {
		t.Fatalf("SHOW USER own privilege command details Bolt records=%#v err=%v; want keys %v", userCommandDetailRecords, err, wantUserCommandDetailKeys)
	}
	carol := open("carol", "carol-pass")
	defer carol.Close()
	carolSession := carol.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer carolSession.Close()
	for _, query := range []string{"SHOW USER PRIVILEGES", "SHOW USER carol PRIVILEGES"} {
		result, err := carolSession.Run(query, nil)
		if err != nil {
			t.Fatalf("user without grants could not inspect own privileges with %q over Bolt: %v", query, err)
		}
		if _, err := result.Consume(); err != nil {
			t.Fatalf("consume own-privilege query %q over Bolt: %v", query, err)
		}
	}
	result, err = carolSession.Run("SHOW USER alice PRIVILEGES", nil)
	if err == nil {
		_, err = result.Consume()
	}
	if neoErr, ok := err.(*neo4j.Neo4jError); !ok || neoErr.Code != "Neo.ClientError.Security.Forbidden" {
		t.Fatalf("user without grants inspected another user's privileges over Bolt: %v", err)
	}
	result, err = aliceSession.Run("SHOW USER admin PRIVILEGES", nil)
	if err == nil {
		_, err = result.Consume()
	}
	if neoErr, ok := err.(*neo4j.Neo4jError); !ok || neoErr.Code != "Neo.ClientError.Security.Forbidden" {
		t.Fatalf("other-user privileges without SHOW USER error=%v, want Security.Forbidden", err)
	}
	result, err = adminSession.Run("GRANT SHOW USER ON DBMS TO auditor", nil)
	if err != nil {
		t.Fatalf("grant SHOW USER: %v", err)
	}
	if _, err := result.Consume(); err != nil {
		t.Fatalf("consume grant SHOW USER: %v", err)
	}
	result, err = aliceSession.Run("SHOW USER admin PRIVILEGES", nil)
	if err != nil {
		t.Fatalf("SHOW USER other privileges after grant: %v", err)
	}
	if _, err := result.Consume(); err != nil {
		t.Fatalf("consume other-user privileges after grant: %v", err)
	}
	aliceSession.Close()
	bobSession.Close()
	adminSession.Close()
}

func TestBoltRejectsUnknownDatabase(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()
	drv := newDriver(t, uri)
	defer drv.Close()
	sess := drv.NewSession(neo4j.SessionConfig{DatabaseName: "missing"})
	defer sess.Close()
	res, err := sess.Run(`RETURN 1`, nil)
	if err == nil {
		_, err = res.Consume()
	}
	if err == nil {
		t.Fatal("unknown database unexpectedly accepted")
	}
	neoErr, ok := err.(*neo4j.Neo4jError)
	if !ok || neoErr.Code != "Neo.ClientError.Database.DatabaseNotFound" {
		t.Fatalf("unknown database error = %T/%v, want Neo.ClientError.Database.DatabaseNotFound", err, err)
	}
}

func TestBoltAcceptsExplicitGqlDatabase(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()
	drv := newDriver(t, uri)
	defer drv.Close()
	sess := drv.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer sess.Close()
	res, err := sess.Run(`RETURN 1 AS value`, nil)
	if err != nil {
		t.Fatalf("explicit gql database rejected: %v", err)
	}
	records, err := res.Collect()
	if err != nil || len(records) != 1 {
		t.Fatalf("explicit gql result = %d records, err=%v", len(records), err)
	}
	assertVal(t, col(t, records[0], "value"), int64(1))
}

func TestBoltRoutesNamedDatabases(t *testing.T) {
	m, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	if err := m.Create("analytics"); err != nil {
		t.Fatal(err)
	}
	srv := NewServerWithManager(m, "graphdb 1.0")
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go srv.Serve(ln)
	defer ln.Close()
	uri := fmt.Sprintf("bolt://127.0.0.1:%d", ln.Addr().(*net.TCPAddr).Port)
	drv := newDriver(t, uri)
	defer drv.Close()
	for _, tc := range []struct {
		name string
		want int64
	}{
		{"gql", 1}, {"analytics", 2},
	} {
		sess := drv.NewSession(neo4j.SessionConfig{DatabaseName: tc.name})
		res, err := sess.Run("CREATE (n:Probe {value: $value}) RETURN n.value AS value", map[string]any{"value": tc.want})
		if err != nil {
			sess.Close()
			t.Fatalf("run in %s: %v", tc.name, err)
		}
		records, err := res.Collect()
		sess.Close()
		if err != nil || len(records) != 1 || col(t, records[0], "value") != tc.want {
			t.Fatalf("database %s result = %#v, err=%v", tc.name, records, err)
		}
	}
	for _, tc := range []struct {
		name string
		want int64
	}{
		{"gql", 1}, {"analytics", 1},
	} {
		sess := drv.NewSession(neo4j.SessionConfig{DatabaseName: tc.name})
		res, err := sess.Run("MATCH (n:Probe) RETURN count(n) AS count", nil)
		records, collectErr := res.Collect()
		sess.Close()
		if err != nil || collectErr != nil || len(records) != 1 || col(t, records[0], "count") != tc.want {
			t.Fatalf("database %s isolation result = %#v, err=%v/%v", tc.name, records, err, collectErr)
		}
	}
}

func TestRemoteAliasExecutesAndPersistsEncryptedCredentials(t *testing.T) {
	remoteManager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer remoteManager.Close()
	remoteServer := NewServerWithManagerAndAuth(remoteManager, "remote", "remote_user", "remote-secret")
	remoteListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go remoteServer.Serve(remoteListener)
	defer remoteListener.Close()
	remoteURI := fmt.Sprintf("bolt://127.0.0.1:%d", remoteListener.Addr().(*net.TCPAddr).Port)

	sourceRoot := t.TempDir()
	sourceManager, err := db.OpenManager(sourceRoot)
	if err != nil {
		t.Fatal(err)
	}
	if err := sourceManager.CreateComposite("federated"); err != nil {
		t.Fatal(err)
	}
	sourceServer := NewServerWithManager(sourceManager, "source")
	create := fmt.Sprintf("CREATE ALIAS remote FOR DATABASE gql AT '%s' USER remote_user PASSWORD 'remote-secret' DRIVER {ssl_enforced: false, connection_timeout: duration({seconds: 10}), connection_pool_max_size: 8} DEFAULT LANGUAGE CYPHER 25", remoteURI)
	if createRemoteAliasRE.FindStringSubmatch(create) == nil {
		t.Fatalf("remote alias statement did not match parser: %s", create)
	}
	if _, handled, err := sourceServer.executeAdminQuery(create); err != nil || !handled {
		t.Fatalf("CREATE remote alias handled=%v err=%v", handled, err)
	}
	defaultCypher25, err := sourceManager.QueryParams("remote", `RETURN "é" IS NORMALIZED AS normalized`, nil)
	if err != nil || defaultCypher25.RowCount() != 1 || defaultCypher25.Rows[0][0] != true {
		t.Fatalf("remote alias default CYPHER 25 was not applied: %#v err=%v", defaultCypher25, err)
	}
	explicitLanguage, err := sourceManager.QueryParams("remote", `CYPHER 5 USE remote RETURN 42 AS value`, nil)
	if err != nil || explicitLanguage.RowCount() != 1 || explicitLanguage.Rows[0][0] != int64(42) {
		t.Fatalf("explicit CYPHER prefix plus remote USE failed: %#v err=%v", explicitLanguage, err)
	}
	compositeCreate := fmt.Sprintf("CREATE ALIAS federated.remote FOR DATABASE gql AT '%s' USER remote_user PASSWORD 'remote-secret' DRIVER {ssl_enforced: false} PROPERTIES {region: 'west', priority: 4}", remoteURI)
	if _, handled, err := sourceServer.executeAdminQuery(compositeCreate); err != nil || !handled {
		t.Fatalf("CREATE remote composite constituent handled=%v err=%v", handled, err)
	}
	data, err := os.ReadFile(filepath.Join(sourceRoot, "remote-aliases.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "remote-secret") {
		t.Fatal("remote alias catalog persisted the password in plaintext")
	}
	if err := sourceManager.Close(); err != nil {
		t.Fatal(err)
	}
	sourceManager, err = db.OpenManager(sourceRoot)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sourceManager.Close() }()
	sourceListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go NewServerWithManager(sourceManager, "source").Serve(sourceListener)
	defer sourceListener.Close()
	sourceDriver := newDriver(t, fmt.Sprintf("bolt://127.0.0.1:%d", sourceListener.Addr().(*net.TCPAddr).Port))
	defer sourceDriver.Close()
	remoteSession := sourceDriver.NewSession(neo4j.SessionConfig{DatabaseName: "remote"})
	defer remoteSession.Close()
	boltLanguage, err := remoteSession.Run(`RETURN "é" IS NORMALIZED AS normalized`, nil)
	if err != nil {
		t.Fatal(err)
	}
	boltLanguageRecord, err := boltLanguage.Single()
	if err != nil || boltLanguageRecord.Values[0] != true {
		t.Fatalf("Bolt remote alias did not apply CYPHER 25: %#v err=%v", boltLanguageRecord, err)
	}
	created, err := remoteSession.Run(`CREATE (n:RemoteAlias {value: $value}) RETURN n, n.value AS value`, map[string]any{"value": int64(42)})
	if err != nil {
		t.Fatal(err)
	}
	createdRecord, err := created.Single()
	if err != nil || createdRecord.Values[1] != int64(42) {
		t.Fatalf("remote alias write result=%#v err=%v", createdRecord, err)
	}
	if _, ok := createdRecord.Values[0].(neo4j.Node); !ok {
		t.Fatalf("remote node result type = %T, want neo4j.Node", createdRecord.Values[0])
	}
	remoteTx, err := remoteSession.BeginTransaction()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := remoteTx.Run(`CREATE (:RemoteRollback {value: 1})`, nil); err != nil {
		_ = remoteTx.Rollback()
		t.Fatal(err)
	}
	if err := remoteTx.Rollback(); err != nil {
		t.Fatal(err)
	}
	defaultSession := sourceDriver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer defaultSession.Close()
	graphMetadata, err := defaultSession.Run(`USE federated RETURN graph.propertiesByName("federated.remote")`, nil)
	if err != nil {
		t.Fatal(err)
	}
	graphMetadataRecord, err := graphMetadata.Single()
	wantGraphMetadata := map[string]any{"region": "west", "priority": int64(4)}
	if err != nil || !reflect.DeepEqual(graphMetadataRecord.Values[0], wantGraphMetadata) {
		t.Fatalf("remote graph properties = %#v err=%v; want %#v", graphMetadataRecord, err, wantGraphMetadata)
	}
	read, err := defaultSession.Run(`USE remote MATCH (n:RemoteAlias) RETURN n.value AS value`, nil)
	if err != nil {
		t.Fatal(err)
	}
	readRecord, err := read.Single()
	if err != nil || readRecord.Values[0] != int64(42) {
		t.Fatalf("remote alias USE result=%#v err=%v", readRecord, err)
	}
	if _, err := remoteSession.Run(`CREATE (:FederatedRemote {value: 1}), (:FederatedRemote {value: 2})`, nil); err != nil {
		t.Fatal(err)
	}
	federated, err := defaultSession.Run(`UNWIND [2, 1] AS wanted CALL (wanted) { USE federated.remote MATCH (n:FederatedRemote) WHERE n.value = wanted RETURN n.value AS value } RETURN value ORDER BY value`, nil)
	if err != nil {
		t.Fatalf("correlated remote composite subquery: %v", err)
	}
	federatedRecords, err := federated.Collect()
	if err != nil || len(federatedRecords) != 2 || federatedRecords[0].Values[0] != int64(1) || federatedRecords[1].Values[0] != int64(2) {
		t.Fatalf("correlated remote composite rows=%#v err=%v", federatedRecords, err)
	}
	immediateWrites, err := defaultSession.Run(`UNWIND [31, 32] AS value CALL (value) { USE federated.remote CREATE (:FederatedImmediateWrite {value: value}) RETURN value AS written } RETURN written ORDER BY written`, nil)
	if err != nil {
		t.Fatalf("non-transactional remote composite write: %v", err)
	}
	immediateWriteRecords, err := immediateWrites.Collect()
	if err != nil || len(immediateWriteRecords) != 2 || immediateWriteRecords[0].Values[0] != int64(31) || immediateWriteRecords[1].Values[0] != int64(32) {
		t.Fatalf("non-transactional remote composite write rows=%#v err=%v", immediateWriteRecords, err)
	}
	immediateWriteCheck, err := remoteSession.Run(`MATCH (n:FederatedImmediateWrite) RETURN n.value ORDER BY n.value`, nil)
	if err != nil {
		t.Fatal(err)
	}
	immediateWriteRecords, err = immediateWriteCheck.Collect()
	if err != nil || len(immediateWriteRecords) != 2 || immediateWriteRecords[0].Values[0] != int64(31) || immediateWriteRecords[1].Values[0] != int64(32) {
		t.Fatalf("persisted non-transactional remote writes=%#v err=%v", immediateWriteRecords, err)
	}
	if _, err := defaultSession.Run(`CALL { USE federated.remote CREATE (:FederatedImmediateRollback) RETURN 1 / 0 AS fail } RETURN fail`, nil); err == nil {
		t.Fatal("failing remote write subquery unexpectedly succeeded")
	}
	remoteRollbackCheck, err := remoteSession.Run(`MATCH (n:FederatedImmediateRollback) RETURN count(n)`, nil)
	if err != nil {
		t.Fatal(err)
	}
	remoteRollbackRecord, err := remoteRollbackCheck.Single()
	if err != nil || remoteRollbackRecord.Values[0] != int64(0) {
		t.Fatalf("failed remote autocommit subquery was not rolled back: record=%#v err=%v", remoteRollbackRecord, err)
	}
	federatedWrites, err := defaultSession.Run(`UNWIND [{db: "federated.remote", value: 3}, {db: "federated.remote", value: 4}, {db: "federated.remote", value: 5}] AS item CALL (item) { USE graph.byName(item.db) CREATE (:FederatedRemoteWrite {value: item.value}) RETURN item.value AS written } IN TRANSACTIONS OF 2 ROWS ON ERROR CONTINUE REPORT STATUS AS status RETURN written, status.committed ORDER BY written`, nil)
	if err != nil {
		t.Fatalf("transactional remote composite write: %v", err)
	}
	federatedWriteRecords, err := federatedWrites.Collect()
	if err != nil || len(federatedWriteRecords) != 3 {
		t.Fatalf("transactional remote composite write rows=%#v err=%v", federatedWriteRecords, err)
	}
	for index, record := range federatedWriteRecords {
		if record.Values[0] != int64(index+3) || record.Values[1] != true {
			t.Fatalf("transactional remote composite write row %d = %#v", index, record.Values)
		}
	}
	failedFederatedWrites, err := defaultSession.Run(`UNWIND [6, 0, 7] AS value CALL (value) { USE federated.remote CREATE (:FederatedRemoteBatch {value: value}) RETURN 1 / value AS result } IN TRANSACTIONS OF 2 ROWS ON ERROR CONTINUE REPORT STATUS AS status RETURN value, status.committed ORDER BY value`, nil)
	if err != nil {
		t.Fatalf("remote transactional batch error handling: %v", err)
	}
	failedFederatedRecords, err := failedFederatedWrites.Collect()
	if err != nil || len(failedFederatedRecords) != 3 || failedFederatedRecords[0].Values[0] != int64(0) || failedFederatedRecords[0].Values[1] != false || failedFederatedRecords[1].Values[0] != int64(6) || failedFederatedRecords[1].Values[1] != false || failedFederatedRecords[2].Values[0] != int64(7) || failedFederatedRecords[2].Values[1] != true {
		t.Fatalf("remote transactional batch statuses=%#v err=%v", failedFederatedRecords, err)
	}
	remoteBatchCheck, err := remoteSession.Run(`MATCH (n:FederatedRemoteBatch) RETURN collect(n.value) AS values`, nil)
	if err != nil {
		t.Fatal(err)
	}
	remoteBatchRecord, err := remoteBatchCheck.Single()
	if err != nil || !reflect.DeepEqual(remoteBatchRecord.Values[0], []any{int64(7)}) {
		t.Fatalf("remote batch rollback/commit result=%#v err=%v", remoteBatchRecord, err)
	}
	optional, err := defaultSession.Run(`UNWIND [2, 99] AS wanted OPTIONAL CALL (wanted) { USE federated.remote MATCH (n:FederatedRemote) WHERE n.value = wanted RETURN n.value AS value } RETURN wanted, value ORDER BY wanted`, nil)
	if err != nil {
		t.Fatalf("optional correlated remote subquery: %v", err)
	}
	optionalRecords, err := optional.Collect()
	if err != nil || len(optionalRecords) != 2 || optionalRecords[0].Values[1] != int64(2) || optionalRecords[1].Values[1] != nil {
		t.Fatalf("optional correlated remote rows=%#v err=%v", optionalRecords, err)
	}
	federatedTx, err := defaultSession.BeginTransaction()
	if err != nil {
		t.Fatal(err)
	}
	txRows, err := federatedTx.Run(`UNWIND [1, 2] AS wanted CALL (wanted) { USE federated.remote MATCH (n:FederatedRemote) WHERE n.value = wanted RETURN n.value AS value } RETURN value ORDER BY value`, nil)
	if err != nil {
		_ = federatedTx.Rollback()
		t.Fatalf("correlated remote subquery in explicit transaction: %v", err)
	}
	txRecords, err := txRows.Collect()
	if err != nil || len(txRecords) != 2 || txRecords[0].Values[0] != int64(1) || txRecords[1].Values[0] != int64(2) {
		_ = federatedTx.Rollback()
		t.Fatalf("explicit transaction remote rows=%#v err=%v", txRecords, err)
	}
	if err := federatedTx.Commit(); err != nil {
		t.Fatal(err)
	}
	rolledBack, err := defaultSession.Run(`USE remote MATCH (n:RemoteRollback) RETURN count(n) AS count`, nil)
	if err != nil {
		t.Fatal(err)
	}
	rolledBackRecord, err := rolledBack.Single()
	if err != nil || rolledBackRecord.Values[0] != int64(0) {
		t.Fatalf("remote rollback result=%#v err=%v", rolledBackRecord, err)
	}
	remoteTx, err = remoteSession.BeginTransaction()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := remoteTx.Run(`CREATE (:RemoteCommit {value: 7})`, nil); err != nil {
		_ = remoteTx.Rollback()
		t.Fatal(err)
	}
	if err := remoteTx.Commit(); err != nil {
		t.Fatal(err)
	}
	committed, err := defaultSession.Run(`USE remote MATCH (n:RemoteCommit) RETURN n.value AS value`, nil)
	if err != nil {
		t.Fatal(err)
	}
	committedRecord, err := committed.Single()
	if err != nil || committedRecord.Values[0] != int64(7) {
		t.Fatalf("remote commit result=%#v err=%v", committedRecord, err)
	}
	compositeSession := sourceDriver.NewSession(neo4j.SessionConfig{DatabaseName: "federated.remote"})
	compositeResult, err := compositeSession.Run(`MATCH (n:RemoteCommit) RETURN n.value AS value`, nil)
	if err != nil {
		compositeSession.Close()
		t.Fatal(err)
	}
	compositeRecord, err := compositeResult.Single()
	compositeSession.Close()
	if err != nil || compositeRecord.Values[0] != int64(7) {
		t.Fatalf("remote composite constituent result=%#v err=%v", compositeRecord, err)
	}
	remoteTx, err = remoteSession.BeginTransaction()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := remoteTx.Run(`CREATE (:RemoteTerminated {value: 9})`, nil); err != nil {
		_ = remoteTx.Rollback()
		t.Fatal(err)
	}
	transactions, err := defaultSession.Run(`SHOW TRANSACTIONS YIELD transactionId, database WHERE database = 'remote' RETURN transactionId`, nil)
	if err != nil {
		t.Fatal(err)
	}
	transactionRows, err := transactions.Collect()
	if err != nil || len(transactionRows) != 1 {
		t.Fatalf("remote SHOW TRANSACTIONS rows=%#v err=%v", transactionRows, err)
	}
	transactionID, ok := transactionRows[0].Values[0].(string)
	if !ok {
		t.Fatalf("remote transaction ID type = %T", transactionRows[0].Values[0])
	}
	terminated, err := defaultSession.Run(`TERMINATE TRANSACTION '`+transactionID+`'`, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := terminated.Consume(); err != nil {
		t.Fatal(err)
	}
	if err := remoteTx.Commit(); err == nil {
		t.Fatal("terminated remote transaction committed successfully")
	}
	absent, err := defaultSession.Run(`USE remote MATCH (n:RemoteTerminated) RETURN count(n) AS count`, nil)
	if err != nil {
		t.Fatal(err)
	}
	absentRecord, err := absent.Single()
	if err != nil || absentRecord.Values[0] != int64(0) {
		t.Fatalf("terminated remote transaction persisted data: %#v err=%v", absentRecord, err)
	}
	compositeUse, err := defaultSession.Run(`USE federated.remote MATCH (n:RemoteCommit) RETURN n.value AS value`, nil)
	if err != nil {
		t.Fatal(err)
	}
	compositeUseRecord, err := compositeUse.Single()
	if err != nil || compositeUseRecord.Values[0] != int64(7) {
		t.Fatalf("remote composite USE result=%#v err=%v", compositeUseRecord, err)
	}
	date, err := sourceManager.QueryParams("remote", `RETURN $date AS value`, cypher.Params{"date": cypher.NewDateValue(time.Date(2020, time.January, 2, 0, 0, 0, 0, time.UTC))})
	if err != nil || date.RowCount() != 1 {
		t.Fatalf("remote temporal parameter result=%#v err=%v", date, err)
	}
	if value, ok := date.Rows[0][0].(cypher.DateValue); !ok || value.String() != "2020-01-02" {
		t.Fatalf("remote temporal parameter round trip = %#v", date.Rows[0][0])
	}
	aliases := sourceManager.ShowAliases()
	if aliases.RowCount() != 2 {
		t.Fatalf("remote alias SHOW ALIASES row = %#v", aliases.Rows)
	}
	seenRemote, seenComposite := false, false
	for _, row := range aliases.Rows {
		if row[0] == "remote" && row[2] == "REMOTE" && row[3] == remoteURI {
			seenRemote = row[5].(map[string]any)["connection_pool_max_size"] == int64(8) && row[7] == "CYPHER 25"
		}
		if row[0] == "federated.remote" && row[2] == "REMOTE" && row[3] == remoteURI {
			seenComposite = true
		}
	}
	if !seenRemote || !seenComposite {
		t.Fatalf("remote alias SHOW ALIASES row = %#v", aliases.Rows)
	}
	if err := sourceManager.DropComposite("federated", true); err != nil {
		t.Fatalf("cascade drop of remote composite constituent: %v", err)
	}
	if got := sourceManager.ShowAliases().RowCount(); got != 1 {
		t.Fatalf("aliases after composite cascade = %d, want only global alias", got)
	}
	if err := sourceManager.Close(); err != nil {
		t.Fatal(err)
	}
	sourceManager, err = db.OpenManager(sourceRoot)
	if err != nil {
		t.Fatalf("reopen after cascading remote constituent removal: %v", err)
	}
	if got := sourceManager.ShowAliases().RowCount(); got != 1 {
		t.Fatalf("persisted aliases after cascade = %d, want 1", got)
	}
}

func TestRemoteAliasForwardsGqlStatusesOverBolt(t *testing.T) {
	remoteManager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer remoteManager.Close()
	remoteServer := NewServerWithManager(remoteManager, "remote")
	if got := remoteServer.queryNotifications(&connState{database: "gql"}, `MATCH ()-[:NOT_PRESENT]->() RETURN count(*) AS count`, nil); len(got) != 1 {
		t.Fatalf("locally generated missing-type notifications = %#v", got)
	}
	remoteListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go remoteServer.Serve(remoteListener)
	defer remoteListener.Close()
	remoteURI := fmt.Sprintf("bolt://127.0.0.1:%d", remoteListener.Addr().(*net.TCPAddr).Port)
	directDriver := newDriver(t, remoteURI)
	directSession := directDriver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	directResult, err := directSession.Run(`MATCH ()-[:NOT_PRESENT]->() RETURN count(*) AS count`, nil)
	if err != nil {
		t.Fatal(err)
	}
	directSummary, err := directResult.Consume()
	if err != nil || len(directSummary.Notifications()) == 0 {
		t.Fatalf("direct server warning = %#v err=%v", directSummary, err)
	}
	_ = directSession.Close()
	_ = directDriver.Close()

	sourceManager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer sourceManager.Close()
	if err := sourceManager.CreateRemoteAliasWithOptions("remote", "gql", remoteURI, "", "", map[string]any{"ssl_enforced": false}, "", nil); err != nil {
		t.Fatal(err)
	}
	if err := sourceManager.CreateComposite("federated"); err != nil {
		t.Fatal(err)
	}
	if err := sourceManager.CreateRemoteAliasWithOptions("federated.remote", "gql", remoteURI, "", "", map[string]any{"ssl_enforced": false}, "", nil); err != nil {
		t.Fatal(err)
	}
	const nestedPattern = `MATCH ()-[:NOT_PRESENT_NESTED]->() RETURN count(*) AS count`
	directConstituentResult, err := sourceManager.QueryParams("federated.remote", nestedPattern, nil)
	if err != nil || countNotificationsContaining(directConstituentResult.Statuses, "NOT_PRESENT_NESTED") != 1 {
		t.Fatalf("remote constituent status baseline = %#v, err=%v", directConstituentResult, err)
	}
	remoteResult, err := sourceManager.QueryParams("remote", `MATCH ()-[:NOT_PRESENT]->() RETURN count(*) AS count`, nil)
	if err != nil || len(remoteResult.Statuses) == 0 {
		t.Fatalf("remote query status collection = %#v, err=%v", remoteResult, err)
	}
	nestedCall := `CYPHER 25 CALL () { USE federated.remote MATCH ()-[:NOT_PRESENT_NESTED]->() RETURN count(*) AS count } RETURN count`
	nestedResult, err := sourceManager.QueryParams("federated", nestedCall, nil)
	if err != nil {
		t.Fatalf("nested remote CALL query: %v", err)
	}
	if count := countNotificationsContaining(nestedResult.Statuses, "NOT_PRESENT_NESTED"); count != 1 {
		t.Fatalf("nested remote CALL status count = %d, result=%#v; want exactly one", count, nestedResult)
	}
	sourceServer := NewServerWithManager(sourceManager, "source")
	sourceListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go sourceServer.Serve(sourceListener)
	defer sourceListener.Close()
	driver := newDriver(t, fmt.Sprintf("bolt://127.0.0.1:%d", sourceListener.Addr().(*net.TCPAddr).Port))
	defer driver.Close()
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer session.Close()

	result, err := session.Run(`USE remote MATCH ()-[:NOT_PRESENT]->() RETURN count(*) AS count`, nil)
	if err != nil {
		t.Fatal(err)
	}
	summary, err := result.Consume()
	if err != nil {
		t.Fatal(err)
	}
	statuses := summary.GqlStatusObjects()
	statusDescriptions := make([]string, 0, len(statuses))
	forwardedWarnings := 0
	for _, status := range statuses {
		statusDescriptions = append(statusDescriptions, fmt.Sprintf("%s notification=%t: %s", status.GqlStatus(), status.IsNotification(), status.StatusDescription()))
		if status.IsNotification() && strings.Contains(status.StatusDescription(), "NOT_PRESENT") {
			forwardedWarnings++
		}
	}
	if forwardedWarnings != 1 {
		t.Fatalf("remote GQL notification count = %d, want exactly one: %#v / %v", forwardedWarnings, statuses, statusDescriptions)
	}
	nestedBoltResult, err := session.Run(`CYPHER 25 USE federated `+strings.TrimPrefix(nestedCall, "CYPHER 25 "), nil)
	if err != nil {
		t.Fatalf("nested remote CALL over Bolt: %v", err)
	}
	nestedSummary, err := nestedBoltResult.Consume()
	if err != nil {
		t.Fatalf("consume nested remote CALL over Bolt: %v", err)
	}
	if count := countNotificationsContainingGqlStatuses(nestedSummary.GqlStatusObjects(), "NOT_PRESENT_NESTED"); count != 1 {
		t.Fatalf("nested remote CALL Bolt status count = %d, statuses=%#v; want exactly one", count, nestedSummary.GqlStatusObjects())
	}
	profiledNestedResult, err := session.Run(`PROFILE CYPHER 25 USE federated `+strings.TrimPrefix(nestedCall, "CYPHER 25 "), nil)
	if err != nil {
		t.Fatalf("PROFILE nested remote CALL over Bolt: %v", err)
	}
	profiledNestedSummary, err := profiledNestedResult.Consume()
	if err != nil {
		t.Fatalf("consume PROFILE nested remote CALL over Bolt: %v", err)
	}
	if count := countNotificationsContainingGqlStatuses(profiledNestedSummary.GqlStatusObjects(), "NOT_PRESENT_NESTED"); count != 1 {
		t.Fatalf("PROFILE nested remote CALL Bolt status count = %d, statuses=%#v; want exactly one", count, profiledNestedSummary.GqlStatusObjects())
	}
	transactionalCall := `CYPHER 25 USE federated UNWIND [1, 2] AS batch CALL (batch) { USE federated.remote MATCH ()-[:NOT_PRESENT_TX_BATCH]->() RETURN count(*) AS matched } IN TRANSACTIONS OF 1 ROW RETURN matched`
	transactionalCallResult, err := sourceManager.QueryParams("gql", transactionalCall, nil)
	if err != nil {
		t.Fatalf("remote transactional CALL query: %v", err)
	}
	if count := countNotificationsContaining(transactionalCallResult.Statuses, "NOT_PRESENT_TX_BATCH"); count != 2 {
		t.Fatalf("remote transactional CALL status count = %d, statuses=%#v; want one notification per batch", count, transactionalCallResult.Statuses)
	}
	transactionalBoltResult, err := session.Run(transactionalCall, nil)
	if err != nil {
		t.Fatalf("remote transactional CALL over Bolt: %v", err)
	}
	transactionalSummary, err := transactionalBoltResult.Consume()
	if err != nil {
		t.Fatalf("consume remote transactional CALL over Bolt: %v", err)
	}
	if count := countNotificationsContainingGqlStatuses(transactionalSummary.GqlStatusObjects(), "NOT_PRESENT_TX_BATCH"); count != 2 {
		t.Fatalf("remote transactional CALL Bolt status count = %d, statuses=%#v; want one notification per batch", count, transactionalSummary.GqlStatusObjects())
	}

	remoteSession := driver.NewSession(neo4j.SessionConfig{DatabaseName: "remote"})
	defer remoteSession.Close()
	transaction, err := remoteSession.BeginTransaction()
	if err != nil {
		t.Fatal(err)
	}
	transactionResult, err := transaction.Run(`MATCH ()-[:NOT_PRESENT_TX]->() RETURN count(*) AS count`, nil)
	if err != nil {
		t.Fatal(err)
	}
	transactionSummary, err := transactionResult.Consume()
	if err != nil {
		t.Fatal(err)
	}
	defer transaction.Rollback()
	transactionNotificationFound := false
	for _, notification := range transactionSummary.Notifications() {
		if strings.Contains(notification.Description(), "NOT_PRESENT_TX") {
			transactionNotificationFound = true
			break
		}
	}
	if !transactionNotificationFound {
		t.Fatalf("remote explicit-transaction notification was not forwarded over Bolt: %#v", transactionSummary.Notifications())
	}

	metadata := map[string]any{"application": "remote-alias", "sequence": int64(5)}
	metadataSession := driver.NewSession(neo4j.SessionConfig{DatabaseName: "remote"})
	defer metadataSession.Close()
	metadataTx, err := metadataSession.BeginTransaction(neo4j.WithTxMetadata(metadata))
	if err != nil {
		t.Fatalf("begin remote transaction with metadata: %v", err)
	}
	metadataResult, err := metadataTx.Run(`CALL tx.getMetaData() YIELD metadata RETURN metadata`, nil)
	if err != nil {
		t.Fatalf("read remote transaction metadata: %v", err)
	}
	metadataRecord, err := metadataResult.Single()
	if err != nil || !reflect.DeepEqual(metadataRecord.Values[0], metadata) {
		t.Fatalf("remote transaction metadata = %#v, err=%v", metadataRecord, err)
	}
	if err := metadataTx.Rollback(); err != nil {
		t.Fatalf("rollback remote metadata transaction: %v", err)
	}

	autocommitMetadata := map[string]any{"application": "remote-autocommit", "sequence": int64(6)}
	autocommitResult, err := metadataSession.Run(`CALL tx.getMetaData() YIELD metadata RETURN metadata`, nil, neo4j.WithTxMetadata(autocommitMetadata))
	if err != nil {
		t.Fatalf("remote autocommit transaction metadata: %v", err)
	}
	autocommitRecord, err := autocommitResult.Single()
	if err != nil || !reflect.DeepEqual(autocommitRecord.Values[0], autocommitMetadata) {
		t.Fatalf("remote autocommit metadata = %#v, err=%v", autocommitRecord, err)
	}
}

func countNotificationsContaining(statuses []any, needle string) int {
	count := 0
	for _, status := range statuses {
		values, ok := status.(map[string]any)
		if !ok {
			continue
		}
		text, _ := values["description"].(string)
		if strings.Contains(text, needle) {
			count++
		}
	}
	return count
}

func countNotificationsContainingGqlStatuses(statuses []neo4j.GqlStatusObject, needle string) int {
	count := 0
	for _, status := range statuses {
		if status.IsNotification() && strings.Contains(status.StatusDescription(), needle) {
			count++
		}
	}
	return count
}

func TestAllocatedDatabaseRoutesBoltQueriesAndTransactionsToManagedServer(t *testing.T) {
	remoteManager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer remoteManager.Close()
	if err := remoteManager.Create("analytics"); err != nil {
		t.Fatal(err)
	}
	remoteServer := NewServerWithManagerAndAuth(remoteManager, "remote", "remote_user", "remote-secret")
	remoteListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go remoteServer.Serve(remoteListener)
	defer remoteListener.Close()
	remoteURI := fmt.Sprintf("bolt://127.0.0.1:%d", remoteListener.Addr().(*net.TCPAddr).Port)

	sourceManager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer sourceManager.Close()
	if err := sourceManager.Create("analytics"); err != nil {
		t.Fatal(err)
	}
	if err := sourceManager.Create("localdb"); err != nil {
		t.Fatal(err)
	}
	if _, err := sourceManager.QueryParams("analytics", `CREATE (:MovedNode {value: "source-a", category: "first", embedding: [1.0, 0.0]}), (:MovedNode {value: "source-b", category: "second", embedding: [0.0, 1.0]})`, nil); err != nil {
		t.Fatalf("seed local database before remote allocation: %v", err)
	}
	if _, err := sourceManager.QueryParams("analytics", `MATCH (a:MovedNode {value: "source-a"}), (b:MovedNode {value: "source-b"}) CREATE (a)-[:MOVED_LINK {weight: 3, code: "edge-1"}]->(b)`, nil); err != nil {
		t.Fatalf("seed local relationship before remote allocation: %v", err)
	}
	sourceDatabase, err := sourceManager.Get("analytics")
	if err != nil {
		t.Fatal(err)
	}
	for _, ddl := range []string{
		`ALTER CURRENT GRAPH TYPE SET { (:TypedMoved => {value :: STRING NOT NULL}) }`,
		`CREATE INDEX moved_node_value FOR (n:MovedNode) ON (n.value)`,
		`CREATE INDEX moved_node_composite FOR (n:MovedNode) ON (n.value, n.category)`,
		`CREATE POINT INDEX moved_node_location FOR (n:MovedNode) ON (n.location)`,
		`CREATE CONSTRAINT moved_node_value_unique FOR (n:MovedNode) REQUIRE n.value IS UNIQUE`,
		`CREATE CONSTRAINT moved_link_code_key FOR ()-[r:MOVED_LINK]-() REQUIRE r.code IS RELATIONSHIP KEY`,
		`CREATE CONSTRAINT moved_link_weight_type FOR ()-[r:MOVED_LINK]-() REQUIRE r.weight IS :: INTEGER`,
		`CREATE RANGE INDEX moved_link_composite FOR ()-[r:MOVED_LINK]-() ON (r.weight, r.code)`,
		`CREATE FULLTEXT INDEX moved_node_search FOR (n:MovedNode) ON EACH [n.value]`,
		`CREATE VECTOR INDEX moved_node_embedding FOR (n:MovedNode) ON (n.embedding) OPTIONS {indexConfig: {'vector.dimensions': 2}}`,
	} {
		if _, err := sourceDatabase.Query(ddl); err != nil {
			t.Fatalf("create source schema %q before remote allocation: %v", ddl, err)
		}
	}
	sourceIndexes, err := sourceManager.QueryParams("analytics", `SHOW INDEXES YIELD name RETURN name`, nil)
	if err != nil || !containsResultValue(sourceIndexes.Rows, "moved_node_value") {
		t.Fatalf("source schema fixture = %#v, err=%v", sourceIndexes, err)
	}
	serverID, err := sourceManager.CreateServer("analytics-host", remoteURI)
	if err != nil {
		t.Fatal(err)
	}
	if err := sourceManager.EnableServer(serverID, map[string]any{
		"username": "remote_user", "password": "remote-secret",
		"driver": map[string]any{"ssl_enforced": false, "connection_pool_max_size": int64(16)},
	}); err != nil {
		t.Fatal(err)
	}
	placement, err := sourceManager.DeallocateDatabaseFromServer("local", "analytics", false)
	if err != nil || placement.RowCount() != 1 || placement.Rows[0][3] != "analytics-host" {
		t.Fatalf("allocate analytics to managed Bolt server = %#v, err=%v", placement, err)
	}
	if !sourceManager.IsRemoteAlias("analytics") {
		t.Fatal("allocated database was not resolved as a remote execution route")
	}

	localServer := NewServerWithManager(sourceManager, "source")
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go localServer.Serve(listener)
	defer listener.Close()
	driver := newDriver(t, fmt.Sprintf("bolt://127.0.0.1:%d", listener.Addr().(*net.TCPAddr).Port))
	defer driver.Close()
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "analytics"})
	defer session.Close()
	created, err := session.Run(`CREATE (:AllocatedRemote {value: 41}) RETURN count(*) AS written`, nil)
	if err != nil {
		t.Fatalf("allocated remote autocommit query: %v", err)
	}
	createdRecord, err := created.Single()
	if err != nil || createdRecord.Values[0] != int64(1) {
		t.Fatalf("allocated remote autocommit result = %#v, err=%v", createdRecord, err)
	}
	tx, err := session.BeginTransaction()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Run(`CREATE (:AllocatedRemote {value: 42})`, nil); err != nil {
		_ = tx.Rollback()
		t.Fatalf("allocated remote explicit transaction write: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit allocated remote transaction: %v", err)
	}
	read, err := session.Run(`MATCH (n:AllocatedRemote) RETURN n.value AS value ORDER BY value`, nil)
	if err != nil {
		t.Fatalf("allocated remote read: %v", err)
	}
	values, err := read.Collect()
	if err != nil || len(values) != 2 || values[0].Values[0] != int64(41) || values[1].Values[0] != int64(42) {
		t.Fatalf("allocated remote values = %#v, err=%v", values, err)
	}
	local, err := sourceManager.Get("analytics")
	if err != nil {
		t.Fatal(err)
	}
	localResult, err := local.Query(`MATCH (n:AllocatedRemote) RETURN count(n)`)
	if err != nil || localResult.Rows[0][0] != int64(0) {
		t.Fatalf("allocated database bypassed remote route: %#v, err=%v", localResult, err)
	}
	localMovedData, err := local.Query(`MATCH (n:MovedNode) RETURN count(n)`)
	if err != nil || localMovedData.Rows[0][0] != int64(0) {
		t.Fatalf("successful allocation left a stale source graph: %#v, err=%v", localMovedData, err)
	}
	if !local.ReadOnly() {
		t.Fatal("successful allocation did not fence the cleared local source as read-only")
	}
	if _, err := local.Query(`CREATE (:StalePrimaryWrite)`); err == nil || !strings.Contains(strings.ToLower(err.Error()), "read-only") {
		t.Fatalf("write through the former local primary = %v, want read-only rejection", err)
	}
	movedNodes, err := remoteManager.QueryParams("analytics", `MATCH (n:MovedNode) RETURN n.value ORDER BY n.value`, nil)
	if err != nil || !reflect.DeepEqual(movedNodes.Rows, [][]any{{"source-a"}, {"source-b"}}) {
		t.Fatalf("local graph was not transferred to the allocated server: %#v, err=%v", movedNodes, err)
	}
	movedRelationships, err := remoteManager.QueryParams("analytics", `MATCH (:MovedNode)-[r:MOVED_LINK]->(:MovedNode) RETURN r.weight`, nil)
	if err != nil || !reflect.DeepEqual(movedRelationships.Rows, [][]any{{int64(3)}}) {
		t.Fatalf("local relationships were not transferred to the allocated server: %#v, err=%v", movedRelationships, err)
	}
	movedIndexes, err := remoteManager.QueryParams("analytics", `SHOW INDEXES YIELD name RETURN name`, nil)
	if err != nil || !containsResultValue(movedIndexes.Rows, "moved_node_value") || !containsResultValue(movedIndexes.Rows, "moved_node_composite") || !containsResultValue(movedIndexes.Rows, "moved_node_location") || !containsResultValue(movedIndexes.Rows, "moved_link_composite") || !containsResultValue(movedIndexes.Rows, "moved_node_search") || !containsResultValue(movedIndexes.Rows, "moved_node_embedding") {
		t.Fatalf("local schema was not transferred to the allocated server: %#v, err=%v", movedIndexes, err)
	}
	movedConstraints, err := remoteManager.QueryParams("analytics", `SHOW CONSTRAINTS YIELD name RETURN name`, nil)
	if err != nil || !containsResultValue(movedConstraints.Rows, "moved_node_value_unique") || !containsResultValue(movedConstraints.Rows, "moved_link_code_key") || !containsResultValue(movedConstraints.Rows, "moved_link_weight_type") {
		t.Fatalf("local constraints were not transferred to the allocated server: %#v, err=%v", movedConstraints, err)
	}
	movedGraphType, err := remoteManager.QueryParams("analytics", `SHOW CURRENT GRAPH TYPE`, nil)
	if err != nil || len(movedGraphType.Rows) != 1 || !strings.Contains(fmt.Sprint(movedGraphType.Rows[0][0]), "TypedMoved") {
		t.Fatalf("local graph type was not transferred to the allocated server: %#v, err=%v", movedGraphType, err)
	}
	movedDatabase, err := remoteManager.Get("analytics")
	if err != nil || len(movedDatabase.GraphSnapshot().AllVectors()) != 2 {
		t.Fatalf("vector properties were not transferred to the allocated server: database=%v, err=%v", movedDatabase, err)
	}
	// USE must override the Bolt session's selected local database and route
	// the query to the allocated server, not execute it against the local copy.
	localSession := driver.NewSession(neo4j.SessionConfig{DatabaseName: "localdb"})
	defer localSession.Close()
	useWrite, err := localSession.Run(`USE analytics CREATE (:AllocatedRemote {value: 43}) RETURN count(*) AS written`, nil)
	if err != nil {
		t.Fatalf("USE-routed allocated remote autocommit query: %v", err)
	}
	useWriteRecord, err := useWrite.Single()
	if err != nil || useWriteRecord.Values[0] != int64(1) {
		t.Fatalf("USE-routed allocated remote result = %#v, err=%v", useWriteRecord, err)
	}
	remoteUseRows, err := remoteManager.QueryParams("analytics", `MATCH (n:AllocatedRemote) RETURN n.value ORDER BY n.value`, nil)
	if err != nil || !reflect.DeepEqual(remoteUseRows.Rows, [][]any{{int64(41)}, {int64(42)}, {int64(43)}}) {
		t.Fatalf("USE-routed query did not reach allocated server: %#v, err=%v", remoteUseRows, err)
	}
	localDB, err := sourceManager.Get("localdb")
	if err != nil {
		t.Fatal(err)
	}
	localUseRows, err := localDB.Query(`MATCH (n:AllocatedRemote) RETURN count(n)`)
	if err != nil || localUseRows.Rows[0][0] != int64(0) {
		t.Fatalf("USE-routed query mutated the wrong local database: %#v, err=%v", localUseRows, err)
	}

	secondRemoteManager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer secondRemoteManager.Close()
	if err := secondRemoteManager.Create("analytics"); err != nil {
		t.Fatal(err)
	}
	secondRemoteServer := NewServerWithManager(secondRemoteManager, "second-remote")
	secondListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go secondRemoteServer.Serve(secondListener)
	defer secondListener.Close()
	secondID, err := sourceManager.CreateServer("analytics-host-2", fmt.Sprintf("bolt://127.0.0.1:%d", secondListener.Addr().(*net.TCPAddr).Port))
	if err != nil {
		t.Fatal(err)
	}
	if err := sourceManager.EnableServer(secondID, nil); err != nil {
		t.Fatal(err)
	}
	secondTargetIndexes, err := secondRemoteManager.QueryParams("analytics", `SHOW CONSTRAINTS YIELD name RETURN name`, nil)
	if err != nil || containsResultValue(secondTargetIndexes.Rows, "moved_node_value_unique") {
		t.Fatalf("second target was not empty before migration: %#v, err=%v", secondTargetIndexes, err)
	}
	if err := sourceManager.SetAccess("analytics", true); err != nil {
		t.Fatalf("set allocated primary READ ONLY before migration: %v", err)
	}
	if _, err := remoteManager.QueryParams("analytics", `CREATE (:MustStayReadOnly)`, nil); err == nil || !strings.Contains(strings.ToLower(err.Error()), "read-only") {
		t.Fatalf("read-only allocated primary accepted a write before migration: %v", err)
	}
	if err := sourceManager.SetAccess("analytics", false); err != nil {
		t.Fatalf("restore remote primary READ WRITE before migration: %v", err)
	}
	if _, err := remoteManager.QueryParams("analytics", `CREATE (n:TemporaryWriteCheck) DELETE n`, nil); err != nil {
		t.Fatalf("remote primary rejected writes after restoring READ WRITE: %v", err)
	}
	if err := sourceManager.SetAccess("analytics", true); err != nil {
		t.Fatalf("restore remote primary READ ONLY for migration: %v", err)
	}
	movePreview, err := sourceManager.DeallocateDatabaseFromServer(serverID, "analytics", true)
	if err != nil || movePreview.RowCount() != 1 || movePreview.Rows[0][3] != "analytics-host-2" {
		t.Fatalf("remote-to-remote target selection = %#v, err=%v", movePreview, err)
	}
	if _, err := sourceManager.DeallocateDatabaseFromServer(serverID, "analytics", false); err != nil {
		t.Fatalf("move allocated database between remote Bolt servers: %v", err)
	}
	transferred, err := secondRemoteManager.QueryParams("analytics", `MATCH (n:AllocatedRemote) RETURN n.value ORDER BY n.value`, nil)
	if err != nil || !reflect.DeepEqual(transferred.Rows, [][]any{{int64(41)}, {int64(42)}, {int64(43)}}) {
		t.Fatalf("remote-to-remote move omitted live data: %#v, err=%v", transferred, err)
	}
	secondPrimary, err := secondRemoteManager.Get("analytics")
	if err != nil || !secondPrimary.ReadOnly() {
		t.Fatalf("remote-to-remote move did not preserve logical READ ONLY mode: database=%v, err=%v", secondPrimary != nil && secondPrimary.ReadOnly(), err)
	}
	if _, err := secondRemoteManager.QueryParams("analytics", `CREATE (:MustStayReadOnly)`, nil); err == nil || !strings.Contains(strings.ToLower(err.Error()), "read-only") {
		t.Fatalf("new remote primary accepted a write despite preserved READ ONLY mode: %v", err)
	}
	transferredSchema, err := secondRemoteManager.QueryParams("analytics", `SHOW CONSTRAINTS YIELD name RETURN name`, nil)
	if err != nil || !containsResultValue(transferredSchema.Rows, "moved_node_value_unique") {
		t.Fatalf("remote-to-remote move omitted schema: %#v, err=%v", transferredSchema, err)
	}
	oldRemoteRows, err := remoteManager.QueryParams("analytics", `MATCH (n) RETURN count(n)`, nil)
	if err != nil || oldRemoteRows.Rows[0][0] != int64(0) {
		t.Fatalf("remote-to-remote move left a stale source graph: %#v, err=%v", oldRemoteRows, err)
	}
	oldRemoteDatabase, err := remoteManager.Get("analytics")
	if err != nil || !oldRemoteDatabase.ReadOnly() {
		t.Fatalf("remote-to-remote move did not fence the old source: database=%v, err=%v", oldRemoteDatabase, err)
	}
	if _, err := oldRemoteDatabase.Query(`CREATE (:StaleRemotePrimaryWrite)`); err == nil || !strings.Contains(strings.ToLower(err.Error()), "read-only") {
		t.Fatalf("write through the former remote primary = %v, want read-only rejection", err)
	}
	if _, err := sourceManager.DeallocateDatabaseFromServers([]string{serverID, secondID}, "analytics", false); err != nil {
		t.Fatalf("move allocated database back from remote Bolt server: %v", err)
	}
	localRestored, err := sourceManager.QueryParams("analytics", `MATCH (n:AllocatedRemote) RETURN n.value ORDER BY n.value`, nil)
	if err != nil || !reflect.DeepEqual(localRestored.Rows, [][]any{{int64(41)}, {int64(42)}, {int64(43)}}) {
		t.Fatalf("remote-to-local move omitted live data: %#v, err=%v", localRestored, err)
	}
	restoredDatabase, err := sourceManager.Get("analytics")
	if err != nil || len(restoredDatabase.GraphSnapshot().AllVectors()) != 2 {
		t.Fatalf("remote-to-local move omitted vector properties: database=%v, err=%v", restoredDatabase, err)
	}
	if !restoredDatabase.ReadOnly() {
		t.Fatal("remote-to-local move did not preserve logical READ ONLY mode")
	}
	if _, err := restoredDatabase.Query(`CREATE (:MustStayReadOnly)`); err == nil || !strings.Contains(strings.ToLower(err.Error()), "read-only") {
		t.Fatalf("restored local primary accepted a write despite preserved READ ONLY mode: %v", err)
	}
	if err := sourceManager.SetAccess("analytics", false); err != nil {
		t.Fatalf("restore local primary READ WRITE: %v", err)
	}
	if _, err := restoredDatabase.Query(`CREATE (:WritableAgain)`); err != nil {
		t.Fatalf("local primary rejected writes after restoring READ WRITE: %v", err)
	}
	secondRemoteRows, err := secondRemoteManager.QueryParams("analytics", `MATCH (n) RETURN count(n)`, nil)
	if err != nil || secondRemoteRows.Rows[0][0] != int64(0) {
		t.Fatalf("remote-to-local move left a stale source graph: %#v, err=%v", secondRemoteRows, err)
	}
	secondRemoteDatabase, err := secondRemoteManager.Get("analytics")
	if err != nil || !secondRemoteDatabase.ReadOnly() {
		t.Fatalf("remote-to-local move did not fence the old source: database=%v, err=%v", secondRemoteDatabase, err)
	}
}

func containsResultValue(rows [][]any, want any) bool {
	for _, row := range rows {
		if len(row) == 1 && reflect.DeepEqual(row[0], want) {
			return true
		}
	}
	return false
}

func TestBoltDatabaseLifecycleCommands(t *testing.T) {
	m, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	srv := NewServerWithManager(m, "graphdb 1.0")
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go srv.Serve(ln)
	defer ln.Close()
	drv := newDriver(t, fmt.Sprintf("bolt://127.0.0.1:%d", ln.Addr().(*net.TCPAddr).Port))
	defer drv.Close()
	sess := drv.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	if _, err := sess.Run("CREATE DATABASE reporting WAIT", nil); err != nil {
		sess.Close()
		t.Fatal(err)
	}
	if _, err := sess.Run("CREATE COMPOSITE DATABASE reporting_views WAIT 1", nil); err != nil {
		sess.Close()
		t.Fatal(err)
	}
	if _, err := sess.Run("DROP COMPOSITE DATABASE reporting_views NOWAIT", nil); err != nil {
		sess.Close()
		t.Fatal(err)
	}
	if _, err := sess.Run("CREATE ALIAS reports FOR DATABASE reporting", nil); err != nil {
		sess.Close()
		t.Fatal(err)
	}
	aliasSession := drv.NewSession(neo4j.SessionConfig{DatabaseName: "reports"})
	aliasResult, err := aliasSession.Run("RETURN 7 AS value", nil)
	if err != nil {
		aliasSession.Close()
		sess.Close()
		t.Fatal(err)
	}
	aliasRecords, err := aliasResult.Collect()
	aliasSession.Close()
	if err != nil || len(aliasRecords) != 1 || col(t, aliasRecords[0], "value") != int64(7) {
		sess.Close()
		t.Fatalf("alias routing result = %#v, err=%v", aliasRecords, err)
	}
	for _, query := range []string{
		`STOP DATABASE reporting WAIT 1 SECOND`,
		`START DATABASE reporting WAIT`,
		`STOP DATABASE reporting NOWAIT`,
		`START DATABASE reporting WAIT 0`,
		`STOP DATABASE reporting WAIT 0 SECONDS`,
		`START DATABASE reporting NOWAIT`,
	} {
		result, runErr := sess.Run(query, nil)
		if runErr == nil {
			_, runErr = result.Consume()
		}
		if runErr != nil {
			sess.Close()
			t.Fatalf("Bolt database lifecycle %s: %v", query, runErr)
		}
	}
	deadline := time.Now().Add(2 * time.Second)
	var lifecycleErr error
	for time.Now().Before(deadline) {
		lifecycleSession := drv.NewSession(neo4j.SessionConfig{DatabaseName: "reporting"})
		lifecycleProbe, runErr := lifecycleSession.Run(`RETURN 1 AS value`, nil)
		if runErr == nil {
			_, runErr = lifecycleProbe.Consume()
		}
		_ = lifecycleSession.Close()
		if runErr == nil {
			lifecycleErr = nil
			break
		}
		lifecycleErr = runErr
		time.Sleep(5 * time.Millisecond)
	}
	if lifecycleErr != nil {
		sess.Close()
		t.Fatalf("database did not return online after START ... NOWAIT: %v", lifecycleErr)
	}
	for _, query := range []string{
		`ALTER DATABASE reporting SET DEFAULT LANGUAGE CYPHER 25 WAIT 1`,
		`CREATE OR REPLACE DATABASE reporting SET DEFAULT LANGUAGE CYPHER 25 OPTIONS {txLogEnrichment: "FULL"} WAIT`,
	} {
		result, runErr := sess.Run(query, nil)
		if runErr == nil {
			_, runErr = result.Consume()
		}
		if runErr != nil {
			sess.Close()
			t.Fatalf("Bolt %s: %v", query, runErr)
		}
	}
	oldGeneration := drv.NewSession(neo4j.SessionConfig{DatabaseName: "reporting"})
	oldResult, err := oldGeneration.Run(`CREATE (:OldGeneration)`, nil)
	if err == nil {
		_, err = oldResult.Consume()
	}
	_ = oldGeneration.Close()
	if err != nil {
		sess.Close()
		t.Fatalf("seed database before replacement over Bolt: %v", err)
	}
	replacementResult, err := sess.Run(`CREATE OR REPLACE DATABASE reporting SET DEFAULT LANGUAGE CYPHER 25 OPTIONS {txLogEnrichment: "DIFF"} WAIT`, nil)
	if err == nil {
		_, err = replacementResult.Consume()
	}
	if err != nil {
		sess.Close()
		t.Fatalf("replace database over Bolt: %v", err)
	}
	newGeneration := drv.NewSession(neo4j.SessionConfig{DatabaseName: "reporting"})
	probe, err := newGeneration.Run(`LET marker = 25 RETURN marker`, nil)
	if err != nil {
		_ = newGeneration.Close()
		sess.Close()
		t.Fatalf("Cypher 25 default after Bolt replacement: %v", err)
	}
	probeRecords, err := probe.Collect()
	if err != nil || len(probeRecords) != 1 || col(t, probeRecords[0], "marker") != int64(25) {
		_ = newGeneration.Close()
		sess.Close()
		t.Fatalf("Cypher 25 result after Bolt replacement: %#v, err=%v", probeRecords, err)
	}
	probe, err = newGeneration.Run(`MATCH (n:OldGeneration) RETURN count(n) AS count`, nil)
	if err != nil {
		_ = newGeneration.Close()
		sess.Close()
		t.Fatal(err)
	}
	probeRecords, err = probe.Collect()
	_ = newGeneration.Close()
	if err != nil || len(probeRecords) != 1 || col(t, probeRecords[0], "count") != int64(0) {
		sess.Close()
		t.Fatalf("old graph remained after Bolt replacement: %#v, err=%v", probeRecords, err)
	}
	rows, err := sess.Run("SHOW DATABASES", nil)
	if err != nil {
		sess.Close()
		t.Fatal(err)
	}
	records, err := rows.Collect()
	if err != nil || len(records) != 2 {
		sess.Close()
		t.Fatalf("SHOW DATABASES = %#v, err=%v", records, err)
	}
	if _, err := sess.Run("ALTER DATABASE reporting SET ACCESS READ ONLY WAIT 1 SECOND", nil); err != nil {
		sess.Close()
		t.Fatal(err)
	}
	readOnlySession := drv.NewSession(neo4j.SessionConfig{DatabaseName: "reporting"})
	readOnlyResult, err := readOnlySession.Run("CREATE (:Blocked)", nil)
	if err == nil {
		_, err = readOnlyResult.Consume()
	}
	readOnlySession.Close()
	if err == nil || !strings.Contains(err.Error(), "read-only") {
		sess.Close()
		t.Fatalf("read-only database accepted a write: %v", err)
	}
	if _, err := sess.Run("ALTER DATABASE reporting SET ACCESS READ WRITE NOWAIT", nil); err != nil {
		sess.Close()
		t.Fatal(err)
	}
	// A failed Bolt RUN leaves that physical session in a failed state until
	// RESET; use a fresh driver here to verify the next connection's routing.
	rwDrv := newDriver(t, fmt.Sprintf("bolt://127.0.0.1:%d", ln.Addr().(*net.TCPAddr).Port))
	defer rwDrv.Close()
	readWriteSession := rwDrv.NewSession(neo4j.SessionConfig{DatabaseName: "reporting"})
	if _, err := readWriteSession.Run("CREATE (:Allowed)", nil); err != nil {
		readWriteSession.Close()
		sess.Close()
		t.Fatalf("read-write database rejected a write: %v", err)
	}
	readWriteSession.Close()
	if _, err := sess.Run("DROP DATABASE reporting WAIT 1", nil); err != nil {
		sess.Close()
		t.Fatal(err)
	}
	sess.Close()
	missing := drv.NewSession(neo4j.SessionConfig{DatabaseName: "reporting"})
	res, err := missing.Run("RETURN 1", nil)
	if err == nil {
		_, err = res.Consume()
	}
	missing.Close()
	if err == nil {
		t.Fatal("dropped database remained routable")
	}
}

func TestBoltSetDefaultDatabaseProcedureOverWire(t *testing.T) {
	manager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go NewServerWithManager(manager, "graphdb 1.0").Serve(listener)
	defer listener.Close()
	driver := newDriver(t, fmt.Sprintf("bolt://127.0.0.1:%d", listener.Addr().(*net.TCPAddr).Port))
	defer driver.Close()
	system := driver.NewSession(neo4j.SessionConfig{DatabaseName: "system"})
	defer system.Close()
	created, err := system.Run(`CREATE DATABASE analytics WAIT`, nil)
	if err != nil {
		t.Fatalf("Bolt CREATE DATABASE: %v", err)
	}
	if _, err := created.Consume(); err != nil {
		t.Fatal(err)
	}
	analytics := driver.NewSession(neo4j.SessionConfig{DatabaseName: "analytics"})
	seed, err := analytics.Run(`CREATE (:DefaultRoute {name: 'analytics-only'})`, nil)
	if err != nil {
		analytics.Close()
		t.Fatalf("seed target default database: %v", err)
	}
	if _, err := seed.Consume(); err != nil {
		analytics.Close()
		t.Fatal(err)
	}
	if err := analytics.Close(); err != nil {
		t.Fatal(err)
	}
	stopped, err := system.Run(`STOP DATABASE gql WAIT`, nil)
	if err != nil {
		t.Fatalf("Bolt STOP DATABASE: %v", err)
	}
	if _, err := stopped.Consume(); err != nil {
		t.Fatal(err)
	}
	result, err := system.Run(`CALL dbms.setDefaultDatabase($name) YIELD result RETURN result`, map[string]any{"name": "analytics"})
	if err != nil {
		t.Fatalf("Bolt RUN setDefaultDatabase: %v", err)
	}
	records, err := result.Collect()
	if err != nil || len(records) != 1 || !strings.Contains(col(t, records[0], "result").(string), "analytics") {
		t.Fatalf("Bolt setDefaultDatabase result=%#v err=%v", records, err)
	}
	show, err := system.Run(`SHOW DEFAULT DATABASE YIELD name RETURN name`, nil)
	if err != nil {
		t.Fatal(err)
	}
	showRecords, err := show.Collect()
	if err != nil || len(showRecords) != 1 || col(t, showRecords[0], "name") != "analytics" {
		t.Fatalf("Bolt SHOW DEFAULT DATABASE result=%#v err=%v", showRecords, err)
	}
	defaultSession := driver.NewSession(neo4j.SessionConfig{})
	defer defaultSession.Close()
	probe, err := defaultSession.Run(`MATCH (n:DefaultRoute) RETURN n.name AS name`, nil)
	if err != nil {
		t.Fatalf("Bolt omitted database selection did not route to new default: %v", err)
	}
	probeRecords, err := probe.Collect()
	if err != nil || len(probeRecords) != 1 || col(t, probeRecords[0], "name") != "analytics-only" {
		t.Fatalf("default-routed Bolt query=%#v err=%v", probeRecords, err)
	}
}

func TestBoltDefaultNowaitLifecycleFailureAppearsInShowDatabases(t *testing.T) {
	manager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	server := NewServerWithManager(manager, "graphdb test")
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go server.Serve(listener)
	defer listener.Close()
	driver := newDriver(t, fmt.Sprintf("bolt://127.0.0.1:%d", listener.Addr().(*net.TCPAddr).Port))
	defer driver.Close()
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer session.Close()
	create, err := session.Run("CREATE DATABASE gql", nil)
	if err != nil {
		t.Fatalf("default-NOWAIT CREATE DATABASE returned before reporting async error: %v", err)
	}
	if _, err := create.Consume(); err != nil {
		t.Fatalf("consume default-NOWAIT CREATE DATABASE: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	var lifecycleMessage string
	for time.Now().Before(deadline) {
		result, runErr := session.Run(`SHOW DATABASES YIELD name, currentStatus, statusMessage WHERE name = 'gql' RETURN currentStatus, statusMessage`, nil)
		if runErr != nil {
			t.Fatal(runErr)
		}
		records, collectErr := result.Collect()
		if collectErr != nil {
			t.Fatal(collectErr)
		}
		if len(records) == 1 {
			current, _ := records[0].Values[0].(string)
			lifecycleMessage, _ = records[0].Values[1].(string)
			if current == "failed" && strings.Contains(lifecycleMessage, "already exists") {
				return
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("SHOW DATABASES did not expose the asynchronous CREATE failure; last statusMessage=%q", lifecycleMessage)
}

func TestBoltDatabaseAccessPrivilegeAcceptsDatabaseAndDBMSScope(t *testing.T) {
	m, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	srv := NewServerWithManagerUsers(m, "graphdb 1.0", map[string]User{
		"admin":    {Password: "admin-pass", Roles: []string{"admin"}},
		"operator": {Password: "operator-pass", Roles: []string{"access_manager"}},
	})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go srv.Serve(ln)
	defer ln.Close()
	uri := fmt.Sprintf("bolt://127.0.0.1:%d", ln.Addr().(*net.TCPAddr).Port)
	adminDriver, err := neo4j.NewDriver(uri, neo4j.BasicAuth("admin", "admin-pass", ""))
	if err != nil {
		t.Fatal(err)
	}
	defer adminDriver.Close()
	admin := adminDriver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer admin.Close()
	for _, query := range []string{
		"CREATE DATABASE reporting",
		"CREATE DATABASE secret",
		"CREATE ROLE access_manager",
		"GRANT SET DATABASE ACCESS ON DATABASE reporting TO access_manager",
		"GRANT ACCESS ON DATABASE reporting TO access_manager",
		"GRANT SHOW DATABASE ON DBMS TO access_manager",
	} {
		if _, err := admin.Run(query, nil); err != nil {
			t.Fatalf("admin %q: %v", query, err)
		}
	}
	operatorDriver, err := neo4j.NewDriver(uri, neo4j.BasicAuth("operator", "operator-pass", ""))
	if err != nil {
		t.Fatal(err)
	}
	defer operatorDriver.Close()
	operator := operatorDriver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	visible, err := operator.Run("SHOW DATABASES YIELD name ORDER BY name", nil)
	if err != nil {
		operator.Close()
		t.Fatalf("SHOW DATABASES with scoped ACCESS grant rejected over Bolt: %v", err)
	}
	visibleRecords, err := visible.Collect()
	if err != nil {
		operator.Close()
		t.Fatalf("consume scoped SHOW DATABASES over Bolt: %v", err)
	}
	var visibleNames []string
	for _, record := range visibleRecords {
		visibleNames = append(visibleNames, record.Values[0].(string))
	}
	if want := []string{"gql", "reporting"}; !reflect.DeepEqual(visibleNames, want) {
		operator.Close()
		t.Fatalf("SHOW DATABASES visible names = %v, want only %v (hide secret)", visibleNames, want)
	}
	if _, err := admin.Run("GRANT SET DATABASE DEFAULT LANGUAGE ON DBMS TO access_manager", nil); err != nil {
		operator.Close()
		t.Fatalf("grant DBMS SET DATABASE DEFAULT LANGUAGE: %v", err)
	}
	visible, err = operator.Run("SHOW DATABASES YIELD name ORDER BY name", nil)
	if err != nil {
		operator.Close()
		t.Fatalf("SHOW DATABASES with DBMS SET DATABASE DEFAULT LANGUAGE grant: %v", err)
	}
	visibleRecords, err = visible.Collect()
	if err != nil {
		operator.Close()
		t.Fatalf("consume SHOW DATABASES after SET DATABASE DEFAULT LANGUAGE grant: %v", err)
	}
	visibleNames = visibleNames[:0]
	for _, record := range visibleRecords {
		visibleNames = append(visibleNames, record.Values[0].(string))
	}
	if want := []string{"gql", "reporting", "secret"}; !reflect.DeepEqual(visibleNames, want) {
		operator.Close()
		t.Fatalf("SHOW DATABASES visibility after DBMS SET DATABASE DEFAULT LANGUAGE grant = %v, want %v", visibleNames, want)
	}
	if result, err := operator.Run("ALTER DATABASE secret SET DEFAULT LANGUAGE CYPHER 25", nil); err != nil {
		operator.Close()
		t.Fatalf("DBMS SET DATABASE DEFAULT LANGUAGE grant was rejected: %v", err)
	} else if _, err := result.Consume(); err != nil {
		operator.Close()
		t.Fatalf("consume DBMS SET DATABASE DEFAULT LANGUAGE result: %v", err)
	}
	noDataAccess, err := operator.Run("USE secret RETURN 1", nil)
	if err == nil {
		_, err = noDataAccess.Consume()
	}
	if neoErr, ok := err.(*neo4j.Neo4jError); !ok || neoErr.Code != "Neo.ClientError.Security.Forbidden" {
		operator.Close()
		t.Fatalf("SET DATABASE DEFAULT LANGUAGE visibility grant incorrectly granted data ACCESS: %v", err)
	}
	if _, err := admin.Run("DENY SET DATABASE DEFAULT LANGUAGE ON DATABASE secret TO access_manager", nil); err != nil {
		operator.Close()
		t.Fatalf("deny target-scoped SET DATABASE DEFAULT LANGUAGE: %v", err)
	}
	deniedLanguageChange, err := operator.Run("ALTER DATABASE secret SET DEFAULT LANGUAGE CYPHER 5", nil)
	if err == nil {
		_, err = deniedLanguageChange.Consume()
	}
	if neoErr, ok := err.(*neo4j.Neo4jError); !ok || neoErr.Code != "Neo.ClientError.Security.Forbidden" {
		operator.Close()
		t.Fatalf("target-scoped DENY did not override DBMS SET DATABASE DEFAULT LANGUAGE: %v", err)
	}
	for _, query := range []string{
		"REVOKE GRANT SET DATABASE DEFAULT LANGUAGE ON DBMS FROM access_manager",
		"GRANT CREATE DATABASE ON DBMS TO access_manager",
		"DENY SET DATABASE DEFAULT LANGUAGE ON DBMS TO access_manager",
	} {
		if _, err := admin.Run(query, nil); err != nil {
			operator.Close()
			t.Fatalf("admin %q: %v", query, err)
		}
	}
	visible, err = operator.Run("SHOW DATABASES YIELD name ORDER BY name", nil)
	if err != nil {
		operator.Close()
		t.Fatalf("SHOW DATABASES after unrelated DBMS DENY: %v", err)
	}
	visibleRecords, err = visible.Collect()
	if err != nil {
		operator.Close()
		t.Fatalf("consume SHOW DATABASES after unrelated DBMS DENY: %v", err)
	}
	visibleNames = visibleNames[:0]
	for _, record := range visibleRecords {
		visibleNames = append(visibleNames, record.Values[0].(string))
	}
	if want := []string{"gql", "reporting", "secret"}; !reflect.DeepEqual(visibleNames, want) {
		operator.Close()
		t.Fatalf("unrelated DBMS DENY hid metadata despite CREATE DATABASE grant: got %v, want %v", visibleNames, want)
	}
	if result, err := operator.Run("ALTER DATABASE reporting SET ACCESS READ ONLY", nil); err != nil {
		operator.Close()
		t.Fatalf("database-scoped SET DATABASE ACCESS grant was rejected: %v", err)
	} else if _, err := result.Consume(); err != nil {
		operator.Close()
		t.Fatalf("database-scoped SET DATABASE ACCESS result: %v", err)
	}
	operator.Close()
	for _, query := range []string{
		"ALTER DATABASE reporting SET ACCESS READ WRITE",
		"GRANT SET DATABASE ACCESS ON DBMS TO access_manager",
		"DENY SET DATABASE ACCESS ON DATABASE reporting TO access_manager",
	} {
		if _, err := admin.Run(query, nil); err != nil {
			t.Fatalf("admin %q: %v", query, err)
		}
	}
	deniedSession := operatorDriver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	deniedResult, err := deniedSession.Run("ALTER DATABASE reporting SET ACCESS READ ONLY", nil)
	if err == nil {
		_, err = deniedResult.Consume()
	}
	deniedSession.Close()
	if neoErr, ok := err.(*neo4j.Neo4jError); !ok || neoErr.Code != "Neo.ClientError.Security.Forbidden" {
		t.Fatalf("database DENY overrode neither database nor DBMS grant: %v", err)
	}
	for _, query := range []string{"STOP DATABASE reporting WAIT", "STOP DATABASE secret WAIT"} {
		if _, err := admin.Run(query, nil); err != nil {
			t.Fatalf("prepare scoped lifecycle check with %q: %v", query, err)
		}
	}
	lifecycleSession := operatorDriver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer lifecycleSession.Close()
	startResult, err := lifecycleSession.Run("START DATABASE reporting WAIT", nil)
	if err == nil {
		_, err = startResult.Consume()
	}
	if neoErr, ok := err.(*neo4j.Neo4jError); !ok || neoErr.Code != "Neo.ClientError.Security.Forbidden" {
		t.Fatalf("START DATABASE without target-scoped START grant error = %v, want Security.Forbidden", err)
	}
	if _, err := admin.Run("GRANT START ON DATABASE reporting TO access_manager", nil); err != nil {
		t.Fatalf("grant target-scoped START: %v", err)
	}
	if result, err := lifecycleSession.Run("START DATABASE reporting WAIT", nil); err != nil {
		t.Fatalf("START DATABASE with target-scoped START grant: %v", err)
	} else if _, err := result.Consume(); err != nil {
		t.Fatalf("consume target-scoped START: %v", err)
	}
	startSecret, err := lifecycleSession.Run("START DATABASE secret WAIT", nil)
	if err == nil {
		_, err = startSecret.Consume()
	}
	if neoErr, ok := err.(*neo4j.Neo4jError); !ok || neoErr.Code != "Neo.ClientError.Security.Forbidden" {
		t.Fatalf("START DATABASE grant leaked to another database: %v", err)
	}
	status, err := admin.Run("SHOW DATABASES YIELD name, currentStatus WHERE name IN ['reporting', 'secret'] RETURN name, currentStatus ORDER BY name", nil)
	if err != nil {
		t.Fatalf("inspect scoped START result: %v", err)
	}
	statusRows, err := status.Collect()
	if err != nil || len(statusRows) != 2 || statusRows[0].Values[1] != "online" || statusRows[1].Values[1] != "offline" {
		t.Fatalf("scoped START changed unexpected databases: rows=%#v err=%v", statusRows, err)
	}
	if _, err := admin.Run("STOP DATABASE reporting WAIT", nil); err != nil {
		t.Fatalf("prepare target-scoped STOP check: %v", err)
	}
	stopSecret, err := lifecycleSession.Run("STOP DATABASE secret WAIT", nil)
	if err == nil {
		_, err = stopSecret.Consume()
	}
	if neoErr, ok := err.(*neo4j.Neo4jError); !ok || neoErr.Code != "Neo.ClientError.Security.Forbidden" {
		t.Fatalf("STOP DATABASE without target-scoped STOP grant error = %v, want Security.Forbidden", err)
	}
	if _, err := admin.Run("GRANT STOP ON DATABASE reporting TO access_manager", nil); err != nil {
		t.Fatalf("grant target-scoped STOP: %v", err)
	}
	if result, err := lifecycleSession.Run("STOP DATABASE reporting WAIT", nil); err != nil {
		t.Fatalf("STOP DATABASE with target-scoped STOP grant: %v", err)
	} else if _, err := result.Consume(); err != nil {
		t.Fatalf("consume target-scoped STOP: %v", err)
	}
}

func TestBoltTopologyDDLPrivilegesEnforceExactActionsAndDeny(t *testing.T) {
	manager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	server := NewServerWithManagerUsers(manager, "topology-privilege-test", map[string]User{
		"admin":    {Password: "admin-pass", Roles: []string{"admin"}},
		"operator": {Password: "operator-pass", Roles: []string{"topology_operator"}},
	})
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go server.Serve(listener)
	defer listener.Close()
	uri := fmt.Sprintf("bolt://127.0.0.1:%d", listener.Addr().(*net.TCPAddr).Port)
	open := func(username, password string) neo4j.Session {
		t.Helper()
		driver, err := neo4j.NewDriver(uri, neo4j.BasicAuth(username, password, ""))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = driver.Close() })
		return driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	}
	admin := open("admin", "admin-pass")
	operator := open("operator", "operator-pass")
	defer admin.Close()
	defer operator.Close()
	run := func(session neo4j.Session, query string) error {
		t.Helper()
		result, err := session.Run(query, nil)
		if err != nil {
			return err
		}
		_, err = result.Consume()
		return err
	}
	denied := func(query string) {
		t.Helper()
		err := run(operator, query)
		neoErr, ok := err.(*neo4j.Neo4jError)
		if !ok || neoErr.Code != "Neo.ClientError.Security.Forbidden" {
			t.Fatalf("operator query %q error = %v, want Security.Forbidden", query, err)
		}
	}
	const role = "topology_operator"
	const worker = "privilege-worker"
	if err := run(admin, "CREATE ROLE "+role); err != nil {
		t.Fatalf("create topology role: %v", err)
	}
	create := "CREATE SERVER '" + worker + "' ADDRESS 'bolt://127.0.0.1:1'"
	denied(create)
	if err := run(admin, "GRANT SERVER MANAGEMENT ON DBMS TO "+role); err != nil {
		t.Fatalf("grant SERVER MANAGEMENT: %v", err)
	}
	if err := run(admin, "DENY CREATE SERVER ON DBMS TO "+role); err != nil {
		t.Fatalf("deny CREATE SERVER: %v", err)
	}
	denied(create)
	if err := run(admin, "REVOKE DENY CREATE SERVER ON DBMS FROM "+role); err != nil {
		t.Fatalf("revoke CREATE SERVER denial: %v", err)
	}
	if err := run(operator, create); err != nil {
		t.Fatalf("CREATE SERVER with SERVER MANAGEMENT after DENY revocation: %v", err)
	}
	if err := run(admin, "ENABLE SERVER '"+worker+"'"); err != nil {
		t.Fatalf("enable server for ALTER SERVER test: %v", err)
	}
	alter := "ALTER SERVER '" + worker + "' SET OPTIONS {modeConstraint: 'PRIMARY'}"
	// Aggregate server-management privilege authorizes the concrete operation;
	// a denial attached to the exact action must still override it.
	if err := run(admin, "DENY ALTER SERVER ON DBMS TO "+role); err != nil {
		t.Fatalf("deny ALTER SERVER: %v", err)
	}
	denied(alter)
	if err := run(admin, "REVOKE DENY ALTER SERVER ON DBMS FROM "+role); err != nil {
		t.Fatalf("revoke ALTER SERVER denial: %v", err)
	}
	if err := run(operator, alter); err != nil {
		t.Fatalf("ALTER SERVER with SERVER MANAGEMENT: %v", err)
	}
	rename := "RENAME SERVER '" + worker + "' TO '" + worker + "-renamed'"
	if err := run(admin, "REVOKE GRANT SERVER MANAGEMENT ON DBMS FROM "+role); err != nil {
		t.Fatalf("revoke SERVER MANAGEMENT: %v", err)
	}
	denied(rename)
	if err := run(admin, "GRANT RENAME SERVER ON DBMS TO "+role); err != nil {
		t.Fatalf("grant RENAME SERVER: %v", err)
	}
	if err := run(operator, rename); err != nil {
		t.Fatalf("RENAME SERVER with exact privilege: %v", err)
	}
	drop := "DROP SERVER '" + worker + "-renamed'"
	denied(drop)
	if err := run(admin, "GRANT DROP SERVER ON DBMS TO "+role); err != nil {
		t.Fatalf("grant DROP SERVER: %v", err)
	}
	deallocate := "DEALLOCATE DATABASES FROM SERVERS '" + worker + "-renamed'"
	denied(deallocate)
	if err := run(admin, "GRANT DEALLOCATE DATABASE ON DBMS TO "+role); err != nil {
		t.Fatalf("grant DEALLOCATE DATABASE: %v", err)
	}
	if err := run(operator, deallocate); err != nil {
		t.Fatalf("DEALLOCATE DATABASE with exact privilege: %v", err)
	}
	if err := run(operator, drop); err != nil {
		t.Fatalf("DROP SERVER with exact privilege: %v", err)
	}
}

func TestBoltOIDCClaimAuthRuleAppliesRolesPerTransaction(t *testing.T) {
	database, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	server := NewServerWithUsers(database, "gql", map[string]User{
		"admin": {Password: "admin-secret", Roles: []string{"admin"}},
		"alice": {Password: "alice-secret", OIDCClaims: map[string]any{"department": "finance"}},
		"bob":   {Password: "bob-secret", OIDCClaims: map[string]any{"department": "sales"}},
	})
	server.oidcProviders = map[string]configuredOIDCProvider{"oidc": {issuer: "https://issuer.invalid", clientID: "grafqlite"}}
	if err := server.ConfigureABACAuthorizationProviders("oidc"); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go server.Serve(listener)
	defer listener.Close()
	uri := fmt.Sprintf("bolt://127.0.0.1:%d", listener.Addr().(*net.TCPAddr).Port)
	open := func(username, password string) neo4j.Driver {
		t.Helper()
		driver, err := neo4j.NewDriver(uri, neo4j.BasicAuth(username, password, ""))
		if err != nil {
			t.Fatalf("open %s Bolt driver: %v", username, err)
		}
		if err := driver.VerifyConnectivity(); err != nil {
			driver.Close()
			t.Fatalf("connect %s Bolt driver: %v", username, err)
		}
		return driver
	}
	adminDriver, aliceDriver, bobDriver := open("admin", "admin-secret"), open("alice", "alice-secret"), open("bob", "bob-secret")
	defer adminDriver.Close()
	defer aliceDriver.Close()
	defer bobDriver.Close()
	admin := adminDriver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer admin.Close()
	alice := aliceDriver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer alice.Close()
	bob := bobDriver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer bob.Close()
	for _, query := range []string{
		`CREATE (:ClaimProtected {value: 42})`,
		`CREATE AUTH RULE finance SET CONDITION abac.oidc.user_attribute('department') = 'finance'`,
		`GRANT ROLE reader TO AUTH RULE finance`,
	} {
		result, err := admin.Run(query, nil)
		if err != nil {
			t.Fatalf("admin query %q: %v", query, err)
		}
		if _, err := result.Consume(); err != nil {
			t.Fatalf("consume admin query %q: %v", query, err)
		}
	}
	result, err := alice.Run(`MATCH (n:ClaimProtected) RETURN n.value AS value`, nil)
	if err != nil {
		t.Fatalf("finance claim did not authorize the next Bolt transaction: %v", err)
	}
	if record, err := result.Single(); err != nil || record.Values[0] != int64(42) {
		t.Fatalf("finance claim query result = %#v, err=%v", record, err)
	}
	result, err = bob.Run(`MATCH (n:ClaimProtected) RETURN n.value AS value`, nil)
	if err == nil {
		_, err = result.Consume()
	}
	if neoErr, ok := err.(*neo4j.Neo4jError); !ok || neoErr.Code != "Neo.ClientError.Security.Forbidden" {
		t.Fatalf("non-finance claim authorization error = %v, want Security.Forbidden", err)
	}
}

func TestBoltSetDatabaseDefaultLanguageAuthorizationAndExecution(t *testing.T) {
	m, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	srv := NewServerWithManagerUsers(m, "graphdb 1.0", map[string]User{
		"admin":    {Password: "admin-pass", Roles: []string{"admin"}},
		"operator": {Password: "operator-pass", Roles: []string{"reader", "language_manager", "database_modifier"}},
		"observer": {Password: "observer-pass", Roles: []string{"reader"}},
	})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go srv.Serve(ln)
	defer ln.Close()
	uri := fmt.Sprintf("bolt://127.0.0.1:%d", ln.Addr().(*net.TCPAddr).Port)
	adminDriver, err := neo4j.NewDriver(uri, neo4j.BasicAuth("admin", "admin-pass", ""))
	if err != nil {
		t.Fatal(err)
	}
	defer adminDriver.Close()
	admin := adminDriver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer admin.Close()
	createWithOptions, err := admin.Run(`CREATE DATABASE cdc_create_options SET TOPOLOGY 1 PRIMARY 0 SECONDARIES OPTIONS {txLogEnrichment: "DIFF"} WAIT`, nil)
	if err != nil {
		t.Fatalf("CREATE DATABASE with txLogEnrichment option: %v", err)
	}
	if _, err := createWithOptions.Consume(); err != nil {
		t.Fatalf("consume CREATE DATABASE with options: %v", err)
	}
	createdOptions, err := admin.Run(`SHOW DATABASES YIELD name, options WHERE name = 'cdc_create_options' RETURN options`, nil)
	if err != nil {
		t.Fatalf("SHOW DATABASES after CREATE OPTIONS: %v", err)
	}
	createdRecords, err := createdOptions.Collect()
	if err != nil || len(createdRecords) != 1 {
		t.Fatalf("created database options = %#v, err=%v", createdRecords, err)
	}
	if options, ok := col(t, createdRecords[0], "options").(map[string]any); !ok || options["txLogEnrichment"] != "DIFF" {
		t.Fatalf("CREATE DATABASE options not applied: %#v", col(t, createdRecords[0], "options"))
	}
	dropCreated, err := admin.Run(`DROP DATABASE cdc_create_options WAIT`, nil)
	if err != nil {
		t.Fatalf("DROP DATABASE created with options: %v", err)
	}
	if _, err := dropCreated.Consume(); err != nil {
		t.Fatalf("consume DROP DATABASE with options: %v", err)
	}
	for _, query := range []string{
		"CREATE ROLE language_manager",
		"CREATE ROLE database_modifier",
		"GRANT SET DATABASE DEFAULT LANGUAGE ON DATABASE gql TO language_manager",
		"GRANT ALTER DATABASE ON DATABASE gql TO database_modifier",
	} {
		result, err := admin.Run(query, nil)
		if err != nil {
			t.Fatalf("admin %q: %v", query, err)
		}
		if _, err := result.Consume(); err != nil {
			t.Fatalf("admin %q: %v", query, err)
		}
	}
	operatorDriver, err := neo4j.NewDriver(uri, neo4j.BasicAuth("operator", "operator-pass", ""))
	if err != nil {
		t.Fatal(err)
	}
	defer operatorDriver.Close()
	query := `RETURN allReduce(acc = 0, value IN [1, 2] | acc + value, true) AS result`
	before := operatorDriver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	failed, err := before.Run(query, nil)
	if err == nil {
		_, err = failed.Consume()
	}
	before.Close()
	if err == nil {
		t.Fatal("operator ran allReduce under the default CYPHER 5 language")
	}
	change := operatorDriver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	result, err := change.Run("ALTER DATABASE `gql` SET DEFAULT LANGUAGE CYPHER 25", nil)
	if err == nil {
		_, err = result.Consume()
	}
	change.Close()
	if err != nil {
		t.Fatalf("authorized default-language change failed: %v", err)
	}
	change = operatorDriver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	result, err = change.Run(`ALTER DATABASE gql SET OPTION txLogEnrichment "FULL" WAIT`, nil)
	if err == nil {
		_, err = result.Consume()
	}
	change.Close()
	if err != nil {
		t.Fatalf("authorized database option change failed: %v", err)
	}
	change = operatorDriver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	result, err = change.Run(`ALTER DATABASE gql SET TOPOLOGY 1 PRIMARY 0 SECONDARIES NOWAIT`, nil)
	if err == nil {
		_, err = result.Consume()
	}
	change.Close()
	if err != nil {
		t.Fatalf("authorized database topology change failed: %v", err)
	}
	shown, err := admin.Run(`SHOW DATABASES YIELD name, defaultLanguage WHERE name = 'gql' RETURN defaultLanguage`, nil)
	if err != nil {
		t.Fatalf("SHOW DATABASES did not expose the configured default language: %v", err)
	}
	shownRecords, err := shown.Collect()
	if err != nil || len(shownRecords) != 1 || col(t, shownRecords[0], "defaultLanguage") != "CYPHER 25" {
		t.Fatalf("SHOW DATABASES defaultLanguage = %#v, err=%v", shownRecords, err)
	}
	shown, err = admin.Run(`SHOW DATABASES YIELD name, options WHERE name = 'gql' RETURN options`, nil)
	if err != nil {
		t.Fatalf("SHOW DATABASES did not expose configured database options: %v", err)
	}
	shownRecords, err = shown.Collect()
	if err != nil || len(shownRecords) != 1 {
		t.Fatalf("SHOW DATABASES options = %#v, err=%v", shownRecords, err)
	}
	if options, ok := col(t, shownRecords[0], "options").(map[string]any); !ok || options["txLogEnrichment"] != "FULL" {
		t.Fatalf("SHOW DATABASES options value = %#v", col(t, shownRecords[0], "options"))
	}
	observerDriver, err := neo4j.NewDriver(uri, neo4j.BasicAuth("observer", "observer-pass", ""))
	if err != nil {
		t.Fatal(err)
	}
	defer observerDriver.Close()
	observer := observerDriver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	denied, err := observer.Run(`ALTER DATABASE gql SET OPTION txLogEnrichment 'OFF'`, nil)
	if err == nil {
		_, err = denied.Consume()
	}
	observer.Close()
	if neoErr, ok := err.(*neo4j.Neo4jError); !ok || neoErr.Code != "Neo.ClientError.Security.Forbidden" {
		t.Fatalf("database option alteration without privilege returned %v, want Security.Forbidden", err)
	}
	observer = observerDriver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	denied, err = observer.Run(`ALTER DATABASE gql SET TOPOLOGY 1 PRIMARY 0 SECONDARIES`, nil)
	if err == nil {
		_, err = denied.Consume()
	}
	observer.Close()
	if neoErr, ok := err.(*neo4j.Neo4jError); !ok || neoErr.Code != "Neo.ClientError.Security.Forbidden" {
		t.Fatalf("database topology alteration without ALTER DATABASE privilege returned %v, want Security.Forbidden", err)
	}
	change = operatorDriver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	result, err = change.Run(`ALTER DATABASE gql REMOVE OPTION txLogEnrichment NOWAIT`, nil)
	if err == nil {
		_, err = result.Consume()
	}
	change.Close()
	if err != nil {
		t.Fatalf("authorized database option removal failed: %v", err)
	}
	shown, err = admin.Run(`SHOW DATABASES YIELD name, options WHERE name = 'gql' RETURN options`, nil)
	if err != nil {
		t.Fatalf("SHOW DATABASES after removing database option: %v", err)
	}
	shownRecords, err = shown.Collect()
	if err != nil || len(shownRecords) != 1 {
		t.Fatalf("SHOW DATABASES after option removal = %#v, err=%v", shownRecords, err)
	}
	if options, ok := col(t, shownRecords[0], "options").(map[string]any); !ok || len(options) != 0 {
		t.Fatalf("removed database option remains visible: %#v", col(t, shownRecords[0], "options"))
	}
	after := operatorDriver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	result, err = after.Run(query, nil)
	if err != nil {
		after.Close()
		t.Fatalf("CYPHER 25 default was not applied to Bolt query: %v", err)
	}
	records, err := result.Collect()
	after.Close()
	if err != nil || len(records) != 1 || col(t, records[0], "result") != true {
		t.Fatalf("CYPHER 25 Bolt result = %#v, err=%v", records, err)
	}
}

func TestCreateOrReplaceUserRequiresDropPrivilegeOverBolt(t *testing.T) {
	d, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	server := NewServerWithUsers(d, "gql", map[string]User{
		"admin":    {Password: "admin-secret", Roles: []string{"admin"}},
		"operator": {Password: "operator-secret", Roles: []string{"user_creator"}},
		"target":   {Password: "old-secret", Roles: []string{"reader"}},
	})
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go server.Serve(listener)
	defer listener.Close()
	uri := fmt.Sprintf("bolt://127.0.0.1:%d", listener.Addr().(*net.TCPAddr).Port)
	newDriver := func(user, password string) neo4j.Driver {
		t.Helper()
		driver, err := neo4j.NewDriver(uri, neo4j.BasicAuth(user, password, ""))
		if err != nil {
			t.Fatalf("create %s Bolt driver: %v", user, err)
		}
		return driver
	}
	adminDriver := newDriver("admin", "admin-secret")
	defer adminDriver.Close()
	admin := adminDriver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer admin.Close()
	for _, query := range []string{
		"CREATE ROLE user_creator IF NOT EXISTS",
		"GRANT CREATE USER ON DBMS TO user_creator",
	} {
		result, err := admin.Run(query, nil)
		if err != nil {
			t.Fatalf("admin RUN %q: %v", query, err)
		}
		if _, err := result.Consume(); err != nil {
			t.Fatalf("admin consume %q: %v", query, err)
		}
	}
	operatorDriver := newDriver("operator", "operator-secret")
	defer operatorDriver.Close()
	operator := operatorDriver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer operator.Close()
	query := "CREATE OR REPLACE USER target SET PASSWORD 'new-secret'"
	denied, err := operator.Run(query, nil)
	if err == nil {
		_, err = denied.Consume()
	}
	if err == nil {
		t.Fatal("CREATE OR REPLACE USER over Bolt succeeded without DROP USER")
	}
	unchanged, ok := server.lookupUser("target")
	if !ok || !verifyPassword(unchanged, "old-secret") {
		t.Fatalf("rejected Bolt replacement modified the account: %#v", unchanged)
	}
	grant, err := admin.Run("GRANT DROP USER ON DBMS TO user_creator", nil)
	if err != nil {
		t.Fatalf("grant DROP USER: %v", err)
	}
	if _, err := grant.Consume(); err != nil {
		t.Fatalf("consume DROP USER grant: %v", err)
	}
	result, err := operator.Run(query, nil)
	if err != nil {
		t.Fatalf("authorized CREATE OR REPLACE USER: %v", err)
	}
	if _, err := result.Consume(); err != nil {
		t.Fatalf("consume authorized replacement: %v", err)
	}
	replaced, ok := server.lookupUser("target")
	if !ok || !verifyPassword(replaced, "new-secret") {
		t.Fatalf("authorized Bolt replacement was not applied: %#v", replaced)
	}
}

func TestRenameUserPrivilegePersistsAndUpdatesLiveBoltSession(t *testing.T) {
	manager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	server := NewServerWithManagerUsers(manager, "graphdb 1.0", map[string]User{
		"admin":   {Password: "admin-secret", Roles: []string{"admin"}},
		"renamer": {Password: "rename-secret", Roles: []string{"reader", "user_renamer"}},
	})
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go server.Serve(listener)
	defer listener.Close()
	uri := fmt.Sprintf("bolt://127.0.0.1:%d", listener.Addr().(*net.TCPAddr).Port)
	adminDriver, err := neo4j.NewDriver(uri, neo4j.BasicAuth("admin", "admin-secret", ""))
	if err != nil {
		t.Fatal(err)
	}
	defer adminDriver.Close()
	admin := adminDriver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer admin.Close()
	for _, query := range []string{
		"CREATE ROLE user_renamer",
		"GRANT RENAME USER ON DBMS TO user_renamer",
	} {
		result, err := admin.Run(query, nil)
		if err != nil {
			t.Fatalf("admin RUN %q: %v", query, err)
		}
		if _, err := result.Consume(); err != nil {
			t.Fatalf("admin consume %q: %v", query, err)
		}
	}
	renamerDriver, err := neo4j.NewDriver(uri, neo4j.BasicAuth("renamer", "rename-secret", ""))
	if err != nil {
		t.Fatal(err)
	}
	defer renamerDriver.Close()
	renamer := renamerDriver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer renamer.Close()
	result, err := renamer.Run("RENAME USER renamer TO renamed", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := result.Consume(); err != nil {
		t.Fatal(err)
	}
	if _, err := renamer.Run("RENAME USER missing IF EXISTS TO ignored", nil); err != nil {
		t.Fatalf("RENAME USER IF EXISTS: %v", err)
	}
	collision, err := renamer.Run("RENAME USER renamed TO admin", nil)
	if err == nil {
		_, err = collision.Consume()
	}
	if err == nil {
		t.Fatal("RENAME USER replaced an existing user")
	}
	current, err := renamer.Run("SHOW CURRENT USER YIELD user RETURN user", nil)
	if err != nil {
		t.Fatal(err)
	}
	currentRecord, err := current.Single()
	if err != nil || currentRecord.Values[0] != "renamed" {
		t.Fatalf("renamed live session identity = %#v err=%v", currentRecord, err)
	}
	missingDriver, err := neo4j.NewDriver(uri, neo4j.BasicAuth("renamer", "rename-secret", ""))
	if err != nil {
		t.Fatal(err)
	}
	if err := missingDriver.VerifyConnectivity(); err == nil {
		missingDriver.Close()
		t.Fatal("old username authenticated after rename")
	}
	missingDriver.Close()
	_ = renamer.Close()
	_ = renamerDriver.Close()
	_ = admin.Close()
	_ = adminDriver.Close()
	_ = listener.Close()

	reopenedServer := NewServerWithManagerUsers(manager, "graphdb 1.0", map[string]User{})
	reopenedListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go reopenedServer.Serve(reopenedListener)
	defer reopenedListener.Close()
	reopenedURI := fmt.Sprintf("bolt://127.0.0.1:%d", reopenedListener.Addr().(*net.TCPAddr).Port)
	reopenedDriver, err := neo4j.NewDriver(reopenedURI, neo4j.BasicAuth("renamed", "rename-secret", ""))
	if err != nil {
		t.Fatal(err)
	}
	defer reopenedDriver.Close()
	if err := reopenedDriver.VerifyConnectivity(); err != nil {
		t.Fatalf("renamed user did not survive auth-catalog reload: %v", err)
	}
}

func TestCombinedAlterUserRunsOverBoltWithGranularPrivileges(t *testing.T) {
	database, err := db.OpenSingleFile(filepath.Join(t.TempDir(), "privileges.gqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	server := NewServerWithUsers(database, "gql", map[string]User{
		"admin":    {Password: "admin-secret", Roles: []string{"admin"}},
		"operator": {Password: "operator-secret", Roles: []string{"account_operator"}},
		"target":   {Password: "old-secret", Roles: []string{"reader"}, Suspended: true, PasswordChangeRequired: true},
	})
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go server.Serve(listener)
	defer listener.Close()
	uri := fmt.Sprintf("bolt://127.0.0.1:%d", listener.Addr().(*net.TCPAddr).Port)
	newDriver := func(user, password string) neo4j.Driver {
		t.Helper()
		driver, err := neo4j.NewDriver(uri, neo4j.BasicAuth(user, password, ""))
		if err != nil {
			t.Fatalf("create %s Bolt driver: %v", user, err)
		}
		return driver
	}
	adminDriver := newDriver("admin", "admin-secret")
	defer adminDriver.Close()
	admin := adminDriver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer admin.Close()
	for _, query := range []string{
		"CREATE ROLE account_operator",
		"GRANT SET PASSWORDS ON DBMS TO account_operator",
		"GRANT SET USER STATUS ON DBMS TO account_operator",
	} {
		result, err := admin.Run(query, nil)
		if err != nil {
			t.Fatalf("admin RUN %q: %v", query, err)
		}
		if _, err := result.Consume(); err != nil {
			t.Fatalf("admin consume %q: %v", query, err)
		}
	}

	operatorDriver := newDriver("operator", "operator-secret")
	defer operatorDriver.Close()
	operator := operatorDriver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer operator.Close()
	withoutHomePrivilege := "ALTER USER target SET PASSWORD 'new-secret' CHANGE NOT REQUIRED SET STATUS ACTIVE SET HOME DATABASE gql"
	denied, err := operator.Run(withoutHomePrivilege, nil)
	if err == nil {
		_, err = denied.Consume()
	}
	if err == nil {
		t.Fatal("combined ALTER USER succeeded without SET USER HOME DATABASE")
	}
	unchanged, ok := server.lookupUser("target")
	if !ok || !unchanged.Suspended || !unchanged.PasswordChangeRequired || !verifyPassword(unchanged, "old-secret") {
		t.Fatalf("rejected combined ALTER USER partially modified the account: %#v", unchanged)
	}
	grantHome, err := admin.Run("GRANT SET USER HOME DATABASE ON DBMS TO account_operator", nil)
	if err != nil {
		t.Fatalf("grant home-database privilege: %v", err)
	}
	if _, err := grantHome.Consume(); err != nil {
		t.Fatalf("consume home-database grant: %v", err)
	}
	combined := "ALTER USER target SET PASSWORD 'new-secret' CHANGE NOT REQUIRED SET STATUS ACTIVE SET HOME DATABASE gql"
	result, err := operator.Run(combined, nil)
	if err != nil {
		t.Fatalf("combined ALTER USER Bolt RUN: %v", err)
	}
	if _, err := result.Consume(); err != nil {
		t.Fatalf("combined ALTER USER Bolt consume: %v", err)
	}
	ifExistsPassword := "ALTER USER target IF EXISTS SET PASSWORD 'if-exists-secret' CHANGE NOT REQUIRED"
	result, err = operator.Run(ifExistsPassword, nil)
	if err != nil {
		t.Fatalf("ALTER USER IF EXISTS SET PASSWORD Bolt RUN: %v", err)
	}
	if _, err := result.Consume(); err != nil {
		t.Fatalf("ALTER USER IF EXISTS SET PASSWORD Bolt consume: %v", err)
	}
	missingUser, err := operator.Run("ALTER USER absent IF EXISTS SET PASSWORD 'unused-secret'", nil)
	if err != nil {
		t.Fatalf("ALTER USER IF EXISTS for missing user Bolt RUN: %v", err)
	}
	if _, err := missingUser.Consume(); err != nil {
		t.Fatalf("ALTER USER IF EXISTS for missing user Bolt consume: %v", err)
	}
	shown, err := admin.Run("SHOW USERS YIELD user, suspended, passwordChangeRequired, home RETURN user, suspended, passwordChangeRequired, home", nil)
	if err != nil {
		t.Fatalf("SHOW USERS after combined ALTER USER: %v", err)
	}
	rows, err := shown.Collect()
	if err != nil {
		t.Fatal(err)
	}
	var targetRow *neo4j.Record
	for _, row := range rows {
		if col(t, row, "user") == "target" {
			targetRow = row
			break
		}
	}
	if targetRow == nil || col(t, targetRow, "passwordChangeRequired") != false || col(t, targetRow, "home") != "gql" {
		t.Fatalf("SHOW USERS target after combined ALTER USER = %#v", targetRow)
	}
	updated, ok := server.lookupUser("target")
	if !ok || updated.Suspended || !verifyPassword(updated, "if-exists-secret") {
		t.Fatalf("combined ALTER USER backend state = %#v", updated)
	}
	newCredentials := newDriver("target", "if-exists-secret")
	defer newCredentials.Close()
	if err := newCredentials.VerifyConnectivity(); err != nil {
		t.Fatalf("updated target credentials did not authenticate over Bolt: %v", err)
	}
	oldCredentials := newDriver("target", "old-secret")
	if err := oldCredentials.VerifyConnectivity(); err == nil {
		oldCredentials.Close()
		t.Fatal("old password still authenticated after combined ALTER USER")
	}
	oldCredentials.Close()
	authCombined := "ALTER USER target SET AUTH 'native' { SET PASSWORD 'auth-secret' SET PASSWORD CHANGE NOT REQUIRED } SET STATUS ACTIVE SET HOME DATABASE gql"
	denied, err = operator.Run(authCombined, nil)
	if err == nil {
		_, err = denied.Consume()
	}
	if err == nil {
		t.Fatal("combined native SET AUTH succeeded without SET AUTH privilege")
	}
	unchanged, ok = server.lookupUser("target")
	if !ok || !verifyPassword(unchanged, "if-exists-secret") || unchanged.PasswordChangeRequired || unchanged.Suspended {
		t.Fatalf("rejected combined SET AUTH partially modified account: %#v", unchanged)
	}
	grantAuth, err := admin.Run("GRANT SET AUTH ON DBMS TO account_operator", nil)
	if err != nil {
		t.Fatalf("grant SET AUTH privilege: %v", err)
	}
	if _, err := grantAuth.Consume(); err != nil {
		t.Fatalf("consume SET AUTH grant: %v", err)
	}
	result, err = operator.Run(authCombined, nil)
	if err != nil {
		t.Fatalf("combined native SET AUTH Bolt RUN: %v", err)
	}
	if _, err := result.Consume(); err != nil {
		t.Fatalf("combined native SET AUTH Bolt consume: %v", err)
	}
	updated, ok = server.lookupUser("target")
	if !ok || updated.Suspended || updated.PasswordChangeRequired || !verifyPassword(updated, "auth-secret") {
		t.Fatalf("combined native SET AUTH state = %#v", updated)
	}
	authCredentials := newDriver("target", "auth-secret")
	defer authCredentials.Close()
	if err := authCredentials.VerifyConnectivity(); err != nil {
		t.Fatalf("combined native SET AUTH credentials did not authenticate over Bolt: %v", err)
	}
}

func TestBoltUseClauseRoutesQueryOverWireWithoutChangingSession(t *testing.T) {
	m, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	if err := m.Create("analytics"); err != nil {
		t.Fatal(err)
	}
	if err := m.Create("upcoming"); err != nil {
		t.Fatal(err)
	}
	if err := m.CreateComposite("federated"); err != nil {
		t.Fatal(err)
	}
	srv := NewServerWithManager(m, "graphdb 1.0")
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go srv.Serve(ln)
	defer ln.Close()
	uri := fmt.Sprintf("bolt://127.0.0.1:%d", ln.Addr().(*net.TCPAddr).Port)
	driver := newDriver(t, uri)
	defer driver.Close()
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer session.Close()
	for _, query := range []string{
		`CREATE ALIAS federated.reports FOR DATABASE analytics PROPERTIES {number: 7, tags: ["A"]}`,
		`CREATE ALIAS federated.upcoming FOR DATABASE upcoming`,
	} {
		result, err := session.Run(query, nil)
		if err != nil {
			t.Fatalf("Bolt RUN %q: %v", query, err)
		}
		if _, err := result.Consume(); err != nil {
			t.Fatalf("Bolt consume %q: %v", query, err)
		}
	}

	for _, query := range []string{
		`USE analytics CREATE (:Routed {name: "analytics"})`,
		`USE $database CREATE (:Routed {name: "parameter"})`,
	} {
		params := map[string]any(nil)
		if strings.Contains(query, "$database") {
			params = map[string]any{"database": "analytics"}
		}
		result, err := session.Run(query, params)
		if err != nil {
			t.Fatalf("Bolt RUN %q: %v", query, err)
		}
		if _, err := result.Consume(); err != nil {
			t.Fatalf("Bolt consume %q: %v", query, err)
		}
	}

	check := func(query string, want int64) {
		t.Helper()
		result, err := session.Run(query, nil)
		if err != nil {
			t.Fatalf("Bolt RUN %q: %v", query, err)
		}
		record, err := result.Single()
		if err != nil || record.Values[0] != want {
			t.Fatalf("Bolt result for %q = %#v, err=%v; want %d", query, record, err, want)
		}
	}
	check(`USE analytics MATCH (n:Routed) RETURN count(n)`, 2)
	check(`MATCH (n:Routed) RETURN count(n)`, 0)
	elementIDResult, err := session.Run(`USE analytics CREATE (n:ElementRouted) RETURN elementId(n) AS id`, nil)
	if err != nil {
		t.Fatalf("create routable element id over Bolt: %v", err)
	}
	elementIDRecord, err := elementIDResult.Single()
	if err != nil {
		t.Fatalf("read routable element id over Bolt: %v", err)
	}
	routedByElementID, err := session.Run(`USE graph.byElementId($id) MATCH (n:ElementRouted) RETURN count(n)`, map[string]any{"id": elementIDRecord.Values[0]})
	if err != nil {
		t.Fatalf("USE graph.byElementId over Bolt: %v", err)
	}
	routedRecord, err := routedByElementID.Single()
	if err != nil || routedRecord.Values[0] != int64(1) {
		t.Fatalf("graph.byElementId routed Bolt query = %#v, err=%v", routedRecord, err)
	}
	check(`MATCH (n:ElementRouted) RETURN count(n)`, 0)
	metadata, err := session.Run(`USE federated RETURN graph.propertiesByName("federated.reports") AS properties`, nil)
	if err != nil {
		t.Fatal(err)
	}
	metadataRecord, err := metadata.Single()
	wantProperties := map[string]any{"number": int64(7), "tags": []any{"A"}}
	if err != nil || !reflect.DeepEqual(metadataRecord.Values[0], wantProperties) {
		t.Fatalf("Bolt graph properties = %#v err=%v; want %#v", metadataRecord, err, wantProperties)
	}
	for _, fixture := range []struct {
		database string
		values   []string
	}{{"analytics", []string{"shared", "archive"}}, {"upcoming", []string{"shared", "upcoming"}}} {
		query := `USE ` + fixture.database + ` UNWIND $values AS value CREATE (:UnionRoute {value: value})`
		result, err := session.Run(query, map[string]any{"values": fixture.values})
		if err != nil {
			t.Fatalf("seed %s UNION constituent: %v", fixture.database, err)
		}
		if _, err := result.Consume(); err != nil {
			t.Fatalf("consume %s UNION seed: %v", fixture.database, err)
		}
	}
	union := `USE federated.reports MATCH (n:UnionRoute) RETURN n.value AS value
UNION ALL
USE federated.upcoming MATCH (n:UnionRoute) RETURN n.value AS value`
	unionResult, err := session.Run(union, nil)
	if err != nil {
		t.Fatalf("cross-constituent UNION ALL over Bolt: %v", err)
	}
	unionRows, err := unionResult.Collect()
	if err != nil || len(unionRows) != 4 {
		t.Fatalf("cross-constituent UNION ALL rows = %#v, err=%v", unionRows, err)
	}
	union = strings.Replace(union, "UNION ALL", "UNION", 1)
	unionResult, err = session.Run(union, nil)
	if err != nil {
		t.Fatalf("cross-constituent UNION over Bolt: %v", err)
	}
	unionRows, err = unionResult.Collect()
	if err != nil || len(unionRows) != 3 {
		t.Fatalf("cross-constituent UNION distinct rows = %#v, err=%v", unionRows, err)
	}
}

func TestBoltShowHomeDatabaseWhereFiltersRows(t *testing.T) {
	database, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	server := NewServerWithUsers(database, "graphdb 1.0", map[string]User{
		"admin": {Password: "admin-secret", Roles: []string{"admin"}},
	})
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go server.Serve(listener)
	defer listener.Close()
	uri := fmt.Sprintf("bolt://127.0.0.1:%d", listener.Addr().(*net.TCPAddr).Port)
	driver, err := neo4j.NewDriver(uri, neo4j.BasicAuth("admin", "admin-secret", ""))
	if err != nil {
		t.Fatal(err)
	}
	defer driver.Close()
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer session.Close()

	for _, test := range []struct {
		query string
		want  string
	}{
		{query: `SHOW HOME DATABASE WHERE name = 'gql'`, want: "gql"},
		{query: `SHOW HOME DATABASE WHERE name = 'missing'`},
	} {
		result, err := session.Run(test.query, nil)
		if err != nil {
			t.Fatalf("Bolt RUN %q: %v", test.query, err)
		}
		records, err := result.Collect()
		if err != nil {
			t.Fatalf("Bolt collect %q: %v", test.query, err)
		}
		if test.want == "" {
			if len(records) != 0 {
				t.Errorf("Bolt %q returned %#v, want no rows", test.query, records)
			}
		} else if len(records) != 1 || records[0].Values[0] != test.want {
			t.Errorf("Bolt %q returned %#v, want one row for %q", test.query, records, test.want)
		}
	}
}

func TestE2EIndexProcedures(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()
	drv := newDriver(t, uri)
	defer drv.Close()
	runQuery(t, drv, `CREATE FULLTEXT INDEX docs FOR (n:Doc) ON EACH [n.title]`, nil)
	runQuery(t, drv, `CREATE VECTOR INDEX embeddings FOR (n:Doc) ON (n.embedding) OPTIONS {indexConfig: {'vector.dimensions': 2}}`, nil)
	runQuery(t, drv, `CREATE (:Doc {title: "Graph", embedding: [1.0, 0.0]})`, nil)
	if rows := runQuery(t, drv, `CALL db.index.fulltext.awaitEventuallyConsistentIndexRefresh()`, nil); len(rows) != 0 {
		t.Fatalf("full-text refresh barrier returned rows over Bolt: %#v", rows)
	}
	text := runQuery(t, drv, `CALL db.index.fulltext.queryNodes("docs", "graph") YIELD node RETURN node.title AS title`, nil)
	if len(text) != 1 || col(t, text[0], "title") != "Graph" {
		t.Fatalf("fulltext procedure returned %#v", text)
	}
	vector := runQuery(t, drv, `CALL db.index.vector.queryNodes("embeddings", 1, [1.0, 0.0]) YIELD node RETURN node.title AS title`, nil)
	if len(vector) != 1 || col(t, vector[0], "title") != "Graph" {
		t.Fatalf("vector procedure returned %#v", vector)
	}
}

func TestBoltSearchIndexSelectionOnStandaloneFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "parameterized-search.gqlite")
	database, err := db.OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{
		`CREATE (:BoltSearchDoc {title: "graph alpha", embedding: [1.0, 0.0]})`,
		`CREATE FULLTEXT INDEX bolt_search_text FOR (n:BoltSearchDoc) ON EACH [n.title]`,
		`CREATE VECTOR INDEX bolt_search_vector FOR (n:BoltSearchDoc) ON (n.embedding) OPTIONS {indexConfig: {'vector.dimensions': 2}}`,
		`CALL db.index.fulltext.awaitEventuallyConsistentIndexRefresh()`,
	} {
		if _, err := database.Query(query); err != nil {
			t.Fatalf("single-file setup %q: %v", query, err)
		}
	}
	start := func(database *db.DB) (net.Listener, neo4j.Driver) {
		t.Helper()
		server := NewServer(database, "graphdb 1.0")
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		go server.Serve(listener)
		uri := fmt.Sprintf("bolt://127.0.0.1:%d", listener.Addr().(*net.TCPAddr).Port)
		driver, err := neo4j.NewDriver(uri, neo4j.NoAuth())
		if err != nil {
			_ = listener.Close()
			t.Fatal(err)
		}
		return listener, driver
	}
	check := func(driver neo4j.Driver) {
		t.Helper()
		session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
		defer session.Close()
		for _, test := range []struct {
			name, query, index string
		}{
			{name: "fulltext", query: `CYPHER 25 MATCH (n:BoltSearchDoc) SEARCH n IN (FULLTEXT INDEX $index FOR "alpha" LIMIT 1) RETURN n.title`, index: "bolt_search_text"},
			{name: "vector", query: `CYPHER 25 MATCH (n:BoltSearchDoc) SEARCH n IN (VECTOR INDEX bolt_search_vector FOR [1.0, 0.0] LIMIT 1) RETURN n.title`, index: "bolt_search_vector"},
		} {
			result, err := session.Run(test.query, map[string]any{"index": test.index})
			if err != nil {
				t.Fatalf("Bolt %s SEARCH run: %v", test.name, err)
			}
			records, err := result.Collect()
			if err != nil || len(records) != 1 || records[0].Values[0] != "graph alpha" {
				t.Fatalf("Bolt standalone-file %s SEARCH = %#v, err=%v", test.name, records, err)
			}
		}
	}
	listener, driver := start(database)
	check(driver)
	if err := driver.Close(); err != nil {
		t.Fatal(err)
	}
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	database, err = db.OpenSingleFile(path)
	if err != nil {
		t.Fatalf("reopen standalone SEARCH file: %v", err)
	}
	defer database.Close() //nolint:errcheck
	listener, driver = start(database)
	defer listener.Close()
	defer driver.Close()
	check(driver)
}

func TestProcedureYieldEntityWriteOverBoltOnSingleFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "procedure-yield.gqlite")
	database, err := db.OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Query(`CREATE (:Doc {title: 'Graph security'})`); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Query(`CREATE FULLTEXT INDEX docs FOR (n:Doc) ON EACH [n.title]`); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Query(`CALL db.index.fulltext.awaitEventuallyConsistentIndexRefresh()`); err != nil {
		t.Fatal(err)
	}
	server := NewServerWithUsers(database, "gql", map[string]User{
		"alice": {Password: "secret", Roles: []string{"writer", "procedure_writer"}},
	})
	server.rolePrivileges["procedure_writer"] = []Privilege{
		{Effect: "GRANT", Scope: "DATABASE", Action: "ACCESS", Graph: "gql"},
		{Effect: "GRANT", Scope: "DBMS", Action: "EXECUTE PROCEDURE db.index.fulltext.queryNodes"},
		{Effect: "GRANT", Scope: "GRAPH", Action: "SET PROPERTY", Graph: "gql", EntityKind: "NODE", Elements: []string{"*"}, Properties: []string{"reviewed"}},
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		_ = database.Close()
		t.Fatal(err)
	}
	go server.Serve(listener)
	address := fmt.Sprintf("bolt://127.0.0.1:%d", listener.Addr().(*net.TCPAddr).Port)
	driver, err := neo4j.NewDriver(address, neo4j.BasicAuth("alice", "secret", ""))
	if err != nil {
		t.Fatal(err)
	}
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	query := `CALL db.index.fulltext.queryNodes('docs', 'security') YIELD node AS hit SET hit.reviewed = true RETURN hit.reviewed`
	result, err := session.Run(query, nil)
	if err != nil {
		t.Fatalf("run procedure entity write through Bolt: %v", err)
	}
	records, err := result.Collect()
	if err != nil || len(records) != 1 || records[0].Values[0] != true {
		t.Fatalf("procedure entity write result = %#v, err=%v", records, err)
	}
	_ = session.Close()
	_ = driver.Close()
	_ = listener.Close()
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 || entries[0].Name() != filepath.Base(path) || entries[1].Name() != filepath.Base(path)+".auth.json" {
		t.Fatalf("expected one graph database file plus its separate auth catalog, got: %v", entries)
	}
}

func TestQuantifiedPatternComprehensionEntitySelectorOverBoltOnSingleFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "quantified-pattern-comprehension.gqlite")
	database, err := db.OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Query(`CREATE (:Person {name: 'Start'})-[:KNOWS]->(:Person {name: 'Middle'})-[:KNOWS]->(:Person {name: 'End'})`); err != nil {
		_ = database.Close()
		t.Fatal(err)
	}
	server := NewServerWithUsers(database, "gql", map[string]User{
		"alice": {Password: "secret", Roles: []string{"pattern_writer"}},
	})
	server.rolePrivileges["pattern_writer"] = []Privilege{
		{Effect: "GRANT", Scope: "DATABASE", Action: "ACCESS", Graph: "gql"},
		{Effect: "GRANT", Scope: "GRAPH", Action: "TRAVERSE", Graph: "gql", EntityKind: "NODE", Elements: []string{"*"}},
		{Effect: "GRANT", Scope: "GRAPH", Action: "TRAVERSE", Graph: "gql", EntityKind: "RELATIONSHIP", Elements: []string{"KNOWS"}},
		{Effect: "GRANT", Scope: "GRAPH", Action: "SET PROPERTY", Graph: "gql", EntityKind: "NODE", Elements: []string{"Person"}, Properties: []string{"name"}},
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		_ = database.Close()
		t.Fatal(err)
	}
	go server.Serve(listener)
	uri := fmt.Sprintf("bolt://127.0.0.1:%d", listener.Addr().(*net.TCPAddr).Port)
	driver, err := neo4j.NewDriver(uri, neo4j.BasicAuth("alice", "secret", ""))
	if err != nil {
		_ = listener.Close()
		_ = database.Close()
		t.Fatal(err)
	}
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	query := `CYPHER 25 MATCH (n:Person) LET selected = head([(root:Person) ((a:Person)-[:KNOWS]->(b:Person)){1,2} (tail:Person) | head(b)]) SET selected.name = 'Ada'`
	result, err := session.Run(query, nil)
	if err == nil {
		_, err = result.Consume()
	}
	if err != nil {
		_ = session.Close()
		_ = driver.Close()
		_ = listener.Close()
		_ = database.Close()
		t.Fatalf("scoped Person grant rejected quantified pattern-comprehension mutation over Bolt: %v", err)
	}
	query = `CYPHER 25 MATCH (n:Person) WITH collect(coalesce(head([(root:Person) ((a:Person)-[:KNOWS]->(b:Person)){1,2} (tail:Person) | head(b)]), n)) AS selected FOR alias IN selected SET alias.name = 'Ada'`
	result, err = session.Run(query, nil)
	if err == nil {
		_, err = result.Consume()
	}
	_ = session.Close()
	_ = driver.Close()
	_ = listener.Close()
	if err != nil {
		_ = database.Close()
		t.Fatalf("scoped Person grant rejected collected quantified-comprehension entities over Bolt: %v", err)
	}
	updated, err := database.Query(`MATCH (n:Person) WHERE n.name = 'Ada' RETURN count(n)`)
	if err != nil || updated.RowCount() != 1 || updated.Rows[0][0] == int64(0) {
		_ = database.Close()
		t.Fatalf("quantified pattern-comprehension mutation did not update the single-file graph: %#v, err=%v", updated, err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := db.OpenSingleFile(path)
	if err != nil {
		t.Fatalf("reopen single-file graph after scoped Bolt mutation: %v", err)
	}
	defer reopened.Close() //nolint:errcheck
	if err := reopened.CheckIntegrity(); err != nil {
		t.Fatalf("single-file integrity after Bolt mutation: %v", err)
	}
}

func TestE2ESchemaTokenCreationProceduresOverBolt(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()
	drv := newDriver(t, uri)
	defer drv.Close()

	for _, query := range []string{
		`CALL db.createLabel($name)`,
		`CALL db.createProperty($name)`,
		`CALL db.createRelationshipType($name)`,
	} {
		if rows := runQuery(t, drv, query, map[string]any{"name": "BoltToken"}); len(rows) != 0 {
			t.Fatalf("schema token creation returned rows for %s: %#v", query, rows)
		}
	}
	keys := runQuery(t, drv, `CALL db.propertyKeys() YIELD propertyKey RETURN propertyKey`, nil)
	if len(keys) != 1 || col(t, keys[0], "propertyKey") != "BoltToken" {
		t.Fatalf("Bolt db.propertyKeys() did not include the created token: %#v", keys)
	}
	runQuery(t, drv, `CREATE (:BoltToken {BoltToken: true})-[:BoltToken]->(:BoltToken)`, nil)
	labels := runQuery(t, drv, `CALL db.labels() YIELD label RETURN label`, nil)
	types := runQuery(t, drv, `CALL db.relationshipTypes() YIELD relationshipType RETURN relationshipType`, nil)
	if len(labels) != 1 || col(t, labels[0], "label") != "BoltToken" || len(types) != 1 || col(t, types[0], "relationshipType") != "BoltToken" {
		t.Fatalf("created tokens were not usable over Bolt: labels=%#v types=%#v", labels, types)
	}
}

func TestE2ELegacyVectorIndexCreationProcedureOverBolt(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()
	drv := newDriver(t, uri)
	defer drv.Close()

	if rows := runQuery(t, drv, `CALL db.index.vector.createNodeIndex($name, $label, $property, $dimensions, $similarity)`, map[string]any{
		"name": "legacy_vectors", "label": "Doc", "property": "embedding", "dimensions": int64(2), "similarity": "CoSiNe",
	}); len(rows) != 0 {
		t.Fatalf("legacy vector index creator returned rows: %#v", rows)
	}
	runQuery(t, drv, `CREATE (:Doc {embedding: [1.0, 0.0]})`, nil)
	rows := runQuery(t, drv, `CALL db.index.vector.queryNodes('legacy_vectors', 1, [1.0, 0.0]) YIELD node RETURN labels(node) AS labels`, nil)
	if len(rows) != 1 || !reflect.DeepEqual(col(t, rows[0], "labels"), []any{"Doc"}) {
		t.Fatalf("legacy vector index creator did not make a queryable index: %#v", rows)
	}
}

func TestE2EMultiTypeRelationshipVectorIndexOverBolt(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()
	drv := newDriver(t, uri)
	defer drv.Close()

	runQuery(t, drv, `CREATE VECTOR INDEX relation_vectors FOR ()-[r:KNOWS|LIKES]-() ON (r.embedding) WITH [r.note] OPTIONS {indexConfig: {'vector.dimensions': 2}}`, nil)
	runQuery(t, drv, `CREATE ()-[:KNOWS {embedding: [1.0, 0.0], note: 'known'}]->(), ()-[:LIKES {embedding: [0.9, 0.1], note: 'liked'}]->(), ()-[:DISLIKES {embedding: [1.0, 0.0], note: 'excluded'}]->()`, nil)

	indexes := runQuery(t, drv, `SHOW VECTOR INDEXES YIELD name, labelsOrTypes, properties RETURN name, labelsOrTypes, properties`, nil)
	if len(indexes) != 1 || col(t, indexes[0], "name") != "relation_vectors" || !reflect.DeepEqual(col(t, indexes[0], "labelsOrTypes"), []any{"KNOWS", "LIKES"}) {
		t.Fatalf("multi-type relationship vector index metadata over Bolt = %#v", indexes)
	}
	rows := runQuery(t, drv, `CALL db.index.vector.queryRelationships('relation_vectors', 10, [1.0, 0.0]) YIELD relationship RETURN type(relationship) AS type, relationship.note AS note ORDER BY note`, nil)
	got := make(map[any]any, len(rows))
	for _, row := range rows {
		got[col(t, row, "type")] = col(t, row, "note")
	}
	if !reflect.DeepEqual(got, map[any]any{"KNOWS": "known", "LIKES": "liked"}) {
		t.Fatalf("multi-type relationship vector search over Bolt = %#v", got)
	}
}

func TestE2EMultiLabelVectorIndexOverBolt(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()
	drv := newDriver(t, uri)
	defer drv.Close()

	runQuery(t, drv, `CYPHER 25 CREATE VECTOR INDEX media_vectors FOR (n:Movie|Actor) ON (n.embedding) WITH [n.title] OPTIONS {indexConfig: {'vector.dimensions': 2}}`, nil)
	runQuery(t, drv, `CREATE (:Movie {embedding: [1.0, 0.0], title: 'movie'}), (:Actor {embedding: [0.9, 0.1], title: 'actor'}), (:Other {embedding: [1.0, 0.0], title: 'excluded'})`, nil)

	indexes := runQuery(t, drv, `SHOW VECTOR INDEXES YIELD name, labelsOrTypes, properties RETURN name, labelsOrTypes, properties`, nil)
	if len(indexes) != 1 || col(t, indexes[0], "name") != "media_vectors" || !reflect.DeepEqual(col(t, indexes[0], "labelsOrTypes"), []any{"Movie", "Actor"}) || !reflect.DeepEqual(col(t, indexes[0], "properties"), []any{"embedding", "title"}) {
		t.Fatalf("multi-label vector index metadata over Bolt = %#v", indexes)
	}
	rows := runQuery(t, drv, `CALL db.index.vector.queryNodes('media_vectors', 10, [1.0, 0.0]) YIELD node RETURN node.title AS title ORDER BY title`, nil)
	if len(rows) != 2 || col(t, rows[0], "title") != "actor" || col(t, rows[1], "title") != "movie" {
		t.Fatalf("multi-label vector search over Bolt = %#v", rows)
	}
}

func TestE2EBinaryVectorProcedureUsesExactRankingOverBolt(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()
	drv := newDriver(t, uri)
	defer drv.Close()
	runQuery(t, drv, `CREATE VECTOR INDEX binary_embeddings FOR (n:Doc) ON (n.embedding) OPTIONS {indexConfig: {'vector.dimensions': 2, 'vector.quantization.type': 'binary', 'vector.default_search_expansion_factor': 3}}`, nil)
	runQuery(t, drv, `CREATE (:Doc {title: 'weak-a', embedding: [0.1, 1.0]}), (:Doc {title: 'weak-b', embedding: [0.2, 1.0]}), (:Doc {title: 'best', embedding: [1.0, 0.1]}), (:Doc {title: 'runner-up', embedding: [1.0, 0.2]})`, nil)
	rows := runQuery(t, drv, `CALL db.index.vector.queryNodes('binary_embeddings', 1, [1.0, 0.0]) YIELD node, score RETURN node.title AS title, score`, nil)
	if len(rows) != 1 || col(t, rows[0], "title") != "best" {
		t.Fatalf("binary vector procedure returned %#v, want the exact nearest candidate", rows)
	}
	score, ok := col(t, rows[0], "score").(float64)
	if !ok || score < 0.99 || score >= 1 {
		t.Fatalf("binary vector procedure exposed non-exact score %#v", col(t, rows[0], "score"))
	}
	runQuery(t, drv, `CREATE VECTOR INDEX binary_embeddings_factor_one FOR (n:DocFactorOne) ON (n.embedding) OPTIONS {indexConfig: {'vector.dimensions': 2, 'vector.quantization.type': 'binary', 'vector.default_search_expansion_factor': 1}}`, nil)
	runQuery(t, drv, `CREATE (:DocFactorOne {title: 'weak-a', embedding: [0.1, 1.0]}), (:DocFactorOne {title: 'weak-b', embedding: [0.2, 1.0]}), (:DocFactorOne {title: 'best', embedding: [1.0, 0.1]}), (:DocFactorOne {title: 'runner-up', embedding: [1.0, 0.2]})`, nil)
	rows = runQuery(t, drv, `CALL db.index.vector.queryNodes('binary_embeddings_factor_one', 1, [1.0, 0.0]) YIELD node, score RETURN node.title AS title, score`, nil)
	if len(rows) != 1 || col(t, rows[0], "title") != "best" {
		t.Fatalf("binary factor-one vector procedure returned %#v, want exact-nearest best candidate", rows)
	}
	score, ok = col(t, rows[0], "score").(float64)
	if !ok || score < 0.99 || score >= 1 {
		t.Fatalf("binary factor-one vector procedure exposed non-exact score %#v", col(t, rows[0], "score"))
	}
}

// runQuery executes an auto-commit statement and collects all records.
func runQuery(t *testing.T, drv neo4j.Driver, q string, params map[string]any) []*neo4j.Record {
	t.Helper()
	sess := drv.NewSession(neo4j.SessionConfig{AccessMode: neo4j.AccessModeWrite})
	defer sess.Close()
	res, err := sess.Run(q, params)
	if err != nil {
		t.Fatalf("run %q: %v", q, err)
	}
	recs, err := res.Collect()
	if err != nil {
		t.Fatalf("collect for %q: %v", q, err)
	}
	return recs
}

// col returns the named column's value from a record, failing if it is absent.
func col(t *testing.T, r *neo4j.Record, key string) any {
	t.Helper()
	v, ok := r.Get(key)
	if !ok {
		t.Fatalf("column %q not found in result keys", key)
	}
	return v
}

// TestE2EScalars roundtrips every scalar value type and query parameters through a real driver.
func TestE2EScalars(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()
	drv := newDriver(t, uri)
	defer drv.Close()

	recs := runQuery(t, drv, `RETURN 42 AS i, -7 AS neg, 3.5 AS f, "hello" AS s, true AS b, false AS bf`, nil)
	if len(recs) != 1 {
		t.Fatalf("want 1 record, got %d", len(recs))
	}
	r := recs[0]
	assertVal(t, col(t, r, "i"), int64(42))
	assertVal(t, col(t, r, "neg"), int64(-7))
	assertFloat(t, col(t, r, "f"), 3.5)
	assertVal(t, col(t, r, "s"), "hello")
	assertVal(t, col(t, r, "b"), true)
	assertVal(t, col(t, r, "bf"), false)

	// Parameters roundtrip in both directions (client -> server -> client).
	recs = runQuery(t, drv, `RETURN $a AS a, $b AS b, $c AS c`, map[string]any{"a": int64(123), "b": "world", "c": true})
	assertVal(t, col(t, recs[0], "a"), int64(123))
	assertVal(t, col(t, recs[0], "b"), "world")
	assertVal(t, col(t, recs[0], "c"), true)
}

func TestE2ETemporalValues(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()
	drv := newDriver(t, uri)
	defer drv.Close()
	sess := drv.NewSession(neo4j.SessionConfig{AccessMode: neo4j.AccessModeRead})
	defer sess.Close()
	res, err := sess.Run(`RETURN datetime('2020-02-29T12:34:56.123Z') AS dt, datetime('2015-07-21T21:40:32.142+08:45[Australia/Eucla]') AS named, duration('P1Y2DT3.5S') AS dur`, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := res.Collect(); err != nil {
		t.Fatalf("temporal values failed to hydrate: %v", err)
	}
}

// TestE2ECollections roundtrips lists and maps.
func TestE2ECollections(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()
	drv := newDriver(t, uri)
	defer drv.Close()

	recs := runQuery(t, drv, `RETURN [10, 20, "x"] AS l, {a: 1, b: "y"} AS m`, nil)
	lst, ok := col(t, recs[0], "l").([]any)
	if !ok || len(lst) != 3 {
		t.Fatalf("want list of 3, got %#v", col(t, recs[0], "l"))
	}
	assertVal(t, lst[0], int64(10))
	assertVal(t, lst[2], "x")

	mp, ok := col(t, recs[0], "m").(map[string]any)
	if !ok || len(mp) != 2 {
		t.Fatalf("want map of 2, got %#v", col(t, recs[0], "m"))
	}
	assertVal(t, mp["a"], int64(1))
	assertVal(t, mp["b"], "y")
}

// TestE2ENodesRelsPaths exercises node creation (with params), relationship traversal, and
// path construction — the graph-specific value types.
func TestE2ENodesRelsPaths(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()
	drv := newDriver(t, uri)
	defer drv.Close()

	runQuery(t, drv, `CREATE (p:Person {name: $n}) RETURN p.name AS name`, map[string]any{"n": "Alice"})
	runQuery(t, drv, `CREATE (:Person {name: "Bob"})`, nil)
	runQuery(t, drv, `MATCH (a:Person {name:"Alice"}), (b:Person {name:"Bob"}) CREATE (a)-[:KNOWS {since: 2020}]->(b)`, nil)

	// Read a node back as a full Node value.
	recs := runQuery(t, drv, `MATCH (p:Person {name:"Alice"}) RETURN p`, nil)
	if len(recs) != 1 {
		t.Fatalf("want 1 person, got %d", len(recs))
	}
	nv, ok := col(t, recs[0], "p").(neo4j.Node)
	if !ok {
		t.Fatalf("want neo4j.Node, got %T", col(t, recs[0], "p"))
	}
	foundLabel := false
	for _, l := range nv.Labels {
		if l == "Person" {
			foundLabel = true
		}
	}
	if !foundLabel {
		t.Errorf("node missing Person label; got %v", nv.Labels)
	}
	assertVal(t, nv.Props["name"], "Alice")

	// Relationship traversal.
	recs = runQuery(t, drv, `MATCH (a:Person)-[r:KNOWS]->(b:Person) RETURN a.name AS an, b.name AS bn, type(r) AS t`, nil)
	if len(recs) != 1 {
		t.Fatalf("want 1 traversal row, got %d", len(recs))
	}
	assertVal(t, col(t, recs[0], "an"), "Alice")
	assertVal(t, col(t, recs[0], "bn"), "Bob")
	assertVal(t, col(t, recs[0], "t"), "KNOWS")

	// Standalone relationship value roundtrip (including its properties).
	recs = runQuery(t, drv, `MATCH ()-[r:KNOWS]->() RETURN r`, nil)
	if len(recs) != 1 {
		t.Fatalf("want 1 rel row, got %d", len(recs))
	}
	rv, ok := col(t, recs[0], "r").(neo4j.Relationship)
	if !ok {
		t.Fatalf("want neo4j.Relationship, got %T", col(t, recs[0], "r"))
	}
	assertVal(t, rv.Type, "KNOWS")
	assertVal(t, rv.Props["since"], int64(2020))

	// Path value roundtrip (2 nodes, 1 relationship).
	recs = runQuery(t, drv, `MATCH p=()-[:KNOWS]->() RETURN p`, nil)
	if len(recs) != 1 {
		t.Fatalf("want 1 path row, got %d", len(recs))
	}
	pv, ok := col(t, recs[0], "p").(neo4j.Path)
	if !ok {
		t.Fatalf("want neo4j.Path, got %T", col(t, recs[0], "p"))
	}
	if len(pv.Nodes) != 2 || len(pv.Relationships) != 1 {
		t.Errorf("path shape: want 2 nodes / 1 rel, got %d nodes / %d rels", len(pv.Nodes), len(pv.Relationships))
	}
}

// TestE2EMultiRow verifies that a multi-row result streams back completely and in order.
func TestE2EMultiRow(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()
	drv := newDriver(t, uri)
	defer drv.Close()

	const N = 50 // more than one chunk's worth of small records
	recs := runQuery(t, drv, `UNWIND range(1, `+fmt.Sprint(N)+`) AS x RETURN x`, nil)
	if len(recs) != N {
		t.Fatalf("want %d rows, got %d", N, len(recs))
	}
	for i := 0; i < N; i++ {
		assertVal(t, recs[i].Values[0], int64(i+1))
	}
}

func TestBoltShowAliasForDatabaseSelectorsAndFilters(t *testing.T) {
	manager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go NewServerWithManager(manager, "alias-test").Serve(listener)
	defer listener.Close()
	uri := fmt.Sprintf("bolt://127.0.0.1:%d", listener.Addr().(*net.TCPAddr).Port)
	driver := newDriver(t, uri)
	defer driver.Close()
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer session.Close()
	for _, query := range []string{
		`CREATE DATABASE analytics`,
		`CREATE DATABASE reporting`,
		`CREATE ALIAS primary FOR DATABASE analytics`,
		`CREATE ALIAS archive FOR DATABASE reporting`,
	} {
		result, err := session.Run(query, nil)
		if err != nil {
			t.Fatalf("Bolt RUN %q: %v", query, err)
		}
		if _, err := result.Consume(); err != nil {
			t.Fatalf("Bolt consume %q: %v", query, err)
		}
	}
	named, err := session.Run(`SHOW ALIAS primary FOR DATABASE`, nil)
	if err != nil {
		t.Fatalf("Bolt singular SHOW ALIAS: %v", err)
	}
	namedRecord, err := named.Single()
	if err != nil || namedRecord.Values[0] != "primary" || namedRecord.Values[1] != "analytics" {
		t.Fatalf("Bolt singular SHOW ALIAS = %#v err=%v", namedRecord, err)
	}
	filtered, err := session.Run(`SHOW ALIASES FOR DATABASES WHERE database = 'analytics' RETURN name`, nil)
	if err != nil {
		t.Fatalf("Bolt filtered SHOW ALIASES: %v", err)
	}
	filteredRecord, err := filtered.Single()
	if err != nil || filteredRecord.Values[0] != "primary" {
		t.Fatalf("Bolt filtered SHOW ALIASES = %#v err=%v", filteredRecord, err)
	}
	database, err := session.Run(`SHOW DATABASE analytics YIELD *`, nil)
	if err != nil {
		t.Fatalf("Bolt named SHOW DATABASE: %v", err)
	}
	databaseRecord, err := database.Single()
	if err != nil || databaseRecord.Values[0] != "analytics" {
		t.Fatalf("Bolt named SHOW DATABASE = %#v err=%v", databaseRecord, err)
	}
	databaseFilter, err := session.Run(`SHOW DATABASES WHERE name = 'analytics' RETURN name`, nil)
	if err != nil {
		t.Fatalf("Bolt filtered SHOW DATABASES: %v", err)
	}
	databaseFilterRecord, err := databaseFilter.Single()
	if err != nil || databaseFilterRecord.Values[0] != "analytics" {
		t.Fatalf("Bolt filtered SHOW DATABASES = %#v err=%v", databaseFilterRecord, err)
	}
}

func TestBoltShowAliasesRedactsDatabaseTargetsWithoutAccess(t *testing.T) {
	manager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = manager.Close() })
	for _, name := range []string{"analytics", "secret"} {
		if err := manager.Create(name); err != nil {
			t.Fatal(err)
		}
	}
	for alias, target := range map[string]string{"analyst_view": "analytics", "private_view": "secret"} {
		if err := manager.CreateAlias(alias, target); err != nil {
			t.Fatal(err)
		}
	}
	if err := manager.CreateRemoteAlias("remote_view", "remote_secret", "bolt+s://remote.invalid:7687", "remote-user", "remote-password"); err != nil {
		t.Fatal(err)
	}
	server := NewServerWithManagerUsers(manager, "alias-visibility-test", map[string]User{
		"alice": {Password: "secret", Roles: []string{"alias_reader"}},
	})
	server.rolePrivileges["alias_reader"] = []Privilege{
		{Effect: "GRANT", Scope: "DBMS", Action: "SHOW ALIAS"},
		{Effect: "GRANT", Scope: "DATABASE", Action: "ACCESS", Graph: "analytics"},
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go server.Serve(listener)
	t.Cleanup(func() { _ = listener.Close() })
	uri := fmt.Sprintf("bolt://127.0.0.1:%d", listener.Addr().(*net.TCPAddr).Port)
	driver, err := neo4j.NewDriver(uri, neo4j.BasicAuth("alice", "secret", ""))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = driver.Close() })
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	t.Cleanup(func() { _ = session.Close() })
	result, err := session.Run(`SHOW ALIASES YIELD name, database ORDER BY name`, nil)
	if err != nil {
		t.Fatal(err)
	}
	records, err := result.Collect()
	if err != nil || len(records) != 3 || records[0].Values[0] != "analyst_view" || records[0].Values[1] != "analytics" || records[1].Values[0] != "private_view" || records[1].Values[1] != nil || records[2].Values[0] != "remote_view" || records[2].Values[1] != nil {
		t.Fatalf("SHOW ALIASES Bolt visibility = %#v err=%v", records, err)
	}
	hiddenTarget, err := session.Run(`SHOW ALIASES YIELD name, database WHERE database = 'secret' RETURN name`, nil)
	if err != nil {
		t.Fatal(err)
	}
	hiddenRows, err := hiddenTarget.Collect()
	if err != nil || len(hiddenRows) != 0 {
		t.Fatalf("SHOW ALIASES WHERE exposed hidden target = %#v err=%v", hiddenRows, err)
	}
}

func TestBoltDatabaseAccessPrivilegeGuardsUSEAndSessionQueries(t *testing.T) {
	manager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = manager.Close() })
	if err := manager.Create("analytics"); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.QueryParams("analytics", `CREATE (:Secret {value: "classified"})`, nil); err != nil {
		t.Fatal(err)
	}
	server := NewServerWithManagerUsers(manager, "database-access-test", map[string]User{
		"alice": {Password: "secret", Roles: []string{"db_operator"}},
	})
	server.rolePrivileges["db_operator"] = []Privilege{
		{Effect: "GRANT", Scope: "DBMS", Action: "CREATE DATABASE"},
		{Effect: "DENY", Scope: "DATABASE", Action: "ACCESS", Graph: "analytics"},
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go server.Serve(listener)
	t.Cleanup(func() { _ = listener.Close() })
	uri := fmt.Sprintf("bolt://127.0.0.1:%d", listener.Addr().(*net.TCPAddr).Port)
	driver, err := neo4j.NewDriver(uri, neo4j.BasicAuth("alice", "secret", ""))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = driver.Close() })
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	t.Cleanup(func() { _ = session.Close() })
	if _, err := session.Run(`USE analytics RETURN 1`, nil); err == nil {
		t.Fatal("Bolt USE bypassed DENY ACCESS")
	}
	if _, err := session.Run(`CALL { USE analytics RETURN 1 AS value } RETURN value`, nil); err == nil {
		t.Fatal("Bolt CALL subquery bypassed DENY ACCESS")
	}
	if _, err := session.Run(`UNWIND [1] AS item CALL (item) { USE analytics RETURN item AS value } IN TRANSACTIONS OF 1 ROW RETURN value`, nil); err == nil {
		t.Fatal("Bolt transactional CALL subquery bypassed DENY ACCESS")
	}
	server.usersMu.Lock()
	server.rolePrivileges["db_operator"] = []Privilege{
		{Effect: "GRANT", Scope: "DATABASE", Action: "ACCESS", Graph: "analytics"},
		{Effect: "DENY", Scope: "GRAPH", Action: "READ", Graph: "analytics", EntityKind: "NODE", Elements: []string{"Secret"}, Properties: []string{"value"}},
		{Effect: "DENY", Scope: "GRAPH", Action: "CREATE", Graph: "analytics", EntityKind: "NODE", Elements: []string{"Created"}},
	}
	server.usersMu.Unlock()
	result, err := session.Run(`USE analytics RETURN 1 AS value`, nil)
	if err != nil {
		t.Fatalf("USE after ACCESS grant: %v", err)
	}
	record, err := result.Single()
	if err != nil || record.Values[0] != int64(1) {
		t.Fatalf("USE result = %#v err=%v", record, err)
	}
	routed, err := session.Run(`CALL { USE analytics RETURN 2 AS value } RETURN value`, nil)
	if err != nil {
		t.Fatalf("CALL subquery after ACCESS grant: %v", err)
	}
	routedRecord, err := routed.Single()
	if err != nil || routedRecord.Values[0] != int64(2) {
		t.Fatalf("CALL subquery result = %#v err=%v", routedRecord, err)
	}
	if _, err := session.Run(`CALL { USE analytics MATCH (n:Secret) RETURN n.value AS value } RETURN value`, nil); err == nil {
		t.Fatal("CALL subquery did not enforce target-database DENY READ")
	}
	if _, err := session.Run(`UNWIND [1] AS item CALL (item) { USE analytics MATCH (n:Secret) RETURN n.value AS value } IN TRANSACTIONS OF 1 ROW RETURN value`, nil); err == nil {
		t.Fatal("transactional CALL subquery did not enforce target-database DENY READ")
	}
	if _, err := session.Run(`CALL { USE analytics CREATE (:Created) RETURN 1 AS value } RETURN value`, nil); err == nil {
		t.Fatal("CALL subquery did not enforce target-database DENY CREATE")
	}
	if _, err := session.Run(`UNWIND [1] AS item CALL (item) { USE analytics CREATE (:Created) RETURN item AS value } IN TRANSACTIONS OF 1 ROW RETURN value`, nil); err == nil {
		t.Fatal("transactional CALL subquery did not enforce target-database DENY CREATE")
	}
	server.usersMu.Lock()
	server.rolePrivileges["db_operator"] = []Privilege{
		{Effect: "GRANT", Scope: "DATABASE", Action: "ACCESS", Graph: "analytics"},
		{Effect: "GRANT", Scope: "DATABASE", Action: "CREATE NEW LABEL", Graph: "analytics"},
		Privilege{Effect: "GRANT", Scope: "GRAPH", Action: "TRAVERSE", Graph: "analytics", EntityKind: "NODE", Elements: []string{"Secret"}},
		Privilege{Effect: "GRANT", Scope: "GRAPH", Action: "READ", Graph: "analytics", EntityKind: "NODE", Elements: []string{"Secret"}, Properties: []string{"value"}},
		Privilege{Effect: "GRANT", Scope: "GRAPH", Action: "CREATE", Graph: "analytics", EntityKind: "NODE", Elements: []string{"Created"}},
		Privilege{Effect: "GRANT", Scope: "GRAPH", Action: "CREATE", Graph: "analytics", EntityKind: "NODE", Elements: []string{"*"}},
	}
	server.usersMu.Unlock()
	routedRead, err := session.Run(`CALL { USE analytics MATCH (n:Secret) RETURN n.value AS value } RETURN value`, nil)
	if err != nil {
		t.Fatalf("CALL subquery after target graph grants: %v", err)
	}
	secretRecord, err := routedRead.Single()
	if err != nil || secretRecord.Values[0] != "classified" {
		t.Fatalf("CALL target graph read = %#v err=%v", secretRecord, err)
	}
	dynamicRead, err := session.Run(`CALL { USE graph.byName($target) MATCH (n:Secret) RETURN n.value AS value } RETURN value`, map[string]any{"target": "analytics"})
	if err != nil {
		t.Fatalf("dynamic routed CALL after target graph grants: %v", err)
	}
	dynamicRecord, err := dynamicRead.Single()
	if err != nil || dynamicRecord.Values[0] != "classified" {
		t.Fatalf("dynamic routed CALL result = %#v err=%v", dynamicRecord, err)
	}
	created, err := session.Run(`CALL { USE analytics CREATE (:Created) RETURN 1 AS value } RETURN value`, nil)
	if err != nil {
		t.Fatalf("routed CREATE after target graph grant: %v", err)
	}
	if _, err := created.Single(); err != nil {
		t.Fatalf("routed CREATE result: %v", err)
	}
	createdBatch, err := session.Run(`UNWIND [1, 2] AS item CALL (item) { USE analytics CREATE (:Created) RETURN item AS value } IN TRANSACTIONS OF 1 ROW RETURN value ORDER BY value`, nil)
	if err != nil {
		t.Fatalf("transactional routed CREATE after target graph grant: %v", err)
	}
	createdRows, err := createdBatch.Collect()
	if err != nil || len(createdRows) != 2 || createdRows[0].Values[0] != int64(1) || createdRows[1].Values[0] != int64(2) {
		t.Fatalf("transactional routed CREATE rows = %#v err=%v", createdRows, err)
	}
	routedBatch, err := session.Run(`UNWIND [3] AS item CALL (item) { USE analytics RETURN item AS value } IN TRANSACTIONS OF 1 ROW RETURN value`, nil)
	if err != nil {
		t.Fatalf("transactional CALL subquery after ACCESS grant: %v", err)
	}
	batchRecord, err := routedBatch.Single()
	if err != nil || batchRecord.Values[0] != int64(3) {
		t.Fatalf("transactional CALL subquery result = %#v err=%v", batchRecord, err)
	}
	analytics := driver.NewSession(neo4j.SessionConfig{DatabaseName: "analytics"})
	t.Cleanup(func() { _ = analytics.Close() })
	server.usersMu.Lock()
	server.rolePrivileges["db_operator"] = []Privilege{{
		Effect: "DENY", Scope: "DATABASE", Action: "ACCESS", Graph: "analytics",
	}}
	server.usersMu.Unlock()
	if _, err := analytics.Run(`RETURN 1`, nil); err == nil {
		t.Fatal("session query bypassed DENY ACCESS")
	}
}

func TestBoltPluralDatabaseAccessPrivilegeRoutesOnlySelectedDatabases(t *testing.T) {
	manager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = manager.Close() })
	for _, name := range []string{"analytics", "archive", "secret"} {
		if err := manager.Create(name); err != nil {
			t.Fatalf("create %s: %v", name, err)
		}
		if _, err := manager.QueryParams(name, `CREATE (:DatabaseScopeProbe {name: $name})`, map[string]any{"name": name}); err != nil {
			t.Fatalf("seed %s: %v", name, err)
		}
	}
	server := NewServerWithManagerUsers(manager, "plural-database-access-test", map[string]User{
		"admin": {Password: "admin-secret", Roles: []string{"admin"}},
		"alice": {Password: "alice-secret", Roles: []string{"analyst"}},
	})
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go server.Serve(listener)
	t.Cleanup(func() { _ = listener.Close() })
	uri := fmt.Sprintf("bolt://127.0.0.1:%d", listener.Addr().(*net.TCPAddr).Port)

	adminDriver, err := neo4j.NewDriver(uri, neo4j.BasicAuth("admin", "admin-secret", ""))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = adminDriver.Close() })
	admin := adminDriver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	t.Cleanup(func() { _ = admin.Close() })
	for _, command := range []string{
		"CREATE ROLE analyst",
		"GRANT ACCESS ON DATABASES analytics, archive TO analyst",
		"GRANT MATCH ON GRAPHS analytics, archive NODES DatabaseScopeProbe TO analyst",
	} {
		result, err := admin.Run(command, nil)
		if err == nil {
			_, err = result.Consume()
		}
		if err != nil {
			t.Fatalf("admin command %q: %v", command, err)
		}
	}

	aliceDriver, err := neo4j.NewDriver(uri, neo4j.BasicAuth("alice", "alice-secret", ""))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = aliceDriver.Close() })
	alice := aliceDriver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	t.Cleanup(func() { _ = alice.Close() })
	for _, name := range []string{"analytics", "archive"} {
		result, err := alice.Run("USE `"+name+"` MATCH (n:DatabaseScopeProbe) RETURN n.name", nil)
		if err != nil {
			t.Fatalf("USE granted database %s: %v", name, err)
		}
		record, err := result.Single()
		if err != nil || record.Values[0] != name {
			t.Fatalf("query granted database %s = %#v, err=%v", name, record, err)
		}
	}
	deny, err := admin.Run("DENY ACCESS ON DATABASES archive TO analyst", nil)
	if err == nil {
		_, err = deny.Consume()
	}
	if err != nil {
		t.Fatalf("deny archive access: %v", err)
	}
	deniedArchive, err := alice.Run("USE archive RETURN 1", nil)
	if err == nil {
		_, err = deniedArchive.Consume()
	}
	if neoErr, ok := err.(*neo4j.Neo4jError); !ok || neoErr.Code != "Neo.ClientError.Security.Forbidden" {
		t.Fatalf("DENY did not override plural database grant for archive: %v", err)
	}
	revoke, err := admin.Run("REVOKE DENY ACCESS ON DATABASES archive FROM analyst", nil)
	if err == nil {
		_, err = revoke.Consume()
	}
	if err != nil {
		t.Fatalf("revoke archive denial: %v", err)
	}
	restored, err := alice.Run("USE archive RETURN 1", nil)
	if err != nil {
		t.Fatalf("archive access after revoking DENY: %v", err)
	}
	if _, err := restored.Single(); err != nil {
		t.Fatalf("archive query after revoking DENY: %v", err)
	}
	denied, err := alice.Run("USE secret RETURN 1", nil)
	if err == nil {
		_, err = denied.Consume()
	}
	if neoErr, ok := err.(*neo4j.Neo4jError); !ok || neoErr.Code != "Neo.ClientError.Security.Forbidden" {
		t.Fatalf("plural database grant allowed unselected database secret: %v", err)
	}
}

func TestBoltUseClauseRoutesAcrossManagedDatabases(t *testing.T) {
	manager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go NewServerWithManager(manager, "use-routing-test").Serve(listener)
	defer listener.Close()
	driver := newDriver(t, fmt.Sprintf("bolt://127.0.0.1:%d", listener.Addr().(*net.TCPAddr).Port))
	defer driver.Close()
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer session.Close()

	for _, query := range []string{
		`CREATE DATABASE analytics WAIT`,
		`USE analytics CREATE (:BoltRouted {name: 'analytics'})`,
	} {
		result, err := session.Run(query, nil)
		if err != nil {
			t.Fatalf("Bolt RUN %q: %v", query, err)
		}
		if _, err := result.Consume(); err != nil {
			t.Fatalf("Bolt consume %q: %v", query, err)
		}
	}

	for _, tc := range []struct {
		query string
		want  int64
	}{
		{`USE analytics MATCH (n:BoltRouted) RETURN count(n)`, 1},
		{`MATCH (n:BoltRouted) RETURN count(n)`, 0},
	} {
		result, err := session.Run(tc.query, nil)
		if err != nil {
			t.Fatalf("Bolt RUN %q: %v", tc.query, err)
		}
		record, err := result.Single()
		if err != nil || record.Values[0] != tc.want {
			t.Fatalf("Bolt query %q = %#v, err=%v; want count %d", tc.query, record, err, tc.want)
		}
	}
}

func TestBoltShowTransactionsReturnsCurrentQueryProgress(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()
	driver := newDriver(t, uri)
	defer driver.Close()
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer session.Close()
	if _, err := session.Run(`CYPHER 5 SHOW TRANSACTIONS YIELD currentQueryProgress RETURN currentQueryProgress`, nil); err == nil {
		t.Fatal("Cypher 5 exposed Cypher-25-only currentQueryProgress")
	}
	result, err := session.Run(`CYPHER 25 SHOW TRANSACTIONS YIELD currentQueryProgress WHERE currentQueryProgress IS NOT NULL RETURN currentQueryProgress`, nil)
	if err != nil {
		t.Fatalf("Bolt SHOW TRANSACTIONS currentQueryProgress: %v", err)
	}
	record, err := result.Single()
	if err != nil {
		t.Fatalf("Bolt SHOW TRANSACTIONS progress row: %v", err)
	}
	progress, ok := record.Values[0].(map[string]any)
	if !ok {
		t.Fatalf("currentQueryProgress = %#v (%T), want map", record.Values[0], record.Values[0])
	}
	for key, want := range map[string]int64{
		"nodesCreated": 0, "nodesDeleted": 0, "relationshipsCreated": 0, "relationshipsDeleted": 0,
		"propertiesSet": 0, "labelsAdded": 0, "labelsRemoved": 0, "fileLinesRead": 0,
	} {
		if progress[key] != want {
			t.Errorf("currentQueryProgress[%q] = %#v, want %d", key, progress[key], want)
		}
	}
}

func TestBoltCreateOrReplaceAliasSwitchesDatabaseRouting(t *testing.T) {
	manager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go NewServerWithManager(manager, "alias-replace-test").Serve(listener)
	defer listener.Close()
	uri := fmt.Sprintf("bolt://127.0.0.1:%d", listener.Addr().(*net.TCPAddr).Port)
	driver := newDriver(t, uri)
	defer driver.Close()
	admin := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer admin.Close()
	for _, query := range []string{
		`CREATE DATABASE analytics`,
		`CREATE DATABASE reporting`,
		`CREATE ALIAS reports FOR DATABASE analytics`,
		`CREATE OR REPLACE ALIAS reports FOR DATABASE reporting PROPERTIES {generation: 2}`,
	} {
		result, err := admin.Run(query, nil)
		if err != nil {
			t.Fatalf("Bolt RUN %q: %v", query, err)
		}
		if _, err := result.Consume(); err != nil {
			t.Fatalf("Bolt consume %q: %v", query, err)
		}
	}
	aliasSession := driver.NewSession(neo4j.SessionConfig{DatabaseName: "reports"})
	defer aliasSession.Close()
	result, err := aliasSession.Run(`CREATE (:ViaReplacedAlias) RETURN count(*) AS writes`, nil)
	if err != nil {
		t.Fatal(err)
	}
	if records, err := result.Collect(); err != nil || len(records) != 1 || col(t, records[0], "writes") != int64(1) {
		t.Fatalf("replaced alias Bolt result = %#v, err=%v", records, err)
	}
	for databaseName, want := range map[string]int64{"analytics": 0, "reporting": 1} {
		rows, err := manager.QueryParams(databaseName, `MATCH (n:ViaReplacedAlias) RETURN count(n)`, nil)
		if err != nil || !reflect.DeepEqual(rows.Rows, [][]any{{want}}) {
			t.Fatalf("Bolt replacement target %q rows=%#v err=%v; want %d", databaseName, rows, err, want)
		}
	}
}

func TestBoltCyclicFixedPathPlansRepeatedEndpointAsExpandInto(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()
	driver := newDriver(t, uri)
	defer driver.Close()
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer session.Close()
	seed, err := session.Run(`CREATE (a:N {name: "A"})-[:R]->(b:N {name: "B"}) CREATE (b)-[:S]->(a)`, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := seed.Consume(); err != nil {
		t.Fatal(err)
	}
	query := `MATCH (a:N {name: "A"})-[:R]->(b:N)-[:S]->(a) RETURN a.name, b.name`
	explain, err := session.Run(`EXPLAIN `+query, nil)
	if err != nil {
		t.Fatal(err)
	}
	explainSummary, err := explain.Consume()
	if err != nil {
		t.Fatal(err)
	}
	expandInto := boltFindPlanOperator(explainSummary.Plan(), "Expand(Into)")
	if expandInto == nil || !strings.Contains(fmt.Sprint(expandInto.Arguments()["Details"]), "(b)-[:S]->(a)") {
		t.Fatalf("Bolt EXPLAIN omitted the repeated-endpoint Expand(Into): %#v", explainSummary.Plan())
	}
	profiled, err := session.Run(`PROFILE `+query, nil)
	if err != nil {
		t.Fatal(err)
	}
	records, err := profiled.Collect()
	if err != nil || len(records) != 1 || !reflect.DeepEqual(records[0].Values, []any{"A", "B"}) {
		t.Fatalf("Bolt PROFILE cyclic path records = %#v, err=%v", records, err)
	}
	profileSummary, err := profiled.Consume()
	if err != nil {
		t.Fatal(err)
	}
	profiledInto := boltFindProfileOperator(profileSummary.Profile(), "Expand(Into)")
	if profiledInto == nil || profiledInto.DbHits() == 0 {
		t.Fatalf("Bolt PROFILE omitted measured work for the repeated-endpoint join: %#v", profileSummary.Profile())
	}
}

func TestBoltBoundQuantifiedRelationshipPatternUsesCorrelatedPlan(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()
	driver := newDriver(t, uri)
	defer driver.Close()
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer session.Close()
	seed, err := session.Run(`CREATE (:N {name: "A"})-[:R]->(:N {name: "B"})-[:S]->(:N {name: "C"})-[:S]->(:N {name: "D"})`, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := seed.Consume(); err != nil {
		t.Fatal(err)
	}
	query := `MATCH (a:N {name: "A"})-[:R]->(b:N), (b)-[:S*1..2]->(c:N) RETURN a.name, b.name, c.name ORDER BY c.name`
	explain, err := session.Run(`EXPLAIN `+query, nil)
	if err != nil {
		t.Fatal(err)
	}
	explainSummary, err := explain.Consume()
	if err != nil {
		t.Fatal(err)
	}
	plan := explainSummary.Plan()
	if boltPlanContainsOperator(plan, "CartesianProduct") || !boltPlanContainsOperator(plan, "VarLengthExpand(All)") {
		t.Fatalf("Bolt EXPLAIN did not correlate the bounded relationship expansion: %#v", plan)
	}
	profiled, err := session.Run(`PROFILE `+query, nil)
	if err != nil {
		t.Fatal(err)
	}
	records, err := profiled.Collect()
	if err != nil || len(records) != 2 || !reflect.DeepEqual(records[0].Values, []any{"A", "B", "C"}) || !reflect.DeepEqual(records[1].Values, []any{"A", "B", "D"}) {
		t.Fatalf("Bolt PROFILE quantified relationship records = %#v, err=%v", records, err)
	}
	profileSummary, err := profiled.Consume()
	if err != nil {
		t.Fatal(err)
	}
	if boltFindProfileOperator(profileSummary.Profile(), "VarLengthExpand(All)") == nil {
		t.Fatalf("Bolt PROFILE omitted the correlated variable-length operator: %#v", profileSummary.Profile())
	}
	cycleSeed, err := session.Run(`CREATE (a:CycleN {name: "A"})-[:R]->(b:CycleN {name: "B"}) CREATE (b)-[:S]->(c:CycleN {name: "C"})-[:S]->(a)`, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cycleSeed.Consume(); err != nil {
		t.Fatal(err)
	}
	cycleQuery := `MATCH (a:CycleN {name: "A"})-[:R]->(b:CycleN), (b)-[:S*1..2]->(a) RETURN a.name, b.name`
	cycleExplain, err := session.Run(`EXPLAIN `+cycleQuery, nil)
	if err != nil {
		t.Fatal(err)
	}
	cycleSummary, err := cycleExplain.Consume()
	if err != nil {
		t.Fatal(err)
	}
	if boltPlanContainsOperator(cycleSummary.Plan(), "CartesianProduct") || !boltPlanContainsOperator(cycleSummary.Plan(), "VarLengthExpand(Into)") {
		t.Fatalf("Bolt EXPLAIN did not join the quantified path to its bound endpoint: %#v", cycleSummary.Plan())
	}
	cycleProfile, err := session.Run(`PROFILE `+cycleQuery, nil)
	if err != nil {
		t.Fatal(err)
	}
	cycleRecords, err := cycleProfile.Collect()
	if err != nil || len(cycleRecords) != 1 || !reflect.DeepEqual(cycleRecords[0].Values, []any{"A", "B"}) {
		t.Fatalf("Bolt PROFILE quantified cycle records = %#v, err=%v", cycleRecords, err)
	}
	cycleProfileSummary, err := cycleProfile.Consume()
	if err != nil {
		t.Fatal(err)
	}
	if into := boltFindProfileOperator(cycleProfileSummary.Profile(), "VarLengthExpand(Into)"); into == nil || into.DbHits() == 0 {
		t.Fatalf("Bolt PROFILE omitted measured quantified endpoint join: %#v", cycleProfileSummary.Profile())
	}
	interiorSeed, err := session.Run(`CREATE (a:AnchorN {name: "A"})-[:R]->(b:AnchorN {name: "B"}) CREATE (x:AnchorN {name: "X"})-[:S]->(p:AnchorN {name: "P"})-[:S]->(b) CREATE (b)-[:T]->(q:AnchorN {name: "Q"})-[:T]->(y:AnchorN {name: "Y"})`, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := interiorSeed.Consume(); err != nil {
		t.Fatal(err)
	}
	interiorQuery := `MATCH (a:AnchorN {name: "A"})-[:R]->(b:AnchorN), (x:AnchorN)-[:S*1..2]->(b)-[:T*1..2]->(y:AnchorN) RETURN x.name, b.name, y.name ORDER BY x.name, y.name`
	interiorExplain, err := session.Run(`EXPLAIN `+interiorQuery, nil)
	if err != nil {
		t.Fatal(err)
	}
	interiorSummary, err := interiorExplain.Consume()
	if err != nil {
		t.Fatal(err)
	}
	if boltPlanContainsOperator(interiorSummary.Plan(), "CartesianProduct") || boltCountPlanOperators(interiorSummary.Plan(), "VarLengthExpand(All)") != 2 {
		t.Fatalf("Bolt EXPLAIN did not expand both sides from the shared interior variable: %#v", interiorSummary.Plan())
	}
	interiorProfile, err := session.Run(`PROFILE `+interiorQuery, nil)
	if err != nil {
		t.Fatal(err)
	}
	interiorRecords, err := interiorProfile.Collect()
	wantInterior := [][]any{{"P", "B", "Q"}, {"P", "B", "Y"}, {"X", "B", "Q"}, {"X", "B", "Y"}}
	if err != nil || len(interiorRecords) != len(wantInterior) {
		t.Fatalf("Bolt PROFILE shared-interior variable paths = %#v err=%v", interiorRecords, err)
	}
	for index, want := range wantInterior {
		if !reflect.DeepEqual(interiorRecords[index].Values, want) {
			t.Errorf("Bolt PROFILE shared-interior path %d = %#v, want %#v", index, interiorRecords[index].Values, want)
		}
	}
	interiorProfileSummary, err := interiorProfile.Consume()
	if err != nil {
		t.Fatal(err)
	}
	var countVarLengthProfile func(neo4j.ProfiledPlan) int
	countVarLengthProfile = func(plan neo4j.ProfiledPlan) int {
		if plan == nil {
			return 0
		}
		count := 0
		if plan.Operator() == "VarLengthExpand(All)" {
			count++
		}
		for _, child := range plan.Children() {
			count += countVarLengthProfile(child)
		}
		return count
	}
	if count := countVarLengthProfile(interiorProfileSummary.Profile()); count != 2 {
		t.Fatalf("Bolt PROFILE variable-length expansion count = %d: %#v", count, interiorProfileSummary.Profile())
	}
}

func TestBoltQuantifiedPathCanExpandFromBoundEndNode(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()
	driver := newDriver(t, uri)
	defer driver.Close()
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer session.Close()
	seed, err := session.Run(`CREATE (:N {name: "A"})-[:R]->(:N {name: "B"}), (:N {name: "D"})-[:T]->(:N {name: "B"})`, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := seed.Consume(); err != nil {
		t.Fatal(err)
	}
	query := `MATCH (a:N)-[:R]->(b:N), ((d:N)-[:T]->(b:N)){1,2} RETURN a.name, d[0].name, size(b)`
	explained, err := session.Run(`EXPLAIN `+query, nil)
	if err != nil {
		t.Fatal(err)
	}
	explainSummary, err := explained.Consume()
	if err != nil {
		t.Fatal(err)
	}
	if boltPlanContainsOperator(explainSummary.Plan(), "CartesianProduct") || !boltPlanContainsOperator(explainSummary.Plan(), "Repeat(Trail)") {
		t.Fatalf("Bolt EXPLAIN did not correlate the quantified expansion to its bound end node: %#v", explainSummary.Plan())
	}
	profiled, err := session.Run(`PROFILE `+query, nil)
	if err != nil {
		t.Fatal(err)
	}
	records, err := profiled.Collect()
	if err != nil || len(records) != 1 || !reflect.DeepEqual(records[0].Values, []any{"A", "D", int64(1)}) {
		t.Fatalf("Bolt PROFILE shared-end quantified records = %#v, err=%v", records, err)
	}
	profileSummary, err := profiled.Consume()
	if err != nil {
		t.Fatal(err)
	}
	if repeat := boltFindProfileOperator(profileSummary.Profile(), "Repeat(Trail)"); repeat == nil || repeat.DbHits() == 0 {
		t.Fatalf("Bolt PROFILE omitted measured work for the bound-end quantified expansion: %#v", profileSummary.Profile())
	}
}

func TestBoltOptionalQuantifiedPathCanAnchorAtBoundEndNode(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()
	driver := newDriver(t, uri)
	defer driver.Close()
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer session.Close()
	seed, err := session.Run(`CREATE (:N {name: "A", value: 0})-[:R]->(b:N {name: "B", value: 10}), (:N {name: "D", value: 2})-[:T {weight: 5}]->(b)`, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := seed.Consume(); err != nil {
		t.Fatal(err)
	}
	query := `MATCH (a:N)-[:R]->(b:N) OPTIONAL MATCH ((d:N)-[:MISSING]->(b:N)){1,2} RETURN a.name, b.name, d`
	explained, err := session.Run(`EXPLAIN `+query, nil)
	if err != nil {
		t.Fatal(err)
	}
	explainSummary, err := explained.Consume()
	if err != nil {
		t.Fatal(err)
	}
	plan := explainSummary.Plan()
	if !boltPlanContainsOperator(plan, "Optional") || !boltPlanContainsOperator(plan, "Repeat(Trail)") || boltPlanContainsOperator(plan, "CartesianProduct") || !boltPlanContainsOperator(plan, "DirectedRelationshipTypeScan") {
		t.Fatalf("Bolt EXPLAIN did not correlate the optional QPP to its bound end node: %#v", plan)
	}
	profiled, err := session.Run(`PROFILE `+query, nil)
	if err != nil {
		t.Fatal(err)
	}
	records, err := profiled.Collect()
	if err != nil || len(records) != 1 || !reflect.DeepEqual(records[0].Values, []any{"A", "B", nil}) {
		t.Fatalf("Bolt PROFILE end-bound optional QPP rows = %#v, err=%v", records, err)
	}
	profileSummary, err := profiled.Consume()
	if err != nil {
		t.Fatal(err)
	}
	optional := boltFindProfileOperator(profileSummary.Profile(), "Optional")
	if optional == nil || optional.Records() != 1 {
		t.Fatalf("Bolt PROFILE lost the null-extended row from the end-bound QPP: %#v", profileSummary.Profile())
	}
	predicateQuery := `MATCH (a:N {name: "A"})-[:R]->(b:N) OPTIONAL MATCH ((d:N WHERE d.value > 0)-[r:T WHERE r.weight > d.value]->(b:N WHERE b.value > d.value)){1} RETURN a.name, size(b), d, r`
	predicateExplain, err := session.Run(`EXPLAIN `+predicateQuery, nil)
	if err != nil {
		t.Fatal(err)
	}
	predicateExplainSummary, err := predicateExplain.Consume()
	if err != nil {
		t.Fatal(err)
	}
	predicatePlan := predicateExplainSummary.Plan()
	anchorScans := boltCountPlanOperators(predicatePlan, "NodeByLabelScan") + boltCountPlanOperators(predicatePlan, "DirectedRelationshipTypeScan")
	if !boltPlanContainsOperator(predicatePlan, "Optional") || !boltPlanContainsOperator(predicatePlan, "Repeat(Trail)") || boltPlanContainsOperator(predicatePlan, "CartesianProduct") || anchorScans != 1 {
		t.Fatalf("Bolt EXPLAIN lost iteration predicates or end-bound correlation: %#v", predicatePlan)
	}
	predicateProfile, err := session.Run(`PROFILE `+predicateQuery, nil)
	if err != nil {
		t.Fatal(err)
	}
	predicateRecords, err := predicateProfile.Collect()
	if err != nil || len(predicateRecords) != 1 || !reflect.DeepEqual(predicateRecords[0].Values[:2], []any{"A", int64(1)}) {
		t.Fatalf("Bolt end-bound optional QPP predicate rows = %#v err=%v", predicateRecords, err)
	}
	groupNodes, nodesOK := predicateRecords[0].Values[2].([]any)
	groupRelationships, relationshipsOK := predicateRecords[0].Values[3].([]any)
	if !nodesOK || len(groupNodes) != 1 || !relationshipsOK || len(groupRelationships) != 1 {
		t.Fatalf("Bolt end-bound optional QPP group bindings = %#v", predicateRecords[0].Values[2:])
	}
	matchedNode, nodeOK := groupNodes[0].(neo4j.Node)
	matchedRelationship, relationshipOK := groupRelationships[0].(neo4j.Relationship)
	if !nodeOK || matchedNode.Props["name"] != "D" || !relationshipOK || matchedRelationship.Props["weight"] != int64(5) {
		t.Fatalf("Bolt end-bound optional QPP iteration values = %#v", predicateRecords[0].Values[2:])
	}
}

func TestBoltExplainProfileCorrelatedQPPUsesCartesianProduct(t *testing.T) {
	path := filepath.Join(t.TempDir(), "planner.gqlite")
	database, err := db.OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		_ = database.Close()
		t.Fatal(err)
	}
	server := NewServer(database, "graphdb 1.0")
	go server.Serve(listener)
	t.Cleanup(func() {
		_ = listener.Close()
		_ = database.Close()
	})
	driver := newDriver(t, fmt.Sprintf("bolt://127.0.0.1:%d", listener.Addr().(*net.TCPAddr).Port))
	defer driver.Close()
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer session.Close()

	if _, err := session.Run(`CREATE (:Person:PlannerAnchor {name: "a"})-[:KNOWS]->(:Person {name: "b"})-[:KNOWS]->(:Person {name: "c"})`, nil); err != nil {
		t.Fatal(err)
	}
	query := `MATCH (anchor:PlannerAnchor) MATCH ((x:Person)-[:KNOWS]->(y:Person)){1,2} WHERE x[0] = anchor RETURN anchor.name, y[-1].name`
	explainSummary := rawBoltSummary(t, listener.Addr().String(), "EXPLAIN", query)
	plan, ok := explainSummary["plan"].(map[string]any)
	if !ok {
		t.Fatalf("Bolt EXPLAIN summary = %#v, want raw plan metadata", explainSummary)
	}
	var operators []string
	collectOperatorsMap(plan, &operators)
	if !containsRawPlanOperator(plan, "CartesianProduct") || !containsRawPlanOperator(plan, "Filter") ||
		containsRawPlanOperator(plan, "ValueHashJoin") || !containsRawPlanOperator(plan, "Repeat(Trail)") {
		t.Fatalf("raw Bolt EXPLAIN correlated QPP operators = %#v, want CartesianProduct, Filter and Repeat(Trail)", operators)
	}

	profiled, err := session.Run(`PROFILE `+query, nil)
	if err != nil {
		t.Fatal(err)
	}
	records, err := profiled.Collect()
	if err != nil || len(records) != 2 ||
		!reflect.DeepEqual(records[0].Values, []any{"a", "b"}) ||
		!reflect.DeepEqual(records[1].Values, []any{"a", "c"}) {
		t.Fatalf("Bolt PROFILE correlated QPP rows = %#v, err=%v", records, err)
	}
	profileSummary := rawBoltSummary(t, listener.Addr().String(), "PROFILE", query)
	profile, ok := profileSummary["profile"].(map[string]any)
	if !ok || !containsRawPlanOperator(profile, "CartesianProduct") || !containsRawPlanOperator(profile, "Filter") ||
		containsRawPlanOperator(profile, "ValueHashJoin") || !containsRawPlanOperator(profile, "Repeat(Trail)") {
		t.Fatalf("raw Bolt PROFILE correlated QPP plan = %#v, want CartesianProduct and Repeat(Trail)", profileSummary)
	}
}

func rawBoltSummary(t *testing.T, address, mode, query string) map[string]any {
	t.Helper()
	conn, err := net.Dial("tcp", address)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	reader, writer := bufio.NewReader(conn), bufio.NewWriter(conn)
	handshake := make([]byte, 20)
	copy(handshake[:4], handshakeMagic[:])
	handshake[7] = 5
	if _, err := conn.Write(handshake); err != nil {
		t.Fatal(err)
	}
	var version [4]byte
	if _, err := io.ReadFull(reader, version[:]); err != nil {
		t.Fatal(err)
	}
	exchange := func(tag byte, fields ...any) *bolt.PackStruct {
		t.Helper()
		packer := bolt.NewPacker()
		packer.PackStructStart(tag, len(fields))
		for _, field := range fields {
			bolt.EncodeValue(packer, field)
		}
		if err := bolt.WriteChunk(writer, packer.Bytes()); err != nil {
			t.Fatal(err)
		}
		if err := bolt.WriteEmptyChunk(writer); err != nil {
			t.Fatal(err)
		}
		if err := writer.Flush(); err != nil {
			t.Fatal(err)
		}
		message, err := bolt.ReadMessage(reader)
		if err != nil {
			t.Fatal(err)
		}
		value, err := bolt.NewUnpacker(message).ReadValue()
		if err != nil {
			t.Fatal(err)
		}
		response, ok := value.(*bolt.PackStruct)
		if !ok || response.Tag != msgSuccess {
			t.Fatalf("raw Bolt response = %#v, want SUCCESS", value)
		}
		return response
	}
	exchange(msgHello, map[string]any{"scheme": "none", "user_agent": "raw-plan-debug"})
	exchange(msgRun, mode+` `+query, map[string]any{}, map[string]any{"db": "gql"})
	pull := bolt.NewPacker()
	pull.PackStructStart(msgPullAll, 0)
	if err := bolt.WriteChunk(writer, pull.Bytes()); err != nil {
		t.Fatal(err)
	}
	if err := bolt.WriteEmptyChunk(writer); err != nil {
		t.Fatal(err)
	}
	if err := writer.Flush(); err != nil {
		t.Fatal(err)
	}
	var response *bolt.PackStruct
	for {
		message, err := bolt.ReadMessage(reader)
		if err != nil {
			t.Fatal(err)
		}
		value, err := bolt.NewUnpacker(message).ReadValue()
		if err != nil {
			t.Fatal(err)
		}
		response, _ = value.(*bolt.PackStruct)
		if response == nil {
			t.Fatalf("raw Bolt pull response = %#v", value)
		}
		if response.Tag == msgRecord {
			continue
		}
		if response.Tag != msgSuccess {
			t.Fatalf("raw Bolt pull response = %#v, want RECORD or SUCCESS", value)
		}
		break
	}
	metadata, _ := fieldAt(response, 0).(map[string]any)
	if metadata == nil {
		t.Fatalf("raw PULL summary = %#v", fieldAt(response, 0))
	}
	return metadata
}

func collectOperatorsMap(plan map[string]any, operators *[]string) {
	if plan == nil {
		return
	}
	operator, _ := plan["operatorType"].(string)
	*operators = append(*operators, operator)
	children, _ := plan["children"].([]any)
	for _, child := range children {
		if nested, ok := child.(map[string]any); ok {
			collectOperatorsMap(nested, operators)
		}
	}
}

func containsRawPlanOperator(plan map[string]any, expected string) bool {
	if plan == nil {
		return false
	}
	if plan["operatorType"] == expected {
		return true
	}
	children, _ := plan["children"].([]any)
	for _, child := range children {
		if nested, ok := child.(map[string]any); ok && containsRawPlanOperator(nested, expected) {
			return true
		}
	}
	return false
}

func countRawPlanOperator(plan map[string]any, expected string) int {
	if plan == nil {
		return 0
	}
	count := 0
	if plan["operatorType"] == expected {
		count++
	}
	children, _ := plan["children"].([]any)
	for _, child := range children {
		if nested, ok := child.(map[string]any); ok {
			count += countRawPlanOperator(nested, expected)
		}
	}
	return count
}

func rawProfileOperatorRows(profile map[string]any, expected string) (int64, bool) {
	if profile == nil {
		return 0, false
	}
	if profile["operatorType"] == expected {
		rows, ok := profile["rows"].(int64)
		return rows, ok
	}
	children, _ := profile["children"].([]any)
	for _, child := range children {
		if nested, ok := child.(map[string]any); ok {
			if rows, found := rawProfileOperatorRows(nested, expected); found {
				return rows, true
			}
		}
	}
	return 0, false
}

func rawProfileOperatorDBHits(profile map[string]any, expected string) (int64, bool) {
	if profile == nil {
		return 0, false
	}
	if profile["operatorType"] == expected {
		hits, ok := profile["dbHits"].(int64)
		return hits, ok
	}
	children, _ := profile["children"].([]any)
	for _, child := range children {
		if nested, ok := child.(map[string]any); ok {
			if hits, found := rawProfileOperatorDBHits(nested, expected); found {
				return hits, true
			}
		}
	}
	return 0, false
}

func TestBoltOptionalQuantifiedPathsJoinAtMultipleInteriorGroupVariables(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()
	driver := newDriver(t, uri)
	defer driver.Close()
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer session.Close()
	seed, err := session.Run(`CREATE (:Seed {name: "A"}), (:Seed {name: "X"}) CREATE (b:N {name: "B"}) CREATE (c:N {name: "C"}) CREATE (a:N {name: "A"})-[:R]->(b)-[:S]->(c)-[:V]->(d:N {name: "D"}) CREATE (x:N {name: "Y"})-[:T]->(b)-[:U]->(c)-[:W]->(y:N {name: "Z"})`, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := seed.Consume(); err != nil {
		t.Fatal(err)
	}
	query := `CYPHER 25 MATCH (seed:Seed) OPTIONAL MATCH ((a:N WHERE a.name = seed.name)-[:R]->(b:N)-[:S]->(c:N)-[:V]->(d:N)){1}, ((x:N)-[:T]->(b:N)-[:U]->(c:N)-[:W]->(y:N)){1} RETURN seed.name, a[0].name, x[0].name ORDER BY seed.name`
	explained, err := session.Run(`EXPLAIN `+query, nil)
	if err != nil {
		t.Fatal(err)
	}
	explainSummary, err := explained.Consume()
	if err != nil {
		t.Fatal(err)
	}
	plan := explainSummary.Plan()
	if !boltPlanContainsOperator(plan, "Apply") || !boltPlanContainsOperator(plan, "Optional") || boltCountPlanOperators(plan, "Repeat(Trail)") < 2 || boltPlanContainsOperator(plan, "CartesianProduct") {
		t.Fatalf("Bolt EXPLAIN did not retain the multi-anchor optional QPP join: %#v", plan)
	}
	profiled, err := session.Run(`PROFILE `+query, nil)
	if err != nil {
		t.Fatal(err)
	}
	records, err := profiled.Collect()
	if err != nil || len(records) != 2 || !reflect.DeepEqual(records[0].Values, []any{"A", "A", "Y"}) || !reflect.DeepEqual(records[1].Values, []any{"X", nil, nil}) {
		t.Fatalf("Bolt PROFILE multi-anchor optional QPP rows = %#v, err=%v", records, err)
	}
	profileSummary, err := profiled.Consume()
	if err != nil {
		t.Fatal(err)
	}
	optional := boltFindProfileOperator(profileSummary.Profile(), "Optional")
	if optional == nil || optional.Records() != 2 || boltFindProfileOperator(profileSummary.Profile(), "Repeat(Trail)") == nil {
		t.Fatalf("Bolt PROFILE lost optional null-extension or quantified traversal: %#v", profileSummary.Profile())
	}
}

func TestBoltOptionalQuantifiedPathsCorrelateToInputAndSharedGroups(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()
	driver := newDriver(t, uri)
	defer driver.Close()
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer session.Close()
	seed, err := session.Run(`CREATE (seed:Seed {name: "A", minimum: 1})-[:ANCHOR]->(b:N {name: "B"}), (other:Seed {name: "X", minimum: 5})-[:ANCHOR]->(bx:N {name: "BX"}), (b)-[:R]->(m:N {name: "M", value: 2})-[:S]->(z:N {name: "Z"}), (bx)-[:R]->(mx:N {name: "MX", value: 3})-[:S]->(zx:N {name: "ZX"}), (x:N {name: "Y"})-[:T]->(m)-[:U]->(z), (xx:N {name: "YX"})-[:T]->(mx)-[:U]->(zx)`, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := seed.Consume(); err != nil {
		t.Fatal(err)
	}
	query := `CYPHER 25 MATCH (seed:Seed)-[:ANCHOR]->(b:N) OPTIONAL MATCH ((b:N)-[:R]->(m:N WHERE m.value > seed.minimum)-[:S]->(z:N)){1}, ((x:N)-[:T]->(m:N)-[:U]->(z:N)){1} RETURN seed.name, m[0].name, x[0].name ORDER BY seed.name`
	explained, err := session.Run(`EXPLAIN `+query, nil)
	if err != nil {
		t.Fatal(err)
	}
	explainSummary, err := explained.Consume()
	if err != nil {
		t.Fatal(err)
	}
	plan := explainSummary.Plan()
	if !boltPlanContainsOperator(plan, "Apply") || !boltPlanContainsOperator(plan, "Optional") ||
		boltCountPlanOperators(plan, "Repeat(Trail)") < 2 || boltPlanContainsOperator(plan, "CartesianProduct") {
		t.Fatalf("Bolt EXPLAIN did not correlate optional QPPs to input and shared group variables: %#v", plan)
	}
	profiled, err := session.Run(`PROFILE `+query, nil)
	if err != nil {
		t.Fatal(err)
	}
	records, err := profiled.Collect()
	want := [][]any{{"A", "M", "Y"}, {"X", nil, nil}}
	if err != nil || len(records) != len(want) ||
		!reflect.DeepEqual(records[0].Values, want[0]) || !reflect.DeepEqual(records[1].Values, want[1]) {
		t.Fatalf("Bolt PROFILE input-correlated optional QPP rows = %#v, err=%v; want %#v", records, err, want)
	}
	profileSummary, err := profiled.Consume()
	if err != nil {
		t.Fatal(err)
	}
	optional := boltFindProfileOperator(profileSummary.Profile(), "Optional")
	if optional == nil || optional.Records() != 2 || !boltProfileContainsOperator(profileSummary.Profile(), "Repeat(Trail)") ||
		boltProfileContainsOperator(profileSummary.Profile(), "CartesianProduct") {
		t.Fatalf("Bolt PROFILE lost the correlated quantified work or null extension: %#v", profileSummary.Profile())
	}
}

func TestBoltProfileReordersPrefixedQPPWithFixedEndpointJoin(t *testing.T) {
	databasePath := filepath.Join(t.TempDir(), "qpp-planner.gqlite")
	database, err := db.OpenSingleFile(databasePath)
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		_ = database.Close()
		t.Fatal(err)
	}
	go NewServer(database, "graphdb 1.0").Serve(listener)
	t.Cleanup(func() {
		_ = listener.Close()
		if err := database.Close(); err != nil {
			t.Errorf("close single-file database: %v", err)
		}
	})
	uri := fmt.Sprintf("bolt://127.0.0.1:%d", listener.Addr().(*net.TCPAddr).Port)
	driver := newDriver(t, uri)
	defer driver.Close()
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer session.Close()
	created, err := session.Run(`CREATE (anchor:QuantifiedFixedAnchor {name: "anchor"})-[:STEP]->(end:QuantifiedFixedEnd {name: "end"}), (rare:QuantifiedFixedRare {name: "rare"})-[:PREFIX]->(anchor) WITH anchor UNWIND range(0, 11) AS i CREATE (broad:QuantifiedFixedBroad {idx: i})-[:LINK]->(anchor)`, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := created.Consume(); err != nil {
		t.Fatal(err)
	}
	query := `MATCH (broad:QuantifiedFixedBroad)-[:LINK]->(anchor:QuantifiedFixedAnchor), (rare:QuantifiedFixedRare)-[:PREFIX]->(anchor:QuantifiedFixedAnchor) ((a)-[:STEP]->(b)){1} RETURN broad.idx, rare.name, a[0].name, b[0].name ORDER BY broad.idx`
	explained, err := session.Run(`EXPLAIN `+query, nil)
	if err != nil {
		t.Fatal(err)
	}
	explainSummary, err := explained.Consume()
	if err != nil {
		t.Fatal(err)
	}
	plan := explainSummary.Plan()
	join := boltFindPlanOperator(plan, "ValueHashJoin")
	if join == nil || boltPlanContainsOperator(plan, "CartesianProduct") {
		t.Fatalf("Bolt EXPLAIN hid the prefixed QPP/fixed endpoint join: join=%v product=%v plan=%#v",
			join != nil, boltPlanContainsOperator(plan, "CartesianProduct"), plan)
	}
	profiled, err := session.Run(`PROFILE `+query, nil)
	if err != nil {
		t.Fatal(err)
	}
	records, err := profiled.Collect()
	if err != nil || len(records) != 12 {
		t.Fatalf("Bolt PROFILE returned %d rows, err=%v; want 12", len(records), err)
	}
	for index, record := range records {
		want := []any{int64(index), "rare", "anchor", "end"}
		if !reflect.DeepEqual(record.Values, want) {
			t.Fatalf("Bolt PROFILE row %d = %#v, want %#v", index, record.Values, want)
		}
	}
	profileSummary, err := profiled.Consume()
	if err != nil {
		t.Fatal(err)
	}
	profile := profileSummary.Profile()
	if boltFindProfileOperator(profile, "ValueHashJoin") == nil || boltProfileContainsOperator(profile, "CartesianProduct") {
		t.Fatalf("Bolt PROFILE lost measured QPP/fixed join work: %#v", profile)
	}
}

func TestBoltSingleFileRangeIndexProvesPowerOrderingFromNumericDomain(t *testing.T) {
	databasePath := filepath.Join(t.TempDir(), "power-order.gqlite")
	database, err := db.OpenSingleFile(databasePath)
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		_ = database.Close()
		t.Fatal(err)
	}
	go NewServer(database, "graphdb 1.0").Serve(listener)
	t.Cleanup(func() {
		_ = listener.Close()
		if err := database.Close(); err != nil {
			t.Errorf("close single-file database: %v", err)
		}
	})
	driver := newDriver(t, fmt.Sprintf("bolt://127.0.0.1:%d", listener.Addr().(*net.TCPAddr).Port))
	defer driver.Close()
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer session.Close()

	seed, err := session.Run(`UNWIND range(-3, 3) AS value CREATE (:PowerOrder {value: value})`, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := seed.Consume(); err != nil {
		t.Fatal(err)
	}
	index, err := session.Run(`CREATE RANGE INDEX power_order FOR (n:PowerOrder) ON (n.value)`, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := index.Consume(); err != nil {
		t.Fatal(err)
	}

	query := `MATCH (n:PowerOrder) WHERE n.value >= 0 RETURN n.value ^ $exponent AS powered ORDER BY powered`
	explained, err := session.Run(`EXPLAIN `+query, map[string]any{"exponent": int64(2)})
	if err != nil {
		t.Fatal(err)
	}
	explainSummary, err := explained.Consume()
	if err != nil {
		t.Fatal(err)
	}
	plan := explainSummary.Plan()
	if boltFindPlanOperator(plan, "NodeIndexSeekByRange") == nil || boltFindPlanOperator(plan, "Sort") != nil {
		t.Fatalf("Bolt EXPLAIN did not use the proven range-index power order: %#v", plan)
	}
	profiled, err := session.Run(`PROFILE `+query, map[string]any{"exponent": int64(2)})
	if err != nil {
		t.Fatal(err)
	}
	rows, err := profiled.Collect()
	if err != nil || len(rows) != 4 {
		t.Fatalf("Bolt PROFILE rows=%#v err=%v; want four nonnegative squares", rows, err)
	}
	want := []float64{0, 1, 4, 9}
	for index, row := range rows {
		value, ok := row.Values[0].(float64)
		if !ok || value != want[index] {
			t.Fatalf("Bolt power row %d = %#v, want %v", index, row.Values, want[index])
		}
	}
	profileSummary, err := profiled.Consume()
	if err != nil {
		t.Fatal(err)
	}
	if boltFindProfileOperator(profileSummary.Profile(), "Sort") != nil {
		t.Fatalf("Bolt PROFILE added a Sort despite the numeric-domain proof: %#v", profileSummary.Profile())
	}

	unsafe, err := session.Run(`EXPLAIN MATCH (n:PowerOrder) WHERE n.value >= -3 RETURN n.value ^ 2 AS powered ORDER BY powered`, nil)
	if err != nil {
		t.Fatal(err)
	}
	unsafeSummary, err := unsafe.Consume()
	if err != nil {
		t.Fatal(err)
	}
	if boltFindPlanOperator(unsafeSummary.Plan(), "Sort") == nil {
		t.Fatalf("Bolt EXPLAIN removed Sort for an even power whose domain crosses zero: %#v", unsafeSummary.Plan())
	}

	for _, function := range []string{"ceil", "ceiling"} {
		monotonicQuery := `CYPHER 25 MATCH (n:PowerOrder) WHERE n.value >= 0 RETURN ` + function + `(n.value) AS value ORDER BY value`
		result, err := session.Run(`PROFILE `+monotonicQuery, nil)
		if err != nil {
			t.Fatalf("PROFILE %s over a single-file range index: %v", function, err)
		}
		monotonicRows, err := result.Collect()
		if err != nil || len(monotonicRows) != 4 {
			t.Fatalf("PROFILE %s rows=%#v err=%v", function, monotonicRows, err)
		}
		for index, row := range monotonicRows {
			if row.Values[0] != int64(index) {
				t.Fatalf("PROFILE %s row %d = %#v, want %d", function, index, row.Values, index)
			}
		}
		summary, err := result.Consume()
		if err != nil {
			t.Fatal(err)
		}
		if boltFindProfileOperator(summary.Profile(), "NodeIndexSeekByRange") == nil || boltFindProfileOperator(summary.Profile(), "Sort") != nil {
			t.Fatalf("PROFILE %s did not preserve the monotone index order: %#v", function, summary.Profile())
		}
	}
}

func TestBoltOptionalQuantifiedPathsJoinThreeBranchesAtSharedInteriorGroups(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()
	driver := newDriver(t, uri)
	defer driver.Close()
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer session.Close()
	created, err := session.Run(`CREATE (seed:Seed {name: "A"})-[:ANCHOR]->(b:N {name: "B"}), (:Seed {name: "X"})-[:ANCHOR]->(:N {name: "BX"}), (b)-[:R]->(m:N {name: "M"})-[:S]->(z:N {name: "Z"}), (x:N {name: "Y"})-[:T]->(m)-[:U]->(z), (y:N {name: "Q"})-[:V]->(m)-[:W]->(z)`, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := created.Consume(); err != nil {
		t.Fatal(err)
	}
	query := `CYPHER 25 MATCH (seed:Seed)-[:ANCHOR]->(b:N) OPTIONAL MATCH ((b:N)-[:R]->(m:N)-[:S]->(z:N)){1}, ((x:N)-[:T]->(m:N)-[:U]->(z:N)){1}, ((y:N)-[:V]->(m:N)-[:W]->(z:N)){1} RETURN seed.name, m[0].name, x[0].name, y[0].name ORDER BY seed.name`
	explained, err := session.Run(`EXPLAIN `+query, nil)
	if err != nil {
		t.Fatal(err)
	}
	explainSummary, err := explained.Consume()
	if err != nil {
		t.Fatal(err)
	}
	plan := explainSummary.Plan()
	if !boltPlanContainsOperator(plan, "Apply") || !boltPlanContainsOperator(plan, "Optional") ||
		boltCountPlanOperators(plan, "Repeat(Trail)") < 3 || boltPlanContainsOperator(plan, "CartesianProduct") {
		t.Fatalf("Bolt EXPLAIN lost the three-branch optional QPP join: apply=%v optional=%v repeats=%d product=%v plan=%#v",
			boltPlanContainsOperator(plan, "Apply"), boltPlanContainsOperator(plan, "Optional"),
			boltCountPlanOperators(plan, "Repeat(Trail)"), boltPlanContainsOperator(plan, "CartesianProduct"), plan)
	}
	profiled, err := session.Run(`PROFILE `+query, nil)
	if err != nil {
		t.Fatal(err)
	}
	records, err := profiled.Collect()
	want := [][]any{{"A", "M", "Y", "Q"}, {"X", nil, nil, nil}}
	if err != nil || len(records) != len(want) {
		t.Fatalf("Bolt PROFILE three-branch optional QPP rows = %#v, err=%v; want %#v", records, err, want)
	}
	for index := range want {
		if !reflect.DeepEqual(records[index].Values, want[index]) {
			t.Fatalf("Bolt PROFILE row %d = %#v, want %#v", index, records[index].Values, want[index])
		}
	}
	profileSummary, err := profiled.Consume()
	if err != nil {
		t.Fatal(err)
	}
	optional := boltFindProfileOperator(profileSummary.Profile(), "Optional")
	if optional == nil || optional.Records() != 2 || boltCountProfileOperators(optional, "Repeat(Trail)") < 3 ||
		boltProfileContainsOperator(optional, "CartesianProduct") {
		t.Fatalf("Bolt PROFILE lost a QPP branch or null extension: %#v", profileSummary.Profile())
	}
}

func TestBoltOptionalCorrelatedQuantifiedSelectorWithFixedPrefix(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()
	driver := newDriver(t, uri)
	defer driver.Close()
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer session.Close()
	created, err := session.Run(`CREATE (seed:Seed {name: "A"})-[:ANCHOR]->(b:N {name: "B"}), (:Seed {name: "X"})-[:ANCHOR]->(:N {name: "BX"}), (b)-[:R]->(a:N {name: "A1"})-[:S]->(m:N {name: "M"}), (x:N {name: "X"})-[:T]->(m)-[:U]->(y:N {name: "Y"})`, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := created.Consume(); err != nil {
		t.Fatal(err)
	}
	query := `CYPHER 25 gqlite_multi_path_selectors=true MATCH (seed:Seed)-[:ANCHOR]->(b:N) OPTIONAL MATCH p = SHORTEST 1 (b:N)-[:R]->(a:N) ((a:N)-[:S]->(m:N)){1}, q = SHORTEST 1 ((x:N)-[:T]->(m:N)-[:U]->(y:N)){1} RETURN seed.name, length(p), m[0].name, x[0].name ORDER BY seed.name`
	explained, err := session.Run(`EXPLAIN `+query, nil)
	if err != nil {
		t.Fatal(err)
	}
	explainSummary, err := explained.Consume()
	if err != nil {
		t.Fatal(err)
	}
	optional := boltFindPlanOperator(explainSummary.Plan(), "Optional")
	if optional == nil || boltFindPlanOperator(optional, "Expand(All)") == nil ||
		boltFindPlanOperator(optional, "Repeat(Trail)") == nil ||
		boltCountPlanOperators(optional, "StatefulShortestPath(All)") < 2 ||
		boltPlanContainsOperator(optional, "CartesianProduct") {
		t.Fatalf("Bolt EXPLAIN did not preserve fixed-prefix correlation and selection inside OPTIONAL: optional=%v expand=%d repeat=%d selected=%d plan=%#v", optional != nil, boltCountPlanOperators(optional, "Expand(All)"), boltCountPlanOperators(optional, "Repeat(Trail)"), boltCountPlanOperators(optional, "StatefulShortestPath(All)"), explainSummary.Plan())
	}
	profiled, err := session.Run(`PROFILE `+query, nil)
	if err != nil {
		t.Fatal(err)
	}
	records, err := profiled.Collect()
	want := [][]any{{"A", int64(2), "M", "X"}, {"X", nil, nil, nil}}
	if err != nil || len(records) != len(want) {
		t.Fatalf("Bolt PROFILE prefixed optional selector rows = %#v, err=%v; want %#v", records, err, want)
	}
	for index := range want {
		if !reflect.DeepEqual(records[index].Values, want[index]) {
			t.Fatalf("Bolt PROFILE row %d = %#v, want %#v", index, records[index].Values, want[index])
		}
	}
	profileSummary, err := profiled.Consume()
	if err != nil {
		t.Fatal(err)
	}
	optionalProfile := boltFindProfileOperator(profileSummary.Profile(), "Optional")
	if optionalProfile == nil || optionalProfile.Records() != 2 ||
		boltCountProfileOperators(optionalProfile, "StatefulShortestPath(All)") < 2 ||
		boltProfileContainsOperator(optionalProfile, "CartesianProduct") {
		t.Fatalf("Bolt PROFILE lost prefixed selector work or null extension: %#v", profileSummary.Profile())
	}
}

func TestBoltOptionalCorrelatedMixedFixedAndQuantifiedSelectors(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()
	driver := newDriver(t, uri)
	defer driver.Close()
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer session.Close()
	created, err := session.Run(`CREATE (seed:Seed {name: "A"})-[:ANCHOR]->(b:N {name: "B"}), (:Seed {name: "X"})-[:ANCHOR]->(:N {name: "BX"}), (b)-[:R]->(a:N {name: "A1"})-[:S]->(m:N {name: "M"}), (x:N {name: "X"})-[:T]->(m)-[:U]->(y:N {name: "Y"})`, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := created.Consume(); err != nil {
		t.Fatal(err)
	}
	query := `CYPHER 25 gqlite_multi_path_selectors=true MATCH (seed:Seed)-[:ANCHOR]->(b:N) OPTIONAL MATCH (b:N)-[:R]->(a:N), p = SHORTEST 1 ((a:N)-[:S]->(m:N)){1}, q = SHORTEST 1 ((x:N)-[:T]->(m:N)-[:U]->(y:N)){1} RETURN seed.name, length(p), length(q), m[0].name, x[0].name ORDER BY seed.name`
	explained, err := session.Run(`EXPLAIN `+query, nil)
	if err != nil {
		t.Fatal(err)
	}
	explainSummary, err := explained.Consume()
	if err != nil {
		t.Fatal(err)
	}
	optional := boltFindPlanOperator(explainSummary.Plan(), "Optional")
	if optional == nil || boltFindPlanOperator(optional, "Expand(All)") == nil ||
		boltCountPlanOperators(optional, "Repeat(Trail)") < 2 ||
		boltCountPlanOperators(optional, "StatefulShortestPath(All)") < 2 ||
		boltPlanContainsOperator(optional, "CartesianProduct") {
		t.Fatalf("Bolt EXPLAIN did not keep mixed fixed/QPP selectors under OPTIONAL: %#v", explainSummary.Plan())
	}
	profiled, err := session.Run(`PROFILE `+query, nil)
	if err != nil {
		t.Fatal(err)
	}
	records, err := profiled.Collect()
	want := [][]any{{"A", int64(1), int64(2), "M", "X"}, {"X", nil, nil, nil, nil}}
	if err != nil || len(records) != len(want) {
		t.Fatalf("Bolt PROFILE mixed fixed/QPP selector rows = %#v, err=%v; want %#v", records, err, want)
	}
	for index := range want {
		if !reflect.DeepEqual(records[index].Values, want[index]) {
			t.Fatalf("Bolt PROFILE row %d = %#v, want %#v", index, records[index].Values, want[index])
		}
	}
	profileSummary, err := profiled.Consume()
	if err != nil {
		t.Fatal(err)
	}
	optionalProfile := boltFindProfileOperator(profileSummary.Profile(), "Optional")
	if optionalProfile == nil || optionalProfile.Records() != 2 ||
		boltCountProfileOperators(optionalProfile, "Repeat(Trail)") < 2 ||
		boltCountProfileOperators(optionalProfile, "StatefulShortestPath(All)") < 2 ||
		boltProfileContainsOperator(optionalProfile, "CartesianProduct") {
		t.Fatalf("Bolt PROFILE lost mixed correlated selector work or null extension: %#v", profileSummary.Profile())
	}
}

func TestBoltOptionalCorrelatedQuantifiedSelectorSubpathPredicateAtInteriorGroup(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()
	driver := newDriver(t, uri)
	defer driver.Close()
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer session.Close()
	created, err := session.Run(`CREATE (seed:Seed {name: "A"})-[:ANCHOR]->(b:N {name: "B"}), (:Seed {name: "X"})-[:ANCHOR]->(:N {name: "BX"}), (b)-[:R]->(a:N {name: "A1"})-[:S]->(m:N {name: "M"}), (x:N {name: "X"})-[:T]->(m)-[:U]->(y:N {name: "Y"})`, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := created.Consume(); err != nil {
		t.Fatal(err)
	}
	query := `CYPHER 25 gqlite_multi_path_selectors=true MATCH (seed:Seed)-[:ANCHOR]->(b:N) OPTIONAL MATCH (b:N)-[:R]->(a:N), p = SHORTEST 1 ((a:N)-[:S]->(m:N)){1}, q = SHORTEST 1 (candidate = ((x:N)-[:T]->(m:N)-[:U]->(y:N)){1} WHERE length(candidate) = 2) RETURN seed.name, length(p), length(q), m[0].name, x[0].name ORDER BY seed.name`
	explained, err := session.Run(`EXPLAIN `+query, nil)
	if err != nil {
		t.Fatal(err)
	}
	explainSummary, err := explained.Consume()
	if err != nil {
		t.Fatal(err)
	}
	optional := boltFindPlanOperator(explainSummary.Plan(), "Optional")
	if optional == nil || boltCountPlanOperators(optional, "Repeat(Trail)") < 2 ||
		boltCountPlanOperators(optional, "StatefulShortestPath(All)") < 2 ||
		boltPlanContainsOperator(optional, "CartesianProduct") {
		t.Fatalf("Bolt EXPLAIN lost the interior-group pre-filter selector: %#v", explainSummary.Plan())
	}
	profiled, err := session.Run(`PROFILE `+query, nil)
	if err != nil {
		t.Fatal(err)
	}
	records, err := profiled.Collect()
	want := [][]any{{"A", int64(1), int64(2), "M", "X"}, {"X", nil, nil, nil, nil}}
	if err != nil || len(records) != len(want) {
		t.Fatalf("Bolt PROFILE interior-group pre-filter rows = %#v, err=%v; want %#v", records, err, want)
	}
	for index := range want {
		if !reflect.DeepEqual(records[index].Values, want[index]) {
			t.Fatalf("Bolt PROFILE row %d = %#v, want %#v", index, records[index].Values, want[index])
		}
	}
}

func TestBoltOptionalQuantifiedShortestPathKeepsSelectorInsideOptional(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()
	driver := newDriver(t, uri)
	defer driver.Close()
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer session.Close()
	seed, err := session.Run(`CREATE (seed:Seed {name: "A"})-[:ANCHOR]->(start:N {name: "A"}), (:Seed {name: "X"})-[:ANCHOR]->(:N {name: "X"}), (start)-[:R]->(target:N {name: "D"}), (start)-[:R]->(middle:N {name: "M"})-[:R]->(target)`, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := seed.Consume(); err != nil {
		t.Fatal(err)
	}
	query := `CYPHER 25 MATCH (seed:Seed)-[:ANCHOR]->(b:N) OPTIONAL MATCH p = SHORTEST 1 ((b:N)-[:R]->(m:N)){1,2} RETURN seed.name, length(p), m[0].name ORDER BY seed.name, m[0].name`
	explained, err := session.Run(`EXPLAIN `+query, nil)
	if err != nil {
		t.Fatal(err)
	}
	explainSummary, err := explained.Consume()
	if err != nil {
		t.Fatal(err)
	}
	optionalPlan := boltFindPlanOperator(explainSummary.Plan(), "Optional")
	if optionalPlan == nil || boltFindPlanOperator(optionalPlan, "StatefulShortestPath(All)") == nil ||
		boltFindPlanOperator(optionalPlan, "Repeat(Trail)") == nil {
		t.Fatalf("Bolt EXPLAIN placed shortest-path selection outside the optional branch: %#v", explainSummary.Plan())
	}
	profiled, err := session.Run(`PROFILE `+query, nil)
	if err != nil {
		t.Fatal(err)
	}
	records, err := profiled.Collect()
	want := [][]any{{"A", int64(1), "D"}, {"A", int64(1), "M"}, {"X", nil, nil}}
	if err != nil || len(records) != len(want) {
		t.Fatalf("Bolt PROFILE optional shortest rows = %#v, err=%v; want %#v", records, err, want)
	}
	for index := range want {
		if !reflect.DeepEqual(records[index].Values, want[index]) {
			t.Fatalf("Bolt PROFILE optional shortest row %d = %#v, want %#v", index, records[index].Values, want[index])
		}
	}
	profileSummary, err := profiled.Consume()
	if err != nil {
		t.Fatal(err)
	}
	optionalProfile := boltFindProfileOperator(profileSummary.Profile(), "Optional")
	if optionalProfile == nil || optionalProfile.Records() != 3 || !boltProfileContainsOperator(optionalProfile, "StatefulShortestPath(All)") {
		t.Fatalf("Bolt PROFILE lost shortest-path work or optional null extension: %#v", profileSummary.Profile())
	}
}

func TestBoltHomeGraphPrivilegeSelectorPersistsOnStandaloneFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "home-graph-privilege.gqlite")
	open := func() *db.DB {
		t.Helper()
		database, err := db.OpenSingleFile(path)
		if err != nil {
			t.Fatalf("open standalone file: %v", err)
		}
		return database
	}
	start := func(database *db.DB) (*Server, net.Listener, string) {
		t.Helper()
		server := NewServerWithUsers(database, "gql", map[string]User{
			"admin": {Password: "admin-secret", Roles: []string{"admin"}},
		})
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatalf("listen: %v", err)
		}
		go server.Serve(listener)
		return server, listener, fmt.Sprintf("bolt://127.0.0.1:%d", listener.Addr().(*net.TCPAddr).Port)
	}
	openDriver := func(uri, username, password string) neo4j.Driver {
		t.Helper()
		driver, err := neo4j.NewDriver(uri, neo4j.BasicAuth(username, password, ""))
		if err != nil {
			t.Fatalf("create %s Bolt driver: %v", username, err)
		}
		if err := driver.VerifyConnectivity(); err != nil {
			_ = driver.Close()
			t.Fatalf("connect %s Bolt driver: %v", username, err)
		}
		return driver
	}
	queryRows := func(driver neo4j.Driver, query string) [][]any {
		t.Helper()
		session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
		defer session.Close() //nolint:errcheck
		result, err := session.Run(query, nil)
		if err != nil {
			t.Fatalf("run %q: %v", query, err)
		}
		records, err := result.Collect()
		if err != nil {
			t.Fatalf("collect %q: %v", query, err)
		}
		rows := make([][]any, len(records))
		for index, record := range records {
			rows[index] = record.Values
		}
		return rows
	}
	runAdmin := func(driver neo4j.Driver, query string) error {
		session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
		defer session.Close() //nolint:errcheck
		result, err := session.Run(query, nil)
		if err != nil {
			return err
		}
		_, err = result.Consume()
		return err
	}

	database := open()
	if _, err := database.Query(`CREATE (:HomeScoped {name: 'home-visible'}), (:OtherScoped {name: 'outside-selector'})`); err != nil {
		_ = database.Close()
		t.Fatal(err)
	}
	_, listener, uri := start(database)
	admin := openDriver(uri, "admin", "admin-secret")
	for _, statement := range []string{
		"CREATE ROLE home_reader",
		"CREATE USER home_alice SET PASSWORD 'alice-secret' CHANGE NOT REQUIRED",
		"GRANT ROLE home_reader TO home_alice",
		"GRANT MATCH ON HOME GRAPH FOR (n:HomeScoped) TO home_reader",
	} {
		session := admin.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
		result, err := session.Run(statement, nil)
		if err == nil {
			_, err = result.Consume()
		}
		_ = session.Close()
		if err != nil {
			_ = admin.Close()
			_ = listener.Close()
			_ = database.Close()
			t.Fatalf("admin query %q: %v", statement, err)
		}
	}
	alice := openDriver(uri, "home_alice", "alice-secret")
	if got, want := queryRows(alice, `MATCH (n:HomeScoped) RETURN n.name`), [][]any{{"home-visible"}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("HOME GRAPH grant rows = %#v, want %#v", got, want)
	}
	if got := queryRows(alice, `MATCH (n:OtherScoped) RETURN n.name`); len(got) != 0 {
		t.Fatalf("ungranted HOME GRAPH selector rows = %#v, want no visible rows", got)
	}
	if err := runAdmin(admin, "DENY MATCH ON HOME GRAPH FOR (n:HomeScoped) TO home_reader"); err != nil {
		t.Fatalf("deny HOME GRAPH selector: %v", err)
	}
	assertQueryDenied := func(driver neo4j.Driver, query string) {
		t.Helper()
		session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
		defer session.Close() //nolint:errcheck
		result, err := session.Run(query, nil)
		if err == nil {
			_, err = result.Consume()
		}
		if err == nil {
			t.Fatalf("explicitly denied query %q unexpectedly succeeded", query)
		}
	}
	assertQueryDenied(alice, `MATCH (n:HomeScoped) RETURN n.name`)
	_ = alice.Close()
	_ = admin.Close()
	_ = listener.Close()
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}

	database = open()
	_, listener, uri = start(database)
	defer listener.Close()
	defer database.Close() //nolint:errcheck
	admin = openDriver(uri, "admin", "admin-secret")
	defer admin.Close()
	alice = openDriver(uri, "home_alice", "alice-secret")
	defer alice.Close()
	assertQueryDenied(alice, `MATCH (n:HomeScoped) RETURN n.name`)
	if err := runAdmin(admin, "REVOKE DENY MATCH ON HOME GRAPH FOR (n:HomeScoped) FROM home_reader"); err != nil {
		t.Fatalf("revoke HOME GRAPH selector deny: %v", err)
	}
	if got, want := queryRows(alice, `MATCH (n:HomeScoped) RETURN n.name`), [][]any{{"home-visible"}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("REVOKE DENY did not restore persisted HOME GRAPH grant: %#v, want %#v", got, want)
	}
}

func TestBoltShowPipelineDefersUserFunctionPrivilegeUntilEvaluation(t *testing.T) {
	const functionName = "app.boltShowFilterAuthorizationProbe"
	var calls atomic.Int64
	cypher.UnregisterUserFunction(functionName)
	t.Cleanup(func() { cypher.UnregisterUserFunction(functionName) })
	if err := cypher.RegisterUserFunction(functionName, "", functionName+"(value :: STRING) :: BOOLEAN", "BOOLEAN", 1, 1, nil,
		func(args []any) (any, error) {
			calls.Add(1)
			return args[0] == "bolt_show_udf_probe", nil
		}); err != nil {
		t.Fatal(err)
	}
	database, err := db.OpenSingleFile(filepath.Join(t.TempDir(), "show-udf-authorization.gqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	if _, err := database.Query(`CREATE RANGE INDEX bolt_show_udf_probe FOR (n:BoltShowUDFProbe) ON (n.value)`); err != nil {
		t.Fatal(err)
	}
	server := NewServerWithUsers(database, "GrafQLite 1.0", map[string]User{
		"admin": {Password: "admin-secret", Roles: []string{"admin"}},
		"alice": {Password: "alice-secret", Roles: []string{"show_filter_reader"}},
	})
	server.rolePrivileges["public"] = nil // remove PUBLIC's default UDF execution grant
	server.rolePrivileges["show_filter_reader"] = []Privilege{
		{Effect: "GRANT", Scope: "DATABASE", Graph: "gql", Action: "ACCESS"},
		{Effect: "GRANT", Scope: "DATABASE", Graph: "gql", Action: "SHOW INDEX"},
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go server.Serve(listener)
	t.Cleanup(func() { _ = listener.Close() })
	driver, err := neo4j.NewDriver(fmt.Sprintf("bolt://127.0.0.1:%d", listener.Addr().(*net.TCPAddr).Port), neo4j.BasicAuth("alice", "alice-secret", ""))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = driver.Close() })
	if err := driver.VerifyConnectivity(); err != nil {
		t.Fatal(err)
	}
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer session.Close()
	query := `SHOW INDEXES YIELD name WHERE app.boltShowFilterAuthorizationProbe(name) RETURN name`
	result, err := session.Run(query, nil)
	if err == nil {
		_, err = result.Consume()
	}
	neoError, ok := err.(*neo4j.Neo4jError)
	if !ok || neoError.Code != "Neo.ClientError.Security.Forbidden" {
		t.Fatalf("SHOW filter without UDF privilege error = %v, want Security.Forbidden", err)
	}
	if got := calls.Load(); got != 0 {
		t.Fatalf("unauthorized SHOW filter invoked UDF %d times, want zero", got)
	}
	server.rolePrivileges["show_filter_reader"] = append(server.rolePrivileges["show_filter_reader"], Privilege{
		Effect: "GRANT", Scope: "DBMS", Action: "EXECUTE USER DEFINED FUNCTION " + functionName,
	})
	result, err = session.Run(query, nil)
	if err != nil {
		t.Fatalf("SHOW filter with UDF privilege: %v", err)
	}
	records, err := result.Collect()
	if err != nil || len(records) != 1 || records[0].Values[0] != "bolt_show_udf_probe" {
		t.Fatalf("authorized SHOW filter records = %#v, err=%v", records, err)
	}
	if got := calls.Load(); got != 3 {
		t.Fatalf("authorized SHOW filter invoked UDF %d times, want once per catalog row (3)", got)
	}
}

func assertVal(t *testing.T, got any, want any) {
	t.Helper()
	if got != want {
		t.Errorf("value mismatch: got %#v (%T), want %#v (%T)", got, got, want, want)
	}
}

func assertFloat(t *testing.T, got any, want float64) {
	t.Helper()
	f, ok := got.(float64)
	if !ok || f != want {
		t.Errorf("float mismatch: got %#v (%T), want %v", got, got, want)
	}
}
