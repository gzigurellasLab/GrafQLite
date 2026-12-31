package cypher

import (
	"fmt"
	"sort"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// CreateTokenParam is the function of the database that saves the name of a
// label, a relationship type or a property: func(TokenKind, string) error.
const CreateTokenParam = "__gql.createToken"

// registerSchemaBuiltinsLocked registers the schema and metadata built-ins. Caller holds procMu.
func registerSchemaBuiltinsLocked() {
	for _, definition := range []struct {
		name, argument, description, argumentDescription string
		kind                                             TokenKind
	}{
		{"db.createLabel", "newLabel", "Create a label", "Label name.", LabelToken},
		{"db.createProperty", "newProperty", "Create a Property", "Property name.", PropertyToken},
		{"db.createRelationshipType", "newRelationshipType", "Create a RelationshipType", "Relationship type name.", RelationshipTypeToken},
	} {
		storeUnlocked(&Procedure{
			Name: definition.name, Description: definition.description,
			Args: []ProcParam{{Name: definition.argument, Type: "STRING", Description: definition.argumentDescription}},
			Mode: TxWrite, BuiltIn: true,
			Fn: func(tx *Tx, args []any) ([][]any, error) {
				name, ok := args[0].(string)
				if args[0] != nil && !ok {
					return nil, fmt.Errorf("%s expects a string", definition.name)
				}
				if !ok || !validTokenName(name) {
					return nil, &TokenNameError{args[0], definition.kind}
				}
				if create, ok := tx.ContextValue(CreateTokenParam); ok {
					return nil, create.(func(TokenKind, string) error)(definition.kind, name)
				}
				return nil, nil // a graph without a database keeps only the names that it uses
			},
		})
	}

	storeUnlocked(&Procedure{
		Name:        "db.schema.visualization",
		Description: schemaVisualizationDescription,
		Outs: []ProcOut{
			{Name: "nodes", Type: "LIST<NODE>", Description: "A list of virtual nodes representing each label in the database."},
			{Name: "relationships", Type: "LIST<RELATIONSHIP>", Description: "A list of virtual relationships representing all combinations between start and end nodes in the database."},
		},
		Mode:          TxReadOnly,
		WorksOnSystem: true,
		BuiltIn:       true,
		Fn: func(tx *Tx, _ []any) ([][]any, error) {
			labels := tx.Labels()
			nodes := make([]any, 0, len(labels))
			byLabel := make(map[string]*graph.Node, len(labels))
			for i, label := range labels {
				// Reserve IDs from the top of the uint64 range so these projection-only
				// nodes cannot alias ordinary graph entities.
				node := &graph.Node{
					ID:     ^uint64(0) - uint64(i),
					Labels: []string{"__SchemaLabel"},
					Props: graph.Properties{
						"name":        label,
						"indexes":     schemaVisualizationMetadata(tx, "NODE", label, "__gql.statsIndexes"),
						"constraints": schemaVisualizationMetadata(tx, "NODE", label, "__gql.statsConstraints"),
					},
				}
				nodes = append(nodes, node)
				byLabel[label] = node
			}

			type schemaRelationship struct{ typ, start, end string }
			seen := make(map[schemaRelationship]bool)
			var schemaRels []schemaRelationship
			for _, rel := range tx.Rels() {
				if err := tx.CheckCancelled(); err != nil {
					return nil, err
				}
				start, end := tx.Node(rel.Start), tx.Node(rel.End)
				if start == nil || end == nil || rel.Deleted {
					continue
				}
				for _, startLabel := range start.Labels {
					for _, endLabel := range end.Labels {
						key := schemaRelationship{typ: rel.Type, start: startLabel, end: endLabel}
						if !seen[key] {
							seen[key] = true
							schemaRels = append(schemaRels, key)
						}
					}
				}
			}
			sort.Slice(schemaRels, func(i, j int) bool {
				if schemaRels[i].typ != schemaRels[j].typ {
					return schemaRels[i].typ < schemaRels[j].typ
				}
				if schemaRels[i].start != schemaRels[j].start {
					return schemaRels[i].start < schemaRels[j].start
				}
				return schemaRels[i].end < schemaRels[j].end
			})
			relationships := make([]any, 0, len(schemaRels))
			for i, item := range schemaRels {
				from, to := byLabel[item.start], byLabel[item.end]
				if from == nil || to == nil {
					continue
				}
				relationships = append(relationships, &graph.Relationship{
					ID: ^uint64(0) - uint64(i), Type: item.typ,
					Start: from.ID, End: to.ID, VirtualStart: from, VirtualEnd: to,
					Props: graph.Properties{"name": item.typ},
				})
			}
			return [][]any{{nodes, relationships}}, nil
		},
	})

	storeUnlocked(&Procedure{
		Name:        "dbms.components",
		Description: "List DBMS components and their versions.",
		Outs: []ProcOut{
			{Name: "name", Type: "STRING", Description: "The name of the component."},
			{Name: "versions", Type: "LIST<STRING>", Description: "The installed versions of the component."},
			{Name: "edition", Type: "STRING", Description: "The Neo4j edition of the DBMS."},
		},
		Mode:          TxReadOnly,
		DisplayMode:   "DBMS",
		WorksOnSystem: true,
		BuiltIn:       true,
		Fn: func(_ *Tx, _ []any) ([][]any, error) {
			return [][]any{{"gql", []any{"0.1"}, "community"}}, nil
		},
	})

	storeUnlocked(&Procedure{
		Name:          "db.labels",
		Description:   "List all labels attached to nodes within a database according to the user's access rights. The procedure returns empty results if the user is not authorized to view those labels.",
		Outs:          []ProcOut{{Name: "label", Type: "STRING", Description: "A label within the database."}},
		Mode:          TxReadOnly,
		WorksOnSystem: true,
		BuiltIn:       true,
		Fn: func(tx *Tx, _ []any) ([][]any, error) {
			labels := tx.Labels()
			out := make([][]any, 0, len(labels))
			for _, l := range labels {
				out = append(out, []any{l})
			}
			return out, nil
		},
	})

	storeUnlocked(&Procedure{
		Name:          "db.relationshipTypes",
		Description:   "List all types attached to relationships within a database according to the user's access rights. The procedure returns empty results if the user is not authorized to view those relationship types.",
		Outs:          []ProcOut{{Name: "relationshipType", Type: "STRING", Description: "A relationship type in the database."}},
		Mode:          TxReadOnly,
		WorksOnSystem: true,
		BuiltIn:       true,
		Fn: func(tx *Tx, _ []any) ([][]any, error) {
			types := tx.Types()
			out := make([][]any, 0, len(types))
			for _, t := range types {
				out = append(out, []any{t})
			}
			return out, nil
		},
	})

	storeUnlocked(&Procedure{
		Name:          "db.propertyKeys",
		Description:   "List all property keys in the database.",
		Outs:          []ProcOut{{Name: "propertyKey", Type: "STRING", Description: "A property key in the database."}},
		Mode:          TxReadOnly,
		WorksOnSystem: true,
		BuiltIn:       true,
		Fn: func(tx *Tx, _ []any) ([][]any, error) {
			keys := map[string]bool{}
			for _, n := range tx.Nodes() {
				for k := range n.Props {
					keys[k] = true
				}
			}
			for _, r := range tx.Rels() {
				for k := range r.Props {
					keys[k] = true
				}
			}
			if raw, ok := tx.ContextValue("__gql.schemaTokens"); ok {
				if tokens, ok := raw.(map[string]any); ok {
					if properties, ok := tokens["propertyKeys"].([]string); ok {
						for _, key := range properties {
							keys[key] = true
						}
					}
				}
			}
			sorted := make([]string, 0, len(keys))
			for k := range keys {
				sorted = append(sorted, k)
			}
			sort.Strings(sorted)
			out := make([][]any, 0, len(sorted))
			for _, k := range sorted {
				out = append(out, []any{k})
			}
			return out, nil
		},
	})
	storeUnlocked(&Procedure{
		Name:        "db.schema.nodeTypeProperties",
		Description: "Show the derived property schema of the nodes in tabular form.",
		Outs: []ProcOut{
			{Name: "nodeType", Type: "STRING", Description: "A name generated from the labels on the node."},
			{Name: "nodeLabels", Type: "LIST<STRING>", Description: "A list containing the labels on a category of node."},
			{Name: "propertyName", Type: "STRING", Description: "A property key on a category of node."},
			{Name: "propertyTypes", Type: "LIST<STRING>", Description: "All types of a property belonging to a node category."},
			{Name: "mandatory", Type: "BOOLEAN", Description: "Whether or not the property is present on all nodes belonging to a node category."},
		},
		Mode:          TxReadOnly,
		WorksOnSystem: true,
		BuiltIn:       true,
		Fn: func(tx *Tx, _ []any) ([][]any, error) {
			return derivedSchemaRows(tx.Nodes(), nil, true, schemaCypherVersion(tx)), nil
		},
	})
	storeUnlocked(&Procedure{
		Name:        "db.schema.relTypeProperties",
		Description: "Show the derived property schema of the relationships in tabular form.",
		Outs: []ProcOut{
			{Name: "relType", Type: "STRING", Description: "A name generated from the type on the relationship."},
			{Name: "propertyName", Type: "STRING", Description: "A property key on a category of relationship."},
			{Name: "propertyTypes", Type: "LIST<STRING>", Description: "All types of a property belonging to a relationship category."},
			{Name: "mandatory", Type: "BOOLEAN", Description: "Whether or not the property is present on all relationships belonging to a relationship category."},
		},
		Mode:          TxReadOnly,
		WorksOnSystem: true,
		BuiltIn:       true,
		Fn: func(tx *Tx, _ []any) ([][]any, error) {
			return derivedSchemaRows(nil, tx.Rels(), false, schemaCypherVersion(tx)), nil
		},
	})

	storeUnlocked(&Procedure{
		Name:          "db.resampleIndex",
		Description:   "Schedule resampling of an index (for example: CALL db.resampleIndex(\"MyIndex\")).",
		Args:          []ProcParam{{Name: "indexName", Type: "STRING", Description: "The name of the index."}},
		Mode:          TxReadOnly,
		WorksOnSystem: true,
		BuiltIn:       true,
		Fn: func(tx *Tx, args []any) ([][]any, error) {
			indexName, ok := args[0].(string)
			if !ok {
				return nil, fmt.Errorf("db.resampleIndex: indexName must be a string")
			}
			availableValue, ok := tx.ContextValue("__gql.indexNames")
			if !ok {
				return nil, fmt.Errorf("db.resampleIndex requires a database schema context")
			}
			available, ok := availableValue.([]string)
			if !ok {
				return nil, fmt.Errorf("db.resampleIndex requires a database schema context")
			}
			for _, candidate := range available {
				if candidate == indexName {
					// GrafQLite maintains its index postings and schema statistics
					// synchronously, so there is no background resampling job to
					// enqueue. The procedure therefore succeeds with Neo4j's empty
					// result shape once the requested index is present.
					return nil, nil
				}
			}
			return nil, fmt.Errorf("Neo.ClientError.Schema.IndexNotFound: No such index %q", indexName)
		},
	})
	storeUnlocked(&Procedure{
		Name:          "db.resampleOutdatedIndexes",
		Description:   "Schedule resampling of all outdated indexes.",
		Mode:          TxReadOnly,
		WorksOnSystem: true,
		BuiltIn:       true,
		Fn:            func(_ *Tx, _ []any) ([][]any, error) { return nil, nil },
	})
	storeUnlocked(&Procedure{
		Name:          "db.prepareForReplanning",
		Description:   "Triggers an index resample and waits for it to complete, and after that clears query caches. After this procedure has finished queries will be planned using the latest database statistics.",
		Args:          []ProcParam{{Name: "timeOutSeconds", Type: "INTEGER", Optional: true, Default: int64(300), Description: "The maximum time to wait in seconds."}},
		Mode:          TxReadOnly,
		WorksOnSystem: true,
		Admin:         true,
		BuiltIn:       true,
		Fn: func(_ *Tx, args []any) ([][]any, error) {
			if len(args) > 0 && args[0] != nil {
				timeout, ok := toInt64(args[0])
				if !ok || timeout < 0 {
					return nil, fmt.Errorf("db.prepareForReplanning: timeOutSeconds must be a non-negative integer")
				}
			}
			return nil, nil
		},
	})

	// An example write-mode built-in demonstrating the mutation path: it creates a node and
	// returns its id. This proves procedures can execute arbitrary logic against Tx and that
	// such calls route through the query's atomic write boundary.
	storeUnlocked(&Procedure{
		Name:          "db.createNode",
		Description:   "Creates a node and returns its internal identifier.",
		Args:          []ProcParam{{Name: "label", Type: "STRING"}, {Name: "name", Type: "ANY"}},
		Outs:          []ProcOut{{Name: "id", Type: "INTEGER"}},
		Mode:          TxWrite,
		PreflightSafe: true,
		BuiltIn:       true,
		Fn: func(tx *Tx, args []any) ([][]any, error) {
			label := ""
			if len(args) > 0 {
				label, _ = args[0].(string)
			}
			var labels []string
			if label != "" {
				labels = []string{label}
			}
			props := map[string]any{}
			if len(args) > 1 && args[1] != nil {
				props["name"] = args[1]
			}
			id, err := tx.AddNode(labels, props)
			if err != nil {
				return nil, fmt.Errorf("db.createNode: %w", err)
			}
			return [][]any{{int64(id)}}, nil
		},
	})
}

func schemaVisualizationMetadata(tx *Tx, entityType, token, contextKey string) []any {
	raw, ok := tx.ContextValue(contextKey)
	if !ok {
		return []any{}
	}
	entries, ok := raw.([]any)
	if !ok {
		return []any{}
	}
	var matched []any
	for _, value := range entries {
		entry, ok := value.(map[string]any)
		if !ok {
			continue
		}
		var entityTokens any
		if entityType == "RELATIONSHIP" {
			entityTokens = entry["relationshipTypes"]
		} else {
			entityTokens = entry["labels"]
			if label, ok := entry["label"]; ok {
				entityTokens = label
			}
		}
		if schemaTokenContains(entityTokens, token) {
			matched = append(matched, entry)
		}
	}
	if matched == nil {
		return []any{}
	}
	return matched
}

func schemaTokenContains(value any, token string) bool {
	switch values := value.(type) {
	case string:
		return values == token
	case []string:
		for _, candidate := range values {
			if candidate == token {
				return true
			}
		}
	case []any:
		for _, candidate := range values {
			if name, ok := candidate.(string); ok && name == token {
				return true
			}
		}
	}
	return false
}

const schemaVisualizationDescription = "Visualizes the schema of the data based on available statistics. A new node is returned for each label. The properties represented on the node include: `name` (label name), `indexes` (list of indexes), and `constraints` (list of constraints). A relationship of a given type is returned for all possible combinations of start and end nodes. The properties represented on the relationship include: `name` (type name). Note that this may include additional relationships that do not exist in the data due to the information available in the count store. "
