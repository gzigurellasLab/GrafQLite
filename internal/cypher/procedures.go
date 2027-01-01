package cypher

import (
	"fmt"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
)

// dbmsConfigEntry is the stable, read-only configuration surface exposed by
// dbms.listConfig.  gql does not have Neo4j's full server configuration
// registry, but exposing the settings that affect query/database behavior is
// more useful to clients than silently omitting the procedure altogether.
type dbmsConfigEntry struct {
	name, description, value, validValues string
	startup                               string // replaces value, see SetImportDirectory
	dynamic, nullable                     bool
}

var dbmsConfigEntries = []dbmsConfigEntry{
	{name: "db.checkpoint", value: "PERIODIC", validValues: "One of [PERIODIC, CONTINUOUS, VOLUME, VOLUMETRIC]."},
	{name: "db.checkpoint.interval.time", value: "15m", validValues: "A duration"},
	{name: "db.checkpoint.interval.tx", value: "100000", validValues: "An integer that is minimum `1`."},
	{name: "db.checkpoint.interval.volume", value: "250.00MiB", validValues: "A byte size"},
	{name: "db.checkpoint.iops.limit", value: "600", dynamic: true, validValues: "An integer."},
	{name: "db.checkpoint.throughput.limit", description: "Maximum write throughput for background checkpoints; GrafQLite currently performs explicit file checkpoints only.", dynamic: true, nullable: true, validValues: "A byte size (minimum 8.00KiB), or null to use the IOPS limit."},
	{name: "db.lock.acquisition.timeout", description: "Maximum time to wait for conflicting entity write locks. 0 means no limit.", value: "0s", dynamic: true, validValues: "A duration (valid units: ns, us, µs, ms, s, m, h, d)."},
	{name: "db.filewatcher.enabled", value: "true", validValues: "A boolean"},
	{name: "db.index.fulltext.default_analyzer", value: "standard-no-stop-words"},
	{name: "db.index.fulltext.eventually_consistent", value: "false"},
	{name: defaultLanguageSetting, description: "The version of Cypher of queries that name none. A server with several databases gives it to new ones.", value: "CYPHER_5", validValues: "One of [CYPHER_5, CYPHER_25]."},
	{name: "dbms.cypher.forbid_exhaustive_shortestpath", value: "false"},
	{name: "dbms.cypher.forbid_shortestpath_common_nodes", value: "true"},
	{name: "dbms.cypher.hints_error", value: "false"},
	{name: "dbms.cypher.infer_schema_parts", value: "OFF"},
	{name: "dbms.cypher.lenient_create_relationship", value: "false"},
	{name: "dbms.cypher.transactions.default_subquery_batch_strategy", description: "Default scheduling strategy for concurrent transactional subquery batches.", value: "DEFAULT", dynamic: true, validValues: "One of [DEFAULT, NONE, AUTO]."},
	{name: "dbms.cypher.transactions.default_subquery_retry_timeout", description: "Default maximum duration for retrying transient transactional subquery failures.", value: "30s", dynamic: true, validValues: "A duration (valid units: ns, us, µs, ms, s, m, h, d)."},
	{name: "db.import.csv.legacy_quote_escaping", description: "Whether LOAD CSV treats backslash-escaped quotes as quote escapes.", value: "true", validValues: "A boolean"},
	{name: importDirectorySetting, description: "The root directory of file URLs and paths in LOAD CSV. Without it, LOAD CSV can read every file that the server can read.", nullable: true, validValues: "A path."},
	{name: "dbms.security.auth_enabled", value: "true"},
	{name: "dbms.security.auth_lock_time", description: "How long a user cannot log in after too many wrong passwords in a row.", value: "5s", validValues: "A duration (valid units: ns, us, µs, ms, s, m, h, d)."},
	{name: "dbms.security.auth_max_failed_attempts", description: "The number of wrong passwords in a row after which a user cannot log in for a time.", value: "3", validValues: "An integer."},
	{name: "dbms.security.auth_minimum_password_length", description: "The smallest number of characters of a password.", value: "8", validValues: "An integer."},
	{name: "server.bolt.enabled", value: "true", validValues: "A boolean"},
	{name: "server.bolt.connection_keep_alive", value: "1m"},
	{name: "server.bolt.connection_keep_alive_for_requests", value: "ALL"},
}

// localRuntimeMemoryPool reports only memory that Go can measure reliably.
// The standalone runtime has no per-database allocator pools, so the heap row
// is process-wide and its database/native-memory fields are intentionally null.
func localRuntimeMemoryPool() []any {
	var stats runtime.MemStats
	runtime.ReadMemStats(&stats)
	return []any{
		"Go heap",
		nil,
		formatRuntimeMemory(stats.HeapInuse),
		strconv.FormatUint(stats.HeapInuse, 10),
		nil,
		nil,
		formatRuntimeMemory(stats.HeapIdle),
		strconv.FormatUint(stats.HeapIdle, 10),
		formatRuntimeMemory(stats.HeapSys),
		strconv.FormatUint(stats.HeapSys, 10),
	}
}

func formatRuntimeMemory(bytes uint64) string {
	const unit = 1024
	if bytes < unit {
		return fmt.Sprintf("%d B", bytes)
	}
	value := float64(bytes)
	units := [...]string{"KiB", "MiB", "GiB", "TiB", "PiB", "EiB"}
	index := -1
	for value >= unit && index < len(units)-1 {
		value /= unit
		index++
	}
	return fmt.Sprintf("%.2f %s", value, units[index])
}

var dbmsDynamicConfig = struct {
	sync.RWMutex
	values map[string]string
}{values: make(map[string]string)}

// dbmsConfigValue returns the active setting value. Dynamic overrides are
// process-local, like Neo4j's dbms.setConfigValue changes, and reset to the
// declared default when the server process restarts.
func dbmsConfigValue(entry *dbmsConfigEntry) string {
	if entry == nil {
		return ""
	}
	if entry.dynamic {
		dbmsDynamicConfig.RLock()
		value, overridden := dbmsDynamicConfig.values[strings.ToLower(entry.name)]
		dbmsDynamicConfig.RUnlock()
		if overridden {
			return value
		}
	}
	return entry.startupValue()
}

func (e *dbmsConfigEntry) startupValue() string {
	if e.startup != "" {
		return e.startup
	}
	return e.value
}

func setDBMSConfigValue(name, value string) error {
	var entry *dbmsConfigEntry
	for index := range dbmsConfigEntries {
		if strings.EqualFold(dbmsConfigEntries[index].name, name) {
			entry = &dbmsConfigEntries[index]
			break
		}
	}
	if entry == nil {
		return fmt.Errorf("unknown configuration setting %q", name)
	}
	if !entry.dynamic {
		return fmt.Errorf("configuration setting %q is not dynamic", entry.name)
	}
	if value == "" {
		dbmsDynamicConfig.Lock()
		delete(dbmsDynamicConfig.values, strings.ToLower(entry.name))
		dbmsDynamicConfig.Unlock()
		return nil
	}
	if entry.nullable && strings.EqualFold(strings.TrimSpace(value), "null") {
		dbmsDynamicConfig.Lock()
		delete(dbmsDynamicConfig.values, strings.ToLower(entry.name))
		dbmsDynamicConfig.Unlock()
		return nil
	}
	valid, message := checkConfigValue(entry.name, value)
	if !valid {
		return fmt.Errorf("%s", message)
	}
	if strings.EqualFold(entry.name, "dbms.cypher.transactions.default_subquery_retry_timeout") {
		duration, err := parseConfigDuration(value)
		if err != nil || duration < 0 {
			return fmt.Errorf("invalid value %q for configuration setting %q", value, entry.name)
		}
	}
	dbmsDynamicConfig.Lock()
	dbmsDynamicConfig.values[strings.ToLower(entry.name)] = value
	dbmsDynamicConfig.Unlock()
	return nil
}

func defaultSubqueryRetryTimeout() time.Duration {
	for index := range dbmsConfigEntries {
		entry := &dbmsConfigEntries[index]
		if strings.EqualFold(entry.name, "dbms.cypher.transactions.default_subquery_retry_timeout") {
			duration, err := parseConfigDuration(dbmsConfigValue(entry))
			if err == nil && duration >= 0 {
				return duration
			}
			break
		}
	}
	return 0
}

func defaultSubqueryBatchStrategy() string {
	for index := range dbmsConfigEntries {
		entry := &dbmsConfigEntries[index]
		if strings.EqualFold(entry.name, "dbms.cypher.transactions.default_subquery_batch_strategy") {
			strategy := strings.ToUpper(strings.TrimSpace(dbmsConfigValue(entry)))
			if strategy == "AUTO" || strategy == "NONE" {
				return strategy
			}
			break
		}
	}
	// DEFAULT currently means no dependency-aware batch scheduling.
	return "NONE"
}

// LockAcquisitionTimeout returns the active timeout for entity write locks, or 0
// if there is none.
func LockAcquisitionTimeout() time.Duration {
	for index := range dbmsConfigEntries {
		entry := &dbmsConfigEntries[index]
		if strings.EqualFold(entry.name, "db.lock.acquisition.timeout") {
			duration, err := parseConfigDuration(dbmsConfigValue(entry))
			if err == nil && duration >= 0 {
				return duration
			}
			break
		}
	}
	return 0
}

func statsGraphCounts(tx *Tx) map[string]any {
	type relationshipCounts struct {
		total  int64
		starts map[string]int64
		ends   map[string]int64
	}
	byType := make(map[string]*relationshipCounts)
	for _, rel := range tx.Rels() {
		counts := byType[rel.Type]
		if counts == nil {
			counts = &relationshipCounts{starts: make(map[string]int64), ends: make(map[string]int64)}
			byType[rel.Type] = counts
		}
		counts.total++
		if start := tx.Node(rel.Start); start != nil {
			for _, label := range start.Labels {
				counts.starts[label]++
			}
		}
		if end := tx.Node(rel.End); end != nil {
			for _, label := range end.Labels {
				counts.ends[label]++
			}
		}
	}
	relationships := []any{map[string]any{"count": int64(tx.RelCount())}}
	labels := tx.Labels()
	for _, typ := range tx.Types() {
		counts := byType[typ]
		if counts == nil || counts.total == 0 {
			continue
		}
		relationships = append(relationships, map[string]any{"relationshipType": typ, "count": counts.total})
		for _, label := range labels {
			if count := counts.starts[label]; count > 0 {
				relationships = append(relationships, map[string]any{
					"relationshipType": typ, "startLabel": label, "count": count,
				})
			}
		}
		for _, label := range labels {
			if count := counts.ends[label]; count > 0 {
				relationships = append(relationships, map[string]any{
					"relationshipType": typ, "endLabel": label, "count": count,
				})
			}
		}
	}
	nodes := []any{map[string]any{"count": int64(tx.NodeCount())}}
	for _, label := range labels {
		nodes = append(nodes, map[string]any{"label": label, "count": int64(len(tx.NodeIDsByLabel(label)))})
	}
	indexes := []any{}
	if raw, ok := tx.ContextValue("__gql.statsIndexRows"); ok {
		if rows, ok := raw.(func() []any); ok {
			indexes = rows()
		}
	} else if raw, ok := tx.ContextValue("__gql.statsIndexes"); ok {
		if values, ok := raw.([]any); ok {
			indexes = values
		}
	}
	constraints := []any{}
	if raw, ok := tx.ContextValue("__gql.statsConstraints"); ok {
		if values, ok := raw.([]any); ok {
			for _, value := range values {
				constraints = append(constraints, statsConstraint(value.(map[string]any)))
			}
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
	if raw, ok := tx.ContextValue("__gql.schemaTokens"); ok {
		if tokens, ok := raw.(map[string]any); ok {
			if values, ok := tokens["propertyKeys"].([]string); ok {
				for _, key := range values {
					keys[key] = struct{}{}
				}
			}
		}
	}
	propertyKeys := make([]string, 0, len(keys))
	for key := range keys {
		propertyKeys = append(propertyKeys, key)
	}
	sort.Strings(propertyKeys)
	return map[string]any{"relationshipTypes": tx.Types(), "propertyKeys": propertyKeys, "labels": tx.Labels()}
}

// statsSection returns the name of a section of statistics as Neo4j writes it.
func statsSection(section any, procedure string) (string, error) {
	text, given := section.(string)
	if !given {
		return "", indexProcedure{name: procedure}.exception(javaNullPointer + "'section' must not be null")
	}
	name := strings.ToUpper(strings.TrimSpace(text))
	if !slices.Contains([]string{"GRAPH COUNTS", "TOKENS", "QUERIES", "META"}, name) {
		return "", unknownStatsSection(text, procedure)
	}
	return name, nil
}

// collectedStatsSection is statsSection for the procedures that take only
// QUERIES.
func collectedStatsSection(section any, procedure string) (string, error) {
	name, err := statsSection(section, procedure)
	switch {
	case err != nil || name == "QUERIES":
		return name, err
	case name == "META":
		return "", unknownStatsSection(name, procedure)
	}
	return "", &IndexError{invalidArgumentsCode, "Section '" + name + "' does not have to be explicitly collected, it can always be directly retrieved.", gqlstatus.New("52N37", procedure)}
}

func unknownStatsSection(name, procedure string) error {
	return &IndexError{invalidArgumentsCode, "Unknown section '" + name + "', known sections are [GRAPH COUNTS, TOKENS, QUERIES]", gqlstatus.New("52N37", procedure)}
}

func dbmsConfigRows(search string) [][]any {
	search = strings.TrimSpace(strings.ToLower(search))
	rows := make([][]any, 0, len(dbmsConfigEntries))
	for _, entry := range dbmsConfigEntries {
		if search != "" && !strings.Contains(strings.ToLower(entry.name), search) {
			continue
		}
		activeValue := dbmsConfigValue(&entry)
		rows = append(rows, []any{entry.name, entry.description, dbmsConfigOutputValue(&entry, activeValue), entry.dynamic, dbmsConfigOutputValue(&entry, entry.value), dbmsConfigOutputValue(&entry, entry.startupValue()), activeValue != entry.value, entry.validValues})
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i][0].(string) < rows[j][0].(string) })
	return rows
}

func dbmsConfigOutputValue(entry *dbmsConfigEntry, value string) any {
	if entry != nil && entry.nullable && strings.TrimSpace(value) == "" {
		return nil
	}
	return value
}

// ConfigurationSettingsResult returns the SHOW SETTINGS table for this
// embedded server. The registry is intentionally the same source used by
// dbms.listConfig so the command and procedure cannot drift in their values.
// When names is non-nil, only exact setting-name matches are returned.
func ConfigurationSettingsResult(names []string) *Result {
	columns := []string{"name", "value", "isDynamic", "defaultValue", "description", "startupValue", "isExplicitlySet", "validValues", "isDeprecated"}
	filterNames := names != nil
	wanted := make(map[string]struct{}, len(names))
	for _, name := range names {
		wanted[name] = struct{}{}
	}
	result := &Result{Columns: columns}
	for _, entry := range dbmsConfigEntries {
		if filterNames {
			if _, ok := wanted[entry.name]; !ok {
				continue
			}
		}
		activeValue := dbmsConfigValue(&entry)
		row := []any{entry.name, dbmsConfigOutputValue(&entry, activeValue), entry.dynamic, dbmsConfigOutputValue(&entry, entry.value), entry.description, dbmsConfigOutputValue(&entry, entry.startupValue()), activeValue != entry.value, entry.validValues, false}
		result.Rows = append(result.Rows, row)
		result.RawRows = append(result.RawRows, row)
	}
	sort.Slice(result.Rows, func(i, j int) bool { return result.Rows[i][0].(string) < result.Rows[j][0].(string) })
	sort.Slice(result.RawRows, func(i, j int) bool { return result.RawRows[i][0].(string) < result.RawRows[j][0].(string) })
	return result
}

func registerBuiltins() {
	procMu.Lock()
	registerBuiltinsLocked()
	procMu.Unlock()
}

// storeUnlocked inserts a procedure into the registry without acquiring the lock; callers
// must already hold procMu. Used during built-in registration to avoid re-entrant locking.
func storeUnlocked(p *Procedure) {
	p.engineOwned = true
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
	registerTransactionBuiltinsLocked()
	registerCDCBuiltinsLocked()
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
