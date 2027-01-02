package boltserver

import (
	"fmt"
	"unicode/utf8"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
)

// statementError is an error with a known Neo4j status code.
type statementError struct {
	code, message string
	status        *gqlstatus.Status // nil without a GQL status of its own
}

func (e *statementError) Error() string { return e.message }

func (e *statementError) GQLStatus() *gqlstatus.Status { return e.status }

func newStatementError(code, message string) error {
	return &statementError{code: code, message: message}
}

func argumentError(format string, arguments ...any) error {
	return describedArgumentError(nil, format, arguments...)
}

func describedArgumentError(status *gqlstatus.Status, format string, arguments ...any) error {
	return &statementError{"Neo.ClientError.Statement.ArgumentError", fmt.Sprintf(format, arguments...), status}
}

func userSyntaxError(format string, arguments ...any) error {
	return newStatementError("Neo.ClientError.Statement.SyntaxError", fmt.Sprintf(format, arguments...))
}

// validateNewPassword applies Neo4j's password policy.
func validateNewPassword(password string) error {
	if password == "" {
		return describedArgumentError(gqlstatus.New("22NB6", "Password"), "A password cannot be empty.")
	}
	if shortest := cypher.MinimumPasswordLength(); utf8.RuneCountInString(password) < shortest {
		return describedArgumentError(gqlstatus.New("22N05", "***", "password").Because("22N85", shortest),
			"A password must be at least %d characters.", shortest)
	}
	return nil
}

// passwordChangeRequired is the error for a user who may only do that. Clients
// know its code, and ask for a new password.
func passwordChangeRequired() error {
	return &statementError{
		code:    "Neo.ClientError.Security.CredentialsExpired",
		message: "Permission denied. The user and the password are right, but the password has to be changed first. To do so, run ALTER CURRENT USER SET PASSWORD FROM 'current password' TO 'new password' on the database system.",
		status:  gqlstatus.New("42NFF"),
	}
}
