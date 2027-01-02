package queryapi

import (
	"strconv"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
)

// counters has the names in JSON and in Bolt of what a statement changed.
var counters = []struct {
	name, key string
	none      any
}{
	{"containsUpdates", "contains-updates", false},
	{"nodesCreated", "nodes-created", int64(0)},
	{"nodesDeleted", "nodes-deleted", int64(0)},
	{"propertiesSet", "properties-set", int64(0)},
	{"relationshipsCreated", "relationships-created", int64(0)},
	{"relationshipsDeleted", "relationships-deleted", int64(0)},
	{"labelsAdded", "labels-added", int64(0)},
	{"labelsRemoved", "labels-removed", int64(0)},
	{"indexesAdded", "indexes-added", int64(0)},
	{"indexesRemoved", "indexes-removed", int64(0)},
	{"constraintsAdded", "constraints-added", int64(0)},
	{"constraintsRemoved", "constraints-removed", int64(0)},
	{"containsSystemUpdates", "contains-system-updates", false},
	{"systemUpdates", "system-updates", int64(0)},
}

// appendSummary adds what the server says about a statement after its rows, as
// fields of the answer.
func appendSummary(text []byte, summary map[string]any, work work, value appendValue) ([]byte, error) {
	text = appendNotifications(text, summary["statuses"])
	if work.counters {
		stats, _ := summary["stats"].(map[string]any)
		fields := make([]field, len(counters))
		for i, counter := range counters {
			fields[i] = field{counter.name, counter.none}
			if changed, given := stats[counter.key]; given {
				fields[i].value = changed
			}
		}
		text = appendFields(append(text, `,"counters":`...), fields)
	}
	var err error
	for _, plan := range []struct{ name, key string }{{"queryPlan", "plan"}, {"profiledQueryPlan", "profile"}} {
		if operator, ok := summary[plan.key].(map[string]any); ok && err == nil {
			text = append(text, `,"`+plan.name+`":`...)
			text, err = appendPlan(text, operator, plan.key == "profile", value)
		}
	}
	if kind := textOf(summary["type"]); kind != "" {
		text = append(text, `,"queryType":`...)
		text = appendText(text, kind)
	}
	for _, time := range []struct{ name, key string }{{"resultAvailableAfter", "t_first"}, {"resultConsumedAfter", "t_last"}} {
		milliseconds, _ := summary[time.key].(int64)
		text = append(text, `,"`+time.name+`":`...)
		text = strconv.AppendInt(text, milliseconds, 10)
	}
	return text, err
}

// field is a part of an object with a fixed order.
type field struct {
	name  string
	value any // a simple one
}

func appendFields(text []byte, fields []field) []byte {
	for i, field := range fields {
		text = append(text, "{,"[min(i, 1)])
		text = append(text, `"`+field.name+`":`...)
		text, _ = plain(text, field.value) // simple values have no errors
	}
	return append(text, '}')
}

// appendNotifications adds the notifications among the statuses of a result.
func appendNotifications(text []byte, statuses any) []byte {
	list, _ := statuses.([]any)
	separator := `,"notifications":[`
	for _, item := range list {
		status, _ := item.(map[string]any)
		if textOf(status["neo4j_code"]) == "" {
			continue
		}
		record, _ := status["diagnostic_record"].(map[string]any)
		text = appendFields(append(text, separator...), []field{
			{"code", status["neo4j_code"]}, {"description", status["description"]}, {"severity", record["_severity"]}, {"title", status["title"]},
		})
		if position, ok := record["_position"].(map[string]any); ok {
			text = append(text[:len(text)-1], `,"position":`...)
			text = appendFields(text, []field{{"offset", position["offset"]}, {"line", position["line"]}, {"column", position["column"]}})
			text = append(text, '}')
		}
		text = append(text[:len(text)-1], `,"category":`...)
		text = append(appendText(text, textOf(record["_classification"])), '}')
		separator = ","
	}
	if separator == "," {
		text = append(text, ']')
	}
	return text
}

// appendPlan adds an operator with those below it. Only its arguments have the
// form of the values.
func appendPlan(text []byte, operator map[string]any, measured bool, value appendValue) ([]byte, error) {
	arguments, _ := operator["args"].(map[string]any)
	identifiers, _ := operator["identifiers"].([]any)
	children, _ := operator["children"].([]any)
	text = appendText(append(text, `{"operatorType":`...), textOf(operator["operatorType"]))
	text, err := appendMap(append(text, `,"arguments":`...), arguments, value)
	if err != nil {
		return text, err
	}
	text, _ = appendList(append(text, `,"identifiers":`...), identifiers, plain)
	if measured {
		number := func(key string) int64 { n, _ := operator[key].(int64); return n }
		hits, misses := number("pageCacheHits"), number("pageCacheMisses")
		ratio := 0.0
		if hits+misses != 0 {
			ratio = float64(hits) / float64(hits+misses)
		}
		for _, count := range []struct {
			name  string
			value int64
		}{{"dbHits", number("dbHits")}, {"records", number("rows")}, {"pageCacheHits", hits}, {"pageCacheMisses", misses}} {
			text = append(text, `,"`+count.name+`":`...)
			text = strconv.AppendInt(text, count.value, 10)
		}
		text = append(text, `,"pageCacheHitRatio":`+cypher.FormatFloat(ratio)+`,"hasPageCacheStats":`...)
		text = strconv.AppendBool(text, hits+misses != 0)
	}
	text, err = appendList(append(text, `,"children":`...), children, func(text []byte, child any) ([]byte, error) {
		operator, _ := child.(map[string]any)
		return appendPlan(text, operator, measured, value)
	})
	return append(text, '}'), err
}
