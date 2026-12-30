package db

import (
	"errors"
	"fmt"
	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
	"github.com/gzigurellasLab/GrafQLite/internal/storage"
	"os"
	"slices"
	"strings"
)

const databaseAccessLockInstanceParam = "__gql.databaseAccessLockInstance"
const maxRememberedExplainedPlans = 512

func explainedPlanKey(source string) string {
	source = strings.TrimSpace(source)
	fields := strings.Fields(source)
	if len(fields) != 0 && (strings.EqualFold(fields[0], "EXPLAIN") || strings.EqualFold(fields[0], "PROFILE")) {
		return strings.TrimSpace(source[len(fields[0]):])
	}
	return strings.TrimSpace(source)
}

func (d *DB) rememberExplainedPlan(source string) {
	source = explainedPlanKey(source)
	if d == nil || source == "" {
		return
	}
	d.planCacheMu.Lock()
	defer d.planCacheMu.Unlock()
	if d.explainedPlans == nil {
		d.explainedPlans = make(map[string]struct{})
	}
	if len(d.explainedPlans) >= maxRememberedExplainedPlans {
		clear(d.explainedPlans)
	}
	d.explainedPlans[source] = struct{}{}
}

func (d *DB) hasExplainedPlan(source string) bool {
	source = explainedPlanKey(source)
	if d == nil || source == "" {
		return false
	}
	d.planCacheMu.RLock()
	_, found := d.explainedPlans[source]
	d.planCacheMu.RUnlock()
	return found
}

func useTargetRoutesToDatabase(target, current string, routeValue any) bool {
	if strings.EqualFold(target, current) {
		return true
	}
	route, ok := routeValue.(managerUseRoutingContext)
	return ok && strings.EqualFold(route.database, current)
}

func (d *DB) Query(src string) (*cypher.Result, error) {
	return d.QueryParams(src, nil)
}

// QueryParams parses and executes a Cypher statement with query parameters.
func (d *DB) QueryParams(src string, p cypher.Params) (*cypher.Result, error) {
	src, err := cypher.DecodeUnicodeEscapes(src)
	if err != nil {
		return nil, err
	}
	src, use := NormalizeCommand(src)
	if use != "" && !useTargetRoutesToDatabase(use, d.databaseName, p[managerUseRoutingContextParam]) {
		return nil, fmt.Errorf("database %q does not exist", use)
	}
	return d.queryParams(src, p, nil)
}

func (d *DB) queryParams(src string, p cypher.Params, inputRows []map[string]any) (*cypher.Result, error) {
	return d.queryParamsWithInitialVariables(src, p, inputRows, nil)
}

func (d *DB) queryParamsWithInitialVariables(src string, p cypher.Params, inputRows []map[string]any, initialVariables []string) (*cypher.Result, error) {
	// Hold the database access lock for the full statement. A topology move can
	// fence this database with SetReadOnly(true), which waits for all statements
	// already in flight before a source snapshot is taken.
	d.accessMu.RLock()
	defer d.accessMu.RUnlock()
	params := make(cypher.Params, len(p)+1)
	for key, value := range p {
		params[key] = value
	}
	params[databaseAccessLockInstanceParam] = d
	params[cypher.ChangeCaptureServiceParam] = d
	params[cypher.DatabaseCheckpointParam] = func() error { return d.Checkpoint() }
	transactionID := d.transactionID(params)
	params[cypher.DatabaseTransactionIDParam] = transactionID
	params[cypher.DatabaseListLocksParam] = func() ([][]any, error) { return d.listLocks(), nil }
	if _, ok := params["__gql.databaseInfo"]; !ok {
		params["__gql.databaseInfo"] = map[string]any{
			"id":           d.info.ID,
			"name":         d.databaseName,
			"creationDate": d.info.CreationDate,
		}
	}
	if _, ok := params["__gql.schemaTokens"]; !ok {
		params["__gql.schemaTokens"] = d.schemaTokenSnapshot()
	}
	if _, ok := params["__gql.statsIndexes"]; !ok {
		indexes, constraints := d.statsSchemaRows()
		params["__gql.statsIndexes"] = indexes
		params["__gql.statsConstraints"] = constraints
	}
	if _, ok := params["__gql.statsIndexRows"]; !ok {
		params["__gql.statsIndexRows"] = func() []any { return d.statsIndexRows() }
	}
	if _, ok := params["__gql.indexNames"]; !ok {
		params["__gql.indexNames"] = d.IndexNames()
	}
	p = params
	// This DB handle is already pinned to one concrete graph. Keeping its
	// identity in the execution context lets nested USE clauses select this
	// same file without requiring a database manager, while still rejecting
	// attempts to route to another database.
	p[cypher.ResolvedDatabaseParam] = d.databaseName
	if inputRows == nil {
		if result, handled, err := d.querySchemaTokenProcedure(src, p); handled {
			return result, err
		}
		if result, handled, err := d.queryVectorIndexProcedure(src, p); handled {
			return result, err
		}
		if result, handled, err := d.querySchemaStatement(src, p); handled {
			return result, err
		}
		if result, handled, err := d.queryGraphTypeStatement(src, p); handled {
			return result, err
		}
		if result, handled, err := d.queryAdministration(src, p); handled {
			return result, err
		}
	}
	q, err := cypher.Parse(src)
	if err != nil {
		return nil, err
	}
	if !q.Explain && cypher.IsCommandPlaceholder(q) {
		return nil, fmt.Errorf("cypher: this command is not supported here")
	}
	if q.Explain {
		d.rememberExplainedPlan(q.Source)
	} else if d.hasExplainedPlan(q.Source) {
		p = make(cypher.Params, len(p)+1)
		for key, value := range params {
			p[key] = value
		}
		p[cypher.ExplainedQueryPlanParam] = true
	}
	if databaseName, selected, err := cypher.ResolveUseDatabase(q, p); err != nil {
		return nil, err
	} else if selected {
		if !useTargetRoutesToDatabase(databaseName, d.databaseName, p[managerUseRoutingContextParam]) {
			return nil, fmt.Errorf("database %q does not exist", databaseName)
		}
		p[cypher.ResolvedDatabaseParam] = d.databaseName
	}
	if cypher.HasTransactionalSubquery(q) {
		return d.queryTransactionalSubqueriesFromRows(q, p, inputRows, initialVariables)
	}
	if cypher.HasCreate(q) {
		if err := d.ensureWritable(); err != nil {
			return &cypher.Result{}, err
		}
		d.constraintsMu.RLock()
		defer d.constraintsMu.RUnlock()
		// Multi-writer: execute on a private clone with no global lock held (writers run concurrently), then
		// commit optimistically. On a write conflict we retry against a fresh snapshot; bounded so a livelock
		// cannot spin forever.
		// Conflicts are transient (a retried CREATE re-clones a fresh base and allocates new IDs), so we retry
		// until success. The cap is only a safety bound against pathological livelock; finite workloads always
		// terminate well before it because each retry advances the base past prior concurrent commits.
		const maxAttempts = 100_000
		var lastErr error
		outerProgress, _ := p[cypher.QueryProgressParam].(*cypher.QueryProgress)
		for range maxAttempts {
			// Count only the attempt that commits.
			progress := cypher.NewQueryProgress()
			if outerProgress != nil {
				p[cypher.QueryProgressParam] = progress
			}
			// Capture the base version and its graph atomically so they can never skew apart; a skewed pair would let a
			// writer re-allocate an ID another commit just created and pass conflict detection (a lost update).
			base, before := d.ds.Snapshot()
			next := graph.Clone(before)
			res, err := executeCypherRowsWithInitialVariables(next, q, p, inputRows, initialVariables)
			if err != nil {
				return res, err // failed write: nothing is logged or applied
			}
			if err := validateConstraints(next, d.constraints); err != nil {
				return res, err
			}
			d.constraintsMu.RLock()
			graphType := d.graphType
			d.constraintsMu.RUnlock()
			if err := validateGraphType(next, graphType); err != nil {
				return res, err
			}
			delta := storage.DiffGraphs(before, next)
			if len(delta) == 0 && os.Getenv("GDB_DBG_COMMIT") != "" {
				fmt.Fprintf(os.Stderr, "EMPTY-DELTA write base=%d beforeNodes=%d nextNodes=%d\n", base, before.NodeCount(), next.NodeCount())
			}
			cerr := d.commitTxWithChangeCapture(base, before, next, delta)
			if cerr == nil {
				outerProgress.MergeCommittedData(progress)
				return res, nil
			}
			lastErr = cerr
			if !errors.Is(cerr, storage.ErrConflict) {
				return res, cerr // non-conflict error: do not retry
			}
			// conflict: another commit touched our write set; loop to rebase and try again
		}
		return nil, lastErr
	}
	// Read: run against a consistent MVCC snapshot of the committed state. No lock is taken, so concurrent
	// reads never block each other or writers.
	snap := d.Begin()
	res, err := executeCypherRowsWithInitialVariables(snap.g, q, p, inputRows, initialVariables)
	return res, err
}

func executeCypherRows(g *graph.Graph, q *cypher.Query, p cypher.Params, inputRows []map[string]any) (*cypher.Result, error) {
	return executeCypherRowsWithInitialVariables(g, q, p, inputRows, nil)
}

func executeCypherRowsWithInitialVariables(g *graph.Graph, q *cypher.Query, p cypher.Params, inputRows []map[string]any, initialVariables []string) (*cypher.Result, error) {
	if inputRows == nil {
		return cypher.ExecParams(g, q, p)
	}
	return cypher.ExecParamsFromRowsWithInitialVariables(g, q, p, inputRows, initialVariables)
}

// queryTransactionalSubqueries persists every successful inner batch before
// the next batch runs. A later failure therefore leaves earlier batches
// committed, matching CALL ... IN TRANSACTIONS semantics.
func (d *DB) queryTransactionalSubqueries(q *cypher.Query, params cypher.Params) (*cypher.Result, error) {
	return d.queryTransactionalSubqueriesFromRows(q, params, nil, nil)
}

func (d *DB) queryTransactionalSubqueriesFromRows(q *cypher.Query, params cypher.Params, inputRows []map[string]any, declared []string) (*cypher.Result, error) {
	transactionID := d.transactionID(params)
	write := cypher.HasWrite(q)
	if write {
		if err := d.ensureWritable(); err != nil {
			return &cypher.Result{}, err
		}
		d.constraintsMu.RLock()
		defer d.constraintsMu.RUnlock()
	}
	_, baseline := d.ds.Snapshot()
	next := graph.Clone(baseline)
	graphType := d.graphType
	if write {
		graphType = d.graphType
	}
	commitCandidate := func(before, candidate *graph.Graph) error {
		if !write {
			return nil
		}
		if err := validateConstraints(candidate, d.constraints); err != nil {
			return err
		}
		if err := validateGraphType(candidate, graphType); err != nil {
			return err
		}
		delta := storage.DiffGraphs(before, candidate)
		if len(delta) == 0 {
			return nil
		}
		owner := newWriteLockOwner()
		waited, err := d.writeLocks.acquireForTransaction(owner, storage.MutationLockKeys(delta), cypher.LockAcquisitionTimeout(), transactionID)
		if err != nil {
			return err
		}
		if waited {
			return &lockSnapshotChangedError{}
		}
		defer d.writeLocks.release(owner)
		const maxAttempts = 100_000
		for range maxAttempts {
			currentLSN, current := d.ds.Snapshot()
			rebased := graph.Clone(current)
			if err := storage.ApplyMutationsRebased(rebased, delta); err != nil {
				return err
			}
			if err := validateConstraints(rebased, d.constraints); err != nil {
				return err
			}
			if err := validateGraphType(rebased, graphType); err != nil {
				return err
			}
			rebasedDelta := storage.DiffGraphs(current, rebased)
			if err := d.commitTxWithChangeCapture(currentLSN, current, rebased, rebasedDelta); err != nil {
				if errors.Is(err, storage.ErrConflict) {
					continue
				}
				return err
			}
			_, baseline = d.ds.Snapshot()
			graph.ReplaceInto(candidate, baseline)
			return nil
		}
		return storage.ErrConflict
	}
	if write {
		params[cypher.TransactionBatchCommitParam] = cypher.TransactionBatchCommitFunc(commitCandidate)
		params[cypher.TransactionBatchRefreshParam] = cypher.TransactionBatchRefreshFunc(func() *graph.Graph {
			_, current := d.ds.Snapshot()
			return graph.Clone(current)
		})
	}
	result, err := executeCypherRowsWithInitialVariables(next, q, params, inputRows, declared)
	if err != nil {
		return result, err
	}
	if err := commitCandidate(baseline, next); err != nil {
		return result, err
	}
	return result, nil
}

func isAdminWordByte(value byte) bool {
	return value == '_' || value >= '0' && value <= '9' || value >= 'a' && value <= 'z' || value >= 'A' && value <= 'Z'
}

// showExecutor runs the query of a SHOW command with its table as input rows.
type showExecutor = func(string, cypher.Params, []map[string]any, []string) (*cypher.Result, error)

// showYield runs the text after YIELD in a SHOW command as a query on the
// rows of its table. Without an executor it has no graph to read or change.
func showYield(text string, source *cypher.Result, execute showExecutor, mode string, queryParams ...cypher.Params) (*cypher.Result, error) {
	queryText, columns, err := cypher.ShowYieldQuery(text, source.Columns)
	if err != nil {
		return nil, err
	}
	if mode != "" {
		queryText = mode + " " + queryText
	}
	// Rows has durations and other values as text for display.
	rows := source.Rows
	if len(source.RawRows) == len(rows) {
		rows = source.RawRows
	}
	input := make([]map[string]any, len(rows))
	for index, row := range rows {
		input[index] = make(map[string]any, len(columns))
		for _, column := range columns {
			if at := slices.Index(source.Columns, column); at < len(row) {
				input[index][column] = row[at]
			} else {
				input[index][column] = nil
			}
		}
	}
	params := cypher.Params(nil)
	if len(queryParams) != 0 {
		params = queryParams[0]
	}
	if execute != nil {
		return execute(queryText, params, input, columns)
	}
	query, err := cypher.Parse(queryText)
	if err != nil {
		return nil, err
	}
	if query.Union != nil {
		return nil, fmt.Errorf("cypher: UNION is not permitted after a SHOW YIELD pipeline")
	}
	for _, clause := range query.Clauses {
		switch clause := clause.(type) {
		case cypher.WithClause, cypher.ReturnClause, cypher.UnwindClause,
			cypher.LetClause, cypher.ForClause, cypher.FilterClause,
			cypher.NextClause, cypher.FinishClause, cypher.WhereClause:
		case cypher.CallClause:
			_, worksOnSystem, _, _ := cypher.ProcedureMetadata(clause.Proc)
			if clause.Optional || !worksOnSystem || !cypher.ProcedureIsReadOnly(clause.Proc) {
				return nil, fmt.Errorf("cypher: procedure CALL %s is not supported after SHOW YIELD", clause.Proc)
			}
		default:
			return nil, fmt.Errorf("cypher: clause %T is not supported after SHOW YIELD", clause)
		}
	}
	return cypher.ExecParamsFromRowsWithInitialVariables(graph.New(), query, params, input, columns)
}

// ShowAdminPipeline applies the same projection/filter/order semantics used
// by the database's SHOW views to an administrative result owned by another
// package, such as Bolt user administration.
func ShowAdminPipeline(src, prefix string, source *cypher.Result, queryParams ...cypher.Params) (*cypher.Result, bool, error) {
	return ShowAdminPipelineWithExecutor(src, prefix, source, nil, queryParams...)
}

// ShowAdminPipelineWithExecutor continues a SHOW table source through the
// owning database's normal Cypher executor. Bolt callers must authorize the
// complete query before invoking this helper.
func ShowAdminPipelineWithExecutor(src, prefix string, source *cypher.Result, execute showExecutor, queryParams ...cypher.Params) (*cypher.Result, bool, error) {
	text := strings.TrimSpace(src)
	if len(text) < len(prefix) || !strings.EqualFold(text[:len(prefix)], prefix) {
		return nil, false, nil
	}
	result, err := showYield(text[len(prefix):], source, execute, "", queryParams...)
	return result, true, err
}

// ShowAdminPipelineWithCypher continues an administrative table source using
// this database's query executor, preserving its graph, transaction, and
// commit semantics for general Cypher clauses.
func (d *DB) ShowAdminPipelineWithCypher(src, prefix string, source *cypher.Result, queryParams ...cypher.Params) (*cypher.Result, bool, error) {
	return ShowAdminPipelineWithExecutor(src, prefix, source, d.queryParamsWithInitialVariables, queryParams...)
}

// Begin starts a read transaction, capturing an MVCC snapshot of the current committed state: an immutable
// graph reference plus the commit LSN at which it was taken. Reads run against this frozen view; commits that
// land after Begin() are invisible to it (snapshot isolation). The returned Snapshot is safe for concurrent use.
