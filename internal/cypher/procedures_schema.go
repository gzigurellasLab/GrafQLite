package cypher

import (
	"fmt"
	"sort"
)

// registerSchemaBuiltinsLocked registers the schema and metadata built-ins. Caller holds procMu.
func registerSchemaBuiltinsLocked() {
	storeUnlocked(&Procedure{
		Name:          "dbms.components",
		Description:   "List DBMS components and their versions.",
		Outs:          []ProcOut{{Name: "name", Type: "STRING"}, {Name: "versions", Type: "LIST<STRING>"}, {Name: "edition", Type: "STRING"}},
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
		Outs:          []ProcOut{{Name: "label", Type: "STRING"}},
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
		Outs:          []ProcOut{{Name: "relationshipType", Type: "STRING"}},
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
		Outs:          []ProcOut{{Name: "propertyKey", Type: "STRING"}},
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
		Name:          "db.schema.nodeTypeProperties",
		Description:   "Show the derived property schema of the nodes in tabular form.",
		Outs:          []ProcOut{{Name: "nodeType", Type: "STRING"}, {Name: "nodeLabels", Type: "LIST<STRING>"}, {Name: "propertyName", Type: "STRING"}, {Name: "propertyTypes", Type: "LIST<STRING>"}, {Name: "mandatory", Type: "BOOLEAN"}},
		Mode:          TxReadOnly,
		WorksOnSystem: true,
		BuiltIn:       true,
		Fn: func(tx *Tx, _ []any) ([][]any, error) {
			return derivedSchemaRows(tx.Nodes(), nil, true), nil
		},
	})
	storeUnlocked(&Procedure{
		Name:          "db.schema.relTypeProperties",
		Description:   "Show the derived property schema of the relationships in tabular form.",
		Outs:          []ProcOut{{Name: "relType", Type: "STRING"}, {Name: "propertyName", Type: "STRING"}, {Name: "propertyTypes", Type: "LIST<STRING>"}, {Name: "mandatory", Type: "BOOLEAN"}},
		Mode:          TxReadOnly,
		WorksOnSystem: true,
		BuiltIn:       true,
		Fn: func(tx *Tx, _ []any) ([][]any, error) {
			return derivedSchemaRows(nil, tx.Rels(), false), nil
		},
	})

	// An example write-mode built-in demonstrating the mutation path: it creates a node and
	// returns its id. This proves procedures can execute arbitrary logic against Tx and that
	// such calls route through the query's atomic write boundary.
	storeUnlocked(&Procedure{
		Name:        "db.createNode",
		Description: "Creates a node and returns its internal identifier.",
		Args:        []ProcParam{{Name: "label", Type: "STRING"}, {Name: "name", Type: "ANY"}},
		Outs:        []ProcOut{{Name: "id", Type: "INTEGER"}},
		Mode:        TxWrite,
		BuiltIn:     true,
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
