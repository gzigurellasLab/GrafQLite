package cypher

import (
	"strings"
	"testing"
)

type unsupportedPatternElem struct{}

func (unsupportedPatternElem) isElem() {}

func TestPatternTextLinearAndQuantifiedPatterns(t *testing.T) {
	queries := []struct {
		query string
		want  string
	}{
		{`MATCH (n) RETURN n`, "(`n`)"},
		{`MATCH p = (n:` + "`odd label`" + ` {z: 1, a: 2} WHERE n.age > 18)-[r:KNOWS|LIKES {since: 2020} WHERE r.since > 2010]->{1,3}(m) RETURN p`,
			"`p` = (`n`:`odd label` {`a`: 2, `z`: 1} WHERE (n.age > 18))-[`r`:`KNOWS`|`LIKES` {`since`: 2020} WHERE (r.since > 2010)]->{1,3}(`m`)"},
		{`MATCH ((a)-[r:LINKS]->(b) WHERE b.ok){2,4} RETURN a`,
			"((`a`)-[`r`:`LINKS`]->(`b`) WHERE b.ok){2,4}"},
		{`MATCH (s:Person) (()-[:KNOWS]->(n)){1,3} RETURN s, n`,
			"(`s`:`Person`) (()-[:`KNOWS`]->(`n`)){1,3}"},
		{`MATCH (root:Start)-[:LEADS]->(s:Person) (()-[:KNOWS]->(n)){1,2} RETURN root, s, n`,
			"(`root`:`Start`)-[:`LEADS`]->(`s`:`Person`) (()-[:`KNOWS`]->(`n`)){1,2}"},
	}
	for _, test := range queries {
		parsed, err := Parse(test.query)
		if err != nil {
			t.Fatalf("Parse(%q): %v", test.query, err)
		}
		match, ok := parsed.Clauses[0].(MatchClause)
		if !ok {
			t.Fatalf("first clause for %q is %T", test.query, parsed.Clauses[0])
		}
		got, err := PatternText(match.Patterns[0])
		if err != nil {
			t.Fatalf("PatternText(%q): %v", test.query, err)
		}
		if got != test.want {
			t.Errorf("PatternText(%q) = %q, want %q", test.query, got, test.want)
		}
		if _, err := Parse("MATCH " + got + " RETURN 1"); err != nil {
			t.Errorf("PatternText(%q) did not round-trip as a valid pattern: %v", test.query, err)
		}
	}
}

func TestPatternTextErrorsAndEscapesIdentifiers(t *testing.T) {
	for name, pattern := range map[string]Pattern{
		"empty":       {},
		"even":        {Elements: []PatternElem{NodeElem{}, RelElem{Dir: DirOutgoing}}},
		"starts-rel":  {Elements: []PatternElem{RelElem{Dir: DirOutgoing}, NodeElem{}}},
		"unsupported": {Elements: []PatternElem{unsupportedPatternElem{}}},
	} {
		if _, err := PatternText(pattern); err == nil {
			t.Errorf("PatternText(%s) accepted malformed pattern", name)
		}
	}
	got, err := PatternText(Pattern{PathVar: "p`x", Elements: []PatternElem{
		NodeElem{Var: "n`x", DynamicLabels: []Expr{ParamExpr{Name: "labels"}}},
		RelElem{Dir: DirIncoming, Var: "r", Types: []string{"T`ype"}, VarLength: true, MinHops: 1, MaxHops: -1},
		NodeElem{Var: "m"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got, "`p``x` = (`n``x`:$($labels))<-[`r`:`T``ype`]-+(`m`)") {
		t.Errorf("escaped/dynamic incoming pattern = %q", got)
	}
	if _, err := Parse("MATCH " + got + " RETURN 1"); err != nil {
		t.Errorf("rendered incoming quantified pattern did not parse: %v", err)
	}
}

func TestQuantifiedPathRejectsLegacyVariableLengthRelationshipsDuringParsing(t *testing.T) {
	for _, query := range []string{
		`MATCH ((a)-[r:R*]->(b))+ RETURN a`,
		`MATCH ((a)-[r:R*1..2]->(b)){1,3} RETURN a`,
	} {
		if _, err := Parse(query); err == nil || !strings.Contains(err.Error(), "variable-length relationships cannot be part of a quantified path pattern") {
			t.Errorf("Parse(%q) = %v, want parse-time quantified-path syntax error", query, err)
		}
	}
	for _, query := range []string{
		`MATCH (a)-[r:R*1..2]->(b) RETURN a`,
		`MATCH ((a)-[r:R]->(b)){1,3} RETURN a`,
	} {
		if _, err := Parse(query); err != nil {
			t.Errorf("Parse(%q) rejected a supported relationship form: %v", query, err)
		}
	}
}

func TestContainsLegacyVariableLengthRelationshipInNestedPattern(t *testing.T) {
	legacyRelationship := Pattern{Elements: []PatternElem{RelElem{VarLength: true}}}
	for name, pattern := range map[string]Pattern{
		"quantified child": {Quantified: &QuantifiedPattern{Pattern: legacyRelationship}},
		"prefix":           {Prefix: &legacyRelationship},
	} {
		t.Run(name, func(t *testing.T) {
			if !containsLegacyVariableLengthRelationship(pattern) {
				t.Fatal("nested legacy variable-length relationship was not detected")
			}
		})
	}
}
