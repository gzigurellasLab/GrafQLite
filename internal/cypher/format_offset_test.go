package cypher

import (
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// The results are those of Neo4j 2026.11.
func TestFormatsOffsetsWithSeconds(t *testing.T) {
	patterns := []string{"X", "XX", "XXX", "XXXX", "XXXXX", "x", "xx", "xxx", "xxxx", "xxxxx", "Z", "ZZZ", "ZZZZ", "ZZZZZ", "O", "OOOO"}
	for _, test := range []struct {
		offset string
		want   []string
	}{
		{"+05:30:15", []string{"+0530", "+0530", "+05:30", "+053015", "+05:30:15", "+0530", "+0530", "+05:30", "+053015", "+05:30:15", "+0530", "+0530", "GMT+05:30:15", "+05:30:15", "GMT+5:30:15", "GMT+05:30:15"}},
		{"-05:30:15", []string{"-0530", "-0530", "-05:30", "-053015", "-05:30:15", "-0530", "-0530", "-05:30", "-053015", "-05:30:15", "-0530", "-0530", "GMT-05:30:15", "-05:30:15", "GMT-5:30:15", "GMT-05:30:15"}},
		{"-00:00:15", []string{"Z", "Z", "Z", "-000015", "-00:00:15", "+00", "+0000", "+00:00", "-000015", "-00:00:15", "+0000", "+0000", "GMT-00:00:15", "-00:00:15", "GMT-0:00:15", "GMT-00:00:15"}},
		{"+00:05:07", []string{"+0005", "+0005", "+00:05", "+000507", "+00:05:07", "+0005", "+0005", "+00:05", "+000507", "+00:05:07", "+0005", "+0005", "GMT+00:05:07", "+00:05:07", "GMT+0:05:07", "GMT+00:05:07"}},
		{"+02:00", []string{"+02", "+0200", "+02:00", "+0200", "+02:00", "+02", "+0200", "+02:00", "+0200", "+02:00", "+0200", "+0200", "GMT+02:00", "+02:00", "GMT+2", "GMT+02:00"}},
		{"-00:30", []string{"-0030", "-0030", "-00:30", "-0030", "-00:30", "-0030", "-0030", "-00:30", "-0030", "-00:30", "-0030", "-0030", "GMT-00:30", "-00:30", "GMT-0:30", "GMT-00:30"}},
		{"Z", []string{"Z", "Z", "Z", "Z", "Z", "+00", "+0000", "+00:00", "+0000", "+00:00", "+0000", "+0000", "GMT", "Z", "GMT", "GMT"}},
	} {
		for index, pattern := range patterns {
			call := "format(datetime('2020-08-09T14:20:30" + test.offset + "'), '" + pattern + "')"
			result, err := Exec(graph.New(), mustParse(t, "CYPHER 25 RETURN "+call))
			if err != nil {
				t.Errorf("%s: %v", call, err)
			} else if result.Rows[0][0] != test.want[index] {
				t.Errorf("%s = %v, want %s", call, result.Rows[0][0], test.want[index])
			}
		}
	}
}
