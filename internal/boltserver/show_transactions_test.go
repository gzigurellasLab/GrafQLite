package boltserver

import (
	"bufio"
	"bytes"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/neo4j/neo4j-go-driver/v5/neo4j"
)

// manyRows completes a query so that its result does not fit in one batch: the
// query stays the current one of its transaction.
const manyRows = " WITH 1 AS one UNWIND range(1, 2000) AS row RETURN row"

func TestQueryEndsBeforeItsSummary(t *testing.T) {
	var sent bytes.Buffer
	finished := false
	new(Server).stream(bufio.NewWriter(&sent), &pendingResult{summary: map[string]any{}}, allRecords, false, func() error { return nil }, func() {
		if finished = true; sent.Len() != 0 {
			t.Error("the client has the summary before the query ends")
		}
	})
	if !finished || sent.Len() == 0 {
		t.Errorf("finished: %v, sent: %d bytes", finished, sent.Len())
	}
}

func TestShowTransactionsListsOpenTransactions(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()
	driver := newDriver(t, uri)
	defer driver.Close()
	peer := driver.NewSession(neo4j.SessionConfig{})
	defer peer.Close()

	// others lists the transactions, without the one that runs this command.
	others := func() []map[string]any {
		var rows []map[string]any
		for _, record := range runQuery(t, driver, "SHOW TRANSACTIONS", nil) {
			row := map[string]any{}
			for i, key := range record.Keys {
				row[key] = record.Values[i]
			}
			if query, _ := row["currentQuery"].(string); !strings.HasPrefix(query, "SHOW") {
				rows = append(rows, row)
			}
		}
		return rows
	}
	expect := func(when, query string) map[string]any {
		t.Helper()
		rows := others()
		if len(rows) != 1 || rows[0]["currentQuery"] != query || (rows[0]["currentQueryId"] == "") != (query == "") {
			t.Fatalf("%s: got %v, want one transaction with the query %q", when, rows, query)
		}
		return rows[0]
	}

	if result, err := peer.Run("RETURN 1", nil); err != nil {
		t.Fatal(err)
	} else if _, err := result.Consume(); err != nil {
		t.Fatal(err)
	}
	if rows := others(); len(rows) != 0 {
		t.Fatalf("a connection without a transaction is listed: %v", rows)
	}

	time.Sleep(20 * time.Millisecond)
	before := time.Now().Add(-time.Millisecond)
	tx, err := peer.BeginTransaction()
	if err != nil {
		t.Fatal(err)
	}
	if result, err := tx.Run("RETURN 1", nil); err != nil {
		t.Fatal(err)
	} else if _, err := result.Consume(); err != nil {
		t.Fatal(err)
	}
	started := expect("after a finished query", "")["startTime"].(string)
	if at, err := time.Parse(time.RFC3339, started); err != nil || at.Before(before) {
		t.Errorf("startTime is %s, before the transaction at %s (%v)", started, before, err)
	}
	time.Sleep(20 * time.Millisecond)
	const query = "UNWIND range(1, 5000) AS x RETURN x"
	if _, err := tx.Run(query, nil); err != nil {
		t.Fatal(err)
	}
	row := expect("while a result is open", query)
	if row["startTime"] != started {
		t.Errorf("startTime changed from %s to %s", started, row["startTime"])
	}
	if elapsed := row["elapsedTime"].(neo4j.Duration); elapsed.Seconds == 0 && elapsed.Nanos < 20e6 {
		t.Errorf("elapsedTime %v does not count from the start of the transaction", elapsed)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if rows := others(); len(rows) != 0 {
		t.Fatalf("a closed transaction is listed: %v", rows)
	}
}

func TestTransactionIDsAreUnique(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()
	driver := newDriver(t, uri)
	defer driver.Close()
	peer := driver.NewSession(neo4j.SessionConfig{})
	defer peer.Close()

	seen := map[any]bool{}
	begin := func() (neo4j.Transaction, string) {
		t.Helper()
		tx, err := peer.BeginTransaction()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Run("UNWIND range(1, 2000) AS x RETURN x", nil); err != nil {
			t.Fatal(err)
		}
		records := runQuery(t, driver, "SHOW TRANSACTIONS YIELD transactionId, currentQueryId, connectionId, currentQuery WHERE currentQuery STARTS WITH 'UNWIND'", nil)
		if len(records) != 1 {
			t.Fatalf("got %d transactions, want 1", len(records))
		}
		for i, form := range []string{`^neo4j-transaction-\d+$`, `^query-\d+$`} {
			id, _ := records[0].Values[i].(string)
			if !regexp.MustCompile(form).MatchString(id) || seen[id] {
				t.Errorf("%s is %q: want a new ID like %s", records[0].Keys[i], id, form)
			}
			seen[id] = true
		}
		if id, _ := records[0].Values[2].(string); !regexp.MustCompile(`^bolt-\d+$`).MatchString(id) {
			t.Errorf("connectionId is %q", id)
		}
		return tx, records[0].Values[0].(string)
	}

	first, firstID := begin()
	if err := first.Rollback(); err != nil {
		t.Fatal(err)
	}
	second, _ := begin()
	terminated := runQuery(t, driver, "TERMINATE TRANSACTION $id", map[string]any{"id": firstID})
	if message := col(t, terminated[0], "message"); message != "Transaction not found." {
		t.Errorf("terminating a closed transaction: %v", message)
	}
	if err := second.Commit(); err != nil {
		t.Errorf("the ID of a closed transaction terminated the next one: %v", err)
	}
}

func TestShowTransactionsHidesPasswords(t *testing.T) {
	cs := &connState{running: true}
	cs.setCurrentQuery("CREATE USER ann SET PASSWORD 'abc'", nil)
	if got := connectionMetadata(cs)["currentQuery"]; got != "CREATE USER ann SET PASSWORD ******" {
		t.Errorf("got %v", got)
	}
	cs.setCurrentQuery("CREATE USER ann SET PASSWORD $p", map[string]any{"p": "abc"})
	if got := connectionMetadata(cs)["parameters"]; !reflect.DeepEqual(got, map[string]any{"p": "******"}) {
		t.Errorf("got %v", got)
	}
}

func TestShowTransactionsColumns(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()
	driver := newDriver(t, uri)
	defer driver.Close()
	peer := driver.NewSession(neo4j.SessionConfig{})
	defer peer.Close()
	tx, err := peer.BeginTransaction()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Close()
	show := func(prefix string) *neo4j.Record {
		t.Helper()
		for _, record := range runQuery(t, driver, prefix+"SHOW TRANSACTIONS YIELD *", nil) {
			if query := col(t, record, "currentQuery").(string); !strings.Contains(query, "SHOW") {
				return record
			}
		}
		t.Fatal("the transaction is not listed")
		return nil
	}
	expect := func(record *neo4j.Record, values map[string]any) {
		t.Helper()
		for column, want := range values {
			if got := col(t, record, column); !reflect.DeepEqual(got, want) {
				t.Errorf("%s is %#v, want %#v", column, got, want)
			}
		}
	}

	record := show("")
	expect(record, map[string]any{
		"outerTransactionId": "", "parameters": map[string]any{}, "planner": "", "runtime": "", "indexes": []any{},
		"currentQueryStartTime": "", "protocol": "bolt", "currentQueryStatus": "", "statusDetails": "", "resourceInformation": map[string]any{},
		"activeLockCount": int64(0), "currentQueryActiveLockCount": nil, "waitTime": neo4j.Duration{}, "currentQueryElapsedTime": nil,
		"currentQueryWaitTime": nil, "currentQueryPageHits": nil, "pageHits": int64(0), "initializationStackTrace": "",
	})
	want := "database transactionId currentQueryId outerTransactionId connectionId clientAddress username metaData currentQuery parameters " +
		"planner runtime indexes startTime currentQueryStartTime protocol requestUri status currentQueryStatus statusDetails " +
		"resourceInformation activeLockCount currentQueryActiveLockCount elapsedTime cpuTime waitTime idleTime currentQueryElapsedTime " +
		"currentQueryCpuTime currentQueryWaitTime currentQueryIdleTime currentQueryAllocatedBytes allocatedDirectBytes " +
		"estimatedUsedHeapMemory pageHits pageFaults currentQueryPageHits currentQueryPageFaults initializationStackTrace"
	if got := strings.Join(record.Keys, " "); got != want {
		t.Errorf("columns\n got %s\nwant %s", got, want)
	}

	parameters := map[string]any{"p": map[string]any{"a": []any{int64(1), "x"}}}
	if _, err := tx.Run("CREATE (n) WITH n UNWIND range(1, 2000) AS x RETURN x, $p", parameters); err != nil {
		t.Fatal(err)
	}
	record = show("CYPHER 25 ")
	expect(record, map[string]any{
		"parameters": parameters, "planner": "idp", "runtime": "slotted", "currentQueryStatus": "running", "status": "Running",
		"activeLockCount": int64(1), "currentQueryWaitTime": neo4j.Duration{}, "currentQueryPageHits": int64(0),
	})
	if got := strings.Join(record.Keys, " "); got != want+" currentQueryProgress" {
		t.Errorf("Cypher 25 has the columns %s", got)
	}
	for _, column := range []string{"startTime", "currentQueryStartTime"} {
		if _, ok := col(t, record, column).(time.Time); !ok {
			t.Errorf("%s is %T in Cypher 25, want DATETIME", column, col(t, record, column))
		}
	}
	if elapsed, ok := col(t, record, "currentQueryElapsedTime").(neo4j.Duration); !ok || elapsed.Nanos%1e6 != 0 {
		t.Errorf("currentQueryElapsedTime is %v, want milliseconds", elapsed)
	}

	runQuery(t, driver, "TERMINATE TRANSACTION $id", map[string]any{"id": col(t, record, "transactionId")})
	expect(show(""), map[string]any{"status": "Terminated with reason: Status.Code[Neo.ClientError.Transaction.Terminated]"})
}
