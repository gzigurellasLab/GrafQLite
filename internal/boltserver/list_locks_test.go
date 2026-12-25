package boltserver

import (
	"fmt"
	"net"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/db"
	neo4j "github.com/neo4j/neo4j-go-driver/v5/neo4j"
)

func TestBoltDatabaseListLocksTracksExplicitTransaction(t *testing.T) {
	database, err := db.OpenSingleFile(filepath.Join(t.TempDir(), "bolt-locks.gqlite"))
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
	t.Cleanup(func() {
		_ = listener.Close()
		_ = database.Close()
	})

	uri := fmt.Sprintf("bolt://%s", listener.Addr())
	driver, err := neo4j.NewDriver(uri, neo4j.BasicAuth("admin", "admin-secret", ""))
	if err != nil {
		t.Fatal(err)
	}
	defer driver.Close()

	writer := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer writer.Close()
	observer := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer observer.Close()
	tx, err := writer.BeginTransaction()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	created, err := tx.Run(`CREATE (n:LockListProbe) RETURN id(n) AS nodeId`, nil)
	if err != nil {
		t.Fatal(err)
	}
	createdRecords, err := created.Collect()
	if err != nil || len(createdRecords) != 1 {
		t.Fatalf("create records=%#v err=%v", createdRecords, err)
	}
	nodeID, ok := createdRecords[0].Get("nodeId")
	if !ok {
		t.Fatal("create result lacks nodeId")
	}

	transactions, err := observer.Run(`SHOW TRANSACTIONS YIELD transactionId, currentQuery WHERE currentQuery STARTS WITH 'CREATE (n:LockListProbe)' RETURN transactionId`, nil)
	if err != nil {
		t.Fatal(err)
	}
	transactionRecords, err := transactions.Collect()
	if err != nil || len(transactionRecords) != 1 {
		t.Fatalf("matching transactions=%#v err=%v", transactionRecords, err)
	}
	transactionID, ok := transactionRecords[0].Get("transactionId")
	if !ok {
		t.Fatal("SHOW TRANSACTIONS result lacks transactionId")
	}

	listed, err := observer.Run(`CALL db.listLocks() YIELD mode, resourceType, resourceId, transactionId RETURN mode, resourceType, resourceId, transactionId`, nil)
	if err != nil {
		t.Fatalf("CALL db.listLocks() over Bolt: %v", err)
	}
	lockRecords, err := listed.Collect()
	if err != nil || len(lockRecords) != 1 {
		t.Fatalf("lock records=%#v err=%v; want one node lock", lockRecords, err)
	}
	lock := lockRecords[0]
	for key, want := range map[string]any{
		"mode": "EXCLUSIVE", "resourceType": "NODE", "resourceId": nodeID, "transactionId": transactionID,
	} {
		got, exists := lock.Get(key)
		if !exists || fmt.Sprint(got) != fmt.Sprint(want) {
			t.Errorf("lock %s = %#v (present=%t), want %#v", key, got, exists, want)
		}
	}

	queryIDs, err := observer.Run(`SHOW TRANSACTIONS YIELD currentQueryId, currentQuery WHERE currentQuery STARTS WITH 'CREATE (n:LockListProbe)' RETURN currentQueryId`, nil)
	if err != nil {
		t.Fatal(err)
	}
	queryIDRecords, err := queryIDs.Collect()
	if err != nil || len(queryIDRecords) != 1 {
		t.Fatalf("matching query IDs=%#v err=%v", queryIDRecords, err)
	}
	queryID, ok := queryIDRecords[0].Get("currentQueryId")
	if !ok {
		t.Fatal("SHOW TRANSACTIONS result lacks currentQueryId")
	}
	active, err := observer.Run(`CALL dbms.listActiveLocks($queryId) YIELD mode, resourceType, resourceId RETURN mode, resourceType, resourceId`, map[string]any{"queryId": queryID})
	if err != nil {
		t.Fatalf("CALL dbms.listActiveLocks() over Bolt: %v", err)
	}
	activeRecords, err := active.Collect()
	if err != nil || len(activeRecords) != 1 {
		t.Fatalf("active lock records=%#v err=%v; want one node lock", activeRecords, err)
	}
	activeResourceID, ok := activeRecords[0].Get("resourceId")
	if !ok || fmt.Sprint(activeResourceID) != fmt.Sprint(nodeID) {
		t.Fatalf("active lock resourceId=%#v (present=%t), want %v", activeResourceID, ok, nodeID)
	}
	wrongQuery, err := observer.Run(`CALL dbms.listActiveLocks('gql-query-not-the-writer') YIELD mode RETURN mode`, nil)
	if err != nil {
		t.Fatal(err)
	}
	wrongRecords, err := wrongQuery.Collect()
	if err != nil || len(wrongRecords) != 0 {
		t.Fatalf("unrelated query active locks=%#v err=%v; want none", wrongRecords, err)
	}

	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	listed, err = observer.Run(`CALL db.listLocks() YIELD mode RETURN mode`, nil)
	if err != nil {
		t.Fatal(err)
	}
	lockRecords, err = listed.Collect()
	if err != nil || len(lockRecords) != 0 {
		t.Fatalf("locks after rollback=%#v err=%v; want none", lockRecords, err)
	}
	active, err = observer.Run(`CALL dbms.listActiveLocks($queryId) YIELD mode RETURN mode`, map[string]any{"queryId": queryID})
	if err != nil {
		t.Fatal(err)
	}
	activeRecords, err = active.Collect()
	if err != nil || len(activeRecords) != 0 {
		t.Fatalf("active locks after rollback=%#v err=%v; want none", activeRecords, err)
	}

	tx, err = writer.BeginTransaction()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	relationshipQuery := `CREATE (a)-[r:LockListProbe]->(b) RETURN id(a) AS startId, id(b) AS endId, id(r) AS relationshipId`
	createdRelationship, err := tx.Run(relationshipQuery, nil)
	if err != nil {
		t.Fatal(err)
	}
	relationshipRecords, err := createdRelationship.Collect()
	if err != nil || len(relationshipRecords) != 1 {
		t.Fatalf("created relationship records=%#v err=%v", relationshipRecords, err)
	}
	startID, _ := relationshipRecords[0].Get("startId")
	endID, _ := relationshipRecords[0].Get("endId")
	relationshipID, _ := relationshipRecords[0].Get("relationshipId")
	transactions, err = observer.Run(`SHOW TRANSACTIONS YIELD transactionId, currentQuery WHERE currentQuery STARTS WITH 'CREATE (a)-[r:LockListProbe]' RETURN transactionId`, nil)
	if err != nil {
		t.Fatal(err)
	}
	transactionsRecords, err := transactions.Collect()
	if err != nil || len(transactionsRecords) != 1 {
		t.Fatalf("relationship writer transactions=%#v err=%v", transactionsRecords, err)
	}
	relationshipTransactionID, _ := transactionsRecords[0].Get("transactionId")
	listed, err = observer.Run(`CALL db.listLocks() YIELD mode, resourceType, resourceId, transactionId WHERE transactionId = $tx RETURN mode, resourceType, resourceId, transactionId ORDER BY resourceType, resourceId`, map[string]any{"tx": relationshipTransactionID})
	if err != nil {
		t.Fatal(err)
	}
	relationshipLocks, err := listed.Collect()
	wantRelationshipLocks := [][]any{
		{"EXCLUSIVE", "NODE", startID, relationshipTransactionID},
		{"EXCLUSIVE", "NODE", endID, relationshipTransactionID},
		{"EXCLUSIVE", "RELATIONSHIP", relationshipID, relationshipTransactionID},
	}
	if err != nil || len(relationshipLocks) != len(wantRelationshipLocks) {
		t.Fatalf("relationship lock records=%#v err=%v; want %#v", relationshipLocks, err, wantRelationshipLocks)
	}
	var gotRelationshipLocks [][]any
	for _, record := range relationshipLocks {
		gotRelationshipLocks = append(gotRelationshipLocks, record.Values)
	}
	if !reflect.DeepEqual(gotRelationshipLocks, wantRelationshipLocks) {
		t.Fatalf("relationship locks=%#v, want %#v", gotRelationshipLocks, wantRelationshipLocks)
	}
}

func TestListActiveLocksRequiresVisibleActiveTransaction(t *testing.T) {
	database, err := db.OpenSingleFile(filepath.Join(t.TempDir(), "active-lock-visibility.gqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	server := NewServerWithUsers(database, "graphdb 1.0", map[string]User{
		"alice": {Password: "alice-secret", Roles: []string{"reader"}},
		"bob":   {Password: "bob-secret", Roles: []string{"inspector"}},
	})
	server.rolePrivileges["inspector"] = []Privilege{{
		Effect: "GRANT", Scope: "DATABASE", Graph: "gql", Action: "SHOW TRANSACTION",
	}}

	writer := &connState{connectionID: "writer-1", database: "gql", principal: "alice", roles: []string{"reader"}}
	server.updateConnection(writer)
	txn := database.BeginWorking("gql-transaction-writer-1")
	if _, err := txn.Work.AddNode([]string{"ActiveLockVisibilityProbe"}, nil); err != nil {
		t.Fatal(err)
	}
	if err := database.LockWorkingTxnWrites(txn); err != nil {
		t.Fatal(err)
	}
	defer database.ReleaseWorkingTxnLocks(txn)

	rows, err := server.listActiveLocksForQuery(&connState{database: "gql", principal: "alice", roles: []string{"reader"}}, database, "gql", "gql-query-writer-1")
	if err != nil || len(rows) != 1 {
		t.Fatalf("owner active lock rows=%#v err=%v; want one", rows, err)
	}
	rows, err = server.listActiveLocksForQuery(&connState{database: "gql", principal: "bob", roles: []string{"inspector"}}, database, "gql", "gql-query-writer-1")
	if err != nil || len(rows) != 1 {
		t.Fatalf("privileged observer lock rows=%#v err=%v; want one", rows, err)
	}
	rows, err = server.listActiveLocksForQuery(&connState{database: "gql", principal: "bob", roles: []string{"reader"}}, database, "gql", "gql-query-writer-1")
	if err != nil || len(rows) != 0 {
		t.Fatalf("unprivileged observer lock rows=%#v err=%v; want none", rows, err)
	}
	for _, queryID := range []string{"gql-query-unknown", "other-query-writer-1", "gql-query-"} {
		rows, err := server.listActiveLocksForQuery(&connState{database: "gql", principal: "bob", roles: []string{"inspector"}}, database, "gql", queryID)
		if err != nil || len(rows) != 0 {
			t.Errorf("active locks for %q = %#v err=%v; want none", queryID, rows, err)
		}
	}
}
