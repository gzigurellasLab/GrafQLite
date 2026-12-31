package cypher

import (
	"errors"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
)

func TestRegularExpressionsAreThoseOfJava(t *testing.T) {
	result := run(t, fixture(t), `CYPHER 25 RETURN 'ab' =~ 'a|ab', 'é' =~ '\\w', 'Ab1' =~ '\\p{Upper}\\p{Alpha}*+\\d',
		'b' =~ '[a-z&&[^b]]', string.regexReplace('a-b', '(?<x>\\p{Alnum})', '<${x}>')`)
	for i, want := range []any{true, false, true, false, "<a>-<b>"} {
		if got := result.Rows[0][i]; got != want {
			t.Errorf("column %d = %v, want %v", i, got, want)
		}
	}
}

func TestMistakesInRegularExpressionsAreExplained(t *testing.T) {
	for query, want := range map[string]struct{ message, cause string }{
		"RETURN 'a' =~ 'a('": {"Invalid Regex: Unclosed group near index 2\na(", "Invalid argument: cannot process 'a('."},
		"CYPHER 25 RETURN string.regexReplace('a', '[', 'b')":  {"Invalid Regex: Unclosed character class near index 0\n[\n^", "Invalid argument: cannot process '['."},
		"CYPHER 25 RETURN string.regexReplace('a', 'a', '$1')": {"Invalid regex replacement: No group 1", "Invalid argument: cannot process '$1'."},
	} {
		err := runErr(t, fixture(t), query)
		if !errors.As(err, new(*SemanticError)) || err.Error() != "cypher: "+want.message {
			t.Errorf("%s: %T %v, want %q", query, err, err, want.message)
		}
		if status := gqlstatus.Of(err); status == nil || status.Code != "22000" || status.Cause == nil || !strings.Contains(status.Cause.Description(), want.cause) {
			t.Errorf("%s: status %v, want 22000 with the cause %q", query, status, want.cause)
		}
	}
}
