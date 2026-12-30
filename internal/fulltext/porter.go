package fulltext

import "strings"

// removePossessive removes the ending 's of an English word.
func removePossessive(word string) string {
	for _, ending := range []string{"'s", "’s", "＇s"} {
		if cut, found := strings.CutSuffix(word, ending); found {
			return cut
		}
	}
	return word
}

// porterStem finds the stem of an English word with the algorithm that Martin
// Porter published in 1980, "An algorithm for suffix stripping", with the
// later changes of its author (bli, logi).
func porterStem(word string) string {
	if len([]rune(word)) <= 2 {
		return word
	}
	word = pluralStep(word)
	word = pastStep(word)
	if stem, found := strings.CutSuffix(word, "y"); found && hasVowel(stem) {
		word = stem + "i"
	}
	word = replaceEnding(word, 0, doubleEndings)
	word = replaceEnding(word, 0, icEndings)
	word = removeEnding(word)
	if stem, found := strings.CutSuffix(word, "e"); found {
		if m := measure(stem); m > 1 || m == 1 && !endsShort(stem) {
			word = stem
		}
	}
	if strings.HasSuffix(word, "ll") && measure(word) > 1 {
		word = word[:len(word)-1]
	}
	return word
}

type endingChange struct{ from, to string }

var (
	doubleEndings = []endingChange{
		{"ational", "ate"}, {"tional", "tion"}, {"enci", "ence"}, {"anci", "ance"}, {"izer", "ize"}, {"bli", "ble"},
		{"alli", "al"}, {"entli", "ent"}, {"eli", "e"}, {"ousli", "ous"}, {"ization", "ize"}, {"ation", "ate"},
		{"ator", "ate"}, {"alism", "al"}, {"iveness", "ive"}, {"fulness", "ful"}, {"ousness", "ous"},
		{"aliti", "al"}, {"iviti", "ive"}, {"biliti", "ble"}, {"logi", "log"},
	}
	icEndings = []endingChange{
		{"icate", "ic"}, {"ative", ""}, {"alize", "al"}, {"iciti", "ic"}, {"ical", "ic"}, {"ful", ""}, {"ness", ""},
	}
	lastEndings = []string{
		"al", "ance", "ence", "er", "ic", "able", "ible", "ant", "ement", "ment", "ent", "ion", "ou", "ism", "ate",
		"iti", "ous", "ive", "ize",
	}
)

func pluralStep(word string) string {
	switch {
	case strings.HasSuffix(word, "sses"), strings.HasSuffix(word, "ies"):
		return word[:len(word)-2]
	case strings.HasSuffix(word, "s") && !strings.HasSuffix(word, "ss"):
		return word[:len(word)-1]
	}
	return word
}

func pastStep(word string) string {
	if stem, found := strings.CutSuffix(word, "eed"); found {
		if measure(stem) > 0 {
			return stem + "ee"
		}
		return word
	}
	stem, found := strings.CutSuffix(word, "ed")
	if !found {
		stem, found = strings.CutSuffix(word, "ing")
	}
	if !found || !hasVowel(stem) {
		return word
	}
	switch last := len(stem) - 1; {
	case strings.HasSuffix(stem, "at"), strings.HasSuffix(stem, "bl"), strings.HasSuffix(stem, "iz"):
		return stem + "e"
	case last > 0 && stem[last] == stem[last-1] && isConsonant(stem, last):
		if !strings.ContainsRune("lsz", rune(stem[last])) {
			return stem[:last]
		}
	case measure(stem) == 1 && endsShort(stem):
		return stem + "e"
	}
	return stem
}

// replaceEnding changes the longest of the endings that the word has, if what
// is before it is long enough.
func replaceEnding(word string, minimum int, changes []endingChange) string {
	var longest endingChange
	for _, change := range changes {
		if len(change.from) > len(longest.from) && strings.HasSuffix(word, change.from) {
			longest = change
		}
	}
	stem := word[:len(word)-len(longest.from)]
	if longest.from == "" || measure(stem) <= minimum {
		return word
	}
	return stem + longest.to
}

func removeEnding(word string) string {
	longest := ""
	for _, ending := range lastEndings {
		if len(ending) > len(longest) && strings.HasSuffix(word, ending) {
			longest = ending
		}
	}
	stem := word[:len(word)-len(longest)]
	if longest == "" || measure(stem) <= 1 ||
		longest == "ion" && !strings.HasSuffix(stem, "s") && !strings.HasSuffix(stem, "t") {
		return word
	}
	return stem
}

func isConsonant(word string, i int) bool {
	switch word[i] {
	case 'a', 'e', 'i', 'o', 'u':
		return false
	case 'y':
		return i == 0 || !isConsonant(word, i-1)
	}
	return true
}

func hasVowel(word string) bool {
	for i := range len(word) {
		if !isConsonant(word, i) {
			return true
		}
	}
	return false
}

// measure counts the sequences of vowels that consonants follow.
func measure(word string) int {
	count := 0
	afterVowel := false
	for i := range len(word) {
		consonant := isConsonant(word, i)
		if consonant && afterVowel {
			count++
		}
		afterVowel = !consonant
	}
	return count
}

// endsShort tells if a word ends in consonant, vowel, consonant, where the
// last one is not w, x or y.
func endsShort(word string) bool {
	last := len(word) - 1
	return last >= 2 && isConsonant(word, last) && !isConsonant(word, last-1) && isConsonant(word, last-2) &&
		!strings.ContainsRune("wxy", rune(word[last]))
}
