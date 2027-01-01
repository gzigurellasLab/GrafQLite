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
				if strings.HasPrefix(accepted, "[") || accepted == "IDENTIFIER" {
					accepted = "ANY" // the parser checks keywords and names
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
	types["isempty"] = [][]string{{"MAP", "NODE", "RELATIONSHIP", "STRING", "LIST<ANY>"}}
	types["point"] = [][]string{{"MAP", "NODE", "RELATIONSHIP"}}
	types["point.withinbbox"] = nil
	types["tointeger"] = [][]string{{"BOOLEAN", "STRING", "INTEGER", "FLOAT", "LIST<ANY>"}}
	types["trim"] = [][]string{{"STRING"}, {"STRING"}, {"STRING"}}
	types["tostring"] = [][]string{{"BOOLEAN", "FLOAT", "INTEGER", "POINT", "STRING", "DURATION", "DATE", "TIME", "DATETIME"}}
	return types
})

// functionNames returns the names of the built-in functions as Neo4j writes
// them, by their names in lower case.
var functionNames = sync.OnceValue(func() map[string]string {
	names := map[string]string{}
	for _, version := range []string{"5", "25"} {
		for _, function := range RegisteredFunctionsForCypherVersion(version) {
			names[strings.ToLower(function.Name)] = function.Name
		}
	}
	return names
})

// checkArgumentTypes rejects a call with an argument whose type is known before
// the query runs, and which the function does not accept.
func checkArgumentTypes(s *semScope, call CallExpr) error {
	types := functionArgumentTypes()[strings.ToLower(call.Name)]
	if s.isCypher25() && (strings.EqualFold(call.Name, "toString") || strings.EqualFold(call.Name, "reverse")) {
		return nil
	}
	for i, argument := range call.Args {
		if i >= len(types) {
			if !strings.EqualFold(call.Name, "coll.zip") {
				break
			}
			i = len(types) - 1 // takes any number of lists
		}
		role := fmt.Sprintf("argument at index %d of function %s()", i, functionNames()[strings.ToLower(call.Name)])
		switch strings.ToLower(call.Name) {
		case "head", "last", "tail", "reverse":
			role = "" // Neo4j takes these for operators
		case "date", "time", "localtime", "datetime", "localdatetime", "duration",
			"date.truncate", "time.truncate", "localtime.truncate", "datetime.truncate", "localdatetime.truncate":
			role = roleOf(argument)
		case "trim":
			if len(call.Args) == 1 {
				role = "argument at index 1 of function trim()"
			}
		}
		if err := checkRole(s, argument, role, types[i]...); err != nil {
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
	if has("x") && has("y") || has("latitude") && has("longitude") || slices.ContainsFunc(point.Keys, isPointCRS) {
		return nil
	}
	keys := make([]string, len(point.Keys))
	for i, key := range point.Keys {
		keys[i] = "'" + key + "'"
	}
	return &placedError{about: point, fromStart: true, code: "42I16", args: []any{listOfColumns(keys, "")},
		message: fmt.Sprintf("A map with keys %s is not describing a valid point, a point is described either by using cartesian coordinates e.g. {x: 2.3, y: 4.5, crs: 'cartesian'} "+
			"or using geographic coordinates e.g. {latitude: 12.78, longitude: 56.7, crs: 'WGS-84'}.", strings.Join(keys, ", "))}
}

// checkStaticType rejects an expression with a known type that is not accepted.
func checkStaticType(s *semScope, expression Expr, accepted ...string) error {
	return checkRole(s, expression, roleOf(expression), accepted...)
}

func checkRole(s *semScope, expression Expr, role string, accepted ...string) error {
	actual := inferStaticCypherType(s, expression)
	if actual == "" || slices.ContainsFunc(accepted, func(typ string) bool { return acceptsStaticType(typ, actual) }) {
		return nil
	}
	return s.typeMismatch(expression, role, accepted, actual)
}

// acceptsStaticType reports whether a value of the actual type, or of one of
// its types when it is a union, can stand where a type is expected.
func acceptsStaticType(accepted, actual string) bool {
	return slices.ContainsFunc(possibleTypes(actual), func(typ string) bool {
		switch {
		case accepted == "ANY", typ == accepted:
			return true
		case accepted == "FLOAT":
			return typ == "INTEGER"
		case accepted == "MAP":
			return typ == "NODE" || typ == "RELATIONSHIP"
		case !isListType(accepted) || !isListType(typ):
			return false
		}
		return slices.ContainsFunc(splitStaticCypherTypeUnion(listElementType(accepted)), func(element string) bool {
			return acceptsStaticType(element, listElementType(typ))
		})
	})
}

// checkBoolean rejects an expression that is known not to be a boolean.
func checkBoolean(s *semScope, expression Expr) error {
	return checkBooleanRole(s, expression, roleOf(expression))
}

func checkBooleanRole(s *semScope, expression Expr, role string) error {
	if expression == nil {
		return nil
	}
	types := splitStaticCypherTypeUnion(inferStaticCypherType(s, expression))
	if _, ok := expression.(ParamExpr); ok && slices.ContainsFunc(types, isListType) {
		return nil // true if it has elements
	}
	if slices.ContainsFunc(types, isListType) {
		if slices.ContainsFunc(types, func(typ string) bool { return !isListType(typ) }) {
			return nil
		}
		return &placedError{
			place: place{offset: -1}, about: expression, code: "22N37", args: []any{"LIST", "BOOLEAN"},
			message: "Coercion of list to boolean is not allowed. Please use `NOT isEmpty(...)` instead.",
		}
	}
	return checkRole(s, expression, role, "BOOLEAN")
}
