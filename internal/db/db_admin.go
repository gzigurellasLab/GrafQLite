package db

import (
	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"slices"
	"strings"
	"time"
)

// ActiveLockCountParam has the function that counts the locks of a transaction,
// given the name of its database and its ID.
const ActiveLockCountParam = "__gql.activeLockCount"

// SelectedTransactionsParam has the IDs after SHOW TRANSACTIONS, as a []any.
const SelectedTransactionsParam = "__gql.selectedTransactions"

func (d *DB) showTransactions(params cypher.Params) *cypher.Result {
	version, _ := params[cypher.CypherVersionParam].(string)
	cypher25 := strings.HasPrefix(strings.TrimSpace(version), "25")
	result := &cypher.Result{}
	for _, column := range transactionRow(nil, nil, cypher25) {
		result.Columns = append(result.Columns, column.name)
	}
	connections, _ := params["__gql.connections"].([]map[string]any)
	if len(connections) == 0 {
		if connection, ok := params["__gql.connection"].(map[string]any); ok {
			connections = []map[string]any{connection}
		}
	}
	wanted, onlyWanted := params[SelectedTransactionsParam].([]any)
	lockCount, _ := params[ActiveLockCountParam].(func(database, transactionID string) int64)
	for _, connection := range connections {
		if connection["idle"] == true {
			continue
		}
		row := make([]any, len(result.Columns))
		id := ""
		for i, column := range transactionRow(connection, lockCount, cypher25) {
			row[i] = column.value
			if column.name == "transactionId" {
				id = column.value.(string)
			}
		}
		if onlyWanted && !slices.Contains(wanted, any(id)) {
			continue
		}
		result.Rows = append(result.Rows, row)
		result.RawRows = append(result.RawRows, row)
	}
	return result
}

type showColumn struct {
	name  string
	value any
}

// transactionRow describes the open transaction of a connection. The values
// that this server does not measure are null.
func transactionRow(connection map[string]any, lockCount func(database, transactionID string) int64, cypher25 bool) []showColumn {
	text := func(key string) string {
		value, _ := connection[key].(string)
		return value
	}
	mapping := func(key string) map[string]any {
		if value, _ := connection[key].(map[string]any); value != nil {
			return value
		}
		return map[string]any{}
	}
	when := func(at time.Time) any {
		if cypher25 {
			return cypher.NewDateTimeValue(at.UTC().Truncate(time.Millisecond))
		}
		return at.UTC().Format(transactionTimeFormat)
	}
	since := func(at time.Time) any {
		elapsed := max(time.Since(at), 0).Truncate(time.Millisecond)
		return cypher.NewDurationValue(0, 0, int64(elapsed/time.Second), int64(elapsed%time.Second))
	}
	noTime := cypher.NewDurationValue(0, 0, 0, 0)

	database := text("database")
	if database == "" {
		database = cypher.DefaultDatabaseName
	}
	number, _ := connection["transactionNumber"].(uint64)
	id := TransactionID(database, text("connectionId"), number)
	started, _ := connection["transactionStarted"].(time.Time)
	queryStarted, _ := connection["queryStarted"].(time.Time)
	if started.IsZero() {
		started = queryStarted
	}
	startTime, elapsedTime := connection["connectTime"], any(noTime)
	if !started.IsZero() {
		startTime, elapsedTime = when(started), since(started)
	}
	status := "Running"
	if code := text("endedWith"); code != "" {
		status = "Terminated with reason: Status.Code[" + code + "]"
	}
	locks := int64(0)
	if lockCount != nil {
		locks = lockCount(database, id)
	}

	// The columns of the current query. Their values without a query:
	planner, runtime, queryStatus, queryStartTime := "", "", "", any("")
	var queryElapsedTime, queryWaitTime, queryIdleTime, queryPages, progress any
	if cypher25 {
		queryStartTime = nil
	}
	if text("currentQuery") != "" {
		planner, runtime, queryStatus = "idp", "slotted", "running"
		queryWaitTime, queryPages = noTime, int64(0)
		if !queryStarted.IsZero() {
			queryStartTime, queryElapsedTime = when(queryStarted), since(queryStarted)
		}
		if cypher25 {
			queryIdleTime = noTime
		}
	}
	if current, ok := connection["currentQueryProgress"].(map[string]any); ok && current != nil {
		progress = current
	}

	row := []showColumn{
		{"database", database},
		{"transactionId", id},
		{"currentQueryId", text("currentQueryId")},
		{"outerTransactionId", ""},
		{"connectionId", text("connectionId")},
		{"clientAddress", text("clientAddress")},
		{"username", text("username")},
		{"metaData", mapping("metaData")},
		{"currentQuery", text("currentQuery")},
		{"parameters", mapping("parameters")},
		{"planner", planner},
		{"runtime", runtime},
		{"indexes", []any{}},
		{"startTime", startTime},
		{"currentQueryStartTime", queryStartTime},
		{"protocol", text("connector")},
		{"requestUri", text("serverAddress")},
		{"status", status},
		{"currentQueryStatus", queryStatus},
		{"statusDetails", ""},
		{"resourceInformation", map[string]any{}},
		{"activeLockCount", locks},
		{"currentQueryActiveLockCount", nil},
		{"elapsedTime", elapsedTime},
		{"cpuTime", nil},
		{"waitTime", noTime},
		{"idleTime", nil},
		{"currentQueryElapsedTime", queryElapsedTime},
		{"currentQueryCpuTime", nil},
		{"currentQueryWaitTime", queryWaitTime},
		{"currentQueryIdleTime", queryIdleTime},
		{"currentQueryAllocatedBytes", nil},
		{"allocatedDirectBytes", nil},
		{"estimatedUsedHeapMemory", nil},
		{"pageHits", int64(0)},
		{"pageFaults", int64(0)},
		{"currentQueryPageHits", queryPages},
		{"currentQueryPageFaults", queryPages},
		{"initializationStackTrace", ""},
	}
	if cypher25 {
		row = append(row, showColumn{"currentQueryProgress", progress})
	}
	return row
}

const transactionTimeFormat = "2006-01-02T15:04:05.000Z"

// TransactionStartTime returns when the transaction of a connection started,
// as text like in Neo4j.
func TransactionStartTime(connection map[string]any) any {
	if started, ok := connection["transactionStarted"].(time.Time); ok && !started.IsZero() {
		return started.UTC().Format(transactionTimeFormat)
	}
	return connection["connectTime"]
}

func showProcedures(params cypher.Params) *cypher.Result {
	version, _ := params[cypher.CypherVersionParam].(string)
	result := &cypher.Result{Columns: []string{"name", "description", "mode", "worksOnSystem", "signature", "argumentDescription", "returnDescription", "admin", "rolesExecution", "rolesBoostedExecution", "isDeprecated", "deprecatedBy", "option"}}
	for _, procedure := range cypher.RegisteredProceduresForCypherVersion(version) {
		mode := procedure.DisplayMode
		if mode == "" {
			mode = "READ"
			if procedure.Mode == cypher.TxWrite {
				mode = "WRITE"
			}
		}
		var deprecatedBy any
		if procedure.DeprecatedBy != "" {
			deprecatedBy = procedure.DeprecatedBy
		}
		options := procedure.Options
		if options == nil {
			options = map[string]any{}
		}
		execution, boosted := executingRoles(params, procedure.Name, false)
		row := []any{
			procedure.Name, procedure.Description, mode, procedure.WorksOnSystem, procedure.Signature(),
			procedure.ArgumentDescription(), procedure.ReturnDescription(), procedure.Admin, execution, boosted,
			procedure.IsDeprecated, deprecatedBy, options,
		}
		result.Rows = append(result.Rows, row)
		result.RawRows = append(result.RawRows, row)
	}
	return result
}

// executingRoles returns the roles that can execute a procedure or a function
// that is not built in, or nil if the user must not see them.
func executingRoles(params cypher.Params, name string, function bool) (execution, boosted any) {
	catalog, _ := params[cypher.ExecutionCatalogParam].(*cypher.ExecutionCatalog)
	if catalog == nil || catalog.Roles == nil {
		return nil, nil
	}
	roles, elevated := catalog.Roles(name, function)
	return cypherList(roles), cypherList(elevated)
}

// rolesColumn is null for a function that every role can run.
func rolesColumn(roles []string) any {
	if len(roles) == 0 {
		return nil
	}
	return roles
}

func showFunctions(params cypher.Params) *cypher.Result {
	columns := []string{"name", "category", "description", "signature", "isBuiltIn", "argumentDescription", "returnDescription", "aggregating", "rolesExecution", "rolesBoostedExecution", "isDeprecated", "deprecatedBy"}
	result := &cypher.Result{Columns: columns}
	version, _ := params[cypher.CypherVersionParam].(string)
	for _, function := range cypher.RegisteredFunctionsForCypherVersion(version) {
		execution, boosted := rolesColumn(function.RolesExecution), rolesColumn(function.RolesBoostedExecution)
		if _, users := params[cypher.ExecutionCatalogParam]; users {
			execution, boosted = nil, nil
			if !function.IsBuiltIn {
				execution, boosted = executingRoles(params, function.Name, true)
			}
		}
		row := []any{
			function.Name, function.Category, function.Description, function.Signature,
			function.IsBuiltIn, function.ArgumentDescription, function.ReturnDescription,
			function.Aggregating, execution, boosted,
			function.IsDeprecated, function.DeprecatedBy,
		}
		result.Rows = append(result.Rows, row)
		result.RawRows = append(result.RawRows, row)
	}
	return result
}

// IsolationLevel selects how a read transaction observes committed data. Both levels are backed by MVCC
// snapshots of the durable store; they differ only in when each statement's snapshot is captured.
