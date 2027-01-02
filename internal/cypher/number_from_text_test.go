package cypher

import (
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// The results are those of Neo4j 2026.11. Neo4j 5 gives null for these texts.
func TestNumberLiteralsInTexts(t *testing.T) {
	for text, want := range map[string][2]any{
		"0x1F": {31.0, int64(31)}, "-0x1_f ": {-31.0, int64(-31)}, "0o17": {15.0, int64(15)}, "0x1Fd": {509.0, int64(509)},
		"1_000": {1000.0, int64(1000)}, "1_000.5": {1000.5, int64(1000)}, "- 5": {-5.0, int64(-5)},
		"1.5F": {1.5, int64(1)}, "1_0e1_0": {1e11, int64(1e11)},
		"0x7FFFFFFFFFFFFFFF":  {9.223372036854776e+18, int64(9223372036854775807)},
		"-0x8000000000000000": {-9.223372036854776e+18, int64(-9223372036854775808)},
		"0x8000000000000000":  {nil, nil}, "+0x1F": {nil, nil}, "0X1f": {nil, nil}, "0x1F_": {nil, nil}, "1__0": {nil, nil}, "0o18": {nil, nil},
		"0b11": {nil, nil}, "5d": {5.0, nil}, "017": {17.0, int64(17)}, "": {nil, nil}, "-": {nil, nil},
	} {
		row := runP(t, graph.New(), "RETURN toFloat($text), toInteger($text), toIntegerOrNull($text)", Params{"text": text}).Rows[0]
		if row[0] != want[0] || row[1] != want[1] || row[2] != want[1] {
			t.Errorf("%q: got %v, want %v", text, row, want)
		}
	}
}
