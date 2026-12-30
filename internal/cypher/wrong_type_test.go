package cypher

import (
	"errors"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// Each letter is what Neo4j 5.26 answers for one of the values: a type error
// (T), an argument error (A), a failed call (C), or a result (.).
func TestWrongTypesAreTypeErrors(t *testing.T) {
	const mixed = ", 'x', 1, [2], true, {b: 1}"
	values := []string{"1", "1.5", "'a'", "true", "[1]", "{a:1}", "date('2020-01-01')", "duration('P1D')", "point({x:1,y:2})"}
	for _, test := range []struct{ other, expression, want string }{
		{"null", "abs(v)", "..TTTTTTT"},
		{"null", "acos(v)", "..TTTTTTT"},
		{"null", "asin(v)", "..TTTTTTT"},
		{"null", "atan(v)", "..TTTTTTT"},
		{"null", "ceil(v)", "..TTTTTTT"},
		{"null", "cos(v)", "..TTTTTTT"},
		{"null", "cot(v)", "..TTTTTTT"},
		{"null", "degrees(v)", "..TTTTTTT"},
		{"null", "exp(v)", "..TTTTTTT"},
		{"null", "floor(v)", "..TTTTTTT"},
		{"null", "haversin(v)", "..TTTTTTT"},
		{"null", "isNaN(v)", "..TTTTTTT"},
		{"null", "log(v)", "..TTTTTTT"},
		{"null", "log10(v)", "..TTTTTTT"},
		{"null", "radians(v)", "..TTTTTTT"},
		{"null", "round(v)", "..TTTTTTT"},
		{"null", "sign(v)", "..TTTTTTT"},
		{"null", "sin(v)", "..TTTTTTT"},
		{"null", "sqrt(v)", "..TTTTTTT"},
		{"null", "tan(v)", "..TTTTTTT"},
		{"null", "toFloat(v)", "...TTTTTT"},
		{"null", "toInteger(v)", "....TTTTT"},
		{"null", "toBoolean(v)", ".T..TTTTT"},
		{"null", "toFloatList(v)", "TTTT.TTTT"},
		{"null", "toIntegerList(v)", "TTTT.TTTT"},
		{"null", "toBooleanList(v)", "TTTT.TTTT"},
		{"null", "toStringList(v)", "TTTT.TTTT"},
		{"null", "size(v)", "TT.T.TTTT"},
		{"null", "length(v)", "TTTTTTTTT"},
		{"null", "head(v)", "TTTT.TTTT"},
		{"null", "last(v)", "TTTT.TTTT"},
		{"null", "reverse(v)", "TT.T.TTTT"},
		{"null", "keys(v)", "TTTTT.TTT"},
		{"null", "labels(v)", "TTTTTTTTT"},
		{"null", "type(v)", "TTTTTTTTT"},
		{"null", "id(v)", "TTTTTTTTT"},
		{"null", "elementId(v)", "TTTTTTTTT"},
		{"null", "properties(v)", "TTTTT.TTT"},
		{"null", "nodes(v)", "TTTTTTTTT"},
		{"null", "relationships(v)", "TTTTTTTTT"},
		{"null", "startNode(v)", "TTTTTTTTT"},
		{"null", "endNode(v)", "TTTTTTTTT"},
		{"null", "isEmpty(v)", "TT.T..TTT"},
		{"null", "char_length(v)", "TT.TTTTTT"},
		{"null", "character_length(v)", "TT.TTTTTT"},
		{"null", "lower(v)", "TT.TTTTTT"},
		{"null", "upper(v)", "TT.TTTTTT"},
		{"null", "toLower(v)", "TT.TTTTTT"},
		{"null", "toUpper(v)", "TT.TTTTTT"},
		{"null", "trim(v)", "TT.TTTTTT"},
		{"null", "ltrim(v)", "TT.TTTTTT"},
		{"null", "rtrim(v)", "TT.TTTTTT"},
		{"null", "btrim(v)", "TT.TTTTTT"},
		{"null", "normalize(v)", "TT.TTTTTT"},
		{"null", "sum(v)", "..TTTTT.T"},
		{"null", "avg(v)", "..TTTTT.T"},
		{"null", "stDev(v)", "..TTTTTTT"},
		{"null", "stDevP(v)", "..TTTTTTT"},
		{"null", "point(v)", "TTTTTATTT"},
		{"null", "left(v,1)", "TT.TTTTTT"},
		{"null", "right(v,1)", "TT.TTTTTT"},
		{"null", "split(v,',')", "TT.TTTTTT"},
		{"null", "split('a,b',v)", "TT.TTTTTT"},
		{"null", "atan2(v,2)", "..TTTTTTT"},
		{"null", "atan2(1,v)", "..TTTTTTT"},
		{"null", "percentileCont(v,0.5)", "..TTTTTTT"},
		{"null", "percentileCont(1,v)", ".ATTTTTTT"},
		{"null", "percentileDisc(v,0.5)", "..TTTTTTT"},
		{"null", "percentileDisc(1,v)", ".ATTTTTTT"},
		{"null", "substring(v,1)", "TT.TTTTTT"},
		{"null", "replace(v,'b','c')", "TT.TTTTTT"},
		{"null", "replace('abc',v,'c')", "TT.TTTTTT"},
		{"null", "replace('abc','b',v)", "TT.TTTTTT"},
		{"null", "round(v,1)", "..TTTTTTT"},
		{"null", "round(1.55,v)", "..TTTTTTT"},
		{"null", "vector.similarity.cosine(v,[1.0])", "TTTT.TTTT"},
		{"null", "vector.similarity.cosine([1.0],v)", "TTTT.TTTT"},
		{"null", "duration.between(v,date('2020-01-02'))", "CCCCCC.CC"},
		{"null", "duration.between(date('2020-01-01'),v)", "CCCCCC.CC"},
		{"null", "duration.inDays(v,date('2020-01-02'))", "CCCCCC.CC"},
		{"null", "duration.inDays(date('2020-01-01'),v)", "CCCCCC.CC"},
		{"1", "w + v", "...T.TTTT"},
		{"1.5", "w + v", "...T.TTTT"},
		{"'a'", "w + v", ".....T..."},
		{"true", "w + v", "TT.T.TTTT"},
		{"{a:1}", "w + v", "TTTT.TTTT"},
		{"date('2020-01-01')", "w + v", "TT.T.TT.T"},
		{"point({x:1,y:2})", "w + v", "TT.T.TTTT"},
		{"1", "w - v", "..TTTTTTT"},
		{"1.5", "w - v", "..TTTTTTT"},
		{"'a'", "w - v", "TTTTTTTTT"},
		{"true", "w - v", "TTTTTTTTT"},
		{"[1]", "w - v", "TTTTTTTTT"},
		{"{a:1}", "w - v", "TTTTTTTTT"},
		{"date('2020-01-01')", "w - v", "TTTTTTT.T"},
		{"duration('P1D')", "w - v", "TTTTTTT.T"},
		{"point({x:1,y:2})", "w - v", "TTTTTTTTT"},
		{"1", "w * v", "..TTTTT.T"},
		{"1.5", "w * v", "..TTTTT.T"},
		{"'a'", "w * v", "TTTTTTTTT"},
		{"true", "w * v", "TTTTTTTTT"},
		{"[1]", "w * v", "TTTTTTTTT"},
		{"{a:1}", "w * v", "TTTTTTTTT"},
		{"date('2020-01-01')", "w * v", "TTTTTTTTT"},
		{"duration('P1D')", "w * v", "..TTTTTTT"},
		{"point({x:1,y:2})", "w * v", "TTTTTTTTT"},
		{"1", "w / v", "..TTTTTTT"},
		{"1.5", "w / v", "..TTTTTTT"},
		{"'a'", "w / v", "TTTTTTTTT"},
		{"true", "w / v", "TTTTTTTTT"},
		{"[1]", "w / v", "TTTTTTTTT"},
		{"{a:1}", "w / v", "TTTTTTTTT"},
		{"date('2020-01-01')", "w / v", "TTTTTTTTT"},
		{"duration('P1D')", "w / v", "..TTTTTTT"},
		{"point({x:1,y:2})", "w / v", "TTTTTTTTT"},
		{"1", "w % v", "..TTTTTTT"},
		{"1.5", "w % v", "..TTTTTTT"},
		{"'a'", "w % v", "TTTTTTTTT"},
		{"true", "w % v", "TTTTTTTTT"},
		{"[1]", "w % v", "TTTTTTTTT"},
		{"{a:1}", "w % v", "TTTTTTTTT"},
		{"date('2020-01-01')", "w % v", "TTTTTTTTT"},
		{"duration('P1D')", "w % v", "TTTTTTTTT"},
		{"point({x:1,y:2})", "w % v", "TTTTTTTTT"},
		{"1", "w ^ v", "..TTTTTTT"},
		{"1.5", "w ^ v", "..TTTTTTT"},
		{"'a'", "w ^ v", "TTTTTTTTT"},
		{"true", "w ^ v", "TTTTTTTTT"},
		{"[1]", "w ^ v", "TTTTTTTTT"},
		{"{a:1}", "w ^ v", "TTTTTTTTT"},
		{"date('2020-01-01')", "w ^ v", "TTTTTTTTT"},
		{"duration('P1D')", "w ^ v", "TTTTTTTTT"},
		{"point({x:1,y:2})", "w ^ v", "TTTTTTTTT"},
		{"'a'", "w =~ v", "TT.TTTTTT"},
		{"1", "w || v", "TTTTTTTTT"},
		{"1.5", "w || v", "TTTTTTTTT"},
		{"'a'", "w || v", "TT.TTTTTT"},
		{"true", "w || v", "TTTTTTTTT"},
		{"[1]", "w || v", "TTTT.TTTT"},
		{"{a:1}", "w || v", "TTTTTTTTT"},
		{"date('2020-01-01')", "w || v", "TTTTTTTTT"},
		{"duration('P1D')", "w || v", "TTTTTTTTT"},
		{"point({x:1,y:2})", "w || v", "TTTTTTTTT"},
	} {
		got := ""
		for _, value := range values {
			// The other elements hide the type of v until the query runs.
			_, err := Exec(graph.New(), mustParse(t, "UNWIND ["+value+mixed+"] AS v UNWIND ["+test.other+mixed+
				"] AS w WITH v, w LIMIT 1 RETURN "+test.expression+" AS a"))
			got += errorLetter(err)
		}
		if got != test.want {
			t.Errorf("w = %s, %s: got %s, want %s", test.other, test.expression, got, test.want)
		}
	}
}

func TestConcatenationOfValuesWithUnknownTypes(t *testing.T) {
	result, err := Exec(graph.New(), mustParse(t, "UNWIND ['a', 1] AS v WITH v LIMIT 1 RETURN v || 'b'"))
	if err != nil || result.RawRows[0][0] != "ab" {
		t.Fatalf("got %v, %v", result, err)
	}
}

// Where the type is known, the query is wrong before it runs.
func TestLiteralsOfWrongTypesAreSyntaxErrors(t *testing.T) {
	for _, expression := range []string{"'abc'[0]", "'a' + {b: 1}", "{a: 1} + {b: 1}", "1 || 'a'", "1 AND true",
		"abs('a')", "sum([1, 2])", "-'a'", "NOT 1", "CASE WHEN 1 THEN 2 END", "[1, 2]['a']", "1 - true", "size(1)"} {
		if got := temporalOutcome(t, expression); got != "SyntaxError" {
			t.Errorf("%s: got %s", expression, got)
		}
	}
}

func errorLetter(err error) string {
	var typ *TypeError
	var argument *ArgumentError
	var call *CallError
	switch {
	case err == nil:
		return "."
	case errors.As(err, &typ):
		return "T"
	case errors.As(err, &argument):
		return "A"
	case errors.As(err, &call):
		return "C"
	}
	return "?"
}
