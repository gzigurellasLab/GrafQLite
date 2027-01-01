package queryapi

import (
	"maps"
	"slices"
	"strings"
)

// appendOlderSummary adds the counters and the plan of a statement.
func appendOlderSummary(text []byte, summary map[string]any, counted bool, value appendValue) ([]byte, error) {
	if counted {
		stats, _ := summary["stats"].(map[string]any)
		fields := make([]field, len(counters))
		for i, counter := range counters {
			fields[i] = field{olderCounterName(counter.key), counter.none}
			if changed, given := stats[counter.key]; given {
				fields[i].value = changed
			}
		}
		text = append(appendFields(append(text, `,"stats":`...), fields, '{'), '}')
	}
	var err error
	for _, key := range []string{"plan", "profile"} {
		if operator, ok := summary[key].(map[string]any); ok && err == nil {
			text, err = appendOlderPlan(append(text, `,"plan":{"root":`...), operator, value)
			text = append(text, '}')
		}
	}
	return text, err
}

// olderCounterName returns the name of a counter of Bolt. One has lost a letter
// in Neo4j.
func olderCounterName(key string) string {
	if key == "relationships-deleted" {
		return "relationship_deleted"
	}
	return strings.ReplaceAll(key, "-", "_")
}

// appendOlderPlan adds an operator, whose arguments are among its fields.
func appendOlderPlan(text []byte, operator map[string]any, value appendValue) ([]byte, error) {
	var err error
	arguments, _ := operator["args"].(map[string]any)
	identifiers, _ := operator["identifiers"].([]any)
	children, _ := operator["children"].([]any)
	if text, err = value(append(text, `{"operatorType":`...), operator["operatorType"]); err != nil {
		return text, err
	}
	for _, name := range slices.Sorted(maps.Keys(arguments)) {
		text = append(appendText(append(text, ','), name), ':')
		if text, err = value(text, arguments[name]); err != nil {
			return text, err
		}
	}
	text, _ = appendList(append(text, `,"identifiers":`...), identifiers, value)
	text, err = appendList(append(text, `,"children":`...), children, func(text []byte, child any) ([]byte, error) {
		operator, _ := child.(map[string]any)
		return appendOlderPlan(text, operator, value)
	})
	return append(text, '}'), err
}

// appendOlderNotifications adds the notifications about a statement, each with a
// comma after it.
func appendOlderNotifications(text []byte, statuses any) []byte {
	for status, record := range notificationsIn(statuses) {
		text = appendFields(text, []field{
			{"code", status["neo4j_code"]}, {"severity", record["_severity"]}, {"title", status["title"]}, {"description", status["description"]},
		}, '{')
		text = append(appendPosition(text, record), "},"...)
	}
	return text
}
