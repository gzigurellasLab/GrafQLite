package db

import (
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
)

func TestSingleFileListLocksReportsCurrentEntityLocks(t *testing.T) {
	path := filepath.Join(t.TempDir(), "list-locks.gqlite")
	database, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()

	created, err := database.Query(`CREATE (n:LockListingProbe) RETURN id(n)`)
	if err != nil || len(created.Rows) != 1 || len(created.Rows[0]) != 1 {
		t.Fatalf("create lock target = %#v, err=%v", created, err)
	}
	nodeID, ok := created.Rows[0][0].(int64)
	if !ok {
		t.Fatalf("node ID has type %T, want int64", created.Rows[0][0])
	}

	const transactionID = "neo4j-transaction-lock-list-test"
	owner := newWriteLockOwner()
	if _, err := database.writeLocks.acquireForTransaction(owner, []string{fmt.Sprintf("0:%d", nodeID)}, time.Second, transactionID); err != nil {
		t.Fatal(err)
	}
	want := [][]any{{"EXCLUSIVE", "NODE", nodeID, transactionID}}
	if got := database.ListLocks(); !reflect.DeepEqual(got, want) {
		t.Fatalf("ListLocks rows = %#v, want %#v", got, want)
	}
	listed, err := database.Query(`CALL db.listLocks() YIELD mode, resourceType, resourceId, transactionId RETURN mode, resourceType, resourceId, transactionId`)
	if err != nil || !reflect.DeepEqual(listed.Rows, want) {
		t.Fatalf("db.listLocks rows = %#v, err=%v; want %#v", listed.Rows, err, want)
	}

	database.writeLocks.release(owner)
	listed, err = database.Query(`CALL db.listLocks() YIELD mode, resourceType, resourceId, transactionId RETURN mode, resourceType, resourceId, transactionId`)
	if err != nil || len(listed.Rows) != 0 {
		t.Fatalf("db.listLocks after release rows = %#v, err=%v; want no locks", listed.Rows, err)
	}
}

func TestListLocksFiltersMalformedAndUnsupportedResources(t *testing.T) {
	database, err := OpenSingleFile(filepath.Join(t.TempDir(), "lock-keys.gqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()

	const transactionID = "neo4j-transaction-mixed-locks"
	owner := newWriteLockOwner()
	keys := []string{"malformed", "0:not-a-number", "9:11", "1:23"}
	if _, err := database.writeLocks.acquireForTransaction(owner, keys, time.Second, transactionID); err != nil {
		t.Fatal(err)
	}
	defer database.writeLocks.release(owner)
	want := [][]any{{"EXCLUSIVE", "RELATIONSHIP", int64(23), transactionID}}
	if got := database.listLocks(); !reflect.DeepEqual(got, want) {
		t.Fatalf("filtered lock rows = %#v, want %#v", got, want)
	}
}

func TestDatabaseTransactionIDUsesReservedContextAndBoltConnection(t *testing.T) {
	database, err := OpenSingleFile(filepath.Join(t.TempDir(), "transaction-id.gqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()

	if got := database.transactionID(cypher.Params{"__gql.connection": map[string]any{"connectionId": "bolt-7"}}); got != "neo4j-transaction-bolt-7" {
		t.Fatalf("Bolt transaction ID = %q", got)
	}
	if got := database.transactionID(cypher.Params{"__gql.databaseTransactionId": "neo4j-transaction-explicit"}); got != "neo4j-transaction-explicit" {
		t.Fatalf("reserved transaction ID = %q", got)
	}
	if got := database.transactionID(nil); !strings.HasPrefix(got, "neo4j-transaction-") {
		t.Fatalf("fallback transaction ID = %q", got)
	}
}

func TestListActiveLocksOfOneTransaction(t *testing.T) {
	database, err := OpenSingleFile(filepath.Join(t.TempDir(), "active-locks.gqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()

	ownerOne, ownerTwo := newWriteLockOwner(), newWriteLockOwner()
	if _, err := database.writeLocks.acquireForTransaction(ownerOne, []string{"0:7"}, time.Second, "neo4j-transaction-one"); err != nil {
		t.Fatal(err)
	}
	defer database.writeLocks.release(ownerOne)
	if _, err := database.writeLocks.acquireForTransaction(ownerTwo, []string{"1:9"}, time.Second, "neo4j-transaction-two"); err != nil {
		t.Fatal(err)
	}
	defer database.writeLocks.release(ownerTwo)

	want := [][]any{{"EXCLUSIVE", "NODE", int64(7)}}
	if got := database.ListActiveLocks("neo4j-transaction-one"); !reflect.DeepEqual(got, want) {
		t.Fatalf("query-specific lock rows = %#v, want %#v", got, want)
	}
	for _, transactionID := range []string{"other-transaction-one", "neo4j-transaction-", ""} {
		if got := database.ListActiveLocks(transactionID); len(got) != 0 {
			t.Errorf("listActiveLocks(%q) = %#v, want no locks", transactionID, got)
		}
	}
	wantSecond := [][]any{{"EXCLUSIVE", "RELATIONSHIP", int64(9)}}
	if got := database.ListActiveLocks("neo4j-transaction-two"); !reflect.DeepEqual(got, wantSecond) {
		t.Errorf("second query active locks = %#v, want %#v", got, wantSecond)
	}
}
