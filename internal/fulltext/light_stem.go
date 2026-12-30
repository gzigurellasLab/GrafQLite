package fulltext

import (
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

// folded returns a stemmer that removes the accents of a word first.
func folded(stem func(string) string) func(string) string {
	return func(word string) string { return stem(foldAccents(word)) }
}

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
