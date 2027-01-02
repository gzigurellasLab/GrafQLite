package db

import (
	"fmt"
	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
	"slices"
	"strings"
	"time"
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
	if route, ok := routeValue.(managerUseRoutingContext); ok {
		return strings.EqualFold(route.database, current)
	}
	return cypher.IsDefaultDatabaseName(target) && cypher.IsDefaultDatabaseName(current)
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
		return nil, &cypher.GraphNotFoundError{Name: use}
	}
	return d.collectStatistics(src, p, func() (*cypher.Result, error) { return d.queryParams(src, p, nil) })
}

func (d *DB) queryParams(src string, p cypher.Params, inputRows []map[string]any) (*cypher.Result, error) {
	return d.queryParamsWithInitialVariables(src, p, inputRows, nil)
}

// servicesOfDatabase are the values of setServices that a caller can give
// itself. A subquery on another database must not keep them.
var servicesOfDatabase = []string{
	"__gql.databaseInfo", "__gql.schemaTokens", "__gql.statsIndexes", "__gql.statsConstraints", "__gql.statsIndexRows", "__gql.indexNames",
}

// setServices gives a query what procedures and commands need of the database.
func (d *DB) setServices(params cypher.Params) {
	params[cypher.QueryStatisticsParam] = &d.queryStatistics
	params[cypher.ChangeCaptureServiceParam] = d
	params[cypher.DatabaseCheckpointParam] = func() error { return d.Checkpoint() }
	params[cypher.DatabaseBackupParam] = d.onlineBackup
	params[cypher.CreateTokenParam] = d.CreateToken
	params[cypher.DatabaseListLocksParam] = func() ([][]any, error) { return d.ListLocks(), nil }
	if _, ok := params["__gql.databaseInfo"]; !ok {
		params["__gql.databaseInfo"] = map[string]any{
			"id":           d.Info().ID,
			"name":         d.databaseName,
			"creationDate": d.Info().CreationDate,
		}
	}
	if _, ok := params[cypher.ShowTableParam]; !ok {
		params[cypher.ShowTableParam] = cypher.ShowTable(d.showTableOf)
	}
	if _, ok := params["__gql.schemaTokens"]; !ok {
		params["__gql.schemaTokens"] = cypher.LazyParam(func() any { return d.schemaTokenSnapshot() })
	}
	if _, ok := params["__gql.statsIndexes"]; !ok {
		params["__gql.statsIndexes"] = cypher.LazyParam(func() any { indexes, _ := d.statsSchemaRows(); return indexes })
		params["__gql.statsConstraints"] = cypher.LazyParam(func() any { _, constraints := d.statsSchemaRows(); return constraints })
	}
	if _, ok := params["__gql.statsIndexRows"]; !ok {
		params["__gql.statsIndexRows"] = func() []any { return d.statsIndexRows() }
	}
	if _, ok := params["__gql.indexNames"]; !ok {
		params["__gql.indexNames"] = cypher.LazyParam(func() any { return d.IndexNames() })
	}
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
	d.setServices(params)
	transactionID := d.transactionID(params)
	params[cypher.DatabaseTransactionIDParam] = transactionID
	memory := cypher.NewTransactionMemory(&d.memory)
	defer memory.Release()
	params[cypher.TransactionMemoryParam] = memory
	p = params
	// This DB handle is already pinned to one concrete graph. Keeping its
	// identity in the execution context lets nested USE clauses select this
	// same file without requiring a database manager, while still rejecting
	// attempts to route to another database.
	p[cypher.ResolvedDatabaseParam] = d.databaseName
	if inputRows == nil {
		if result, handled, err := d.queryVectorIndexProcedure(src, p); handled {
			return result, err
		}
		if result, handled, err := d.queryGraphTypeStatement(src, p); handled {
			return result, err
		}
		if result, handled, err := d.queryAdministration(src, p); handled {
			if err == errWrongShow {
				err = ShowError(src, p)
			}
			return result, err
		}
	}
	q, err := cypher.Parse(src)
	if err != nil {
		return nil, err
	}
	if !q.Explain && cypher.IsCommandPlaceholder(q) {
		version, _ := p[cypher.CypherVersionParam].(string)
		if err := cypher.ShowCommandError(src, version); err != nil {
			return nil, err
		}
		return nil, fmt.Errorf("cypher: this command is not supported here")
	}
	if q.SchemaCommand() != nil && !q.Explain {
		return d.querySchemaCommand(q, p)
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
			return nil, &cypher.GraphNotFoundError{Name: databaseName}
		}
		p[cypher.ResolvedDatabaseParam] = d.databaseName
	}
	if cypher.HasTransactionalSubquery(q) {
		return d.queryTransactionalSubqueriesFromRows(q, p, inputRows, initialVariables)
	}
	if cypher.HasCreate(q) {
		return d.queryWrite(q, p, func(g *graph.Graph) (*cypher.Result, error) {
			return executeCypherRowsWithInitialVariables(g, q, p, inputRows, initialVariables)
		})
	}
	// Read: run against a consistent MVCC snapshot of the committed state. No lock is taken, so concurrent
	// reads never block each other or writers.
	snap := d.Begin()
	res, err := executeCypherRowsWithInitialVariables(snap.g, q, p, inputRows, initialVariables)
	return res, err
}

// showTableOf returns the table of a SHOW command among other clauses.
func (d *DB) showTableOf(command string, params cypher.Params) (*cypher.Result, error) {
	result, handled, err := d.queryAdministration(command+" YIELD *", params)
	if err == nil && !handled {
		err = fmt.Errorf("cypher: %s is not supported here", command)
	}
	return result, err
}

func executeCypherRowsWithInitialVariables(g *graph.Graph, q *cypher.Query, p cypher.Params, inputRows []map[string]any, initialVariables []string) (*cypher.Result, error) {
	if inputRows == nil {
		return cypher.ExecParams(g, q, p)
	}
	return cypher.ExecParamsFromRowsWithInitialVariables(g, q, p, inputRows, initialVariables)
}

func (d *DB) queryTransactionalSubqueriesFromRows(q *cypher.Query, params cypher.Params, inputRows []map[string]any, declared []string) (*cypher.Result, error) {
	transactionID := d.transactionID(params)
	write := cypher.HasWrite(q)
	_, baseline := d.ds.Snapshot()
	next := graph.Clone(baseline)
	next.AllowLateDeletes()
	merge := cypher.HasMerge(q)
	started := time.Now()
	memory, _ := params[cypher.TransactionMemoryParam].(*cypher.TransactionMemory)
	commitCandidate := func(before, candidate *graph.Graph) error {
		if !write {
			return nil
		}
		w := writer{owner: newWriteLockOwner(), transactionID: transactionID, rules: lockRules{merge: merge, labels: merge}, wait: d.waitWithAccess(params), locks: true, origin: originOfTransaction(params, started)}
		defer d.writeLocks.release(w.owner)
		// Another batch can have committed since the version before.
		if err := d.publish(&w, unknownVersion, before, candidate); err != nil {
			return err
		}
		started = time.Now() // of the next batch
		memory.ForgetChanges()
		_, baseline = d.ds.Snapshot()
		graph.ReplaceInto(candidate, baseline)
		return nil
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
	return showYieldOf(cypher.ShowSource{Columns: source.Columns}, text, source, execute, mode, queryParams...)
}

func showYieldOf(table cypher.ShowSource, text string, source *cypher.Result, execute showExecutor, mode string, queryParams ...cypher.Params) (*cypher.Result, error) {
	params := cypher.Params(nil)
	if len(queryParams) != 0 {
		params = queryParams[0]
	}
	table.Version, _ = params[cypher.CypherVersionParam].(string)
	view, err := table.View(text)
	if err != nil {
		return nil, err
	}
	queryText, columns := view.Query, view.Columns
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
				input[index][column] = cypherList(row[at])
			} else {
				input[index][column] = nil
			}
		}
	}
	if execute != nil {
		result, err := execute(queryText, params, input, columns)
		return result, view.Locate(err)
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
	result, err := cypher.ExecParamsFromRowsWithInitialVariables(graph.New(), query, params, input, columns)
	return result, view.Locate(err)
}

// ShowAdminPipeline applies the same projection/filter/order semantics used
// by the database's SHOW views to an administrative result owned by another
// package, such as Bolt user administration.
func ShowAdminPipeline(src, prefix string, source *cypher.Result, queryParams ...cypher.Params) (*cypher.Result, bool, error) {
	return ShowAdminPipelineWithExecutor(src, prefix, source, nil, queryParams...)
}

// cypherList returns a list of texts as a query needs it. Other values stay as
// they are.
func cypherList(value any) any {
	texts, ok := value.([]string)
	if !ok {
		return value
	}
	list := make([]any, len(texts))
	for index, text := range texts {
		list[index] = text
	}
	return list
}

// ShowAdminPipelineWithExecutor continues a SHOW table source through the
// owning database's normal Cypher executor. Bolt callers must authorize the
// complete query before invoking this helper.
func ShowAdminPipelineWithExecutor(src, prefix string, source *cypher.Result, execute showExecutor, queryParams ...cypher.Params) (*cypher.Result, bool, error) {
	text := strings.TrimSpace(src)
	if len(text) < len(prefix) || !strings.EqualFold(text[:len(prefix)], prefix) {
		return nil, false, nil
	}
	table := cypher.ShowSource{Columns: source.Columns, Administration: !slices.ContainsFunc([]string{"DATABASES", "SETTINGS", "TRANSACTIONS", "CURRENT USER"}, func(kind string) bool {
		return prefix == "SHOW "+kind+" YIELD "
	})}
	result, err := showYieldOf(table, text[len(prefix):], source, execute, "", queryParams...)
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
