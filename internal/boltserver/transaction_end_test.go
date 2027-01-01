package boltserver

import (
	"strings"
	"testing"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/bolt"
	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
)

// endlessQuery takes minutes and little memory.
const endlessQuery = "UNWIND range(1, 100000) AS a CALL (a) { UNWIND range(1, 10000) AS b WITH b WHERE b < 0 RETURN count(*) AS c } RETURN sum(c) AS endless"

const (
	endedTransaction = "The transaction has been terminated. Retry your operation in a new transaction, and you should see a successful result. "
	endedByTimeout   = endedTransaction + "The transaction has not completed within the timeout specified at its start by the client. You may want to retry with a longer timeout. "
	endedByUser      = endedTransaction + "Explicitly terminated by the user. "
)

func (c *boltClient) wantFailure(code, message string, tag byte, fields ...any) {
	c.t.Helper()
	started := time.Now()
	answer := c.expect(msgFailure, tag, fields...)
	if answer.meta["code"] != code || answer.meta["message"] != message {
		c.t.Errorf("message 0x%02X: got %v, want %s: %s", tag, answer.meta, code, message)
	}
	if took := time.Since(started); took > 10*time.Second {
		c.t.Errorf("message 0x%02X took %s", tag, took)
	}
}

func TestTransactionEndsAtTimeoutOfClient(t *testing.T) {
	const code = "Neo.ClientError.Transaction.TransactionTimedOutClientConfiguration"
	server := newProtocolServer(t)
	client := dialBolt(t, server)
	timeout := map[string]any{"tx_timeout": int64(200)}
	all := map[string]any{"n": int64(-1)}

	client.expect(msgSuccess, msgRun, endlessQuery, map[string]any{}, timeout)
	client.wantFailure(code, endedByTimeout, msgPullAll, all)
	client.expect(msgSuccess, msgReset)

	client.expect(msgSuccess, msgBegin, timeout)
	client.run(msgSuccess, "CREATE (:Late)")
	client.expect(msgSuccess, msgDiscardAll, all)
	client.expect(msgSuccess, msgRun, endlessQuery, map[string]any{}, map[string]any{})
	client.wantFailure(code, endedByTimeout, msgPullAll, all)
	client.expect(msgSuccess, msgReset)

	client.expect(msgSuccess, msgBegin, timeout)
	client.run(msgSuccess, "CREATE (:Late)")
	client.expect(msgSuccess, msgDiscardAll, all)
	time.Sleep(300 * time.Millisecond)
	observer := dialBolt(t, server)
	observer.run(msgSuccess, "SHOW TRANSACTIONS YIELD status WHERE status STARTS WITH 'Terminated' RETURN status")
	if shown := observer.expect(msgSuccess, msgPullAll, all).records; len(shown) != 1 || !strings.Contains(shown[0][0].(string), code) {
		t.Errorf("SHOW TRANSACTIONS gave %v", shown)
	}
	client.wantFailure(code, endedByTimeout, msgCommit)
	client.expect(msgSuccess, msgReset)

	// The time of one transaction does not end the next one.
	client.expect(msgSuccess, msgRun, "MATCH (n:Late) RETURN count(n)", map[string]any{}, timeout)
	if answer := client.expect(msgSuccess, msgPullAll, all); answer.records[0][0] != int64(0) {
		t.Errorf("a transaction that took too long was committed: %v", answer.records)
	}
	time.Sleep(300 * time.Millisecond)
	client.run(msgSuccess, "RETURN 1")
	client.expect(msgSuccess, msgPullAll, all)
}

func TestTransactionOptionsOfClient(t *testing.T) {
	client := dialBolt(t, newProtocolServer(t))
	for _, options := range []map[string]any{{"tx_timeout": int64(0)}, {"tx_timeout": int64(-1)}, {"tx_timeout": nil}, {"tx_timeout": int64(1 << 62)}, {"tx_metadata": nil}} {
		client.expect(msgSuccess, msgBegin, options)
		client.expect(msgSuccess, msgRollback)
	}
	for option, want := range map[string]string{"tx_timeout": "long", "tx_metadata": "dictionary"} {
		message := `Illegal value for field "metadata": Illegal value for field "` + option + `": Expected ` + want
		client.wantFailure("Neo.ClientError.Request.Invalid", message, msgBegin, map[string]any{option: "a"})
		client.wantFailure("Neo.ClientError.Request.Invalid", message, msgRun, "RETURN 1", map[string]any{}, map[string]any{option: "a"})
	}
}

func TestUserTerminatesTransaction(t *testing.T) {
	const code = "Neo.ClientError.Transaction.Terminated"
	server := newProtocolServer(t)
	all := map[string]any{"n": int64(-1)}
	terminate := func(query string) {
		observer := dialBolt(t, server)
		for range 1500 {
			observer.run(msgSuccess, "SHOW TRANSACTIONS YIELD transactionId AS id, currentQuery WHERE "+query+" TERMINATE TRANSACTIONS id YIELD message RETURN message")
			if len(observer.expect(msgSuccess, msgPullAll, all).records) != 0 {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Errorf("no transaction with %s", query)
	}
	client := dialBolt(t, server)
	done := make(chan struct{})
	go func() {
		defer close(done)
		terminate("currentQuery ENDS WITH 'endless'")
	}()
	client.expect(msgSuccess, msgRun, endlessQuery, map[string]any{}, map[string]any{})
	client.wantFailure(code, endedByUser, msgPullAll, all)
	<-done
	client.expect(msgSuccess, msgReset)

	client.expect(msgSuccess, msgBegin, map[string]any{})
	terminate("currentQuery = ''")
	client.wantFailure(code, endedByUser, msgRun, "RETURN 1", map[string]any{}, map[string]any{})
}

func TestTimeoutWhileClientReadsRows(t *testing.T) {
	const code = "Neo.ClientError.Transaction.TransactionTimedOutClientConfiguration"
	client := dialBolt(t, newProtocolServer(t))
	timeout, none, two := map[string]any{"tx_timeout": int64(200)}, map[string]any{}, map[string]any{"n": int64(2)}

	client.expect(msgSuccess, msgRun, "UNWIND range(1, 5) AS i RETURN i", none, timeout)
	client.expect(msgSuccess, msgPullAll, two)
	time.Sleep(300 * time.Millisecond)
	client.wantFailure(code, endedByTimeout, msgPullAll, two)
	client.expect(msgSuccess, msgReset)

	client.expect(msgSuccess, msgBegin, timeout)
	client.run(msgSuccess, "UNWIND range(1, 5) AS i CREATE (n) RETURN i")
	client.expect(msgSuccess, msgPullAll, two)
	time.Sleep(300 * time.Millisecond)
	client.wantFailure(code, endedByTimeout, msgPullAll, two)
	client.expect(msgSuccess, msgReset)

	// These rows are already stored, so there is nothing to end.
	client.expect(msgSuccess, msgRun, "UNWIND range(1, 5) AS i CREATE (n) RETURN i", none, timeout)
	time.Sleep(300 * time.Millisecond)
	client.expect(msgSuccess, msgPullAll, two)
}

func TestResetWhileRowsAreSent(t *testing.T) {
	client := dialBolt(t, newProtocolServer(t))
	client.run(msgSuccess, "UNWIND range(1, 300000) AS i RETURN i, 'some text to make the rows longer'")
	client.send(msgPullAll, map[string]any{"n": int64(-1)})
	client.send(msgReset)
	rows := 0
	for {
		message, err := bolt.ReadMessage(client.reader)
		if err != nil {
			t.Fatal(err)
		}
		if message[1] == msgIgnored {
			break
		}
		if message[1] != msgRecord {
			t.Fatalf("got 0x%02X after %d rows, want IGNORED", message[1], rows)
		}
		rows++
	}
	client.wantAnswers(msgSuccess)
}

// A limit that the client gives, also 0 for none, wins over the setting.
func TestTimeoutSettingOfTransactions(t *testing.T) {
	client := dialBolt(t, newProtocolServer(t))
	set := func(value string) {
		t.Helper()
		client.run(msgSuccess, "CALL dbms.setConfigValue('db.transaction.timeout', '"+value+"')")
		client.expect(msgSuccess, msgPullAll, map[string]any{"n": int64(-1)})
	}
	begin := func(options map[string]any) {
		t.Helper()
		client.expect(msgSuccess, msgBegin, options)
		time.Sleep(300 * time.Millisecond)
	}
	set("200ms")
	defer set("") // it holds for the whole process
	begin(map[string]any{})
	client.wantFailure("Neo.ClientError.Transaction.TransactionTimedOutClientConfiguration", endedByTimeout, msgCommit)
	client.expect(msgSuccess, msgReset)
	for _, limit := range []int64{0, 60000} {
		begin(map[string]any{"tx_timeout": limit})
		client.expect(msgSuccess, msgCommit)
	}
	set("")
	begin(map[string]any{})
	client.expect(msgSuccess, msgCommit)
}

// A query that the user terminates before its first step does not run.
func TestUserTerminatesQueryAtItsStart(t *testing.T) {
	server := newProtocolServer(t)
	client := dialBolt(t, server)
	server.tlsReloadMu.Lock() // no query runs until it is unlocked
	client.send(msgRun, endlessQuery, map[string]any{}, map[string]any{})
	found := ""
	for range 500 {
		for _, connection := range server.connectionSnapshot() {
			if connection["currentQuery"] == endlessQuery {
				found = db.TransactionID("neo4j", connection["connectionId"].(string), connection["transactionNumber"].(uint64))
			}
		}
		if found != "" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	result, err := server.terminateTransactions("TERMINATE TRANSACTIONS $id", nil, cypher.Params{"id": found})
	server.tlsReloadMu.Unlock()
	if err != nil || result.Rows[0][2] != "Transaction terminated." {
		t.Fatalf("transaction %q: %v, %v", found, result, err)
	}
	if answer := client.ask(msgPullAll, map[string]any{"n": int64(-1)}); answer.tag == 0 {
		t.Error("the query runs")
	}
}
