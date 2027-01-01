package cypher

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
