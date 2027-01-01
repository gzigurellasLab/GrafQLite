package boltserver

import (
	"testing"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
)

func TestTransactionsAtOnceAreLimited(t *testing.T) {
	const setting = "db.transaction.concurrent.maximum="
	set := func(value string) {
		t.Helper()
		if err := cypher.SetAtStartup(setting + value); err != nil {
			t.Fatal(err)
		}
	}
	set("2")
	t.Cleanup(func() { set("1000") })
	const (
		code    = "Neo.TransientError.Transaction.MaximumTransactionLimitReached"
		message = "Unable to start new transaction since limit of concurrently executed transactions is reached. See setting db.transaction.concurrent.maximum"
	)
	server := newProtocolServer(t)
	all := map[string]any{"n": int64(-1)}
	none := map[string]any{}
	first, second, third := dialBolt(t, server), dialBolt(t, server), dialBolt(t, server)
	query := func() {
		t.Helper()
		third.run(msgSuccess, "RETURN 1")
		third.expect(msgSuccess, msgPullAll, all)
	}
	refused := func() {
		t.Helper()
		third.wantFailure(code, message, msgRun, "RETURN 1", none, none)
		third.expect(msgSuccess, msgReset)
		third.wantFailure(code, message, msgBegin, none)
		third.expect(msgSuccess, msgReset)
	}

	for range 3 { // queries that have ended do not count
		query()
	}
	first.expect(msgSuccess, msgBegin, none)
	second.expect(msgSuccess, msgBegin, none)
	refused()
	third.expect(msgSuccess, msgRun, "SHOW DATABASES YIELD name RETURN count(*)", none, map[string]any{"db": "system"})
	third.expect(msgSuccess, msgPullAll, all)
	for _, end := range []byte{msgCommit, msgRollback, msgReset} {
		first.expect(msgSuccess, end)
		query()
		first.expect(msgSuccess, msgBegin, none)
		refused()
	}
	// A transaction that failed stays open until the client ends it.
	first.run(msgFailure, "RETURN nope")
	refused()
	first.expect(msgSuccess, msgReset)
	query()

	set("1")
	refused()
	set("0")
	query()
	first.expect(msgSuccess, msgBegin, none)
	third.expect(msgSuccess, msgBegin, none)
	third.expect(msgSuccess, msgRollback)

	// A client that goes away leaves nothing behind.
	set("2")
	refused()
	_ = second.conn.Close()
	for range 100 {
		time.Sleep(10 * time.Millisecond)
		if third.ask(msgRun, "RETURN 1", none, none).tag == msgSuccess {
			return
		}
		third.expect(msgSuccess, msgReset)
	}
	t.Error("the transaction of a closed connection still counts")
}
