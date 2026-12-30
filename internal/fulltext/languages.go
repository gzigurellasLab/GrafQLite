package fulltext

import (
	"strings"
	"unicode"

	"github.com/blevesearch/snowballstem"
	"github.com/blevesearch/snowballstem/danish"
	"github.com/blevesearch/snowballstem/dutch"
	"github.com/blevesearch/snowballstem/finnish"
	"github.com/blevesearch/snowballstem/hungarian"
	"github.com/blevesearch/snowballstem/irish"
	"github.com/blevesearch/snowballstem/norwegian"
	"github.com/blevesearch/snowballstem/romanian"
	"github.com/blevesearch/snowballstem/russian"
	"github.com/blevesearch/snowballstem/swedish"
	"github.com/blevesearch/snowballstem/turkish"
)

// languages are the analyzers of natural languages other than English. All of
// them split words in the same way.
//
// Those without a stem function do not find the stems of words yet.
var languages = map[string]analyzer{
	"arabic":     {stopWords: words(arabicStopWords)},
	"armenian":   {stopWords: words(armenianStopWords)},
	"basque":     {stopWords: words(basqueStopWords)},
	"brazilian":  {stopWords: words(brazilianStopWords)},
	"bulgarian":  {stopWords: words(bulgarianStopWords)},
	"catalan":    {stopWords: words(catalanStopWords)},
	"cjk":        {stopWords: words(cjkStopWords)},
	"czech":      {stopWords: words(czechStopWords)},
	"danish":     {stopWords: words(danishStopWords), stem: snowball(danish.Stem)},
	"dutch":      {stopWords: words(dutchStopWords), stem: dutchStem},
	"finnish":    {stopWords: words(finnishStopWords), stem: snowball(finnish.Stem)},
	"french":     {stopWords: words(frenchStopWords), stem: frenchLightStem, fold: withoutArticle(frenchArticles)},
	"galician":   {stopWords: words(galicianStopWords)},
	"german":     {stopWords: words(germanStopWords), stem: germanLightStem, spelling: foldGerman},
	"greek":      {stopWords: words(greekStopWords)},
	"hindi":      {stopWords: words(hindiStopWords)},
	"hungarian":  {stopWords: words(hungarianStopWords), stem: snowball(hungarian.Stem)},
	"indonesian": {stopWords: words(indonesianStopWords)},
	"irish":      {stopWords: words(irishStopWords + " h n t"), stem: snowball(irish.Stem), lower: lowerIrish},
	"italian":    {stopWords: words(italianStopWords), stem: italianLightStem, fold: withoutArticle(italianArticles)},
	"latvian":    {stopWords: words(latvianStopWords)},
	"lithuanian": {stopWords: words(lithuanianStopWords)},
	"norwegian":  {stopWords: words(norwegianStopWords), stem: snowball(norwegian.Stem)},
	"persian":    {stopWords: words(persianStopWords)},
	"portuguese": {stopWords: words(portugueseStopWords)},
	"romanian":   {stopWords: words(romanianStopWords), stem: romanianStem, lower: lowerRomanian},
	"russian":    {stopWords: words(russianStopWords), stem: russianStem},
	"sorani":     {stopWords: words(soraniStopWords)},
	"spanish":    {stopWords: words(spanishStopWords), stem: spanishLightStem},
	"swedish":    {stopWords: words(swedishStopWords), stem: snowball(swedish.Stem)},
	"thai":       {stopWords: words(thaiStopWords)},
	"turkish":    {stopWords: words(turkishStopWords), stem: snowball(turkish.Stem), lower: lowerTurkish},
}

// snowball returns a stemmer of the Snowball project.
func snowball(stem func(*snowballstem.Env) bool) func(string) string {
	return func(word string) string {
		env := snowballstem.NewEnv(word)
		stem(env)
		return env.Current()
	}
}

// lowerTurkish keeps the dot of an I or its lack. What follows an apostrophe
// is no part of the word.
func lowerTurkish(word string) string {
	if end := strings.IndexAny(word, "'’"); end >= 0 {
		word = word[:end]
	}
	return strings.ToLowerSpecial(unicode.TurkishCase, word)
}

// lowerIrish separates the n or the t before a vowel, and removes the short
// forms before an apostrophe.
func lowerIrish(word string) string {
	runes := []rune(word)
	if len(runes) > 1 && (runes[0] == 'n' || runes[0] == 't') && strings.ContainsRune("AEIOUÁÉÍÓÚ", runes[1]) {
		word = string(runes[0]) + "-" + string(runes[1:])
	}
	word = strings.Map(unicode.ToLower, word)
	for _, article := range []string{"b'", "d'", "m'", "b’", "d’", "m’"} {
		word = strings.TrimPrefix(word, article)
	}
	return word
}

// dutchStem finds the stem of a word, except for some words that have others.
func dutchStem(word string) string {
	switch word {
	case "fiets", "bromfiets":
		return word
	case "ei":
		return "eier"
	case "kind":
		return "kinder"
	}
	return stemDutch(word)
}

// The letters ș and ț have a comma. The stemmer knows the older form with a
// cedilla.
var (
	withComma   = strings.NewReplacer("ş", "ș", "ţ", "ț")
	withCedilla = strings.NewReplacer("ș", "ş", "ț", "ţ")
)

func lowerRomanian(word string) string {
	return withComma.Replace(strings.Map(unicode.ToLower, word))
}

func romanianStem(word string) string {
	return withComma.Replace(stemRomanian(withCedilla.Replace(word)))
}

func russianStem(word string) string { return stemRussian(strings.ReplaceAll(word, "ё", "е")) }

var (
	stemDutch    = snowball(dutch.Stem)
	stemRomanian = snowball(romanian.Stem)
	stemRussian  = snowball(russian.Stem)
)
