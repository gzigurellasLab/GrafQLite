package cypher

import (
	"cmp"
	"errors"
	"fmt"
	"math"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
	"github.com/gzigurellasLab/GrafQLite/internal/storage"
)

// transactionalSubquery runs CALL { ... } IN TRANSACTIONS.
type transactionalSubquery struct {
	g         *graph.Graph
	params    Params
	clause    SubqueryClause
	columns   []string
	batchSize int
	retryFor  time.Duration

	committed int
	stopped   bool // by an error, with ON ERROR BREAK
	// statistics is nil unless the transactions are concurrent. The batches of
	// the last call of run were complete when queued says.
	statistics *batchStatistics
	queued     time.Time
	// writing guards the graph g between concurrent transactions.
	writing sync.Mutex
}

type transactionBatch struct {
	database string // of a USE clause that names another database
	outer    []row
	scopes   []row
}

type transactionOutcome struct {
	rows     []row
	statuses []any
	started  bool
	err      error
}

func newTransactionalSubquery(g *graph.Graph, p Params, c SubqueryClause) (*transactionalSubquery, error) {
	t := &transactionalSubquery{g: g, params: p, clause: c, batchSize: 1000, retryFor: defaultSubqueryRetryTimeout()}
	ctx := NewEvalCtx(g, p)
	if c.BatchSize != nil {
		value, err := evalExpr(row{}, ctx, c.BatchSize)
		if err != nil {
			return nil, err
		}
		n, ok := value.(int64)
		if !ok || n <= 0 || n > math.MaxInt {
			return nil, wrongOptionValue("OF ... ROWS", value, 1, " Must be a positive integer.")
		}
		t.batchSize = int(n)
	}
	if c.OnError == "RETRY" && c.RetryFor != nil {
		value, err := evalExpr(row{}, ctx, c.RetryFor)
		if err != nil {
			return nil, err
		}
		seconds, valid := numericFloat(value)
		if valid {
			t.retryFor, valid = subqueryRetryDuration(seconds)
		}
		if !valid {
			return nil, wrongOptionValue("FOR ... SECONDS", value, 0, "")
		}
	}
	if c.Concurrent {
		if limit, err := t.concurrency(); err == nil { // or the first batch has the error
			t.statistics = &batchStatistics{limit: limit}
			progress, _ := p[QueryProgressParam].(*QueryProgress)
			progress.addBatches(t.statistics)
		}
	}
	t.columns = subqueryOutputNames(c.Clauses)
	return t, nil
}

// run runs the subquery for some outer rows, which can be the next ones after
// those of an earlier call.
func (t *transactionalSubquery) run(rows []row) ([]row, error) {
	batches, err := t.batches(rows)
	if err != nil {
		return nil, err
	}
	outcomes := make([]transactionOutcome, len(batches))
	if t.clause.Concurrent {
		if err := t.runConcurrently(batches, outcomes); err != nil {
			return nil, err
		}
	} else {
		for i, batch := range batches {
			if t.stopped {
				break
			}
			outcomes[i] = t.runBatch(batch)
			t.stopped = t.endsWith(outcomes[i].err)
		}
	}
	var out []row
	var failure error
	for i, outcome := range outcomes {
		if outcome.err != nil {
			if isTransactionTermination(outcome.err) {
				return nil, outcome.err
			}
			if failure == nil {
				failure = outcome.err
			}
		}
		if outcome.started && outcome.err == nil {
			t.committed++
		}
		out = append(out, t.rowsOf(batches[i], outcome)...)
	}
	if failure != nil && t.errorMode() == "FAIL" {
		return nil, transactionErrorWithCommittedBatches(failure, t.committed)
	}
	return out, nil
}

// currentRows replaces the entities of the rows with their versions after the
// last transaction.
func (t *transactionalSubquery) currentRows(rows []row) []row {
	for _, r := range rows {
		for name, value := range r {
			if holdsEntity(value) {
				r[name] = refreshTransactionalValue(value, t.g)
			}
		}
	}
	return rows
}

func holdsEntity(value any) bool {
	switch value := value.(type) {
	case *graph.Node, *graph.Relationship, PathValue:
		return true
	case []any:
		return slices.ContainsFunc(value, holdsEntity)
	case map[string]any:
		for _, item := range value {
			if holdsEntity(item) {
				return true
			}
		}
	}
	return false
}

// batches makes a transaction for each batchSize rows, and for each database
// that a USE clause names in them.
func (t *transactionalSubquery) batches(rows []row) ([]transactionBatch, error) {
	c := t.clause
	use, named := UseClause{}, false
	if len(c.Clauses) != 0 {
		use, named = c.Clauses[0].(UseClause)
	}
	if named && !t.routed() {
		if err := validateLocalTransactionalUseTargets(t.params, c, rows, use); err != nil {
			return nil, err
		}
	}
	var batches []transactionBatch
	for outer := range slices.Chunk(rows, t.batchSize) {
		batch := transactionBatch{outer: outer, scopes: make([]row, len(outer))}
		for i, r := range outer {
			batch.scopes[i] = subqueryInput(c, r)
		}
		if !named || !t.routed() {
			batches = append(batches, batch)
			continue
		}
		start := 0
		for i, r := range outer {
			database, err := resolveUseExpressionForRow(use.Graph, t.params, useInput(c, r, batch.scopes[i]))
			if err != nil {
				return nil, err
			}
			if i == 0 {
				batch.database = database
			} else if database != batch.database {
				batches = append(batches, transactionBatch{batch.database, outer[start:i], batch.scopes[start:i]})
				start, batch.database = i, database
			}
		}
		batches = append(batches, transactionBatch{batch.database, outer[start:], batch.scopes[start:]})
	}
	return batches, nil
}

// routed tells whether another database can run the subquery.
func (t *transactionalSubquery) routed() bool {
	_, ok := t.params[TransactionSubqueryRouterParam].(TransactionSubqueryRouter)
	return ok
}

func (t *transactionalSubquery) runConcurrently(batches []transactionBatch, outcomes []transactionOutcome) error {
	concurrency, err := t.concurrency()
	if err != nil {
		return err
	}
	concurrency = min(concurrency, len(batches))
	waves, err := disjointBatchWaves(t.g, t.params, t.clause, batches, concurrency)
	if err != nil {
		return err
	}
	t.queued = time.Now()
	t.statistics.enqueue(len(batches), t.queued)
	defer func() { t.statistics.clear(time.Now()) }()
	var state sync.Mutex // of t.stopped
	stopped := func(err error) bool {
		state.Lock()
		defer state.Unlock()
		t.stopped = t.stopped || t.endsWith(err)
		return t.stopped
	}
	for _, wave := range waves {
		work := make(chan int)
		var workers sync.WaitGroup
		for range min(concurrency, len(wave)) {
			workers.Go(func() {
				for i := range work {
					if !stopped(nil) {
						outcomes[i] = t.runBatch(batches[i])
						stopped(outcomes[i].err)
					}
				}
			})
		}
		for _, i := range wave {
			work <- i
		}
		close(work)
		workers.Wait()
	}
	return nil
}

func (t *transactionalSubquery) concurrency() (int, error) {
	concurrency := runtime.GOMAXPROCS(0)
	if t.clause.Concurrency != nil {
		value, err := evalExpr(row{}, NewEvalCtx(t.g, t.params), t.clause.Concurrency)
		if err != nil {
			return 0, err
		}
		n, ok := value.(int64)
		if !ok {
			return 0, wrongOptionValue("IN ... CONCURRENT", value, 1, " Must be a positive integer.")
		}
		if n <= 0 {
			// Avoid negating MinInt64, which overflows. Neo4j interprets a
			// calculated value that is not positive as available CPUs minus its absolute value,
			// with a floor of one worker.
			magnitude := uint64(-(n + 1)) + 1
			if magnitude >= uint64(concurrency) {
				concurrency = 1
			} else {
				concurrency -= int(magnitude)
			}
		} else {
			if uint64(n) > uint64(int(^uint(0)>>1)) {
				return 0, fmt.Errorf("cypher: transaction concurrency is too large")
			}
			concurrency = int(n)
		}
	}
	if concurrency < 1 {
		concurrency = 1
	}
	return concurrency, nil
}

func (t *transactionalSubquery) errorMode() string {
	if t.clause.OnError == "RETRY" {
		return cmp.Or(t.clause.RetryThen, "FAIL")
	}
	return cmp.Or(t.clause.OnError, "FAIL")
}

// endsWith tells whether an error of a transaction stops the ones after it.
func (t *transactionalSubquery) endsWith(err error) bool {
	return err != nil && (t.errorMode() != "CONTINUE" || isTransactionTermination(err))
}

func (t *transactionalSubquery) runBatch(batch transactionBatch) transactionOutcome {
	if batch.database != "" {
		return t.runRoutedBatch(batch)
	}
	g, p, c := t.g, t.params, t.clause
	refresh, _ := p[TransactionBatchRefreshParam].(TransactionBatchRefreshFunc)
	latest := false // begin with the latest committed version
	run := func(progress *QueryProgress) (rows []row, err error) {
		params := paramsWithSubqueryImports(p, c.importedNames(firstRow(batch.scopes)))
		params[QueryProgressParam] = progress
		var base *graph.Graph
		if latest && refresh != nil {
			base = refresh()
		} else {
			t.writing.Lock()
			base = graph.Clone(g)
			t.writing.Unlock()
		}
		latest = false
		working := graph.Clone(base)
		for i, scope := range batch.scopes {
			result, err := runSubqueryClauses(working, c.Clauses, params, refreshTransactionalScope(scope, working))
			if err != nil {
				return nil, err
			}
			rows = append(rows, subqueryRows(c, batch.outer[i], result)...)
		}
		t.writing.Lock()
		defer t.writing.Unlock()
		return rows, commitTransactionalBatch(g, p, base, working)
	}
	attempt := func() transactionOutcome {
		RecordQueryProgress(p, "transactionsStarted", 1)
		for {
			progress := NewQueryProgress()
			rows, err := run(progress)
			latest = retryableSubqueryError(err)
			if errors.Is(err, storage.ErrStale) {
				continue // the same transaction, with the data that others have committed
			}
			if err != nil {
				RecordQueryProgress(p, "transactionsRolledBack", 1)
				return transactionOutcome{started: true, rows: rows, err: err}
			}
			RecordQueryProgress(p, "transactionsCommitted", 1)
			if outer, ok := p[QueryProgressParam].(*QueryProgress); ok {
				outer.MergeCommittedData(progress)
			}
			return transactionOutcome{started: true, rows: rows}
		}
	}
	return retryTransactionBatch(t.counted(attempt), c, t.retryFor, p)
}

// counted adds the attempts to run a batch to the statistics.
func (t *transactionalSubquery) counted(attempt func() transactionOutcome) func() transactionOutcome {
	again := false
	return func() transactionOutcome {
		now := time.Now()
		queued := t.queued
		if again {
			queued = now
		}
		began := t.statistics.start(queued, now, again)
		again = true
		outcome := attempt()
		t.statistics.end(began, time.Now(), outcome.err == nil)
		return outcome
	}
}

func (t *transactionalSubquery) runRoutedBatch(batch transactionBatch) (outcome transactionOutcome) {
	defer recoverPanic(&outcome.err)
	outcome.started = true
	p, c := t.params, t.clause
	router := p[TransactionSubqueryRouterParam].(TransactionSubqueryRouter)
	query := &Query{Clauses: c.Clauses[1:]}
	inputs := make([]map[string]any, len(batch.scopes))
	for index, scope := range batch.scopes {
		inputs[index] = map[string]any(scope)
	}
	subqueryParams := paramsWithSubqueryImports(p, c.importedNames(firstRow(batch.scopes)))
	rootCollector, _ := p[QueryStatusCollectorParam].(*QueryStatusCollector)
	attempt := func() transactionOutcome {
		RecordQueryProgress(p, "transactionsStarted", 1)
		attemptProgress := NewQueryProgress()
		attemptParams := make(Params, len(subqueryParams)+1)
		for key, value := range subqueryParams {
			attemptParams[key] = value
		}
		attemptParams[QueryProgressParam] = attemptProgress
		var attemptCollector *QueryStatusCollector
		if rootCollector != nil {
			attemptCollector = &QueryStatusCollector{}
			attemptParams[QueryStatusCollectorParam] = attemptCollector
		}
		resultRows, err := router(batch.database, query, c.Source, attemptParams, inputs)
		var statuses []any
		if attemptCollector != nil {
			statuses = attemptCollector.Snapshot()
		}
		if err != nil {
			RecordQueryProgress(p, "transactionsRolledBack", 1)
			return transactionOutcome{started: true, statuses: statuses, err: err}
		}
		rowsByInput := make([][]row, len(batch.outer))
		for _, result := range resultRows {
			if result.InputIndex < 0 || result.InputIndex >= len(rowsByInput) {
				RecordQueryProgress(p, "transactionsRolledBack", 1)
				return transactionOutcome{started: true, statuses: statuses, err: fmt.Errorf("cypher: routed transactional CALL returned an invalid input row index")}
			}
			next := cloneRow(batch.outer[result.InputIndex])
			for key, value := range result.Values {
				next[key] = value
			}
			rowsByInput[result.InputIndex] = append(rowsByInput[result.InputIndex], next)
		}
		var output []row
		columns := subqueryOutputNames(query.Clauses)
		for index, values := range rowsByInput {
			if len(values) == 0 && (c.Optional || endsInFinish(query.Clauses)) {
				next := cloneRow(batch.outer[index])
				for _, column := range columns {
					next[column] = nil
				}
				output = append(output, next)
			} else {
				output = append(output, values...)
			}
		}
		RecordQueryProgress(p, "transactionsCommitted", 1)
		if outerProgress, ok := p[QueryProgressParam].(*QueryProgress); ok {
			outerProgress.MergeCommittedData(attemptProgress)
		}
		return transactionOutcome{started: true, rows: output, statuses: statuses}
	}
	outcome = retryTransactionBatch(t.counted(attempt), c, t.retryFor, p)
	if rootCollector != nil {
		rootCollector.Add(outcome.statuses...)
	}
	return outcome
}

// rowsOf returns the rows of a transaction, with its status. The rows that a
// transaction returned before its commit failed stay, except for an error that
// Neo4j finds before the rows.
func (t *transactionalSubquery) rowsOf(batch transactionBatch, outcome transactionOutcome) []row {
	rows, status := outcome.rows, t.clause.ReportStatus
	keeps := outcome.started
	if outcome.err != nil {
		keeps = status != "" && len(rows) != 0 && (t.clause.Concurrent || !transactionCommitFailedBeforeResult(outcome.err) && !transactionWriteConstraintFailed(outcome.err))
	}
	if !keeps {
		rows = make([]row, len(batch.outer))
		for i, outer := range batch.outer {
			rows[i] = cloneRow(outer)
			for _, name := range t.columns {
				rows[i][name] = nil
			}
		}
	}
	if status == "" {
		return rows
	}
	var id, message any
	if outcome.started {
		id = newTransactionStatusID()
	}
	if outcome.err != nil {
		message = transactionStatusErrorMessage(outcome.err)
	}
	for _, r := range rows {
		r[status] = map[string]any{"started": outcome.started, "committed": outcome.started && outcome.err == nil, "transactionId": id, "errorMessage": message}
	}
	return rows
}

func validateLocalTransactionalUseTargets(params Params, c SubqueryClause, rows []row, use UseClause) error {
	current, _ := params[ResolvedDatabaseParam].(string)
	if current == "" {
		return fmt.Errorf("cypher: USE in CALL ... IN TRANSACTIONS requires database-manager routing")
	}
	for _, outer := range rows {
		if err := validateLocalUseTarget(params, use, useInput(c, outer, subqueryInput(c, outer)), current); err != nil {
			return err
		}
	}
	_, err := authorizeLocalUse(current, c, paramsWithSubqueryImports(params, c.Scope))
	return err
}

func subqueryRetryDuration(seconds float64) (time.Duration, bool) {
	if seconds < 0 || math.IsInf(seconds, 0) || math.IsNaN(seconds) {
		return 0, false
	}
	nanoseconds := seconds * float64(time.Second)
	maxDuration := float64(int64(^uint64(0) >> 1))
	if nanoseconds >= maxDuration {
		return time.Duration(1<<63 - 1), true
	}
	return time.Duration(nanoseconds), true
}

func transactionErrorWithCommittedBatches(err error, committed int) error {
	if err == nil || strings.Contains(err.Error(), "Transactions committed:") {
		return err
	}
	transactions := fmt.Sprintf("Transactions committed: %d", committed)
	var failure *csvFailure
	if errors.As(err, &failure) {
		return &csvFailure{failure.err, failure.place + ", " + transactions}
	}
	return fmt.Errorf("%w (%s)", err, transactions)
}
