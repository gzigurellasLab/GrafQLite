package cypher

import (
	"fmt"
	"sort"
	"strings"
)

// registerAdminBuiltinsLocked registers the administration and core built-ins. Caller holds procMu.
func registerAdminBuiltinsLocked() {
	storeUnlocked(&Procedure{
		Name:          "db.ping",
		Description:   "This procedure can be used by client side tooling to test whether they are correctly connected to a database. The procedure is available in all databases and always returns true. A faulty connection can be detected by not being able to call this procedure.",
		Outs:          []ProcOut{{Name: "success", Type: "BOOLEAN"}},
		Mode:          TxReadOnly,
		WorksOnSystem: true,
		BuiltIn:       true,
		Fn: func(_ *Tx, _ []any) ([][]any, error) {
			return [][]any{{true}}, nil
		},
	})
	storeUnlocked(&Procedure{
		Name:          "dbms.showCurrentUser",
		Description:   "Show the current user.",
		Outs:          []ProcOut{{Name: "username", Type: "STRING"}, {Name: "roles", Type: "LIST<STRING>"}, {Name: "flags", Type: "LIST<STRING>"}},
		Mode:          TxReadOnly,
		DisplayMode:   "DBMS",
		WorksOnSystem: true,
		BuiltIn:       true,
		Fn: func(tx *Tx, _ []any) ([][]any, error) {
			principal, _ := tx.ContextValue("__gql.principal")
			username, _ := principal.(string)
			if username == "" {
				username = "neo4j"
			}
			// Neo4j Community exposes null for roles on this procedure. The
			// authenticated connection state remains the source of truth for
			// authorization; it must not be conflated with this metadata shape.
			return [][]any{{username, nil, []any{}}}, nil
		},
	})
	storeUnlocked(&Procedure{
		Name:          "db.info",
		Description:   "Provides information regarding the database.",
		Outs:          []ProcOut{{Name: "id", Type: "STRING"}, {Name: "name", Type: "STRING"}, {Name: "creationDate", Type: "STRING"}},
		Mode:          TxReadOnly,
		WorksOnSystem: true,
		BuiltIn:       true,
		Fn: func(tx *Tx, _ []any) ([][]any, error) {
			return [][]any{{databaseContextValue(tx, "id", "gql"), databaseContextValue(tx, "name", "gql"), databaseContextValue(tx, "creationDate", "")}}, nil
		},
	})
	storeUnlocked(&Procedure{
		Name:          "dbms.info",
		Description:   "Provides information regarding the DBMS.",
		Outs:          []ProcOut{{Name: "id", Type: "STRING"}, {Name: "name", Type: "STRING"}, {Name: "creationDate", Type: "STRING"}},
		Mode:          TxReadOnly,
		DisplayMode:   "DBMS",
		WorksOnSystem: true,
		BuiltIn:       true,
		Fn: func(tx *Tx, _ []any) ([][]any, error) {
			id := databaseContextValue(tx, "id", "gql")
			return [][]any{{"dbms-" + id, "system", databaseContextValue(tx, "creationDate", "")}}, nil
		},
	})
	storeUnlocked(&Procedure{
		Name:          "dbms.listCapabilities",
		Description:   "List capabilities.",
		Outs:          []ProcOut{{Name: "name", Type: "STRING"}, {Name: "description", Type: "STRING"}, {Name: "value", Type: "ANY"}},
		Mode:          TxReadOnly,
		DisplayMode:   "DBMS",
		WorksOnSystem: true,
		BuiltIn:       true,
		Fn:            func(_ *Tx, _ []any) ([][]any, error) { return nil, nil },
	})
	storeUnlocked(&Procedure{
		Name:          "dbms.listConfig",
		Description:   "List the currently active configuration settings of Neo4j.",
		Args:          []ProcParam{{Name: "searchString", Type: "STRING", Optional: true}},
		Outs:          []ProcOut{{Name: "name", Type: "STRING"}, {Name: "description", Type: "STRING"}, {Name: "value", Type: "STRING"}, {Name: "dynamic", Type: "BOOLEAN"}, {Name: "defaultValue", Type: "STRING"}, {Name: "startupValue", Type: "STRING"}, {Name: "explicitlySet", Type: "BOOLEAN"}, {Name: "validValues", Type: "STRING"}},
		Mode:          TxReadOnly,
		DisplayMode:   "DBMS",
		WorksOnSystem: true,
		Admin:         true,
		BuiltIn:       true,
		Fn: func(_ *Tx, args []any) ([][]any, error) {
			search := ""
			if len(args) > 0 && args[0] != nil {
				var ok bool
				search, ok = args[0].(string)
				if !ok {
					return nil, fmt.Errorf("dbms.listConfig: searchString must be a string")
				}
			}
			return dbmsConfigRows(search), nil
		},
	})
	storeUnlocked(&Procedure{
		Name:          "dbms.listConnections",
		Description:   "List all accepted network connections at this instance that are visible to the user.",
		Outs:          []ProcOut{{Name: "connectionId", Type: "STRING"}, {Name: "connectTime", Type: "STRING"}, {Name: "connector", Type: "STRING"}, {Name: "username", Type: "STRING"}, {Name: "userAgent", Type: "STRING"}, {Name: "serverAddress", Type: "STRING"}, {Name: "clientAddress", Type: "STRING"}},
		Mode:          TxReadOnly,
		DisplayMode:   "DBMS",
		WorksOnSystem: true,
		BuiltIn:       true,
		Fn: func(tx *Tx, _ []any) ([][]any, error) {
			if raw, ok := tx.ContextValue("__gql.connections"); ok {
				if values, ok := raw.([]map[string]any); ok {
					rows := make([][]any, 0, len(values))
					for _, value := range values {
						rows = append(rows, []any{value["connectionId"], value["connectTime"], value["connector"], value["username"], value["userAgent"], value["serverAddress"], value["clientAddress"]})
					}
					sort.Slice(rows, func(i, j int) bool { return rows[i][0].(string) < rows[j][0].(string) })
					return rows, nil
				}
			}
			raw, ok := tx.ContextValue("__gql.connection")
			if !ok {
				return nil, nil
			}
			values, ok := raw.(map[string]any)
			if !ok {
				return nil, nil
			}
			return [][]any{{values["connectionId"], values["connectTime"], values["connector"], values["username"], values["userAgent"], values["serverAddress"], values["clientAddress"]}}, nil
		},
	})
	storeUnlocked(&Procedure{
		Name:          "db.stats.retrieve",
		Description:   "Retrieve statistical data about the current database. Valid sections are 'GRAPH COUNTS', 'TOKENS', 'QUERIES', 'META'",
		Args:          []ProcParam{{Name: "section", Type: "STRING"}, {Name: "config", Type: "MAP", Optional: true}},
		Outs:          []ProcOut{{Name: "section", Type: "STRING"}, {Name: "data", Type: "MAP"}},
		WorksOnSystem: true,
		Admin:         true,
		BuiltIn:       true,
		Fn: func(tx *Tx, args []any) ([][]any, error) {
			section, ok := statsSection(args[0].(string))
			if !ok {
				return nil, fmt.Errorf("Unknown section %q", args[0])
			}
			var data map[string]any
			switch section {
			case "GRAPH COUNTS":
				data = statsGraphCounts(tx)
			case "TOKENS":
				data = statsTokens(tx)
			case "META":
				data = map[string]any{"relationshipTypeCount": len(tx.Types()), "propertyKeyCount": len(statsTokens(tx)["propertyKeys"].([]string)), "labelCount": len(tx.Labels())}
			case "QUERIES":
				data = map[string]any{}
			}
			return [][]any{{section, data}}, nil
		},
	})
	storeUnlocked(&Procedure{
		Name:          "db.stats.status",
		Description:   "Retrieve the status of all available collector daemons, for this database.",
		Outs:          []ProcOut{{Name: "section", Type: "STRING"}, {Name: "status", Type: "STRING"}, {Name: "data", Type: "MAP"}},
		WorksOnSystem: true,
		Admin:         true,
		BuiltIn:       true,
		Fn: func(_ *Tx, _ []any) ([][]any, error) {
			statsState.RLock()
			status := "idle"
			if statsState.collecting {
				status = "collecting"
			}
			statsState.RUnlock()
			return [][]any{{"QUERIES", status, map[string]any{}}}, nil
		},
	})
	storeUnlocked(&Procedure{
		Name:          "db.stats.retrieveAllAnonymized",
		Description:   "Retrieve all available statistical data about the current database, in an anonymized form.",
		Args:          []ProcParam{{Name: "graphToken", Type: "STRING"}, {Name: "config", Type: "MAP", Optional: true}},
		Outs:          []ProcOut{{Name: "section", Type: "STRING"}, {Name: "data", Type: "MAP"}},
		WorksOnSystem: true,
		Admin:         true,
		BuiltIn:       true,
		Fn: func(tx *Tx, args []any) ([][]any, error) {
			token := args[0].(string)
			keys := statsTokens(tx)["propertyKeys"].([]string)
			meta := map[string]any{
				"graphToken":            token,
				"relationshipTypeCount": len(tx.Types()),
				"propertyKeyCount":      len(keys),
				"labelCount":            len(tx.Labels()),
			}
			return [][]any{
				{"META", meta},
				{"GRAPH COUNTS", statsGraphCounts(tx)},
				{"TOKENS", statsTokens(tx)},
				{"QUERIES", map[string]any{}},
			}, nil
		},
	})
	storeUnlocked(&Procedure{
		Name:          "db.stats.collect",
		Description:   "Start data collection of a given data section. Valid sections are 'QUERIES'",
		Args:          []ProcParam{{Name: "section", Type: "STRING"}, {Name: "config", Type: "MAP", Optional: true}},
		Outs:          []ProcOut{{Name: "section", Type: "STRING"}, {Name: "success", Type: "BOOLEAN"}, {Name: "message", Type: "STRING"}},
		WorksOnSystem: true,
		Admin:         true,
		BuiltIn:       true,
		Fn: func(_ *Tx, args []any) ([][]any, error) {
			section, ok := statsSection(args[0].(string))
			if !ok || section != "QUERIES" {
				return nil, fmt.Errorf("Unknown section %q", args[0])
			}
			statsState.Lock()
			already := statsState.collecting
			statsState.collecting = true
			statsState.Unlock()
			message := "Collection started."
			if already {
				message = "Collection is already ongoing."
			}
			return [][]any{{section, true, message}}, nil
		},
	})
	storeUnlocked(&Procedure{
		Name:          "db.stats.stop",
		Description:   "Stop data collection of a given data section. Valid sections are 'QUERIES'",
		Args:          []ProcParam{{Name: "section", Type: "STRING"}},
		Outs:          []ProcOut{{Name: "section", Type: "STRING"}, {Name: "success", Type: "BOOLEAN"}, {Name: "message", Type: "STRING"}},
		WorksOnSystem: true,
		Admin:         true,
		BuiltIn:       true,
		Fn: func(_ *Tx, args []any) ([][]any, error) {
			section, ok := statsSection(args[0].(string))
			if !ok || section != "QUERIES" {
				return nil, fmt.Errorf("Unknown section %q", args[0])
			}
			statsState.Lock()
			statsState.collecting = false
			statsState.Unlock()
			return [][]any{{section, true, "Collection stopped."}}, nil
		},
	})
	storeUnlocked(&Procedure{
		Name:          "db.stats.clear",
		Description:   "Clear collected data of a given data section. Valid sections are 'QUERIES'",
		Args:          []ProcParam{{Name: "section", Type: "STRING"}},
		Outs:          []ProcOut{{Name: "section", Type: "STRING"}, {Name: "success", Type: "BOOLEAN"}, {Name: "message", Type: "STRING"}},
		WorksOnSystem: true,
		Admin:         true,
		BuiltIn:       true,
		Fn: func(_ *Tx, args []any) ([][]any, error) {
			section, ok := statsSection(args[0].(string))
			if !ok || section != "QUERIES" {
				return nil, fmt.Errorf("Unknown section %q", args[0])
			}
			statsState.RLock()
			collecting := statsState.collecting
			statsState.RUnlock()
			if collecting {
				return [][]any{{section, false, "Collected data cannot be cleared while collecting."}}, nil
			}
			return [][]any{{section, true, "Data cleared."}}, nil
		},
	})
	storeUnlocked(&Procedure{
		Name:          "dbms.queryJmx",
		Description:   "Query JMX management data by domain and name. For instance, use `*:*` to find all JMX beans.",
		Args:          []ProcParam{{Name: "query", Type: "STRING"}},
		Outs:          []ProcOut{{Name: "name", Type: "STRING"}, {Name: "description", Type: "STRING"}, {Name: "attributes", Type: "MAP"}},
		DisplayMode:   "DBMS",
		WorksOnSystem: true,
		BuiltIn:       true,
		Fn: func(_ *Tx, args []any) ([][]any, error) {
			if len(args) == 0 || args[0] == nil {
				return nil, fmt.Errorf("dbms.queryJmx: query must be a non-empty JMX object-name pattern")
			}
			query, ok := args[0].(string)
			if !ok || strings.TrimSpace(query) == "" || !strings.Contains(query, ":") {
				return nil, fmt.Errorf("dbms.queryJmx: invalid JMX name pattern %q", args[0])
			}
			// gql has no JVM management runtime. Valid but unknown domains
			// therefore have the same observable result as Neo4j: no rows.
			return nil, nil
		},
	})
	storeUnlocked(&Procedure{
		Name:          "db.clearQueryCaches",
		Description:   "Clears all query caches.",
		Outs:          []ProcOut{{Name: "value", Type: "STRING"}},
		Mode:          TxReadOnly,
		DisplayMode:   "DBMS",
		WorksOnSystem: true,
		BuiltIn:       true,
		Fn: func(_ *Tx, _ []any) ([][]any, error) {
			return [][]any{{"Query caches successfully cleared of 0 queries."}}, nil
		},
	})
	storeUnlocked(&Procedure{
		Name:          "db.awaitIndex",
		Description:   "Wait for an index to come online (for example: CALL db.awaitIndex(\"MyIndex\", 300)).",
		Args:          []ProcParam{{Name: "indexName", Type: "STRING"}, {Name: "timeOutSeconds", Type: "INTEGER", Optional: true}},
		Mode:          TxReadOnly,
		WorksOnSystem: true,
		BuiltIn:       true,
		Fn:            func(_ *Tx, _ []any) ([][]any, error) { return nil, nil },
	})
	storeUnlocked(&Procedure{
		Name:          "db.awaitIndexes",
		Description:   "Wait for all indexes to come online (for example: CALL db.awaitIndexes(300)).",
		Args:          []ProcParam{{Name: "timeOutSeconds", Type: "INTEGER", Optional: true}},
		Mode:          TxReadOnly,
		WorksOnSystem: true,
		BuiltIn:       true,
		Fn:            func(_ *Tx, _ []any) ([][]any, error) { return nil, nil },
	})
}
