package cypher

import (
	"fmt"

	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
)

// ArgumentError marks an argument that has the correct type, but a value that
// the function does not accept.
type ArgumentError struct{ message string }

func (e *ArgumentError) Error() string { return "cypher: " + e.message }

func argumentError(format string, arguments ...any) error {
	return &ArgumentError{fmt.Sprintf(format, arguments...)}
}

func argumentOutOfRange(function string) error {
	return argumentError("function argument to '%s()' is out of range", function)
}

// TypeError marks a value that has the wrong type, found while the query runs.
type TypeError struct {
	message string
	status  *gqlstatus.Status
}

func (e *TypeError) GQLStatus() *gqlstatus.Status { return e.status }

func (e *TypeError) Error() string { return "cypher: " + e.message }

func typeError(format string, arguments ...any) error {
	return &TypeError{message: fmt.Sprintf(format, arguments...)}
}

// ArithmeticError marks a result that does not fit in its type.
type ArithmeticError struct{ message string }

func (e *ArithmeticError) Error() string { return "cypher: " + e.message }
