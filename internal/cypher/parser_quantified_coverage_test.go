package cypher

import "testing"

func quantifiedPatternParser(t *testing.T, source string) *parser {
	t.Helper()
	tokens, err := lex(source)
	if err != nil {
		t.Fatalf("lex %q: %v", source, err)
	}
	return &parser{toks: tokens, src: source, cypherVersion: "25"}
}

func TestParseQuantifiedPatternSyntaxAndFailurePaths(t *testing.T) {
	tests := []struct {
		name      string
		source    string
		wantError bool
	}{
		{name: "missing opening delimiter", source: "x", wantError: true},
		{name: "malformed inner pattern", source: "(RETURN", wantError: true},
		{name: "missing closing delimiter", source: "((a)", wantError: true},
		{name: "malformed inline predicate", source: "((a) WHERE )+", wantError: true},
		{name: "legacy variable length inside quantified path", source: "((a)-[:R*]->(b))+", wantError: true},
		{name: "plus quantifier", source: "((a)-[:R]->(b))+"},
		{name: "star quantifier", source: "((a)-[:R]->(b))*"},
		{name: "unquantified parenthesized path", source: "((a)-[:R]->(b))"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			p := quantifiedPatternParser(t, test.source)
			_, err := p.parseQuantifiedPattern("")
			if (err != nil) != test.wantError {
				t.Fatalf("parseQuantifiedPattern(%q) error = %v, wantError %t", test.source, err, test.wantError)
			}
		})
	}
}

func TestParseFollowingQuantifiedPathPatternsSyntaxAndFailurePaths(t *testing.T) {
	tests := []struct {
		name      string
		source    string
		wantError bool
	}{
		{name: "not a suffix", source: "RETURN"},
		{name: "bad following quantified segment", source: "((a)-[:R]->(b)){x}", wantError: true},
		{name: "malformed suffix node", source: "(a", wantError: true},
		{name: "malformed suffix relationship", source: "(a)-[", wantError: true},
		{name: "missing suffix endpoint", source: "(a)-[:R]->", wantError: true},
		{name: "consecutive quantified segments and fixed suffix", source: "((a)-[:R]->(b)){1,2} ((b)-[:S]->(c)){1,2} (c)-[:T]->(d)"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			p := quantifiedPatternParser(t, test.source)
			_, err := p.parseFollowingQuantifiedPathPatterns(Pattern{})
			if (err != nil) != test.wantError {
				t.Fatalf("parseFollowingQuantifiedPathPatterns(%q) error = %v, wantError %t", test.source, err, test.wantError)
			}
		})
	}
}

func TestParseGeneralQuantifierBoundsAndDiagnostics(t *testing.T) {
	tests := []struct {
		name      string
		source    string
		min       int
		max       int
		wantError bool
	}{
		{name: "fixed", source: "{3}", min: 3, max: 3},
		{name: "bounded", source: "{2,5}", min: 2, max: 5},
		{name: "open upper bound", source: "{2,}", min: 2, max: -1},
		{name: "open lower bound", source: "{,4}", min: 0, max: 4},
		{name: "omitted bounds mean zero to unbounded", source: "{,}", min: 0, max: -1},
		{name: "upper below lower", source: "{4,2}", wantError: true},
		{name: "non-integer bound", source: "{x}", wantError: true},
		{name: "non-integer upper bound", source: "{1,x}", wantError: true},
		{name: "missing closing delimiter", source: "{1,2", wantError: true},
		{name: "missing opening delimiter", source: "1,2}", wantError: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			p := quantifiedPatternParser(t, test.source)
			min, max, err := p.parseGeneralQuantifier()
			if (err != nil) != test.wantError {
				t.Fatalf("parseGeneralQuantifier(%q) error = %v, wantError %t", test.source, err, test.wantError)
			}
			if err == nil && (min != test.min || max != test.max) {
				t.Fatalf("parseGeneralQuantifier(%q) = (%d,%d), want (%d,%d)", test.source, min, max, test.min, test.max)
			}
		})
	}
}
