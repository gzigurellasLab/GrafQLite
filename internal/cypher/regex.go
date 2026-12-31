package cypher

import (
	"errors"
	"sync"

	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
	"github.com/gzigurellasLab/GrafQLite/internal/javaregex"
)

// SemanticError marks a value that has no meaning, such as a wrong regular
// expression.
type SemanticError struct {
	message string
	status  *gqlstatus.Status
}

func (e *SemanticError) Error() string                { return "cypher: " + e.message }
func (e *SemanticError) GQLStatus() *gqlstatus.Status { return e.status }

// compiledRegexes keeps the last patterns: most queries test one pattern for
// each row.
var compiledRegexes struct {
	sync.Mutex
	byPattern map[string]*javaregex.Regexp
}

const maxCompiledRegexes = 200

func compileRegex(pattern string) (*javaregex.Regexp, error) {
	compiledRegexes.Lock()
	compiled, ok := compiledRegexes.byPattern[pattern]
	compiledRegexes.Unlock()
	if ok {
		return compiled, nil
	}
	compiled, err := javaregex.Compile(pattern)
	if err != nil {
		return nil, regexError(err, "Invalid Regex: ", pattern)
	}
	compiledRegexes.Lock()
	defer compiledRegexes.Unlock()
	if compiledRegexes.byPattern == nil || len(compiledRegexes.byPattern) >= maxCompiledRegexes {
		compiledRegexes.byPattern = make(map[string]*javaregex.Regexp)
	}
	compiledRegexes.byPattern[pattern] = compiled
	return compiled, nil
}

// regexError explains a mistake in a pattern or in a replacement.
func regexError(err error, prefix, text string) error {
	if !errors.As(err, new(*javaregex.Error)) && !errors.As(err, new(*javaregex.ReplacementError)) {
		return err
	}
	return &SemanticError{prefix + err.Error(), gqlstatus.New("22000").Because("22N11", text)}
}
