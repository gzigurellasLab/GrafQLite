package grafqlite

import (
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/errorcode"
	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
)

// Error is the error of a query, with the code, the GQL status and the text
// that the Bolt server and Neo4j send for it. Get it with errors.As.
type Error struct {
	Code      string // such as "Neo.ClientError.Statement.SyntaxError"
	GQLStatus string // such as "42001"
	Message   string
	// Line and Column are where in the query the error is. They count from 1
	// and are 0 if the place is not known.
	Line, Column int
	// Causes say more about the GQL status, the most specific one last.
	Causes []Status

	place string
	cause error
}

// Status is a GQL status with its description.
type Status struct{ Code, Description string }

// Error returns the message and, if it is known, the place in the query.
func (e *Error) Error() string { return e.Message + e.place }

// Unwrap returns the cause, such as the error of a context.
func (e *Error) Unwrap() error { return e.cause }

// Retryable reports whether the same transaction can succeed if it runs
// again, as after a conflict with another write.
func (e *Error) Retryable() bool { return strings.HasPrefix(e.Code, "Neo.TransientError.") }

func queryError(err error, query string) error {
	if err == nil {
		return nil
	}
	out := &Error{Code: errorcode.Of(err), Message: errorcode.Message(err.Error()), cause: err}
	if status := gqlstatus.Of(err); status != nil {
		out.GQLStatus = status.Code
		for status = status.Cause; status != nil; status = status.Cause {
			out.Causes = append(out.Causes, Status{status.Code, status.Description()})
		}
	} else {
		out.GQLStatus, _ = errorcode.Status(out.Code, out.Message)
	}
	place, position := cypher.ErrorPlace(err, query)
	out.place = place
	if position != nil {
		out.Line, out.Column = int(position["line"].(int64)), int(position["column"].(int64))
	}
	return out
}
