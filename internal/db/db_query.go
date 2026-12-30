package db

import (
	"errors"
	"fmt"
	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
	"github.com/gzigurellasLab/GrafQLite/internal/storage"
	"os"
	"sort"
	"strconv"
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

// showAdminPipeline applies the read-only projection clauses commonly
// used with Neo4j's SHOW table outputs. Keep this separate from the
// Cypher parser: SHOW is an administrative table source, not a graph clause,
// but its YIELD/WHERE/RETURN/ORDER BY tail still has observable semantics.
func showAdminPipeline(src, prefix string, source *cypher.Result, queryParams ...cypher.Params) (*cypher.Result, bool, error) {
	return showAdminPipelineWithExecutor(src, prefix, source, nil, queryParams...)
}

func showAdminPipelineWithExecutor(src, prefix string, source *cypher.Result, execute func(string, cypher.Params, []map[string]any, []string) (*cypher.Result, error), queryParams ...cypher.Params) (*cypher.Result, bool, error) {
	text := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(src), ";"))
	if len(text) < len(prefix) || !strings.EqualFold(text[:len(prefix)], prefix) {
		return nil, false, nil
	}
	rest := strings.TrimSpace(text[len(prefix):])
	if result, handled, err := showGeneralCypherPipelineWithExecutor(rest, source, execute, queryParams...); handled {
		return result, true, err
	}
	returnAt := indexFold(rest, " RETURN ")
	hasReturn := returnAt >= 0
	yieldText := rest
	returnText := ""
	if hasReturn {
		yieldText = strings.TrimSpace(rest[:returnAt])
		returnText = strings.TrimSpace(rest[returnAt+len(" RETURN "):])
	}
	whereText := ""
	if whereAt := indexFold(yieldText, " WHERE "); whereAt >= 0 {
		whereText = strings.TrimSpace(yieldText[whereAt+len(" WHERE "):])
		yieldText = strings.TrimSpace(yieldText[:whereAt])
	}
	yieldText, yieldOrder, yieldSkip, yieldLimit, err := parseShowPageOptions(yieldText)
	if err != nil {
		return nil, true, err
	}
	returnOrder, returnSkip, returnLimit := "", 0, -1
	if hasReturn {
		returnText, returnOrder, returnSkip, returnLimit, err = parseShowPageOptions(returnText)
		if err != nil {
			return nil, true, err
		}
	}

	available := make(map[string]int, len(source.Columns))
	for i, column := range source.Columns {
		available[column] = i
	}
	selected, err := parseShowSelectors(yieldText, available)
	if err != nil {
		return nil, true, err
	}
	var whereQuery *cypher.Query
	if whereText != "" {
		whereQuery, err = cypher.Parse("WHERE " + whereText + " RETURN true AS __showMatch")
		if err != nil {
			return nil, true, err
		}
		variables := make([]string, 0, len(available)+len(selected))
		for name := range available {
			variables = append(variables, name)
		}
		for _, selector := range selected {
			variables = append(variables, selector.alias)
		}
		if err := cypher.AnalyzeQueryWithInitialVariables(whereQuery, variables); err != nil {
			return nil, true, err
		}
	}
	rows := make([]map[string]any, 0, len(source.Rows))
	whereParams := mergeShowQueryParams(queryParams)
	for _, row := range source.Rows {
		values := make(map[string]any, len(source.Columns))
		for i, column := range source.Columns {
			if i < len(row) {
				values[column] = row[i]
			}
		}
		projected := make(map[string]any, len(selected))
		for _, selector := range selected {
			projected[selector.alias] = values[selector.source]
		}
		if whereQuery != nil {
			filterValues := make(map[string]any, len(values)+len(projected))
			for name, value := range values {
				filterValues[name] = value
			}
			for name, value := range projected {
				filterValues[name] = value
			}
			filtered, err := cypher.ExecParamsFromRows(graph.New(), whereQuery, whereParams, []map[string]any{filterValues})
			if err != nil {
				return nil, true, err
			}
			if len(filtered.Rows) == 0 || len(filtered.Rows[0]) == 0 || filtered.Rows[0][0] != true {
				continue
			}
		}
		rows = append(rows, projected)
	}
	rows = pageShowRows(rows, yieldOrder, yieldSkip, yieldLimit)
	returned := selected
	if hasReturn {
		selectedColumns := make(map[string]int, len(selected))
		for i, selector := range selected {
			selectedColumns[selector.alias] = i
		}
		returned, err = parseShowSelectors(returnText, selectedColumns)
		if err != nil {
			return nil, true, err
		}
	}
	if hasReturn {
		rows = pageShowRows(rows, returnOrder, returnSkip, returnLimit)
	}
	result := &cypher.Result{}
	for _, selector := range returned {
		result.Columns = append(result.Columns, selector.alias)
	}
	for _, row := range rows {
		out := make([]any, len(returned))
		for i, selector := range returned {
			out[i] = row[selector.source]
		}
		result.Rows = append(result.Rows, out)
		result.RawRows = append(result.RawRows, out)
	}
	return result, true, nil
}

func mergeShowQueryParams(queryParams []cypher.Params) cypher.Params {
	merged := make(cypher.Params)
	for _, params := range queryParams {
		for key, value := range params {
			merged[key] = value
		}
	}
	return merged
}

// showGeneralCypherPipeline hands YIELD rows to the regular Cypher executor
// when a modern SHOW command continues with another read-only pipeline clause
// such as WITH, UNWIND, LET, FOR, or FILTER. Administration adapters remain
// table sources; this path rejects graph access and updates because it has
// neither a selected graph context nor their ordinary authorization hooks.
// Procedure calls are allowed only when registry metadata marks them as
// available on the system database and read-only, since execution uses a
// disposable virtual-system graph.
func showGeneralCypherPipeline(rest string, source *cypher.Result, queryParams ...cypher.Params) (*cypher.Result, bool, error) {
	return showGeneralCypherPipelineWithExecutorMode(rest, source, nil, "", queryParams...)
}

// showGeneralCypherPipelineWithExecutor allows an owning DB adapter to hand a
// SHOW YIELD continuation to its ordinary query path. This preserves the
// selected graph, transaction, and commit semantics for general clauses.
func showGeneralCypherPipelineWithExecutor(rest string, source *cypher.Result, execute func(string, cypher.Params, []map[string]any, []string) (*cypher.Result, error), queryParams ...cypher.Params) (*cypher.Result, bool, error) {
	return showGeneralCypherPipelineWithExecutorMode(rest, source, execute, "", queryParams...)
}

// showGeneralCypherPipelineWithExecutorMode is the same table-source handoff,
// with an optional EXPLAIN/PROFILE prefix applied to the continuation before
// it reaches the ordinary Cypher executor.
func showGeneralCypherPipelineWithExecutorMode(rest string, source *cypher.Result, execute func(string, cypher.Params, []map[string]any, []string) (*cypher.Result, error), mode string, queryParams ...cypher.Params) (*cypher.Result, bool, error) {
	if source == nil {
		return nil, false, nil
	}
	available := make(map[string]int, len(source.Columns))
	for index, column := range source.Columns {
		available[column] = index
	}
	markers := []string{"OPTIONAL CALL", "OPTIONAL MATCH", "WHERE", "MATCH", "WITH", "UNWIND", "LET", "FOR", "FILTER", "NEXT", "FINISH", "SEARCH", "CALL", "RETURN", "CREATE", "MERGE", "SET", "REMOVE", "DELETE", "INSERT", "USE", "OFFSET", "UNION"}
	for position := 0; position < len(rest); position++ {
		if !strings.ContainsRune(" \t\r\n", rune(rest[position])) {
			continue
		}
		selectorsText := strings.TrimSpace(rest[:position])
		if selectorsText == "" {
			continue
		}
		selectors, err := parseShowSelectors(selectorsText, available)
		if err != nil {
			continue
		}
		tail := strings.TrimSpace(rest[position:])
		upperTail := strings.ToUpper(tail)
		marker := ""
		for _, candidate := range markers {
			if strings.HasPrefix(upperTail, candidate) && (len(tail) == len(candidate) || !isAdminWordByte(tail[len(candidate)])) {
				marker = candidate
				break
			}
		}
		if marker == "" {
			continue
		}
		if marker == "WHERE" && mode == "" {
			parsed, parseErr := cypher.Parse("WITH * " + tail)
			hasGeneralContinuation := false
			if parseErr == nil {
				for index, clause := range parsed.Clauses {
					if index == 0 {
						continue // the synthetic WITH carries the SHOW row scope
					}
					if _, isReturn := clause.(cypher.ReturnClause); !isReturn {
						hasGeneralContinuation = true
						break
					}
				}
			}
			if !hasGeneralContinuation {
				continue // the ordinary SHOW YIELD WHERE/RETURN adapter handles this tail
			}
		}
		queryText := "WITH * " + tail
		if marker == "RETURN" {
			// SHOW YIELD rows already define the input scope. A RETURN-only
			// continuation must start from that scope directly: synthetic WITH *
			// is not valid when the executor is seeded with external columns.
			queryText = tail
		}
		queryText = showPipelineModePrefix(queryText, mode)
		query, err := cypher.Parse(queryText)
		if err != nil {
			return nil, true, err
		}
		if query.Union != nil && execute == nil {
			return nil, true, fmt.Errorf("cypher: UNION is not permitted after a SHOW YIELD pipeline")
		}
		for _, clause := range query.Clauses {
			if call, ok := clause.(cypher.CallClause); ok {
				_, worksOnSystem, _, _ := cypher.ProcedureMetadata(call.Proc)
				if (call.Optional && execute == nil) || !worksOnSystem || !cypher.ProcedureIsReadOnly(call.Proc) {
					return nil, true, fmt.Errorf("cypher: procedure CALL %s is not supported after SHOW YIELD", call.Proc)
				}
			}
		}
		if execute == nil {
			for _, clause := range query.Clauses {
				switch clause.(type) {
				case cypher.WithClause, cypher.ReturnClause, cypher.UnwindClause,
					cypher.LetClause, cypher.ForClause, cypher.FilterClause,
					cypher.NextClause, cypher.FinishClause, cypher.WhereClause:
				case cypher.CallClause:
				default:
					return nil, true, fmt.Errorf("cypher: clause %T is not supported after SHOW YIELD", clause)
				}
			}
		}
		input := make([]map[string]any, 0, len(source.Rows))
		for _, row := range source.Rows {
			projected := make(map[string]any, len(selectors))
			for _, selector := range selectors {
				if index := available[selector.source]; index < len(row) {
					projected[selector.alias] = row[index]
				} else {
					projected[selector.alias] = nil
				}
			}
			input = append(input, projected)
		}
		params := cypher.Params(nil)
		if len(queryParams) != 0 {
			params = queryParams[0]
		}
		declared := make([]string, len(selectors))
		for index, selector := range selectors {
			declared[index] = selector.alias
		}
		if execute != nil {
			result, err := execute(queryText, params, input, declared)
			return result, true, err
		}
		result, err := cypher.ExecParamsFromRowsWithInitialVariables(graph.New(), query, params, input, declared)
		return result, true, err
	}
	return nil, false, nil
}

func showPipelineModePrefix(queryText, mode string) string {
	if mode == "" {
		return queryText
	}
	return mode + " " + queryText
}

func isAdminWordByte(value byte) bool {
	return value == '_' || value >= '0' && value <= '9' || value >= 'a' && value <= 'z' || value >= 'A' && value <= 'Z'
}

// parseShowPageOptions accepts the optional ordering and pagination tail
// available after a SHOW YIELD/RETURN projection. -1 means no LIMIT.
func parseShowPageOptions(text string) (selectors, order string, skip, limit int, err error) {
	limit = -1
	text = strings.TrimSpace(text)
	seen := map[string]bool{}
	lastRank := 0
	for {
		position := firstShowOption(text)
		if position < 0 {
			if selectors == "" {
				selectors = strings.TrimSpace(text)
			}
			break
		}
		if selectors == "" {
			selectors = strings.TrimSpace(text[:position])
		}
		tail := strings.TrimSpace(text[position:])
		name, width := "", 0
		for _, option := range []string{"ORDER BY", "SKIP", "OFFSET", "LIMIT"} {
			if strings.HasPrefix(strings.ToUpper(tail), option+" ") {
				name, width = option, len(option)
				break
			}
		}
		if name == "" {
			err = fmt.Errorf("cypher: invalid SHOW pagination option")
			return
		}
		argument := strings.TrimSpace(tail[width:])
		next := firstShowOption(argument)
		if next >= 0 {
			argument, text = strings.TrimSpace(argument[:next]), argument[next:]
		} else {
			text = ""
		}
		canonical := name
		if canonical == "OFFSET" {
			canonical = "SKIP"
		}
		if seen[canonical] {
			return "", "", 0, -1, fmt.Errorf("cypher: duplicate SHOW %s option", canonical)
		}
		seen[canonical] = true
		rank := map[string]int{"ORDER BY": 1, "SKIP": 2, "LIMIT": 3}[canonical]
		if rank < lastRank {
			return "", "", 0, -1, fmt.Errorf("cypher: SHOW %s must precede later pagination options", canonical)
		}
		lastRank = rank
		switch name {
		case "ORDER BY":
			order = argument
			if _, _, err = parseShowOrder(order); err != nil {
				return
			}
		case "SKIP", "OFFSET", "LIMIT":
			value, parseErr := strconv.Atoi(argument)
			if parseErr != nil || value < 0 {
				err = fmt.Errorf("cypher: SHOW %s requires a non-negative integer", name)
				return
			}
			if canonical == "SKIP" {
				skip = value
			} else {
				limit = value
			}
		}
		if text == "" {
			break
		}
	}
	return
}

func firstShowOption(text string) int {
	position := -1
	for _, candidate := range []string{" ORDER BY ", " SKIP ", " OFFSET ", " LIMIT "} {
		if at := indexFold(text, candidate); at >= 0 && (position < 0 || at < position) {
			position = at
		}
	}
	return position
}

func pageShowRows(rows []map[string]any, orderText string, skip, limit int) []map[string]any {
	if orderText != "" {
		order, descending, _ := parseShowOrder(orderText)
		sort.SliceStable(rows, func(i, j int) bool {
			left, right := fmt.Sprint(rows[i][order]), fmt.Sprint(rows[j][order])
			if descending {
				return left > right
			}
			return left < right
		})
	}
	if skip > len(rows) {
		skip = len(rows)
	}
	rows = rows[skip:]
	if limit >= 0 && limit < len(rows) {
		rows = rows[:limit]
	}
	return rows
}

// ShowAdminPipeline applies the same projection/filter/order semantics used
// by the database's SHOW views to an administrative result owned by another
// package, such as Bolt user administration.
func ShowAdminPipeline(src, prefix string, source *cypher.Result, queryParams ...cypher.Params) (*cypher.Result, bool, error) {
	return showAdminPipeline(src, prefix, source, queryParams...)
}

// ShowAdminPipelineWithExecutor continues a SHOW table source through the
// owning database's normal Cypher executor. Bolt callers must authorize the
// complete query before invoking this helper.
func ShowAdminPipelineWithExecutor(src, prefix string, source *cypher.Result, execute func(string, cypher.Params, []map[string]any, []string) (*cypher.Result, error), queryParams ...cypher.Params) (*cypher.Result, bool, error) {
	return showAdminPipelineWithExecutor(src, prefix, source, execute, queryParams...)
}

// ShowAdminPipelineWithCypher continues an administrative table source using
// this database's query executor, preserving its graph, transaction, and
// commit semantics for general Cypher clauses.
func (d *DB) ShowAdminPipelineWithCypher(src, prefix string, source *cypher.Result, queryParams ...cypher.Params) (*cypher.Result, bool, error) {
	return ShowAdminPipelineWithExecutor(src, prefix, source, func(continuation string, values cypher.Params, rows []map[string]any, declared []string) (*cypher.Result, error) {
		return d.queryParamsWithInitialVariables(continuation, values, rows, declared)
	}, queryParams...)
}

type showSelector struct{ source, alias string }

func parseShowSelectors(text string, available map[string]int) ([]showSelector, error) {
	if strings.TrimSpace(text) == "*" {
		if available == nil {
			return nil, fmt.Errorf("cypher: SHOW PROCEDURES RETURN * requires YIELD columns")
		}
		out := make([]showSelector, 0, len(available))
		for column := range available {
			out = append(out, showSelector{source: column, alias: column})
		}
		sort.Slice(out, func(i, j int) bool { return available[out[i].source] < available[out[j].source] })
		return out, nil
	}
	var out []showSelector
	for _, item := range strings.Split(text, ",") {
		fields := strings.Fields(strings.TrimSpace(item))
		if len(fields) == 0 || len(fields) > 3 || (len(fields) == 3 && !strings.EqualFold(fields[1], "AS")) {
			return nil, fmt.Errorf("cypher: invalid SHOW PROCEDURES selector %q", item)
		}
		selector := showSelector{source: fields[0], alias: fields[0]}
		if len(fields) == 3 {
			selector.alias = fields[2]
		}
		if available != nil {
			if _, ok := available[selector.source]; !ok {
				return nil, fmt.Errorf("cypher: unknown SHOW PROCEDURES column %q", selector.source)
			}
		}
		out = append(out, selector)
	}
	return out, nil
}

func parseShowOrder(text string) (string, bool, error) {
	fields := strings.Fields(strings.TrimSpace(text))
	if len(fields) == 0 || len(fields) > 2 {
		return "", false, fmt.Errorf("cypher: invalid SHOW PROCEDURES ORDER BY")
	}
	return fields[0], len(fields) == 2 && strings.EqualFold(fields[1], "DESC"), nil
}

func indexFold(text, needle string) int {
	return strings.Index(strings.ToLower(text), strings.ToLower(needle))
}

// Begin starts a read transaction, capturing an MVCC snapshot of the current committed state: an immutable
// graph reference plus the commit LSN at which it was taken. Reads run against this frozen view; commits that
// land after Begin() are invisible to it (snapshot isolation). The returned Snapshot is safe for concurrent use.
