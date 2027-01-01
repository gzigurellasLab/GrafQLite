package cypher

import (
	"fmt"
	"math"

	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
)

// rowBound is the expression after SKIP or LIMIT, or nil.
type rowBound struct {
	keyword string
	Expr
	at sourceOffset
}

func skipBound(p Projection) rowBound  { return rowBound{"SKIP", p.Skip, p.skipAt} }
func limitBound(p Projection) rowBound { return rowBound{"LIMIT", p.Limit, p.limitAt} }

// check checks a bound before the query runs. The variables that a subquery
// imports have one value for each of its runs. The others have one for each
// row, so a bound cannot use them.
func (b rowBound) check(s *semScope) error {
	if b.Expr == nil {
		return nil
	}
	if value, constant, err := EvaluateConstantExpression(b.Expr, nil); constant && err == nil {
		if literal, ok := b.Expr.(LitExpr); value == nil && (!ok || literal.Val != nil) {
			return nil // such as 1 + null, which is an error when the query runs
		}
		return b.checkValue(s, value)
	}
	constants := childSemScope(s)
	constants.vars = s.imported
	err := checkAggregating(constants, b.Expr) // variables come first
	if unknown, ok := err.(*placedError); ok && unknown.code == "42N62" {
		message := fmt.Sprintf("It is not allowed to refer to variables in %s, so that the value for %[1]s can be statically calculated.", b.keyword)
		return &placedError{message: message, code: "42N28", args: []any{b.keyword}, name: unknown.name}
	}
	if err != nil {
		return err
	}
	return checkExpr(constants, b.Expr)
}

func (b rowBound) checkValue(s *semScope, value any) error {
	switch value := value.(type) {
	case int64:
		if value >= 0 {
			return nil
		}
	case nil, float64, string, bool:
	default:
		return s.typeMismatch(b.Expr, "", []string{"INTEGER"}, inferStaticCypherType(s, b.Expr))
	}
	integer := "INTEGER"
	if s.isCypher25() {
		integer = "INTEGER NOT NULL"
	}
	args := []any{b.keyword, integer, 0, math.MaxInt64, boundText(value)}
	return errorAt(b.at, "42N31", args, invalidNumberOfRows(value))
}

func invalidNumberOfRows(value any) string {
	return fmt.Sprintf("Invalid input. '%s' is not a valid value. Must be a non-negative integer.", boundText(value))
}

func boundText(value any) string {
	switch value := value.(type) {
	case nil:
		return "NULL"
	case float64:
		return formatFloat(value)
	}
	return fmt.Sprint(value)
}

// evalBound evaluates a SKIP or LIMIT expression (caller checks nil first).
func evalBound(ctx *EvalCtx, rows []row, e Expr) (int, error) {
	return numberOfRows(ctx, rows, rowBound{Expr: e})
}

// numberOfRows evaluates a bound while the query runs.
func numberOfRows(ctx *EvalCtx, rows []row, b rowBound) (int, error) {
	// Evaluate against the first row (params and constants).
	var base row
	if len(rows) > 0 {
		base = rows[0]
	}
	value, err := evalExpr(base, ctx, b.Expr)
	if unknown, ok := err.(*placedError); ok && unknown.code == "42N62" && len(rows) == 0 && b.keyword != "" {
		return 0, nil // an imported variable has its value in the rows, and there are none
	}
	if err != nil {
		return 0, err
	}
	switch value := value.(type) {
	case nil:
		return 0, wrongValueType(nil, "INTEGER or FLOAT", "Expected a numeric value for %s, but got null", b.keyword)
	case int64:
		if value >= 0 {
			return int(value), nil
		}
	case float64:
	default:
		if parameter, ok := b.Expr.(ParamExpr); ok {
			actual := parameterTypeName(value)
			return 0, syntaxError(&placedError{
				place: place{offset: int(b.at) - 1}, message: fmt.Sprintf("Type mismatch for parameter '%s': expected Integer but was %s", parameter.Name, actual),
				status: "22G03", code: "22N27", args: []any{actual, " parameter: " + parameter.Name, "Integer"},
			})
		}
	}
	err = wrongNumberOfRows(value)
	err.(*statusError).error = argumentError("%s: %s", b.keyword, invalidNumberOfRows(value))
	return 0, err
}

func wrongNumberOfRows(value any) error {
	return &statusError{
		argumentError("%s", invalidNumberOfRows(value)),
		gqlstatus.New("22003", boundText(value)).Because("22N03", "value", "INTEGER", 0, math.MaxInt64, boundText(value)),
	}
}

// statusError adds a GQL status to an error.
type statusError struct {
	error
	status *gqlstatus.Status
}

func (e *statusError) Unwrap() error                { return e.error }
func (e *statusError) GQLStatus() *gqlstatus.Status { return e.status }
