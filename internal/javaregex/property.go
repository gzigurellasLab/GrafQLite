package javaregex

import (
	"strings"
	"sync"
	"unicode"
)

// sameLetter returns the characters that have the same small letter.
var sameLetter = sync.OnceValue(func() map[rune][]rune {
	letters := make(map[rune][]rune)
	for r := rune(0); r <= 0x1E943; r++ {
		if upper := unicode.ToUpper(r); upper != unicode.ToLower(upper) {
			letters[unicode.ToLower(upper)] = append(letters[unicode.ToLower(upper)], r)
		}
	}
	return letters
})

const (
	assigned     = `\p{L}\p{M}\p{N}\p{P}\p{S}\p{Z}\p{Cc}\p{Cf}\p{Co}\p{Cs}`
	whiteSpace   = `\u0009-\u000D\u0020\u0085\u00A0\u1680\u2000-\u200A\u2028\u2029\u202F\u205F\u3000`
	joinControl  = `\u200C\u200D`
	ignorable    = `\u0000-\u0008\u000E-\u001B\u007F-\u009F\p{Cf}`
	lineBreak    = `\u000A\u000D\u0085\u2028\u2029`
	verticalLine = `\u000A-\u000D\u0085\u2028\u2029`
	horizontal   = `\u0009\u0020\u00A0\u1680\u180E\u2000-\u200A\u202F\u205F\u3000`
)

func tableOf(names ...string) charSet {
	var ranges []unicode.Range32
	for _, name := range names {
		property := unicode.Properties[name]
		for _, r := range property.R16 {
			for r16 := uint32(r.Lo); r16 <= uint32(r.Hi); r16 += uint32(r.Stride) {
				if r.Stride == 1 {
					ranges = append(ranges, unicode.Range32{Lo: r16, Hi: uint32(r.Hi)})
					break
				}
				ranges = append(ranges, unicode.Range32{Lo: r16, Hi: r16})
			}
		}
		for _, r := range property.R32 {
			for r32 := r.Lo; r32 <= r.Hi; r32 += r.Stride {
				if r.Stride == 1 {
					ranges = append(ranges, unicode.Range32{Lo: r32, Hi: r.Hi})
					break
				}
				ranges = append(ranges, unicode.Range32{Lo: r32, Hi: r32})
			}
		}
	}
	return table(ranges)
}

var (
	letters   = sync.OnceValue(func() charSet { return setOf(`\p{L}\p{Nl}`).or(tableOf("Other_Alphabetic")) })
	lowercase = sync.OnceValue(func() charSet { return setOf(`\p{Ll}`).or(tableOf("Other_Lowercase")) })
	uppercase = sync.OnceValue(func() charSet { return setOf(`\p{Lu}`).or(tableOf("Other_Uppercase")) })
	hexDigits = sync.OnceValue(func() charSet { return setOf(`\p{Nd}`).or(tableOf("Hex_Digit")) })
	cased     = sync.OnceValue(func() charSet { return lowercase().or(uppercase()).or(setOf(`\p{Lt}`)) })
)

func set(ranges string) func() charSet { return func() charSet { return setOf(ranges) } }

func unicodeWord() charSet {
	return letters().or(setOf(`\p{M}\p{Nd}\p{Pc}` + joinControl))
}

// asciiClasses are the classes of POSIX without the flag U.
var asciiClasses = map[string]func() charSet{
	"ASCII": set(`\u0000-\u007F`),
	"Alnum": set(`a-zA-Z0-9`),
	"Alpha": set(`a-zA-Z`),
	"Blank": set(`\u0020\u0009`),
	"Cntrl": set(`\u0000-\u001F\u007F`),
	"Digit": set(`0-9`),
	"Graph": set(`\u0021-\u007E`),
	"Lower": set(`a-z`),
	"Print": set(`\u0020-\u007E`),
	"Punct": set(`\u0021-\u002F\u003A-\u0040\u005B-\u0060\u007B-\u007E`),
	"Space": set(`\u0009-\u000D\u0020`),
	"Upper": set(`A-Z`),

	"XDigit": set(`0-9a-fA-F`),
}

// unicodeClasses are the same classes with the flag U, and in \p{IsAlpha}.
var unicodeClasses = map[string]func() charSet{
	"ALNUM":  func() charSet { return letters().or(setOf(`\p{Nd}`)) },
	"ALPHA":  letters,
	"BLANK":  set(`\p{Zs}\u0009`),
	"CNTRL":  set(`\p{Cc}`),
	"DIGIT":  set(`\p{Nd}`),
	"GRAPH":  graph,
	"LOWER":  lowercase,
	"PRINT":  func() charSet { return graph().or(setOf(`\p{Zs}`)) },
	"PUNCT":  set(`\p{P}`),
	"SPACE":  set(whiteSpace),
	"UPPER":  uppercase,
	"XDIGIT": hexDigits,
	"WORD":   unicodeWord,
}

func graph() charSet {
	return setOf(`\p{L}\p{M}\p{N}\p{P}\p{S}\p{Cf}\p{Co}`)
}

// binaryProperties are those of \p{IsAlphabetic}.
var binaryProperties = map[string]func() charSet{
	"ALPHABETIC":              letters,
	"ASSIGNED":                set(assigned),
	"CONTROL":                 set(`\p{Cc}`),
	"DIGIT":                   set(`\p{Nd}`),
	"HEX_DIGIT":               hexDigits,
	"HEXDIGIT":                hexDigits,
	"IDEOGRAPHIC":             func() charSet { return tableOf("Ideographic") },
	"JOIN_CONTROL":            set(joinControl),
	"JOINCONTROL":             set(joinControl),
	"LETTER":                  set(`\p{L}`),
	"LOWERCASE":               lowercase,
	"NONCHARACTER_CODE_POINT": func() charSet { return tableOf("Noncharacter_Code_Point") },
	"NONCHARACTERCODEPOINT":   func() charSet { return tableOf("Noncharacter_Code_Point") },
	"PUNCTUATION":             set(`\p{P}`),
	"TITLECASE":               set(`\p{Lt}`),
	"UPPERCASE":               uppercase,
	"WHITE_SPACE":             set(whiteSpace),
	"WHITESPACE":              set(whiteSpace),
	"EMOJI":                   func() charSet { return table(emoji) },
	"EMOJI_PRESENTATION":      func() charSet { return table(emojiPresentation) },
	"EMOJI_MODIFIER":          func() charSet { return table(emojiModifier) },
	"EMOJI_MODIFIER_BASE":     func() charSet { return table(emojiModifierBase) },
	"EMOJI_COMPONENT":         func() charSet { return table(emojiComponent) },
	"EXTENDED_PICTOGRAPHIC":   func() charSet { return table(extendedPictographic) },
}

// javaMethods are the methods of java.lang.Character, as in \p{javaLetter}.
var javaMethods = map[string]func() charSet{
	"Alphabetic":          letters,
	"Defined":             set(assigned),
	"Digit":               set(`\p{Nd}`),
	"ISOControl":          set(`\u0000-\u001F\u007F-\u009F`),
	"IdentifierIgnorable": set(ignorable),
	"Ideographic":         func() charSet { return tableOf("Ideographic") },
	"JavaIdentifierPart":  set(`\p{L}\p{Nl}\p{Sc}\p{Pc}\p{Nd}\p{Mc}\p{Mn}` + ignorable),
	"JavaIdentifierStart": set(`\p{L}\p{Nl}\p{Sc}\p{Pc}`),
	"Letter":              set(`\p{L}`),
	"LetterOrDigit":       set(`\p{L}\p{Nd}`),
	"LowerCase":           lowercase,
	"Mirrored":            func() charSet { return table(mirrored) },
	"SpaceChar":           set(`\p{Z}`),
	"TitleCase":           set(`\p{Lt}`),
	"UnicodeIdentifierPart": func() charSet {
		return setOf(`\p{L}\p{Nl}\p{Pc}\p{Nd}\p{Mc}\p{Mn}` + ignorable).or(tableOf("Other_ID_Start", "Other_ID_Continue"))
	},
	"UnicodeIdentifierStart": func() charSet { return setOf(`\p{L}\p{Nl}`).or(tableOf("Other_ID_Start")) },
	"UpperCase":              uppercase,
	"Whitespace":             set(`\u0009-\u000D\u001C-\u0020\u1680\u2000-\u2006\u2008-\u200A\u2028\u2029\u205F\u3000`),
}

// category returns a general category or one of the groups of Java.
func category(name string) (charSet, bool) {
	switch name {
	case "all":
		return setOf("").not(), true
	case "C":
		return setOf(`\p{L}\p{M}\p{N}\p{P}\p{S}\p{Z}`).not(), true
	case "Cn":
		return setOf(assigned).not(), true
	case "LC":
		return setOf(`\p{Lu}\p{Ll}\p{Lt}`), true
	case "LD":
		return setOf(`\p{L}\p{Nd}`), true
	case "L1":
		return setOf(`\u0000-\u00FF`), true
	}
	if _, ok := unicode.Categories[name]; !ok || len(name) > 2 {
		return charSet{}, false
	}
	return setOf(`\p{` + name + `}`), true
}

func script(name string) (charSet, bool) {
	if strings.EqualFold(name, "Unknown") || strings.EqualFold(name, "Zzzz") {
		var known strings.Builder
		for name := range unicode.Scripts {
			known.WriteString(`\p{` + name + `}`)
		}
		return setOf(known.String()).not(), true
	}
	if known, ok := scriptCodes[strings.ToLower(name)]; ok {
		name = known
	}
	for known := range unicode.Scripts {
		if strings.EqualFold(known, name) {
			return setOf(`\p{` + known + `}`), true
		}
	}
	return charSet{}, false
}

func block(name string) (charSet, bool) {
	limits, ok := blocks[strings.NewReplacer(" ", "", "_", "", "-", "").Replace(strings.ToLower(name))]
	return rangeOf(limits[0], limits[1]), ok
}

// property returns the set of \p{name}.
func (p *parser) property(name string) (charSet, bool) {
	if key, value, ok := strings.Cut(name, "="); ok {
		switch strings.ToLower(key) {
		case "sc", "script":
			return script(value)
		case "blk", "block":
			return block(value)
		case "gc", "general_category":
			return p.category(value)
		}
		return charSet{}, false
	}
	if other, ok := strings.CutPrefix(name, "In"); ok {
		return block(other)
	}
	if other, ok := strings.CutPrefix(name, "Is"); ok {
		upper := strings.ToUpper(other)
		if p.flags&ignoreCase != 0 && (upper == "LOWERCASE" || upper == "UPPERCASE" || upper == "TITLECASE") {
			return cased(), true
		}
		for _, sets := range []map[string]func() charSet{binaryProperties, unicodeClasses} {
			if find, ok := sets[upper]; ok {
				return find(), true
			}
		}
		if set, ok := p.category(other); ok {
			return set, true
		}
		if find, ok := asciiClasses[other]; ok {
			return find(), true
		}
		return script(other)
	}
	if method, ok := strings.CutPrefix(name, "java"); ok {
		if p.flags&ignoreCase != 0 && (method == "LowerCase" || method == "UpperCase" || method == "TitleCase") {
			return cased(), true
		}
		if find, ok := javaMethods[method]; ok {
			return find(), true
		}
		return charSet{}, false
	}
	if find, ok := asciiClasses[name]; ok {
		if p.flags&ignoreCase != 0 && (name == "Lower" || name == "Upper") {
			if p.flags&unicodeClass != 0 {
				return cased(), true
			}
			return asciiClasses["Alpha"](), true
		}
		if other, ok := unicodeClasses[strings.ToUpper(name)]; ok && p.flags&unicodeClass != 0 {
			return other(), true
		}
		return find(), true
	}
	return p.category(name)
}

func (p *parser) category(name string) (charSet, bool) {
	if p.flags&ignoreCase != 0 && (name == "Lu" || name == "Ll" || name == "Lt") {
		name = "LC"
	}
	return category(name)
}
