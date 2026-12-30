package fulltext

import (
	"regexp"
	"strings"
	"unicode"

	"github.com/rivo/uniseg"
)

// maxTermLength is the length at which a longer word is cut.
const maxTermLength = 255

// spacelessScripts write words without spaces between them. A run of their
// characters is one term.
var spacelessScripts = []*unicode.RangeTable{unicode.Thai, unicode.Lao, unicode.Myanmar, unicode.Khmer}

// splitWords splits at the word boundaries of Unicode (UAX #29), and keeps the
// parts that have a letter, a digit or an emoji.
func splitWords(text string) []string {
	var found []string
	joinable := false
	state := -1
	for text != "" {
		var word string
		word, text, state = uniseg.FirstWordInString(text, state)
		if strings.ContainsFunc(word, isSpaceless) {
			if joinable {
				found[len(found)-1] += word
			} else {
				found = append(found, word)
			}
			joinable = true
			continue
		}
		joinable = false
		if strings.ContainsFunc(word, isWordCharacter) || isEmoji(word) {
			found = append(found, cutLongWord(word)...)
		}
	}
	return found
}

func isSpaceless(r rune) bool { return r >= 0x0e00 && unicode.In(r, spacelessScripts...) }

func isWordCharacter(r rune) bool {
	return unicode.IsLetter(r) || unicode.In(r, unicode.Nd, unicode.Nl, unicode.Other_Alphabetic)
}

func isEmoji(word string) bool {
	for _, r := range word {
		return r >= 0x1f000 && r <= 0x1faff || r >= 0x2600 && r <= 0x27bf || r == 0x2b50 || r == 0x2b55
	}
	return false
}

func cutLongWord(word string) []string {
	if len(word) <= maxTermLength {
		return []string{word}
	}
	var parts []string
	runes := []rune(word)
	for len(runes) > maxTermLength {
		parts = append(parts, string(runes[:maxTermLength]))
		runes = runes[maxTermLength:]
	}
	return append(parts, string(runes))
}

func splitLetters(text string) []string {
	return strings.FieldsFunc(text, func(r rune) bool { return !unicode.IsLetter(r) })
}

// splitJavaWhitespace splits at the whitespace of Java, which leaves out the
// spaces that do not break a line.
func splitJavaWhitespace(text string) []string {
	return strings.FieldsFunc(text, func(r rune) bool {
		switch r {
		case 0x85, 0xa0, 0x2007, 0x202f:
			return false
		case 0x1c, 0x1d, 0x1e, 0x1f:
			return true
		}
		return unicode.IsSpace(r)
	})
}

// The words of the classic analyzer. The longest one counts.
var (
	classicWord = func() *regexp.Regexp {
		const (
			ideograph = `[\p{Han}\p{Hiragana}\p{Katakana}]`
			letter    = `(?:[\p{L}\p{Nd}])`
			alpha     = `\p{L}+`
			word      = letter + `+`
			withDigit = letter + `*\p{Nd}` + letter + `*`
			joint     = `[_\-/.,]`
		)
		number := []string{
			word + joint + withDigit,
			withDigit + joint + word,
			word + `(?:` + joint + withDigit + joint + word + `)+`,
			withDigit + `(?:` + joint + word + joint + withDigit + `)+`,
			word + joint + withDigit + `(?:` + joint + word + joint + withDigit + `)+`,
			withDigit + joint + word + `(?:` + joint + withDigit + joint + word + `)+`,
		}
		all := append(number,
			ideograph,
			word,
			alpha+`(?:'`+alpha+`)+`,
			`\p{L}\.(?:\p{L}\.)+`,
			alpha+`[&@]`+alpha,
			word+`(?:[._\-]`+word+`)*@`+word+`(?:[.\-]`+word+`)+`,
			word+`(?:\.`+word+`)+`)
		pattern := regexp.MustCompile(strings.Join(all, "|"))
		pattern.Longest()
		return pattern
	}()
	classicAcronym = regexp.MustCompile(`^\p{L}\.(?:\p{L}\.)+$`)
	ideograph      = regexp.MustCompile(`[\p{Han}\p{Hiragana}\p{Katakana}]`)
	spacelessRun   = regexp.MustCompile(`[\p{Thai}\p{Lao}\p{Myanmar}\p{Khmer}]+`)
)

// splitClassic splits like the classic analyzer: names of hosts, numbers,
// companies and mail addresses are one term, acronyms lose their dots, and
// words their possessive ending.
func splitClassic(text string) []string {
	// An ideograph is a term, also next to letters.
	text = ideograph.ReplaceAllString(text, " $0 ")
	var found []string
	for text != "" {
		at := classicWord.FindStringIndex(text)
		if run := spacelessRun.FindStringIndex(text); run != nil && (at == nil || run[0] <= at[0]) {
			at = run
		}
		if at == nil {
			break
		}
		word := text[at[0]:at[1]]
		text = text[at[1]:]
		switch {
		case classicAcronym.MatchString(word):
			word = strings.ReplaceAll(word, ".", "")
		case strings.HasSuffix(word, "'s"), strings.HasSuffix(word, "'S"):
			word = word[:len(word)-2]
		}
		found = append(found, cutLongWord(word)...)
	}
	return found
}

var address = func() *regexp.Regexp {
	const (
		label = `[a-z0-9](?:[a-z0-9\-]*[a-z0-9])?`
		// The country codes have two letters.
		topLevel = `(?:[a-z]{2}|com|org|net|edu|gov|mil|int|info|biz|name|pro|aero|coop|museum|jobs|mobi|travel|` +
			`app|dev|page|blog|shop|store|online|site|tech|cloud|xyz|zip|io)`
		host = `(?:` + label + `\.)+` + topLevel
		rest = `(?::[0-9]+)?(?:[/?#][!#-;=?-~]*)?`
	)
	pattern := regexp.MustCompile(`(?i)(?:https?|ftp|file)://[!#-;=?-~]+` +
		`|[a-z0-9!#$%&'*+/=?^_{|}~\-]+(?:\.[a-z0-9!#$%&'*+/=?^_{|}~\-]+)*@` + host + `\b` +
		`|\b` + host + `\b` + rest)
	pattern.Longest()
	return pattern
}()

// splitAddresses splits like splitWords, but an address of the web or of mail
// is one term.
func splitAddresses(text string) []string {
	var found []string
	end := 0
	for _, at := range address.FindAllStringIndex(text, -1) {
		found = append(found, splitWords(text[end:at[0]])...)
		found = append(found, text[at[0]:at[1]])
		end = at[1]
	}
	return append(found, splitWords(text[end:])...)
}
