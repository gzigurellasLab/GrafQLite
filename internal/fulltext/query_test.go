package fulltext

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"
)

var (
	//go:embed testdata/documents.jsonl
	documents []byte
	// observedQueries has the names of the documents that Neo4j finds, and
	// their scores.
	//go:embed testdata/queries.jsonl
	observedQueries []byte
)

func decode[T any](t *testing.T, lines []byte) []T {
	t.Helper()
	var all []T
	for decoder := json.NewDecoder(bytes.NewReader(lines)); decoder.More(); {
		var one T
		if err := decoder.Decode(&one); err != nil {
			t.Fatal(err)
		}
		all = append(all, one)
	}
	return all
}

func TestQueriesOfNeo4j(t *testing.T) {
	all := decode[map[string]any](t, documents)
	for _, observed := range decode[struct {
		Analyzer, Query string
		Fields          []string
		Hits            map[string]float64
		Fails           bool
	}](t, observedQueries) {
		query, err := Parse(observed.Query, observed.Analyzer, observed.Fields)
		if err != nil || observed.Fails {
			if err == nil || !observed.Fails {
				t.Errorf("%s: got error %v, want one: %v", observed.Query, err, observed.Fails)
			}
			continue
		}
		x := NewIndex(observed.Analyzer, observed.Fields)
		var names []string
		for _, document := range all {
			if x.Add(func(field string) any { return document[field] }) {
				names = append(names, document["name"].(string))
			}
		}
		got := map[string]float64{}
		for _, hit := range x.Search(query) {
			got[names[hit.Document]] = hit.Score
		}
		same := len(got) == len(observed.Hits)
		for name, score := range observed.Hits {
			if found, ok := got[name]; !ok || math.Abs(found-score) > 1e-6 {
				same = false
			}
		}
		if !same {
			t.Errorf("%s: %s\n got %v\nwant %v", observed.Analyzer, observed.Query, got, observed.Hits)
		}
	}
}

func TestRegexpOperators(t *testing.T) {
	for _, test := range []struct {
		pattern   string
		matches   string // separated by spaces
		different string
	}{
		{"a|bc|d", "a bc d", "ab b"},
		{"a{2}", "aa", "a aaa"},
		{"a{2,}", "aa aaaa", "a"},
		{"a{1,2}b", "ab aab", "b aaab"},
		{"(ab)+", "ab abab", "aba"},
		{"(ab|a)(bc|c)", "abc abbc ac", "ab"},
		{"[a-c^]+", "abc ^", "d"},
		{"[^a-c]+", "xyz", "xa"},
		{`[\d-]+`, "1-2", "a"},
		{`\D+`, "ab", "a1"},
		{`a\.b`, "a.b", "axb"},
		{`"a.b"c`, "a.bc", "axbc"},
		{"<5-12>", "5 12 007", "4 13 a"},
		{"<05-12>", "05 12", "5 13"},
		{"a@", "a abc", "ba"},
		{"a#?", "a", "ab"},
		{"a()b", "ab", "b"},
		{"~a", "~a", "b"},
		{"(a*)*b", "b aab", "a"},
		{"a.*&.*b&...", "aab acb", "ab aaab"},
	} {
		matches, err := parseRegexp(test.pattern)
		if err != nil {
			t.Errorf("%s: %v", test.pattern, err)
			continue
		}
		for _, term := range strings.Fields(test.matches) {
			if !matches(term) {
				t.Errorf("%s does not match %s", test.pattern, term)
			}
		}
		for _, term := range strings.Fields(test.different) {
			if matches(term) {
				t.Errorf("%s matches %s", test.pattern, term)
			}
		}
	}
	for _, pattern := range []string{"a|", "a&", "(a", "a{", "a{2", "a{3,2}", "a{,2}", "[a", "[b-a]", `"a`, "<1", "<a-b>", "a)", `\`, "a{99999999999}"} {
		if _, err := parseRegexp(pattern); err == nil {
			t.Errorf("%s has no error", pattern)
		}
	}
}

func TestPatternsWithManyWildcardsAreFast(t *testing.T) {
	start := time.Now()
	term := strings.Repeat("a", 255)
	if parsePattern(strings.Repeat("*a", 100) + "b")(term) {
		t.Error("the pattern matches")
	}
	for _, pattern := range []string{strings.Repeat("(a*)*", 50) + "b", "((a{1000}){1000}){1000}", "(){2147483647}b"} {
		matches, err := parseRegexp(pattern)
		if err != nil || matches(term) {
			t.Errorf("%s: %v", pattern, err)
		}
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Errorf("took %v", elapsed)
	}
}

func TestDeepQueriesFail(t *testing.T) {
	for _, text := range []string{
		strings.Repeat("(", 1_000_000) + "a" + strings.Repeat(")", 1_000_000),
		"/" + strings.Repeat("(", 1_000_000) + "a" + strings.Repeat(")", 1_000_000) + "/",
	} {
		if _, err := Parse(text, "", []string{"title"}); err == nil {
			t.Error("a query with a million parentheses has no error")
		}
	}
}

func TestEditDistance(t *testing.T) {
	for _, test := range []struct {
		a, b string
		want int
	}{{"matrix", "matrix", 0}, {"matrix", "matirx", 1}, {"matrix", "mattrix", 1}, {"", "ab", 2}, {"ab", "", 2}, {"abc", "xyz", 3}, {"ca", "abc", 3}, {"a", "abcd", 3}} {
		if got := editDistance([]rune(test.a), []rune(test.b), 2); got != test.want {
			t.Errorf("%s to %s: got %d, want %d", test.a, test.b, got, test.want)
		}
	}
}

func FuzzParse(f *testing.F) {
	for _, seed := range []string{`a AND (b "c d"~2)^3`, `title:[a TO *} /x[^y]&z<1-3>/`, `+a* -b~ \u0061 {"a" TO b]`} {
		f.Add(seed)
	}
	f.Fuzz(func(_ *testing.T, text string) {
		x := indexOf("", "the matrix a b", "real 1999 steel")
		if query, err := Parse(text, "", []string{"title"}); err == nil {
			x.Search(query)
		}
	})
}
