package boltserver

import (
	"fmt"
	"unicode/utf8"
)

const minimumPasswordLength = 8

// statementError is an error with a known Neo4j status code.
type statementError struct{ code, message string }

func (e *statementError) Error() string { return e.message }

func argumentError(format string, arguments ...any) error {
	return &statementError{"Neo.ClientError.Statement.ArgumentError", fmt.Sprintf(format, arguments...)}
}

func userSyntaxError(format string, arguments ...any) error {
	return &statementError{"Neo.ClientError.Statement.SyntaxError", fmt.Sprintf(format, arguments...)}
}

// validateNewPassword applies Neo4j's password policy.
func validateNewPassword(password string) error {
	if password == "" {
		return argumentError("A password cannot be empty.")
	}
	if utf8.RuneCountInString(password) < minimumPasswordLength {
		return argumentError("A password must be at least %d characters.", minimumPasswordLength)
	}
	return nil
}
