package cypher

import (
	"reflect"
	"testing"
)

func TestTemporalComparison(t *testing.T) {
	g := fixture(t)
	cases := []struct {
		q    string
		want any
	}{
		{`RETURN date("2020-01-01") < date("2021-01-01")`, true},
		{`RETURN date("2021-01-01") > date("2020-01-01")`, true},
		{`RETURN date("2020-01-01") <= date("2020-01-01")`, true},
		{`RETURN date("2020-01-01") = date("2020-01-01")`, true},
		{`RETURN date("2020-01-01") < date("2019-01-01")`, false},
	}
	for _, c := range cases {
		res := run(t, g, c.q)
		if got := col(res, 0); !reflect.DeepEqual(got, []any{c.want}) {
			t.Fatalf("%q: got %v want %v", c.q, got, c.want)
		}
	}
}

func TestTemporalOrdering(t *testing.T) {
	g := fixture(t)
	res := run(t, g, `UNWIND [date("2020-01-01"), date("2019-01-01"), date("2021-01-01")] AS d RETURN toString(d) AS s ORDER BY d`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{"2019-01-01", "2020-01-01", "2021-01-01"}) {
		t.Fatalf("temporal order: %v", got)
	}
	// Comparing points yields null (not orderable).
	res = run(t, g, `RETURN point({x:1,y:1}) < point({x:2,y:2})`)
	if got := res.Rows[0][0]; got != nil {
		t.Fatalf("point comparison = %v, want null", got)
	}
	// durationBetween.
	res = run(t, g, `RETURN toString(duration.between(date("2020-01-01"), date("2020-01-02")))`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{"P1D"}) {
		t.Fatalf("duration.between: %v", got)
	}
}
