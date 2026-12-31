package cypher

import (
	"fmt"
	"slices"
	"strings"
)

// checkIndexTypes rejects an index on a value that has no elements, and an
// index of a type that the value does not have.
func checkIndexTypes(s *semScope, expression IndexExpr) error {
	target, index := inferStaticCypherType(s, expression.Target), inferStaticCypherType(s, expression.Index)
	if target == "NULL" {
		return nil
	}
	_, isParameter := expression.Target.(ParamExpr)
	_, byParameter := expression.Index.(ParamExpr)
	if isParameter && index == "STRING" && !byParameter {
		return checkStaticType(s, expression.Target, propertyOwners...)
	}
	if _, nested := expression.Target.(IndexExpr); nested && target == typeOfProperty {
		target = "" // n['a']['b'] is valid in Neo4j, but not n.a['b']
	}
	if target == "" {
		return nil
	}
	isList, isMap := acceptsStaticType("LIST<ANY>", target), acceptsStaticType("MAP", target)
	switch {
	case isList && acceptsStaticType("INTEGER", index), isMap && acceptsStaticType("STRING", index):
		return nil
	case isList && !isMap:
		return s.indexMismatch(expression.Index, "list index", "INTEGER", index)
	case isMap && !isList:
		role := "map key"
		if target != "MAP" && !isParameter {
			role = "node or relationship property key"
		}
		return s.indexMismatch(expression.Index, role, "STRING", index)
	case index == "STRING" && slices.Contains([]string{"DATE", "TIME", "DATETIME", "DURATION"}, target):
		return nil // the component of a temporal value, as in Neo4j 5.26
	}
	accepted := []string{"LIST<ANY>"}
	switch maps := []string{"MAP", "NODE", "RELATIONSHIP"}; {
	case index == "STRING", byParameter && !isParameter:
		accepted = maps
	case byParameter && index != "INTEGER":
		accepted = append(maps, accepted...)
	}
	return s.typeMismatch(expression.Target, roleOf(expression.Target), accepted, target)
}

// checkReduceTypes rejects a reduce() whose expression has another type than
// its accumulator. The scope inside has the variables of the reduce(), and the
// error calls its expression by the given name.
func checkReduceTypes(s, inside *semScope, reduce ReduceExpr, name string) error {
	accumulator, expression := inferStaticCypherType(s, reduce.Init), inferStaticCypherType(inside, reduce.Body)
	compatible := slices.ContainsFunc(possibleTypes(accumulator), func(initial string) bool {
		return slices.ContainsFunc(possibleTypes(expression), func(typ string) bool {
			switch {
			case name == "reduction" && initial == "INTEGER" && typ == "FLOAT":
				return false // only allReduce() is strict here
			case typ == initial, slices.Contains(numberTypes, initial) && slices.Contains(numberTypes, typ):
				return true
			case isListType(initial):
				return typ == "BOOLEAN" || acceptsStaticType(initial, typ)
			case initial == "NODE", initial == "RELATIONSHIP":
				return typ == "MAP"
			}
			return false
		})
	})
	if compatible {
		return nil
	}
	initial := s.actualType(accumulator, false)
	if list, ok := reduce.Init.(ListExpr); ok && len(list.Elems) == 0 {
		initial = "List<T>"
	}
	message := fmt.Sprintf("Type mismatch: accumulator is %s but %s has type %s", initial, name, s.actualType(expression, false))
	return s.wrongType(reduce.Body, "accumulator", message, []string{accumulator}, expression)
}

// inferReduceType returns the type of a reduce(), which is known when its
// expression keeps the type of the accumulator.
func inferReduceType(scope *semScope, reduce ReduceExpr) string {
	initial := inferStaticCypherType(scope, reduce.Init)
	if initial == "" || initial == "NULL" {
		return ""
	}
	body := inferStaticCypherType(reduceScope(scope, reduce), reduce.Body)
	switch {
	case body == initial:
		return initial
	case !slices.ContainsFunc(splitStaticCypherTypeUnion(initial+" | "+body), func(typ string) bool { return !slices.Contains(numberTypes, typ) }):
		return "FLOAT | INTEGER"
	case isListType(initial) && isListType(body) && !strings.Contains(body, " | "):
		return "LIST<ANY>"
	}
	return ""
}

func reduceScope(scope *semScope, reduce ReduceExpr) *semScope {
	sub := cloneSemScope(scope)
	accumulator := inferStaticCypherType(scope, reduce.Init)
	switch {
	case accumulator == "NULL":
		accumulator = ""
	case isListType(accumulator):
		accumulator = "LIST<ANY>" // the elements can change with each step
	}
	sub.vars[reduce.AccVar] = semVar{kind: "value", cypherType: accumulator}
	sub.vars[reduce.ListVar] = semVar{kind: "value", cypherType: inferStaticListElementType(scope, reduce.List)}
	return sub
}
