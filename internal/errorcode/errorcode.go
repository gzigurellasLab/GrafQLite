// Package errorcode gives errors the codes of Neo4j, which the Bolt server and
// the Go SDK report.
package errorcode

import (
	"errors"
	"regexp"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
	"github.com/gzigurellasLab/GrafQLite/internal/memlimit"
	"github.com/gzigurellasLab/GrafQLite/internal/storage"
)

// Of returns the code of an error. Errors without a type are recognized by
// their text.
func Of(err error) string {
	if errors.As(err, new(*cypher.ProcedureError)) {
		return "Neo.ClientError.Procedure.ProcedureCallFailed"
	}
	var command *db.CommandError
	if errors.As(err, &command) {
		return command.Code
	}
	var index *cypher.IndexError
	if errors.As(err, &index) {
		return index.Code
	}
	if errors.Is(err, db.ErrSchemaAfterWrite) || errors.Is(err, db.ErrWriteAfterSchema) {
		return "Neo.ClientError.Transaction.ForbiddenDueToTransactionType"
	}
	if cypher.IsUnknownProcedure(err) {
		return "Neo.ClientError.Procedure.ProcedureNotFound"
	}
	var internal *cypher.InternalError
	if errors.As(err, &internal) {
		return "Neo.DatabaseError.General.UnknownError"
	}
	var argument *cypher.ArgumentError
	if errors.As(err, &argument) {
		return "Neo.ClientError.Statement.ArgumentError"
	}
	var typ *cypher.TypeError
	if errors.As(err, &typ) {
		return "Neo.ClientError.Statement.TypeError"
	}
	if errors.As(err, new(*cypher.MissingParameterError)) {
		return "Neo.ClientError.Statement.ParameterMissing"
	}
	if errors.As(err, new(*cypher.SemanticError)) {
		return "Neo.ClientError.Statement.SemanticError"
	}
	if errors.As(err, new(*cypher.DeletedEntityError)) {
		return "Neo.ClientError.Statement.EntityNotFound"
	}
	if errors.As(err, new(*cypher.ArithmeticError)) {
		return "Neo.ClientError.Statement.ArithmeticError"
	}
	if cypher.IsInputError(err) {
		return "Neo.ClientError.Statement.SyntaxError"
	}
	if errors.As(err, new(*cypher.CSVSourceError)) {
		return "Neo.ClientError.Statement.ExternalResourceFailed"
	}
	if errors.As(err, new(*cypher.CSVError)) {
		return "Neo.DatabaseError.Statement.ExecutionFailed"
	}
	var token *cypher.TokenNameError
	if errors.As(err, &token) {
		return "Neo.ClientError.Schema.TokenNameError"
	}
	var call *cypher.CallError
	if errors.As(err, &call) {
		return "Neo.ClientError.Procedure.ProcedureCallFailed"
	}
	if errors.As(err, new(*memlimit.Error)) {
		return "Neo.TransientError.General.MemoryPoolOutOfMemoryError"
	}
	if errors.As(err, new(*db.DeadlockError)) {
		return "Neo.TransientError.Transaction.DeadlockDetected"
	}
	if errors.Is(err, storage.ErrConflict) {
		return "Neo.TransientError.Transaction.Outdated" // drivers run the transaction again
	}
	msg := strings.ToLower(err.Error())
	if errors.As(err, new(*cypher.GraphNotFoundError)) && !strings.Contains(msg, "recreate") {
		return "Neo.ClientError.Database.DatabaseNotFound"
	}
	switch {
	case strings.Contains(msg, "dbms.recreatedatabase"), strings.Contains(msg, "could not recreate database"), strings.Contains(msg, "failed to recreate the specified database"):
		return "Neo.ClientError.Procedure.ProcedureCallFailed"
	case strings.Contains(msg, "configured timeout") && strings.Contains(msg, "locks"):
		return "Neo.TransientError.Transaction.LockAcquisitionTimeout"
	case strings.Contains(msg, "query terminated"):
		return "Neo.ClientError.Transaction.Terminated"
	case (strings.Contains(msg, "cannot deallocate") || strings.Contains(msg, "could not deallocate")) && strings.Contains(msg, "server"):
		return "Neo.ClientError.Statement.ArgumentError"
	case strings.Contains(msg, "invalid value for duration, will cause overflow"):
		return "Neo.ClientError.Statement.ArgumentError"
	case strings.Contains(msg, "this command is not supported"),
		strings.Contains(msg, "argument to exists(...) is not a pattern"):
		return "Neo.ClientError.Statement.SyntaxError"
	case strings.Contains(msg, "inaccessible variable"),
		strings.HasPrefix(msg, "cypher:") && strings.Contains(msg, "variable") &&
			(strings.Contains(msg, "already declared") || strings.Contains(msg, "reused") ||
				strings.Contains(msg, ", not a node") || strings.Contains(msg, ", not a relationship")):
		return "Neo.ClientError.Statement.SyntaxError"
	case strings.Contains(msg, "unsupported") && strings.Contains(msg, "format()") && strings.Contains(msg, "day-of-week field"):
		return "Neo.ClientError.Statement.ArgumentError"
	case strings.Contains(msg, "format() period-of-day field supports"):
		return "Neo.ClientError.Statement.ArgumentError"
	case strings.Contains(msg, "format() pattern contains unsupported field"):
		return "Neo.ClientError.Statement.ArgumentError"
	case strings.Contains(msg, `format() pattern field "zzzzz"`) && strings.Contains(msg, "invalid width"):
		return "Neo.ClientError.Statement.ArgumentError"
	case strings.Contains(msg, "format() field") && strings.Contains(msg, "pad width"):
		return "Neo.ClientError.Statement.ArgumentError"
	case strings.Contains(msg, "format()") && strings.Contains(msg, "unquoted reserved character"):
		return "Neo.ClientError.Statement.ArgumentError"
	case strings.Contains(msg, "type mismatch") && strings.Contains(msg, "expected node or relationship"):
		return "Neo.ClientError.Statement.SyntaxError"
	case strings.Contains(strings.ToLower(msg), "type mismatch:"):
		return "Neo.ClientError.Statement.SyntaxError"
	case strings.Contains(msg, "type mismatch") && strings.Contains(msg, "expected list<t> but was map"):
		return "Neo.ClientError.Statement.SyntaxError"
	case strings.Contains(msg, "type mismatch for parameter") && strings.Contains(msg, "expected string or list"):
		return "Neo.ClientError.Statement.SyntaxError"
	case strings.Contains(msg, "type mismatch for operator ||"):
		return "Neo.ClientError.Statement.SyntaxError"
	case strings.Contains(msg, "invalid datetime") || strings.Contains(msg, "invalid date") || strings.Contains(msg, "cannot parse date") || strings.Contains(msg, "cannot parse time") || strings.Contains(msg, "cannot parse localtime") || strings.Contains(msg, "cannot parse localdatetime") || strings.Contains(msg, "cannot parse datetime") || strings.Contains(msg, "unknown timezone") || strings.Contains(msg, "duration pattern") || strings.Contains(msg, "modified-julian-day") || strings.Contains(msg, "unsupported") && strings.Contains(msg, "pattern field"):
		return "Neo.ClientError.Statement.SyntaxError"
	case strings.Contains(msg, "timezone and offset do not match"):
		return "Neo.ClientError.Statement.ArgumentError"
	case strings.Contains(msg, "mutually exclusive") || strings.Contains(msg, "cannot be selected together") || strings.Contains(msg, "hour must be specified"):
		return "Neo.ClientError.Statement.ArgumentError"
	case strings.Contains(msg, "no such field"):
		return "Neo.ClientError.Statement.ArgumentError"
	case strings.Contains(msg, "constraint definitions are not supported in the alter current graph type alter operation"):
		return "Neo.ClientError.Statement.SyntaxError"
	case strings.Contains(msg, "requires cypher 25"):
		return "Neo.ClientError.Statement.SyntaxError"
	case strings.Contains(msg, "not supported") && !errors.As(err, new(*cypher.SyntaxError)):
		return "Neo.ClientError.Statement.TypeError"
	case strings.Contains(msg, "dynamic label must evaluate") || strings.Contains(msg, "dynamic relationship type must evaluate") || strings.Contains(msg, "dynamic token must evaluate"):
		return "Neo.ClientError.Statement.TypeError"
	case strings.Contains(msg, "unsupported graph type property type") ||
		strings.Contains(msg, "unsupported graph type constraint type") ||
		strings.Contains(msg, "failed to create graph type constraint: invalid property type"):
		return "Neo.ClientError.Statement.SyntaxError"
	case strings.Contains(msg, "node graph type") && strings.Contains(msg, "does not exist") ||
		strings.Contains(msg, "relationship graph type") && strings.Contains(msg, "does not exist"):
		return "Neo.ClientError.Statement.SyntaxError"
	case strings.Contains(msg, "invalid graph type declaration") ||
		strings.Contains(msg, "invalid graph type relationship declaration") ||
		strings.Contains(msg, "node element type requires an implied label or property declaration") ||
		strings.Contains(msg, "relationship element type requires a typed endpoint or property declaration"):
		return "Neo.ClientError.Statement.SyntaxError"
	case strings.Contains(msg, "variable-length relationships cannot be part of a quantified path pattern"):
		return "Neo.ClientError.Statement.SyntaxError"
	case strings.Contains(msg, "multiple path patterns cannot be used in the same clause with a selective path selector"):
		return "Neo.ClientError.Statement.SyntaxError"
	case strings.Contains(msg, "repeatable elements requires every quantified pattern to have an upper bound"):
		return "Neo.ClientError.Statement.SyntaxError"
	case strings.Contains(msg, "explicit path modes cannot be used with variable-length relationships"):
		return "Neo.ClientError.Statement.SyntaxError"
	case strings.Contains(msg, "vector search index name cannot be a parameter"):
		return "Neo.ClientError.Statement.SyntaxError"
	case strings.Contains(msg, "invalid search vector where predicate combination"):
		return "Neo.ClientError.Statement.SyntaxError"
	case strings.Contains(msg, "constraint") && strings.Contains(msg, "already exists"):
		return "Neo.ClientError.Schema.EquivalentSchemaRuleAlreadyExists"
	case strings.Contains(msg, "constraint") && strings.Contains(msg, "does not exist"):
		return "Neo.DatabaseError.Schema.ConstraintDropFailed"
	case strings.Contains(msg, "no such index"):
		return "Neo.ClientError.Schema.IndexNotFound"
	case strings.Contains(msg, "graph type violation"):
		return "Neo.ClientError.Schema.ConstraintValidationFailed"
	case strings.Contains(msg, "access on database") && strings.Contains(msg, "not allowed"):
		return "Neo.ClientError.Security.Forbidden"
	case strings.Contains(msg, "does not exist") && strings.Contains(msg, "database"):
		return "Neo.ClientError.Database.DatabaseNotFound"
	case strings.Contains(msg, "database is read-only"):
		return "Neo.ClientError.General.ForbiddenOnReadOnlyDatabase"
	case strings.Contains(msg, "requires admin role") || strings.Contains(msg, "requires writer role") || strings.Contains(msg, "requires reader role") || strings.Contains(msg, "requires privilege") || strings.Contains(msg, "privilege denied") || strings.Contains(msg, "publisher role required") || strings.Contains(msg, "editor role cannot"):
		return "Neo.ClientError.Security.Forbidden"
	case strings.Contains(msg, "password change required"):
		return "Neo.ClientError.Security.Forbidden"
	case strings.Contains(msg, "user is suspended"):
		return "Neo.ClientError.Security.Forbidden"
	case strings.Contains(msg, "invalid current password"):
		return "Neo.ClientError.Security.Unauthorized"
	case strings.Contains(msg, "old password and new password cannot be the same"):
		return "Neo.ClientError.Statement.ArgumentError"
	case strings.Contains(msg, "dbms.queryjmx:"):
		return "Neo.ClientError.Procedure.ProcedureCallFailed"
	case strings.Contains(msg, "unsupported administration command"):
		return "Neo.ClientError.Statement.UnsupportedAdministrationCommand"
	case strings.Contains(msg, "graph type alter cannot define key or uniqueness constraints") ||
		strings.Contains(msg, "independent constraints cannot be defined on label") ||
		strings.Contains(msg, "independent constraints cannot be defined on relationship type") ||
		strings.Contains(msg, "create or replace auth rule cannot be combined with if not exists") ||
		strings.Contains(msg, "is referenced in a relationship type and cannot be dropped") ||
		strings.Contains(msg, "is different to the one specified in the query") ||
		strings.Contains(msg, "partial or mismatched definition cannot be used to drop") ||
		strings.Contains(msg, "graph type add cannot alter existing"):
		return "Neo.ClientError.Statement.SyntaxError"
	case strings.Contains(msg, "expected") || strings.Contains(msg, "unexpected") || strings.Contains(msg, "malformed") || strings.Contains(msg, "invalid type predicate") || strings.Contains(msg, "unknown function") || strings.Contains(msg, "takes exactly") || strings.Contains(msg, "sum/avg require numeric values") || strings.Contains(msg, "unsupported index syntax") || strings.Contains(msg, "unsupported point index syntax") || strings.Contains(msg, "only single property point indexes are supported") || strings.Contains(msg, "unsupported constraint syntax") || strings.Contains(msg, "unsupported full-text index syntax") || strings.Contains(msg, "unsupported vector index syntax"):
		return "Neo.ClientError.Statement.SyntaxError"
	case strings.Contains(msg, "not defined"):
		return "Neo.ClientError.Statement.SyntaxError"
	case strings.Contains(msg, "semantic") || strings.Contains(msg, "cannot use"):
		return "Neo.ClientError.Statement.SemanticError"
	case errors.As(err, new(*cypher.SyntaxError)),
		// The rest are errors of the query text that only its run finds.
		strings.Contains(msg, "union queries must return"),
		strings.Contains(msg, "union branches must select the same database"),
		strings.Contains(msg, "cypher: create relationship "),
		strings.Contains(msg, "cypher: create requires a relationship direction"),
		strings.Contains(msg, "cypher: create does not allow variable-length relationships"),
		strings.Contains(msg, "quantified path must contain at least one relationship"),
		strings.Contains(msg, "is only valid in return/with"),
		strings.Contains(msg, "in require does not match for variable"),
		strings.Contains(msg, "() takes at least"):
		return "Neo.ClientError.Statement.SyntaxError"
	case strings.Contains(msg, "limit/skip "):
		return "Neo.ClientError.Statement.ArgumentError"
	default:
		return "Neo.ClientError.Statement.ExecutionFailed"
	}
}

// Status returns the GQL status of an error that has none of its own, from its
// code and its text. 50N42 is the general one.
func Status(code, message string) (status, description string) {
	const marker = "can't move databases with only one primary:"
	status = "50N42"
	description = "error: general processing exception - unexpected error. Unexpected error has occurred. See debug log for details."
	switch {
	case code == "Neo.ClientError.Request.InvalidFormat" && strings.HasPrefix(message, "Illegal struct size"):
		status = "08N11"
		description = "error: connection exception - request error. The request is invalid and could not be processed by the server. See cause for further details."
	case strings.HasPrefix(code, "Neo.ClientError.Request."):
		status = "08N06"
		description = "error: connection exception - protocol error. General network protocol error."
	case code == "Neo.ClientError.Security.Forbidden":
		status = "42NFF"
		description = "error: syntax error or access rule violation - permission/access denied. Access denied, see the security logs for details."
	case code == "Neo.ClientError.Procedure.ProcedureCallFailed" &&
		(strings.Contains(strings.ToLower(message), "dbms.recreatedatabase") ||
			strings.Contains(strings.ToLower(message), "could not recreate database") ||
			strings.Contains(strings.ToLower(message), "failed to recreate the specified database")):
		status = "52N02"
	case code == "Neo.ClientError.Statement.SyntaxError" &&
		strings.Contains(strings.ToLower(message), "type mismatch for parameter") &&
		(strings.Contains(strings.ToLower(message), "expected node or relationship") ||
			strings.Contains(strings.ToLower(message), "expected string or list")):
		status = "22G03"
		description = "error: data exception - invalid value type"
	case code == "Neo.ClientError.Statement.SyntaxError" &&
		strings.Contains(strings.ToLower(message), "type mismatch: expected boolean, float, integer") &&
		strings.Contains(strings.ToLower(message), "list<any>") &&
		strings.Contains(strings.ToLower(message), "but was list<"):
		status = "22G03"
		description = "error: data exception - invalid value type"
	case code == "Neo.ClientError.Statement.SyntaxError":
		messageLower := strings.ToLower(message)
		if strings.Contains(messageLower, "cannot parse date ") ||
			strings.Contains(messageLower, "cannot parse datetime ") ||
			strings.Contains(messageLower, "cannot parse localdatetime ") ||
			strings.Contains(messageLower, "cannot parse localtime ") ||
			strings.Contains(messageLower, "cannot parse time ") {
			status = "22007"
			description = "error: data exception - invalid date, time, or datetime format"
		} else {
			status = "42001"
			description = "error: syntax error or access rule violation - invalid syntax"
		}
	case code == "Neo.ClientError.Statement.ArgumentError" && strings.Contains(strings.ToLower(message), "invalid value for duration, will cause overflow"):
		status = "22015"
		description = "error: data exception - interval field overflow"
	case code == "Neo.ClientError.Statement.ArgumentError" && strings.Contains(strings.ToLower(message), "format() period-of-day field supports"):
		status = "42001"
		description = "error: syntax error or access rule violation - invalid syntax"
	case code == "Neo.ClientError.Statement.ArgumentError" && strings.Contains(strings.ToLower(message), "format() pattern contains unsupported field"):
		status = "42001"
		description = "error: syntax error or access rule violation - invalid syntax"
	case code == "Neo.ClientError.Statement.ArgumentError" &&
		(strings.Contains(strings.ToLower(message), "unsupported format() day-of-week field") ||
			strings.Contains(strings.ToLower(message), "unsupported format() localized day-of-week field") ||
			(strings.Contains(strings.ToLower(message), "format() field ") &&
				strings.Contains(strings.ToLower(message), " exceeds pad width"))):
		status = "42001"
		description = "error: syntax error or access rule violation - invalid syntax"
	case code == "Neo.ClientError.Statement.ArgumentError" && strings.Contains(strings.ToLower(message), `format() pattern field "zzzzz"`):
		status = "42001"
		description = "error: syntax error or access rule violation - invalid syntax"
	case code == "Neo.ClientError.Statement.ArgumentError" && strings.Contains(strings.ToLower(message), "format()") && strings.Contains(strings.ToLower(message), "unquoted reserved character"):
		status = "42001"
		description = "error: syntax error or access rule violation - invalid syntax"
	case code == "Neo.ClientError.Statement.ArgumentError" && strings.Contains(strings.ToLower(message), marker):
		index := strings.Index(strings.ToLower(message), marker)
		reason := strings.TrimSpace(message[index:])
		status = "51N41"
		description = "error: system configuration or operation exception - admin operation failed. " +
			"Server or database admin operation not possible. Reason: " + reason
	}
	return status, description
}

// packagePrefix is how errors of Go name the package that they come from.
var packagePrefix = regexp.MustCompile(`^((bolt|cypher|databases|diskstorage|graph|manager|storage|vectordb|wal|wasm): )+`)

// Message returns the text of an error as Neo4j words it.
func Message(text string) string { return packagePrefix.ReplaceAllString(text, "") }

// InQuery returns the text of an error of a query, with its place in the query
// if it is known.
func InQuery(err error, query string) string {
	place, _ := cypher.ErrorPlace(err, query)
	return Message(err.Error()) + place
}
