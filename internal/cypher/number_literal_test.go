package cypher

import (
	"math"
	"reflect"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// The expected values come from Neo4j 5.26 and 2026.11.
func TestNumberLiterals(t *testing.T) {
	for literal, want := range map[string]any{
		"1_000_000":              int64(1000000),
		"1_0.5_0":                10.5,
		".5_0":                   0.5,
		"1_0e1":                  100.0,
		"1e-1_0":                 1e-10,
		"0x_f":                   int64(15),
		"0xF_f":                  int64(255),
		"0x1d":                   int64(29),
		"0o_7":                   int64(7),
		"0o7_7":                  int64(63),
		"1.5f":                   1.5,
		"1.5D":                   1.5,
		".5f":                    0.5,
		"1e2d":                   100.0,
		"01.5":                   1.5,
		"01e2":                   100.0,
		"0":                      int64(0),
		"-9223372036854775808":   int64(math.MinInt64),
		"-0x8000000000000000":    int64(math.MinInt64),
		"INF":                    math.Inf(1),
		"-Infinity":              math.Inf(-1),
		"infinity = 1/0.0":       true,
		"toString(NaN)":          "NaN",
		"toString(nan + 1)":      "NaN",
		"{inf: 1}.inf":           int64(1),
		"[`inf` IN [1] | `inf`]": []any{int64(1)},
	} {
		result, err := Exec(graph.New(), mustParse(t, "RETURN "+literal))
		if err != nil {
			t.Errorf("%s: %v", literal, err)
		} else if got := result.Rows[0][0]; !reflect.DeepEqual(got, want) {
			t.Errorf("%s = %#v, want %#v", literal, got, want)
		}
	}

	for literal, want := range map[string]string{
		"017":                       "The octal integer literal syntax `017` is no longer supported, please use `0o17` instead",
		"00":                        "The octal integer literal syntax `00` is no longer supported, please use `0o0` instead",
		"0XFF":                      "The hex integer literal syntax `0XFF` is no longer supported, please use `0xFF` instead",
		"0O17":                      "invalid literal number",
		"08":                        "invalid literal number",
		"0_1":                       "invalid literal number",
		"1_":                        "invalid literal number",
		"1__0":                      "invalid literal number",
		"1_.5":                      "invalid literal number",
		"1.5_":                      "invalid literal number",
		"1e":                        "invalid literal number",
		"1e_1":                      "invalid literal number",
		"1f":                        "invalid literal number",
		"1.5foo":                    "invalid literal number",
		"1é":                        "invalid literal number",
		"0x":                        "invalid literal number",
		"0x__1":                     "invalid literal number",
		"0x1g":                      "invalid literal number",
		"0o8":                       "invalid literal number",
		"0b1":                       "invalid literal number",
		"9_223_372_036_854_775_808": "too large",
		"0xFFFFFFFFFFFFFFFF":        "too large",
		"1e400":                     "floating point number is too large",
		"inf()":                     "Unknown function 'inf'",
	} {
		_, err := Parse("RETURN " + literal + " AS r")
		if err == nil {
			_, err = Exec(graph.New(), mustParse(t, "RETURN "+literal+" AS r"))
		}
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %v, want %q", literal, err, want)
		}
	}
}

func TestWrongNumbersHaveAPlace(t *testing.T) {
	const invalid = "invalid literal number"
	for _, test := range []struct {
		query, message, code string
		column               int64
	}{
		{"RETURN 1, 0x", invalid, "42I07 The given hex integer literal '0x' is invalid.", 11},
		{"RETURN 1a", invalid, "42I07 The given decimal integer literal '1a' is invalid.", 8},
		{"RETURN 1.5a", invalid, "42I07 The given decimal double literal '1.5a' is invalid.", 8},
		{"RETURN 2 * - 1a", invalid, "42I07 The given decimal integer literal '-1a' is invalid.", 12},
		{"RETURN 09", invalid, "42I07 The given octal integer literal '09' is invalid.", 8},
		{"RETURN -07", "The octal integer literal syntax `-07` is no longer supported, please use `-0o7` instead", "42I07 The given octal integer literal '-07' is invalid.", 8},
		{"CYPHER 25 RETURN 1 + 07", "Invalid input '07': expected an expression", "42I06 Invalid input '07', expected: an expression.", 22},
		{"CYPHER 25 RETURN 0xZ", invalid, "42I07 The given hex integer literal '0xZ' is invalid.", 18},
		{"RETURN 1 LIMIT 9223372036854775808", "integer is too large", "22003 The numeric value 9223372036854775808 is outside the required range.", 16},
		{"RETURN -9223372036854775809", "integer is too large", "22003 The numeric value -9223372036854775809 is outside the required range.", 8},
		{"RETURN 0777777777777777777777777", "integer is too large", "22003 The numeric value 0777777777777777777777777 is outside the required range.", 8},
		{"RETURN 1e999", "floating point number is too large", "22003 The numeric value 1e999 is outside the required range.", 8},
		{"MATCH ()-[*1..99999999999999999999]->() RETURN 1", "integer is too large", "22003 The numeric value 99999999999999999999 is outside the required range.", 15},
	} {
		_, err := Parse(test.query)
		if err == nil || err.Error() != "cypher: "+test.message {
			t.Errorf("%s: %v, want %q", test.query, err, test.message)
			continue
		}
		status := gqlstatus.Of(err)
		if status.Cause != nil {
			status = status.Cause
		}
		code, description, _ := strings.Cut(test.code, " ")
		if status.Code != code || !strings.HasSuffix(status.Description(), ". "+description) {
			t.Errorf("%s: %s %q, want %s", test.query, status.Code, status.Description(), test.code)
		}
		if _, position := ErrorPlace(err, test.query); position["column"] != test.column {
			t.Errorf("%s: at %v, want column %d", test.query, position, test.column)
		}
	}
}
