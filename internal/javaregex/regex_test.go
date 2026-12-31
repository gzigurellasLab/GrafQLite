package javaregex

import (
	"strings"
	"testing"
)

// The expected results are those of Neo4j 5.26 and 2026.x.
func TestMatchWhole(t *testing.T) {
	for _, tc := range []struct{ pattern, matches, others string }{
		{`a|ab`, "a ab", "b"},
		{`a*?`, "a aa", "b"},
		{`a++a`, "", "aa"},
		{`a{1,2}+a`, "aaa", "aa"},
		{`(?>a|ab)c`, "ac", "abc"},
		{`(a)(b)(c)(d)(e)(f)(g)(h)(i)(j)\11`, "abcdefghija1", "abcdefghijj"},
		{`(a)\2`, "", "aa a"},
		{`(?<n>a|(?<m>b))\k<m>?`, "a b bb", "aa"},
		{`(a){2}{2}`, "aa", "aaaa"}, // the second quantifier repeats nothing

		{`\w+`, "ab_1", "é ٣"},
		{`(?U)\w+`, "ab é ٣", "-"},
		{`\d`, "1", "٣"},
		{`\s\S`, "\ta", "\u00a0a"},
		{`a\bé`, "aé", ""},
		{`(?U)a\bé`, "", "aé"},
		{`e\x{301}\b`, "e\u0301", ""},
		{`\p{Alpha}\p{Upper}`, "aB", "éB aÉ"},
		{`\p{IsAlphabetic}+`, "aé漢", "1"},
		{`\p{IsLatin}\p{IsGrek}\p{script=Han}`, "aΩ漢", "Ωa漢"},
		{`\p{InGreek}\p{InLatin-1Supplement}`, "Ωé", "aa"},
		{`\p{javaMirrored}\P{gc=Lu}`, "(a", "(A a("},
		{`\p{IsEmoji}\X`, "😀e\u0301", "ae"},
		{`\N{LATIN SMALL LETTER A}\x41\0101\cA`, "aAA\x01", ""},
		{`\uD83D\uDE00`, "😀", ""},
		{`\Qa.b\E.`, "a.bc", "aabc"},
		{`a\Rb\h`, "a\r\nb\u2003", "ab"},

		{`[a-z&&[^b]]+`, "ac", "ab ]"},
		{`[^a&&b]`, "a b c", ""},
		{`[a[b-c]&&[^c]]`, "a b", "c"},
		{`[a&&^a]`, "a", "^ b"},
		{`[]a]`, "a ]", "b"},
		{`[\w-a\-]`, "a - b", "+"},
		{`[1-9ω&&]`, "ω", "1"}, // only the last item stays

		{`(?i)é[a-c]`, "éB", "ÉB"},
		{`(?iu)éK`, "Ék éK", "a"},
		{`(?i:a)b`, "Ab", "aB"},
		{`(?i)\p{Lower}(?-i)a`, "Aa", "AA"},
		{`(?x) a [b c] # rest`, "ab ac", "a"},
		{`a.b`, "a-b", "a\nb a\rb a\u2028b"},
		{`(?d)a.b`, "a\rb", "a\nb"},
		{`(?s)a.b`, "a\nb", "ab"},
		{`(?m)a$\n^b`, "a\nb", "ab"},
		{`(?m)\n^`, "", "\n"}, // no line begins at the end
		{`a$\r\n`, "a\r\n", ""},
	} {
		compiled, err := Compile(tc.pattern)
		if err != nil {
			t.Errorf("%s: %v", tc.pattern, err)
			continue
		}
		check := func(texts string, want bool) {
			for text := range strings.SplitSeq(texts, " ") {
				if text == "" {
					continue
				}
				if got, err := compiled.MatchWhole(text); err != nil || got != want {
					t.Errorf("%s with %q = %t, %v, want %t", tc.pattern, text, got, err, want)
				}
			}
		}
		check(tc.matches, true)
		check(tc.others, false)
	}
}

func TestMistakesInPatterns(t *testing.T) {
	for pattern, want := range map[string]string{
		`(`:              "Unclosed group near index 1\n(",
		`a)`:             "Unmatched closing ')' near index 0\na)\n^",
		`)`:              "Unmatched closing ')'\n)",
		`a**`:            "Dangling meta character '*' near index 2\na**\n  ^",
		`a{x}`:           "Illegal repetition near index 2\na{x}\n  ^",
		`a{2,1}`:         "Illegal repetition range near index 5\na{2,1}\n     ^",
		`a{1`:            "Unclosed counted closure near index 3\na{1",
		`[a`:             "Unclosed character class near index 1\n[a\n ^",
		`[b-a]`:          "Illegal character range near index 3\n[b-a]\n   ^",
		`[&&]`:           "Bad class syntax near index 2\n[&&]\n  ^",
		`[1-9a&&]`:       "Bad intersection syntax near index 6\n[1-9a&&]\n      ^",
		`a\`:             "Unescaped trailing backslash near index 2\na\\",
		`\q`:             "Illegal/unsupported escape sequence near index 1\n\\q\n ^",
		`\08`:            "Illegal octal escape sequence near index 2\n\\08\n  ^",
		`\xzz`:           "Illegal hexadecimal escape sequence near index 2\n\\xzz\n  ^",
		`\uzzzz`:         "Illegal Unicode escape sequence near index 2\n\\uzzzz\n  ^",
		`\p{Foo}`:        "Unknown character property name {Foo} near index 6\n\\p{Foo}\n      ^",
		`\p{SC=Foo}`:     "Unknown Unicode property {name=<sc>, value=<Foo>} near index 9\n\\p{SC=Foo}\n         ^",
		`(?<n>a)(?<n>b)`: "Named capturing group <n> is already defined near index 11\n(?<n>a)(?<n>b)\n           ^",
		`(?<1>a)`:        "capturing group name does not start with a Latin letter near index 3\n(?<1>a)\n   ^",
		`(?<n`:           "named capturing group is missing trailing '>' near index 4\n(?<n",
		`\k<m>`:          "named capturing group <m> does not exist near index 4\n\\k<m>\n    ^",
		`(?z)`:           "Unknown inline modifier near index 2\n(?z)\n  ^",
	} {
		if _, err := Compile(pattern); err == nil || err.Error() != want {
			t.Errorf("%s: %v, want %q", pattern, err, want)
		}
	}
}

func TestReplaceAll(t *testing.T) {
	for _, tc := range []struct{ text, pattern, replacement, want string }{
		{"abc", "(b)", "[$1]", "a[b]c"},
		{"abc", "(?<n>b)", "${n}!", "ab!c"},
		{"abc", "(b)", "$0$12", "abb2c"},
		{"abc", "(b)", `\$\n`, "a$nc"},
		{"abc", "(z)?b", "[$1]", "a[]c"},
		{"aXbX", "x*", "-", "-a-X-b-X-"},
		{"aaa", "a*?", "x", "xaxaxax"},
		{"a😀b", ".", "x", "xxx"},
		{"aab", `\Ga`, "x", "xxb"},
		{"abc", "z", "$9", "abc"},
	} {
		compiled, err := Compile(tc.pattern)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := compiled.ReplaceAll(tc.text, tc.replacement); err != nil || got != tc.want {
			t.Errorf("%s in %s by %s = %q, %v, want %q", tc.pattern, tc.text, tc.replacement, got, err, tc.want)
		}
	}
	compiled, err := Compile("(?<n>b)")
	if err != nil {
		t.Fatal(err)
	}
	for replacement, want := range map[string]string{
		"$2":   "No group 2",
		"${m}": "No group with name {m}",
		"$":    "Illegal group reference: group index is missing",
		"$a":   "Illegal group reference",
		"${}":  "named capturing group has 0 length name",
		"${n":  "named capturing group is missing trailing '}'",
		"${1}": "capturing group name {1} starts with digit character",
		`\`:    "character to be escaped is missing",
	} {
		if _, err := compiled.ReplaceAll("abc", replacement); err == nil || err.Error() != want {
			t.Errorf("replacement %s: %v, want %q", replacement, err, want)
		}
	}
}

func BenchmarkMatchWhole(b *testing.B) {
	compiled, err := Compile(`.*[a-c]\d+.*`)
	if err != nil {
		b.Fatal(err)
	}
	for b.Loop() {
		if ok, _ := compiled.MatchWhole("the text of node b17 is short"); !ok {
			b.Fatal("no match")
		}
	}
}
