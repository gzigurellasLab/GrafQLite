package cypher

import (
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func TestDifferentialRelationshipScanHintWithKeywordType(t *testing.T) {
	g := graph.New()
	start, err := g.AddNode([]string{"Chain"}, graph.Properties{"name": "A"})
	if err != nil {
		t.Fatal(err)
	}
	end, err := g.AddNode([]string{"Chain"}, graph.Properties{"name": "B"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.AddRel("NEXT", start, end, nil); err != nil {
		t.Fatal(err)
	}
	query, err := Parse(`MATCH (a:Chain)-[r:NEXT]->(b:Chain) USING SCAN r:NEXT RETURN a.name AS start, b.name AS end ORDER BY start, end`)
	if err != nil {
		t.Fatal(err)
	}
	result, err := Exec(g, query)
	if err != nil {
		t.Fatal(err)
	}
	if result.RowCount() != 1 || result.Rows[0][0] != "A" || result.Rows[0][1] != "B" {
		t.Fatalf("relationship scan hint rows = %#v, want [[A B]]", result.Rows)
	}
	caseResult, err := Exec(g, mustParse(t, `RETURN CASE WHEN true THEN 3 END AS end ORDER BY end`))
	if err != nil || caseResult.RowCount() != 1 || caseResult.Rows[0][0] != int64(3) {
		t.Fatalf("CASE END keyword behavior = %#v, err=%v", caseResult, err)
	}
}

func TestDifferentialNegativeDurationSubsecond(t *testing.T) {
	got, err := parseDuration("-P2DT0.000000001S")
	if err != nil {
		t.Fatal(err)
	}
	if got.Days != -2 || got.Seconds != 0 || got.Nanos != -1 {
		t.Fatalf("negative duration = %#v, want days=-2 seconds=0 nanos=-1", got)
	}
}

func TestMultiplyDurationInt64SignedOverflow(t *testing.T) {
	max := int64(^uint64(0) >> 1)
	min := -max - 1
	for _, test := range []struct {
		value, multiplier int64
		want              int64
		wantOK            bool
	}{
		{value: 0, multiplier: min, want: 0, wantOK: true},
		{value: 2, multiplier: -3, want: -6, wantOK: true},
		{value: -2, multiplier: -3, want: 6, wantOK: true},
		{value: max, multiplier: 1, want: max, wantOK: true},
		{value: min, multiplier: 1, want: min, wantOK: true},
		{value: max, multiplier: 2, wantOK: false},
		{value: 1, multiplier: min, want: min, wantOK: true},
		{value: 2, multiplier: min, wantOK: false},
		{value: min, multiplier: 2, wantOK: false},
		{value: min, multiplier: -1, wantOK: false},
	} {
		got, ok := multiplyDurationInt64(test.value, test.multiplier)
		if got != test.want || ok != test.wantOK {
			t.Errorf("multiplyDurationInt64(%d, %d) = (%d, %t), want (%d, %t)", test.value, test.multiplier, got, ok, test.want, test.wantOK)
		}
	}
}
