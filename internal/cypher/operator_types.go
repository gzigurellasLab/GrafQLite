package cypher

import (
	"fmt"
	"slices"
	"strings"
)

var (
	numberTypes   = []string{"FLOAT", "INTEGER"}
	temporalTypes = []string{"DATE", "TIME", "DATETIME"}
	propertyTypes = []string{"FLOAT", "INTEGER", "STRING", "DURATION", "DATE", "TIME", "DATETIME", "LIST<ANY>", "BOOLEAN", "POINT", "VECTOR"}
	allTypes      = append(slices.Clone(propertyTypes), "MAP", "NODE", "RELATIONSHIP", "PATH", "UUID")
)

func isListType(typ string) bool { return strings.HasPrefix(typ, "LIST<") }

func listElementType(typ string) string {
	return strings.TrimSuffix(strings.TrimPrefix(typ, "LIST<"), ">")
}

// operatorResultType returns the type of an operation on two values of a known
// type, or "" when the operator does not accept them.
func operatorResultType(operator, left, right string) string {
	numbers := slices.Contains(numberTypes, left) && slices.Contains(numberTypes, right)
	switch {
	case numbers && operator == "^":
		return "FLOAT"
	case numbers && strings.Contains("+-*/%", operator):
		if left == "INTEGER" && right == "INTEGER" {
			return "INTEGER"
		}
		return "FLOAT"
	}
	switch operator {
	case "+", "||":
		if isListType(left) || isListType(right) {
			if operator == "||" && !(isListType(left) && isListType(right)) {
				return ""
			}
			return concatenatedListType(left, right)
		}
		// Neo4j 2026 adds a string to any value that is not a map or part of
		// the graph; 5.26 only to a number.
		textual := func(typ string) bool {
			return typ == "STRING" || operator == "+" && slices.Contains(propertyTypes, typ)
		}
		switch {
		case (left == "STRING" || right == "STRING") && textual(left) && textual(right):
			return "STRING"
		case operator == "||":
			return ""
		case left == "DURATION" && (right == "DURATION" || slices.Contains(temporalTypes, right)):
			return right
		case right == "DURATION" && slices.Contains(temporalTypes, left):
			return left
		}
	case "-":
		if right == "DURATION" && (left == "DURATION" || slices.Contains(temporalTypes, left)) {
			return left
		}
	case "*":
		if left == "DURATION" && slices.Contains(numberTypes, right) || right == "DURATION" && slices.Contains(numberTypes, left) {
			return "DURATION"
		}
	case "/":
		if left == "DURATION" && slices.Contains(numberTypes, right) {
			return "DURATION"
		}
	}
	return ""
}

func concatenatedListType(left, right string) string {
	if isListType(left) {
		left = listElementType(left)
	}
	if isListType(right) {
		right = listElementType(right)
	}
	if left == right {
		return "LIST<" + left + ">"
	}
	return "LIST<ANY>"
}

// possibleTypes returns the types that a value of an inferred type can have.
func possibleTypes(typ string) []string {
	var types []string
	for _, member := range splitStaticCypherTypeUnion(typ) {
		switch member {
		case "", "ANY", "NULL":
			return allTypes
		case typeOfProperty:
			types = append(types, propertyTypes...)
		default:
			types = append(types, member)
		}
	}
	return types
}

// inferOperatorType returns the union of the types that an operation can have,
// or "" when no combination of the types of its operands is accepted.
func inferOperatorType(scope *semScope, operator, left, right string) string {
	var results []string
	for _, l := range possibleTypes(left) {
		for _, r := range possibleTypes(right) {
			typ := operatorResultType(operator, l, r)
			if operator == "+" && l == "MAP" && r == "MAP" && scope.isCypher25() {
				typ = "MAP"
			}
			if typ != "" && !slices.Contains(results, typ) {
				results = append(results, typ)
			}
		}
	}
	slices.Sort(results)
	return strings.Join(results, " | ")
}

func (s *semScope) isCypher25() bool {
	return s != nil && strings.HasPrefix(s.cypherVersion, "25")
}

func isArithmetic(operator string) bool {
	switch operator {
	case "+", "-", "*", "/", "%", "^", "||":
		return true
	}
	return false
}

// checkArithmetic checks an operation and returns the type of its result. A
// long chain of operations is a deep tree, so each type is inferred only once.
func checkArithmetic(s *semScope, expression BinExpr) (string, error) {
	var types [2]string
	for i, operand := range []Expr{expression.L, expression.R} {
		if nested, ok := operand.(BinExpr); ok && isArithmetic(nested.Op) {
			typ, err := checkArithmetic(s, nested)
			if err != nil {
				return "", err
			}
			types[i] = typ
			continue
		}
		if err := checkExpr(s, operand); err != nil {
			return "", err
		}
		types[i] = inferStaticCypherType(s, operand)
	}
	operator, left, right := expression.Op, types[0], types[1]
	if result := inferOperatorType(s, operator, left, right); result != "" {
		return result, nil
	}
	if inferOperatorType(s, operator, left, "") == "" {
		return "", staticTypeMismatch(acceptedOperandTypes(func(typ string) bool {
			return inferOperatorType(s, operator, typ, "") != ""
		}), left)
	}
	return "", staticTypeMismatch(acceptedOperandTypes(func(typ string) bool {
		return inferOperatorType(s, operator, left, typ) != ""
	}), right)
}

func acceptedOperandTypes(accepted func(string) bool) []string {
	var types []string
	for _, typ := range allTypes {
		if accepted(typ) {
			types = append(types, typ)
		}
	}
	return types
}

func staticTypeMismatch(accepted []string, actual string) error {
	return syntaxError(fmt.Errorf("cypher: Type mismatch: expected %s but was %s", joinedTypeNames(accepted), staticTypeNames(actual)))
}

func staticTypeNames(typ string) string {
	return joinedTypeNames(splitStaticCypherTypeUnion(typ))
}

func joinedTypeNames(types []string) string {
	names := make([]string, len(types))
	for i, typ := range types {
		names[i] = titleCypherType(typ)
	}
	if len(names) == 1 {
		return names[0]
	}
	last := len(names) - 1
	return strings.Join(names[:last], ", ") + " or " + names[last]
}
