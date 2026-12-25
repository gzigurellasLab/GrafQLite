package boltserver

import (
	"fmt"
	"net"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
	neo4j "github.com/neo4j/neo4j-go-driver/v5/neo4j"
)

func TestDeprecatedListTransactionsProcedureUsesAuthorizedBoltSnapshot(t *testing.T) {
	uri, cleanup := startAuthServer(t)
	defer cleanup()
	driver, err := neo4j.NewDriver(uri, neo4j.BasicAuth("gql", "secret", ""))
	if err != nil {
		t.Fatal(err)
	}
	defer driver.Close()
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer session.Close()

	result, err := session.Run(`CALL dbms.listTransactions() YIELD transactionId, currentQuery, database RETURN transactionId, currentQuery, database`, nil)
	if err != nil {
		t.Fatalf("CALL dbms.listTransactions over Bolt: %v", err)
	}
	records, err := result.Collect()
	if err != nil || len(records) != 1 {
		t.Fatalf("dbms.listTransactions records=%#v err=%v; want current Bolt transaction", records, err)
	}
	if got := records[0].Values; len(got) != 3 || !strings.Contains(fmt.Sprint(got[0]), "gql-transaction-") ||
		!strings.Contains(fmt.Sprint(got[1]), "dbms.listTransactions") || got[2] != "gql" {
		t.Fatalf("dbms.listTransactions row=%#v; want transaction id, current query, and gql database", got)
	}
}

func TestDeprecatedKillTransactionAndQueryAliasesOverBolt(t *testing.T) {
	store, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	server := NewServerWithUsers(store, "graphdb 1.0", map[string]User{
		"admin": {Password: "admin-secret", Roles: []string{"admin"}},
	})
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		_ = store.Close()
		t.Fatal(err)
	}
	go server.Serve(listener)
	t.Cleanup(func() {
		_ = listener.Close()
		_ = store.Close()
	})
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
		yield string
		param map[string]any
		id    string
	}{
		{query: "CALL dbms.killTransaction($id)", yield: "transactionId", param: map[string]any{"id": "gql-transaction-missing"}, id: "gql-transaction-missing"},
		{query: "CALL dbms.killTransactions($ids)", yield: "transactionId", param: map[string]any{"ids": []string{"gql-transaction-missing"}}, id: "gql-transaction-missing"},
		{query: "CALL dbms.killQuery($id)", yield: "queryId", param: map[string]any{"id": "query-missing"}, id: "query-missing"},
		{query: "CALL dbms.killQueries($ids)", yield: "queryId", param: map[string]any{"ids": []string{"query-missing"}}, id: "query-missing"},
	} {
		result, err := session.Run(test.query+" YIELD "+test.yield+", username, message RETURN "+test.yield+", username, message", test.param)
		if err != nil {
			t.Fatalf("%s: %v", test.query, err)
		}
		rows, err := result.Collect()
		if err != nil || len(rows) != 1 || rows[0].Values[0] != test.id || rows[0].Values[1] != "n/a" ||
			rows[0].Values[2] != "No transaction found with this id" {
			t.Fatalf("%s rows=%#v err=%v", test.query, rows, err)
		}
	}
}

// TestExplicitTransactionRollback verifies the BEGIN / ROLLBACK and BEGIN / COMMIT protocol paths: a write made inside a
// rolled-back transaction must not persist, while one that is committed must. This exercises msgBegin/msgRollback/
// msgCommit on top of the working-copy store (no executor change).
func TestExplicitTransactionRollback(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()
	drv := newDriver(t, uri)
	defer drv.Close()

	sess := drv.NewSession(neo4j.SessionConfig{AccessMode: neo4j.AccessModeWrite})
	countProbe := func() any {
		recs := runQuery(t, drv, `MATCH (n:RollbackProbe) RETURN count(n) AS c`, nil)
		return col(t, recs[0], "c")
	}

	// BEGIN + write, then ROLLBACK → nothing persisted.
	tx, err := sess.BeginTransaction()
	if err != nil {
		t.Fatalf("begin txn: %v", err)
	}
	res, err := tx.Run(`CREATE (:RollbackProbe {x: 1})`, nil)
	if err != nil {
		t.Fatalf("run in txn: %v", err)
	}
	if _, err := res.Consume(); err != nil {
		t.Fatalf("consume in txn: %v", err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatalf("rollback: %v", err)
	}
	assertVal(t, countProbe(), int64(0))

	// BEGIN + write + COMMIT → persisted.
	tx2, err := sess.BeginTransaction()
	if err != nil {
		t.Fatalf("begin txn (commit): %v", err)
	}
	res2, err := tx2.Run(`CREATE (:RollbackProbe {x: 1})`, nil)
	if err != nil {
		t.Fatalf("run in txn (commit): %v", err)
	}
	if _, err := res2.Consume(); err != nil {
		t.Fatalf("consume in txn (commit): %v", err)
	}
	if err := tx2.Commit(); err != nil {
		t.Fatalf("commit: %v", err)
	}
	assertVal(t, countProbe(), int64(1))

	sess.Close()
}

func TestBoltImpersonationUsesDelegatedSecurityContext(t *testing.T) {
	store, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	server := NewServerWithUsers(store, "graphdb 1.0", map[string]User{
		"admin":    {Password: "admin-secret", Roles: []string{"admin"}},
		"operator": {Password: "operator-secret", Roles: []string{"impersonator"}},
		"manager":  {Password: "manager-secret", Roles: []string{"user_manager"}},
		"viewer":   {Password: "viewer-secret", Roles: []string{"viewer_read"}},
		"other":    {Password: "other-secret", Roles: []string{"viewer_read"}},
	})
	admin := &connState{principal: "admin", roles: []string{"admin"}, database: "gql"}
	for _, statement := range []string{
		"CREATE ROLE impersonator",
		"CREATE ROLE user_manager",
		"CREATE ROLE viewer_read",
		"GRANT IMPERSONATE (viewer) ON DBMS TO impersonator",
		"GRANT USER MANAGEMENT ON DBMS TO user_manager",
		"GRANT ACCESS ON DATABASE gql TO viewer_read",
		"GRANT TRAVERSE ON GRAPH gql NODES * TO viewer_read",
		"GRANT READ {name} ON GRAPH gql NODES * TO viewer_read",
	} {
		if _, handled, err := server.executeAdminQueryWithParams(admin, statement, nil); err != nil || !handled {
			t.Fatalf("admin setup %q: handled=%v err=%v", statement, handled, err)
		}
	}
	if _, err := store.Query(`CREATE (:ImpersonationProbe {name: 'visible'})`); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		_ = store.Close()
		t.Fatal(err)
	}
	go server.Serve(listener)
	t.Cleanup(func() {
		_ = listener.Close()
		_ = store.Close()
	})
	uri := fmt.Sprintf("bolt://127.0.0.1:%d", listener.Addr().(*net.TCPAddr).Port)
	driver, err := neo4j.NewDriver(uri, neo4j.BasicAuth("operator", "operator-secret", ""))
	if err != nil {
		t.Fatal(err)
	}
	defer driver.Close()
	delegated := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql", ImpersonatedUser: "viewer"})
	result, err := delegated.Run("SHOW CURRENT USER YIELD user RETURN user", nil)
	if err != nil {
		t.Fatalf("RUN as impersonated user: %v", err)
	}
	records, err := result.Collect()
	if err != nil || len(records) != 1 || records[0].Values[0] != "viewer" {
		t.Fatalf("impersonated current user records=%#v err=%v", records, err)
	}
	result, err = delegated.Run("MATCH (n:ImpersonationProbe) RETURN n.name", nil)
	if err != nil {
		t.Fatalf("RUN under impersonated graph privileges: %v", err)
	}
	records, err = result.Collect()
	if err != nil || len(records) != 1 || records[0].Values[0] != "visible" {
		t.Fatalf("impersonated graph access records=%#v err=%v", records, err)
	}
	transaction, err := delegated.BeginTransaction()
	if err != nil {
		t.Fatalf("BEGIN as impersonated user: %v", err)
	}
	result, err = transaction.Run("MATCH (n:ImpersonationProbe) RETURN n.name", nil)
	if err != nil {
		t.Fatalf("RUN in impersonated explicit transaction: %v", err)
	}
	transactionRows, err := result.Collect()
	if err != nil || len(transactionRows) != 1 || transactionRows[0].Values[0] != "visible" {
		t.Fatalf("explicit transaction delegated graph rows=%#v err=%v", transactionRows, err)
	}
	if err := transaction.Commit(); err != nil {
		t.Fatalf("COMMIT impersonated transaction: %v", err)
	}
	if err := delegated.Close(); err != nil {
		t.Fatal(err)
	}
	ordinary := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer ordinary.Close()
	result, err = ordinary.Run("SHOW CURRENT USER YIELD user RETURN user", nil)
	if err != nil {
		t.Fatalf("ordinary RUN after impersonated session: %v", err)
	}
	record, err := result.Single()
	if err != nil || record.Values[0] != "operator" {
		t.Fatalf("ordinary current user after delegation=%#v err=%v", record, err)
	}
	result, err = ordinary.Run("MATCH (n:ImpersonationProbe) RETURN n.name", nil)
	if err == nil {
		_, err = result.Consume()
	}
	if err == nil {
		t.Fatal("authenticated user inherited graph privileges from the impersonated target")
	}
	denied := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql", ImpersonatedUser: "outsider"})
	deniedResult, deniedErr := denied.Run("RETURN 1", nil)
	if deniedErr == nil {
		_, deniedErr = deniedResult.Consume()
	}
	_ = denied.Close()
	if deniedErr == nil {
		t.Fatal("impersonation of a user outside the granted selector unexpectedly succeeded")
	}

	knownButUnlisted := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql", ImpersonatedUser: "other"})
	knownButUnlistedResult, knownButUnlistedErr := knownButUnlisted.Run("RETURN 1", nil)
	if knownButUnlistedErr == nil {
		_, knownButUnlistedErr = knownButUnlistedResult.Consume()
	}
	_ = knownButUnlisted.Close()
	if knownButUnlistedErr == nil {
		t.Fatal("IMPERSONATE selector was not enforced for an existing, unlisted user")
	}

	managerDriver, err := neo4j.NewDriver(uri, neo4j.BasicAuth("manager", "manager-secret", ""))
	if err != nil {
		t.Fatal(err)
	}
	defer managerDriver.Close()
	managerAdmin := managerDriver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	managerUsers, err := managerAdmin.Run("SHOW USERS YIELD user WHERE user = 'viewer' RETURN user", nil)
	if err != nil {
		_ = managerAdmin.Close()
		t.Fatalf("USER MANAGEMENT positive control SHOW USERS: %v", err)
	}
	managerUsersRecords, err := managerUsers.Collect()
	_ = managerAdmin.Close()
	if err != nil || len(managerUsersRecords) != 1 || managerUsersRecords[0].Values[0] != "viewer" {
		t.Fatalf("USER MANAGEMENT positive control rows=%#v err=%v", managerUsersRecords, err)
	}
	managerSession := managerDriver.NewSession(neo4j.SessionConfig{DatabaseName: "gql", ImpersonatedUser: "viewer"})
	managerResult, managerErr := managerSession.Run("RETURN 1", nil)
	if managerErr == nil {
		_, managerErr = managerResult.Consume()
	}
	_ = managerSession.Close()
	if managerErr == nil {
		t.Fatal("USER MANAGEMENT unexpectedly authorized Bolt impersonation")
	}
	if _, handled, err := server.executeAdminQueryWithParams(admin, "GRANT IMPERSONATE (viewer) ON DBMS TO user_manager", nil); err != nil || !handled {
		t.Fatalf("grant explicit IMPERSONATE: handled=%v err=%v", handled, err)
	}
	managerSession = managerDriver.NewSession(neo4j.SessionConfig{DatabaseName: "gql", ImpersonatedUser: "viewer"})
	managerResult, managerErr = managerSession.Run("SHOW CURRENT USER YIELD user RETURN user", nil)
	if managerErr != nil {
		t.Fatalf("explicit IMPERSONATE grant did not authorize Bolt impersonation: %v", managerErr)
	}
	managerRecord, managerErr := managerResult.Single()
	_ = managerSession.Close()
	if managerErr != nil || managerRecord.Values[0] != "viewer" {
		t.Fatalf("explicitly impersonated current user=%#v err=%v", managerRecord, managerErr)
	}
}

func TestBoltTransactionMetadataLifecycleAndShow(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()
	driver := newDriver(t, uri)
	defer driver.Close()
	owner := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer owner.Close()
	observer := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer observer.Close()

	initial := map[string]any{"application": "driver", "sequence": int64(1)}
	tx, err := owner.BeginTransaction(neo4j.WithTxMetadata(initial))
	if err != nil {
		t.Fatalf("begin transaction with metadata: %v", err)
	}
	read := func(want map[string]any) {
		t.Helper()
		result, err := tx.Run(`CALL tx.getMetaData() YIELD metadata RETURN metadata`, nil)
		if err != nil {
			t.Fatalf("read tx metadata: %v", err)
		}
		record, err := result.Single()
		if err != nil || !reflect.DeepEqual(record.Values[0], want) {
			t.Fatalf("tx.getMetaData() = %#v, err=%v; want %#v", record, err, want)
		}
	}
	read(initial)

	updated := map[string]any{"application": "cypher", "marker": "visible", "sequence": int64(2)}
	setResult, err := tx.Run(`CALL tx.setMetaData($metadata)`, map[string]any{"metadata": updated})
	if err != nil {
		t.Fatalf("set tx metadata: %v", err)
	}
	if _, err := setResult.Consume(); err != nil {
		t.Fatalf("consume tx.setMetaData: %v", err)
	}
	read(updated)

	shown, err := observer.Run(`SHOW TRANSACTIONS YIELD metaData RETURN metaData`, nil)
	if err != nil {
		t.Fatalf("SHOW TRANSACTIONS YIELD metaData: %v", err)
	}
	showRows, err := shown.Collect()
	if err != nil {
		t.Fatalf("collect transaction metadata listing: %v", err)
	}
	found := false
	for _, row := range showRows {
		if reflect.DeepEqual(row.Values[0], updated) {
			found = true
		}
	}
	if !found {
		t.Fatalf("SHOW TRANSACTIONS did not expose updated metadata: %#v", showRows)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatalf("rollback metadata transaction: %v", err)
	}

	autocommitMetadata := map[string]any{"application": "autocommit", "sequence": int64(4)}
	autocommit, err := owner.Run(`CALL tx.getMetaData() YIELD metadata RETURN metadata`, nil, neo4j.WithTxMetadata(autocommitMetadata))
	if err != nil {
		t.Fatalf("autocommit tx metadata: %v", err)
	}
	autocommitRecord, err := autocommit.Single()
	if err != nil || !reflect.DeepEqual(autocommitRecord.Values[0], autocommitMetadata) {
		t.Fatalf("autocommit tx.getMetaData() = %#v, err=%v", autocommitRecord, err)
	}

	cleanTx, err := owner.BeginTransaction()
	if err != nil {
		t.Fatalf("begin transaction after rollback: %v", err)
	}
	cleanResult, err := cleanTx.Run(`CALL tx.getMetaData() YIELD metadata RETURN metadata`, nil)
	if err != nil {
		t.Fatalf("read metadata of new transaction: %v", err)
	}
	cleanRecord, err := cleanResult.Single()
	if err != nil || !reflect.DeepEqual(cleanRecord.Values[0], map[string]any{}) {
		t.Fatalf("new transaction metadata = %#v, err=%v; want empty map", cleanRecord, err)
	}
	if err := cleanTx.Commit(); err != nil {
		t.Fatalf("commit new metadata-free transaction: %v", err)
	}
}

func TestTemporalTransactionClockIsStableAcrossBoltStatements(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()
	driver := newDriver(t, uri)
	defer driver.Close()
	session := driver.NewSession(neo4j.SessionConfig{})
	defer session.Close()
	transaction, err := session.BeginTransaction()
	if err != nil {
		t.Fatal(err)
	}
	defer transaction.Rollback()
	readTransactionTime := func() time.Time {
		t.Helper()
		result, err := transaction.Run(`RETURN datetime.transaction('UTC') AS now`, nil)
		if err != nil {
			t.Fatal(err)
		}
		record, err := result.Single()
		if err != nil {
			t.Fatal(err)
		}
		value, ok := record.Get("now")
		if !ok {
			t.Fatal("transaction datetime was not returned")
		}
		instant, ok := value.(time.Time)
		if !ok {
			t.Fatalf("transaction datetime type = %T", value)
		}
		return instant
	}
	first := readTransactionTime()
	time.Sleep(20 * time.Millisecond)
	second := readTransactionTime()
	if !first.Equal(second) {
		t.Fatalf("transaction clock changed across statements: %s != %s", first, second)
	}
	if err := transaction.Commit(); err != nil {
		t.Fatal(err)
	}
}

func TestTransactionalSubqueryRejectedInExplicitBoltTransaction(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()
	drv := newDriver(t, uri)
	defer drv.Close()

	sess := drv.NewSession(neo4j.SessionConfig{AccessMode: neo4j.AccessModeWrite})
	defer sess.Close()
	tx, err := sess.BeginTransaction()
	if err != nil {
		t.Fatal(err)
	}
	result, runErr := tx.Run(`UNWIND [1] AS x CALL (x) { CREATE (:ExplicitBatch {value: x}) } IN TRANSACTIONS OF 1 ROW`, nil)
	if runErr == nil {
		_, runErr = result.Consume()
	}
	if runErr == nil || !strings.Contains(runErr.Error(), "only allowed in an implicit transaction") || !hasNeo4jCode(runErr, "Neo.ClientError.Statement.SemanticError") {
		_ = tx.Rollback()
		t.Fatalf("explicit transaction CALL IN TRANSACTIONS error = %v", runErr)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatalf("rollback rejected transaction: %v", err)
	}
	records := runQuery(t, drv, `MATCH (n:ExplicitBatch) RETURN count(n) AS c`, nil)
	assertVal(t, col(t, records[0], "c"), int64(0))
}

func TestTransactionalSubqueryCommitsSuccessfulBatchesOverBolt(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()
	drv := newDriver(t, uri)
	defer drv.Close()

	records := runQuery(t, drv, `UNWIND [1, 0, 2] AS x CALL (x) { CREATE (:BoltBatchCommit {value: x}) RETURN 1 / x AS quotient } IN TRANSACTIONS OF 1 ROW ON ERROR CONTINUE REPORT STATUS AS status RETURN x, quotient, status.committed ORDER BY x`, nil)
	if len(records) != 3 {
		t.Fatalf("transactional batch rows = %d, want 3", len(records))
	}
	want := []struct {
		value     int64
		committed bool
	}{
		{value: 0, committed: false},
		{value: 1, committed: true},
		{value: 2, committed: true},
	}
	for i, record := range records {
		value, _ := record.Get("x")
		committed, _ := record.Get("status.committed")
		if value != want[i].value || committed != want[i].committed {
			t.Fatalf("batch row %d = value %#v committed %#v; want %#v", i, value, committed, want[i])
		}
	}

	persisted := runQuery(t, drv, `MATCH (n:BoltBatchCommit) RETURN n.value AS value ORDER BY value`, nil)
	if len(persisted) != 2 || col(t, persisted[0], "value") != int64(1) || col(t, persisted[1], "value") != int64(2) {
		t.Fatalf("persisted successful batches = %#v; want values [1, 2]", persisted)
	}

	failureSession := drv.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	failureResult, failureErr := failureSession.Run(`UNWIND [1, 0] AS x CALL (x) { CREATE (:BoltCommittedBeforeFailure {value: x}) RETURN 1 / x AS quotient } IN TRANSACTIONS OF 1 ROW RETURN quotient`, nil)
	if failureErr == nil {
		_, failureErr = failureResult.Consume()
	}
	failureSession.Close()
	if failureErr == nil || !strings.Contains(failureErr.Error(), "Transactions committed: 1") {
		t.Fatalf("failed Bolt transactional subquery error = %v; want Transactions committed: 1", failureErr)
	}
	committedBeforeFailure := runQuery(t, drv, `MATCH (n:BoltCommittedBeforeFailure) RETURN n.value AS value`, nil)
	if len(committedBeforeFailure) != 1 || col(t, committedBeforeFailure[0], "value") != int64(1) {
		t.Fatalf("Bolt failed subquery did not preserve its earlier independent commit: %#v", committedBeforeFailure)
	}

	concurrentFailureSession := drv.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	concurrentFailureResult, concurrentFailureErr := concurrentFailureSession.Run(`UNWIND [1, 0] AS x CALL (x) { CREATE (:BoltConcurrentBatchFailure {value: x}) RETURN 1 / x AS quotient } IN 2 CONCURRENT TRANSACTIONS OF 1 ROW RETURN quotient`, nil)
	if concurrentFailureErr == nil {
		_, concurrentFailureErr = concurrentFailureResult.Consume()
	}
	concurrentFailureSession.Close()
	if concurrentFailureErr == nil || !strings.Contains(concurrentFailureErr.Error(), "division by zero") {
		t.Fatalf("failed concurrent Bolt transactional subquery error = %v; want division by zero", concurrentFailureErr)
	}
	concurrentCommitted := runQuery(t, drv, `MATCH (n:BoltConcurrentBatchFailure) RETURN n.value AS value`, nil)
	if len(concurrentCommitted) > 1 || (len(concurrentCommitted) == 1 && col(t, concurrentCommitted[0], "value") != int64(1)) {
		t.Fatalf("Bolt concurrent failure commit boundary = %#v; want at most the successful value 1 and no failed value 0", concurrentCommitted)
	}

	outerFailureSession := drv.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	outerFailureResult, outerFailureErr := outerFailureSession.Run(`UNWIND [1] AS x CALL (x) { CREATE (:BoltBatchBeforeOuterFailure {value: x}) } IN TRANSACTIONS OF 1 ROW CREATE (:BoltOuterWriteMustRollback) RETURN 1 / 0`, nil)
	if outerFailureErr == nil {
		_, outerFailureErr = outerFailureResult.Consume()
	}
	outerFailureSession.Close()
	if outerFailureErr == nil {
		t.Fatal("outer Bolt query unexpectedly succeeded after division by zero")
	}
	outerBatch := runQuery(t, drv, `MATCH (n:BoltBatchBeforeOuterFailure) RETURN count(n) AS count`, nil)
	outerWrite := runQuery(t, drv, `MATCH (n:BoltOuterWriteMustRollback) RETURN count(n) AS count`, nil)
	if col(t, outerBatch[0], "count") != int64(1) || col(t, outerWrite[0], "count") != int64(0) {
		t.Fatalf("outer Bolt failure commit boundary: transactional batch=%#v, outer write=%#v; want 1 and 0", outerBatch, outerWrite)
	}

	// Retry timeouts are statically computed value expressions. Exercise the
	// grammar and execution through the public Bolt protocol.
	retryExpression := runQuery(t, drv, `UNWIND [0] AS retryTimeout CALL (retryTimeout) { RETURN retryTimeout AS value } IN TRANSACTIONS ON ERROR RETRY 0.5 SEC RETURN value`, nil)
	if len(retryExpression) != 1 || col(t, retryExpression[0], "value") != int64(0) {
		t.Fatalf("constant retry-timeout expression over Bolt = %#v", retryExpression)
	}

	multiRowFailure := runQuery(t, drv, `UNWIND [2, 0] AS x CALL (x) { CREATE (:BoltMultiRowRollback {value: x}) RETURN 10 / x AS quotient } IN TRANSACTIONS OF 2 ROWS ON ERROR CONTINUE REPORT STATUS AS status RETURN x, status.started AS started, status.committed AS committed, status.errorMessage AS message ORDER BY x`, nil)
	if len(multiRowFailure) != 2 {
		t.Fatalf("failed multi-row batch reported %d rows, want one status per input row: %#v", len(multiRowFailure), multiRowFailure)
	}
	for _, record := range multiRowFailure {
		if col(t, record, "started") != true || col(t, record, "committed") != false || col(t, record, "message") == nil {
			t.Fatalf("failed multi-row batch status = %#v; want started, uncommitted status with error", record)
		}
	}
	rolledBack := runQuery(t, drv, `MATCH (n:BoltMultiRowRollback) RETURN count(n) AS count`, nil)
	if len(rolledBack) != 1 || col(t, rolledBack[0], "count") != int64(0) {
		t.Fatalf("failed multi-row batch leaked writes after rollback: %#v", rolledBack)
	}

	breakRows := runQuery(t, drv, `UNWIND [1, 0, 2] AS x CALL (x) { CREATE (:BoltBreakBatch {value: x}) RETURN 1 / x AS quotient } IN TRANSACTIONS OF 1 ROW ON ERROR BREAK REPORT STATUS AS status RETURN x, status.started AS started, status.committed AS committed ORDER BY x`, nil)
	if len(breakRows) != 3 {
		t.Fatalf("ON ERROR BREAK rows = %d, want status rows for the completed, failed, and unstarted inputs", len(breakRows))
	}
	if col(t, breakRows[0], "x") != int64(0) || col(t, breakRows[0], "started") != true || col(t, breakRows[0], "committed") != false ||
		col(t, breakRows[1], "x") != int64(1) || col(t, breakRows[1], "started") != true || col(t, breakRows[1], "committed") != true ||
		col(t, breakRows[2], "x") != int64(2) || col(t, breakRows[2], "started") != false || col(t, breakRows[2], "committed") != false {
		t.Fatalf("ON ERROR BREAK status rows = %#v; want failed x=0, committed x=1, unstarted x=2", breakRows)
	}
	breakPersisted := runQuery(t, drv, `MATCH (n:BoltBreakBatch) RETURN n.value AS value ORDER BY value`, nil)
	if len(breakPersisted) != 1 || col(t, breakPersisted[0], "value") != int64(1) {
		t.Fatalf("ON ERROR BREAK did not stop before the third input: %#v", breakPersisted)
	}

	// Force a transient Neo4j error from inside the inner transaction. This
	// verifies that the execution retry is observable over Bolt, not merely that
	// the ON ERROR RETRY grammar parses successfully.
	var retryCalls atomic.Int64
	cypher.RegisterFn(&cypher.Procedure{
		Name: "test.transientOnceForBolt",
		Args: []cypher.ProcParam{{Name: "value", Type: "INTEGER"}},
		Outs: []cypher.ProcOut{{Name: "value", Type: "INTEGER"}},
		Fn: func(_ *cypher.Tx, args []any) ([][]any, error) {
			if retryCalls.Add(1) == 1 {
				return nil, &neo4j.Neo4jError{Code: "Neo.TransientError.Transaction.Outdated"}
			}
			return [][]any{{args[0]}}, nil
		},
	})
	retried := runQuery(t, drv, `UNWIND [7] AS x CALL (x) { CALL test.transientOnceForBolt(x) YIELD value RETURN value } IN TRANSACTIONS OF 1 ROW ON ERROR RETRY FOR 0 SECONDS RETURN x, value`, nil)
	if calls := retryCalls.Load(); calls != 2 {
		t.Fatalf("Bolt transactional retry invoked inner work %d times, want one failed attempt and one retry", calls)
	}
	if len(retried) != 1 || col(t, retried[0], "x") != int64(7) || col(t, retried[0], "value") != int64(7) {
		t.Fatalf("Bolt transactional retry result = %#v; want the successful retried row", retried)
	}
}

func TestTransactionalSubqueryReadsEarlierCommitsOverBolt(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()
	drv := newDriver(t, uri)
	defer drv.Close()

	records := runQuery(t, drv, `UNWIND [1, 2, 3] AS x CALL (x) { OPTIONAL MATCH (n:BoltReadCommittedBatch) WITH count(n) AS prior, x CREATE (:BoltReadCommittedBatch {value: x}) RETURN prior } IN TRANSACTIONS OF 1 ROW RETURN x, prior ORDER BY x`, nil)
	wantPrior := []int64{0, 1, 2}
	if len(records) != len(wantPrior) {
		t.Fatalf("read-committed batch rows = %d, want %d", len(records), len(wantPrior))
	}
	for index, record := range records {
		if got := col(t, record, "prior"); got != wantPrior[index] {
			t.Fatalf("batch %d observed %v prior writes, want %v", index+1, got, wantPrior[index])
		}
	}
	persisted := runQuery(t, drv, `MATCH (n:BoltReadCommittedBatch) RETURN count(n) AS count`, nil)
	if len(persisted) != 1 || col(t, persisted[0], "count") != int64(3) {
		t.Fatalf("read-committed batch writes were not all persisted: %#v", persisted)
	}
}

func TestTransactionalSubqueryRetryFallbackModesOverBolt(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()
	drv := newDriver(t, uri)
	defer drv.Close()

	var retryCalls atomic.Int64
	cypher.RegisterFn(&cypher.Procedure{
		Name: "test.transientAlwaysForBoltFallback",
		Args: []cypher.ProcParam{{Name: "value", Type: "INTEGER"}},
		Outs: []cypher.ProcOut{{Name: "value", Type: "INTEGER"}},
		Fn: func(_ *cypher.Tx, _ []any) ([][]any, error) {
			retryCalls.Add(1)
			return nil, &neo4j.Neo4jError{Code: "Neo.TransientError.Transaction.Outdated"}
		},
	})

	for _, test := range []struct {
		name          string
		fallback      string
		wantCalls     int64
		wantStarted   []bool
		wantCommitted []bool
	}{
		{name: "continue", fallback: "CONTINUE", wantCalls: 4, wantStarted: []bool{true, true}, wantCommitted: []bool{false, false}},
		{name: "break", fallback: "BREAK", wantCalls: 2, wantStarted: []bool{true, false}, wantCommitted: []bool{false, false}},
	} {
		t.Run(test.name, func(t *testing.T) {
			retryCalls.Store(0)
			query := `UNWIND [1, 2] AS x CALL (x) {
				CALL test.transientAlwaysForBoltFallback(x) YIELD value RETURN value
			} IN TRANSACTIONS OF 1 ROW ON ERROR RETRY FOR 0 SECONDS THEN ` + test.fallback + `
			REPORT STATUS AS status
			RETURN x, status.started AS started, status.committed AS committed,
			       status.errorMessage IS NOT NULL AS hasError ORDER BY x`
			records := runQuery(t, drv, query, nil)
			if got := retryCalls.Load(); got != test.wantCalls {
				t.Fatalf("transient procedure calls = %d, want %d", got, test.wantCalls)
			}
			if len(records) != 2 {
				t.Fatalf("fallback result rows = %#v, want one status row per input", records)
			}
			for i, record := range records {
				if col(t, record, "x") != int64(i+1) ||
					col(t, record, "started") != test.wantStarted[i] ||
					col(t, record, "committed") != test.wantCommitted[i] ||
					col(t, record, "hasError") != test.wantStarted[i] {
					t.Errorf("status row %d = %#v; want x=%d started=%t committed=%t hasError=%t", i, record, i+1, test.wantStarted[i], test.wantCommitted[i], test.wantStarted[i])
				}
			}
		})
	}
}

func TestTransactionalSubqueryRetryThenFailPreservesCommittedPrefixOverBolt(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()
	driver := newDriver(t, uri)
	defer driver.Close()

	var retryCalls atomic.Int64
	cypher.RegisterFn(&cypher.Procedure{
		Name: "test.transientOnSecondBatchForBoltFallback",
		Args: []cypher.ProcParam{{Name: "value", Type: "INTEGER"}},
		Outs: []cypher.ProcOut{{Name: "value", Type: "INTEGER"}},
		Fn: func(_ *cypher.Tx, args []any) ([][]any, error) {
			value := args[0].(int64)
			if value == 2 {
				retryCalls.Add(1)
				return nil, &neo4j.Neo4jError{Code: "Neo.TransientError.Transaction.Outdated"}
			}
			return [][]any{{value}}, nil
		},
	})

	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer session.Close()
	query := `UNWIND [1, 2, 3] AS x CALL (x) {
		CREATE (:RetryThenFailBolt {x: x})
		CALL test.transientOnSecondBatchForBoltFallback(x) YIELD value
		RETURN value
	} IN TRANSACTIONS OF 1 ROW ON ERROR RETRY FOR 0 SECONDS THEN FAIL RETURN x`
	result, err := session.Run(query, nil)
	if err == nil {
		_, err = result.Collect()
	}
	if err == nil {
		t.Fatal("RETRY THEN FAIL query succeeded after exhausting transient retries")
	}
	if !strings.Contains(err.Error(), "Transactions committed: 1") {
		t.Fatalf("RETRY THEN FAIL error over Bolt = %v, want committed-batch count", err)
	}
	if got := retryCalls.Load(); got != 2 {
		t.Fatalf("transient procedure attempts = %d, want exactly two for the failed second batch", got)
	}
	countResult, err := session.Run(`MATCH (n:RetryThenFailBolt) RETURN n.x AS x`, nil)
	if err != nil {
		t.Fatalf("read committed prefix after failed Bolt query: %v", err)
	}
	records, err := countResult.Collect()
	if err != nil || len(records) != 1 || records[0].Values[0] != int64(1) {
		t.Fatalf("RETRY THEN FAIL persisted rows=%#v err=%v; want only the first committed batch", records, err)
	}
}

func TestScopedSubqueryImportsSurviveWithOverBolt(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()
	drv := newDriver(t, uri)
	defer drv.Close()

	records := runQuery(t, drv, `CYPHER 25 UNWIND [2, 3] AS x CALL (x) { WITH 1 AS y WITH y + 1 AS z RETURN x * z AS product } RETURN product ORDER BY product`, nil)
	if len(records) != 2 || col(t, records[0], "product") != int64(4) || col(t, records[1], "product") != int64(6) {
		t.Fatalf("scope-clause imports disappeared after WITH over Bolt: %#v", records)
	}
}

func TestTerminateExplicitTransactionOverBolt(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()
	drv := newDriver(t, uri)
	defer drv.Close()

	peer := drv.NewSession(neo4j.SessionConfig{AccessMode: neo4j.AccessModeWrite})
	defer peer.Close()
	observer := drv.NewSession(neo4j.SessionConfig{AccessMode: neo4j.AccessModeRead})
	defer observer.Close()

	tx, err := peer.BeginTransaction()
	if err != nil {
		t.Fatal(err)
	}
	if result, err := tx.Run("CREATE (:TerminateProbe {value: 1})", nil); err != nil {
		t.Fatal(err)
	} else if _, err := result.Consume(); err != nil {
		t.Fatal(err)
	}

	result, err := observer.Run("SHOW TRANSACTIONS", nil)
	if err != nil {
		t.Fatal(err)
	}
	var transactionID string
	for result.Next() {
		if query, ok := result.Record().Get("currentQuery"); ok && query == "CREATE (:TerminateProbe {value: 1})" {
			value, ok := result.Record().Get("transactionId")
			if !ok {
				t.Fatal("SHOW TRANSACTIONS row has no transactionId")
			}
			transactionID, ok = value.(string)
			if !ok {
				t.Fatalf("transactionId type = %T", value)
			}
			break
		}
	}
	if err := result.Err(); err != nil {
		t.Fatal(err)
	}
	if transactionID == "" {
		t.Fatal("peer transaction was not visible in SHOW TRANSACTIONS")
	}
	filteredRows, err := observer.Run("CYPHER 25 SHOW TRANSACTIONS $ids YIELD transactionId RETURN transactionId", map[string]any{"ids": []any{transactionID, nil}})
	if err != nil {
		t.Fatalf("SHOW TRANSACTIONS with parameterized ID list: %v", err)
	}
	filteredRecord, err := filteredRows.Single()
	if err != nil || filteredRecord.Values[0] != transactionID {
		t.Fatalf("SHOW TRANSACTIONS selected row = %#v, err=%v; want %q", filteredRecord, err, transactionID)
	}
	filteredDefault, err := observer.Run("CYPHER 25 SHOW TRANSACTIONS $ids", map[string]any{"ids": []any{transactionID}})
	if err != nil {
		t.Fatalf("SHOW TRANSACTIONS parameter selector without YIELD: %v", err)
	}
	if record, err := filteredDefault.Single(); err != nil || record.Values[1] != transactionID {
		t.Fatalf("SHOW TRANSACTIONS default selector = %#v, err=%v", record, err)
	}
	terminated, err := observer.Run("TERMINATE TRANSACTION '"+transactionID+"'", nil)
	if err != nil {
		t.Fatal(err)
	}
	if record, err := terminated.Single(); err != nil {
		t.Fatal(err)
	} else if message, _ := record.Get("message"); message != "Transaction terminated." {
		t.Fatalf("termination message = %v", message)
	}
	if err := tx.Commit(); err == nil {
		t.Fatal("terminated transaction committed successfully")
	} else if neoErr, ok := err.(*neo4j.Neo4jError); !ok || neoErr.Code != "Neo.ClientError.Transaction.Terminated" {
		t.Fatalf("termination commit error = %T %v", err, err)
	}

	composedTx, err := peer.BeginTransaction()
	if err != nil {
		t.Fatal(err)
	}
	if result, err := composedTx.Run("CREATE (:ComposedTerminateProbe {value: 2})", nil); err != nil {
		t.Fatal(err)
	} else if _, err := result.Consume(); err != nil {
		t.Fatal(err)
	}
	composedTransactionID := ""
	composedTransactions, err := observer.Run("SHOW TRANSACTIONS", nil)
	if err != nil {
		t.Fatalf("SHOW TRANSACTIONS before list termination: %v", err)
	}
	for composedTransactions.Next() {
		record := composedTransactions.Record()
		if query, ok := record.Get("currentQuery"); ok && query == "CREATE (:ComposedTerminateProbe {value: 2})" {
			if value, ok := record.Get("transactionId"); ok {
				composedTransactionID, _ = value.(string)
			}
			break
		}
	}
	if err := composedTransactions.Err(); err != nil {
		t.Fatalf("consume SHOW TRANSACTIONS before list termination: %v", err)
	}
	if composedTransactionID == "" {
		t.Fatal("composed explicit transaction was not visible before list termination")
	}
	composed, err := observer.Run("CYPHER 25 SHOW TRANSACTIONS YIELD transactionId AS txId, currentQuery AS queryText WHERE queryText = 'CREATE (:ComposedTerminateProbe {value: 2})' TERMINATE TRANSACTIONS $targets YIELD message WITH txId, message UNWIND [message] AS terminationMessage RETURN txId, terminationMessage", map[string]any{"targets": []any{composedTransactionID, nil}})
	if err != nil {
		t.Fatalf("composed SHOW/TERMINATE query: %v", err)
	}
	if record, err := composed.Single(); err != nil {
		t.Fatalf("composed SHOW/TERMINATE result: %v", err)
	} else {
		if _, ok := record.Get("txId"); !ok {
			t.Fatalf("composed SHOW/TERMINATE result has no txId: %#v", record)
		}
		if message, _ := record.Get("terminationMessage"); message != "Transaction terminated." {
			t.Fatalf("composed SHOW/TERMINATE message = %v", message)
		}
	}
	if err := composedTx.Commit(); err == nil {
		t.Fatal("transaction terminated by composed command committed successfully")
	} else if neoErr, ok := err.(*neo4j.Neo4jError); !ok || neoErr.Code != "Neo.ClientError.Transaction.Terminated" {
		t.Fatalf("composed termination commit error = %T %v", err, err)
	}

	reverseTx, err := peer.BeginTransaction()
	if err != nil {
		t.Fatal(err)
	}
	defer reverseTx.Rollback()
	if result, err := reverseTx.Run("CREATE (:ReverseComposedTerminateProbe {value: 3})", nil); err != nil {
		t.Fatal(err)
	} else if _, err := result.Consume(); err != nil {
		t.Fatal(err)
	}
	reverseTransactionID := ""
	reverseTransactions, err := observer.Run("SHOW TRANSACTIONS", nil)
	if err != nil {
		t.Fatalf("SHOW TRANSACTIONS before reverse command: %v", err)
	}
	for reverseTransactions.Next() {
		record := reverseTransactions.Record()
		if query, ok := record.Get("currentQuery"); ok && query == "CREATE (:ReverseComposedTerminateProbe {value: 3})" {
			if value, ok := record.Get("transactionId"); ok {
				reverseTransactionID, _ = value.(string)
			}
			break
		}
	}
	if err := reverseTransactions.Err(); err != nil {
		t.Fatalf("consume SHOW TRANSACTIONS before reverse command: %v", err)
	}
	if reverseTransactionID == "" {
		t.Fatal("reverse-composed explicit transaction was not visible")
	}
	reverseQuery := "TERMINATE TRANSACTION '" + reverseTransactionID + "' YIELD username AS terminatedUser " +
		"SHOW TRANSACTIONS YIELD username AS showUser, transactionId AS txId " +
		"ORDER BY txId SKIP 0 LIMIT 1 " +
		"WHERE showUser = terminatedUser AND txId = $target RETURN txId, showUser AS user"
	reverseResult, err := observer.Run(reverseQuery, map[string]any{"target": reverseTransactionID})
	if err != nil {
		t.Fatalf("composed TERMINATE/SHOW query: %v", err)
	}
	reverseRecord, err := reverseResult.Single()
	if err != nil {
		t.Fatalf("composed TERMINATE/SHOW result: %v", err)
	}
	if reverseRecord.Values[0] != reverseTransactionID || reverseRecord.Values[1] == nil {
		t.Fatalf("composed TERMINATE/SHOW row = %#v", reverseRecord.Values)
	}
	if err := reverseTx.Commit(); err == nil {
		t.Fatal("transaction terminated by reverse-composed command committed successfully")
	} else if neoErr, ok := err.(*neo4j.Neo4jError); !ok || neoErr.Code != "Neo.ClientError.Transaction.Terminated" {
		t.Fatalf("reverse-composed termination commit error = %T %v", err, err)
	}

	mixedTx, err := peer.BeginTransaction()
	if err != nil {
		t.Fatal(err)
	}
	if result, err := mixedTx.Run("CREATE (:MixedChainProbe {value: 4})", nil); err != nil {
		t.Fatal(err)
	} else if _, err := result.Consume(); err != nil {
		t.Fatal(err)
	}
	mixedTransactionID := ""
	mixedRows, err := observer.Run("SHOW TRANSACTIONS", nil)
	if err != nil {
		t.Fatalf("SHOW TRANSACTIONS before mixed command chain: %v", err)
	}
	for mixedRows.Next() {
		record := mixedRows.Record()
		if query, _ := record.Get("currentQuery"); query == "CREATE (:MixedChainProbe {value: 4})" {
			if value, ok := record.Get("transactionId"); ok {
				mixedTransactionID, _ = value.(string)
			}
			break
		}
	}
	if err := mixedRows.Err(); err != nil {
		t.Fatalf("consume SHOW TRANSACTIONS before mixed command chain: %v", err)
	}
	if mixedTransactionID == "" {
		t.Fatal("mixed-chain explicit transaction was not visible")
	}
	mixedQuery := "SHOW TRANSACTIONS YIELD transactionId AS txId, currentQuery AS queryText, username AS user " +
		"WHERE queryText = 'CREATE (:MixedChainProbe {value: 4})' " +
		"TERMINATE TRANSACTIONS txId YIELD message AS terminationMessage WHERE terminationMessage IS NOT NULL " +
		"SHOW TRANSACTIONS YIELD username AS otherUser, transactionId AS otherTxId " +
		"WHERE otherUser = user AND otherTxId <> txId " +
		"RETURN txId, terminationMessage, otherTxId"
	mixedResult, err := observer.Run(mixedQuery, nil)
	if err != nil {
		t.Fatalf("composed SHOW/TERMINATE/SHOW over Bolt: %v", err)
	}
	mixedRecords, err := mixedResult.Collect()
	if err != nil || len(mixedRecords) == 0 {
		t.Fatalf("composed SHOW/TERMINATE/SHOW rows = %#v, err=%v", mixedRecords, err)
	}
	for _, record := range mixedRecords {
		if record.Values[0] != mixedTransactionID || record.Values[1] != "Transaction terminated." || record.Values[2] == mixedTransactionID {
			t.Fatalf("composed SHOW/TERMINATE/SHOW row = %#v", record.Values)
		}
	}
	if err := mixedTx.Commit(); err == nil {
		t.Fatal("transaction terminated by mixed command chain committed successfully")
	} else if neoErr, ok := err.(*neo4j.Neo4jError); !ok || neoErr.Code != "Neo.ClientError.Transaction.Terminated" {
		t.Fatalf("mixed-chain termination commit error = %T %v", err, err)
	}
}

func TestChainedShowTransactionsOverBolt(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()
	driver := newDriver(t, uri)
	defer driver.Close()
	peer := driver.NewSession(neo4j.SessionConfig{AccessMode: neo4j.AccessModeWrite})
	defer peer.Close()
	observer := driver.NewSession(neo4j.SessionConfig{AccessMode: neo4j.AccessModeRead})
	defer observer.Close()

	tx, err := peer.BeginTransaction()
	if err != nil {
		t.Fatal(err)
	}
	if result, err := tx.Run("CREATE (:ChainedShowProbe {value: 1})", nil); err != nil {
		t.Fatal(err)
	} else if _, err := result.Consume(); err != nil {
		t.Fatal(err)
	}
	rows, err := observer.Run("SHOW TRANSACTIONS", nil)
	if err != nil {
		t.Fatal(err)
	}
	transactionID := ""
	for rows.Next() {
		record := rows.Record()
		query, _ := record.Get("currentQuery")
		if query == "CREATE (:ChainedShowProbe {value: 1})" {
			if value, ok := record.Get("transactionId"); ok {
				transactionID, _ = value.(string)
			}
			break
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if transactionID == "" {
		t.Fatal("peer transaction is absent from SHOW TRANSACTIONS")
	}
	query := "SHOW TRANSACTION '" + transactionID + "' " +
		"YIELD username AS originalUser, transactionId AS originalTxId " +
		"SHOW TRANSACTIONS YIELD username AS newUser, transactionId AS txId " +
		"WHERE newUser = originalUser AND txId <> originalTxId RETURN txId, newUser AS user"
	result, err := observer.Run(query, nil)
	if err != nil {
		t.Fatalf("chained SHOW query over Bolt: %v", err)
	}
	records, err := result.Collect()
	if err != nil || len(records) == 0 {
		t.Fatalf("chained SHOW result = %#v, err=%v; want other visible transaction(s)", records, err)
	}
	for _, record := range records {
		if record.Values[0] == transactionID {
			t.Fatalf("chained SHOW returned the excluded original transaction: %#v", record.Values)
		}
		if len(record.Values) != 2 {
			t.Fatalf("chained SHOW record has unexpected projection: %#v", record.Values)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("read-only chained SHOW terminated the selected transaction: %v", err)
	}
}

func TestFindTopLevelTerminateTransactions(t *testing.T) {
	for _, test := range []struct {
		name  string
		query string
		found bool
	}{
		{name: "quoted text is ignored", query: `SHOW TRANSACTIONS YIELD currentQuery WHERE currentQuery CONTAINS 'TERMINATE TRANSACTIONS' TERMINATE TRANSACTIONS txId YIELD message RETURN message`, found: true},
		{name: "line comment is ignored", query: "SHOW TRANSACTIONS YIELD transactionId // TERMINATE TRANSACTIONS fake\n TERMINATE TRANSACTION txId YIELD message RETURN message", found: true},
		{name: "block comment is ignored", query: "SHOW TRANSACTIONS YIELD transactionId /* TERMINATE TRANSACTIONS fake */ TERMINATE TRANSACTIONS txId YIELD message RETURN message", found: true},
		{name: "word boundary is required", query: "SHOW TRANSACTIONS YIELD transactionId TERMINATEX TRANSACTIONS fake"},
		{name: "invalid transaction token then valid command", query: "SHOW TRANSACTIONS YIELD transactionId TERMINATE TRANSACTIONX TERMINATE TRANSACTION txId YIELD message RETURN message", found: true},
		{name: "bare terminate is incomplete", query: "TERMINATE"},
		{name: "no terminate command", query: "SHOW TRANSACTIONS YIELD transactionId RETURN transactionId"},
	} {
		t.Run(test.name, func(t *testing.T) {
			got := findTopLevelTerminateTransactions(test.query)
			if (got >= 0) != test.found {
				t.Fatalf("findTopLevelTerminateTransactions() = %d, found=%t; want found=%t", got, got >= 0, test.found)
			}
			if got >= 0 && !strings.HasPrefix(strings.ToUpper(test.query[got:]), "TERMINATE") {
				t.Fatalf("match starts at %q", test.query[got:])
			}
		})
	}
}

func TestFindTopLevelWordFromHandlesCypherLexicalContexts(t *testing.T) {
	for _, test := range []struct {
		name   string
		source string
	}{
		{name: "doubled single quote", source: `RETURN 'it''s RETURN' RETURN value`},
		{name: "backslash escaped quote", source: "RETURN \"escaped \\\" RETURN\" RETURN value"},
		{name: "doubled backtick", source: "RETURN `quoted``RETURN` RETURN value"},
		{name: "nested delimiters", source: `RETURN ([{"RETURN"}]) RETURN value`},
		{name: "keyword boundary", source: `RETURNING value RETURN value`},
	} {
		t.Run(test.name, func(t *testing.T) {
			got := findTopLevelWordFrom(test.source, "RETURN", len("RETURN"))
			want := strings.LastIndex(test.source, "RETURN")
			if got != want {
				t.Fatalf("findTopLevelWordFrom() = %d (%q), want %d (%q)", got, test.source[got:], want, test.source[want:])
			}
		})
	}
	if got := findTopLevelWordFrom("RETURNING value", "RETURN", 0); got != -1 {
		t.Fatalf("keyword prefix match = %d, want no match", got)
	}
}

func TestExecuteShowTerminateTransactionsSyntaxAndProjection(t *testing.T) {
	database, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	server := &Server{db: database}
	requester := &connState{database: "gql"}
	params := cypher.Params{"__gql.connections": []map[string]any{{
		"database": "gql", "connectionId": "peer-1", "username": "alice",
		"currentQuery": "CREATE (:ComposedTarget)", "queryStarted": time.Now(),
	}}}
	for _, query := range []string{
		"SHOW TRANSACTIONx YIELD transactionId TERMINATE TRANSACTIONS transactionId YIELD message RETURN message",
		"SHOW TRANSACTIONS YIELD transactionId TERMINATE TRANSACTIONS transactionId",
		"SHOW TRANSACTIONS YIELD transactionId TERMINATE TRANSACTIONS transactionId YIELD message",
		"SHOW TRANSACTIONS TERMINATE TRANSACTIONS transactionId YIELD message RETURN message",
		"SHOW TRANSACTIONS YIELD TERMINATE TRANSACTIONS transactionId YIELD message RETURN message",
		"SHOW TRANSACTIONS YIELD transactionId TERMINATE TRANSACTIONS YIELD message RETURN message",
		"SHOW TRANSACTIONS YIELD transactionId, bad field syntax TERMINATE TRANSACTIONS transactionId YIELD message RETURN message",
		"SHOW TRANSACTIONS YIELD currentQuery TERMINATE TRANSACTIONS transactionId YIELD message RETURN message",
		"SHOW TRANSACTIONS YIELD transactionId TERMINATE TRANSACTIONS transactionId YIELD message RETURN message WHERE (",
		"SHOW TRANSACTIONS YIELD transactionId WHERE 1 / 0 = 1 TERMINATE TRANSACTIONS transactionId YIELD message RETURN message",
		"SHOW TRANSACTIONS YIELD transactionId ORDER BY transactionId ASC DESC TERMINATE TRANSACTIONS transactionId YIELD message RETURN message",
		"SHOW TRANSACTIONS YIELD transactionId WHERE TERMINATE TRANSACTIONS transactionId YIELD message RETURN message",
		"SHOW TRANSACTIONS YIELD unknownColumn TERMINATE TRANSACTIONS unknownColumn YIELD message RETURN message",
		"SHOW TRANSACTIONS YIELD transactionId + 1 TERMINATE TRANSACTIONS transactionId YIELD message RETURN message",
		"SHOW TRANSACTIONS YIELD transactionId TERMINATE TRANSACTIONS transactionId + YIELD message RETURN message",
		"SHOW TRANSACTIONS YIELD transactionId TERMINATE TRANSACTIONS transactionId YIELD message + 'x' RETURN message",
		"SHOW TRANSACTIONS YIELD transactionId TERMINATE TRANSACTIONS transactionId YIELD message RETURN noSuchVariable",
		"SHOW TRANSACTIONS YIELD transactionId AS txId TERMINATE TRANSACTIONS txId YIELD message WITH txId, noSuchVariable RETURN message",
	} {
		t.Run(query, func(t *testing.T) {
			_, handled, err := server.executeShowTerminateTransactions(requester, query, params)
			if !handled || err == nil {
				t.Fatalf("executeShowTerminateTransactions() = handled %t, err %v; want handled error", handled, err)
			}
		})
	}

	query := "SHOW TRANSACTIONS YIELD transactionId AS txId, currentQuery AS queryText WHERE queryText = 'CREATE (:ComposedTarget)' TERMINATE TRANSACTIONS txId YIELD message RETURN txId, message"
	result, handled, err := server.executeShowTerminateTransactions(requester, query, params)
	if err != nil || !handled || len(result.Rows) != 1 || result.Columns[0] != "txId" || result.Columns[1] != "message" {
		t.Fatalf("composed command result=%#v handled=%t err=%v", result, handled, err)
	}
	if result.Rows[0][1] != "Transaction not found." {
		t.Fatalf("composed command message=%#v", result.Rows[0][1])
	}

	for _, test := range []struct {
		name       string
		query      string
		params     cypher.Params
		wantRows   int
		wantErr    bool
		wantTarget string
	}{
		{
			name:       "expression can select a literal id",
			query:      "SHOW TRANSACTIONS YIELD transactionId TERMINATE TRANSACTIONS 'not-an-id' YIELD transactionId, message AS terminationMessage RETURN transactionId, terminationMessage",
			wantRows:   1,
			wantTarget: "not-an-id",
		},
		{
			name:       "list expression expands ids",
			query:      "SHOW TRANSACTIONS YIELD transactionId AS txId TERMINATE TRANSACTIONS [txId, 'not-an-id'] YIELD transactionId, message RETURN transactionId, message",
			wantRows:   2,
			wantTarget: "gql-transaction-peer-1",
		},
		{
			name:       "parameterized list expression expands ids",
			query:      "SHOW TRANSACTIONS YIELD transactionId TERMINATE TRANSACTIONS $ids YIELD transactionId, message RETURN transactionId, message",
			params:     cypher.Params{"ids": []any{"literal-from-parameter", nil}, cypher.CypherVersionParam: "25"},
			wantRows:   1,
			wantTarget: "literal-from-parameter",
		},
		{
			name:       "Cypher 25 ignores null list entries",
			query:      "SHOW TRANSACTIONS YIELD transactionId AS txId TERMINATE TRANSACTIONS [null, txId, null] YIELD transactionId, message RETURN transactionId, message",
			params:     cypher.Params{cypher.CypherVersionParam: "25"},
			wantRows:   1,
			wantTarget: "gql-transaction-peer-1",
		},
		{
			name:     "Cypher 25 null scalar resolves to no ids",
			query:    "SHOW TRANSACTIONS YIELD transactionId TERMINATE TRANSACTIONS null YIELD message RETURN message",
			params:   cypher.Params{cypher.CypherVersionParam: "25"},
			wantRows: 0,
		},
		{
			name:    "Cypher 5 null scalar is a type error",
			query:   "SHOW TRANSACTIONS YIELD transactionId TERMINATE TRANSACTIONS null YIELD message RETURN message",
			wantErr: true,
		},
		{
			name:    "unprojected base column is out of scope",
			query:   "SHOW TRANSACTIONS YIELD currentQuery TERMINATE TRANSACTIONS transactionId YIELD message RETURN message",
			wantErr: true,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			mergedParams := cypher.Params{"__gql.connections": params["__gql.connections"]}
			for key, value := range test.params {
				mergedParams[key] = value
			}
			got, handled, runErr := server.executeShowTerminateTransactions(requester, test.query, mergedParams)
			if !handled {
				t.Fatal("composed transaction query was not handled")
			}
			if test.wantErr {
				if runErr == nil {
					t.Fatalf("query unexpectedly succeeded: %#v", got)
				}
				return
			}
			if runErr != nil {
				t.Fatalf("query failed: %v", runErr)
			}
			if len(got.Rows) != test.wantRows {
				t.Fatalf("row count = %d, want %d: %#v", len(got.Rows), test.wantRows, got.Rows)
			}
			if test.wantTarget != "" && !containsTransactionResult(got.Rows, test.wantTarget) {
				t.Fatalf("rows %#v do not contain transaction %q", got.Rows, test.wantTarget)
			}
		})
	}
	noMatch := strings.Replace(query, "CREATE (:ComposedTarget)", "does-not-match", 1)
	result, handled, err = server.executeShowTerminateTransactions(requester, noMatch, params)
	if err != nil || !handled || len(result.Rows) != 0 {
		t.Fatalf("filtered-out composed command result=%#v handled=%t err=%v", result, handled, err)
	}
	if _, handled, err = (&Server{}).executeShowTerminateTransactions(requester, query, params); !handled || err == nil {
		t.Fatalf("missing database should fail closed, got handled=%t err=%v", handled, err)
	}
	whereSuffix := strings.Replace(query, "YIELD message RETURN", "YIELD message WHERE message = 'Transaction not found.' RETURN", 1)
	if _, handled, err = server.executeShowTerminateTransactions(requester, whereSuffix, params); err != nil || !handled {
		t.Fatalf("final termination YIELD filter: handled=%t err=%v", handled, err)
	}
	withSuffix := strings.Replace(query, "YIELD message RETURN", "YIELD message WITH txId, message RETURN", 1)
	if got, handled, err := server.executeShowTerminateTransactions(requester, withSuffix, params); err != nil || !handled || len(got.Rows) != 1 {
		t.Fatalf("final termination YIELD WITH continuation: result=%#v handled=%t err=%v", got, handled, err)
	}
	unwindSuffix := strings.Replace(query, "YIELD message RETURN txId, message", "YIELD message UNWIND [message] AS terminationMessage RETURN txId, terminationMessage", 1)
	if got, handled, err := server.executeShowTerminateTransactions(requester, unwindSuffix, params); err != nil || !handled || len(got.Rows) != 1 || got.Rows[0][1] != "Transaction not found." {
		t.Fatalf("final termination YIELD UNWIND continuation: result=%#v handled=%t err=%v", got, handled, err)
	}
}

func TestShowTerminateWithPreflightDoesNotTerminateOnInvalidScope(t *testing.T) {
	database, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	peer := &connState{database: "gql", principal: "alice"}
	peer.txOpen.Store(true)
	server := &Server{db: database, connectionStates: map[string]*connState{"peer-1": peer}}
	requester := &connState{database: "gql", principal: "alice"}
	params := cypher.Params{"__gql.connections": []map[string]any{{
		"database": "gql", "connectionId": "peer-1", "username": "alice",
		"transactionId": "gql-transaction-peer", "currentQuery": "RETURN 1", "queryStarted": time.Now(),
	}}}
	query := "SHOW TRANSACTIONS YIELD transactionId AS txId TERMINATE TRANSACTIONS txId " +
		"YIELD message UNWIND [missingVariable] AS value RETURN value"
	preflight, parseErr := cypher.Parse("UNWIND [missingVariable] AS value RETURN value")
	if parseErr != nil {
		t.Fatal(parseErr)
	}
	if analyzeErr := cypher.AnalyzeQueryWithInitialVariables(preflight, []string{"txId", "message"}); analyzeErr == nil {
		t.Fatal("semantic analyzer accepted an unbound UNWIND variable")
	}
	if _, handled, err := server.executeShowTerminateTransactions(requester, query, params); !handled || err == nil {
		t.Fatalf("invalid UNWIND scope accepted: handled=%t err=%v", handled, err)
	}
	if peer.terminated.Load() || !peer.txOpen.Load() {
		t.Fatalf("invalid UNWIND scope was rejected only after terminating the selected transaction: terminated=%t txOpen=%t", peer.terminated.Load(), peer.txOpen.Load())
	}
}

func TestShowTerminateCreateContinuationExecutesAfterTermination(t *testing.T) {
	database, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	peer := &connState{database: "gql", principal: "alice"}
	peer.txOpen.Store(true)
	server := &Server{db: database, connectionStates: map[string]*connState{"peer-1": peer}}
	requester := &connState{database: "gql", principal: "alice"}
	params := cypher.Params{"__gql.connections": []map[string]any{{
		"database": "gql", "connectionId": "peer-1", "username": "alice",
		"transactionId": "gql-transaction-peer", "currentQuery": "RETURN 1", "queryStarted": time.Now(),
	}}}
	query := "SHOW TRANSACTIONS YIELD transactionId AS txId TERMINATE TRANSACTIONS txId " +
		"YIELD message CREATE (:TerminateContinuationProbe {txId: txId, text: message}) RETURN txId, message"
	result, handled, err := server.executeShowTerminateTransactions(requester, query, params)
	wantID := "gql-transaction-peer-1"
	if err != nil || !handled || result == nil || len(result.Rows) != 1 || result.Rows[0][0] != wantID || result.Rows[0][1] != "Transaction terminated." {
		t.Fatalf("terminating CREATE continuation result=%#v handled=%t err=%v", result, handled, err)
	}
	if !peer.terminated.Load() {
		t.Fatal("selected transaction was not terminated before the Cypher continuation completed")
	}
	created, err := database.Query("MATCH (n:TerminateContinuationProbe) RETURN n.txId AS txId, n.text AS text")
	if err != nil || len(created.Rows) != 1 || created.Rows[0][0] != wantID || created.Rows[0][1] != "Transaction terminated." {
		t.Fatalf("CREATE continuation was not persisted: rows=%#v err=%v", created.Rows, err)
	}
}

func TestExecuteTerminateShowTransactionsComposesYieldedVariables(t *testing.T) {
	database, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	peer := &connState{database: "gql", principal: "alice"}
	peer.txOpen.Store(true)
	server := &Server{db: database, connectionStates: map[string]*connState{"peer-1": peer}}
	requester := &connState{database: "gql"}
	params := cypher.Params{"__gql.connections": []map[string]any{{
		"database": "gql", "connectionId": "peer-1", "username": "alice",
		"currentQuery": "CREATE (:ComposedReverseProbe)", "queryStarted": time.Now(),
	}}}
	query := "TERMINATE TRANSACTIONS 'gql-transaction-peer-1' YIELD username AS terminatedUser " +
		"SHOW TRANSACTIONS YIELD username AS showUser, transactionId AS txId " +
		"ORDER BY txId DESC SKIP 0 LIMIT 1 " +
		"WHERE showUser = terminatedUser RETURN txId, showUser AS user"
	result, handled, err := server.executeShowTerminateTransactions(requester, query, params)
	if err != nil || !handled {
		t.Fatalf("reverse composed command result=%#v handled=%t err=%v", result, handled, err)
	}
	if !peer.terminated.Load() || len(result.Rows) != 1 || len(result.Rows[0]) != 2 || result.Rows[0][1] != "alice" {
		t.Fatalf("reverse composed command did not terminate and join the peer transaction: terminated=%t rows=%#v", peer.terminated.Load(), result.Rows)
	}
	if result.Columns[0] != "txId" || result.Columns[1] != "user" {
		t.Fatalf("reverse composed command columns=%v, want [txId user]", result.Columns)
	}
	badPeer := &connState{database: "gql", principal: "alice"}
	badPeer.txOpen.Store(true)
	server.connectionStates["peer-2"] = badPeer
	params["__gql.connections"] = []map[string]any{{
		"database": "gql", "connectionId": "peer-2", "username": "alice",
		"currentQuery": "CREATE (:ComposedReverseProbe)", "queryStarted": time.Now(),
	}}
	invalid := strings.Replace(query, "peer-1", "peer-2", 1)
	invalid = strings.Replace(invalid, "RETURN txId, showUser AS user", "RETURN noSuchVariable", 1)
	if _, handled, err := server.executeShowTerminateTransactions(requester, invalid, params); !handled || err == nil {
		t.Fatalf("invalid final projection should fail before termination: handled=%t err=%v", handled, err)
	}
	if badPeer.terminated.Load() {
		t.Fatal("invalid composed SHOW projection terminated its target transaction before validation")
	}

	target := &connState{database: "gql", principal: "alice"}
	target.txOpen.Store(true)
	server.connectionStates["peer-3"] = target
	params["__gql.connections"] = []map[string]any{{
		"database": "gql", "connectionId": "peer-3", "username": "alice",
		"currentQuery": "CREATE (:ComposedReverseProbe)", "queryStarted": time.Now(),
	}}
	id := "'gql-transaction-peer-3'"
	for _, malformed := range []string{
		"TERMINATE TRANSACTIONS YIELD username SHOW TRANSACTIONS YIELD username RETURN username",
		"TERMINATE TRANSACTIONS " + id + " SHOW TRANSACTIONS YIELD username RETURN username",
		"TERMINATE TRANSACTIONS " + id + " YIELD username SHOW TRANSACTIONS YIELD username",
		"TERMINATE TRANSACTIONS " + id + " YIELD bad selector SHOW TRANSACTIONS YIELD username RETURN username",
		"TERMINATE TRANSACTIONS " + id + " YIELD username SHOW TRANSACTIONS",
		"TERMINATE TRANSACTIONS " + id + " YIELD username SHOW TRANSACTIONS RETURN username",
		"TERMINATE TRANSACTIONS " + id + " YIELD username SHOW TRANSACTION 'other' YIELD username RETURN username",
		"TERMINATE TRANSACTIONS " + id + " YIELD username SHOW TRANSACTIONS extra YIELD username RETURN username",
		"TERMINATE TRANSACTIONS " + id + " YIELD username SHOW TRANSACTIONS YIELD bad selector RETURN username",
		"TERMINATE TRANSACTIONS " + id + " YIELD username SHOW TRANSACTIONS YIELD unknownColumn RETURN username",
		"TERMINATE TRANSACTIONS " + id + " YIELD username SHOW TRANSACTIONS YIELD username ORDER username RETURN username",
		"TERMINATE TRANSACTIONS " + id + " YIELD username AS transactionId SHOW TRANSACTIONS YIELD username RETURN username",
		"TERMINATE TRANSACTIONS " + id + " YIELD username SHOW TRANSACTIONS YIELD username RETURN noSuchVariable",
		"TERMINATE TRANSACTIONS " + id + " YIELD username SHOW TRANSACTIONS YIELD username WHERE ( RETURN username",
		"TERMINATE TRANSACTIONS " + id + " YIELD username SHOW TRANSACTIONS YIELD username, username RETURN username",
		"TERMINATE TRANSACTIONS 123 YIELD username AS terminatedUser SHOW TRANSACTIONS YIELD username RETURN username",
	} {
		if _, handled, err := server.executeShowTerminateTransactions(requester, malformed, params); !handled || err == nil {
			t.Errorf("malformed composed command was not rejected: handled=%t err=%v query=%q", handled, err, malformed)
		}
	}
	if target.terminated.Load() {
		t.Fatal("invalid composed transaction syntax terminated its target")
	}
	if _, handled, err := server.executeTerminateThenShowTransactions(requester,
		"TERMINATE garbage 'gql-transaction-peer-3' YIELD username SHOW TRANSACTIONS YIELD username RETURN username", params); !handled || err == nil {
		t.Fatalf("invalid TERMINATE header should fail closed: handled=%t err=%v", handled, err)
	}
	if _, handled, err := (&Server{}).executeShowTerminateTransactions(requester,
		"TERMINATE TRANSACTIONS "+id+" YIELD username SHOW TRANSACTIONS YIELD username RETURN username", params); !handled || err == nil {
		t.Fatalf("missing single-file database should fail closed: handled=%t err=%v", handled, err)
	}
}

func TestExecuteShowTerminateTransactionsOrdersAndPaginatesTargets(t *testing.T) {
	database, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	connections := map[string]*connState{}
	rows := make([]map[string]any, 0, 3)
	for _, item := range []struct{ id, query string }{
		{"peer-a", "query-c"},
		{"peer-b", "query-a"},
		{"peer-c", "query-b"},
	} {
		state := &connState{database: "gql", principal: "alice"}
		state.txOpen.Store(true)
		connections[item.id] = state
		rows = append(rows, map[string]any{
			"database": "gql", "connectionId": item.id, "username": "alice",
			"currentQuery": item.query, "queryStarted": time.Now(),
		})
	}
	server := &Server{db: database, connectionStates: connections}
	requester := &connState{database: "gql", principal: "admin", roles: []string{"admin"}}
	params := cypher.Params{"__gql.connections": rows}
	invalid := "SHOW TRANSACTIONS YIELD transactionId AS txId, currentQuery AS queryText " +
		"ORDER BY queryText ASC DESC TERMINATE TRANSACTIONS txId YIELD message RETURN txId, message"
	if _, handled, err := server.executeShowTerminateTransactions(requester, invalid, params); !handled || err == nil {
		t.Fatalf("invalid SHOW ordering should fail before termination: handled=%t err=%v", handled, err)
	}
	for id, state := range connections {
		if state.terminated.Load() {
			t.Fatalf("invalid SHOW ordering terminated %s", id)
		}
	}
	query := "SHOW TRANSACTIONS YIELD transactionId AS txId, currentQuery AS queryText " +
		"ORDER BY queryText SKIP 1 LIMIT 1 WHERE queryText = 'query-b' " +
		"TERMINATE TRANSACTIONS txId YIELD transactionId, message RETURN transactionId, message"
	result, handled, err := server.executeShowTerminateTransactions(requester, query, params)
	if err != nil || !handled {
		t.Fatalf("composed SHOW modifiers result=%#v handled=%t err=%v", result, handled, err)
	}
	if len(result.Rows) != 1 || result.Rows[0][0] != "gql-transaction-peer-c" ||
		result.Rows[0][1] != "Transaction terminated." {
		t.Fatalf("ORDER BY/SKIP/LIMIT/WHERE selected unexpected targets: %#v", result.Rows)
	}
	if !connections["peer-c"].terminated.Load() || connections["peer-a"].terminated.Load() || connections["peer-b"].terminated.Load() {
		t.Fatalf("modifier pipeline terminated the wrong transactions: a=%t b=%t c=%t",
			connections["peer-a"].terminated.Load(), connections["peer-b"].terminated.Load(), connections["peer-c"].terminated.Load())
	}
	whereBeforePage := "SHOW TRANSACTIONS YIELD transactionId AS txId, currentQuery AS queryText " +
		"WHERE queryText = 'query-c' ORDER BY queryText SKIP 0 LIMIT 1 " +
		"TERMINATE TRANSACTIONS txId YIELD transactionId, message RETURN transactionId, message"
	if _, handled, err := server.executeShowTerminateTransactions(requester, whereBeforePage, params); !handled || err == nil {
		t.Fatalf("non-documented WHERE-before-page ordering should fail: handled=%t err=%v", handled, err)
	}
	if connections["peer-a"].terminated.Load() || connections["peer-b"].terminated.Load() {
		t.Fatalf("invalid WHERE-before-page syntax terminated unrelated targets: a=%t b=%t",
			connections["peer-a"].terminated.Load(), connections["peer-b"].terminated.Load())
	}
}

func TestExecuteShowShowTransactionsCarriesYieldedVariables(t *testing.T) {
	database, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	connections := map[string]*connState{}
	rows := make([]map[string]any, 0, 3)
	for _, item := range []struct{ id, user string }{
		{"peer-a", "alice"},
		{"peer-b", "alice"},
		{"peer-c", "bob"},
	} {
		state := &connState{database: "gql", principal: item.user}
		state.txOpen.Store(true)
		connections[item.id] = state
		rows = append(rows, map[string]any{
			"database": "gql", "connectionId": item.id, "username": item.user,
			"currentQuery": "RETURN '" + item.id + "'", "queryStarted": time.Now(),
		})
	}
	server := &Server{db: database, connectionStates: connections}
	requester := &connState{database: "gql", principal: "alice"}
	params := cypher.Params{"__gql.connections": rows}
	query := "SHOW TRANSACTION 'gql-transaction-peer-a' " +
		"YIELD username AS originalUser, transactionId AS originalTxId ORDER BY originalTxId DESC " +
		"SHOW TRANSACTIONS YIELD username AS newUser, transactionId AS txId " +
		"WHERE newUser = originalUser AND txId <> originalTxId " +
		"RETURN txId, newUser AS user"
	result, handled, err := server.executeAdminQueryWithParams(requester, query, params)
	if err != nil || !handled {
		t.Fatalf("chained SHOW commands result=%#v handled=%t err=%v", result, handled, err)
	}
	if len(result.Rows) != 1 || result.Columns[0] != "txId" || result.Rows[0][0] != "gql-transaction-peer-b" || result.Rows[0][1] != "alice" {
		t.Fatalf("chained SHOW commands did not preserve scope and visibility: columns=%v rows=%#v", result.Columns, result.Rows)
	}
	for _, invalid := range []string{
		"extra SHOW TRANSACTIONS YIELD username SHOW TRANSACTIONS YIELD username RETURN username",
		"SHOW TRANSACTIONS SHOW TRANSACTIONS YIELD username RETURN username",
		"SHOW TRANSACTION 123 YIELD username SHOW TRANSACTIONS YIELD username RETURN username",
		"SHOW TRANSACTIONS YIELD * SHOW TRANSACTIONS YIELD username RETURN username",
		"SHOW TRANSACTIONS YIELD username ORDER BY username ASC DESC SHOW TRANSACTIONS YIELD username RETURN username",
		"SHOW TRANSACTIONS YIELD username SHOW TRANSACTIONS",
		"SHOW TRANSACTIONS YIELD username SHOW TRANSACTION 'gql-transaction-peer-b' YIELD username RETURN username",
		"SHOW TRANSACTIONS YIELD username SHOW TRANSACTIONS YIELD username",
		"SHOW TRANSACTIONS YIELD username SHOW TRANSACTIONS YIELD unknownColumn RETURN unknownColumn",
		"SHOW TRANSACTIONS YIELD username AS newUser SHOW TRANSACTIONS YIELD username AS newUser RETURN newUser",
	} {
		secondShow := findTopLevelShowTransactionsFrom(invalid, len("SHOW"))
		if _, handled, err := server.executeShowShowTransactions(requester, invalid, params, secondShow); !handled || err == nil {
			t.Errorf("invalid chained SHOW command unexpectedly succeeded: handled=%t err=%v query=%q", handled, err, invalid)
		}
	}
	reservedAlias := "SHOW TRANSACTION 'gql-transaction-peer-a' " +
		"YIELD username AS __gql_second_show_username, transactionId AS originalTxId " +
		"SHOW TRANSACTIONS YIELD transactionId AS txId WHERE txId = originalTxId " +
		"RETURN __gql_second_show_username AS user, txId"
	reservedResult, handled, err := server.executeAdminQueryWithParams(requester, reservedAlias, params)
	if err != nil || !handled || len(reservedResult.Rows) != 1 || reservedResult.Rows[0][0] != "alice" {
		t.Fatalf("reserved-name collision in chained SHOW: result=%#v handled=%t err=%v", reservedResult, handled, err)
	}
	for id, state := range connections {
		if state.terminated.Load() {
			t.Fatalf("read-only chained SHOW terminated transaction %s", id)
		}
	}
	if _, handled, err := server.executeAdminQueryWithParams(requester,
		"SHOW TRANSACTION 'gql-transaction-peer-a' YIELD username AS user SHOW TRANSACTIONS", params); !handled || err == nil {
		t.Fatalf("chained SHOW without explicit YIELD/RETURN should fail: handled=%t err=%v", handled, err)
	}
	missingDatabaseServer := &Server{}
	missingDatabaseQuery := "SHOW TRANSACTIONS YIELD username SHOW TRANSACTIONS YIELD username RETURN username"
	if _, handled, err := missingDatabaseServer.executeShowShowTransactions(requester, missingDatabaseQuery, params,
		missingDatabaseQuerySecondShowAt(missingDatabaseQuery)); !handled || err == nil {
		t.Fatalf("chained SHOW without a configured database should fail: handled=%t err=%v", handled, err)
	}
}

func missingDatabaseQuerySecondShowAt(query string) int {
	second := findTopLevelShowTransactions(query[1:])
	if second < 0 {
		return second
	}
	return second + 1
}

func TestExecuteShowTerminateShowTransactionsCarriesTerminationRows(t *testing.T) {
	database, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	connections := map[string]*connState{}
	rows := make([]map[string]any, 0, 3)
	for _, item := range []struct{ id, user, query string }{
		{"peer-a", "alice", "CREATE (:ChainProbeA)"},
		{"peer-b", "alice", "CREATE (:ChainProbeB)"},
		{"peer-c", "bob", "CREATE (:ChainProbeC)"},
	} {
		state := &connState{database: "gql", principal: item.user}
		state.txOpen.Store(true)
		connections[item.id] = state
		rows = append(rows, map[string]any{
			"database": "gql", "connectionId": item.id, "username": item.user,
			"currentQuery": item.query, "queryStarted": time.Now(),
		})
	}
	server := &Server{db: database, connectionStates: connections}
	requester := &connState{database: "gql", principal: "alice"}
	params := cypher.Params{"__gql.connections": rows}
	query := "SHOW TRANSACTIONS YIELD transactionId AS txId, currentQuery AS queryText, username AS user " +
		"WHERE queryText = 'CREATE (:ChainProbeA)' " +
		"TERMINATE TRANSACTIONS txId YIELD message AS terminationMessage WHERE terminationMessage IS NOT NULL " +
		"SHOW TRANSACTIONS YIELD username AS otherUser, transactionId AS otherTxId " +
		"WHERE otherUser = user AND otherTxId <> txId " +
		"RETURN txId, terminationMessage, otherTxId"
	result, handled, err := server.executeAdminQueryWithParams(requester, query, params)
	if err != nil || !handled {
		t.Fatalf("SHOW→TERMINATE→SHOW result=%#v handled=%t err=%v", result, handled, err)
	}
	if len(result.Rows) != 1 || result.Rows[0][0] != "gql-transaction-peer-a" ||
		result.Rows[0][1] != "Transaction terminated." || result.Rows[0][2] != "gql-transaction-peer-b" {
		t.Fatalf("SHOW→TERMINATE→SHOW rows=%#v; expected the other visible Alice transaction", result.Rows)
	}
	if !connections["peer-a"].terminated.Load() || connections["peer-b"].terminated.Load() || connections["peer-c"].terminated.Load() {
		t.Fatalf("mixed command chain terminated wrong transactions: a=%t b=%t c=%t",
			connections["peer-a"].terminated.Load(), connections["peer-b"].terminated.Load(), connections["peer-c"].terminated.Load())
	}
}

func TestExecuteShowTerminateShowTerminateTransactions(t *testing.T) {
	database, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	connections := map[string]*connState{}
	rows := make([]map[string]any, 0, 3)
	for _, item := range []struct{ id, user, query string }{
		{"peer-first", "alice", "CREATE (:RepeatedTermination {step: 1})"},
		{"peer-second", "alice", "CREATE (:RepeatedTermination {step: 2})"},
		{"peer-hidden", "bob", "CREATE (:RepeatedTermination {step: 3})"},
	} {
		state := &connState{database: "gql", principal: item.user}
		state.txOpen.Store(true)
		connections[item.id] = state
		rows = append(rows, map[string]any{
			"database": "gql", "connectionId": item.id, "username": item.user,
			"currentQuery": item.query, "queryStarted": time.Now(),
		})
	}
	server := &Server{db: database, connectionStates: connections}
	requester := &connState{database: "gql", principal: "alice"}
	params := cypher.Params{"__gql.connections": rows}
	query := "SHOW TRANSACTIONS YIELD transactionId AS firstId, username AS firstUser " +
		"WHERE firstId = 'gql-transaction-peer-first' " +
		"TERMINATE TRANSACTIONS firstId YIELD transactionId AS firstTermId, message AS firstMessage " +
		"SHOW TRANSACTIONS YIELD transactionId AS secondId, username AS secondUser " +
		"WHERE secondUser = firstUser AND secondId <> firstTermId " +
		"TERMINATE TRANSACTIONS secondId YIELD transactionId AS secondTermId, username AS terminatedUser, message AS secondMessage " +
		"RETURN firstTermId, firstMessage, secondTermId, terminatedUser, secondMessage"
	result, handled, err := server.executeAdminQueryWithParams(requester, query, params)
	if err != nil || !handled {
		t.Fatalf("SHOW→TERMINATE→SHOW→TERMINATE result=%#v handled=%t err=%v", result, handled, err)
	}
	want := [][]any{{
		"gql-transaction-peer-first", "Transaction terminated.",
		"gql-transaction-peer-second", "alice", "Transaction terminated.",
	}}
	if !reflect.DeepEqual(result.Rows, want) {
		t.Fatalf("repeated transaction command rows=%#v, want %#v", result.Rows, want)
	}
	if !connections["peer-first"].terminated.Load() || !connections["peer-second"].terminated.Load() || connections["peer-hidden"].terminated.Load() {
		t.Fatalf("repeated transaction chain terminated wrong connections: first=%t second=%t hidden=%t",
			connections["peer-first"].terminated.Load(), connections["peer-second"].terminated.Load(), connections["peer-hidden"].terminated.Load())
	}
}

func TestExecuteShowTerminateThreeStagesPreflightsAndTerminatesVisibleRows(t *testing.T) {
	database, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	connections := map[string]*connState{}
	rows := make([]map[string]any, 0, 4)
	for _, item := range []struct{ id, user, query string }{
		{"first", "alice", "RETURN 1"},
		{"second", "alice", "RETURN 2"},
		{"third", "alice", "RETURN 3"},
		{"hidden", "bob", "RETURN 4"},
	} {
		state := &connState{database: "gql", principal: item.user}
		state.txOpen.Store(true)
		connections[item.id] = state
		rows = append(rows, map[string]any{
			"database": "gql", "connectionId": item.id, "username": item.user,
			"transactionId": "gql-transaction-peer-" + item.id,
			"currentQuery":  item.query, "queryStarted": time.Now(),
		})
	}
	server := &Server{db: database, connectionStates: connections}
	requester := &connState{database: "gql", principal: "alice"}
	params := cypher.Params{"__gql.connections": rows}
	query := "SHOW TRANSACTIONS YIELD transactionId AS firstId, currentQuery AS firstQuery " +
		"WHERE firstQuery = 'RETURN 1' " +
		"TERMINATE TRANSACTIONS firstId YIELD transactionId AS firstTermId " +
		"SHOW TRANSACTIONS YIELD transactionId AS secondId, currentQuery AS secondQuery " +
		"WHERE secondQuery = 'RETURN 2' " +
		"TERMINATE TRANSACTIONS secondId YIELD transactionId AS secondTermId " +
		"SHOW TRANSACTIONS YIELD transactionId AS thirdId, currentQuery AS thirdQuery " +
		"WHERE thirdQuery = 'RETURN 3' " +
		"TERMINATE TRANSACTIONS thirdId YIELD transactionId AS thirdTermId, message AS thirdMessage WHERE thirdMessage IS NOT NULL " +
		"RETURN firstTermId, secondTermId, thirdTermId, thirdMessage"
	result, handled, err := server.executeAdminQueryWithParams(requester, query, params)
	if err != nil || !handled {
		t.Fatalf("three-stage SHOW/TERMINATE result=%#v handled=%t err=%v", result, handled, err)
	}
	want := [][]any{{
		"gql-transaction-first", "gql-transaction-second",
		"gql-transaction-third", "Transaction terminated.",
	}}
	if !reflect.DeepEqual(result.Rows, want) {
		t.Fatalf("three-stage transaction command rows=%#v, want %#v", result.Rows, want)
	}
	if !connections["first"].terminated.Load() || !connections["second"].terminated.Load() || !connections["third"].terminated.Load() || connections["hidden"].terminated.Load() {
		t.Fatalf("three-stage chain terminated wrong transactions: first=%t second=%t third=%t hidden=%t",
			connections["first"].terminated.Load(), connections["second"].terminated.Load(),
			connections["third"].terminated.Load(), connections["hidden"].terminated.Load())
	}
}

func TestThreeStageTransactionCommandPreflightsFinalTarget(t *testing.T) {
	database, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	connection := &connState{database: "gql", principal: "alice"}
	connection.txOpen.Store(true)
	server := &Server{db: database, connectionStates: map[string]*connState{"peer": connection}}
	requester := &connState{database: "gql", principal: "alice"}
	params := cypher.Params{"__gql.connections": []map[string]any{{
		"database": "gql", "connectionId": "peer", "username": "alice",
		"transactionId": "gql-transaction-peer", "currentQuery": "RETURN 1", "queryStarted": time.Now(),
	}}}
	query := "SHOW TRANSACTIONS YIELD transactionId AS firstId TERMINATE TRANSACTIONS firstId YIELD message AS firstMessage " +
		"SHOW TRANSACTIONS YIELD transactionId AS secondId TERMINATE TRANSACTIONS secondId YIELD message AS secondMessage " +
		"SHOW TRANSACTIONS YIELD transactionId AS thirdId TERMINATE TRANSACTIONS 42 YIELD message AS thirdMessage " +
		"RETURN firstMessage, secondMessage, thirdMessage"
	if _, handled, err := server.executeAdminQueryWithParams(requester, query, params); !handled || err == nil {
		t.Fatalf("invalid third-stage target accepted: handled=%t err=%v", handled, err)
	}
	if connection.terminated.Load() {
		t.Fatal("invalid third-stage target was detected after an earlier transaction had already been terminated")
	}
}

func TestThreeStageTransactionCommandRejectsMalformedPipelines(t *testing.T) {
	database, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	connection := &connState{database: "gql", principal: "alice"}
	connection.txOpen.Store(true)
	server := &Server{db: database, connectionStates: map[string]*connState{"peer": connection}}
	requester := &connState{database: "gql", principal: "alice"}
	params := cypher.Params{"__gql.connections": []map[string]any{{
		"database": "gql", "connectionId": "peer", "username": "alice",
		"transactionId": "gql-transaction-peer", "currentQuery": "RETURN 1", "queryStarted": time.Now(),
	}}}
	base := "SHOW TRANSACTIONS YIELD transactionId AS firstId TERMINATE TRANSACTIONS firstId YIELD message AS firstMessage " +
		"SHOW TRANSACTIONS YIELD transactionId AS secondId TERMINATE TRANSACTIONS secondId YIELD message AS secondMessage " +
		"SHOW TRANSACTIONS YIELD transactionId AS thirdId TERMINATE TRANSACTIONS thirdId YIELD message AS thirdMessage " +
		"RETURN firstMessage, secondMessage, thirdMessage"
	tests := []struct {
		name  string
		query string
	}{
		{name: "invalid positions", query: base},
		{name: "missing second yield", query: strings.Replace(base, "YIELD message AS firstMessage", "", 1)},
		{name: "missing third yield", query: strings.Replace(base, " YIELD message AS thirdMessage", "", 1)},
		{name: "missing final return", query: strings.TrimSuffix(base, "RETURN firstMessage, secondMessage, thirdMessage")},
		{name: "empty third target", query: strings.Replace(base, "TERMINATE TRANSACTIONS thirdId YIELD", "TERMINATE TRANSACTIONS YIELD", 1)},
		{name: "unparseable third target", query: strings.Replace(base, "TERMINATE TRANSACTIONS thirdId YIELD", "TERMINATE TRANSACTIONS 1 + YIELD", 1)},
		{name: "invalid third selector", query: strings.Replace(base, "YIELD message AS thirdMessage", "YIELD absentColumn", 1)},
		{name: "unbound third target", query: strings.Replace(base, "TERMINATE TRANSACTIONS thirdId YIELD", "TERMINATE TRANSACTIONS missingId YIELD", 1)},
		{name: "invalid third target type", query: strings.Replace(base, "TERMINATE TRANSACTIONS thirdId YIELD", "TERMINATE TRANSACTIONS 42 YIELD", 1)},
		{name: "runtime-invalid third target", query: strings.Replace(base, "TERMINATE TRANSACTIONS thirdId YIELD", "TERMINATE TRANSACTIONS 1 / 0 YIELD", 1)},
		{name: "third yield alias collision", query: strings.Replace(base, "YIELD message AS thirdMessage", "YIELD message AS firstId", 1)},
		{name: "invalid final projection", query: strings.Replace(base, "RETURN firstMessage, secondMessage, thirdMessage", "RETURN missingProjection", 1)},
		{name: "invalid first-stage scope", query: strings.Replace(base, "YIELD transactionId AS firstId", "YIELD transactionId AS firstId WHERE missingInitial = 1", 1)},
		{name: "invalid third SHOW projection", query: strings.Replace(base, "SHOW TRANSACTIONS YIELD transactionId AS thirdId", "SHOW TRANSACTIONS YIELD absentColumn AS thirdId", 1)},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			connection = &connState{database: "gql", principal: "alice"}
			connection.txOpen.Store(true)
			server.connectionStates = map[string]*connState{"peer": connection}
			secondShowAt := findTopLevelShowTransactionsFrom(test.query, len("SHOW"))
			secondTerminateAt := findTopLevelTerminateTransactionsFrom(test.query, secondShowAt+len("SHOW"))
			thirdShowAt := findTopLevelShowTransactionsFrom(test.query, secondTerminateAt+len("TERMINATE"))
			thirdTerminateAt := findTopLevelTerminateTransactionsFrom(test.query, thirdShowAt+len("SHOW"))
			if test.name == "invalid positions" {
				secondShowAt, secondTerminateAt, thirdShowAt, thirdTerminateAt = 0, 0, 0, 0
			}
			_, handled, err := server.executeShowTerminateShowTerminateShowTerminateTransactions(requester, test.query, params, secondShowAt, secondTerminateAt, thirdShowAt, thirdTerminateAt)
			if !handled || err == nil {
				t.Fatalf("malformed three-stage transaction command accepted: handled=%t err=%v", handled, err)
			}
			if connection.terminated.Load() {
				t.Fatal("malformed three-stage transaction command terminated the peer")
			}
		})
	}
	secondShowAt := findTopLevelShowTransactionsFrom(base, len("SHOW"))
	secondTerminateAt := findTopLevelTerminateTransactionsFrom(base, secondShowAt+len("SHOW"))
	thirdShowAt := findTopLevelShowTransactionsFrom(base, secondTerminateAt+len("TERMINATE"))
	thirdTerminateAt := findTopLevelTerminateTransactionsFrom(base, thirdShowAt+len("SHOW"))
	if _, handled, err := (&Server{}).executeShowTerminateShowTerminateShowTerminateTransactions(requester, base, params, secondShowAt, secondTerminateAt, thirdShowAt, thirdTerminateAt); !handled || err == nil {
		t.Fatalf("three-stage command without configured database accepted: handled=%t err=%v", handled, err)
	}
}

func TestExecuteComposedTerminationStageValidatesTargetsAndHandlesCypher25Null(t *testing.T) {
	database, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	requester := &connState{database: "gql", principal: "alice"}
	prior := &cypher.Result{Columns: []string{"target"}, Rows: [][]any{{nil}}}
	selectors := []composedTransactionSelector{{source: "transactionId", alias: "terminatedId"}}
	if _, _, err := (&Server{db: database}).executeComposedTerminationStage(database, requester, prior, "1 / 0", selectors, "", "RETURN terminatedId", nil); err == nil {
		t.Fatal("runtime-invalid transaction target was accepted")
	}
	if _, _, err := (&Server{db: database}).executeComposedTerminationStage(database, requester, prior, "42", selectors, "", "RETURN terminatedId", nil); err == nil {
		t.Fatal("non-string transaction target was accepted")
	}
	result, handled, err := (&Server{db: database}).executeComposedTerminationStage(database, requester, prior, "target", selectors, "", "RETURN terminatedId", cypher.Params{cypher.CypherVersionParam: "25"})
	if err != nil || !handled || result.RowCount() != 0 {
		t.Fatalf("Cypher 25 null transaction target result=%#v handled=%t err=%v", result, handled, err)
	}
}

func TestExecuteShowTerminateShowTerminatePreflightsSecondTarget(t *testing.T) {
	database, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	connection := &connState{database: "gql", principal: "alice"}
	connection.txOpen.Store(true)
	server := &Server{
		db:               database,
		connectionStates: map[string]*connState{"peer-a": connection},
	}
	requester := &connState{database: "gql", principal: "alice"}
	params := cypher.Params{"__gql.connections": []map[string]any{{
		"database": "gql", "connectionId": "peer-a", "username": "alice",
		"transactionId": "gql-transaction-peer-a", "currentQuery": "RETURN 1", "queryStarted": time.Now(),
	}}}
	query := "SHOW TRANSACTIONS YIELD transactionId AS firstId " +
		"TERMINATE TRANSACTIONS firstId YIELD message " +
		"SHOW TRANSACTIONS YIELD transactionId AS secondId " +
		"TERMINATE TRANSACTIONS missingId YIELD message RETURN message"
	_, handled, err := server.executeAdminQueryWithParams(requester, query, params)
	if !handled || err == nil {
		t.Fatalf("invalid second target accepted: handled=%t err=%v", handled, err)
	}
	if connection.terminated.Load() {
		t.Fatal("invalid second target was detected after the first transaction had already been terminated")
	}
	invalidType := "SHOW TRANSACTIONS YIELD transactionId AS firstId " +
		"TERMINATE TRANSACTIONS firstId YIELD message AS firstMessage " +
		"SHOW TRANSACTIONS YIELD transactionId AS secondId " +
		"TERMINATE TRANSACTIONS 42 YIELD message AS secondMessage " +
		"RETURN firstMessage, secondMessage"
	if _, handled, err := server.executeAdminQueryWithParams(requester, invalidType, params); !handled || err == nil {
		t.Fatalf("non-string second target accepted: handled=%t err=%v", handled, err)
	}
	if connection.terminated.Load() {
		t.Fatal("non-string second target was detected after the first transaction had already been terminated")
	}
	runtimeError := strings.Replace(invalidType, "TERMINATE TRANSACTIONS 42", "TERMINATE TRANSACTIONS 1 - 'not-an-integer'", 1)
	if _, handled, err := server.executeAdminQueryWithParams(requester, runtimeError, params); !handled || err == nil {
		t.Fatalf("runtime-invalid second target accepted: handled=%t err=%v", handled, err)
	}
	if connection.terminated.Load() {
		t.Fatal("runtime-invalid second target was detected after the first transaction had already been terminated")
	}
}

func TestExecuteShowTerminateShowTerminateRejectsMalformedPipelines(t *testing.T) {
	database, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	connection := &connState{database: "gql", principal: "alice"}
	connection.txOpen.Store(true)
	server := &Server{db: database, connectionStates: map[string]*connState{"peer": connection}}
	requester := &connState{database: "gql", principal: "alice"}
	params := cypher.Params{"__gql.connections": []map[string]any{{
		"database": "gql", "connectionId": "peer", "username": "alice",
		"currentQuery": "RETURN 1", "queryStarted": time.Now(),
	}}}
	base := "SHOW TRANSACTIONS YIELD transactionId AS firstId " +
		"TERMINATE TRANSACTIONS firstId YIELD transactionId AS firstTermId " +
		"SHOW TRANSACTIONS YIELD transactionId AS secondId " +
		"TERMINATE TRANSACTIONS secondId YIELD message AS secondMessage " +
		"RETURN secondMessage"
	tests := []struct {
		name             string
		query            string
		invalidPositions bool
	}{
		{name: "invalid command order", query: base, invalidPositions: true},
		{name: "missing second termination yield", query: strings.Replace(base, " YIELD message AS secondMessage", "", 1)},
		{name: "missing final return", query: strings.TrimSuffix(base, "RETURN secondMessage")},
		{name: "empty second target", query: strings.Replace(base, "TERMINATE TRANSACTIONS secondId YIELD message", "TERMINATE TRANSACTIONS YIELD message", 1)},
		{name: "unparseable second target", query: strings.Replace(base, "TERMINATE TRANSACTIONS secondId YIELD", "TERMINATE TRANSACTIONS 1 + YIELD", 1)},
		{name: "unknown termination output", query: strings.Replace(base, "YIELD message AS secondMessage", "YIELD absentColumn", 1)},
		{name: "unbound second target", query: strings.Replace(base, "TERMINATE TRANSACTIONS secondId YIELD", "TERMINATE TRANSACTIONS missingId YIELD", 1)},
		{name: "yield alias collides with prior scope", query: strings.Replace(strings.Replace(base, "TERMINATE TRANSACTIONS secondId YIELD", "TERMINATE TRANSACTIONS 'fixed-id' YIELD", 1), "YIELD message AS secondMessage", "YIELD message AS firstId", 1)},
		{name: "invalid final projection", query: strings.Replace(strings.Replace(base, "TERMINATE TRANSACTIONS secondId YIELD", "TERMINATE TRANSACTIONS 'fixed-id' YIELD", 1), "RETURN secondMessage", "RETURN missingProjection", 1)},
		{name: "invalid first-stage preflight", query: strings.Replace(base, "YIELD transactionId AS firstId", "YIELD transactionId AS firstId WHERE missingFirstColumn = 1", 1)},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			secondShowAt := findTopLevelShowTransactionsFrom(test.query, len("SHOW"))
			secondTerminateAt := findTopLevelTerminateTransactionsFrom(test.query, secondShowAt+len("SHOW"))
			if test.invalidPositions {
				secondShowAt, secondTerminateAt = 0, 0
			}
			_, handled, err := server.executeShowTerminateShowTerminateTransactions(requester, test.query, params, secondShowAt, secondTerminateAt)
			if !handled || err == nil {
				t.Fatalf("malformed repeated transaction chain accepted: handled=%t err=%v", handled, err)
			}
		})
	}
	baseShowAt := findTopLevelShowTransactionsFrom(base, len("SHOW"))
	baseTerminateAt := findTopLevelTerminateTransactionsFrom(base, baseShowAt+len("SHOW"))
	if _, handled, err := (&Server{}).executeShowTerminateShowTerminateTransactions(requester, base, params, baseShowAt, baseTerminateAt); !handled || err == nil {
		t.Fatalf("repeated transaction command without a selected database: handled=%t err=%v", handled, err)
	}
}

func TestParseRepeatedTransactionCommand(t *testing.T) {
	base := "SHOW TRANSACTIONS YIELD transactionId AS firstId " +
		"TERMINATE TRANSACTIONS firstId YIELD transactionId AS firstTermId " +
		"SHOW TRANSACTIONS YIELD transactionId AS secondId " +
		"TERMINATE TRANSACTIONS secondId YIELD message AS secondMessage " +
		"RETURN secondMessage"
	secondShowAt := findTopLevelShowTransactionsFrom(base, len("SHOW"))
	secondTerminateAt := findTopLevelTerminateTransactionsFrom(base, secondShowAt+len("SHOW"))
	tests := []struct {
		name              string
		query             string
		secondShowAt      int
		secondTerminateAt int
		wantError         string
		wantModifier      bool
	}{
		{name: "success", query: base, secondShowAt: secondShowAt, secondTerminateAt: secondTerminateAt},
		{name: "yield modifier", query: strings.Replace(base, "YIELD message AS secondMessage RETURN", "YIELD message AS secondMessage WHERE secondMessage IS NOT NULL RETURN", 1), secondShowAt: secondShowAt, secondTerminateAt: secondTerminateAt, wantModifier: true},
		{name: "invalid order", query: base, secondShowAt: 0, secondTerminateAt: 0, wantError: "SHOW→TERMINATE→SHOW→TERMINATE"},
		{name: "missing second yield", query: strings.Replace(base, " YIELD message AS secondMessage", "", 1), secondShowAt: secondShowAt, secondTerminateAt: secondTerminateAt, wantError: "requires YIELD"},
		{name: "missing return", query: strings.TrimSuffix(base, "RETURN secondMessage"), secondShowAt: secondShowAt, secondTerminateAt: secondTerminateAt, wantError: "final RETURN"},
		{name: "empty target", query: strings.Replace(base, "TERMINATE TRANSACTIONS secondId YIELD message", "TERMINATE TRANSACTIONS YIELD message", 1), secondShowAt: secondShowAt, secondTerminateAt: secondTerminateAt, wantError: "transaction ID expression"},
		{name: "invalid terminate selector", query: strings.Replace(base, "YIELD message AS secondMessage", "YIELD absentColumn", 1), secondShowAt: secondShowAt, secondTerminateAt: secondTerminateAt, wantError: "unknown transaction command column"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			stage, err := parseRepeatedTransactionCommand(test.query, test.secondShowAt, test.secondTerminateAt)
			if test.wantError == "" {
				if err != nil || stage.secondTarget != "secondId" || !strings.HasPrefix(stage.finalTail, "RETURN secondMessage") || (test.wantModifier && stage.yieldCut >= len(stage.secondYieldText)) {
					t.Fatalf("parsed stage=%#v err=%v", stage, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), test.wantError) {
				t.Fatalf("parse error=%v, want substring %q", err, test.wantError)
			}
		})
	}
}

func TestExecuteShowTerminateShowTransactionsRejectsInvalidChains(t *testing.T) {
	database, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	connection := &connState{database: "gql", principal: "alice"}
	connection.txOpen.Store(true)
	server := &Server{
		db:               database,
		connectionStates: map[string]*connState{"peer-a": connection},
	}
	requester := &connState{database: "gql", principal: "alice"}
	params := cypher.Params{"__gql.connections": []map[string]any{{
		"database": "gql", "connectionId": "peer-a", "username": "alice",
		"transactionId": "gql-transaction-peer-a", "currentQuery": "RETURN 1", "queryStarted": time.Now(),
	}}}
	for _, test := range []struct {
		name  string
		query string
	}{
		{name: "missing first yield", query: "SHOW TRANSACTIONS TERMINATE TRANSACTIONS txId YIELD message SHOW TRANSACTIONS YIELD username RETURN username"},
		{name: "missing terminate yield", query: "SHOW TRANSACTIONS YIELD transactionId AS txId TERMINATE TRANSACTIONS txId SHOW TRANSACTIONS YIELD username RETURN username"},
		{name: "invalid first show filter", query: "SHOW TRANSACTIONS YIELD transactionId AS txId WHERE missingColumn = 1 TERMINATE TRANSACTIONS txId YIELD message SHOW TRANSACTIONS YIELD username RETURN username"},
		{name: "empty first yield", query: "SHOW TRANSACTIONS YIELD TERMINATE TRANSACTIONS txId YIELD message SHOW TRANSACTIONS YIELD username RETURN username"},
		{name: "unknown terminate yield", query: "SHOW TRANSACTIONS YIELD transactionId AS txId TERMINATE TRANSACTIONS txId YIELD absent SHOW TRANSACTIONS YIELD username RETURN username"},
		{name: "empty target", query: "SHOW TRANSACTIONS YIELD transactionId AS txId TERMINATE TRANSACTIONS YIELD message SHOW TRANSACTIONS YIELD username RETURN username"},
		{name: "invalid target syntax", query: "SHOW TRANSACTIONS YIELD transactionId AS txId TERMINATE TRANSACTIONS txId + YIELD message SHOW TRANSACTIONS YIELD username RETURN username"},
		{name: "target outside scope", query: "SHOW TRANSACTIONS YIELD username AS user TERMINATE TRANSACTIONS missingId YIELD message SHOW TRANSACTIONS YIELD username RETURN username"},
		{name: "second show ID selector", query: "SHOW TRANSACTIONS YIELD transactionId AS txId TERMINATE TRANSACTIONS txId YIELD message SHOW TRANSACTIONS 'peer-a' YIELD username RETURN username"},
		{name: "missing final return", query: "SHOW TRANSACTIONS YIELD transactionId AS txId TERMINATE TRANSACTIONS txId YIELD message SHOW TRANSACTIONS YIELD username"},
		{name: "unknown second show column", query: "SHOW TRANSACTIONS YIELD transactionId AS txId TERMINATE TRANSACTIONS txId YIELD message SHOW TRANSACTIONS YIELD absent RETURN absent"},
		{name: "invalid final projection", query: "SHOW TRANSACTIONS YIELD transactionId AS txId TERMINATE TRANSACTIONS txId YIELD message SHOW TRANSACTIONS YIELD username RETURN absent"},
		{name: "missing second show yield", query: "SHOW TRANSACTIONS YIELD transactionId AS txId TERMINATE TRANSACTIONS txId YIELD message SHOW TRANSACTIONS RETURN txId"},
		{name: "invalid second show yield", query: "SHOW TRANSACTIONS YIELD transactionId AS txId TERMINATE TRANSACTIONS txId YIELD message SHOW TRANSACTIONS YIELD username AS RETURN txId"},
	} {
		t.Run(test.name, func(t *testing.T) {
			query := test.query
			secondShowAt := findTopLevelShowTransactions(query[1:])
			if secondShowAt >= 0 {
				secondShowAt++
			}
			_, handled, err := server.executeShowTerminateShowTransactions(requester, query, params, secondShowAt)
			if !handled || err == nil {
				t.Fatalf("invalid chain accepted: handled=%t err=%v", handled, err)
			}
			if connection.terminated.Load() {
				t.Fatal("invalid chain terminated a transaction during validation")
			}
		})
	}
}

func TestFindTopLevelShowTransactions(t *testing.T) {
	for _, test := range []struct {
		query string
		want  bool
	}{
		{query: "TERMINATE TRANSACTIONS 'x' YIELD message RETURN message", want: false},
		{query: "TERMINATE TRANSACTIONS 'SHOW TRANSACTIONS' YIELD message RETURN message", want: false},
		{query: "TERMINATE TRANSACTIONS 'x' YIELD message /* SHOW TRANSACTIONS */ RETURN message", want: false},
		{query: "TERMINATE TRANSACTIONS 'x' YIELD message // SHOW TRANSACTIONS\n RETURN message", want: false},
		{query: "TERMINATE TRANSACTIONS 'x' YIELD message SHOW TRANSACTION YIELD username RETURN username", want: true},
		{query: "TERMINATE TRANSACTIONS 'x' YIELD message SHOW TRANSACTIONX YIELD username RETURN username", want: false},
		{query: "SHOW", want: false},
	} {
		if got := findTopLevelShowTransactions(test.query) >= 0; got != test.want {
			t.Errorf("findTopLevelShowTransactions(%q) = %t, want %t", test.query, got, test.want)
		}
	}
}

func TestParseComposedTransactionYield(t *testing.T) {
	for _, test := range []struct {
		text  string
		known []string
		want  int
		bad   bool
	}{
		{text: "", bad: true},
		{text: "*", bad: true},
		{text: "username AS user, transactionId", known: []string{"username", "transactionId"}, want: 2},
		{text: "unknown", known: []string{"username"}, bad: true},
		{text: "username AS user, transactionId AS user", bad: true},
		{text: "username AS", bad: true},
	} {
		got, err := parseComposedTransactionYield(test.text, test.known)
		if test.bad {
			if err == nil {
				t.Errorf("parseComposedTransactionYield(%q) unexpectedly succeeded: %#v", test.text, got)
			}
			continue
		}
		if err != nil || len(got) != test.want {
			t.Errorf("parseComposedTransactionYield(%q) = %#v, %v; want %d selectors", test.text, got, err, test.want)
		}
	}
}

func TestShowAuthorizedTransactionsEvaluatesSelectorBeforeProjection(t *testing.T) {
	database, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	server := &Server{
		db:    database,
		users: map[string]User{"alice": {}},
		rolePrivileges: map[string][]Privilege{"limited": {{
			Effect: "DENY", Scope: "DATABASE", Action: "SHOW TRANSACTION", Graph: "gql", Users: []string{"bob"},
		}}},
	}
	requester := &connState{database: "gql", principal: "alice", roles: []string{"limited"}}
	params := cypher.Params{
		"__gql.connections": []map[string]any{
			{"database": "gql", "connectionId": "peer-1", "username": "alice", "currentQuery": "RETURN 1", "queryStarted": time.Now(), "connectTime": time.Now()},
			{"database": "gql", "connectionId": "peer-2", "username": "bob", "currentQuery": "RETURN 2", "queryStarted": time.Now(), "connectTime": time.Now()},
		},
		"ids": []any{"gql-transaction-peer-1", "gql-transaction-peer-2"},
	}
	result, handled, err := server.showAuthorizedTransactions(requester, "SHOW TRANSACTIONS $ids", params)
	if err != nil || !handled || len(result.Rows) != 1 || result.Rows[0][1] != "gql-transaction-peer-1" {
		t.Fatalf("authorized transaction selector = %#v handled=%t err=%v", result, handled, err)
	}
	projected, handled, err := server.showAuthorizedTransactions(requester, "SHOW TRANSACTIONS $ids YIELD transactionId, username RETURN transactionId, username", params)
	if err != nil || !handled || len(projected.Rows) != 1 || projected.Rows[0][1] != "alice" {
		t.Fatalf("authorized selector pipeline = %#v handled=%t err=%v", projected, handled, err)
	}
	if _, handled, err := server.showAuthorizedTransactions(requester, "SHOW TRANSACTIONS [", params); !handled || err == nil {
		t.Fatalf("invalid selector = handled %t, err %v; want handled error", handled, err)
	}
	if _, handled, err := (&Server{}).showAuthorizedTransactions(requester, "SHOW TRANSACTIONS", params); !handled || err == nil {
		t.Fatalf("missing selected database = handled %t, err %v; want handled error", handled, err)
	}
	manager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	if err := manager.CreateRemoteAlias("remote", "remote-db", "neo4j+s://127.0.0.1:1", "user", "password"); err != nil {
		t.Fatal(err)
	}
	remoteServer := NewServerWithManager(manager, "test")
	remoteRequester := &connState{database: "remote", principal: "alice"}
	if result, handled, err := remoteServer.showAuthorizedTransactions(remoteRequester, "SHOW TRANSACTIONS", nil); err != nil || !handled || len(result.Rows) != 0 {
		t.Fatalf("SHOW TRANSACTIONS on a remote alias = %#v handled=%t err=%v", result, handled, err)
	}
}

func containsTransactionResult(rows [][]any, transactionID string) bool {
	for _, row := range rows {
		for _, value := range row {
			if value == transactionID {
				return true
			}
		}
	}
	return false
}

func TestComposedTransactionIDs(t *testing.T) {
	for _, test := range []struct {
		name       string
		value      any
		ignoreNull bool
		want       []string
		wantErr    bool
	}{
		{name: "string", value: "tx-1", want: []string{"tx-1"}},
		{name: "string list", value: []string{"tx-1", "tx-2"}, want: []string{"tx-1", "tx-2"}},
		{name: "list with null ignored", value: []any{"tx-1", nil, "tx-2"}, ignoreNull: true, want: []string{"tx-1", "tx-2"}},
		{name: "null ignored", value: nil, ignoreNull: true},
		{name: "empty list", value: []any{}, want: []string{}},
		{name: "null rejected for Cypher 5", value: nil, wantErr: true},
		{name: "null list item rejected for Cypher 5", value: []any{"tx-1", nil}, wantErr: true},
		{name: "empty string rejected", value: "", wantErr: true},
		{name: "wrong list member rejected", value: []any{"tx-1", int64(2)}, wantErr: true},
		{name: "wrong scalar rejected", value: int64(2), wantErr: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, err := composedTransactionIDs(test.value, test.ignoreNull)
			if (err != nil) != test.wantErr {
				t.Fatalf("composedTransactionIDs(%#v) = %#v, %v; want error=%t", test.value, got, err, test.wantErr)
			}
			if err == nil && !reflect.DeepEqual(got, test.want) {
				t.Fatalf("composedTransactionIDs(%#v) = %#v, want %#v", test.value, got, test.want)
			}
		})
	}
}

func TestUsersCanInspectAndTerminateTheirOwnTransactionsOverBolt(t *testing.T) {
	database, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	server := NewServerWithUsers(database, "graphdb 1.0", map[string]User{
		"alice": {Password: "alice-secret", Roles: []string{"tx_user"}},
		"bob":   {Password: "bob-secret", Roles: []string{"tx_user"}},
	})
	server.rolePrivileges["tx_user"] = []Privilege{{
		Effect: "GRANT", Scope: "DATABASE", Graph: "gql", Action: "ACCESS",
	}}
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
	uri := fmt.Sprintf("bolt://127.0.0.1:%d", listener.Addr().(*net.TCPAddr).Port)
	newDriver := func(username, password string) neo4j.Driver {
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

	aliceDriver := newDriver("alice", "alice-secret")
	defer aliceDriver.Close()
	aliceOwner := aliceDriver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer aliceOwner.Close()
	aliceObserver := aliceDriver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer aliceObserver.Close()
	aliceTx, err := aliceOwner.BeginTransaction()
	if err != nil {
		t.Fatal(err)
	}
	defer aliceTx.Rollback()
	aliceQuery, err := aliceTx.Run("RETURN 1 AS alice_open", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := aliceQuery.Consume(); err != nil {
		t.Fatal(err)
	}

	bobDriver := newDriver("bob", "bob-secret")
	defer bobDriver.Close()
	bobOwner := bobDriver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer bobOwner.Close()
	bobObserver := bobDriver.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer bobObserver.Close()
	bobTx, err := bobOwner.BeginTransaction()
	if err != nil {
		t.Fatal(err)
	}
	defer bobTx.Rollback()
	bobQuery, err := bobTx.Run("RETURN 2 AS bob_open", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bobQuery.Consume(); err != nil {
		t.Fatal(err)
	}

	shown, err := aliceObserver.Run("SHOW TRANSACTIONS YIELD transactionId, username, currentQuery RETURN transactionId, username, currentQuery", nil)
	if err != nil {
		t.Fatalf("SHOW TRANSACTIONS without SHOW TRANSACTION grant: %v", err)
	}
	rows, err := shown.Collect()
	if err != nil {
		t.Fatal(err)
	}
	var aliceTransactionID string
	for _, row := range rows {
		if row.Values[1] == "bob" {
			t.Fatalf("alice saw bob's transaction without a selector grant: %#v", row.Values)
		}
		if row.Values[1] == "alice" && row.Values[2] == "RETURN 1 AS alice_open" {
			aliceTransactionID, _ = row.Values[0].(string)
		}
	}
	if aliceTransactionID == "" {
		t.Fatalf("alice could not see her own open transaction; rows=%#v", rows)
	}
	bobTransactionResult, err := bobObserver.Run("SHOW TRANSACTIONS YIELD transactionId, currentQuery WHERE currentQuery = 'RETURN 2 AS bob_open' RETURN transactionId", nil)
	if err != nil {
		t.Fatalf("SHOW own transaction ID for selector-projection test: %v", err)
	}
	bobTransactionRecord, err := bobTransactionResult.Single()
	if err != nil {
		t.Fatalf("read Bob's transaction ID: %v", err)
	}
	bobTransactionID, ok := bobTransactionRecord.Values[0].(string)
	if !ok || bobTransactionID == "" {
		t.Fatalf("Bob's transaction ID = %#v", bobTransactionRecord.Values[0])
	}
	selected, err := aliceObserver.Run("CYPHER 25 SHOW TRANSACTIONS $ids YIELD transactionId, username RETURN transactionId, username", map[string]any{"ids": []any{bobTransactionID, aliceTransactionID, nil}})
	if err != nil {
		t.Fatalf("SHOW TRANSACTIONS ID selection under self-only visibility: %v", err)
	}
	selectedRows, err := selected.Collect()
	if err != nil {
		t.Fatal(err)
	}
	if len(selectedRows) != 1 || selectedRows[0].Values[0] != aliceTransactionID || selectedRows[0].Values[1] != "alice" {
		t.Fatalf("ID selector bypassed transaction visibility: %#v", selectedRows)
	}

	legacyList, err := aliceObserver.Run("CALL dbms.listTransactions() YIELD transactionId, username, currentQuery RETURN transactionId, username, currentQuery", nil)
	if err != nil {
		t.Fatalf("legacy listTransactions without SHOW TRANSACTION grant: %v", err)
	}
	legacyRows, err := legacyList.Collect()
	if err != nil {
		t.Fatal(err)
	}
	legacyOwnTransaction := false
	for _, row := range legacyRows {
		if row.Values[1] == "bob" {
			t.Fatalf("legacy listTransactions exposed bob's transaction without a selector grant: %#v", row.Values)
		}
		if row.Values[0] == aliceTransactionID {
			legacyOwnTransaction = true
		}
	}
	if !legacyOwnTransaction {
		t.Fatalf("legacy listTransactions omitted alice's own transaction; rows=%#v", legacyRows)
	}

	terminated, err := aliceObserver.Run("TERMINATE TRANSACTION $id", map[string]any{"id": aliceTransactionID})
	if err != nil {
		t.Fatalf("terminate own transaction without TERMINATE TRANSACTION grant: %v", err)
	}
	if record, err := terminated.Single(); err != nil {
		t.Fatal(err)
	} else if message, _ := record.Get("message"); message != "Transaction terminated." {
		t.Fatalf("own transaction termination message = %v", message)
	}
	if err := aliceTx.Commit(); err == nil || !hasNeo4jCode(err, "Neo.ClientError.Transaction.Terminated") {
		t.Fatalf("terminated own transaction commit error = %v", err)
	}

	legacyOwnerTx, err := aliceOwner.BeginTransaction()
	if err != nil {
		t.Fatal(err)
	}
	legacyQuery, err := legacyOwnerTx.Run("RETURN 3 AS legacy_open", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := legacyQuery.Consume(); err != nil {
		t.Fatal(err)
	}
	legacyOwnRows, err := aliceObserver.Run("CALL dbms.listTransactions() YIELD transactionId, currentQuery RETURN transactionId, currentQuery", nil)
	if err != nil {
		t.Fatalf("legacy listTransactions for self-termination: %v", err)
	}
	legacyOwnRecords, err := legacyOwnRows.Collect()
	if err != nil {
		t.Fatal(err)
	}
	var legacyTransactionID string
	for _, row := range legacyOwnRecords {
		if row.Values[1] == "RETURN 3 AS legacy_open" {
			legacyTransactionID, _ = row.Values[0].(string)
			break
		}
	}
	if legacyTransactionID == "" {
		t.Fatalf("legacy procedure omitted transaction opened by alice; rows=%#v", legacyOwnRecords)
	}
	legacyTerminated, err := aliceObserver.Run("CALL dbms.killTransaction($id) YIELD message RETURN message", map[string]any{"id": legacyTransactionID})
	if err != nil {
		t.Fatalf("legacy self-termination without TERMINATE TRANSACTION grant: %v", err)
	}
	if record, err := legacyTerminated.Single(); err != nil {
		t.Fatal(err)
	} else if message, _ := record.Get("message"); message != "Transaction found" {
		t.Fatalf("legacy self-termination message = %v", message)
	}
	if err := legacyOwnerTx.Commit(); err == nil {
		t.Fatal("legacy self-terminated transaction committed successfully")
	}
	if err := bobTx.Commit(); err != nil {
		t.Fatalf("alice's self-termination affected bob's transaction: %v", err)
	}
}

func TestTerminateRunningQueryOverBolt(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()
	drv := newDriver(t, uri)
	defer drv.Close()

	peer := drv.NewSession(neo4j.SessionConfig{AccessMode: neo4j.AccessModeRead})
	defer peer.Close()
	observer := drv.NewSession(neo4j.SessionConfig{AccessMode: neo4j.AccessModeRead})
	defer observer.Close()

	errCh := make(chan error, 1)
	go func() {
		result, err := peer.Run("RETURN range(1, 100000000) AS values", nil)
		if err == nil {
			_, err = result.Consume()
		}
		errCh <- err
	}()

	deadline := time.Now().Add(5 * time.Second)
	var transactionID string
	for transactionID == "" && time.Now().Before(deadline) {
		result, err := observer.Run("SHOW TRANSACTIONS", nil)
		if err != nil {
			t.Fatal(err)
		}
		for result.Next() {
			query, _ := result.Record().Get("currentQuery")
			if query == "RETURN range(1, 100000000) AS values" {
				value, _ := result.Record().Get("transactionId")
				transactionID, _ = value.(string)
				break
			}
		}
		if err := result.Err(); err != nil {
			t.Fatal(err)
		}
		if transactionID == "" {
			time.Sleep(10 * time.Millisecond)
		}
	}
	if transactionID == "" {
		t.Fatal("running query was not visible in SHOW TRANSACTIONS")
	}
	termination, err := observer.Run("TERMINATE TRANSACTION $id", map[string]any{"id": transactionID})
	if err != nil {
		t.Fatal(err)
	}
	if record, err := termination.Single(); err != nil {
		t.Fatal(err)
	} else if message, _ := record.Get("message"); message != "Transaction terminated." {
		t.Fatalf("termination message = %v", message)
	}
	if err := <-errCh; err == nil {
		t.Fatal("running query completed after termination")
	} else if neoErr, ok := err.(*neo4j.Neo4jError); !ok || neoErr.Code != "Neo.ClientError.Transaction.Terminated" {
		t.Fatalf("running query error = %T %v", err, err)
	}
}

// TestConcurrentSessions runs many goroutines, each with its own Bolt session issuing auto-commit writes concurrently, and
// verifies every write lands exactly once — proving the protocol layer is safe for multiple simultaneous sessions (the
// server serializes writers on the store's write mutex; readers observe MVCC snapshots).
func TestConcurrentSessions(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()
	drv := newDriver(t, uri)
	defer drv.Close()

	const workers = 8
	const perWorker = 40 // distinct (g,k) nodes each → total workers*perWorker
	var wg sync.WaitGroup
	errCh := make(chan error, workers)
	for g := 0; g < workers; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			sess := drv.NewSession(neo4j.SessionConfig{AccessMode: neo4j.AccessModeWrite})
			defer sess.Close()
			for k := 0; k < perWorker; k++ {
				res, err := sess.Run(`CREATE (:ConcProbe {g: $g, k: $k})`, map[string]any{"g": int64(g), "k": int64(k)})
				if err != nil {
					errCh <- fmt.Errorf("worker %d create %d: %w", g, k, err)
					return
				}
				if _, err := res.Consume(); err != nil {
					errCh <- fmt.Errorf("worker %d consume %d: %w", g, k, err)
					return
				}
			}
		}(g)
	}
	wg.Wait()
	close(errCh)
	for e := range errCh {
		t.Error(e)
	}

	recs := runQuery(t, drv, `MATCH (n:ConcProbe) RETURN count(n) AS c`, nil)
	assertVal(t, col(t, recs[0], "c"), int64(workers*perWorker))
}
