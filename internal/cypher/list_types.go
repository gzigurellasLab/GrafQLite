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
	if _, nested := expression.Target.(IndexExpr); nested && target == typeOfProperty {
		target = "" // n['a']['b'] is valid in Neo4j, but not n.a['b']
	}
	isList, isMap := acceptsStaticType("LIST<ANY>", target), acceptsStaticType("MAP", target)
	switch {
	case isList && acceptsStaticType("INTEGER", index), isMap && acceptsStaticType("STRING", index):
		return nil
	case isList && !isMap:
		return syntaxError(fmt.Errorf("cypher: Type mismatch: list index must be given as Integer, but was %s", staticTypeNames(index)))
	case isMap && !isList:
		return syntaxError(fmt.Errorf("cypher: Type mismatch: property key must be given as String, but was %s", staticTypeNames(index)))
	case index == "STRING" && slices.Contains([]string{"DATE", "TIME", "DATETIME", "DURATION"}, target):
		return nil // the component of a temporal value, as in Neo4j 5.26
	}
	return staticTypeMismatch([]string{"MAP", "NODE", "RELATIONSHIP", "LIST<ANY>"}, target)
}

// checkReduceTypes rejects a reduce() whose expression has another type than
// its accumulator.
func checkReduceTypes(accumulator, expression string) error {
	compatible := slices.ContainsFunc(possibleTypes(accumulator), func(initial string) bool {
		return slices.ContainsFunc(possibleTypes(expression), func(typ string) bool {
			switch {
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
	return syntaxError(fmt.Errorf("cypher: Type mismatch: accumulator is %s but expression has type %s", staticTypeNames(accumulator), staticTypeNames(expression)))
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
