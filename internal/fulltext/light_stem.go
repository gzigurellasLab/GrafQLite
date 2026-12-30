package fulltext

import (
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

func foldAccents(word string) string {
	word = norm.NFD.String(word)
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

// The light stemmers follow the algorithms that Jacques Savoy published at the
// University of Neuchâtel.

// change is an ending of a word and what replaces it. The word must be longer
// than the given length.
type change struct {
	longerThan int
	from, to   string
}

// changeEnding applies the first change that fits.
func changeEnding(word []rune, changes []change) ([]rune, bool) {
	for _, change := range changes {
		if len(word) > change.longerThan && hasEnding(word, change.from) {
			end := len(word) - len([]rune(change.from))
			return append(word[:end:end], []rune(change.to)...), true
		}
	}
	return word, false
}

func hasEnding(word []rune, ending string) bool { return strings.HasSuffix(string(word), ending) }

var plainVowels = strings.NewReplacer(
	"à", "a", "á", "a", "â", "a", "ä", "a", "è", "e", "é", "e", "ê", "e", "ë", "e", "ì", "i", "í", "i", "î", "i", "ï", "i",
	"ò", "o", "ó", "o", "ô", "o", "ö", "o", "ù", "u", "ú", "u", "û", "u", "ü", "u")

// foldGerman writes the letters with an umlaut and the ß in the plain way. An
// e after a, o or u is an umlaut too, except in ue after a vowel or a q.
func foldGerman(word string) string {
	var out []rune
	const none, vowel, umlaut = 0, 1, 2
	state := none
	for _, r := range word {
		switch r {
		case 'a', 'o':
			state = umlaut
		case 'u':
			if state == none {
				state = umlaut
			} else {
				state = vowel
			}
		case 'e':
			if state == umlaut {
				state = vowel
				continue
			}
			state = vowel
		case 'i', 'q', 'y':
			state = vowel
		case 'ä', 'ö', 'ü':
			r = map[rune]rune{'ä': 'a', 'ö': 'o', 'ü': 'u'}[r]
			state = vowel
		case 'ß':
			out = append(out, 's')
			r = 's'
			state = none
		default:
			state = none
		}
		out = append(out, r)
	}
	return string(out)
}

func germanLightStem(text string) string {
	word := []rune(plainVowels.Replace(text))
	word, _ = changeEnding(word, []change{
		{5, "ern", ""}, {4, "em", ""}, {4, "en", ""}, {4, "er", ""}, {4, "es", ""}, {3, "e", ""},
		{3, "bs", "b"}, {3, "ds", "d"}, {3, "fs", "f"}, {3, "gs", "g"}, {3, "hs", "h"}, {3, "ks", "k"}, {3, "ls", "l"},
		{3, "ms", "m"}, {3, "ns", "n"}, {3, "ts", "t"},
	})
	word, _ = changeEnding(word, []change{
		{5, "est", ""}, {4, "er", ""}, {4, "en", ""},
		{4, "bst", "b"}, {4, "dst", "d"}, {4, "fst", "f"}, {4, "gst", "g"}, {4, "hst", "h"}, {4, "kst", "k"}, {4, "lst", "l"},
		{4, "mst", "m"}, {4, "nst", "n"}, {4, "tst", "t"},
	})
	return string(word)
}

func frenchLightStem(text string) string {
	word := []rune(text)
	if length := len(word); length > 5 && word[length-1] == 'x' {
		if word[length-3] == 'a' && word[length-2] == 'u' && word[length-4] != 'e' {
			word[length-2] = 'l'
		}
		word = word[:length-1]
	}
	word, _ = changeEnding(word, []change{{3, "x", ""}})
	word, _ = changeEnding(word, []change{{3, "s", ""}})
	word, done := changeEnding(word, []change{{9, "issement", "ir"}, {8, "issant", "ir"}})
	if done {
		return frenchLightNorm(string(word))
	}
	if word, done = changeEnding(word, []change{{6, "ement", "e"}}); done {
		word, _ = changeEnding(word, []change{{3, "ive", "if"}})
		return frenchLightNorm(string(word))
	}
	if word, done = changeEnding(word, []change{
		{11, "ficatrice", "fier"}, {10, "ficateur", "fier"}, {9, "catrice", "quer"}, {8, "cateur", "quer"},
		{8, "atrice", "er"}, {7, "ateur", "er"},
	}); done {
		return frenchLightNorm(string(word))
	}
	word, _ = changeEnding(word, []change{{6, "trice", "teur"}})
	if word, done = changeEnding(word, []change{
		{5, "ième", ""}, {7, "teuse", "ter"}, {6, "teur", "ter"}, {5, "euse", "eu"}, {8, "ère", "er"}, {7, "ive", "if"},
		{4, "folle", "fou"}, {4, "molle", "mou"}, {9, "nnelle", "n"}, {9, "nnel", "n"},
	}); done {
		return frenchLightNorm(string(word))
	}
	word, _ = changeEnding(word, []change{{4, "ète", "et"}})
	word, _ = changeEnding(word, []change{{8, "ique", ""}})
	if word, done = changeEnding(word, []change{{8, "esse", "e"}, {7, "inage", "in"}}); done {
		return frenchLightNorm(string(word))
	}
	if word, done = changeEnding(word, []change{{9, "isation", ""}}); done {
		word, _ = changeEnding(word, []change{{5, "ual", "uel"}})
		return frenchLightNorm(string(word))
	}
	word, _ = changeEnding(word, []change{{9, "isateur", ""}, {8, "ation", ""}, {8, "ition", ""}})
	return frenchLightNorm(string(word))
}

var plainFrench = strings.NewReplacer("à", "a", "á", "a", "â", "a", "ô", "o", "è", "e", "é", "e", "ê", "e", "ù", "u", "û", "u",
	"î", "i", "ç", "c")

func frenchLightNorm(text string) string {
	word := []rune(text)
	if len(word) > 4 {
		word = []rune(plainFrench.Replace(text))
		single := word[:1]
		for _, r := range word[1:] {
			if r != single[len(single)-1] || !unicode.IsLetter(r) {
				single = append(single, r)
			}
		}
		word = single
	}
	word, _ = changeEnding(word, []change{{4, "ie", ""}})
	if len(word) > 4 {
		for _, ending := range []string{"r", "e", "e"} {
			word, _ = changeEnding(word, []change{{0, ending, ""}})
		}
		if last := len(word) - 1; last > 0 && word[last] == word[last-1] && unicode.IsLetter(word[last]) {
			word = word[:last]
		}
	}
	return string(word)
}

func italianLightStem(text string) string {
	word := []rune(text)
	if len(word) < 6 {
		return text
	}
	word, _ = changeEnding([]rune(plainVowels.Replace(text)), []change{
		{0, "ie", ""}, {0, "he", ""}, {0, "e", ""}, {0, "hi", ""}, {0, "ii", ""}, {0, "i", ""}, {0, "ia", ""}, {0, "a", ""},
		{0, "io", ""}, {0, "o", ""},
	})
	return string(word)
}

func spanishLightStem(text string) string {
	word := []rune(text)
	if len(word) < 5 {
		return text
	}
	word, _ = changeEnding([]rune(plainVowels.Replace(text)), []change{
		{0, "o", ""}, {0, "a", ""}, {0, "e", ""}, {0, "eses", "es"}, {0, "ces", "z"}, {0, "os", ""}, {0, "as", ""}, {0, "es", ""},
	})
	return string(word)
}

// withoutArticle returns a function that removes the short forms of words
// before an apostrophe.
func withoutArticle(list string) func(string) string {
	articles := words(list)
	return func(word string) string {
		at := strings.IndexAny(word, "'’")
		if at < 0 || !articles[word[:at]] {
			return word
		}
		_, size := firstRune(word[at:])
		return word[at+size:]
	}
}

const (
	frenchArticles  = `l m t qu n s j d c jusqu quoiqu lorsqu puisqu`
	italianArticles = `c l all dall dell nell sull coll pell gl agl dagl degl negl sugl un m t s v d`
)

// likeASCII are characters without a decomposition that look like ASCII ones.
var likeASCII = strings.NewReplacer(
	"æ", "ae", "Æ", "AE", "œ", "oe", "Œ", "OE", "ø", "o", "Ø", "O", "đ", "d", "Đ", "D", "ð", "d", "Ð", "D",
	"ł", "l", "Ł", "L", "þ", "th", "Þ", "TH", "ß", "ss", "ẞ", "SS", "ı", "i", "ħ", "h", "Ħ", "H", "ŧ", "t", "Ŧ", "T",
	"‘", "'", "’", "'", "‚", "'", "‛", "'", "“", `"`, "”", `"`, "„", `"`, "–", "-", "—", "-", "‐", "-", "‑", "-",
)

// foldToASCII changes the characters that have a likeness in ASCII.
func foldToASCII(text string) string {
	var out strings.Builder
	for _, r := range likeASCII.Replace(text) {
		plain := foldAccents(norm.NFKD.String(string(r)))
		if plain == "" || unicode.Is(unicode.Nl, r) || strings.ContainsFunc(plain, func(r rune) bool { return r > unicode.MaxASCII }) {
			out.WriteRune(r)
		} else {
			out.WriteString(plain)
		}
	}
	return out.String()
}
