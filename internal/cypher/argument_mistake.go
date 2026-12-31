package cypher

import (
	"math"

	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
)

// argumentMistake is the error of a function for one of its arguments. The
// function does not know under which name it was called, so evalCall completes
// the error with the name.
type argumentMistake func(function string) error

func (m argumentMistake) Error() string { return m("function").Error() }

const listOfAny = "LIST<ANY>"

// functionOfAlias has the names that errors use for functions with two names.
var functionOfAlias = map[string]string{
	"upper": "toUpper", "lower": "toLower", "ceiling": "ceil", "ln": "log", "char_length": "character_length",
}

// wrongArgument is the mistake of a value with another type than expected. The
// first %s of the format is the function, and the second one the value.
func wrongArgument(value any, expected, format string) error {
	return argumentMistake(func(function string) error {
		shown := OptionValueText(value)
		if _, isMap := value.(map[string]any); isMap {
			shown = neo4jStringify(value)
		}
		return &describedError{typeError(format, function, ValueText(value)),
			gqlstatus.New("22N38", function).Because("22N01", shown, expected, valueTypeName(value))}
	})
}

func needsText(value any) error {
	return wrongArgument(value, "STRING", "Expected a string value for `%s`, but got: %s; consider converting it to a string with toString().")
}

func needsNumber(value any) error {
	return wrongArgument(value, "INTEGER or FLOAT", "%s() requires numbers%.0s")
}

func needsList(value any) error {
	return wrongArgument(value, listOfAny, "Invalid input for function '%s()': Expected %s to be a list")
}

// needsOther is the mistake of a value for which the text only lists the types.
func needsOther(value any, words, expected string) error {
	return wrongArgument(value, expected, "Invalid input for function '%s()': Expected "+words+", got: %s")
}

func needsPath(value any) error {
	return wrongArgument(value, "PATH", "Invalid input for function '%s()': Expected %s to be a path")
}

func needsRelationship(value any) error {
	return wrongArgument(value, "RELATIONSHIP", "Invalid input for function '%s()': Expected %s to be a RelationshipValue")
}

func needsEntity(value any) error {
	return wrongArgument(value, "NODE or RELATIONSHIP", "Invalid input for function '%s()': Expected %s to be a node or relationship, but it was `"+classOf(value)+"`")
}

func needsProperties(value any) error {
	return wrongArgument(value, "NODE, RELATIONSHIP or LITERAL MAP", "Invalid input for function '%s()': Expected a node, a relationship or a literal map but got %s")
}

// wholeNumber reads a number for a position or a length. A FLOAT loses its
// decimal places. ok is false for every other value.
func wholeNumber(value any) (number int64, ok bool) {
	switch value := value.(type) {
	case int64:
		return value, true
	case float64:
		switch {
		case math.IsNaN(value):
			return 0, true
		case value >= math.MaxInt64:
			return math.MaxInt64, true
		case value <= math.MinInt64:
			return math.MinInt64, true
		}
		return int64(value), true
	}
	return 0, false
}

// numberArgument reads the argument with this name.
func numberArgument(name string, value any) (int64, error) {
	if number, ok := wholeNumber(value); ok {
		return number, nil
	}
	return 0, wrongArgument(value, "INTEGER or FLOAT", "Invalid input for "+name+" value in function '%s()': Expected a numeric value but got: %s")
}

// lengthArgument reads a number that cannot be negative.
func lengthArgument(name string, value any) (int64, error) {
	number, err := numberArgument(name, value)
	if err == nil && number < 0 {
		err = argumentOutsideRange(name, number, math.MaxInt32)
	}
	return number, err
}

// integerArgument reads an INTEGER from 0 to a limit.
func integerArgument(name string, value any, limit int64) (int64, error) {
	number, ok := value.(int64)
	if !ok {
		return 0, wrongArgument(value, "INTEGER", "Invalid input for "+name+" value in function '%s()': Expected an integer value but got: %s")
	}
	if number < 0 || number > limit {
		return 0, argumentOutsideRange(name, number, limit)
	}
	return number, nil
}

func argumentOutsideRange(name string, value, limit int64) error {
	return argumentMistake(func(function string) error {
		return &describedError{argumentError("Function argument to '%s()' is out of range", function),
			gqlstatus.New("22N38", function).Because("22N03", name, "INTEGER", 0, limit, value)}
	})
}

// tooLarge is the error for a text with a number that does not fit an INTEGER.
func tooLarge(text string) error {
	return &describedError{typeError("integer, %s, is too large", text),
		gqlstatus.New("22003", text).Because("22N03", "input", "INTEGER", int64(math.MinInt64), int64(math.MaxInt64), text)}
}
