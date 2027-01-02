package cypher

import (
	"errors"
	"math"
	"strconv"
	"strings"
)

// formatFloat writes a FLOAT as Neo4j does, which uses the rules of Java: a
// decimal number from 0.001 to 10,000,000, otherwise a number such as 1.0E7.
func formatFloat(f float64) string { return formatFloatOf(f, 64) }

func formatFloatOf(f float64, bits int) string {
	switch magnitude := math.Abs(f); {
	case math.IsNaN(f):
		return "NaN"
	case math.IsInf(f, 1):
		return "Infinity"
	case math.IsInf(f, -1):
		return "-Infinity"
	case magnitude == 0 || magnitude >= 1e-3 && magnitude < 1e7:
		text := strconv.FormatFloat(f, 'f', -1, bits)
		if !strings.Contains(text, ".") {
			text += ".0"
		}
		return text
	}
	// The shortest text, but with at least two digits: 4.9E-324, not 5E-324.
	text := strconv.FormatFloat(f, 'e', -1, bits)
	if !strings.Contains(text, ".") {
		text = strconv.FormatFloat(f, 'e', 1, bits)
	}
	digits, exponent, _ := strings.Cut(text, "e")
	power, _ := strconv.Atoi(exponent)
	return digits + "E" + strconv.Itoa(power)
}

// parseFloat reads the text of a FLOAT. As in Java, a number may end with f or
// d, and the names of the special values have one spelling.
func parseFloat(text string) (float64, bool) {
	text = strings.TrimSpace(text)
	unsigned := strings.TrimPrefix(text, "-")
	if unsigned == text {
		unsigned = strings.TrimPrefix(text, "+")
	}
	switch {
	case unsigned == "NaN":
		return math.NaN(), true
	case unsigned == "Infinity":
		return math.Inf(1 - 2*strings.Count(text, "-")), true
	case unsigned == "" || unsigned[0] != '.' && !isDigit(unsigned[0]):
		return 0, false // strconv accepts more names, such as inf
	}
	if strings.ContainsRune("fFdD", rune(text[len(text)-1])) {
		text = text[:len(text)-1]
	}
	number, err := strconv.ParseFloat(text, 64)
	return number, err == nil || errors.Is(err, strconv.ErrRange)
}

// FloatFromText reads the text of a FLOAT.
func FloatFromText(text string) (float64, bool) { return parseFloat(text) }

// FormatFloat writes a number the way that toString does.
func FormatFloat(value float64) string { return formatFloat(value) }

// FormatFloat32 is FormatFloat for a number with half the digits.
func FormatFloat32(value float32) string { return formatFloatOf(float64(value), 32) }
