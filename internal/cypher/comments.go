package cypher

import (
	"fmt"
	"unicode/utf8"
)

// StripComments removes annotations, line and block comments while preserving quoted
// strings and escaped identifiers. Comments become whitespace so tokens on
// either side cannot accidentally be joined. Every other whitespace, also that
// outside ASCII, becomes one space: commands are recognized by their words.
func StripComments(source string) (string, error) {
	bytes := []byte(source)
	output := make([]byte, 0, len(bytes))
	quote := byte(0)
	pendingSpace := false
	appendSeparator := func() {
		if pendingSpace && len(output) > 0 && output[len(output)-1] != ' ' {
			output = append(output, ' ')
		}
		pendingSpace = false
	}
	for i := 0; i < len(bytes); i++ {
		if quote != 0 {
			output = append(output, bytes[i])
			if quote != '`' && bytes[i] == '\\' {
				i++
				if i < len(bytes) {
					output = append(output, bytes[i])
				}
				continue
			}
			if bytes[i] == quote {
				if quote == '`' && i+1 < len(bytes) && bytes[i+1] == '`' {
					i++
					output = append(output, bytes[i])
					continue
				}
				quote = 0
			}
			continue
		}
		if r, size := utf8.DecodeRune(bytes[i:]); isSpace(r) {
			pendingSpace = true
			i += size - 1
			continue
		}
		switch bytes[i] {
		case '\'', '"', '`':
			appendSeparator()
			quote = bytes[i]
			output = append(output, bytes[i])
		case '/':
			if i+1 >= len(bytes) {
				appendSeparator()
				output = append(output, bytes[i])
				continue
			}
			switch bytes[i+1] {
			case '/':
				pendingSpace = true
				for i++; i < len(bytes) && bytes[i] != '\n' && bytes[i] != '\r'; i++ {
				}
				i--
			case '*':
				start := i
				pendingSpace = true
				for i += 2; i+1 < len(bytes) && !(bytes[i] == '*' && bytes[i+1] == '/'); i++ {
				}
				if i+1 >= len(bytes) {
					return string(output), syntaxError(fmt.Errorf("cypher: unterminated block comment at byte %d", start))
				}
				i++
			default:
				appendSeparator()
				output = append(output, bytes[i])
			}
		default:
			appendSeparator()
			output = append(output, bytes[i])
		}
	}
	return stripAnnotations(string(output)), nil
}
