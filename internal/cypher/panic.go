package cypher

import (
	"fmt"
	"log/slog"
	"runtime/debug"
)

// InternalError is a defect of the engine that a query found. Without it, the
// panic would stop the process, and with it all other sessions.
type InternalError struct{ cause any }

func (e *InternalError) Error() string {
	return fmt.Sprintf("cypher: internal error: %v", e.cause)
}

// recoverPanic makes a panic the error of the function that defers it.
func recoverPanic(err *error) {
	cause := recover()
	if cause == nil {
		return
	}
	if tooDeep, ok := cause.(tooDeepError); ok {
		*err = tooDeep
		return
	}
	slog.Error("panic in a query", "cause", cause, "stack", string(debug.Stack()))
	*err = &InternalError{cause}
}

// maxQueryDepth limits the depth of the syntax tree. The parser and the
// evaluator are recursive, and Go cannot recover from a stack overflow.
const maxQueryDepth = 20_000

type tooDeepError struct{}

func (tooDeepError) Error() string {
	return fmt.Sprintf("cypher: the query is nested too deep: the limit is %d levels", maxQueryDepth)
}

// deepen counts a level of the syntax tree. The function that calls restoreDepth
// removes the levels again.
func (p *parser) deepen() {
	if p.depth++; p.depth > maxQueryDepth {
		panic(tooDeepError{})
	}
}

func (p *parser) restoreDepth(depth int) { p.depth = depth }
