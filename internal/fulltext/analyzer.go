// Package fulltext finds texts like a full-text index of Neo4j: it analyzes
// texts, parses queries and scores the results.
//
// It is written from the documented syntax of Lucene queries and from the
// observed results of Neo4j. It contains no code of either.
package fulltext

import (
	"slices"
	"strings"
	"unicode"
)

// Token is a term of a text.
type Token struct {
	Text     string
	Position int // counts the removed stop words too
}

// analyzer turns a text into terms.
type analyzer struct {
	split     func(string) []string
	keepCase  bool
	fold      func(string) string // after the change to lower case
	stopWords map[string]bool
	stem      func(string) string
}

var languages = []string{
	"arabic", "armenian", "basque", "brazilian", "bulgarian", "catalan", "cjk", "czech", "danish", "dutch",
	"finnish", "galician", "greek", "hindi", "hungarian", "indonesian", "irish", "latvian", "lithuanian",
	"norwegian", "persian", "portuguese", "romanian", "russian", "sorani", "swedish", "thai", "turkish",
}

var analyzers = func() map[string]analyzer {
	english := words(englishStopWords)
	all := map[string]analyzer{
		"standard-no-stop-words": {split: splitWords},
		"standard":               {split: splitWords, stopWords: english},
		"standard-folding":       {split: splitWords, fold: foldToASCII, stopWords: english},
		"english":                {split: splitWords, fold: removePossessive, stopWords: english, stem: porterStem},
		"classic":                {split: splitClassic, stopWords: english},
		"stop":                   {split: splitLetters, stopWords: english},
		"simple":                 {split: splitLetters},
		"whitespace":             {split: splitJavaWhitespace, keepCase: true},
		"unicode_whitespace":     {split: strings.Fields, keepCase: true},
		"keyword":                {split: func(text string) []string { return []string{text} }, keepCase: true},
		"german":                 {split: splitWords, stopWords: words(germanStopWords), stem: folded(germanLightStem)},
		"french":                 {split: splitWords, stopWords: words(frenchStopWords), stem: folded(frenchLightStem)},
		"italian":                {split: splitWords, stopWords: words(italianStopWords), stem: folded(italianLightStem)},
		"spanish":                {split: splitWords, stopWords: words(spanishStopWords), stem: folded(spanishLightStem)},
	}
	for _, name := range []string{"url", "email", "url_or_email"} {
		all[name] = analyzer{split: splitAddresses, stopWords: english}
	}
	for _, name := range languages {
		all[name] = analyzer{split: splitWords}
	}
	return all
}()

var analyzerNames = func() []string {
	names := make([]string, 0, len(analyzers))
	for name := range analyzers {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}()

// DefaultAnalyzer is the analyzer of an index that names none.
const DefaultAnalyzer = "standard-no-stop-words"

// AnalyzerNames returns the names of the analyzers in alphabetical order.
func AnalyzerNames() []string { return slices.Clone(analyzerNames) }

// IsAnalyzer tells if there is an analyzer with a name.
func IsAnalyzer(name string) bool {
	_, found := analyzers[name]
	return found
}

// StopWords returns the words that an analyzer leaves out, in alphabetical
// order.
func StopWords(name string) []string {
	stopWords := analyzers[name].stopWords
	list := make([]string, 0, len(stopWords))
	for word := range stopWords {
		list = append(list, word)
	}
	slices.Sort(list)
	return list
}

func analyzerNamed(name string) analyzer {
	if found, ok := analyzers[name]; ok {
		return found
	}
	return analyzers[DefaultAnalyzer]
}

// Analyze returns the terms of a text.
func Analyze(name, text string) []Token {
	tokens, _ := analyzerNamed(name).analyze(text, 0)
	return tokens
}

// analyze returns the terms of a text, whose first word has the given
// position, and the position after its last word.
func (a analyzer) analyze(text string, position int) ([]Token, int) {
	var tokens []Token
	for _, word := range a.split(text) {
		word = a.normalize(word) // the keyword of an empty text is a term too
		if !a.stopWords[word] {
			if a.stem != nil {
				word = a.stem(word)
			}
			tokens = append(tokens, Token{word, position})
		}
		position++
	}
	return tokens, position
}

// normalize does what the analyzer does with each character. The patterns of
// a query are not analyzed further.
func (a analyzer) normalize(text string) string {
	if !a.keepCase {
		text = strings.Map(unicode.ToLower, text)
	}
	if a.fold != nil {
		text = a.fold(text)
	}
	return text
}

func words(list string) map[string]bool {
	set := map[string]bool{}
	for _, word := range strings.Fields(list) {
		set[word] = true
	}
	return set
}
