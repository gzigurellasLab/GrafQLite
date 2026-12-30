package boltserver

import (
	"strings"
	"testing"
	"time"

	"github.com/neo4j/neo4j-go-driver/v5/neo4j"
)

// manyRows completes a query so that its result does not fit in one batch: the
// query stays the current one of its transaction.
const manyRows = " WITH 1 AS one UNWIND range(1, 2000) AS row RETURN row"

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
	if _, err := tx.Run("RETURN 1", nil); err != nil {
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
