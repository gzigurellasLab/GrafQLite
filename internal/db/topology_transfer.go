package db

import (
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

type topologyNodeBatch struct {
	labels []string
	nodes  []*graph.Node
}

type topologySchemaSnapshot struct {
	constraints []uniqueConstraint
	indexes     []propertyIndex
	fulltext    []graph.FulltextIndex
	vector      []graph.VectorIndex
	graphType   graphTypeCatalog
}

// transferLocalDatabaseToServerMode copies graph data and schema into a managed
// Bolt database before the topology catalog publishes the placement.
func (m *Manager) transferLocalDatabaseToServerMode(database string, target ManagedServer, replaceExistingData bool) error {
	source := m.dbs[database]
	if source == nil {
		return fmt.Errorf("database %q is not open on the local server", database)
	}
	if err := ensureManagedServerDatabase(database, target); err != nil {
		return err
	}
	return m.transferGraphSnapshotToServerModeWithSchema(database, source.GraphSnapshot(), snapshotTopologySchema(source), target, replaceExistingData, replaceExistingData)
}

func (m *Manager) transferRemoteDatabaseToServerMode(database string, source, target ManagedServer, replaceExistingData bool) error {
	sourceAlias, err := managedServerAlias(database, source)
	if err != nil {
		return fmt.Errorf("database %q source server address: %w", database, err)
	}
	snapshot, err := snapshotRemoteDatabase(sourceAlias, database)
	if err != nil {
		return err
	}
	schema, err := snapshotRemoteSchema(sourceAlias, database)
	if err != nil {
		return err
	}
	if err := ensureManagedServerDatabase(database, target); err != nil {
		return err
	}
	return m.transferGraphSnapshotToServerModeWithSchema(database, snapshot, schema, target, replaceExistingData, replaceExistingData)
}

func ensureManagedServerDatabase(database string, target ManagedServer) error {
	dataAlias, err := managedServerAlias(database, target)
	if err != nil {
		return err
	}
	if _, err := snapshotRemoteDatabase(dataAlias, database); err == nil {
		return nil
	}
	statement := "CREATE DATABASE " + database + " IF NOT EXISTS WAIT 30 SECONDS"
	var attempts []string
	for _, selectedDatabase := range []string{"", "system"} {
		adminAlias := dataAlias
		adminAlias.Database = selectedDatabase
		adminAlias.Password = append([]byte(nil), target.Password...)
		if _, createErr := adminAlias.query(statement, nil); createErr == nil {
			if _, readyErr := snapshotRemoteDatabase(dataAlias, database); readyErr == nil {
				return nil
			} else {
				attempts = append(attempts, fmt.Sprintf("created through %q but database is not available: %v", selectedDatabase, readyErr))
			}
		} else {
			attempts = append(attempts, fmt.Sprintf("CREATE DATABASE through %q: %v", selectedDatabase, createErr))
		}
	}
	return fmt.Errorf("provision database %q on server %q: %s", database, target.Name, strings.Join(attempts, "; "))
}

func dropManagedServerDatabase(database string, target ManagedServer) error {
	dataAlias, err := managedServerAlias(database, target)
	if err != nil {
		return err
	}
	statement := "DROP DATABASE " + database + " IF EXISTS WAIT"
	var attempts []string
	for _, selectedDatabase := range []string{"", "system"} {
		adminAlias := dataAlias
		adminAlias.Database = selectedDatabase
		adminAlias.Password = append([]byte(nil), target.Password...)
		if _, dropErr := adminAlias.query(statement, nil); dropErr == nil {
			return nil
		} else {
			attempts = append(attempts, fmt.Sprintf("DROP DATABASE through %q: %v", selectedDatabase, dropErr))
		}
	}
	return fmt.Errorf("drop database %q on server %q: %s", database, target.Name, strings.Join(attempts, "; "))
}

// moveSecondaryReplica copies a secondary to another eligible server before
// updating the caller's staged topology. The destination database is
// provisioned as needed and the graph/schema replacement is reconciled there.
func (m *Manager) moveSecondaryReplica(database string, source, target ManagedServer, catalog *topologyCatalog) error {
	sourceAlias, err := managedServerAlias(database, source)
	if err != nil {
		return err
	}
	snapshot, err := snapshotRemoteDatabase(sourceAlias, database)
	if err != nil {
		return err
	}
	schema, err := snapshotRemoteSchema(sourceAlias, database)
	if err != nil {
		return err
	}
	if err := ensureManagedServerDatabase(database, target); err != nil {
		return err
	}
	targetAlias, err := managedServerAlias(database, target)
	if err != nil {
		return err
	}
	targetGraph, err := snapshotRemoteDatabase(targetAlias, database)
	if err != nil {
		return err
	}
	replaceExistingData := len(targetGraph.Nodes())+len(targetGraph.Rels()) > 0
	if !replaceExistingData {
		targetSchema, err := snapshotRemoteSchema(targetAlias, database)
		if err != nil {
			return err
		}
		sourceStatements, err := topologySchemaStatements(schema)
		if err != nil {
			return err
		}
		targetStatements, err := topologySchemaStatements(targetSchema)
		if err != nil {
			return err
		}
		if len(targetStatements) > 0 {
			replaceExistingData = true
		}
		if replaceExistingData || len(targetStatements) > 0 {
			if strings.Join(sourceStatements, "\n") != strings.Join(targetStatements, "\n") {
				return fmt.Errorf("cannot move database %q to server %q: target schema differs from source", database, target.Name)
			}
		}
	}
	if err := m.transferGraphSnapshotToServerModeWithSchema(database, snapshot, schema, target, replaceExistingData, true); err != nil {
		return err
	}
	replicas := catalog.Replicas[database]
	for index, replicaID := range replicas {
		if replicaID == source.ID {
			replicas[index] = target.ID
			break
		}
	}
	sort.Strings(replicas)
	catalog.Replicas[database] = replicas
	return nil
}

func (m *Manager) transferRemoteDatabaseToLocal(database string, source ManagedServer) error {
	alias, err := managedServerAlias(database, source)
	if err != nil {
		return fmt.Errorf("database %q source server address: %w", database, err)
	}
	remoteGraph, err := snapshotRemoteDatabase(alias, database)
	if err != nil {
		return err
	}
	remoteSchema, err := snapshotRemoteSchema(alias, database)
	if err != nil {
		return err
	}
	local := m.dbs[database]
	if local == nil {
		return fmt.Errorf("database %q is not open on the local server", database)
	}
	localStatements, err := topologySchemaStatements(snapshotTopologySchema(local))
	if err != nil {
		return fmt.Errorf("inspect local schema for database %q: %w", database, err)
	}
	remoteStatements, err := topologySchemaStatements(remoteSchema)
	if err != nil {
		return fmt.Errorf("inspect remote schema for database %q: %w", database, err)
	}
	if strings.Join(localStatements, "\n") != strings.Join(remoteStatements, "\n") {
		return fmt.Errorf("cannot move database %q from server %q to local server: local and remote schema differ (local=%q remote=%q)", database, source.Name, localStatements, remoteStatements)
	}
	working := local.BeginWorking()
	for _, node := range working.Work.Nodes() {
		if node != nil && !node.Deleted {
			if err := working.Work.DeleteNode(node.ID, true); err != nil {
				return fmt.Errorf("clear local copy of database %q: %w", database, err)
			}
		}
	}
	nodes := remoteGraph.Nodes()
	sort.Slice(nodes, func(i, j int) bool { return nodes[i].ID < nodes[j].ID })
	remapped := make(map[uint64]uint64, len(nodes))
	for _, node := range nodes {
		if node == nil || node.Deleted {
			continue
		}
		id, err := working.Work.AddNode(node.Labels, graph.Properties(node.Props))
		if err != nil {
			return fmt.Errorf("restore node in local database %q: %w", database, err)
		}
		remapped[node.ID] = id
		if vector, ok := topologyFloat32List(node.Props["embedding"]); ok {
			if err := working.Work.SetVector(id, vector); err != nil {
				return fmt.Errorf("restore vector in local database %q: %w", database, err)
			}
		}
	}
	relationships := remoteGraph.Rels()
	sort.Slice(relationships, func(i, j int) bool { return relationships[i].ID < relationships[j].ID })
	for _, relationship := range relationships {
		if relationship == nil || relationship.Deleted {
			continue
		}
		start, startOK := remapped[relationship.Start]
		end, endOK := remapped[relationship.End]
		if !startOK || !endOK {
			return fmt.Errorf("restore relationship in local database %q: endpoint is missing", database)
		}
		if _, err := working.Work.AddRel(relationship.Type, start, end, graph.Properties(relationship.Props)); err != nil {
			return fmt.Errorf("restore relationship in local database %q: %w", database, err)
		}
	}
	if err := local.CommitWorking(working); err != nil {
		return fmt.Errorf("commit remote-to-local transfer for database %q: %w", database, err)
	}
	return nil
}

func (m *Manager) clearAllocatedSourceGraph(database string, source ManagedServer) error {
	if source.Local {
		local := m.dbs[database]
		if local == nil {
			return fmt.Errorf("database %q is not open on the local server", database)
		}
		if err := local.SetReadOnly(false); err != nil {
			return fmt.Errorf("temporarily enable local cleanup for database %q: %w", database, err)
		}
		if _, err := local.Query("MATCH (n) DETACH DELETE n"); err != nil {
			_ = local.SetReadOnly(true)
			return fmt.Errorf("clear local graph copy: %w", err)
		}
		if err := local.SetReadOnly(true); err != nil {
			return fmt.Errorf("fence cleared local graph copy: %w", err)
		}
		return nil
	}
	alias, err := managedServerAlias(database, source)
	if err != nil {
		return err
	}
	if err := setManagedServerDatabaseReadOnly(database, source, false); err != nil {
		return fmt.Errorf("temporarily enable remote cleanup: %w", err)
	}
	if _, err := alias.query("MATCH (n) DETACH DELETE n", nil); err != nil {
		_ = setManagedServerDatabaseReadOnly(database, source, true)
		return fmt.Errorf("clear remote graph copy: %w", err)
	}
	if err := setManagedServerDatabaseReadOnly(database, source, true); err != nil {
		return fmt.Errorf("fence cleared remote graph copy: %w", err)
	}
	return nil
}

func managedServerAlias(database string, server ManagedServer) (remoteAlias, error) {
	address := strings.TrimSpace(server.Address)
	if !strings.Contains(address, "://") {
		address = "bolt://" + address
	}
	if err := validateRemoteAlias(database, database, address); err != nil {
		return remoteAlias{}, err
	}
	return remoteAlias{Database: database, URI: address, Username: server.Username, Password: append([]byte(nil), server.Password...), Driver: cloneRemoteDriver(server.Driver)}, nil
}

func snapshotRemoteDatabase(alias remoteAlias, database string) (*graph.Graph, error) {
	graphSnapshot := graph.New()
	nodeIDs := make(map[string]uint64)
	transactionAlias := alias
	transactionAlias.Password = append([]byte(nil), alias.Password...)
	transaction, err := beginRemoteAliasReadTransaction(transactionAlias)
	if err != nil {
		return nil, fmt.Errorf("open source snapshot transaction for database %q: %w", database, err)
	}
	committed := false
	defer func() {
		if !committed {
			_ = transaction.Rollback()
		}
	}()
	nodes, err := transaction.Query("MATCH (n) RETURN elementId(n), labels(n), properties(n)", nil)
	if err != nil {
		return nil, fmt.Errorf("read nodes from remote database %q: %w", database, err)
	}
	for _, row := range nodes.Rows {
		if len(row) != 3 {
			return nil, fmt.Errorf("read nodes from remote database %q: malformed node row", database)
		}
		id, ok := row[0].(string)
		if !ok || id == "" {
			return nil, fmt.Errorf("read nodes from remote database %q: invalid element identifier", database)
		}
		labels, ok := topologyStringList(row[1])
		if !ok {
			return nil, fmt.Errorf("read nodes from remote database %q: invalid labels for %s", database, id)
		}
		properties, ok := row[2].(map[string]any)
		if !ok {
			return nil, fmt.Errorf("read nodes from remote database %q: invalid properties for %s", database, id)
		}
		localID, err := graphSnapshot.AddNode(labels, graph.Properties(properties))
		if err != nil {
			return nil, fmt.Errorf("materialize remote node %s: %w", id, err)
		}
		nodeIDs[id] = localID
		if vector, ok := topologyFloat32List(properties["embedding"]); ok {
			if err := graphSnapshot.SetVector(localID, vector); err != nil {
				return nil, fmt.Errorf("materialize vector on remote node %s: %w", id, err)
			}
		}
	}

	relationships, err := transaction.Query("MATCH (a)-[r]->(b) RETURN elementId(a), elementId(b), type(r), properties(r)", nil)
	if err != nil {
		return nil, fmt.Errorf("read relationships from remote database %q: %w", database, err)
	}
	for _, row := range relationships.Rows {
		if len(row) != 4 {
			return nil, fmt.Errorf("read relationships from remote database %q: malformed relationship row", database)
		}
		startID, startOK := row[0].(string)
		endID, endOK := row[1].(string)
		relationshipType, typeOK := row[2].(string)
		properties, propsOK := row[3].(map[string]any)
		start, hasStart := nodeIDs[startID]
		end, hasEnd := nodeIDs[endID]
		if !startOK || !endOK || !typeOK || !propsOK || !hasStart || !hasEnd {
			return nil, fmt.Errorf("read relationships from remote database %q: invalid endpoint, type, or properties", database)
		}
		if _, err := graphSnapshot.AddRel(relationshipType, start, end, graph.Properties(properties)); err != nil {
			return nil, fmt.Errorf("materialize remote relationship %s: %w", relationshipType, err)
		}
	}
	if err := transaction.Commit(); err != nil {
		return nil, fmt.Errorf("finish source snapshot for database %q: %w", database, err)
	}
	committed = true
	return graphSnapshot, nil
}

func snapshotRemoteSchema(alias remoteAlias, database string) (topologySchemaSnapshot, error) {
	schema := topologySchemaSnapshot{}
	queryAlias := alias
	queryAlias.Password = append([]byte(nil), alias.Password...)
	constraints, err := queryAlias.query("SHOW CONSTRAINTS YIELD *", nil)
	if err != nil {
		return schema, fmt.Errorf("read schema constraints from remote database %q: %w", database, err)
	}
	constraintNames := make(map[string]bool)
	for _, row := range constraints.Rows {
		if classification := topologyResultColumn(constraints.Columns, row, "classification"); classification != nil {
			continue // graph-type constraints are represented by SHOW CURRENT GRAPH TYPE.
		}
		name, _ := topologyResultColumn(constraints.Columns, row, "name").(string)
		kind, _ := topologyResultColumn(constraints.Columns, row, "type").(string)
		entityType, _ := topologyResultColumn(constraints.Columns, row, "entityType").(string)
		entities, entitiesOK := topologyStringList(topologyResultColumn(constraints.Columns, row, "labelsOrTypes"))
		properties, propertiesOK := topologyStringList(topologyResultColumn(constraints.Columns, row, "properties"))
		if name == "" || len(entities) == 0 || !entitiesOK || !propertiesOK {
			return schema, fmt.Errorf("read schema constraints from remote database %q: incomplete constraint row", database)
		}
		if constraintNames[strings.ToLower(name)] {
			continue
		}
		constraintNames[strings.ToLower(name)] = true
		valueType, _ := topologyResultColumn(constraints.Columns, row, "propertyType").(string)
		kind = topologyConstraintKind(kind, entityType)
		schema.constraints = append(schema.constraints, uniqueConstraint{
			Name: name, Label: entities[0], Property: firstTopologyString(properties), Properties: properties,
			Kind: kind, EntityType: entityType, ValueType: valueType, Required: strings.Contains(strings.ToUpper(valueType), "NOT NULL"),
		})
	}

	queryAlias = alias
	queryAlias.Password = append([]byte(nil), alias.Password...)
	indexes, err := queryAlias.query("SHOW INDEXES YIELD name, type, entityType, labelsOrTypes, properties, options, owningConstraint RETURN name, type, entityType, labelsOrTypes, properties, options, owningConstraint", nil)
	if err != nil {
		return schema, fmt.Errorf("read indexes from remote database %q: %w", database, err)
	}
	for _, row := range indexes.Rows {
		if len(row) < 7 {
			return schema, fmt.Errorf("read indexes from remote database %q: malformed row", database)
		}
		name, _ := row[0].(string)
		indexType, _ := row[1].(string)
		entityType, _ := row[2].(string)
		entities, entitiesOK := topologyStringList(row[3])
		properties, propertiesOK := topologyStringList(row[4])
		if strings.EqualFold(indexType, "LOOKUP") || row[6] != nil {
			continue
		}
		if name == "" || len(entities) == 0 || len(properties) == 0 || !entitiesOK || !propertiesOK {
			return schema, fmt.Errorf("read indexes from remote database %q: incomplete index row", database)
		}
		options, _ := row[5].(map[string]any)
		config, _ := options["indexConfig"].(map[string]any)
		switch strings.ToUpper(indexType) {
		case "RANGE", "POINT", "TEXT":
			index := propertyIndex{Name: name, EntityType: entityType, Type: strings.ToUpper(indexType), Properties: properties, Property: firstTopologyString(properties), IndexConfig: config}
			if strings.EqualFold(entityType, "RELATIONSHIP") {
				index.RelationshipType = entities[0]
			} else {
				index.Label = entities[0]
			}
			schema.indexes = append(schema.indexes, index)
		case "FULLTEXT":
			index := graph.FulltextIndex{Name: name, EntityType: entityType, Properties: properties}
			if strings.EqualFold(entityType, "RELATIONSHIP") {
				index.RelationshipTypes = entities
			} else {
				index.Labels = entities
			}
			if config != nil {
				index.Analyzer, _ = config["fulltext.analyzer"].(string)
				index.EventuallyConsistent, _ = config["fulltext.eventually_consistent"].(bool)
			}
			schema.fulltext = append(schema.fulltext, index)
		case "VECTOR":
			index := graph.VectorIndex{Name: name, EntityType: entityType, Property: properties[0], FilterProperties: properties[1:]}
			if strings.EqualFold(entityType, "RELATIONSHIP") {
				index.RelationshipTypes = entities
			} else {
				index.Label = entities[0]
				index.Labels = entities
			}
			populateRemoteVectorConfig(&index, config)
			schema.vector = append(schema.vector, index)
		}
	}

	queryAlias = alias
	queryAlias.Password = append([]byte(nil), alias.Password...)
	graphType, err := queryAlias.query("SHOW CURRENT GRAPH TYPE", nil)
	if err != nil {
		return schema, fmt.Errorf("read graph type from remote database %q: %w", database, err)
	}
	if len(graphType.Rows) == 1 && len(graphType.Rows[0]) == 1 {
		if specification, ok := graphType.Rows[0][0].(string); ok && strings.TrimSpace(specification) != "" {
			drops := make([]string, 0, len(schema.constraints))
			for _, constraint := range schema.constraints {
				drops = append(drops, "CONSTRAINT "+constraint.Name)
			}
			specification = dropGraphTypeText(specification, drops)
			schema.graphType, err = parseGraphTypeSpecification(specification)
			if err != nil {
				return schema, fmt.Errorf("parse remote graph type for database %q: %w", database, err)
			}
		}
	}
	return schema, nil
}

func topologyConstraintKind(kind, entityType string) string {
	kind = strings.ToUpper(strings.ReplaceAll(kind, " ", "_"))
	if kind == "UNIQUENESS" {
		if strings.EqualFold(entityType, "RELATIONSHIP") {
			return "RELATIONSHIP_UNIQUENESS"
		}
		return "NODE_UNIQUENESS"
	}
	return kind
}

func topologyStringList(value any) ([]string, bool) {
	switch value := value.(type) {
	case []string:
		return append([]string(nil), value...), true
	case []any:
		result := make([]string, len(value))
		for index, item := range value {
			text, ok := item.(string)
			if !ok {
				return nil, false
			}
			result[index] = text
		}
		return result, true
	default:
		return nil, false
	}
}

func firstTopologyString(values []string) string {
	if len(values) == 0 {
		return ""
	}
	return values[0]
}

func topologyResultColumn(columns []string, row []any, name string) any {
	for index, column := range columns {
		if strings.EqualFold(column, name) && index < len(row) {
			return row[index]
		}
	}
	return nil
}

func topologyFloat32List(value any) ([]float32, bool) {
	switch value := value.(type) {
	case []float64:
		result := make([]float32, len(value))
		for index, item := range value {
			result[index] = float32(item)
		}
		return result, len(result) > 0
	case []any:
		result := make([]float32, len(value))
		for index, item := range value {
			switch number := item.(type) {
			case float64:
				result[index] = float32(number)
			case int64:
				result[index] = float32(number)
			default:
				return nil, false
			}
		}
		return result, len(result) > 0
	default:
		return nil, false
	}
}

func populateRemoteVectorConfig(index *graph.VectorIndex, config map[string]any) {
	if config == nil {
		return
	}
	if value, ok := config["vector.dimensions"].(int64); ok {
		index.Dimensions = int(value)
	}
	index.Similarity, _ = config["vector.similarity_function"].(string)
	if value, ok := config["vector.quantization.enabled"].(bool); ok {
		index.QuantizationEnabled = &value
	}
	index.QuantizationType, _ = config["vector.quantization.type"].(string)
	if value, ok := config["vector.hnsw.m"].(int64); ok {
		index.HNSWM = int(value)
	}
	if value, ok := config["vector.hnsw.ef_construction"].(int64); ok {
		index.HNSWEFConstruction = int(value)
	}
}

func (m *Manager) transferGraphSnapshotToServer(database string, snapshot *graph.Graph, schema topologySchemaSnapshot, target ManagedServer) error {
	return m.transferGraphSnapshotToServerMode(database, snapshot, schema, target, false)
}

func (m *Manager) transferGraphSnapshotToServerMode(database string, snapshot *graph.Graph, schema topologySchemaSnapshot, target ManagedServer, replaceExistingData bool) error {
	return m.transferGraphSnapshotToServerModeWithSchema(database, snapshot, schema, target, replaceExistingData, false)
}

func (m *Manager) transferGraphSnapshotToServerModeWithSchema(database string, snapshot *graph.Graph, schema topologySchemaSnapshot, target ManagedServer, replaceExistingData, reconcileSchema bool) error {
	statements, err := topologySchemaStatements(schema)
	if err != nil {
		return fmt.Errorf("copy schema for database %q: %w", database, err)
	}
	nodes := snapshot.Nodes()
	rels := snapshot.Rels()
	if !replaceExistingData && len(nodes) == 0 && len(rels) == 0 && len(statements) == 0 {
		return nil
	}
	sort.Slice(nodes, func(i, j int) bool { return nodes[i].ID < nodes[j].ID })
	sort.Slice(rels, func(i, j int) bool { return rels[i].ID < rels[j].ID })
	nodeIDsBySourceString := make(map[string]uint64, len(nodes))
	for _, node := range nodes {
		if node != nil && !node.Deleted {
			nodeIDsBySourceString[fmt.Sprint(node.ID)] = node.ID
		}
	}

	alias, err := managedServerAlias(database, target)
	if err != nil {
		return fmt.Errorf("database %q target server address: %w", database, err)
	}
	targetSchema, err := snapshotRemoteSchema(alias, database)
	if err != nil {
		return fmt.Errorf("inspect target schema for database %q: %w", database, err)
	}
	targetStatements, err := topologySchemaStatements(targetSchema)
	if err != nil {
		return fmt.Errorf("inspect target schema for database %q: %w", database, err)
	}
	if strings.Join(targetStatements, "\n") != strings.Join(statements, "\n") && (replaceExistingData || len(targetStatements) != 0) {
		if !reconcileSchema {
			return fmt.Errorf("cannot move database %q to server %q: target schema differs from source", database, target.Name)
		}
		if err := dropRemoteTopologySchema(alias, targetSchema); err != nil {
			return fmt.Errorf("remove stale schema from secondary server %q: %w", target.Name, err)
		}
		targetStatements = nil
	}
	transaction, err := beginRemoteAliasTransaction(alias, nil)
	if err != nil {
		return fmt.Errorf("connect to target server %q: %w", target.Name, err)
	}
	committed := false
	defer func() {
		if !committed {
			_ = transaction.Rollback()
		}
	}()

	if replaceExistingData {
		if _, err := transaction.Query("MATCH (n) DETACH DELETE n", nil); err != nil {
			return fmt.Errorf("clear secondary copy of database %q on server %q: %w", database, target.Name, err)
		}
	} else {
		occupancy, err := transaction.Query("MATCH (n) RETURN count(n) AS nodes", nil)
		if err != nil {
			return fmt.Errorf("inspect target database %q: %w", database, err)
		}
		if len(occupancy.Rows) != 1 || len(occupancy.Rows[0]) != 1 || occupancy.Rows[0][0] != int64(0) {
			return fmt.Errorf("cannot move database %q to server %q: target database is not empty", database, target.Name)
		}
	}

	grouped := make(map[string]*topologyNodeBatch)
	var groupKeys []string
	for _, node := range nodes {
		if node == nil || node.Deleted {
			continue
		}
		labels := append([]string(nil), node.Labels...)
		sort.Strings(labels)
		keyData, _ := json.Marshal(labels)
		key := string(keyData)
		batch := grouped[key]
		if batch == nil {
			batch = &topologyNodeBatch{labels: labels}
			grouped[key] = batch
			groupKeys = append(groupKeys, key)
		}
		batch.nodes = append(batch.nodes, node)
	}
	sort.Strings(groupKeys)
	remoteIDs := make(map[uint64]string, len(nodes))
	for _, key := range groupKeys {
		batch := grouped[key]
		pattern := "(n)"
		if len(batch.labels) != 0 {
			var labels []string
			for _, label := range batch.labels {
				labels = append(labels, quoteCypherName(label))
			}
			pattern = "(n:" + strings.Join(labels, ":") + ")"
		}
		for start := 0; start < len(batch.nodes); start += 200 {
			end := min(start+200, len(batch.nodes))
			rows := make([]any, 0, end-start)
			for _, node := range batch.nodes[start:end] {
				rows = append(rows, map[string]any{
					"sourceId": fmt.Sprint(node.ID), "properties": map[string]any(node.Props),
				})
			}
			query := "UNWIND $rows AS row CREATE " + pattern + " SET n = row.properties RETURN row.sourceId, elementId(n)"
			result, err := transaction.Query(query, map[string]any{"rows": rows})
			if err != nil {
				return fmt.Errorf("copy nodes from database %q: %w", database, err)
			}
			for _, row := range result.Rows {
				if len(row) != 2 {
					return fmt.Errorf("copy nodes from database %q: malformed target response", database)
				}
				sourceID, sourceOK := row[0].(string)
				targetID, targetOK := row[1].(string)
				if !sourceOK || !targetOK {
					return fmt.Errorf("copy nodes from database %q: target returned invalid element identifiers", database)
				}
				if nodeID, ok := nodeIDsBySourceString[sourceID]; ok {
					remoteIDs[nodeID] = targetID
				} else {
					return fmt.Errorf("copy nodes from database %q: target returned an unknown source identifier", database)
				}
			}
			if len(result.Rows) != end-start {
				return fmt.Errorf("copy nodes from database %q: target created %d of %d nodes", database, len(result.Rows), end-start)
			}
		}
	}

	relationshipsByType := make(map[string][]*graph.Relationship)
	var relationshipTypes []string
	for _, relationship := range rels {
		if relationship == nil || relationship.Deleted {
			continue
		}
		if _, ok := remoteIDs[relationship.Start]; !ok {
			return fmt.Errorf("copy relationships from database %q: missing source node %d", database, relationship.Start)
		}
		if _, ok := remoteIDs[relationship.End]; !ok {
			return fmt.Errorf("copy relationships from database %q: missing target node %d", database, relationship.End)
		}
		if _, exists := relationshipsByType[relationship.Type]; !exists {
			relationshipTypes = append(relationshipTypes, relationship.Type)
		}
		relationshipsByType[relationship.Type] = append(relationshipsByType[relationship.Type], relationship)
	}
	sort.Strings(relationshipTypes)
	for _, relationshipType := range relationshipTypes {
		relationships := relationshipsByType[relationshipType]
		query := "UNWIND $rows AS row MATCH (a), (b) WHERE elementId(a) = row.startId AND elementId(b) = row.endId CREATE (a)-[r:" + quoteCypherName(relationshipType) + "]->(b) SET r = row.properties RETURN count(r)"
		for start := 0; start < len(relationships); start += 200 {
			end := min(start+200, len(relationships))
			rows := make([]any, 0, end-start)
			for _, relationship := range relationships[start:end] {
				rows = append(rows, map[string]any{
					"startId": remoteIDs[relationship.Start], "endId": remoteIDs[relationship.End],
					"properties": map[string]any(relationship.Props),
				})
			}
			result, err := transaction.Query(query, map[string]any{"rows": rows})
			if err != nil {
				return fmt.Errorf("copy relationships from database %q: %w", database, err)
			}
			if len(result.Rows) != 1 || len(result.Rows[0]) != 1 || result.Rows[0][0] != int64(end-start) {
				return fmt.Errorf("copy relationships from database %q: target did not create the complete batch", database)
			}
		}
	}
	if err := transaction.Commit(); err != nil {
		return fmt.Errorf("commit database %q transfer to server %q: %w", database, target.Name, err)
	}
	committed = true
	var appliedSchema []string
	for _, statement := range statements {
		// This service routes schema commands through its implicit-query admin
		// path; Bolt explicit transactions intentionally accept data queries only.
		queryAlias := alias
		queryAlias.Password = append([]byte(nil), target.Password...)
		if _, err := queryAlias.query(statement, nil); err != nil {
			cleanupAlias := alias
			cleanupAlias.Password = append([]byte(nil), target.Password...)
			cleanupErr := rollbackTopologyTransfer(cleanupAlias, appliedSchema)
			if cleanupErr != nil {
				return fmt.Errorf("copy schema statement %q for database %q: %w (target compensation also failed: %v)", statement, database, err, cleanupErr)
			}
			return fmt.Errorf("copy schema statement %q for database %q: %w", statement, database, err)
		}
		appliedSchema = append(appliedSchema, statement)
	}
	return nil
}

func dropRemoteTopologySchema(alias remoteAlias, schema topologySchemaSnapshot) error {
	query := func(statement string) error {
		copy := alias
		copy.Password = append([]byte(nil), alias.Password...)
		_, err := copy.query(statement, nil)
		return err
	}
	constraints := append([]uniqueConstraint(nil), schema.constraints...)
	sort.Slice(constraints, func(i, j int) bool { return constraints[i].Name < constraints[j].Name })
	for _, constraint := range constraints {
		if err := query("DROP CONSTRAINT " + quoteCypherName(constraint.Name) + " IF EXISTS"); err != nil {
			return err
		}
	}
	indexes := make([]string, 0, len(schema.indexes)+len(schema.fulltext)+len(schema.vector))
	for _, index := range schema.indexes {
		indexes = append(indexes, index.Name)
	}
	for _, index := range schema.fulltext {
		indexes = append(indexes, index.Name)
	}
	for _, index := range schema.vector {
		indexes = append(indexes, index.Name)
	}
	sort.Strings(indexes)
	for _, name := range indexes {
		if err := query("DROP INDEX " + quoteCypherName(name) + " IF EXISTS"); err != nil {
			return err
		}
	}
	if strings.TrimSpace(schema.graphType.Specification) != "" {
		if err := query("ALTER CURRENT GRAPH TYPE SET {}"); err != nil {
			return err
		}
	}
	return nil
}

func rollbackTopologyTransfer(alias remoteAlias, appliedSchema []string) error {
	var cleanupErrors []string
	for index := len(appliedSchema) - 1; index >= 0; index-- {
		if strings.HasPrefix(strings.ToUpper(strings.TrimSpace(appliedSchema[index])), "ALTER CURRENT GRAPH TYPE SET ") {
			queryAlias := alias
			queryAlias.Password = append([]byte(nil), alias.Password...)
			if _, err := queryAlias.query("ALTER CURRENT GRAPH TYPE SET {}", nil); err != nil {
				cleanupErrors = append(cleanupErrors, "restore empty graph type: "+err.Error())
			}
			continue
		}
		fields := strings.Fields(appliedSchema[index])
		if len(fields) < 3 || !strings.EqualFold(fields[0], "CREATE") {
			continue
		}
		dropKind := "INDEX"
		if strings.EqualFold(fields[1], "CONSTRAINT") {
			dropKind = "CONSTRAINT"
		}
		name := fields[2]
		queryAlias := alias
		queryAlias.Password = append([]byte(nil), alias.Password...)
		if _, err := queryAlias.query("DROP "+dropKind+" "+name+" IF EXISTS", nil); err != nil {
			cleanupErrors = append(cleanupErrors, fmt.Sprintf("drop %s %s: %v", strings.ToLower(dropKind), name, err))
		}
	}
	queryAlias := alias
	queryAlias.Password = append([]byte(nil), alias.Password...)
	if _, err := queryAlias.query("MATCH (n) DETACH DELETE n", nil); err != nil {
		cleanupErrors = append(cleanupErrors, "remove copied graph data: "+err.Error())
	}
	if len(cleanupErrors) > 0 {
		return fmt.Errorf("%s", strings.Join(cleanupErrors, "; "))
	}
	return nil
}

func snapshotTopologySchema(source *DB) topologySchemaSnapshot {
	source.constraintsMu.RLock()
	defer source.constraintsMu.RUnlock()
	snapshot := topologySchemaSnapshot{
		constraints: append([]uniqueConstraint(nil), source.constraints...),
		indexes:     append([]propertyIndex(nil), source.indexes...),
		fulltext:    append([]graph.FulltextIndex(nil), source.fulltext...),
		vector:      append([]graph.VectorIndex(nil), source.vector...),
		graphType:   cloneGraphType(source.graphType),
	}
	for index := range snapshot.indexes {
		snapshot.indexes[index].Properties = append([]string(nil), snapshot.indexes[index].Properties...)
		snapshot.indexes[index].IndexConfig = cloneIndexConfig(snapshot.indexes[index].IndexConfig)
	}
	for index := range snapshot.fulltext {
		snapshot.fulltext[index].Labels = append([]string(nil), snapshot.fulltext[index].Labels...)
		snapshot.fulltext[index].RelationshipTypes = append([]string(nil), snapshot.fulltext[index].RelationshipTypes...)
		snapshot.fulltext[index].Properties = append([]string(nil), snapshot.fulltext[index].Properties...)
	}
	for index := range snapshot.vector {
		snapshot.vector[index].Labels = append([]string(nil), snapshot.vector[index].Labels...)
		snapshot.vector[index].RelationshipTypes = append([]string(nil), snapshot.vector[index].RelationshipTypes...)
		snapshot.vector[index].FilterProperties = append([]string(nil), snapshot.vector[index].FilterProperties...)
		if snapshot.vector[index].QuantizationEnabled != nil {
			value := *snapshot.vector[index].QuantizationEnabled
			snapshot.vector[index].QuantizationEnabled = &value
		}
	}
	return snapshot
}

func topologySchemaStatements(schema topologySchemaSnapshot) ([]string, error) {
	var statements []string
	graphTypeStatement := ""
	if specification := canonicalGraphTypeSpecification(schema.graphType, schema.constraints); specification != "{}" {
		graphTypeStatement = "ALTER CURRENT GRAPH TYPE SET " + specification
		statements = append(statements, graphTypeStatement)
	}
	constraints := append([]uniqueConstraint(nil), schema.constraints...)
	sort.Slice(constraints, func(i, j int) bool { return constraints[i].Name < constraints[j].Name })
	for _, constraint := range constraints {
		if graphTypeStatement != "" && topologyConstraintIsGraphTypeSerializable(constraint) {
			continue
		}
		statement, err := topologyConstraintStatement(constraint)
		if err != nil {
			return nil, err
		}
		statements = append(statements, statement)
	}
	indexes := append([]propertyIndex(nil), schema.indexes...)
	sort.Slice(indexes, func(i, j int) bool { return indexes[i].Name < indexes[j].Name })
	for _, index := range indexes {
		statement, err := topologyPropertyIndexStatement(index)
		if err != nil {
			return nil, err
		}
		statements = append(statements, statement)
	}
	fulltext := append([]graph.FulltextIndex(nil), schema.fulltext...)
	sort.Slice(fulltext, func(i, j int) bool { return fulltext[i].Name < fulltext[j].Name })
	for _, index := range fulltext {
		if index.Analyzer == defaultFulltextAnalyzer {
			index.Analyzer = ""
		}
		statement, err := topologyFulltextIndexStatement(index)
		if err != nil {
			return nil, err
		}
		statements = append(statements, statement)
	}
	vector := append([]graph.VectorIndex(nil), schema.vector...)
	sort.Slice(vector, func(i, j int) bool { return vector[i].Name < vector[j].Name })
	for _, index := range vector {
		statement, err := topologyVectorIndexStatement(withoutDefaultVectorSettings(index))
		if err != nil {
			return nil, err
		}
		if len(index.Labels) > 1 || len(index.RelationshipTypes) > 1 || len(index.FilterProperties) != 0 {
			statement = "CYPHER 25 " + statement
		}
		statements = append(statements, statement)
	}
	return statements, nil
}

// withoutDefaultVectorSettings makes an index from SHOW INDEXES, which lists
// all settings, equal to one that was created without them.
func withoutDefaultVectorSettings(index graph.VectorIndex) graph.VectorIndex {
	if index.HNSWM == defaultVectorHNSWM {
		index.HNSWM = 0
	}
	if index.HNSWEFConstruction == defaultVectorHNSWEFConstruction {
		index.HNSWEFConstruction = 0
	}
	if index.QuantizationEnabled != nil && *index.QuantizationEnabled {
		index.QuantizationEnabled = nil
	}
	index.Similarity = strings.ToLower(index.Similarity)
	return index
}

func topologyConstraintIsGraphTypeSerializable(constraint uniqueConstraint) bool {
	if constraint.Name == "" {
		return false
	}
	if len(constraint.Properties) == 0 && constraint.Property == "" {
		return false
	}
	switch strings.ToUpper(constraint.Kind) {
	case "NODE_KEY", "RELATIONSHIP_KEY", "NODE_UNIQUENESS", "RELATIONSHIP_UNIQUENESS", "PROPERTY_UNIQUENESS",
		"NODE_PROPERTY_TYPE", "RELATIONSHIP_PROPERTY_TYPE", "NODE_PROPERTY_EXISTENCE", "RELATIONSHIP_PROPERTY_EXISTENCE":
		return true
	default:
		return false
	}
}

func topologyConstraintStatement(constraint uniqueConstraint) (string, error) {
	entityType := normalizedConstraintEntity(constraint.EntityType)
	variable, pattern := "n", "(n:"+quoteCypherName(constraint.Label)+")"
	if entityType == "RELATIONSHIP" {
		variable, pattern = "r", "()-[r:"+quoteCypherName(constraint.Label)+"]-()"
	} else if entityType != "NODE" {
		return "", fmt.Errorf("unsupported constraint entity type %q", entityType)
	}
	properties := constraintProperties(constraint)
	if len(properties) == 0 {
		return "", fmt.Errorf("constraint %q has no properties", constraint.Name)
	}
	refs := make([]string, len(properties))
	for index, property := range properties {
		refs[index] = variable + "." + quoteCypherName(property)
	}
	requirement := refs[0]
	if len(refs) > 1 {
		requirement = "(" + strings.Join(refs, ", ") + ")"
	}
	kind := normalizedConstraintKind(constraint.Kind)
	switch kind {
	case "NODE_UNIQUENESS", "RELATIONSHIP_UNIQUENESS":
		requirement += " IS UNIQUE"
	case "NODE_KEY":
		requirement += " IS NODE KEY"
	case "RELATIONSHIP_KEY":
		requirement += " IS RELATIONSHIP KEY"
	case "NODE_PROPERTY_EXISTENCE", "RELATIONSHIP_PROPERTY_EXISTENCE":
		requirement += " IS NOT NULL"
	case "NODE_PROPERTY_TYPE", "RELATIONSHIP_PROPERTY_TYPE":
		valueType := constraint.ValueType
		if constraint.Required && !strings.HasSuffix(strings.ToUpper(valueType), " NOT NULL") {
			valueType += " NOT NULL"
		}
		requirement += " IS :: " + valueType
	default:
		return "", fmt.Errorf("constraint %q has unsupported kind %q", constraint.Name, constraint.Kind)
	}
	return "CREATE CONSTRAINT " + quoteCypherSchemaName(constraint.Name) + " IF NOT EXISTS FOR " + pattern + " REQUIRE " + requirement, nil
}

func topologyPropertyIndexStatement(index propertyIndex) (string, error) {
	entityType := strings.ToUpper(index.EntityType)
	if entityType == "" {
		entityType = "NODE"
	}
	variable, pattern := "n", "(n:"+quoteCypherName(index.Label)+")"
	if entityType == "RELATIONSHIP" {
		variable, pattern = "r", "()-[r:"+quoteCypherName(index.RelationshipType)+"]-()"
	} else if entityType != "NODE" {
		return "", fmt.Errorf("unsupported index entity type %q", entityType)
	}
	properties := append([]string(nil), index.Properties...)
	if len(properties) == 0 && index.Property != "" {
		properties = []string{index.Property}
	}
	if len(properties) == 0 {
		return "", fmt.Errorf("index %q has no properties", index.Name)
	}
	refs := make([]string, len(properties))
	for propertyIndex, property := range properties {
		refs[propertyIndex] = variable + "." + quoteCypherName(property)
	}
	indexType := strings.ToUpper(index.Type)
	if indexType == "" {
		indexType = "RANGE"
	}
	if indexType != "RANGE" && indexType != "POINT" && indexType != "TEXT" {
		return "", fmt.Errorf("index %q has unsupported type %q", index.Name, indexType)
	}
	ddlType := indexType
	if indexType == "RANGE" {
		ddlType = ""
	}
	statement := "CREATE " + ddlType
	if ddlType != "" {
		statement += " "
	}
	statement += "INDEX " + quoteCypherSchemaName(index.Name) + " IF NOT EXISTS FOR " + pattern + " ON (" + strings.Join(refs, ", ") + ")"
	if indexType == "POINT" && len(index.IndexConfig) > 0 {
		config, err := topologyCypherLiteral(index.IndexConfig)
		if err != nil {
			return "", err
		}
		statement += " OPTIONS {indexConfig: " + config + "}"
	}
	return statement, nil
}

func topologyFulltextIndexStatement(index graph.FulltextIndex) (string, error) {
	variable, entityNames := "n", index.Labels
	pattern := "(" + variable
	if strings.EqualFold(index.EntityType, "RELATIONSHIP") {
		variable, entityNames = "r", index.RelationshipTypes
		pattern = "()-[" + variable
	} else if index.EntityType != "" && !strings.EqualFold(index.EntityType, "NODE") {
		return "", fmt.Errorf("fulltext index %q has unsupported entity type %q", index.Name, index.EntityType)
	}
	if len(entityNames) == 0 || len(index.Properties) == 0 {
		return "", fmt.Errorf("fulltext index %q is missing entity names or properties", index.Name)
	}
	entities := make([]string, len(entityNames))
	for i, name := range entityNames {
		entities[i] = quoteCypherName(name)
	}
	pattern += ":" + strings.Join(entities, "|")
	if variable == "n" {
		pattern += ")"
	} else {
		pattern += "]-()"
	}
	properties := make([]string, len(index.Properties))
	for i, name := range index.Properties {
		properties[i] = variable + "." + quoteCypherName(name)
	}
	statement := "CREATE FULLTEXT INDEX " + quoteCypherSchemaName(index.Name) + " IF NOT EXISTS FOR " + pattern + " ON EACH [" + strings.Join(properties, ", ") + "]"
	options := map[string]any{}
	if index.Analyzer != "" {
		options["fulltext.analyzer"] = index.Analyzer
	}
	if index.EventuallyConsistent {
		options["fulltext.eventually_consistent"] = true
	}
	if len(options) > 0 {
		config, err := topologyCypherLiteral(options)
		if err != nil {
			return "", err
		}
		statement += " OPTIONS {indexConfig: " + config + "}"
	}
	return statement, nil
}

func topologyVectorIndexStatement(index graph.VectorIndex) (string, error) {
	labels := append([]string(nil), index.Labels...)
	if len(labels) == 0 && index.Label != "" {
		labels = []string{index.Label}
	}
	quotedLabels := make([]string, len(labels))
	for i, label := range labels {
		quotedLabels[i] = quoteCypherName(label)
	}
	variable, pattern := "n", "(n:"+strings.Join(quotedLabels, "|")+")"
	if strings.EqualFold(index.EntityType, "RELATIONSHIP") {
		if len(index.RelationshipTypes) == 0 {
			return "", fmt.Errorf("vector index %q has no relationship type", index.Name)
		}
		types := make([]string, len(index.RelationshipTypes))
		for i, name := range index.RelationshipTypes {
			types[i] = quoteCypherName(name)
		}
		variable, pattern = "r", "()-[r:"+strings.Join(types, "|")+"]-()"
	} else if index.EntityType != "" && !strings.EqualFold(index.EntityType, "NODE") {
		return "", fmt.Errorf("vector index %q has unsupported entity type %q", index.Name, index.EntityType)
	} else if len(labels) == 0 {
		return "", fmt.Errorf("vector index %q has no node label", index.Name)
	}
	if index.Property == "" {
		return "", fmt.Errorf("vector index %q has no indexed property", index.Name)
	}
	statement := "CREATE VECTOR INDEX " + quoteCypherSchemaName(index.Name) + " IF NOT EXISTS FOR " + pattern + " ON (" + variable + "." + quoteCypherName(index.Property) + ")"
	if len(index.FilterProperties) > 0 {
		properties := make([]string, len(index.FilterProperties))
		for i, property := range index.FilterProperties {
			properties[i] = variable + "." + quoteCypherName(property)
		}
		statement += " WITH [" + strings.Join(properties, ", ") + "]"
	}
	options := map[string]any{}
	if index.Dimensions > 0 {
		options["vector.dimensions"] = index.Dimensions
	}
	if index.Similarity != "" && !strings.EqualFold(index.Similarity, "cosine") {
		options["vector.similarity_function"] = index.Similarity
		if strings.EqualFold(index.Similarity, "l2") { // a name that older versions accepted
			options["vector.similarity_function"] = "euclidean"
		}
	}
	if index.QuantizationEnabled != nil {
		options["vector.quantization.enabled"] = *index.QuantizationEnabled
	}
	if index.QuantizationType != "" {
		options["vector.quantization.type"] = index.QuantizationType
	}
	if index.HNSWM > 0 {
		options["vector.hnsw.m"] = index.HNSWM
	}
	if index.HNSWEFConstruction > 0 {
		options["vector.hnsw.ef_construction"] = index.HNSWEFConstruction
	}
	if len(options) > 0 {
		config, err := topologyCypherLiteral(options)
		if err != nil {
			return "", err
		}
		statement += " OPTIONS {indexConfig: " + config + "}"
	}
	return statement, nil
}

func topologyCypherLiteral(value any) (string, error) {
	switch value := value.(type) {
	case nil:
		return "null", nil
	case bool:
		return fmt.Sprint(value), nil
	case string:
		return "'" + strings.ReplaceAll(value, "'", "\\'") + "'", nil
	case int:
		return fmt.Sprint(value), nil
	case int32:
		return fmt.Sprint(value), nil
	case int64:
		return fmt.Sprint(value), nil
	case uint64:
		return fmt.Sprint(value), nil
	case float32:
		return strconv.FormatFloat(float64(value), 'f', -1, 32), nil
	case float64:
		return strconv.FormatFloat(value, 'f', -1, 64), nil
	case []float64:
		parts := make([]string, len(value))
		for i, item := range value {
			parts[i] = strconv.FormatFloat(item, 'f', -1, 64)
		}
		return "[" + strings.Join(parts, ", ") + "]", nil
	case []string:
		parts := make([]string, len(value))
		for i, item := range value {
			formatted, err := topologyCypherLiteral(item)
			if err != nil {
				return "", err
			}
			parts[i] = formatted
		}
		return "[" + strings.Join(parts, ", ") + "]", nil
	case []any:
		parts := make([]string, len(value))
		for i, item := range value {
			formatted, err := topologyCypherLiteral(item)
			if err != nil {
				return "", err
			}
			parts[i] = formatted
		}
		return "[" + strings.Join(parts, ", ") + "]", nil
	case map[string]any:
		keys := make([]string, 0, len(value))
		for key := range value {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		parts := make([]string, len(keys))
		for i, key := range keys {
			formatted, err := topologyCypherLiteral(value[key])
			if err != nil {
				return "", err
			}
			parts[i] = quoteCypherName(key) + ": " + formatted
		}
		return "{" + strings.Join(parts, ", ") + "}", nil
	default:
		return "", fmt.Errorf("cannot render %T as a Cypher literal", value)
	}
}

func quoteCypherName(name string) string {
	return "`" + strings.ReplaceAll(name, "`", "``") + "`"
}

func quoteCypherSchemaName(name string) string {
	if name == "" {
		return quoteCypherName(name)
	}
	for index, character := range name {
		valid := character == '_' || character >= 'a' && character <= 'z' || character >= 'A' && character <= 'Z' || index > 0 && character >= '0' && character <= '9'
		if !valid {
			return quoteCypherName(name)
		}
	}
	return name
}
