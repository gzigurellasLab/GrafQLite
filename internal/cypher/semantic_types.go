package cypher

import (
	"fmt"
	"sort"
	"strings"
	"sync"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

var staticFunctionTypesOnce sync.Once
var staticFunctionTypes map[string]string

func titleCypherType(typ string) string {
	switch typ {
	case "INTEGER":
		return "Integer"
	case "FLOAT":
		return "Float"
	case "BOOLEAN":
		return "Boolean"
	case "MAP":
		return "Map"
	case "STRING":
		return "String"
	case "DURATION":
		return "Duration"
	case "POINT":
		return "Point"
	case "DATE":
		return "Date"
	case "TIME":
		return "Time"
	case "DATETIME":
		return "DateTime"
	case "NODE":
		return "Node"
	case "RELATIONSHIP":
		return "Relationship"
	case "PATH":
		return "Path"
	case "VECTOR":
		return "Vector"
	case "LIST<ANY>":
		return "List<T>"
	}
	if element, ok := strings.CutPrefix(typ, "LIST<"); ok && !hasStaticTypeUnion(typ) {
		return "List<" + titleCypherType(strings.TrimSuffix(element, ">")) + ">"
	}
	return typ
}

// checkSignOperand rejects an operand that is known not to be a number. A plus
// sign returns temporal values as they are.
func checkSignOperand(scope *semScope, expression UnExpr) error {
	sign, typ := expression.Op, inferStaticCypherType(scope, expression.X)
	if entity := map[string]string{"node": "Node", "rel": "Relationship", "path": "Path"}[staticKind(scope, expression.X)]; entity != "" {
		typ = entity
	}
	isList := strings.HasPrefix(typ, "LIST<")
	switch {
	case sign != "+" && sign != "-", !isList && hasStaticTypeUnion(typ):
		return nil
	case isList, typ == "STRING", typ == "BOOLEAN", typ == "MAP", typ == "POINT", typ == "Node", typ == "Relationship", typ == "Path":
	case sign == "-" && (typ == "DURATION" || typ == "DATE" || typ == "TIME" || typ == "DATETIME"):
	default:
		return nil
	}
	return fmt.Errorf("cypher: Type mismatch: expected Float or Integer but was %s", titleCypherType(typ))
}

// inferStaticCypherType returns a deliberately conservative type for expression
// forms whose result type is determined without inspecting graph data or
// parameters. It is used for compile-time contracts such as allReduce's
// accumulator type invariant; unknown expressions remain for runtime checking.
func inferStaticCypherType(scope *semScope, expression Expr) string {
	switch value := expression.(type) {
	case LitExpr:
		switch value.Val.(type) {
		case nil:
			return "NULL"
		case bool:
			return "BOOLEAN"
		case int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64:
			return "INTEGER"
		case float32, float64:
			return "FLOAT"
		case string:
			return "STRING"
		case []any:
			elements := value.Val.([]any)
			expressions := make([]Expr, 0, len(elements))
			for _, element := range elements {
				expressions = append(expressions, LitExpr{Val: element})
			}
			return inferStaticListType(scope, expressions)
		case map[string]any:
			return "MAP"
		}
	case VarExpr:
		if scope != nil {
			variable := scope.vars[value.Name]
			if variable.cypherType != "" {
				return variable.cypherType
			}
			return map[string]string{"node": "NODE", "rel": "RELATIONSHIP", "path": "PATH", "map": "MAP"}[variable.kind]
		}
	case ListExpr:
		if len(value.Elems) == 0 {
			return "LIST<ANY>"
		}
		return inferStaticListType(scope, value.Elems)
	case ListCompExpr:
		sub := cloneSemScope(scope)
		sub.vars[value.Var] = semVar{
			kind:       "value",
			cypherType: inferStaticListElementType(scope, value.In),
		}
		elementType := inferStaticCypherType(sub, value.Result)
		if elementType != "" {
			return "LIST<" + elementType + ">"
		}
	case MapCompExpr, MapExpr, MapProjectionExpr:
		return "MAP"
	case SubqueryExpr:
		switch value.Kind {
		case "exists":
			return "BOOLEAN"
		case "count":
			return "INTEGER"
		}
	case CallExpr:
		return staticFunctionReturnType(value.Name)
	case BinExpr:
		operator := strings.ToUpper(value.Op)
		switch operator {
		case "=", "<>", "!=", "<", "<=", ">", ">=", "IN", "AND", "OR", "XOR", "IS", "IS NOT", "IS NORMALIZED", "IS NOT NORMALIZED", "IS LABELED", "IS NOT LABELED", "STARTS WITH", "ENDS WITH", "CONTAINS", "REGEX":
			return "BOOLEAN"
		}
		left := inferStaticCypherType(scope, value.L)
		right := inferStaticCypherType(scope, value.R)
		switch operator {
		case "+":
			if strings.HasPrefix(left, "LIST<") && strings.HasPrefix(right, "LIST<") && left == right {
				return left
			}
			if left == "STRING" || right == "STRING" {
				if other := strings.Replace(left+right, "STRING", "", 1); other == "" || strings.HasPrefix(other, "LIST<") {
					return "" // the other operand can be a list
				}
				return "STRING"
			}
			fallthrough
		case "-", "*", "/", "%", "^":
			if (left == "INTEGER" || left == "FLOAT") && (right == "INTEGER" || right == "FLOAT") {
				if operator == "^" || left == "FLOAT" || right == "FLOAT" {
					return "FLOAT"
				}
				return "INTEGER"
			}
		}
	case UnExpr:
		switch strings.ToUpper(value.Op) {
		case "NOT":
			return "BOOLEAN"
		case "+", "-":
			return inferStaticCypherType(scope, value.X)
		}
	case CaseExpr:
		var result string
		for _, branch := range value.Whens {
			typ := inferStaticCypherType(scope, branch.Then)
			if typ == "NULL" {
				continue
			}
			if typ == "" {
				return ""
			}
			if result == "" {
				result = typ
			} else {
				result = mergeStaticCypherTypes(result, typ)
			}
		}
		if typ := inferStaticCypherType(scope, value.Else); typ != "" && typ != "NULL" {
			if result == "" {
				result = typ
			} else {
				result = mergeStaticCypherTypes(result, typ)
			}
		} else if value.Else != nil && typ == "" {
			return ""
		}
		return result
	}
	return ""
}

func staticFunctionReturnType(name string) string {
	staticFunctionTypesOnce.Do(func() {
		staticFunctionTypes = staticFunctionReturnTypes(RegisteredFunctionsForCypherVersion("25"))
	})
	return staticFunctionTypes[strings.ToLower(name)]
}

func staticFunctionReturnTypes(functions []FunctionInfo) map[string]string {
	types := make(map[string]string)
	ambiguous := make(map[string]bool)
	for _, function := range functions {
		if !function.IsBuiltIn {
			continue
		}
		key := strings.ToLower(function.Name)
		typ := normalizeStaticFunctionType(function.ReturnDescription)
		if typ == "" {
			ambiguous[key] = true
			continue
		}
		if previous, exists := types[key]; exists && previous != typ {
			ambiguous[key] = true
			continue
		}
		types[key] = typ
	}
	for name := range ambiguous {
		delete(types, name)
	}
	return types
}

func normalizeStaticFunctionType(description string) string {
	typ := strings.ToUpper(strings.Join(strings.Fields(description), " "))
	typ = strings.TrimSuffix(typ, "?")
	typ = strings.TrimSuffix(typ, " NOT NULL")
	if typ == "" || typ == "ANY" || typ == "ANY?" || strings.Contains(typ, "ANY") || strings.Contains(typ, " | ") {
		return ""
	}
	switch typ {
	case "LOCAL TIME", "ZONED TIME":
		return "TIME"
	case "LOCAL DATETIME", "ZONED DATETIME":
		return "DATETIME"
	}
	return typ
}

func inferStaticListElementType(scope *semScope, expression Expr) string {
	listType := inferStaticCypherType(scope, expression)
	if strings.HasPrefix(listType, "LIST<") && strings.HasSuffix(listType, ">") {
		return strings.TrimSuffix(strings.TrimPrefix(listType, "LIST<"), ">")
	}
	return ""
}

func inferStaticListType(scope *semScope, elements []Expr) string {
	var elementType string
	hasNull := false
	for _, element := range elements {
		typ := inferStaticCypherType(scope, element)
		if typ == "NULL" {
			hasNull = true
			continue
		}
		if typ == "" {
			return ""
		}
		if elementType == "" {
			elementType = typ
		} else {
			elementType = mergeStaticCypherTypes(elementType, typ)
		}
	}
	if elementType == "" {
		return "LIST<ANY>"
	}
	if hasNull {
		return "LIST<ANY>"
	}
	return "LIST<" + elementType + ">"
}

func hasStaticTypeUnion(typ string) bool {
	return strings.Contains(typ, " | ")
}

func mergeStaticCypherTypes(left, right string) string {
	if left == right {
		return left
	}
	union := map[string]bool{}
	for _, typ := range append(splitStaticCypherTypeUnion(left), splitStaticCypherTypeUnion(right)...) {
		union[strings.TrimSpace(typ)] = true
	}
	types := make([]string, 0, len(union))
	for typ := range union {
		types = append(types, typ)
	}
	sort.Strings(types)
	return strings.Join(types, " | ")
}

func splitStaticCypherTypeUnion(expression string) []string {
	parts := make([]string, 0, 2)
	depth, start := 0, 0
	for index, char := range expression {
		switch char {
		case '<':
			depth++
		case '>':
			if depth > 0 {
				depth--
			}
		case '|':
			if depth == 0 {
				parts = append(parts, strings.TrimSpace(expression[start:index]))
				start = index + 1
			}
		}
	}
	return append(parts, strings.TrimSpace(expression[start:]))
}

// checkArgTypes rejects calls where a statically-known argument kind is
// incompatible with the function's signature (Neo4j compile-time
// InvalidArgumentType).
func checkArgTypes(s *semScope, c CallExpr) error {
	if len(c.Args) == 0 {
		return nil
	}
	if strings.EqualFold(c.Name, "toString") && s != nil && strings.HasPrefix(s.cypherVersion, "25") {
		if typ := inferStaticCypherType(s, c.Args[0]); strings.HasPrefix(typ, "LIST<") && strings.HasSuffix(typ, ">") {
			elementType := strings.TrimSuffix(strings.TrimPrefix(typ, "LIST<"), ">")
			if elementType != "ANY" && !hasStaticTypeUnion(elementType) {
				return toStringListTypeMismatch(typ)
			}
		}
	}
	if err := checkArgumentTypes(s, c); err != nil {
		return err
	}
	switch kind := staticKind(s, c.Args[0]); c.Name {
	case "length":
		if kind == "node" || kind == "rel" {
			return fmt.Errorf("cypher: length() requires a path or string, not %s", kind)
		}
	case "type":
		if kind != "" && kind != "rel" && kind != "value" {
			return fmt.Errorf("cypher: type() requires a relationship, not %s", kind)
		}
	case "size":
		if kind == "path" || kind == "node" || kind == "rel" || kind == "map" || kind == "scalar" {
			return typeError("size() requires a list or string, not %s", kind)
		}
	case "cardinality":
		if kind == "node" || kind == "rel" || kind == "string" || kind == "scalar" {
			return fmt.Errorf("cypher: cardinality() requires a list, map, or path, not %s", kind)
		}
	}
	return nil
}

// staticKind returns the statically-known graph-element kind of e ("node",
// "rel", "path"), or "" when it cannot be determined.
func staticKind(s *semScope, e Expr) string {
	switch v := e.(type) {
	case VarExpr:
		if sv, ok := s.vars[v.Name]; ok {
			return sv.kind
		}
		return ""
	case PropExpr:
		return ""
	}
	return ""
}

func checkLabelPredicateOperand(s *semScope, e Expr) error {
	if e == nil {
		return nil
	}
	if literal, ok := e.(LitExpr); ok && literal.Val != nil {
		return labelPredicateTypeMismatch(literal.Val, "")
	}
	if variable, ok := e.(VarExpr); ok {
		if value, found := s.vars[variable.Name]; found {
			switch value.kind {
			case "path":
				return fmt.Errorf("cypher: Type mismatch: expected Node or Relationship but was Path")
			case "list":
				return fmt.Errorf("cypher: Type mismatch: expected Node or Relationship but was List<Any>")
			}
		}
	}
	return nil
}

func labelPredicateTypeMismatch(value any, parameter string) error {
	if value == nil {
		return nil
	}
	actual := labelPredicateValueType(value)
	if parameter != "" {
		return fmt.Errorf("cypher: Type mismatch for parameter '%s': expected Node or Relationship but was %s", parameter, actual)
	}
	return fmt.Errorf("cypher: Type mismatch: expected Node or Relationship but was %s", actual)
}

func labelPredicateMismatchForExpr(value any, expression Expr) error {
	if parameter, ok := expression.(ParamExpr); ok {
		return labelPredicateTypeMismatch(value, parameter.Name)
	}
	return labelPredicateTypeMismatch(value, "")
}

func labelPredicateValueType(value any) string {
	switch typed := value.(type) {
	case bool:
		return "Boolean"
	case int64:
		return "Integer"
	case float64:
		return "Float"
	case string:
		return "String"
	case map[string]any:
		return "Map"
	case *graph.Node:
		return "Node"
	case *graph.Relationship:
		return "Relationship"
	case PathValue:
		return "Path"
	case DateValue:
		return "Date"
	case DateTimeValue:
		return "ZonedDateTime"
	case LocalDateTimeValue:
		return "LocalDateTime"
	case TimeValue:
		return "ZonedTime"
	case LocalTimeValue:
		return "LocalTime"
	case DurationValue:
		return "Duration"
	case PointValue:
		return "Point"
	case UUIDValue:
		return "UUID"
	case graph.Vector:
		return "Vector"
	case []any:
		if len(typed) == 0 {
			return "List<Any>"
		}
		first := labelPredicateValueType(typed[0])
		if first == "Any" {
			return "List<Any>"
		}
		for _, item := range typed[1:] {
			if labelPredicateValueType(item) != first {
				return "List<Any>"
			}
		}
		return "List<" + first + ">"
	}
	return "Any"
}

// inferredKind computes the static type of a projection expression for
// variable-rebinding checks (e.g. a list cannot later be used as a node).
func inferredKind(s *semScope, e Expr) string {
	switch v := e.(type) {
	case VarExpr:
		if sv, ok := s.vars[v.Name]; ok {
			return sv.kind
		}
		return "value"
	case ListExpr:
		return "list"
	case MapExpr:
		return "map"
	case MapProjectionExpr:
		return "map"
	case LitExpr:
		switch v.Val.(type) {
		case nil:
			return "null" // null is compatible with any element type
		default:
			return "scalar" // bool/int/float/string literals cannot be nodes or rels
		}
	}
	return "value"
}

// containsStr reports whether s is present in xs.
func containsStr(xs []string, s string) bool {
	for _, x := range xs {
		if x == s {
			return true
		}
	}
	return false
}

// callOutputs lists the default output columns of a built-in procedure.
func callOutputs(proc string) []string {
	switch proc {
	case "db.labels":
		return []string{"label"}
	case "db.relationshipTypes":
		return []string{"relationshipType"}
	case "db.propertyKeys":
		return []string{"propertyKey"}
	}
	return nil
}

func cloneVars(m map[string]semVar) map[string]semVar {
	out := make(map[string]semVar, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}
