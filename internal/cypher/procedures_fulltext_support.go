package cypher

import (
	"fmt"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
	"math"
	"math/bits"
	"sort"
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

func fulltextTerms(query string) []string {
	parts := strings.FieldsFunc(strings.ToLower(query), func(r rune) bool { return unicode.IsSpace(r) || unicode.IsPunct(r) })
	terms := make([]string, 0, len(parts))
	for _, part := range parts {
		if part != "" {
			terms = append(terms, part)
		}
	}
	return terms
}

func fulltextQueryOptions(args []any, defaultAnalyzer string) (skip, limit int, analyzer string, err error) {
	limit = -1
	analyzer = defaultAnalyzer
	if len(args) < 3 || args[2] == nil {
		return
	}
	options, ok := args[2].(map[string]any)
	if !ok {
		err = fmt.Errorf("full-text query options must be a map")
		return
	}
	if value, present := options["skip"]; present {
		var valid bool
		skip64, valid := toInt64(value)
		if !valid || skip64 < 0 {
			err = fmt.Errorf("full-text query option skip must be a non-negative integer")
			return
		}
		skip = int(skip64)
	}
	if value, present := options["limit"]; present {
		var valid bool
		limit64, valid := toInt64(value)
		if !valid || limit64 < 0 {
			err = fmt.Errorf("full-text query option limit must be a non-negative integer")
			return
		}
		limit = int(limit64)
	}
	if value, present := options["analyzer"]; present {
		var valid bool
		analyzer, valid = value.(string)
		if !valid || analyzer == "" {
			err = fmt.Errorf("full-text query option analyzer must be a non-empty string")
			return
		}
		if !IsKnownFulltextAnalyzer(analyzer) {
			err = fmt.Errorf("full-text query option analyzer %q is not available", analyzer)
			return
		}
	}
	return
}

func fulltextWindow(length, skip, limit int) (start, end int) {
	start = skip
	if start > length {
		start = length
	}
	end = length
	if limit >= 0 && limit < end-start {
		end = start + limit
	}
	return
}

// fulltextBM25Score computes the BM25 score exposed by Neo4j's Lucene
// full-text procedure. Lucene stores field length as an 8-bit SmallFloat norm;
// reproducing that quantization is important because it affects the absolute
// score, not only ranking. The implementation stays self-contained and does
// not link against Lucene.
func fulltextBM25Score(text string, terms []string, analyzer string, corpus []string) float64 {
	document := fulltextTermsForAnalyzer(text, analyzer)
	if len(document) == 0 || len(terms) == 0 || len(corpus) == 0 {
		return 0
	}
	frequencies := make(map[string]int, len(document))
	for _, token := range document {
		frequencies[token]++
	}
	averageLength := float32(0)
	documentFrequency := make(map[string]int, len(terms))
	analyzedCorpus := make([][]string, 0, len(corpus))
	for _, candidate := range corpus {
		tokens := fulltextTermsForAnalyzer(candidate, analyzer)
		if len(tokens) == 0 {
			// Lucene does not create a field entry for a document whose
			// analyzer emits only stopwords. Such documents therefore do
			// not contribute to docCount, avgdl, or term statistics.
			continue
		}
		analyzedCorpus = append(analyzedCorpus, tokens)
		averageLength += float32(len(tokens))
		seen := make(map[string]struct{}, len(tokens))
		for _, token := range tokens {
			seen[token] = struct{}{}
		}
		for _, term := range terms {
			if _, ok := seen[term]; ok {
				documentFrequency[term]++
			}
		}
	}
	if len(analyzedCorpus) == 0 {
		return 0
	}
	averageLength /= float32(len(analyzedCorpus))
	if averageLength == 0 {
		return 0
	}
	const k1 float32 = 1.2
	const b float32 = 0.75
	// Lucene's BM25Similarity uses a float32 idf and a quantized field-length
	// norm. Keep the arithmetic in float32 as well so the observable score
	// matches the JVM implementation rather than a mathematically equivalent
	// float64 calculation.
	score := float32(0)
	for _, term := range terms {
		tf := frequencies[term]
		if tf == 0 {
			continue
		}
		df := float32(documentFrequency[term])
		idf := float32(math.Log(1 + (float64(len(analyzedCorpus))-float64(df)+0.5)/(float64(df)+0.5)))
		length := float32(luceneBM25NormLength(len(document)))
		normInverse := float32(1) / (k1 * ((1 - b) + b*length/averageLength))
		// This is Lucene's monotonic form of tf/(tf + norm):
		// weight - weight/(1 + freq*normInverse).
		weight := idf
		freq := float32(tf)
		score += weight - weight/(1+freq*normInverse)
	}
	return float64(score)
}

// luceneBM25NormLength mirrors SmallFloat.intToByte4 followed by
// SmallFloat.byte4ToInt. Values below 24 are represented exactly; larger
// values use Lucene's four-bit mantissa integer encoding.
func luceneBM25NormLength(length int) int {
	if length < 0 {
		return 0
	}
	const freeValues = 24 // 255 - longToInt4(math.MaxInt32)
	if length < freeValues {
		return length
	}
	encoded := freeValues + luceneLongToInt4(length-freeValues)
	return freeValues + luceneInt4ToLong(encoded-freeValues)
}

func luceneLongToInt4(value int) int {
	if value < 16 {
		return value
	}
	shift := bits.Len(uint(value)) - 4
	encoded := (value >> shift) & 0x07
	return encoded | ((shift + 1) << 3)
}

func luceneInt4ToLong(value int) int {
	bits := value & 0x07
	shift := (value >> 3) - 1
	if shift == -1 {
		return bits
	}
	return (bits | 0x08) << shift
}

func fulltextTermsForAnalyzer(query, analyzer string) []string {
	if analyzer == "keyword" {
		return []string{strings.TrimSpace(strings.ToLower(query))}
	}
	if fulltextUsesWhitespaceMatching(analyzer) {
		parts := strings.Fields(strings.ToLower(query))
		return append([]string(nil), parts...)
	}
	terms := fulltextTerms(query)
	if fulltextUsesStopWords(analyzer) {
		terms = filterFulltextStopWords(terms, analyzer)
	}
	if fulltextUsesEnglishStemming(analyzer) || fulltextUsesLocalizedStemming(analyzer) {
		for i, term := range terms {
			if fulltextUsesEnglishStemming(analyzer) {
				terms[i] = englishStem(term)
			} else {
				terms[i] = localizedFulltextStem(term, analyzer)
			}
		}
	}
	return terms
}

var englishFulltextStopWords = map[string]struct{}{
	"a": {}, "an": {}, "and": {}, "are": {}, "as": {}, "at": {}, "be": {}, "but": {},
	"by": {}, "for": {}, "if": {}, "in": {}, "into": {}, "is": {}, "it": {}, "no": {},
	"not": {}, "of": {}, "on": {}, "or": {}, "such": {}, "that": {}, "the": {}, "their": {},
	"then": {}, "there": {}, "these": {}, "they": {}, "this": {}, "to": {}, "was": {},
	"will": {}, "with": {},
}

// These are the high-frequency stopwords used by the corresponding Lucene
// language analyzers.  They cover the stable query/indexing contract without
// pretending that gql has reproduced every version-specific Lucene list.
var localizedFulltextStopWords = map[string]map[string]struct{}{
	"german":  {"aber": {}, "alle": {}, "auch": {}, "auf": {}, "aus": {}, "bei": {}, "bin": {}, "bis": {}, "da": {}, "der": {}, "die": {}, "dies": {}, "ein": {}, "eine": {}, "für": {}, "im": {}, "in": {}, "ist": {}, "mit": {}, "nach": {}, "nicht": {}, "oder": {}, "sich": {}, "sie": {}, "und": {}, "von": {}, "war": {}, "was": {}, "wie": {}, "zu": {}},
	"french":  {"au": {}, "aux": {}, "avec": {}, "ce": {}, "ces": {}, "dans": {}, "de": {}, "des": {}, "du": {}, "elle": {}, "en": {}, "et": {}, "eux": {}, "il": {}, "je": {}, "la": {}, "le": {}, "les": {}, "leur": {}, "mais": {}, "me": {}, "même": {}, "ne": {}, "nos": {}, "notre": {}, "nous": {}, "on": {}, "ou": {}, "par": {}, "pas": {}, "pour": {}, "que": {}, "qui": {}, "se": {}, "sur": {}, "te": {}, "tu": {}, "un": {}, "une": {}, "vous": {}, "y": {}},
	"italian": {"al": {}, "alla": {}, "anche": {}, "che": {}, "chi": {}, "come": {}, "con": {}, "da": {}, "del": {}, "della": {}, "di": {}, "e": {}, "gli": {}, "ha": {}, "il": {}, "in": {}, "la": {}, "le": {}, "lo": {}, "ma": {}, "mi": {}, "nei": {}, "nel": {}, "non": {}, "o": {}, "per": {}, "più": {}, "si": {}, "sono": {}, "su": {}, "tra": {}, "un": {}, "una": {}, "uno": {}, "voi": {}},
	"spanish": {"a": {}, "al": {}, "como": {}, "con": {}, "de": {}, "del": {}, "desde": {}, "el": {}, "ella": {}, "en": {}, "entre": {}, "era": {}, "es": {}, "esta": {}, "este": {}, "la": {}, "las": {}, "le": {}, "lo": {}, "los": {}, "más": {}, "me": {}, "mi": {}, "no": {}, "nos": {}, "o": {}, "para": {}, "pero": {}, "por": {}, "que": {}, "se": {}, "sin": {}, "su": {}, "sus": {}, "te": {}, "tu": {}, "un": {}, "una": {}, "y": {}, "ya": {}},
}

func fulltextStopWordsForAnalyzer(analyzer string) []string {
	wordsSet := fulltextStopWordSet(analyzer)
	if len(wordsSet) == 0 {
		return nil
	}
	words := make([]string, 0, len(wordsSet))
	for word := range wordsSet {
		words = append(words, word)
	}
	sort.Strings(words)
	return words
}

func fulltextUsesEnglishStopWords(analyzer string) bool {
	switch analyzer {
	case "classic", "english", "standard", "standard-folding", "stop":
		return true
	default:
		return false
	}
}

func fulltextStopWordSet(analyzer string) map[string]struct{} {
	if fulltextUsesEnglishStopWords(analyzer) {
		return englishFulltextStopWords
	}
	return localizedFulltextStopWords[analyzer]
}

func fulltextUsesStopWords(analyzer string) bool { return len(fulltextStopWordSet(analyzer)) > 0 }

func filterFulltextStopWords(terms []string, analyzer string) []string {
	stopWords := fulltextStopWordSet(analyzer)
	filtered := make([]string, 0, len(terms))
	for _, term := range terms {
		if _, stop := stopWords[term]; !stop {
			filtered = append(filtered, term)
		}
	}
	return filtered
}

func fulltextTextForAnalyzer(text, analyzer string) string {
	terms := fulltextTerms(text)
	if fulltextUsesStopWords(analyzer) {
		terms = filterFulltextStopWords(terms, analyzer)
	}
	if fulltextUsesEnglishStemming(analyzer) || fulltextUsesLocalizedStemming(analyzer) {
		for i, term := range terms {
			if fulltextUsesEnglishStemming(analyzer) {
				terms[i] = englishStem(term)
			} else {
				terms[i] = localizedFulltextStem(term, analyzer)
			}
		}
	}
	if !fulltextUsesStopWords(analyzer) && !fulltextUsesEnglishStemming(analyzer) && !fulltextUsesLocalizedStemming(analyzer) {
		return text
	}
	return strings.Join(terms, " ")
}

func fulltextPropertyText(props map[string]any, names []string) string {
	var parts []string
	for _, name := range names {
		if value, ok := props[name].(string); ok {
			parts = append(parts, value)
		}
	}
	return strings.Join(parts, " ")
}

func fulltextMatchedTerms(text, query string, terms []string, analyzer string) int {
	if analyzer == "keyword" {
		if strings.EqualFold(strings.TrimSpace(text), strings.TrimSpace(query)) {
			return len(terms)
		}
		return 0
	}
	if fulltextUsesWhitespaceMatching(analyzer) {
		words := strings.Fields(strings.ToLower(fulltextTextForAnalyzer(text, analyzer)))
		matched := 0
		for _, term := range terms {
			for _, word := range words {
				if word == term {
					matched++
					break
				}
			}
		}
		return matched
	}
	if fulltextUsesTokenMatching(analyzer) {
		words := fulltextTerms(fulltextTextForAnalyzer(text, analyzer))
		matched := 0
		for _, term := range terms {
			for _, word := range words {
				if word == term {
					matched++
					break
				}
			}
		}
		return matched
	}
	lower := strings.ToLower(fulltextTextForAnalyzer(text, analyzer))
	matched := 0
	for _, term := range terms {
		if strings.Contains(lower, term) {
			matched++
		}
	}
	return matched
}

func fulltextUsesTokenMatching(analyzer string) bool {
	switch analyzer {
	case "keyword", "whitespace", "unicode_whitespace":
		return false
	}
	// Every catalogued Lucene analyzer tokenizes text.  Their language-specific
	// stopword/stemming filters are separate concerns; falling back to substring
	// matching here would make e.g. `graph` incorrectly match `graphology`.
	return analyzer == "" || IsKnownFulltextAnalyzer(analyzer)
}

func fulltextUsesEnglishStemming(analyzer string) bool { return analyzer == "english" }

func fulltextUsesLocalizedStemming(analyzer string) bool {
	switch analyzer {
	case "french", "german", "italian", "spanish":
		return true
	default:
		return false
	}
}

// localizedFulltextStem implements the small, deterministic light-stemming
// family used by Lucene's French, German, Italian and Spanish analyzers. It is
// deliberately kept local to gql: Lucene remains an optional compatibility
// oracle, never a runtime dependency.
func localizedFulltextStem(word, analyzer string) string {
	word = foldFulltextDiacritics(word)
	switch analyzer {
	case "german":
		return germanLightStem(word)
	case "french":
		return frenchLightStem(word)
	case "italian":
		return italianLightStem(word)
	case "spanish":
		return spanishLightStem(word)
	default:
		return word
	}
}

func foldFulltextDiacritics(word string) string {
	word = norm.NFD.String(strings.ToLower(word))
	var out strings.Builder
	out.Grow(len(word))
	for _, r := range word {
		if unicode.Is(unicode.Mn, r) {
			continue
		}
		if r == 'ß' {
			out.WriteString("ss")
			continue
		}
		out.WriteRune(r)
	}
	return out.String()
}

func germanLightStem(word string) string {
	if strings.HasSuffix(word, "ern") && len(word) > 5 {
		return word[:len(word)-3]
	}
	if len(word) > 4 && strings.HasSuffix(word, "em") || len(word) > 4 && strings.HasSuffix(word, "en") || len(word) > 4 && strings.HasSuffix(word, "er") || len(word) > 4 && strings.HasSuffix(word, "es") {
		return word[:len(word)-2]
	}
	if len(word) > 3 && strings.HasSuffix(word, "e") {
		return word[:len(word)-1]
	}
	if len(word) > 3 && strings.HasSuffix(word, "s") && germanSTEnding(word[len(word)-2]) {
		return word[:len(word)-1]
	}
	if len(word) > 5 && strings.HasSuffix(word, "est") {
		return word[:len(word)-3]
	}
	if len(word) > 4 && (strings.HasSuffix(word, "er") || strings.HasSuffix(word, "en")) {
		return word[:len(word)-2]
	}
	if len(word) > 4 && strings.HasSuffix(word, "st") && germanSTEnding(word[len(word)-3]) {
		return word[:len(word)-2]
	}
	return word
}

func germanSTEnding(ch byte) bool {
	return strings.ContainsRune("bdfghklmnt", rune(ch))
}

func frenchLightStem(word string) string {
	if len(word) > 5 && strings.HasSuffix(word, "x") {
		if len(word) > 4 && word[len(word)-3] == 'a' && word[len(word)-4] != 'e' {
			word = word[:len(word)-2] + "l" + word[len(word)-1:]
		}
		word = word[:len(word)-1]
	}
	if len(word) > 3 && strings.HasSuffix(word, "x") {
		word = word[:len(word)-1]
	}
	if len(word) > 3 && strings.HasSuffix(word, "s") {
		word = word[:len(word)-1]
	}
	if len(word) > 9 && strings.HasSuffix(word, "issement") {
		word = word[:len(word)-6]
		word = word[:len(word)-1] + "r"
		return frenchLightNorm(word)
	}
	if len(word) > 8 && strings.HasSuffix(word, "issant") {
		word = word[:len(word)-4]
		word = word[:len(word)-1] + "r"
		return frenchLightNorm(word)
	}
	if len(word) > 6 && strings.HasSuffix(word, "ement") {
		word = word[:len(word)-4]
		if len(word) > 3 && strings.HasSuffix(word, "ive") {
			word = word[:len(word)-2] + "f"
		}
		return frenchLightNorm(word)
	}
	if len(word) > 8 && strings.HasSuffix(word, "ation") {
		return frenchLightNorm(word[:len(word)-5])
	}
	if len(word) > 8 && strings.HasSuffix(word, "ition") {
		return frenchLightNorm(word[:len(word)-5])
	}
	return frenchLightNorm(word)
}

func frenchLightNorm(word string) string {
	if len(word) > 4 && strings.HasSuffix(word, "ie") {
		word = word[:len(word)-2]
	}
	if len(word) > 4 && strings.HasSuffix(word, "r") {
		word = word[:len(word)-1]
	}
	if len(word) > 4 && strings.HasSuffix(word, "e") {
		word = word[:len(word)-1]
	}
	if len(word) > 4 && strings.HasSuffix(word, "e") {
		word = word[:len(word)-1]
	}
	if len(word) > 5 && word[len(word)-1] == word[len(word)-2] {
		word = word[:len(word)-1]
	}
	return word
}

func italianLightStem(word string) string {
	if len(word) < 6 {
		return word
	}
	switch word[len(word)-1] {
	case 'e':
		if word[len(word)-2] == 'i' || word[len(word)-2] == 'h' {
			return word[:len(word)-2]
		}
		return word[:len(word)-1]
	case 'i':
		if word[len(word)-2] == 'h' || word[len(word)-2] == 'i' {
			return word[:len(word)-2]
		}
		return word[:len(word)-1]
	case 'a', 'o':
		if word[len(word)-2] == 'i' {
			return word[:len(word)-2]
		}
		return word[:len(word)-1]
	default:
		return word
	}
}

func spanishLightStem(word string) string {
	if len(word) < 5 {
		return word
	}
	switch word[len(word)-1] {
	case 'o', 'a', 'e':
		return word[:len(word)-1]
	case 's':
		if strings.HasSuffix(word, "eses") {
			return word[:len(word)-2]
		}
		if strings.HasSuffix(word, "ces") {
			return word[:len(word)-3] + "z"
		}
		if word[len(word)-2] == 'o' || word[len(word)-2] == 'a' || word[len(word)-2] == 'e' {
			return word[:len(word)-2]
		}
	}
	return word
}

// englishStem covers the suffix reductions used by the English analyzer for
// the common inflections that matter to the full-text query contract. It is
// deliberately applied after tokenization and stop-word removal.
func englishStem(word string) string {
	if len(word) <= 3 {
		return word
	}
	if strings.HasSuffix(word, "ies") && len(word) > 4 {
		return word[:len(word)-3] + "y"
	}
	if strings.HasSuffix(word, "ing") && len(word) > 5 {
		stem := word[:len(word)-3]
		if len(stem) >= 2 && stem[len(stem)-1] == stem[len(stem)-2] {
			stem = stem[:len(stem)-1]
		}
		return stem
	}
	if strings.HasSuffix(word, "ed") && len(word) > 4 {
		stem := word[:len(word)-2]
		if len(stem) >= 2 && stem[len(stem)-1] == stem[len(stem)-2] {
			stem = stem[:len(stem)-1]
		}
		return stem
	}
	if strings.HasSuffix(word, "es") && len(word) > 4 {
		return word[:len(word)-2]
	}
	if strings.HasSuffix(word, "s") && len(word) > 3 {
		return word[:len(word)-1]
	}
	return word
}

func fulltextUsesWhitespaceMatching(analyzer string) bool {
	return analyzer == "whitespace" || analyzer == "unicode_whitespace"
}
func containsString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func nodeHasAnyLabel(node *graph.Node, labels []string) bool {
	if len(labels) == 0 {
		return true
	}
	for _, label := range labels {
		if hasLabel(node.Labels, label) {
			return true
		}
	}
	return false
}

func hasLabel(labels []string, want string) bool {
	for _, label := range labels {
		if label == want {
			return true
		}
	}
	return false
}
