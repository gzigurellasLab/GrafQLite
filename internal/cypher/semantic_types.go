package cypher

import (
	"fmt"
	"slices"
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

// checkSignOperand rejects an operand that is known not to be a number. In
// Cypher 5 a plus sign returns temporal values as they are.
func checkSignOperand(scope *semScope, expression UnExpr) error {
	accepted := numberTypes
	switch expression.Op {
	case "-":
	case "+":
		if !scope.isCypher25() {
			accepted = append(append([]string{}, numberTypes...), "DURATION", "DATE", "TIME", "DATETIME")
		}
	default:
		return nil
	}
	actual := inferStaticCypherType(scope, expression.X)
	for _, typ := range accepted {
		if actual == "" || acceptsStaticType(typ, actual) {
			return nil
		}
	}
	return scope.typeMismatch(expression.X, "", numberTypes, actual)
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
	case ParamExpr:
		if scope != nil {
			return parameterType(scope.params[value.Name])
		}
	case VarExpr:
		if scope != nil {
			return variableType(scope.vars[value.Name])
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
		if value.Result == nil {
			return inferStaticCypherType(scope, value.In)
		}
		if elementType := inferStaticCypherType(sub, value.Result); elementType != "" {
			return "LIST<" + elementType + ">"
		}
		return "LIST<ANY>"
	case MapCompExpr, MapExpr, MapProjectionExpr:
		return "MAP"
	case SubqueryExpr:
		switch value.Kind {
		case "exists":
			return "BOOLEAN"
		case "count":
			return "INTEGER"
		case "collect":
			return "LIST<ANY>"
		}
	case CallExpr:
		return inferStaticCallType(scope, value)
	case BinExpr:
		operator := strings.ToUpper(value.Op)
		switch operator {
		case "=", "<>", "!=", "<", "<=", ">", ">=", "IN", "AND", "OR", "XOR", "IS", "IS NOT", "IS NORMALIZED", "IS NOT NORMALIZED", "IS LABELED", "IS NOT LABELED", "STARTS WITH", "ENDS WITH", "CONTAINS", "=~", "IS NULL", "IS NOT NULL",
			"IS BEFORE", "IS NOT BEFORE", "IS AFTER", "IS NOT AFTER", "IS SAME INSTANT", "IS NOT SAME INSTANT", "IS SAME REPRESENTATION", "IS NOT SAME REPRESENTATION":
			return "BOOLEAN"
		}
		return inferOperatorType(scope, operator, inferStaticCypherType(scope, value.L), inferStaticCypherType(scope, value.R))
	case UnExpr:
		switch strings.ToUpper(value.Op) {
		case "NOT":
			return "BOOLEAN"
		case "+", "-":
			if typ := inferStaticCypherType(scope, value.X); typ != "" && typ != "NULL" && typ != typeOfProperty {
				return typ
			}
			if value.Op == "-" {
				return "FLOAT | INTEGER"
			}
		}
	case CaseExpr:
		results := make([]Expr, 0, len(value.Whens)+1)
		for _, branch := range value.Whens {
			results = append(results, branch.Then)
		}
		if value.Else != nil {
			results = append(results, value.Else)
		}
		return inferStaticUnion(scope, results)
	case PropExpr:
		if kind := staticKind(scope, value.Target); kind == "node" || kind == "rel" {
			return typeOfProperty
		}
	case IndexExpr:
		return inferStaticIndexType(inferStaticCypherType(scope, value.Target))
	case ReduceExpr:
		return inferReduceType(scope, value)
	case PatternCompExpr:
		switch value.Pattern.ShortestPath {
		case "shortestPath":
			return "PATH"
		case "allShortestPaths":
			return "LIST<PATH>"
		}
		if sub, err := patternComprehensionScope(scope, value.Pattern); err == nil {
			if typ := inferStaticCypherType(sub, value.Result); typ != "" && typ != "NULL" {
				return "LIST<" + typ + ">"
			}
		}
		return "LIST<ANY>"
	case SliceExpr:
		if typ := inferStaticCypherType(scope, value.Target); isListType(typ) {
			return typ
		}
		return "LIST<ANY>"
	case PredCallExpr, HasLabelExpr, LabeledExpr, TypePredicate, ExistsExpr:
		return "BOOLEAN"
	}
	return ""
}

// parameterType returns the type that Neo4j knows of a parameter before the
// query runs. Of the lists, it only knows
// those of STRINGs. It is unknown for null, a FLOAT, bytes, a vector and a UUID. A map
// can stand for a node or relationship.
func parameterType(value any) string {
	switch value := value.(type) {
	case bool:
		return "BOOLEAN"
	case int64:
		return "INTEGER"
	case string:
		return "STRING"
	case []any:
		if len(value) != 0 && !slices.ContainsFunc(value, isNotText) {
			return "LIST<STRING>"
		}
		return "LIST<ANY>"
	case map[string]any:
		return "MAP | NODE | RELATIONSHIP"
	case DateValue:
		return "DATE"
	case TimeValue, LocalTimeValue:
		return "TIME"
	case DateTimeValue, LocalDateTimeValue:
		return "DATETIME"
	case DurationValue:
		return "DURATION"
	case PointValue:
		return "POINT"
	}
	return ""
}

func isNotText(value any) bool {
	_, isText := value.(string)
	return !isText
}

// parameterTypeName returns the name of the same type in errors.
func parameterTypeName(value any) string {
	switch value.(type) {
	case []any:
		if parameterType(value) == "LIST<STRING>" {
			return "List<String>"
		}
		return "List<T>"
	case map[string]any:
		return "Map, Node or Relationship"
	case TimeValue:
		return "Time"
	case DateTimeValue:
		return "DateTime"
	}
	return labelPredicateValueType(value)
}

// inferStaticUnion returns the types that one of several expressions can have,
// or "" when one of them is null or unknown.
func inferStaticUnion(scope *semScope, expressions []Expr) string {
	var union string
	for i, expression := range expressions {
		typ := inferStaticCypherType(scope, expression)
		switch {
		case typ == "" || typ == "NULL":
			return ""
		case i == 0:
			union = typ
		default:
			union = mergeStaticCypherTypes(union, typ)
		}
	}
	return union
}

// inferStaticIndexType returns the type of an element of a value.
func inferStaticIndexType(target string) string {
	switch {
	case isListType(target):
		return staticElementType(target)
	case target == "NODE", target == "RELATIONSHIP", target == typeOfProperty:
		return typeOfProperty
	}
	return ""
}

// inferStaticCallType returns the type of the result of a function. The result
// of some functions has the type of their argument.
func inferStaticCallType(scope *semScope, call CallExpr) string {
	var argument string
	if len(call.Args) > 0 {
		argument = inferStaticCypherType(scope, call.Args[0])
	}
	switch strings.ToLower(call.Name) {
	case "coalesce":
		return inferStaticUnion(scope, call.Args)
	case "max", "min":
		return argument
	case "collect":
		if argument == "" || argument == "NULL" {
			return "LIST<ANY>"
		}
		return "LIST<" + argument + ">"
	case "head", "last":
		if isListType(argument) {
			return staticElementType(argument)
		}
		return ""
	case pathValue:
		return "PATH"
	case "coll.zip":
		return "LIST<LIST<ANY>>"
	case "tail", "reverse":
		if isListType(argument) || argument == "STRING" {
			return argument
		}
	}
	return staticFunctionReturnType(call.Name)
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
	if typ == "" || typ == "ANY" {
		return ""
	}
	if members := splitStaticCypherTypeUnion(typ); len(members) > 1 {
		for i, member := range members {
			members[i] = normalizeStaticFunctionType(member)
		}
		return strings.Join(members, " | ")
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
	typ := inferStaticCypherType(scope, expression)
	if isListType(typ) {
		return staticElementType(typ)
	}
	return ""
}

// staticElementType returns the type of an element of a list, which is ANY when
// the elements are of types that have nothing in common.
func staticElementType(list string) string {
	element := listElementType(list)
	types := splitStaticCypherTypeUnion(element)
	all := func(accepted ...string) bool {
		return !slices.ContainsFunc(types, func(typ string) bool { return !slices.Contains(accepted, typ) })
	}
	switch {
	case len(types) == 1, all("INTEGER", "FLOAT"), all("NODE", "RELATIONSHIP"):
		return element
	case !slices.ContainsFunc(types, func(typ string) bool { return !isListType(typ) }):
		return "LIST<ANY>"
	}
	return "ANY"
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
			return "LIST<ANY>"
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
		if s == nil {
			return ""
		}
		return s.vars[v.Name].kind
	case PropExpr:
		return ""
	}
	return ""
}

func checkLabelPredicateOperand(s *semScope, e Expr) error {
	if e == nil {
		return nil
	}
	if variable, ok := e.(VarExpr); ok && s.vars[variable.Name].kind == "list" {
		return s.typeMismatch(e, roleOf(e), []string{"NODE", "RELATIONSHIP"}, "LIST<ANY>")
	}
	return checkStaticType(s, e, "NODE", "RELATIONSHIP")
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
