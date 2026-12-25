package cypher

import (
	"testing"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func TestVectorAndLimitHelpers(t *testing.T) {
	for _, value := range []any{
		[]float32{1, 2},
		[]int64{1, 2},
		[]float64{1, 2},
		[]int{1, 2},
		[]any{int64(1), 2, float64(3), float32(4)},
	} {
		vec, ok := toFloat32Vec(value)
		if !ok || len(vec) != 2 && len(vec) != 4 {
			t.Fatalf("toFloat32Vec(%T) = %v, %v", value, vec, ok)
		}
	}
	if _, ok := toFloat32Vec([]any{struct{}{}}); ok {
		t.Fatal("unsupported vector element must be rejected")
	}
	if _, ok := toFloat32Vec("not a vector"); ok {
		t.Fatal("unsupported vector type must be rejected")
	}

	if distance, err := vectorDistance([]int64{1, 0}, []float64{1, 0}); err != nil || distance != 0 {
		t.Fatalf("vectorDistance equal vectors = %v, %v", distance, err)
	}
	for _, pair := range [][2]any{
		{"bad", []int64{1}},
		{[]int64{1}, "bad"},
		{[]int64{1}, []int64{1, 2}},
	} {
		if _, err := vectorDistance(pair[0], pair[1]); err == nil {
			t.Fatalf("vectorDistance(%T, %T) should fail", pair[0], pair[1])
		}
	}

	for _, test := range []struct {
		expr Expr
		want int
		ok   bool
	}{
		{LitExpr{Val: int64(3)}, 3, true},
		{LitExpr{Val: int(-2)}, -2, false},
		{LitExpr{Val: float64(3)}, 3, true},
		{LitExpr{Val: 3.5}, 3, false},
		{LitExpr{Val: "3"}, 0, false},
		{VarExpr{Name: "n"}, 0, false},
	} {
		got, ok := evalConstInt(test.expr)
		if got != test.want || ok != test.ok {
			t.Errorf("evalConstInt(%#v) = %d, %v; want %d, %v", test.expr, got, ok, test.want, test.ok)
		}
	}
}

func TestPatternAnchoringHelper(t *testing.T) {
	if patternAnchoredAt(Pattern{}, "n") {
		t.Fatal("empty pattern cannot be anchored")
	}
	if patternAnchoredAt(Pattern{Elements: []PatternElem{RelElem{}}}, "n") {
		t.Fatal("relationship cannot anchor a node seek")
	}
	if patternAnchoredAt(Pattern{Elements: []PatternElem{NodeElem{Var: "other"}}}, "n") {
		t.Fatal("different variable cannot anchor the seek")
	}
	if !patternAnchoredAt(Pattern{Elements: []PatternElem{NodeElem{Var: "n"}}}, "n") {
		t.Fatal("matching node variable should anchor the seek")
	}
}

func TestDeleteValueShapes(t *testing.T) {
	g := graph.New()
	a, err := g.AddNode(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	b, err := g.AddNode(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	rid, err := g.AddRel("E", a, b, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := deleteValue(g, nil, false); err != nil {
		t.Fatal(err)
	}
	if err := deleteValue(g, PathValue{}, false); err != nil {
		t.Fatal(err)
	}
	if err := deleteValue(g, []any{}, false); err != nil {
		t.Fatal(err)
	}
	if err := deleteValue(g, g.Rel(rid), false); err != nil {
		t.Fatal(err)
	}
	if err := deleteValue(g, []any{g.Node(a)}, true); err != nil {
		t.Fatal(err)
	}
}

func TestTemporalAccessorsAndDigitHelper(t *testing.T) {
	now := time.Date(2024, time.January, 2, 3, 4, 5, 0, time.UTC)
	if (DateValue{t: now}).Time() != now || (DateTimeValue{t: now}).Time() != now ||
		(LocalDateTimeValue{t: now}).Time() != now || (TimeValue{t: now}).Time() != now ||
		(LocalTimeValue{t: now}).Time() != now {
		t.Fatal("temporal Time accessors changed the stored instant")
	}
	if !isDigitRune('7') || isDigitRune('x') {
		t.Fatal("digit helper returned an incorrect result")
	}
}
