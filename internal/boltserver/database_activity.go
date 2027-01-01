package boltserver

import (
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/metrics"
)

// databaseActivity counts what happens in a database since the start of the
// server.
type databaseActivity struct {
	mu                   sync.Mutex
	started, mostAtOnce  int
	active, activeWrites int
	deadlocked           int
	// For transactions that only read, and for those that write.
	committed, rolledBack, terminated [2]int
	succeeded, failed                 int // queries
	latency                           metrics.Values
}

// countedTransaction is an open transaction. A nil one counts nothing.
type countedTransaction struct {
	activity  *databaseActivity
	kind      int // 1 if it writes
	committed bool
	ended     bool
}

func (a *databaseActivity) begin() *countedTransaction {
	a.started++
	a.active++
	a.mostAtOnce = max(a.mostAtOnce, a.active)
	return &countedTransaction{activity: a}
}

// writes notes that the transaction has a query that writes.
func (t *countedTransaction) writes() {
	if t == nil || t.kind == 1 {
		return
	}
	t.activity.mu.Lock()
	defer t.activity.mu.Unlock()
	t.kind = 1
	t.activity.activeWrites++
}

// commit notes that the transaction was not rolled back.
func (t *countedTransaction) commit() {
	if t != nil {
		t.committed = true
	}
}

// end counts the end of a transaction, with the code of the error that a query
// of it had.
func (t *countedTransaction) end(terminated bool, code string) {
	if t == nil || t.ended {
		return
	}
	a := t.activity
	a.mu.Lock()
	defer a.mu.Unlock()
	t.ended = true
	a.active--
	a.activeWrites -= t.kind
	if t.committed {
		a.committed[t.kind]++
		return
	}
	a.rolledBack[t.kind]++
	if terminated {
		a.terminated[t.kind]++
	}
	if code == deadlockCode {
		a.deadlocked++
	}
}

// endCount counts the end of the transaction of a connection.
func (cs *connState) endCount() {
	terminated, _ := cs.endReason()
	cs.transaction.end(terminated != "" || cs.failureCode == terminatedCode, cs.failureCode)
	cs.transaction = nil
}

// endImplicit counts the end of a transaction with one query.
func (cs *connState) endImplicit() {
	if !cs.failed && cs.failureCode == "" {
		cs.transaction.commit()
	}
	cs.endCount()
}

// countQuery counts a query when the returned function is called.
func (s *Server) countQuery(cs *connState, query string) (ended func()) {
	transaction, begin := cs.transaction, time.Now()
	if changes(query) {
		transaction.writes()
	}
	switch {
	case s.manager != nil && s.manager.IsRemoteAlias(cs.database):
		s.activity.abroad.Add(1)
	case !cs.relayed:
		s.activity.local.Add(1)
	}
	return func() { transaction.executed(cs.failureCode != "", time.Since(begin)) }
}

// A query without these words needs no parser.
var changingWords = regexp.MustCompile(`(?i)create|merge|set|delete|remove|insert|drop|call|load|alter|start|stop|rename|grant|deny|revoke|enable|allocate|dry`)

// changes tells whether a query writes, or is a command that changes something.
func changes(query string) bool {
	if !changingWords.MatchString(query) {
		return false
	}
	prefix, text, err := cypher.SplitPrefix(query)
	if err != nil || prefix.Explain {
		return false
	}
	if command, administration := administrationCommand(text); administration {
		words := strings.Fields(command)
		return len(words) != 0 && !strings.EqualFold(words[0], "SHOW")
	}
	return writesGraph(text)
}

const deadlockCode = "Neo.TransientError.Transaction.DeadlockDetected"

// executed counts a query.
func (t *countedTransaction) executed(failed bool, elapsed time.Duration) {
	if t == nil {
		return
	}
	t.activity.mu.Lock()
	if failed {
		t.activity.failed++
	} else {
		t.activity.succeeded++
	}
	t.activity.mu.Unlock()
	if !failed {
		t.activity.latency.Add(float64(elapsed.Microseconds()) / 1000)
	}
}

func (a *databaseActivity) metrics() []metrics.Metric {
	a.mu.Lock()
	defer a.mu.Unlock()
	both := func(kinds [2]int) int { return kinds[0] + kinds[1] }
	return []metrics.Metric{
		counter("transaction.started", "The number of transactions.", a.started),
		counter("transaction.peak_concurrent", "The most transactions that were open at once.", a.mostAtOnce),
		gauge("transaction.active", "The number of open transactions.", a.active),
		gauge("transaction.active_read", "The number of open transactions that have not written.", a.active-a.activeWrites),
		gauge("transaction.active_write", "The number of open transactions that have written.", a.activeWrites),
		counter("transaction.committed", "The number of committed transactions.", both(a.committed)),
		counter("transaction.committed_read", "The number of committed transactions that only read.", a.committed[0]),
		counter("transaction.committed_write", "The number of committed transactions that wrote.", a.committed[1]),
		counter("transaction.rollbacks", "The number of transactions that were rolled back.", both(a.rolledBack)),
		counter("transaction.rollbacks_read", "The number of transactions that only read and were rolled back.", a.rolledBack[0]),
		counter("transaction.rollbacks_write", "The number of transactions that wrote and were rolled back.", a.rolledBack[1]),
		counter("transaction.rollbacks_deadlocked", "The number of transactions that were rolled back because of a deadlock.", a.deadlocked),
		counter("transaction.terminated", "The number of transactions that a user or a time limit ended.", both(a.terminated)),
		counter("transaction.terminated_read", "The number of those that only read.", a.terminated[0]),
		counter("transaction.terminated_write", "The number of those that wrote.", a.terminated[1]),
		counter("db.query.execution.success", "The number of queries without an error.", a.succeeded),
		counter("db.query.execution.failure", "The number of queries with an error.", a.failed),
		{Name: "db.query.execution.latency.millis", Kind: metrics.Histogram,
			Help: "The milliseconds until queries without an error have a result.", Values: a.latency.Distribution()},
	}
}
