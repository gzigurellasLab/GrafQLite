package cypher

import (
	"errors"

	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
)

// SyntaxError marks an error that parsing or semantic analysis found, before
// the query ran. The message is that of the wrapped error.
type SyntaxError struct{ err error }

func (e *SyntaxError) Error() string { return e.err.Error() }
func (e *SyntaxError) Unwrap() error { return e.err }

func syntaxError(err error) error {
	if err == nil {
		return nil
	}
	return &SyntaxError{err}
}

// knownTypeError turns a type error into a syntax error where the operands are
// literals or parameters: their types are known before the query runs.
func knownTypeError(err error, operands ...Expr) error {
	var wrongType *TypeError
	if err == nil || !errors.As(err, &wrongType) {
		return err
	}
	if status := gqlstatus.Of(err); status != nil && status.Code == "22003" {
		return err // the type is right, but the number is too large
	}
	for _, operand := range operands {
		if !hasKnownType(operand) {
			return err
		}
	}
	return syntaxError(errors.New(err.Error()))
}

func hasKnownType(expression Expr) bool {
	switch e := expression.(type) {
	case LitExpr:
		return e.Val != nil
	case ParamExpr, ListExpr, MapExpr:
		return true
	case UnExpr:
		return hasKnownType(e.X)
	case BinExpr:
		return hasKnownType(e.L) && hasKnownType(e.R)
	}
	return false
}
