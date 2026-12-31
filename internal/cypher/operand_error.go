package cypher

import (
	"fmt"
	"math"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

var errDivisionByZero error = &describedError{&ArithmeticError{"/ by zero"}, gqlstatus.New("22012").Because("22N28", "/ by zero")}

// integerOverflow is the error for a result that does not fit an INTEGER.
func integerOverflow(a int64, operator string, b int64) error {
	calculation := fmt.Sprintf("%d %s %d", a, operator, b)
	return &describedError{&ArithmeticError{"long overflow"}, gqlstatus.New("22003", calculation).Because("22N28", operator)}
}

// wrongValueType is the error for a value that is not of an expected type.
func wrongValueType(value any, expected, format string, args ...any) error {
	return describeError(typeError(format, args...), "22G03", "22N01", literalText(value), expected, valueTypeName(value))
}

// literalText writes a value as the causes of errors show it.
func literalText(value any) string {
	switch value := value.(type) {
	case string:
		return "'" + value + "'"
	case []any, map[string]any:
		return ValueText(value)
	case graph.Vector:
		return vectorText(value)
	}
	return OptionValueText(value)
}

func notPredicate(value any) error {
	return wrongValueType(value, "BOOLEAN", "Don't know how to treat that as a predicate: %s", ValueText(value))
}

func notMap(value any) error {
	return wrongValueType(value, "MAP", "Type mismatch: expected a map but was %s", ValueText(value))
}

// wrongOperands is the error for values that an operator cannot calculate with.
// The cause names the first value that does not fit. Neo4j always names the
// second one, also if it fits.
func wrongOperands(operator string, a, b any) error {
	const numbers, amounts = "FLOAT or INTEGER", "FLOAT, INTEGER or DURATION"
	_, isLeftNumber := toFloat(a)
	_, isLeftDuration := a.(DurationValue)
	left, right, format := numbers, numbers, ""
	fits := isLeftNumber
	switch operator {
	case "+":
		left, right, fits, format = "", addable(a), true, "Cannot add `%s` and `%s`"
	case "||":
		left, format = "STRING or LIST", "Cannot concatenate `%s` and `%s`"
		_, isText := a.(string)
		_, isList := a.([]any)
		right, fits = "LIST", isText || isList
		if isText {
			right = "STRING"
		}
	case "-":
		left, fits, format = amounts, isLeftNumber || isLeftDuration || temporalTime(a) != nil, "Cannot subtract `%[2]s` from `%[1]s`"
		if !isLeftNumber {
			right = "DURATION"
		}
	case "*":
		left, fits, format = amounts, isLeftNumber || isLeftDuration, "Cannot multiply `%s` and `%s`"
		if isLeftNumber {
			right = amounts
		}
	case "/":
		left, fits, format = amounts, isLeftNumber || isLeftDuration, "Cannot divide `%s` by `%s`"
	case "%":
		format = "Cannot calculate modulus of `%s` and `%s`"
	case "^":
		format = "Cannot raise `%s` to the power of `%s`"
	}
	wrong, expected := a, left
	if fits {
		wrong, expected = b, right
	}
	return wrongValueType(wrong, expected, format, classOf(a), classOf(b))
}

// addable names the types that can be added to a value.
func addable(value any) string {
	switch value.(type) {
	case int64, float64:
		return "FLOAT, INTEGER, STRING or LIST"
	case map[string]any:
		return "MAP or LIST"
	case *graph.Node, *graph.Relationship:
		return "LIST"
	case DurationValue:
		return "STRING, DURATION, DATE, ZONED TIME, LOCAL TIME, ZONED DATETIME, LOCAL DATETIME or LIST"
	}
	if temporalTime(value) != nil {
		return "STRING, DURATION or LIST"
	}
	return "STRING or LIST"
}

// classOf is the name that errors of operators give the type of a value.
func classOf(value any) string {
	switch value := value.(type) {
	case nil:
		return "NO_VALUE"
	case string:
		return "String"
	case bool:
		return "Boolean"
	case int64:
		return "Long"
	case float64:
		return "Double"
	case []any:
		return "List"
	case map[string]any:
		return "Map"
	case PathValue:
		return "Path"
	case PointValue:
		return "Point"
	case *graph.Node:
		return "Node"
	case *graph.Relationship:
		return "Relationship"
	case graph.Vector:
		coordinates := strings.ToLower(typeOfValue(value).coordinateType)
		return strings.ToUpper(coordinates[:1]) + coordinates[1:] + "Vector"
	case DateValue:
		return "Date"
	case DateTimeValue:
		return "DateTime"
	case LocalDateTimeValue:
		return "LocalDateTime"
	case TimeValue:
		return "Time"
	case LocalTimeValue:
		return "LocalTime"
	case DurationValue:
		return "Duration"
	}
	return strings.TrimSuffix(valueTypeName(value), " NOT NULL")
}

// sliceBound reads the bound of a slice. A FLOAT loses its decimal places.
func sliceBound(value any) (int, error) {
	switch value := value.(type) {
	case int64:
		return int(value), nil
	case float64:
		switch {
		case math.IsNaN(value):
			return 0, nil
		case value >= math.MaxInt64:
			return math.MaxInt64, nil
		case value <= math.MinInt64:
			return math.MinInt64, nil
		}
		return int(value), nil
	}
	return 0, wrongValueType(value, "INTEGER or FLOAT", "Expected a numeric value but got: %s", ValueText(value))
}
