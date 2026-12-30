package db

import (
	"fmt"
	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
	"reflect"
	"slices"
	"strings"
	"time"
)

func (d *DB) showDatabases() *cypher.Result {
	return &cypher.Result{
		Columns: []string{"name", "type", "aliases", "access", "address", "role", "writer", "requestedStatus", "currentStatus", "statusMessage", "default"},
		Rows:    [][]any{{"gql", "standard", []any{}, "read-write", nil, "primary", true, "online", "online", "", true}},
		RawRows: [][]any{{"gql", "standard", []any{}, "read-write", nil, "primary", true, "online", "online", "", true}},
	}
}

// ActiveLockCountParam has the function that counts the locks of a transaction,
// given the name of its database and its ID.
const ActiveLockCountParam = "__gql.activeLockCount"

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
	wanted, _ := params["__gql.transactionIDs"].([]string)
	onlyWanted, _ := params["__gql.transactionIDsSpecified"].(bool)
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
		if (onlyWanted || len(wanted) != 0) && !slices.Contains(wanted, id) {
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
		database = "gql"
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
	if connection["terminated"] == true {
		status = "Terminated with reason: Status.Code[Neo.ClientError.Transaction.Terminated]"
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

func showProcedures(version string) *cypher.Result {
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
		// Role restrictions are populated by the authenticated Bolt SHOW
		// PROCEDURES EXECUTABLE handler only when the requester has SHOW ROLE.
		row := []any{
			procedure.Name, procedure.Description, mode, procedure.WorksOnSystem, procedure.Signature(),
			procedure.ArgumentDescription(), procedure.ReturnDescription(), procedure.Admin, nil, nil,
			procedure.IsDeprecated, deprecatedBy, options,
		}
		result.Rows = append(result.Rows, row)
		result.RawRows = append(result.RawRows, row)
	}
	return result
}

// rolesColumn is null for a function that every role can run.
func rolesColumn(roles []string) any {
	if len(roles) == 0 {
		return nil
	}
	return roles
}

func (d *DB) showFunctions(params cypher.Params) *cypher.Result {
	columns := []string{"name", "category", "description", "signature", "isBuiltIn", "argumentDescription", "returnDescription", "aggregating", "rolesExecution", "rolesBoostedExecution", "isDeprecated", "deprecatedBy"}
	result := &cypher.Result{Columns: columns}
	version, _ := params[cypher.CypherVersionParam].(string)
	for _, function := range cypher.RegisteredFunctionsForCypherVersion(version) {
		row := []any{
			function.Name, function.Category, function.Description, function.Signature,
			function.IsBuiltIn, function.ArgumentDescription, function.ReturnDescription,
			function.Aggregating, rolesColumn(function.RolesExecution), rolesColumn(function.RolesBoostedExecution),
			function.IsDeprecated, function.DeprecatedBy,
		}
		result.Rows = append(result.Rows, row)
		result.RawRows = append(result.RawRows, row)
	}
	return result
}

func (d *DB) createFulltextIndex(idx graph.FulltextIndex) (string, error) {
	d.constraintsMu.Lock()
	defer d.constraintsMu.Unlock()
	if !cypher.IsKnownFulltextAnalyzer(idx.Analyzer) {
		return "", fmt.Errorf("unsupported full-text analyzer %q", idx.Analyzer)
	}
	for _, existing := range d.fulltext {
		if sameFulltextIndexSchema(existing, idx) {
			if idx.IfNotExists {
				return schemaFulltextIndexCreateStatement(existing), nil
			}
			return "", fmt.Errorf("full-text index `%s` already exists", existing.Name)
		}
	}
	if d.schemaObjectNameExists(idx.Name) {
		if idx.IfNotExists {
			return d.schemaObjectCreateStatementByName(idx.Name), nil
		}
		return "", fmt.Errorf("index `%s` already exists", idx.Name)
	}
	next := append(append([]graph.FulltextIndex(nil), d.fulltext...), idx)
	if err := persistSchemaListTo(d.schemaStore, fulltextCatalogName, next); err != nil {
		return "", err
	}
	d.fulltext = next
	d.catalog.PutFulltext(idx)
	return "", nil
}

func (d *DB) createVectorIndex(idx graph.VectorIndex) (string, error) {
	d.constraintsMu.Lock()
	defer d.constraintsMu.Unlock()
	for _, existing := range d.vector {
		if sameVectorIndexSchema(existing, idx) {
			if idx.IfNotExists {
				return schemaVectorIndexCreateStatement(existing), nil
			}
			return "", fmt.Errorf("vector index `%s` already exists", existing.Name)
		}
	}
	if d.schemaObjectNameExists(idx.Name) {
		if idx.IfNotExists {
			return d.schemaObjectCreateStatementByName(idx.Name), nil
		}
		return "", fmt.Errorf("index `%s` already exists", idx.Name)
	}
	next := append(append([]graph.VectorIndex(nil), d.vector...), idx)
	if err := persistSchemaListTo(d.schemaStore, vectorCatalogName, next); err != nil {
		return "", err
	}
	d.vector = next
	d.catalog.PutVector(idx)
	return "", nil
}

func sameFulltextIndexSchema(left, right graph.FulltextIndex) bool {
	leftEntity, rightEntity := left.EntityType, right.EntityType
	if leftEntity == "" {
		leftEntity = "NODE"
	}
	if rightEntity == "" {
		rightEntity = "NODE"
	}
	return leftEntity == rightEntity && reflect.DeepEqual(left.Labels, right.Labels) &&
		reflect.DeepEqual(left.RelationshipTypes, right.RelationshipTypes) &&
		reflect.DeepEqual(left.Properties, right.Properties) && left.Analyzer == right.Analyzer &&
		left.EventuallyConsistent == right.EventuallyConsistent
}

func sameVectorIndexSchema(left, right graph.VectorIndex) bool {
	leftEntity, rightEntity := left.EntityType, right.EntityType
	if leftEntity == "" {
		leftEntity = "NODE"
	}
	if rightEntity == "" {
		rightEntity = "NODE"
	}
	leftSimilarity, rightSimilarity := left.Similarity, right.Similarity
	if leftSimilarity == "" {
		leftSimilarity = "cosine"
	}
	if rightSimilarity == "" {
		rightSimilarity = "cosine"
	}
	leftLabels, rightLabels := left.Labels, right.Labels
	if len(leftLabels) == 0 && left.Label != "" {
		leftLabels = []string{left.Label}
	}
	if len(rightLabels) == 0 && right.Label != "" {
		rightLabels = []string{right.Label}
	}
	return leftEntity == rightEntity && reflect.DeepEqual(leftLabels, rightLabels) && left.Property == right.Property &&
		reflect.DeepEqual(left.RelationshipTypes, right.RelationshipTypes) && reflect.DeepEqual(left.FilterProperties, right.FilterProperties) && left.Dimensions == right.Dimensions &&
		leftSimilarity == rightSimilarity && reflect.DeepEqual(left.QuantizationEnabled, right.QuantizationEnabled) &&
		left.QuantizationType == right.QuantizationType && left.HNSWM == right.HNSWM &&
		left.HNSWEFConstruction == right.HNSWEFConstruction &&
		left.DefaultSearchExpansionFactor == right.DefaultSearchExpansionFactor
}

func (d *DB) dropFulltextIndex(name string, ifExists bool) (bool, error) {
	d.constraintsMu.Lock()
	defer d.constraintsMu.Unlock()
	next := make([]graph.FulltextIndex, 0, len(d.fulltext))
	found := false
	for _, idx := range d.fulltext {
		if idx.Name == name {
			found = true
		} else {
			next = append(next, idx)
		}
	}
	if !found {
		if ifExists {
			return false, nil
		}
		return false, fmt.Errorf("full-text index `%s` does not exist", name)
	}
	if err := persistSchemaListTo(d.schemaStore, fulltextCatalogName, next); err != nil {
		return false, err
	}
	d.fulltext = next
	d.catalog.DeleteFulltext(name)
	return true, nil
}

func (d *DB) dropVectorIndex(name string, ifExists bool) (bool, error) {
	d.constraintsMu.Lock()
	defer d.constraintsMu.Unlock()
	next := make([]graph.VectorIndex, 0, len(d.vector))
	found := false
	for _, idx := range d.vector {
		if idx.Name == name {
			found = true
		} else {
			next = append(next, idx)
		}
	}
	if !found {
		if ifExists {
			return false, nil
		}
		return false, fmt.Errorf("vector index `%s` does not exist", name)
	}
	if err := persistSchemaListTo(d.schemaStore, vectorCatalogName, next); err != nil {
		return false, err
	}
	d.vector = next
	d.catalog.DeleteVector(name)
	return true, nil
}

// IsolationLevel selects how a read transaction observes committed data. Both levels are backed by MVCC
// snapshots of the durable store; they differ only in when each statement's snapshot is captured.
