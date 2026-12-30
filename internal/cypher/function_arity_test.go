package cypher

import (
	"errors"
	"strings"
	"testing"
)

func TestNumberOfFunctionArguments(t *testing.T) {
	const few, many = "Insufficient parameters for function", "Too many parameters for function"
	const counts = "Function call does not provide the required number of arguments: expected " // of the temporal functions
	for query, want := range map[string]string{
		"RETURN point()":                               few + " 'point'",
		"RETURN toUpper()":                             few + " 'toUpper'",
		"RETURN count()":                               few + " 'count'",
		"RETURN coalesce()":                            few + " 'coalesce'",
		"UNWIND [] AS x RETURN size()":                 few + " 'size'",
		"RETURN substring('a')":                        few + " 'substring'",
		"RETURN date.truncate()":                       counts + "3 got 2.\n\nFunction date.truncate has",
		"RETURN point({x: 1, y: 2}, 3)":                many + " 'point'",
		"RETURN pi(1)":                                 many + " 'pi'",
		"RETURN sum(1, 2)":                             many + " 'sum'",
		"RETURN range(1, 2, 3, 4)":                     many + " 'range'",
		"RETURN duration('P1D', 'x')":                  counts + "1 got 2.\n\nFunction duration has",
		"CYPHER 25 RETURN duration('PT1S', 's', 1)":    counts + "2 got 3.\n\nFunction duration has",
		"CYPHER 25 RETURN duration('1', 's')":          "",
		"RETURN replace('a', 'b', 'c', 1)":             many + " 'replace'",
		"RETURN coalesce(null, 1, 2, 3, 4)":            "",
		"RETURN date(), datetime('2020-01-01')":        "",
		"RETURN round(1.5), round(1.55, 1, 'HALF_UP')": "",
		"RETURN count(*)":                              "",
		"RETURN trim(BOTH 'x' FROM 'xax')":             "",
		"CYPHER 25 RETURN replace('a', 'b', 'c', 1)":   "",
	} {
		parsed, err := Parse(query)
		if err == nil {
			err = AnalyzeQuery(parsed)
		}
		var syntax *SyntaxError
		switch {
		case want == "" && err != nil:
			t.Errorf("%s: %v", query, err)
		case want != "" && (!errors.As(err, &syntax) || !strings.HasPrefix(err.Error(), "cypher: "+want)):
			t.Errorf("%s: error %v, want the syntax error %q", query, err, want)
		}
	}
}
