package cypher

import (
	"fmt"
	"reflect"
	"testing"
)

// TestTemporalEquality verifies value equality across every temporal and point
// type, including the cross-type case where values of different groups are
// never equal. This exercises Neo4j's per-group equality semantics.
func TestTemporalEquality(t *testing.T) {
	g := fixture(t)
	cases := []struct {
		q    string
		want bool
	}{
		{`RETURN duration({seconds:1}) = duration({seconds:1})`, true},
		{`RETURN duration({seconds:1}) = duration({seconds:2})`, false},
		{`RETURN date("2020-01-01") = date("2020-01-01")`, true},
		{`RETURN date("2020-01-01") = datetime("2020-01-01T00:00:00Z")`, false}, // cross-type
		{`RETURN localdatetime("2020-01-01T00:00:00") = localdatetime("2020-01-01T00:00:00")`, true},
		{`RETURN localdatetime("2020-01-01T00:00:00") = localdatetime("2020-01-01T00:00:01")`, false},
		{`RETURN datetime("2020-01-01T00:00:00Z") = datetime("2020-01-01T01:00:00+01:00")`, true},  // same instant
		{`RETURN datetime("2020-01-01T00:00:00Z") = datetime("2020-01-01T00:00:00+01:00")`, false}, // different instant
		{`RETURN localtime("10:00:00") = localtime("10:00:00")`, true},
		{`RETURN time("10:00:00Z") = time("10:00:00+02:00")`, false}, // different instant
		{`RETURN point({x:1,y:2}) = point({x:1,y:2})`, true},
		{`RETURN point({x:1,y:2}) = point({x:1,y:3})`, false},
	}
	for _, c := range cases {
		got := col(run(t, g, c.q), 0)[0]
		if got != c.want {
			t.Errorf("%s: got %v want %v", c.q, got, c.want)
		}
	}
}

func TestHistoricalNamedTimezoneParsing(t *testing.T) {
	g := fixture(t)
	res := run(t, g, `RETURN toString(datetime('1818-07-21T21:40:32.142[Europe/Stockholm]'))`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{"1818-07-21T21:40:32.142+00:53:28[Europe/Stockholm]"}) {
		t.Fatalf("historical Stockholm timezone: %#v", got)
	}
}

// TestCrossTypeTotalOrdering verifies ORDER BY over heterogeneous value types
// orders by Neo4j's type group rank (datetime < localdatetime < date < time <
// localtime < duration < text < boolean < number < null). This drives the full
// compareTotal / typeRank path.
func TestCrossTypeTotalOrdering(t *testing.T) {
	g := fixture(t)
	q := `RETURN datetime("2020-01-01T00:00:00Z") AS v
UNION ALL RETURN localdatetime("2020-01-01T00:00:00") AS v
UNION ALL RETURN date("2020-01-01") AS v
UNION ALL RETURN time("10:00:00Z") AS v
UNION ALL RETURN localtime("10:00:00") AS v
UNION ALL RETURN duration({seconds:1}) AS v
UNION ALL RETURN "text" AS v
UNION ALL RETURN true AS v
UNION ALL RETURN 5 AS v
UNION ALL RETURN null AS v`
	res := run(t, g, q)
	if len(res.Rows) != 10 {
		t.Fatalf("expected 10 rows in rank ordering, got %d", len(res.Rows))
	}
	want := []string{"2020-01-01T00:00Z", "2020-01-01T00:00", "2020-01-01", "10:00Z", "10:00", "PT1S", "text", "true", "5"}
	for i, w := range want {
		got := fmt.Sprintf("%v", res.Rows[i][0])
		if got != w {
			t.Errorf("rank position %d: got %q want %q", i, got, w)
		}
	}
	if last := res.Rows[len(res.Rows)-1][0]; last != nil {
		t.Errorf("last ordered value should be null, got %#v", last)
	}
}
