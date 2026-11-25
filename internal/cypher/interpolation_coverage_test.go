package cypher

import "testing"

func TestDecodeInterpolatedLiteralEscapesAndErrors(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
		fail bool
	}{
		{name: "newline", in: `\n`, want: "\n"},
		{name: "tab", in: `\t`, want: "\t"},
		{name: "backspace", in: `\b`, want: "\b"},
		{name: "form feed", in: `\f`, want: "\f"},
		{name: "carriage return", in: `\r`, want: "\r"},
		{name: "backslash", in: `\\`, want: `\`},
		{name: "single quote", in: `\'`, want: `'`},
		{name: "double quote", in: `\"`, want: `"`},
		{name: "unicode BMP", in: `\u263A`, want: "☺"},
		{name: "unicode supplementary", in: `\U0001F642`, want: "🙂"},
		{name: "unknown escape drops slash", in: `\q`, want: "q"},
		{name: "trailing slash remains literal", in: `tail\`, want: `tail\`},
		{name: "short unicode", in: `\u12`, fail: true},
		{name: "invalid unicode", in: `\uZZZZ`, fail: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := decodeInterpolatedLiteral(tt.in)
			if tt.fail {
				if err == nil {
					t.Fatalf("decodeInterpolatedLiteral(%q) unexpectedly succeeded with %q", tt.in, got)
				}
				return
			}
			if err != nil || got != tt.want {
				t.Fatalf("decodeInterpolatedLiteral(%q) = %q, %v; want %q", tt.in, got, err, tt.want)
			}
		})
	}
}

func TestInterpolatedStringLexerAndParserErrors(t *testing.T) {
	if _, err := lex(`s"unterminated`); err == nil {
		t.Fatal("lexer accepted an unterminated interpolated string")
	}
	if _, err := (&parser{}).parseInterpolatedString(""); err != nil {
		t.Fatalf("parser rejected an empty interpolated string: %v", err)
	}

	tests := []struct {
		name string
		body string
	}{
		{name: "escaped unicode failure", body: `\uZZZZ{1}`},
		{name: "unterminated expression", body: "prefix {1"},
		{name: "empty expression", body: "{}"},
		{name: "invalid expression lexer input", body: `{'unterminated}`},
		{name: "invalid expression syntax", body: "{1 + }"},
		{name: "trailing expression token", body: "{1 2}"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := &parser{}
			if _, err := p.parseInterpolatedString(tt.body); err == nil {
				t.Fatalf("parseInterpolatedString(%q) unexpectedly succeeded", tt.body)
			}
		})
	}
	if _, err := (&parser{}).parseInterpolatedString(`\uZZZZ{1}`); err == nil {
		t.Fatal("parser accepted an invalid escaped Unicode literal")
	}
	if _, err := (&parser{}).parseInterpolatedString(`plain \{brace\} {1}`); err != nil {
		t.Fatalf("parser rejected escaped braces with a placeholder: %v", err)
	}
}

func TestInterpolationExpressionEndQuotesAndNestedBraces(t *testing.T) {
	tests := []struct {
		name string
		body string
		want int
	}{
		{name: "plain expression", body: "value}", want: 5},
		{name: "nested map braces", body: "{value: 1}}", want: 10},
		{name: "single-quoted brace", body: "'not } an end'}", want: 14},
		{name: "double-quoted brace", body: `"not } an end"}`, want: 14},
		{name: "backtick identifier with doubled quote", body: "`a``}b`}", want: 7},
		{name: "escaped quote", body: "'a\\'}b' }", want: 8},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := interpolationExpressionEnd(tt.body, 0)
			if err != nil || got != tt.want {
				t.Fatalf("interpolationExpressionEnd(%q) = %d, %v; want %d", tt.body, got, err, tt.want)
			}
		})
	}
	nested := `s'Inner, {'Alice'}!'}`
	if got, err := interpolationExpressionEnd(nested, 0); err != nil || got != len(nested)-1 {
		t.Fatalf("interpolationExpressionEnd(%q) = %d, %v; want %d", nested, got, err, len(nested)-1)
	}
	if _, err := interpolationExpressionEnd("'unterminated", 0); err == nil {
		t.Fatal("unterminated expression unexpectedly succeeded")
	}
}
