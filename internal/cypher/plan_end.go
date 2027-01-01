package cypher

// endWithoutRows adds the last operators to the plan or the profile of a query
// that returns nothing.
func endWithoutRows(plan map[string]any, q *Query) map[string]any {
	last := q
	for last.NextQuery != nil {
		last = last.NextQuery
	}
	if last.Union != nil || last.UnionLeft != nil || !returnsNoTable(last.Clauses) {
		return plan
	}
	above := func(operator string, args map[string]any, input map[string]any) map[string]any {
		added := map[string]any{
			"operatorType": operator, "args": args, "identifiers": input["identifiers"],
			"estimatedRows": input["estimatedRows"], "children": []any{input},
		}
		if q.Profile {
			added["rows"], added["time"], added["dbHits"] = int64(0), int64(0), int64(0)
			attachPageCacheMetrics(added)
		}
		if estimate := input["estimatedRows"]; estimate != nil {
			args["EstimatedRows"] = estimate
		}
		return added
	}
	args, _ := plan["args"].(map[string]any)
	first := map[string]any{"Details": ""}
	for _, name := range []string{"planner", "planner-impl", "runtime", "runtime-impl", "version"} {
		if value, ok := args[name]; ok {
			first[name] = value
			delete(args, name)
		}
	}
	if _, finish := last.Clauses[len(last.Clauses)-1].(FinishClause); finish {
		if children, _ := plan["children"].([]any); len(children) == 1 {
			input := children[0].(map[string]any)
			plan["operatorType"], plan["identifiers"] = "EmptyResult", input["identifiers"]
			return above("ProduceResults", first, plan)
		}
	}
	return above("ProduceResults", first, above("EmptyResult", map[string]any{}, plan))
}
