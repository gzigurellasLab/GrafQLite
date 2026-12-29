package cypher

import (
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// The expected values come from Neo4j 5.26.
func TestIntegerArithmeticIsExact(t *testing.T) {
	const overflow = "error: cypher: integer overflow"
	for expression, want := range map[string]string{
		"$max + 1":                           overflow,
		"$max - (-1)":                        overflow,
		"$min - 1":                           overflow,
		"$min + -1":                          overflow,
		"$max * 2":                           overflow,
		"$min * -1":                          overflow,
		"-1 * $min":                          overflow,
		"3037000500 * 3037000500":            overflow,
		"-$min":                              overflow,
		"-(-9223372036854775808)":            overflow,
		"reduce(a = $max, x IN [1] | a + x)": overflow,
		"3037000499 * 3037000499":            "9223372030926249001",
		"9007199254740993 * 1":               "9007199254740993",
		"9007199254740992 + 1":               "9007199254740993",
		"9007199254740994 - 1":               "9007199254740993",
		"abs(-9007199254740993)":             "9007199254740993",
		"$min * 1":                           "-9223372036854775808",
		"0 * $min":                           "0",
		"$max + $min":                        "-1",
		"$min / -1":                          "-9223372036854775808",
		"$min % -1":                          "0",
		"-5 / 2":                             "-2",
		"-5 % 3":                             "-2",
		"$max + 1.0":                         "9.223372036854776e+18",
		"range($max - 1, $max)":              "[9223372036854775806 9223372036854775807]",
		"range($min + 1, $min, -1)":          "[-9223372036854775807 -9223372036854775808]",
		"range($max - 5, $max, 4)":           "[9223372036854775802 9223372036854775806]",
		"range($min, $max, $max)":            "[-9223372036854775808 -1 9223372036854775806]",
		"range(3, 1)":                        "[]",
		"size(range(1, 10, 3))":              "4",
	} {
		done := make(chan string, 1)
		go func() {
			query, err := Parse("RETURN " + expression + " AS x")
			if err != nil {
				done <- "error: " + err.Error()
				return
			}
			result, err := ExecParams(graph.New(), query, Params{"max": int64(math.MaxInt64), "min": int64(math.MinInt64)})
			if err != nil {
				done <- "error: " + err.Error()
				return
			}
			done <- fmt.Sprint(result.Rows[0][0])
		}()
		select {
		case got := <-done:
			if got != want && !(strings.HasPrefix(want, "error: ") && strings.HasPrefix(got, "error: ") && strings.Contains(got, want[len("error: "):])) {
				t.Errorf("%s = %s, want %s", expression, got, want)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("%s does not end", expression)
		}
	}
}
