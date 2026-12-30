package cypher

import (
	"fmt"
	"slices"
	"strings"
	"sync"
)

// typeOfProperty is the type of a property of a node or a relationship: all
// types that can be stored, but no map, node, relationship or path.
const typeOfProperty = "PROPERTY"

// functionArgumentTypes returns the types that each argument of the built-in
// functions accepts, by the lower-case name of the function. Overloads of a
// function are taken together.
var functionArgumentTypes = sync.OnceValue(func() map[string][][]string {
	types := map[string][][]string{}
	for _, version := range []string{"5", "25"} {
		for _, function := range RegisteredFunctionsForCypherVersion(version) {
			name := strings.ToLower(function.Name)
			for i, argument := range function.ArgumentDescription {
				description, _ := argument.(map[string]any)
				accepted, _ := description["type"].(string)
				if strings.HasPrefix(accepted, "[") {
					accepted = "ANY" // one of several keywords
				}
				if i == len(types[name]) {
					types[name] = append(types[name], nil)
				}
				for _, typ := range splitStaticCypherTypeUnion(accepted) {
					switch typ {
					case "LOCAL TIME", "ZONED TIME":
						typ = "TIME"
					case "LOCAL DATETIME", "ZONED DATETIME":
						typ = "DATETIME"
					}
					if !slices.Contains(types[name][i], typ) {
						types[name][i] = append(types[name][i], typ)
					}
				}
			}
		}
	}
	// Neo4j accepts more than these functions document.
	types["point.distance"] = nil
	types["point.withinbbox"] = nil
	types["tointeger"] = [][]string{{"BOOLEAN", "STRING", "INTEGER", "FLOAT", "LIST<ANY>"}}
	types["trim"] = [][]string{{"STRING"}, {"STRING"}, {"STRING"}}
	types["tostring"] = [][]string{{"BOOLEAN", "FLOAT", "INTEGER", "POINT", "STRING", "DURATION", "DATE", "TIME", "DATETIME"}}
	return types
})

// checkArgumentTypes rejects a call with an argument whose type is known before
// the query runs, and which the function does not accept.
func checkArgumentTypes(s *semScope, call CallExpr) error {
	types := functionArgumentTypes()[strings.ToLower(call.Name)]
	if strings.EqualFold(call.Name, "toString") && strings.HasPrefix(s.cypherVersion, "25") {
		return nil
	}
	for i, argument := range call.Args {
		if i == len(types) {
			break
		}
		if err := checkStaticType(s, argument, types[i]...); err != nil {
			return err
		}
	}
	if point, ok := call.Args[0].(MapExpr); ok && strings.EqualFold(call.Name, "point") {
		return checkPointKeys(point)
	}
	return nil
}

// checkPointKeys rejects a literal map without the coordinates of a point.
func checkPointKeys(point MapExpr) error {
	has := func(key string) bool { return slices.Contains(point.Keys, key) }
	if has("x") && has("y") || has("latitude") && has("longitude") {
		return nil
	}
	return syntaxError(fmt.Errorf("cypher: A map with keys '%s' is not describing a valid point: it must contain either 'x' and 'y' or 'latitude' and 'longitude'", strings.Join(point.Keys, "', '")))
}

// checkStaticType rejects an expression with a known type that is not accepted.
func checkStaticType(s *semScope, expression Expr, accepted ...string) error {
	actual := inferStaticCypherType(s, expression)
	if property, ok := expression.(PropExpr); ok && actual == "" {
		if kind := staticKind(s, property.Target); kind == "node" || kind == "rel" {
			actual = typeOfProperty
		}
	}
	if actual == "" || slices.ContainsFunc(accepted, func(typ string) bool { return acceptsStaticType(typ, actual) }) {
		return nil
	}
	expected := titleCypherType(accepted[0])
	for i, typ := range accepted[1:] {
		separator := ", "
		if i == len(accepted)-2 {
			separator = " or "
		}
		expected += separator + titleCypherType(typ)
	}
	if actual == typeOfProperty {
		actual = "a stored property"
	}
	return syntaxError(fmt.Errorf("cypher: Type mismatch: expected %s but was %s", expected, titleCypherType(actual)))
}

func acceptsStaticType(accepted, actual string) bool {
	switch {
	case accepted == "ANY", actual == "ANY", actual == "NULL", accepted == actual, hasStaticTypeUnion(actual) && !strings.HasPrefix(actual, "LIST<"):
		return true
	case accepted == "FLOAT":
		return actual == "INTEGER" || actual == typeOfProperty
	case accepted == "MAP":
		return actual == "NODE" || actual == "RELATIONSHIP"
	case actual == typeOfProperty:
		return accepted != "NODE" && accepted != "RELATIONSHIP" && accepted != "PATH"
	}
	list, isList := strings.CutPrefix(accepted, "LIST<")
	element, actualList := strings.CutPrefix(actual, "LIST<")
	if !isList || !actualList {
		return false
	}
	element = strings.TrimSuffix(element, ">")
	return slices.ContainsFunc(splitStaticCypherTypeUnion(strings.TrimSuffix(list, ">")), func(typ string) bool {
		return acceptsStaticType(typ, element)
	})
}

// checkBoolean rejects an expression that is known not to be a boolean.
func checkBoolean(s *semScope, expression Expr) error {
	if expression == nil {
		return nil
	}
	if strings.HasPrefix(inferStaticCypherType(s, expression), "LIST<") {
		return syntaxError(fmt.Errorf("cypher: Coercion of list to boolean is not allowed. Please use `NOT isEmpty(...)` instead."))
	}
	return checkStaticType(s, expression, "BOOLEAN")
}
