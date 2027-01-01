package cypher

// NumberOperators gives each operator of a plan or of a profile the argument Id.
// As in Neo4j, the operators of the right side come before those of the left.
func NumberOperators(plan map[string]any) {
	next := int64(0)
	var number func(operator map[string]any)
	number = func(operator map[string]any) {
		arguments, _ := operator["args"].(map[string]any)
		if arguments == nil {
			arguments = map[string]any{}
			operator["args"] = arguments
		}
		arguments["Id"] = next
		next++
		children, _ := operator["children"].([]any)
		for index := len(children) - 1; index >= 0; index-- {
			if child, ok := children[index].(map[string]any); ok {
				number(child)
			}
		}
	}
	if plan != nil {
		number(plan)
	}
}
