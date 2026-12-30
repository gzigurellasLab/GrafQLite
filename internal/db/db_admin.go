package db

import (
	"fmt"
	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
	"reflect"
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

func (d *DB) showTransactions(params cypher.Params) *cypher.Result {
	columns := []string{"database", "transactionId", "currentQueryId", "connectionId", "clientAddress", "username", "currentQuery", "startTime", "status", "elapsedTime", "metaData", "currentQueryProgress"}
	version, _ := params[cypher.CypherVersionParam].(string)
	if !strings.HasPrefix(strings.TrimSpace(version), "25") {
		columns = columns[:len(columns)-1]
	}
	result := &cypher.Result{Columns: columns}
	connections, _ := params["__gql.connections"].([]map[string]any)
	if len(connections) == 0 {
		if connection, ok := params["__gql.connection"].(map[string]any); ok {
			connections = []map[string]any{connection}
		}
	}
	filter, _ := params["__gql.transactionIDs"].([]string)
	filterSpecified, _ := params["__gql.transactionIDsSpecified"].(bool)
	allowed := func(id string) bool {
		if !filterSpecified && len(filter) == 0 {
			return true
		}
		for _, wanted := range filter {
			if wanted == id {
				return true
			}
		}
		return false
	}
	if len(connections) == 0 {
		return result
	}
	for _, connection := range connections {
		if connection["idle"] == true {
			continue
		}
		database, _ := connection["database"].(string)
		if database == "" {
			database = "gql"
		}
		connectionID, _ := connection["connectionId"].(string)
		username, _ := connection["username"].(string)
		clientAddress, _ := connection["clientAddress"].(string)
		currentQuery, _ := connection["currentQuery"].(string)
		elapsed := time.Duration(0)
		started, ok := connection["transactionStarted"].(time.Time)
		if !ok {
			started, ok = connection["queryStarted"].(time.Time)
		}
		if ok && !started.IsZero() {
			elapsed = time.Since(started)
			if elapsed < 0 {
				elapsed = 0
			}
		}
		elapsedDuration := cypher.NewDurationValue(0, 0, int64(elapsed/time.Second), int64(elapsed%time.Second))
		metadata, _ := connection["metaData"].(map[string]any)
		if metadata == nil {
			metadata = map[string]any{}
		}
		var progress any
		if current, ok := connection["currentQueryProgress"].(map[string]any); ok {
			progress = current
		}
		number, _ := connection["transactionNumber"].(uint64)
		queryID, _ := connection["currentQueryId"].(string)
		row := []any{
			database,
			TransactionID(database, connectionID, number),
			queryID,
			connectionID,
			clientAddress,
			username,
			currentQuery,
			TransactionStartTime(connection),
			"Running",
			elapsedDuration,
			metadata,
			progress,
		}
		row = row[:len(columns)]
		if !allowed(row[1].(string)) {
			continue
		}
		result.Rows = append(result.Rows, row)
		result.RawRows = append(result.RawRows, row)
	}
	return result
}

// TransactionStartTime returns when the transaction of a connection started,
// as text like in Neo4j.
func TransactionStartTime(connection map[string]any) any {
	if started, ok := connection["transactionStarted"].(time.Time); ok && !started.IsZero() {
		return started.UTC().Format("2006-01-02T15:04:05.000Z")
	}
	return connection["connectTime"]
}

func defaultShowTransactions(result *cypher.Result) *cypher.Result {
	if result == nil {
		return nil
	}
	const defaultColumnCount = 10
	if len(result.Columns) <= defaultColumnCount {
		return result
	}
	result.Columns = result.Columns[:defaultColumnCount]
	for index := range result.Rows {
		if len(result.Rows[index]) > defaultColumnCount {
			result.Rows[index] = result.Rows[index][:defaultColumnCount]
		}
	}
	for index := range result.RawRows {
		if len(result.RawRows[index]) > defaultColumnCount {
			result.RawRows[index] = result.RawRows[index][:defaultColumnCount]
		}
	}
	return result
}

func (d *DB) showProcedures() *cypher.Result {
	cols := []string{"name", "description", "mode", "worksOnSystem", "signature", "argumentDescription", "returnDescription", "admin", "rolesExecution", "rolesBoostedExecution", "isDeprecated", "deprecatedBy", "option"}
	res := &cypher.Result{Columns: cols}
	for _, name := range cypher.RegisteredProcedureNames() {
		mode := "READ"
		if cypher.HasWriteProcedure(name) {
			mode = "WRITE"
		}
		if displayMode, ok := cypher.ProcedureDisplayMode(name); ok && displayMode != "" {
			mode = displayMode
		}
		description, worksOnSystem, _, admin := cypher.ProcedureMetadata(name)
		options, _ := cypher.ProcedureOptions(name)
		signature, _ := cypher.ProcedureSignature(name)
		arguments, _ := cypher.ProcedureArgumentDescription(name)
		returns, _ := cypher.ProcedureReturnDescription(name)
		deprecated, deprecatedBy, _ := cypher.ProcedureDeprecation(name)
		// Role restrictions are populated by the authenticated Bolt SHOW
		// PROCEDURES EXECUTABLE handler only when the requester has SHOW ROLE.
		row := []any{name, description, mode, worksOnSystem, signature, arguments, returns, admin, nil, nil, deprecated, deprecatedBy, options}
		res.Rows = append(res.Rows, row)
		res.RawRows = append(res.RawRows, row)
	}
	return res
}

func (d *DB) showFunctions(params cypher.Params) *cypher.Result {
	columns := []string{"name", "category", "description", "signature", "isBuiltIn", "argumentDescription", "returnDescription", "aggregating", "rolesExecution", "rolesBoostedExecution", "isDeprecated", "deprecatedBy"}
	result := &cypher.Result{Columns: columns}
	version, _ := params[cypher.CypherVersionParam].(string)
	for _, function := range cypher.RegisteredFunctionsForCypherVersion(version) {
		row := []any{
			function.Name, function.Category, function.Description, function.Signature,
			function.IsBuiltIn, function.ArgumentDescription, function.ReturnDescription,
			function.Aggregating, function.RolesExecution, function.RolesBoostedExecution,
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
