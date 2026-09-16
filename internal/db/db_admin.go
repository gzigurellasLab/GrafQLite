package db

import (
	"fmt"
	"github.com/gzigurella/GrafQLite/internal/cypher"
	"github.com/gzigurella/GrafQLite/internal/graph"
	"reflect"
	"regexp"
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
	columns := []string{"database", "transactionId", "currentQueryId", "connectionId", "clientAddress", "username", "currentQuery", "startTime", "status", "elapsedTime"}
	result := &cypher.Result{Columns: columns}
	connections, _ := params["__gql.connections"].([]map[string]any)
	if len(connections) == 0 {
		if connection, ok := params["__gql.connection"].(map[string]any); ok {
			connections = []map[string]any{connection}
		}
	}
	filter, _ := params["__gql.transactionIDs"].([]string)
	allowed := func(id string) bool {
		if len(filter) == 0 {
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
		database, _ := connection["database"].(string)
		if database == "" {
			database = "gql"
		}
		connectionID, _ := connection["connectionId"].(string)
		username, _ := connection["username"].(string)
		clientAddress, _ := connection["clientAddress"].(string)
		currentQuery, _ := connection["currentQuery"].(string)
		elapsed := time.Duration(0)
		if started, ok := connection["queryStarted"].(time.Time); ok && !started.IsZero() {
			elapsed = time.Since(started)
			if elapsed < 0 {
				elapsed = 0
			}
		}
		elapsedDuration := cypher.NewDurationValue(0, 0, int64(elapsed/time.Second), int64(elapsed%time.Second))
		row := []any{
			database,
			database + "-transaction-" + connectionID,
			database + "-query-" + connectionID,
			connectionID,
			clientAddress,
			username,
			currentQuery,
			connection["connectTime"],
			"Running",
			elapsedDuration,
		}
		if !allowed(row[1].(string)) {
			continue
		}
		result.Rows = append(result.Rows, row)
		result.RawRows = append(result.RawRows, row)
	}
	return result
}

var showTransactionsByIDRE = regexp.MustCompile(`(?is)^\s*SHOW\s+TRANSACTIONS?\s+((?:['"][^'"]+['"]\s*,?\s*)+);?\s*$`)

func parseTransactionIDs(spec string) ([]string, error) {
	parts := strings.Split(strings.TrimSpace(spec), ",")
	ids := make([]string, 0, len(parts))
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if len(part) < 2 || (part[0] != '\'' && part[0] != '"') || part[len(part)-1] != part[0] {
			return nil, fmt.Errorf("transaction IDs must be quoted strings")
		}
		id := part[1 : len(part)-1]
		if id == "" {
			return nil, fmt.Errorf("transaction ID cannot be empty")
		}
		ids = append(ids, id)
	}
	return ids, nil
}

func (d *DB) showProcedures() *cypher.Result {
	// Keep the first four columns compatible with the original adapter while
	// exposing the administrative metadata returned by Neo4j SHOW PROCEDURES.
	cols := []string{"name", "signature", "description", "mode", "worksOnSystem", "worksOnSystemDatabase", "admin", "option"}
	res := &cypher.Result{Columns: cols}
	for _, name := range cypher.RegisteredProcedureNames() {
		mode := "READ"
		if cypher.HasWriteProcedure(name) {
			mode = "WRITE"
		}
		if displayMode, ok := cypher.ProcedureDisplayMode(name); ok && displayMode != "" {
			mode = displayMode
		}
		description, worksOnSystem, worksOnSystemDatabase, admin := cypher.ProcedureMetadata(name)
		options, _ := cypher.ProcedureOptions(name)
		signature, _ := cypher.ProcedureSignature(name)
		row := []any{name, signature, description, mode, worksOnSystem, worksOnSystemDatabase, admin, options}
		res.Rows = append(res.Rows, row)
		res.RawRows = append(res.RawRows, row)
	}
	return res
}

func (d *DB) createFulltextIndex(idx graph.FulltextIndex) error {
	d.constraintsMu.Lock()
	defer d.constraintsMu.Unlock()
	if !cypher.IsKnownFulltextAnalyzer(idx.Analyzer) {
		return fmt.Errorf("unsupported full-text analyzer %q", idx.Analyzer)
	}
	for _, existing := range d.fulltext {
		if existing.Name == idx.Name {
			if reflect.DeepEqual(existing.Labels, idx.Labels) && reflect.DeepEqual(existing.RelationshipTypes, idx.RelationshipTypes) && reflect.DeepEqual(existing.Properties, idx.Properties) && existing.EntityType == idx.EntityType && existing.Analyzer == idx.Analyzer && existing.EventuallyConsistent == idx.EventuallyConsistent && idx.IfNotExists {
				return nil
			}
			return fmt.Errorf("full-text index `%s` already exists", idx.Name)
		}
	}
	next := append(append([]graph.FulltextIndex(nil), d.fulltext...), idx)
	if err := persistSchemaListTo(d.schemaStore, fulltextCatalogName, next); err != nil {
		return err
	}
	d.fulltext = next
	d.catalog.PutFulltext(idx)
	return nil
}

func (d *DB) createVectorIndex(idx graph.VectorIndex) error {
	d.constraintsMu.Lock()
	defer d.constraintsMu.Unlock()
	for _, existing := range d.vector {
		if existing.Name == idx.Name {
			existingSimilarity := existing.Similarity
			if existingSimilarity == "" {
				existingSimilarity = "cosine"
			}
			if reflect.DeepEqual(existing, idx) || (existing.Label == idx.Label && reflect.DeepEqual(existing.RelationshipTypes, idx.RelationshipTypes) && existing.EntityType == idx.EntityType && existing.Property == idx.Property && existing.Dimensions == idx.Dimensions && existingSimilarity == idx.Similarity && reflect.DeepEqual(existing.QuantizationEnabled, idx.QuantizationEnabled) && existing.QuantizationType == idx.QuantizationType && existing.HNSWM == idx.HNSWM && existing.HNSWEFConstruction == idx.HNSWEFConstruction && idx.IfNotExists) {
				return nil
			}
			return fmt.Errorf("vector index `%s` already exists", idx.Name)
		}
	}
	next := append(append([]graph.VectorIndex(nil), d.vector...), idx)
	if err := persistSchemaListTo(d.schemaStore, vectorCatalogName, next); err != nil {
		return err
	}
	d.vector = next
	d.catalog.PutVector(idx)
	return nil
}

func (d *DB) dropFulltextIndex(name string, ifExists bool) error {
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
			return nil
		}
		return fmt.Errorf("full-text index `%s` does not exist", name)
	}
	if err := persistSchemaListTo(d.schemaStore, fulltextCatalogName, next); err != nil {
		return err
	}
	d.fulltext = next
	d.catalog.DeleteFulltext(name)
	return nil
}

func (d *DB) dropVectorIndex(name string, ifExists bool) error {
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
			return nil
		}
		return fmt.Errorf("vector index `%s` does not exist", name)
	}
	if err := persistSchemaListTo(d.schemaStore, vectorCatalogName, next); err != nil {
		return err
	}
	d.vector = next
	d.catalog.DeleteVector(name)
	return nil
}

// IsolationLevel selects how a read transaction observes committed data. Both levels are backed by MVCC
// snapshots of the durable store; they differ only in when each statement's snapshot is captured.
