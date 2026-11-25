package tck

import (
	"fmt"
	"math"
	"strconv"
	"strings"
)

// temporalLike is implemented by temporal values, which render as their
// canonical string for comparison.
type temporalLike interface{ TemporalString() string }

// matchesExpected checks whether an actual (rendered) value matches an
// expected TCK cell string. Actual values are the rendered forms from
// Result.Rows: nodes/relationships are maps, scalars are scalars.
func matchesExpected(actual any, expected string, unorderedLists bool) (bool, error) {
	expected = strings.TrimSpace(expected)
	if expected == "" {
		return actual == nil || fmt.Sprintf("%v", actual) == "", nil
	}
	isTemporal := false
	if tv, ok := actual.(temporalLike); ok {
		actual = tv.TemporalString()
		isTemporal = true
	}
	switch expected[0] {
	case '(':
		return matchNodePattern(actual, expected, unorderedLists)
	case '[':
		if strings.HasPrefix(expected, "[:") {
			return matchRelPattern(actual, expected, unorderedLists)
		}
		return matchList(actual, expected, unorderedLists)
	case '{':
		return matchMap(actual, expected, unorderedLists)
	case '<':
		return matchPath(actual, expected, unorderedLists)
	}
	if isTemporal && len(expected) >= 2 && strings.HasPrefix(expected, "'") && strings.HasSuffix(expected, "'") {
		body := expected[1 : len(expected)-1]
		want := decodeCypherString(unescapeTableCell(body))
		got := fmt.Sprint(actual)
		return normalizeZeroTemporalSeconds(got) == normalizeZeroTemporalSeconds(want), nil
	}
	// Scalar literal.
	return matchScalar(actual, expected)
}

func matchScalar(actual any, expected string) (bool, error) {
	expected = strings.TrimSpace(expected)
	// Null
	if expected == "null" {
		return actual == nil, nil
	}
	// Boolean
	if expected == "true" || expected == "false" {
		b := expected == "true"
		return actual == b, nil
	}
	// String (single-quoted): the cell uses Cypher string-literal syntax, so its
	// interior must be decoded with backslash escapes before comparison.
	if len(expected) >= 2 && strings.HasPrefix(expected, "'") && strings.HasSuffix(expected, "'") {
		body := expected[1 : len(expected)-1]
		s := decodeCypherString(unescapeTableCell(body))
		if actual == s {
			return true, nil
		}
		return false, nil
	}
	// Integer / float
	if i, err := strconv.ParseInt(expected, 10, 64); err == nil {
		if actual == i {
			return true, nil
		}
		// An integer-looking expected cell may match an integral float.
		if af, ok := toF(actual); ok && af == float64(i) {
			return true, nil
		}
		return false, nil
	}
	if f, err := strconv.ParseFloat(expected, 64); err == nil {
		af, ok := toF(actual)
		if !ok {
			return false, nil
		}
		if math.IsNaN(f) {
			// NaN matches only another NaN (== is always false for NaN).
			return math.IsNaN(af), nil
		}
		return af == f, nil
	}
	return false, fmt.Errorf("tck: cannot parse expected scalar %q", expected)
}

func normalizeZeroTemporalSeconds(value string) string {
	timeStart := 0
	if separator := strings.IndexByte(value, 'T'); separator >= 0 {
		timeStart = separator + 1
	}
	secondsStart := timeStart + len("15:04")
	if secondsStart+3 > len(value) || value[secondsStart] != ':' || value[secondsStart+1:secondsStart+3] != "00" {
		return value
	}
	secondsEnd := secondsStart + 3
	if secondsEnd < len(value) && !strings.ContainsRune("Z+-[", rune(value[secondsEnd])) {
		return value
	}
	return value[:secondsStart] + value[secondsEnd:]
}

// decodeCypherString interprets backslash escapes in a single-quoted cell body,
// mirroring the lexer: \\, \', \" collapse to themselves; \n/\t/\r map to control
// chars; any other escape yields the escaped character.
// unescapeTableCell undoes the OpenCypher TCK table-cell escaping where a backslash
// escapes another backslash or the column-delimiting vertical bar. It must be applied
// before interpreting a single-quoted string literal cell.
func unescapeTableCell(b string) string {
	var sb strings.Builder
	for i := 0; i < len(b); i++ {
		c := b[i]
		if c == '\\' && i+1 < len(b) && (b[i+1] == '\\' || b[i+1] == '|') {
			sb.WriteByte(b[i+1])
			i++
		} else {
			sb.WriteByte(c)
		}
	}
	return sb.String()
}

func decodeCypherString(body string) string {
	var sb strings.Builder
	for i := 0; i < len(body); i++ {
		c := body[i]
		if c == '\\' && i+1 < len(body) {
			esc := body[i+1]
			switch esc {
			case 'n':
				sb.WriteByte('\n')
			case 't':
				sb.WriteByte('\t')
			case 'r':
				sb.WriteByte('\r')
			default:
				sb.WriteByte(esc)
			}
			i++
		} else {
			sb.WriteByte(c)
		}
	}
	return sb.String()
}

// matchPath matches a rendered path (alternating node/rel maps) against an
// expected TCK path cell: <(:A {name:'A'})-[:KNOWS]->(:B {name:'B'})>.
func matchPath(actual any, expected string, unorderedLists bool) (bool, error) {
	inner := strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(expected), "<"), ">")
	segments, err := splitPath(inner)
	if err != nil {
		return false, err
	}
	list, ok := actual.([]any)
	if !ok {
		return false, nil
	}
	if len(list) != len(segments) {
		return false, nil
	}
	for i, seg := range segments {
		if strings.HasPrefix(seg, "(") {
			ok, err := matchNodePattern(list[i], seg, unorderedLists)
			if err != nil {
				return false, err
			}
			if !ok {
				return false, nil
			}
		} else {
			ok, err := matchRelSegment(list[i], seg, unorderedLists)
			if err != nil {
				return false, err
			}
			if !ok {
				return false, nil
			}
		}
	}
	return true, nil
}

// splitPath splits a path body into alternating node and rel segments.
func splitPath(body string) ([]string, error) {
	var segs []string
	s := body
	for len(s) > 0 {
		s = strings.TrimSpace(s)
		// Node segment: balanced parens.
		if strings.HasPrefix(s, "(") {
			depth := 0
			end := -1
			for i, c := range s {
				switch c {
				case '(':
					depth++
				case ')':
					depth--
					if depth == 0 {
						end = i
						break
					}
				}
				if end >= 0 {
					break
				}
			}
			if end < 0 {
				return nil, fmt.Errorf("tck: unbalanced node pattern in path %q", body)
			}
			segs = append(segs, strings.TrimSpace(s[:end+1]))
			s = s[end+1:]
			continue
		}
		// Rel segment: everything up to the next '(' (the rel pattern is
		// bracketed, so we can find its closing ']' and then the trailing
		// arrow/-).
		if strings.HasPrefix(s, "-") || strings.HasPrefix(s, "<-") {
			// Find the rel bracket close.
			ci := strings.IndexByte(s, ']')
			if ci < 0 {
				return nil, fmt.Errorf("tck: unbalanced rel pattern in path %q", body)
			}
			// The rel segment ends at the next '-' after ']' (the trailing
			// direction), which is immediately before '(' or at string end.
			end := ci + 1
			if end < len(s) && s[end] == '-' {
				end++
				if end < len(s) && s[end] == '>' {
					end++
				}
			}
			segs = append(segs, strings.TrimSpace(s[:end]))
			s = s[end:]
			continue
		}
		return nil, fmt.Errorf("tck: cannot parse path segment in %q", body)
	}
	return segs, nil
}

// matchRelSegment matches a rendered relationship map against a rel segment
// such as -[:KNOWS {num:1}]-> or -[:KNOWS]- or <-[:KNOWS]-.
func matchRelSegment(actual any, seg string, unorderedLists bool) (bool, error) {
	s := seg
	// Trim surrounding '-' and direction arrows.
	s = strings.TrimPrefix(s, "<-")
	s = strings.TrimPrefix(s, "-")
	s = strings.TrimSuffix(s, "->")
	s = strings.TrimSuffix(s, "-")
	s = strings.TrimSpace(s)
	// Now s is like [:KNOWS {num:1}].
	return matchRelPattern(actual, s, unorderedLists)
}

func matchList(actual any, expected string, unorderedLists bool) (bool, error) {
	// expected is [a, b, c] or []. actual may be []any or a rendered path.
	elems, err := splitList(expected)
	if err != nil {
		return false, err
	}
	act, ok := actual.([]any)
	if !ok {
		// A path may render as []any too; treat as list.
		return false, nil
	}
	if len(elems) != len(act) {
		return false, nil
	}
	if unorderedLists {
		// Compare as multisets: every expected element must match some
		// distinct actual element, regardless of position.
		used := make([]bool, len(act))
		for _, ec := range elems {
			found := false
			for i, ac := range act {
				if used[i] {
					continue
				}
				ok, err := matchesExpected(ac, ec, true)
				if err != nil {
					return false, err
				}
				if ok {
					used[i] = true
					found = true
					break
				}
			}
			if !found {
				return false, nil
			}
		}
		return true, nil
	}
	for i := range elems {
		ok, err := matchesExpected(act[i], elems[i], unorderedLists)
		if err != nil {
			return false, err
		}
		if !ok {
			return false, nil
		}
	}
	return true, nil
}

func matchMap(actual any, expected string, unorderedLists bool) (bool, error) {
	m, err := parseMap(expected)
	if err != nil {
		return false, err
	}
	am, ok := actual.(map[string]any)
	if !ok {
		return false, nil
	}
	for k, ev := range m {
		av, exists := am[k]
		if !exists {
			return false, nil
		}
		ok, err := matchesExpected(av, ev, unorderedLists)
		if err != nil {
			return false, err
		}
		if !ok {
			return false, nil
		}
	}
	return true, nil
}

func matchNodePattern(actual any, expected string, unorderedLists bool) (bool, error) {
	labels, props, err := parseNodePattern(expected)
	if err != nil {
		return false, err
	}
	m, ok := actual.(map[string]any)
	if !ok {
		return false, nil
	}
	actualLabels := stringList(m["labels"])
	for _, label := range labels {
		if label == "*" {
			continue
		}
		found := false
		for _, l := range actualLabels {
			if l == label {
				found = true
				break
			}
		}
		if !found {
			return false, nil
		}
	}
	propsM := m["properties"].(map[string]any)
	for k, ev := range props {
		av, exists := propsM[k]
		if !exists {
			return false, nil
		}
		ok, err := matchesExpected(av, ev, unorderedLists)
		if err != nil {
			return false, err
		}
		if !ok {
			return false, nil
		}
	}
	return true, nil
}

func matchRelPattern(actual any, expected string, unorderedLists bool) (bool, error) {
	typ, props, err := parseRelPattern(expected)
	if err != nil {
		return false, err
	}
	m, ok := actual.(map[string]any)
	if !ok {
		return false, nil
	}
	if typ != "*" && m["type"] != typ {
		return false, nil
	}
	propsM := m["properties"].(map[string]any)
	for k, ev := range props {
		av, exists := propsM[k]
		if !exists {
			return false, nil
		}
		ok, err := matchesExpected(av, ev, unorderedLists)
		if err != nil {
			return false, err
		}
		if !ok {
			return false, nil
		}
	}
	return true, nil
}

// parseNodePattern parses (:Label:Label2 {prop: 'v'}) into labels + prop map.
func parseNodePattern(s string) ([]string, map[string]string, error) {
	inner := strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(s), "("), ")")
	var labels []string
	props := map[string]string{}
	if i := strings.Index(inner, "{"); i >= 0 {
		labelPart := strings.TrimSpace(inner[:i])
		pm, err := parseMap(inner[i:])
		if err != nil {
			return nil, nil, err
		}
		props = pm
		labels = splitLabels(labelPart)
	} else {
		labels = splitLabels(strings.TrimSpace(inner))
	}
	if len(labels) == 0 {
		labels = []string{"*"}
	}
	return labels, props, nil
}

// splitLabels parses ":A:B" into [A, B].
func splitLabels(s string) []string {
	s = strings.TrimPrefix(strings.TrimSpace(s), ":")
	if s == "" {
		return nil
	}
	parts := strings.Split(s, ":")
	var out []string
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// parseRelPattern parses [:TYPE {prop: 'v'}].
func parseRelPattern(s string) (string, map[string]string, error) {
	inner := strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(s), "[:"), "]")
	var typ string
	props := map[string]string{}
	if i := strings.Index(inner, "{"); i >= 0 {
		typ = strings.TrimSpace(inner[:i])
		pm, err := parseMap(inner[i:])
		if err != nil {
			return "", nil, err
		}
		props = pm
	} else {
		typ = strings.TrimSpace(inner)
	}
	if typ == "" {
		typ = "*"
	}
	return typ, props, nil
}

// parseMap parses {k: v, k2: v2} into a string map of expected values.
func parseMap(s string) (map[string]string, error) {
	s = strings.TrimSpace(s)
	s = strings.TrimSuffix(strings.TrimPrefix(s, "{"), "}")
	out := map[string]string{}
	if s == "" {
		return out, nil
	}
	// Split top-level commas (respect brackets/quotes).
	parts := splitTop(s, ',')
	for _, p := range parts {
		kv := splitTop(p, ':')
		if len(kv) != 2 {
			return nil, fmt.Errorf("tck: bad map entry %q", p)
		}
		out[strings.TrimSpace(kv[0])] = strings.TrimSpace(kv[1])
	}
	return out, nil
}

// splitList parses [a, b, c] into elements (respecting nested).
func splitList(s string) ([]string, error) {
	s = strings.TrimSpace(s)
	s = strings.TrimSuffix(strings.TrimPrefix(s, "["), "]")
	if s == "" {
		return []string{}, nil
	}
	return splitTop(s, ','), nil
}

// splitTop splits on a separator at depth 0 (ignoring brackets/quotes).
func splitTop(s string, sep byte) []string {
	var out []string
	depth := 0
	var cur strings.Builder
	inQuote := byte(0)
	for i := 0; i < len(s); i++ {
		c := s[i]
		if inQuote != 0 {
			cur.WriteByte(c)
			if c == inQuote {
				inQuote = 0
			}
			continue
		}
		switch c {
		case '\'', '"':
			inQuote = c
			cur.WriteByte(c)
		case '(', '[', '{':
			depth++
			cur.WriteByte(c)
		case ')', ']', '}':
			depth--
			cur.WriteByte(c)
		default:
			if c == sep && depth == 0 {
				out = append(out, strings.TrimSpace(cur.String()))
				cur.Reset()
				continue
			}
			cur.WriteByte(c)
		}
	}
	if cur.Len() > 0 {
		out = append(out, strings.TrimSpace(cur.String()))
	}
	return out
}

// stringList converts a []string or []any-of-strings into []string.
func stringList(v any) []string {
	switch t := v.(type) {
	case []string:
		return t
	case []any:
		out := make([]string, len(t))
		for i := range t {
			out[i], _ = t[i].(string)
		}
		return out
	}
	return nil
}

func toF(v any) (float64, bool) {
	switch n := v.(type) {
	case int64:
		return float64(n), true
	case float64:
		return n, true
	}
	return 0, false
}
