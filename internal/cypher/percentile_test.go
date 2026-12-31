package cypher

import (
	"errors"
	"math"
	"reflect"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// The expected values come from Neo4j 5.26 and 2026.11.
func TestPercentilesAndDeviations(t *testing.T) {
	const undefined = "0.0 / 0.0"
	for query, want := range map[string][]any{
		// An exact position returns the value itself, with its type.
		"UNWIND [1, 2, 3] AS x RETURN percentileCont(x, 0.5), percentileCont(x, 0.25)":                   {int64(2), 1.5},
		"UNWIND [1.0, 3] AS x RETURN percentileCont(x, 0), percentileCont(x, 1), percentileCont(x, 0.5)": {1.0, int64(3), 2.0},
		"UNWIND [9007199254740993, 9007199254740995] AS x RETURN percentileCont(x, 0)":                   {int64(9007199254740993)},
		// The discrete percentile is the first value that covers this part of the group.
		"UNWIND [1, 2, 3, 4] AS x RETURN percentileDisc(x, 0), percentileDisc(x, 0.25), percentileDisc(x, 0.26), percentileDisc(x, 0.75), percentileDisc(x, 1)": {
			int64(1), int64(1), int64(2), int64(3), int64(4)},
		"UNWIND [1, 2, 3, 4, 5] AS x RETURN percentileDisc(x, 0.4), percentileDisc(x, 0.5), percentileDisc(x, 0.99)": {int64(2), int64(3), int64(5)},
		"UNWIND [1, " + undefined + ", 3] AS x RETURN percentileCont(x, 0.5), percentileDisc(x, 0)":                  {int64(3), int64(1)},
		// The first value that is not null decides the percentile.
		"UNWIND [[null, 1.0], [2, 0.5], [1, 0.0]] AS r RETURN percentileCont(r[0], r[1]), percentileDisc(r[0], r[1])": {1.5, int64(1)},
		"UNWIND [[1, 0.0], [2, 5.0]] AS r RETURN percentileCont(r[0], r[1])":                                          {int64(1)},
		"UNWIND [[null, 5.0]] AS r RETURN percentileCont(r[0], r[1])":                                                 {nil},
		"UNWIND [1, 2] AS x WITH x, 0.5 AS p RETURN 1 + percentileCont(x, p)":                                         {2.5},
		"UNWIND [5] AS x RETURN stdev(x), stdevp(x), stdev(DISTINCT x)":                                               {0.0, 0.0, 0.0},
		"UNWIND [] AS x RETURN stdev(x), percentileCont(x, 0.5)":                                                      {nil, nil},
		"CYPHER 25 UNWIND [5] AS x RETURN stdev_samp(x), percentile_cont(x, 0.5), percentile_disc(x, 0.5)":            {0.0, int64(5), int64(5)},
	} {
		result, err := Exec(graph.New(), mustParse(t, query))
		if err != nil {
			t.Errorf("%s: %v", query, err)
		} else if got := result.Rows[0]; !reflect.DeepEqual(got, want) {
			t.Errorf("%s\n got %#v\nwant %#v", query, got, want)
		}
	}

	result, err := Exec(graph.New(), mustParse(t, "UNWIND [[1, 1, 0.0], [1, 2, 0.0], [2, 1, 1.0], [2, 2, 1.0]] AS r RETURN r[0] AS k, percentileCont(r[1], r[2]) AS a ORDER BY k"))
	if err != nil {
		t.Fatal(err)
	}
	if want := [][]any{{int64(1), int64(1)}, {int64(2), int64(2)}}; !reflect.DeepEqual(result.Rows, want) {
		t.Errorf("percentile of each group = %v, want %v", result.Rows, want)
	}
}

func TestInvalidPercentiles(t *testing.T) {
	const rule = "is not a valid argument, must be a number in the range 0.0 to 1.0"
	for _, literal := range []string{"1.5", "-0.5", "-1", "null"} {
		for _, list := range []string{"[]", "[1]"} {
			q, err := Parse("UNWIND " + list + " AS x RETURN percentileDisc(x, " + literal + ") AS a")
			if err == nil {
				err = AnalyzeQuery(q)
			}
			if want := "cypher: Invalid input '" + strings.ToUpper(literal) + "' " + rule; err == nil || err.Error() != want {
				t.Errorf("literal %s of %s: error %v, want %q", literal, list, err, want)
			}
		}
	}
	for text, value := range map[string]any{"1.5": 1.5, "-1.0": int64(-1), "null": nil, "NaN": math.NaN()} {
		_, err := ExecParams(graph.New(), mustParse(t, "UNWIND [1] AS x RETURN percentileCont(x, $p) AS a"), Params{"p": value})
		var argument *ArgumentError
		if want := "cypher: Invalid input '" + text + "' " + rule; !errors.As(err, &argument) || err.Error() != want {
			t.Errorf("parameter %s: error %v, want ArgumentError %q", text, err, want)
		}
	}
	if _, err := ExecParams(graph.New(), mustParse(t, "UNWIND [1] AS x RETURN percentileCont(x, $p) AS a"), Params{"p": "a"}); err == nil {
		t.Error("a STRING percentile was accepted")
	}
}
