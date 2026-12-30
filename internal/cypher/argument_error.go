package cypher

import "fmt"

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
