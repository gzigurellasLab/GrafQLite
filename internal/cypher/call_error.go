package cypher

import (
	"errors"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
)

// CallError marks a call with an argument of a type that the function does not
// take, found while the query runs.
type CallError struct {
	message string
	status  *gqlstatus.Status
}

func (e *CallError) Error() string                { return "cypher: " + e.message }
func (e *CallError) GQLStatus() *gqlstatus.Status { return e.status }

// errWrongCall is the error of a function that does not take its arguments.
// evalCall replaces it with one that says which.
var errWrongCall = errors.New("cypher: invalid call signature")

// errPatternNeedsText is the error of a temporal function that got a pattern and
// an input that is not a STRING. evalCall adds the function.
var errPatternNeedsText = errors.New("A pattern can only be used in conjunction with a `STRING` input.")

// temporalFamilies are the names that this error gives the temporal functions.
var temporalFamilies = map[string]string{
	"date": "DateFunction", "datetime": "DateTimeFunction", "localdatetime": "LocalDateTimeFunction",
	"time": "TimeFunction", "localtime": "LocalTimeFunction", "duration": "DurationFunction",
	"truncate": "Truncate", "fromepoch": "FromEpoch", "fromepochmillis": "FromEpochMillis",
	"transaction": "Now", "statement": "Now", "realtime": "Now",
	"between": "Between", "inmonths": "Between", "indays": "Between", "inseconds": "Between",
}

// explainWrongCall completes errors that need the call, and returns every other
// error as it is.
func explainWrongCall(err error, c *EvalCtx, name string, args []any) error {
	mistake, isMistake := err.(argumentMistake)
	if !isMistake && err != errWrongCall && err != errPatternNeedsText {
		return err
	}
	arity, ok := arityOf(name, isCypher25Language(c))
	if !ok {
		arity = functionArity{name: name}
	}
	if isMistake {
		if other, ok := functionOfAlias[name]; ok {
			return mistake(other)
		}
		return mistake(arity.name)
	}
	signature := strings.Join(arity.signatures, " or ")
	if err == errPatternNeedsText {
		return &CallError{err.Error(), gqlstatus.New("53N33", signature, err.Error())}
	}
	texts := make([]string, len(args))
	for i, arg := range args {
		texts[i] = ValueText(arg)
	}
	// The arguments that the call leaves out have their defaults.
	defaults := strings.Split(signature, " = ")[1:]
	for _, value := range defaults[min(max(len(args)-arity.min, 0), len(defaults)):] {
		value, _, _ = strings.Cut(value, " ")
		if value == "null" {
			texts = append(texts, "NO_VALUE")
		} else {
			texts = append(texts, `String("`+value+`")`)
		}
	}
	family := temporalFamilies[name[strings.LastIndex(name, ".")+1:]]
	return &CallError{
		"Invalid call signature for " + family + ": Provided input was [" + strings.Join(texts, ", ") + "]",
		gqlstatus.New("42001").Because("42I51", arity.name, signature),
	}
}
