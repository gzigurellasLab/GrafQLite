package grafqlite

import "time"

// Plan is an operator of the plan of a query that begins with EXPLAIN or
// PROFILE. The result of the query comes from the first one.
type Plan struct {
	Operator      string // such as "NodeByLabelScan"
	Details       string // such as "n:Person"
	Identifiers   []string
	EstimatedRows float64
	Arguments     map[string]any // what else Neo4j shows, such as "runtime"
	Children      []*Plan        // the operators that this one gets its rows from

	// The measurements of PROFILE.
	Profiled     bool
	Rows, DBHits int64
	Time         time.Duration
}

func planOf(operator map[string]any) *Plan {
	if operator == nil {
		return nil
	}
	out := &Plan{Arguments: map[string]any{}}
	out.Operator, _ = operator["operatorType"].(string)
	out.EstimatedRows, _ = operator["estimatedRows"].(float64)
	out.Rows, out.Profiled = operator["rows"].(int64)
	out.DBHits, _ = operator["dbHits"].(int64)
	microseconds, _ := operator["time"].(int64)
	out.Time = time.Duration(microseconds) * time.Microsecond
	identifiers, _ := operator["identifiers"].([]any)
	for _, name := range identifiers {
		if name, ok := name.(string); ok {
			out.Identifiers = append(out.Identifiers, name)
		}
	}
	arguments, _ := operator["args"].(map[string]any)
	for name, value := range arguments {
		switch name {
		case "Details":
			out.Details, _ = value.(string)
		case "EstimatedRows": // the same as above
		default:
			out.Arguments[name] = fromEngine(value)
		}
	}
	children, _ := operator["children"].([]any)
	for _, child := range children {
		if child, ok := child.(map[string]any); ok {
			out.Children = append(out.Children, planOf(child))
		}
	}
	return out
}
