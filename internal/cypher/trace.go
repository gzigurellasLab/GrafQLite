package cypher

import (
	"log/slog"
	"sync/atomic"
	"time"
)

// queryLog is the structured logger used for executor tracing. It is nil by default, so when no logger is installed the hot
// path performs only a cheap atomic load and does nothing — keeping tracing free of overhead in normal operation.
var queryLog atomic.Pointer[slog.Logger]

// SetQueryLogger installs (or clears) the structured logger used to trace Cypher query-plan execution. Pass nil to disable
// tracing. It is intended to be called once at startup, before queries run; concurrent use with running queries is safe
// because the pointer is read atomically on every clause boundary.
func SetQueryLogger(l *slog.Logger) {
	if l == nil {
		queryLog.Store(nil)
		return
	}
	queryLog.Store(l)
}

// QueryLogger returns the currently installed tracer, or nil when tracing is disabled.
func QueryLogger() *slog.Logger { return queryLog.Load() }

// logClause emits one structured record describing a single executed clause: its kind, how many rows it received and produced,
// and how long it took. It is a no-op unless a logger has been installed.
func logClause(kind string, rowsIn, rowsOut int, d time.Duration) {
	if l := queryLog.Load(); l != nil {
		l.Info("cypher clause", "clause", kind, "rows_in", rowsIn, "rows_out", rowsOut, "dur_ms", float64(d.Microseconds())/1e3)
	}
}

// logQuery emits one structured record describing the overall execution of a query: its total duration, whether it errored, and
// (on success) how many result rows were produced. It is a no-op unless a logger has been installed.
func logQuery(d time.Duration, rows int, err error) {
	if l := queryLog.Load(); l != nil {
		l.Info("cypher query", "dur_ms", float64(d.Microseconds())/1e3, "rows", rows, "error", errString(err))
	}
}

// clauseKind maps a clause to a short stable name suitable for structured logging. Unknown clause kinds fall back to their String()
// method (if present) so no information is silently dropped.
func clauseKind(c Clause) string {
	switch c.(type) {
	case MatchClause:
		return "MATCH"
	case WhereClause:
		return "WHERE"
	case CreateClause:
		return "CREATE"
	case MergeClause:
		return "MERGE"
	case SetClause:
		return "SET"
	case RemoveClause:
		return "REMOVE"
	case DeleteClause:
		return "DELETE"
	case UnwindClause:
		return "UNWIND"
	case ForClause:
		return "FOR"
	case FilterClause:
		return "FILTER"
	case LetClause:
		return "LET"
	case LoadCSVClause:
		return "LOAD CSV"
	case UseClause:
		return "USE"
	case NextClause:
		return "NEXT"
	case FinishClause:
		return "FINISH"
	case ForeachClause:
		return "FOREACH"
	case CallClause:
		return "CALL"
	case SubqueryClause:
		return "CALL_SUBQUERY"
	case UnionClause:
		return "UNION"
	case ConditionalClause:
		return "WHEN"
	case ReturnClause:
		return "RETURN"
	case WithClause:
		return "WITH"
	default:
		if c == nil {
			return "nil"
		}
		type stringer interface{ String() string }
		if s, ok := any(c).(stringer); ok {
			return s.String()
		}
		return "other"
	}
}

// errString renders an error for structured logging as a plain string (empty when nil).
func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
