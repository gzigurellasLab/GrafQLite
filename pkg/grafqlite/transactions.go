package grafqlite

import (
	"context"
	"errors"
	"math/rand/v2"
	"sync"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
)

// Tx is a transaction. Only the transaction sees its changes until Commit. An
// error of a query ends the transaction. Several goroutines may use it, one
// query at a time.
type Tx struct {
	database *db.DB
	ctx      context.Context

	mu    sync.Mutex
	inner *db.WorkingTxn // nil after the end
	err   error          // of the query that ended it
}

// Begin starts a transaction. The end of the context stops its queries and
// keeps it from committing. Call Rollback when you no longer need the
// transaction; after Commit that does nothing.
func (d *DB) Begin(ctx context.Context) (*Tx, error) {
	if err := ctx.Err(); err != nil {
		return nil, endedError(ctx)
	}
	return &Tx{database: d.inner, ctx: ctx, inner: d.inner.BeginWorking()}, nil
}

// Query executes a query in the transaction.
func (tx *Tx) Query(query string) (Result, error) { return tx.QueryParams(query, nil) }

// QueryParams executes a query with parameters in the transaction.
func (tx *Tx) QueryParams(query string, params Params) (Result, error) {
	tx.mu.Lock()
	defer tx.mu.Unlock()
	if err := tx.usable(); err != nil {
		return Result{}, err
	}
	out, err := runQuery(tx.ctx, tx.database, query, params, func(params cypher.Params) (*cypher.Result, error) {
		return tx.database.QueryWorking(tx.inner, query, params)
	})
	if err != nil {
		tx.end(err)
	}
	return out, err
}

// Commit stores the changes of the transaction. After an error, nothing is
// stored.
func (tx *Tx) Commit() error {
	tx.mu.Lock()
	defer tx.mu.Unlock()
	if err := tx.usable(); err != nil {
		return err
	}
	inner := tx.inner
	tx.inner = nil
	return queryError(tx.database.CommitWorking(inner), "")
}

// Rollback drops the changes of the transaction. It does nothing if the
// transaction has ended.
func (tx *Tx) Rollback() error {
	tx.mu.Lock()
	defer tx.mu.Unlock()
	tx.end(nil)
	return nil
}

func (tx *Tx) end(err error) {
	if tx.inner != nil {
		tx.database.ReleaseWorkingTxnLocks(tx.inner)
		tx.inner, tx.err = nil, err
	}
}

func (tx *Tx) usable() error {
	if tx.inner != nil {
		if tx.ctx.Err() != nil {
			tx.end(endedError(tx.ctx))
			return tx.err
		}
		return nil
	}
	if tx.err != nil {
		return &Error{Code: "Neo.ClientError.Transaction.TransactionMarkedAsFailed", GQLStatus: "25N14",
			Message: "The transaction ended because of an error: " + tx.err.Error(), cause: tx.err}
	}
	return &Error{Code: "Neo.ClientError.Transaction.TransactionNotFound", GQLStatus: "25N14", Message: "The transaction has already been committed or rolled back."}
}

// Transaction runs work in a transaction and commits it. If work returns an
// error, it rolls back and returns that error. After an error that is Retryable,
// such as a deadlock with another transaction, it runs work again in a new
// transaction, until the context ends; work must therefore have no other effects.
func (d *DB) Transaction(ctx context.Context, work func(*Tx) error) error {
	for wait := time.Millisecond; ; wait = min(2*wait, time.Second) {
		err := d.attempt(ctx, work)
		var failure *Error
		if err == nil || !errors.As(err, &failure) || !failure.Retryable() {
			return err
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(wait/2 + rand.N(wait)):
		}
	}
}

func (d *DB) attempt(ctx context.Context, work func(*Tx) error) error {
	tx, err := d.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := work(tx); err != nil {
		return err
	}
	return tx.Commit()
}

// contextEnd stops a query when its context ends.
type contextEnd struct{ ctx context.Context }

func (c contextEnd) IsCancelled() bool { return c.ctx.Err() != nil }

// runQuery converts the parameters, the result and the error of a query.
func runQuery(ctx context.Context, database *db.DB, query string, params Params, run func(cypher.Params) (*cypher.Result, error)) (Result, error) {
	if ctx.Err() != nil {
		return Result{}, endedError(ctx)
	}
	values, err := engineParams(params)
	if err != nil {
		return Result{}, err
	}
	progress := cypher.NewQueryProgress()
	values[cypher.QueryProgressParam] = progress
	if ctx.Done() != nil {
		values["__gql.cancel"] = contextEnd{ctx}
	}
	result, err := run(values)
	if ctx.Err() != nil && (errors.Is(err, cypher.ErrQueryTerminated) || errors.Is(err, ctx.Err())) {
		return Result{}, endedError(ctx)
	}
	if err != nil {
		return Result{}, queryError(err, query)
	}
	plan := result.Profile
	if plan == nil {
		plan = result.Plan
	}
	return Result{
		Columns: append([]string(nil), result.Columns...),
		Rows:    rowsOf(result),
		Changes: changesOf(progress),
		Plan:    planOf(plan),
		source:  &source{database, query, values, result.Statuses},
	}, nil
}

func endedError(ctx context.Context) error {
	err := &Error{Code: "Neo.ClientError.Transaction.Terminated", GQLStatus: "25N14", Message: "The query was stopped.", cause: ctx.Err()}
	if errors.Is(err.cause, context.DeadlineExceeded) {
		err.Code = "Neo.ClientError.Transaction.TransactionTimedOutClientConfiguration"
		err.Message = "The query has not completed within its time limit."
	}
	return err
}
