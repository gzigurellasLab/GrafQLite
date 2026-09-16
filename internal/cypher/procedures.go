package cypher

import (
	"sort"
	"strings"
	"sync"
)

// fulltextAnalyzerNames is the stable analyzer-name surface exposed by
// Neo4j's db.index.fulltext.listAvailableAnalyzers procedure.  gql keeps the
// analyzer registry explicit so clients can negotiate the same DDL/query
// vocabulary while the remaining Lucene gaps stay visible in the matrix.
var fulltextAnalyzerNames = []string{
	"arabic", "armenian", "basque", "brazilian", "bulgarian", "catalan", "cjk", "classic",
	"czech", "danish", "dutch", "email", "english", "finnish", "french", "galician",
	"german", "greek", "hindi", "hungarian", "indonesian", "irish", "italian", "keyword",
	"latvian", "lithuanian", "norwegian", "persian", "portuguese", "romanian", "russian",
	"simple", "sorani", "spanish", "standard", "standard-folding", "standard-no-stop-words",
	"stop", "swedish", "thai", "turkish", "unicode_whitespace", "url", "url_or_email", "whitespace",
}

// dbmsConfigEntry is the stable, read-only configuration surface exposed by
// dbms.listConfig.  gql does not have Neo4j's full server configuration
// registry, but exposing the settings that affect query/database behavior is
// more useful to clients than silently omitting the procedure altogether.
type dbmsConfigEntry struct {
	name, description, value, validValues string
	dynamic                               bool
}

var dbmsConfigEntries = []dbmsConfigEntry{
	{name: "db.checkpoint", value: "PERIODIC", validValues: "One of [PERIODIC, CONTINUOUS, VOLUME, VOLUMETRIC]."},
	{name: "db.checkpoint.interval.time", value: "15m", validValues: "A duration"},
	{name: "db.checkpoint.interval.tx", value: "100000", validValues: "An integer that is minimum `1`."},
	{name: "db.checkpoint.interval.volume", value: "250.00MiB", validValues: "A byte size"},
	{name: "db.checkpoint.iops.limit", value: "600", dynamic: true, validValues: "An integer."},
	{name: "db.filewatcher.enabled", value: "true", validValues: "A boolean"},
	{name: "db.index.fulltext.default_analyzer", value: "standard-no-stop-words"},
	{name: "db.index.fulltext.eventually_consistent", value: "false"},
	{name: "dbms.cypher.forbid_exhaustive_shortestpath", value: "false"},
	{name: "dbms.cypher.forbid_shortestpath_common_nodes", value: "true"},
	{name: "dbms.cypher.hints_error", value: "false"},
	{name: "dbms.cypher.infer_schema_parts", value: "OFF"},
	{name: "dbms.cypher.lenient_create_relationship", value: "false"},
	{name: "dbms.security.auth_enabled", value: "true"},
	{name: "server.bolt.connection_keep_alive", value: "1m"},
	{name: "server.bolt.connection_keep_alive_for_requests", value: "ALL"},
}

var statsState = struct {
	sync.RWMutex
	collecting bool
}{collecting: false}

func statsGraphCounts(tx *Tx) map[string]any {
	relationships := []any{map[string]any{"count": int64(tx.RelCount())}}
	for _, typ := range tx.Types() {
		count := int64(0)
		for _, rel := range tx.Rels() {
			if rel.Type == typ {
				count++
			}
		}
		relationships = append(relationships, map[string]any{"relationshipType": typ, "count": count})
	}
	nodes := []any{map[string]any{"count": int64(tx.NodeCount())}}
	for _, label := range tx.Labels() {
		nodes = append(nodes, map[string]any{"label": label, "count": int64(len(tx.NodeIDsByLabel(label)))})
	}
	indexes := []any{}
	if raw, ok := tx.ContextValue("__gql.statsIndexes"); ok {
		if values, ok := raw.([]any); ok {
			indexes = values
		}
	}
	constraints := []any{}
	if raw, ok := tx.ContextValue("__gql.statsConstraints"); ok {
		if values, ok := raw.([]any); ok {
			constraints = values
		}
	}
	return map[string]any{"relationships": relationships, "nodes": nodes, "indexes": indexes, "constraints": constraints}
}

func statsTokens(tx *Tx) map[string]any {
	keys := map[string]struct{}{}
	for _, node := range tx.Nodes() {
		for key := range node.Props {
			keys[key] = struct{}{}
		}
	}
	for _, rel := range tx.Rels() {
		for key := range rel.Props {
			keys[key] = struct{}{}
		}
	}
	propertyKeys := make([]string, 0, len(keys))
	for key := range keys {
		propertyKeys = append(propertyKeys, key)
	}
	sort.Strings(propertyKeys)
	return map[string]any{"relationshipTypes": tx.Types(), "propertyKeys": propertyKeys, "labels": tx.Labels()}
}

func statsSection(section string) (string, bool) {
	section = strings.ToUpper(strings.TrimSpace(section))
	return section, section == "GRAPH COUNTS" || section == "TOKENS" || section == "QUERIES" || section == "META"
}

func dbmsConfigRows(search string) [][]any {
	search = strings.TrimSpace(strings.ToLower(search))
	rows := make([][]any, 0, len(dbmsConfigEntries))
	for _, entry := range dbmsConfigEntries {
		if search != "" && !strings.Contains(strings.ToLower(entry.name), search) {
			continue
		}
		rows = append(rows, []any{entry.name, entry.description, entry.value, entry.dynamic, entry.value, entry.value, false, entry.validValues})
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i][0].(string) < rows[j][0].(string) })
	return rows
}

// IsKnownFulltextAnalyzer reports whether a full-text DDL or query analyzer
// name is part of the Neo4j-compatible vocabulary. The empty string means the
// server default and is therefore valid.
func IsKnownFulltextAnalyzer(name string) bool {
	if name == "" {
		return true
	}
	for _, known := range fulltextAnalyzerNames {
		if name == known {
			return true
		}
	}
	return false
}

func registerBuiltins() {
	procMu.Lock()
	registerBuiltinsLocked()
	procMu.Unlock()
}

// storeUnlocked inserts a procedure into the registry without acquiring the lock; callers
// must already hold procMu. Used during built-in registration to avoid re-entrant locking.
func storeUnlocked(p *Procedure) {
	if p.BuiltIn && p.Options == nil {
		p.Options = map[string]any{"deprecated": false}
	}
	procs[p.Name] = p
}

// registerBuiltinsLocked installs the engine's built-in procedures. Caller holds procMu.
// registerBuiltinsLocked installs the engine's built-in procedures. Caller holds procMu.
func registerBuiltinsLocked() {
	registerAdminBuiltinsLocked()
	registerVectorBuiltinsLocked()
	registerFulltextBuiltinsLocked()
	registerSchemaBuiltinsLocked()
}

func databaseContextValue(tx *Tx, key, fallback string) string {
	raw, ok := tx.ContextValue("__gql.databaseInfo")
	if !ok {
		return fallback
	}
	if values, ok := raw.(map[string]any); ok {
		if value, ok := values[key].(string); ok && value != "" {
			return value
		}
	}
	return fallback
}
