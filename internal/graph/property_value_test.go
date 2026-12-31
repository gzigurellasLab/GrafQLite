package graph

import (
	"math"
	"reflect"
	"testing"
)

type testTemporalValue string

func (value testTemporalValue) TemporalString() string { return string(value) }

type testUUIDValue struct{}

func (testUUIDValue) UUIDBytes() [16]byte { return [16]byte{} }

func TestValidateStorablePropertyLists(t *testing.T) {
	for _, value := range []any{
		[]any{},
		[]any{int64(1), int64(2)},
		[]any{float64(1), float64(2.5)},
		[]any{int64(1), float64(2.5)},
		[]any{"one", "two"},
		[]any{true, false},
		[]any{testTemporalValue("2026-10-02"), testTemporalValue("2026-10-03")},
		[]any{testUUIDValue{}, testUUIDValue{}},
		[]any{NewVector("FLOAT32", []any{float64(1)}), NewVector("INTEGER8", []any{int64(1), int64(2)})},
	} {
		if err := ValidateValue(value); err != nil {
			t.Errorf("valid storable property list %#v rejected: %v", value, err)
		}
	}
	for _, test := range []struct {
		name  string
		value any
	}{
		{name: "heterogeneous scalar types", value: []any{int64(1), "two"}},
		{name: "null element", value: []any{int64(1), nil}},
		{name: "nested collection", value: []any{[]any{int64(1)}}},
		{name: "vector after number", value: []any{int64(1), NewVector("FLOAT32", []any{float64(1)})}},
		{name: "invalid vector element", value: []any{NewVector("FLOAT32", nil)}},
		{name: "float32 vector element", value: []any{Float32List{1}}},
		{name: "unsupported element", value: []any{struct{}{}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			if err := ValidateValue(test.value); err == nil {
				t.Fatalf("invalid property list %#v accepted", test.value)
			}
		})
	}
}

func TestNormalizeStoredPropertyValueCopiesAndPromotesLists(t *testing.T) {
	if got := normalizeStoredPropertyValue(int64(1)); got != int64(1) {
		t.Fatalf("scalar normalization = %#v, want unchanged scalar", got)
	}
	input := []any{int64(1), int64(2)}
	got, ok := normalizeStoredPropertyValue(input).([]any)
	if !ok || !reflect.DeepEqual(got, input) {
		t.Fatalf("integer list normalization = %#v, want %#v", got, input)
	}
	got[0] = int64(9)
	if input[0] != int64(1) {
		t.Fatalf("normalization retained caller's slice alias: %#v", input)
	}
	empty, ok := normalizeStoredPropertyValue([]any{}).([]any)
	if !ok || empty == nil || len(empty) != 0 {
		t.Fatalf("empty list normalization = %#v, want non-nil empty list", empty)
	}
}

func TestStorageNormalizesNumericPropertyLists(t *testing.T) {
	engines := []struct {
		name string
		new  func() StorageEngine
	}{
		{name: "memory", new: func() StorageEngine { return NewInMemory() }},
		{name: "dense", new: func() StorageEngine { return NewDense() }},
	}
	for _, test := range engines {
		t.Run(test.name, func(t *testing.T) {
			g := NewWithEngine(test.new())
			emptyID, err := g.AddNode([]string{"EmptyList"}, Properties{"values": []any{}})
			if err != nil {
				t.Fatalf("add node with empty property list: %v", err)
			}
			if got, ok := g.Node(emptyID).Props["values"].([]any); !ok || got == nil || len(got) != 0 {
				t.Fatalf("stored empty list = %#v, want non-nil empty list", g.Node(emptyID).Props["values"])
			}
			id, err := g.AddNode([]string{"NumericList"}, Properties{"values": []any{int64(1), float64(2.5)}})
			if err != nil {
				t.Fatalf("add node with mixed numeric list: %v", err)
			}
			want := []any{float64(1), float64(2.5)}
			if got := g.Node(id).Props["values"]; !reflect.DeepEqual(got, want) {
				t.Fatalf("stored numeric list = %#v, want coerced float list %#v", got, want)
			}
			if _, err := g.AddNode([]string{"InvalidList"}, Properties{"values": []any{int64(1), "two"}}); err == nil {
				t.Fatal("heterogeneous scalar property list accepted")
			}
			if g.NodeCount() != 2 {
				t.Fatalf("failed property write changed graph node count to %d", g.NodeCount())
			}
			if err := g.SetNodeProp(id, "values", []any{int64(2), float64(math.Pi)}); err != nil {
				t.Fatalf("set mixed numeric property list: %v", err)
			}
			want = []any{float64(2), math.Pi}
			if got := g.Node(id).Props["values"]; !reflect.DeepEqual(got, want) {
				t.Fatalf("updated numeric list = %#v, want coerced float list %#v", got, want)
			}
			relID, err := g.AddRel("NUMERIC_VALUES", id, id, Properties{"values": []any{int64(1), float64(2.5)}})
			if err != nil {
				t.Fatalf("add relationship with mixed numeric list: %v", err)
			}
			if got := g.Rel(relID).Props["values"]; !reflect.DeepEqual(got, []any{float64(1), float64(2.5)}) {
				t.Fatalf("stored relationship numeric list = %#v", got)
			}
			if _, err := g.AddRel("INVALID", id, id, Properties{"values": []any{int64(1), "two"}}); err == nil {
				t.Fatal("heterogeneous relationship property list accepted")
			}
			if g.RelCount() != 1 {
				t.Fatalf("failed relationship property write changed relationship count to %d", g.RelCount())
			}
		})
	}
}
