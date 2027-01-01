package cypher

import (
	"fmt"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
)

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
	registerDebuggerBuiltinsLocked()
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
