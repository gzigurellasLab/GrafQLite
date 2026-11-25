package cypher

import (
	"fmt"
	"strings"
	"time"

	"github.com/dlclark/regexp2"
)

// Neo4j's Cypher =~ operator and string.regexReplace() use Java-compatible
// regular-expression constructs. RE2 is safer for untrusted patterns, but it
// rejects lookarounds and several other constructs accepted by Neo4j. Bound
// execution time here so backtracking patterns cannot monopolize a query.
const cypherRegexMatchTimeout = time.Second

type cypherRegex struct {
	re          *regexp2.Regexp
	namedGroups map[string]int
}

func compileCypherRegex(pattern string) (*cypherRegex, error) {
	translated, namedGroups := translateJavaRegexGroups(pattern)
	re, err := regexp2.Compile(translated, regexp2.None)
	if err != nil {
		return nil, err
	}
	re.MatchTimeout = cypherRegexMatchTimeout
	return &cypherRegex{re: re, namedGroups: namedGroups}, nil
}

func (r *cypherRegex) MatchString(input string) (bool, error) {
	match, err := r.re.FindStringMatch(input)
	if err != nil || match == nil {
		return false, err
	}
	// Java Matcher.matches(), used by Cypher's =~ operator, requires the
	// expression to cover the complete input rather than merely find a match.
	return match.String() == input, nil
}

func (r *cypherRegex) Replace(input, replacement string) (string, error) {
	var translated strings.Builder
	for i := 0; i < len(replacement); {
		if replacement[i] == '$' && i+1 < len(replacement) && replacement[i+1] == '{' {
			end := strings.IndexByte(replacement[i+2:], '}')
			if end >= 0 {
				end += i + 2
				name := replacement[i+2 : end]
				group, ok := r.namedGroups[name]
				if !ok {
					return "", fmt.Errorf("unknown named capture group %q", name)
				}
				translated.WriteByte('$')
				translated.WriteString(fmt.Sprint(group))
				i = end + 1
				continue
			}
		}
		translated.WriteByte(replacement[i])
		i++
	}
	return r.re.Replace(input, translated.String(), 0, -1)
}

// Java numbers every capturing group in opening-parenthesis order, including
// named groups. .NET-style engines assign unnamed captures before named ones,
// so rewrite Java named-capture declarations as ordinary captures and retain
// their Java group numbers for replacement-string expansion.
func translateJavaRegexGroups(pattern string) (string, map[string]int) {
	var out strings.Builder
	names := make(map[string]int)
	captures := 0
	inClass := false
	for i := 0; i < len(pattern); {
		ch := pattern[i]
		if ch == '\\' {
			if !inClass && strings.HasPrefix(pattern[i:], `\k<`) {
				end := strings.IndexByte(pattern[i+3:], '>')
				if end >= 0 {
					end += i + 3
					name := pattern[i+3 : end]
					if group, ok := names[name]; ok {
						out.WriteByte('\\')
						out.WriteString(fmt.Sprint(group))
						i = end + 1
						continue
					}
				}
			}
			out.WriteByte(ch)
			i++
			if i < len(pattern) {
				out.WriteByte(pattern[i])
				i++
			}
			continue
		}
		if ch == '[' {
			inClass = true
		} else if ch == ']' {
			inClass = false
		}
		if ch != '(' || inClass {
			out.WriteByte(ch)
			i++
			continue
		}
		if strings.HasPrefix(pattern[i:], "(?<") && i+3 < len(pattern) && pattern[i+3] != '=' && pattern[i+3] != '!' {
			end := strings.IndexByte(pattern[i+3:], '>')
			if end >= 0 {
				end += i + 3
				name := pattern[i+3 : end]
				captures++
				names[name] = captures
				out.WriteByte('(')
				i = end + 1
				continue
			}
		}
		if !strings.HasPrefix(pattern[i:], "(?") {
			captures++
		}
		out.WriteByte(ch)
		i++
	}
	return out.String(), names
}
