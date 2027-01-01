package boltserver

import (
	"errors"
	"sync/atomic"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
)

// timeLimit is how long the client lets a transaction take.
type timeLimit struct {
	reached atomic.Bool
	timer   *time.Timer
}

// newTimeLimit starts the time of a transaction. It returns nil if the client
// has set no limit.
func newTimeLimit(timeout time.Duration, atEnd func()) *timeLimit {
	if timeout <= 0 {
		return nil
	}
	limit := &timeLimit{}
	limit.timer = time.AfterFunc(timeout, func() {
		limit.reached.Store(true)
		if atEnd != nil {
			atEnd()
		}
	})
	return limit
}

func (l *timeLimit) passed() bool { return l != nil && l.reached.Load() }

// startTimeLimit replaces the time limit of the connection.
func (cs *connState) startTimeLimit(timeout time.Duration, atEnd func()) {
	if previous := cs.timeLimit.Swap(newTimeLimit(timeout, atEnd)); previous != nil {
		previous.timer.Stop()
	}
}

// queryCancellation tells a query to stop.
type queryCancellation struct {
	atomic.Bool
	limit *timeLimit
	inbox *inbox
}

func (c *queryCancellation) IsCancelled() bool {
	return c.Load() || c.limit.passed() || c.inbox.interrupted()
}

const terminatedCode = "Neo.ClientError.Transaction.Terminated"

const transactionEnded = "The transaction has been terminated. Retry your operation in a new transaction, and you should see a successful result. "

// endedError returns why the transaction may not go on, or nil if it may.
func (cs *connState) endedError() error {
	code, reason := cs.endReason()
	if code == "" {
		return nil
	}
	return db.NewCommandError(code, transactionEnded+reason+" ", gqlstatus.New("25N14", reason))
}

// failedQuery returns the error of a query of the transaction that the client
// does not know yet.
func (cs *connState) failedQuery() error {
	for _, result := range cs.results {
		if result.failure != nil {
			return result.failure
		}
	}
	return nil
}

// whyRowsEnd returns why the client gets no more rows of a result, or nil if it
// gets them. The rows of a query outside a transaction that wrote are stored
// already, so its time has no end.
func (cs *connState) whyRowsEnd(result *pendingResult) error {
	if cs.inbox.interrupted() {
		return cypher.ErrQueryTerminated
	}
	if cs.inTransaction() || result.live != nil || result.summary["type"] == "r" {
		return cs.endedError()
	}
	return nil
}

func (cs *connState) endReason() (code, reason string) {
	switch {
	case cs.terminated.Load():
		return terminatedCode, "Explicitly terminated by the user."
	case cs.timeLimit.Load().passed():
		return "Neo.ClientError.Transaction.TransactionTimedOutClientConfiguration",
			"The transaction has not completed within the timeout specified at its start by the client. You may want to retry with a longer timeout."
	}
	return "", ""
}

// whyEnded returns the error of a query that was told to stop.
func (cs *connState) whyEnded(err error) error {
	if !errors.Is(err, cypher.ErrQueryTerminated) {
		return err
	}
	if !cs.timeLimit.Load().passed() {
		cs.terminated.Store(true)
		defer cs.terminated.Store(cs.inTransaction())
	}
	return cs.endedError()
}
