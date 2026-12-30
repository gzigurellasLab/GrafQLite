package fulltext

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

// observedTerms has, for some texts, the terms in the index of Neo4j. They
// were found with a query for each part of the text, so a term that is no part
// of it, such as a changed stem, is not in the list.
//
//go:embed testdata/terms.jsonl
var observedTerms []byte

func TestTermsOfNeo4j(t *testing.T) {
	lines := json.NewDecoder(bytes.NewReader(observedTerms))
	for lines.More() {
		var observed struct {
			Analyzer, Text string
			Terms          []string
		}
		if err := lines.Decode(&observed); err != nil {
			t.Fatal(err)
		}
		got := []string{}
		for _, token := range Analyze(observed.Analyzer, observed.Text) {
			if strings.Contains(observed.Text, token.Text) || strings.Contains(strings.ToLower(observed.Text), token.Text) {
				got = append(got, token.Text)
			}
		}
		slices.Sort(got)
		slices.Sort(observed.Terms)
		if got = slices.Compact(got); !slices.Equal(got, observed.Terms) {
			t.Errorf("%s: %q\n got %q\nwant %q", observed.Analyzer, observed.Text, got, observed.Terms)
		}
	}
}

func TestPorterStem(t *testing.T) {
	for word, want := range map[string]string{
		"caresses": "caress", "ponies": "poni", "ties": "ti", "caress": "caress", "cats": "cat",
		"feed": "feed", "agreed": "agre", "plastered": "plaster", "bled": "bled", "motoring": "motor", "sing": "sing",
		"conflated": "conflat", "troubled": "troubl", "sized": "size", "hopping": "hop", "tanned": "tan",
		"falling": "fall", "hissing": "hiss", "fizzed": "fizz", "failing": "fail", "filing": "file",
		"happy": "happi", "sky": "sky",
		"relational": "relat", "conditional": "condit", "rational": "ration", "valenci": "valenc", "digitizer": "digit",
		"radicalli": "radic", "differentli": "differ", "vileli": "vile", "analogousli": "analog",
		"vietnamization": "vietnam", "predication": "predic", "operator": "oper", "feudalism": "feudal",
		"decisiveness": "decis", "hopefulness": "hope", "callousness": "callous", "formaliti": "formal",
		"sensitiviti": "sensit", "sensibiliti": "sensibl",
		"triplicate": "triplic", "formative": "form", "formalize": "formal", "electriciti": "electr",
		"electrical": "electr", "hopeful": "hope", "goodness": "good",
		"revival": "reviv", "allowance": "allow", "inference": "infer", "airliner": "airlin", "gyroscopic": "gyroscop",
		"adjustable": "adjust", "defensible": "defens", "irritant": "irrit", "replacement": "replac",
		"adjustment": "adjust", "dependent": "depend", "adoption": "adopt", "homologou": "homolog",
		"communism": "commun", "activate": "activ", "angulariti": "angular", "homologous": "homolog",
		"effective": "effect", "bowdlerize": "bowdler",
		"probate": "probat", "rate": "rate", "cease": "ceas", "controll": "control", "roll": "roll",
		"is": "is", "generalizations": "gener", "naïvely": "naïv",
	} {
		if got := porterStem(word); got != want {
			t.Errorf("%s: got %s, want %s", word, got, want)
		}
	}
}

// observedStems has words and the terms that the index of Neo4j has for them.
//
//go:embed testdata/stems.jsonl
var observedStems []byte

func TestStemsOfNeo4j(t *testing.T) {
	for _, observed := range decode[struct {
		Analyzer, Word string
		Terms          []string
	}](t, observedStems) {
		got := []string{}
		for _, token := range Analyze(observed.Analyzer, observed.Word) {
			got = append(got, token.Text)
		}
		if !slices.Equal(got, observed.Terms) {
			t.Errorf("%s: %s: got %q, want %q", observed.Analyzer, observed.Word, got, observed.Terms)
		}
	}
}

func TestEveryAnalyzerHasADescription(t *testing.T) {
	for _, name := range AnalyzerNames() {
		if Description(name) == "" {
			t.Errorf("%s has none", name)
		}
	}
	if got := len(AnalyzerNames()); got != 45 {
		t.Errorf("got %d analyzers, want 45", got)
	}
	if got := StopWords("dutch"); len(got) != 0 {
		t.Errorf("got the stop words %q for Dutch, which Neo4j does not list", got)
	}
}
