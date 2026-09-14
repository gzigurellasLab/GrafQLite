package storage

import (
	"bytes"
	"testing"
)

func TestMarshalMutationsIsDeterministicForPropertyMaps(t *testing.T) {
	mutation := Mutation{
		Op: opCreateNode,
		ID: 42,
		Props: map[string]any{
			"zeta":  int64(3),
			"alpha": "first",
			"mid":   true,
		},
	}
	want := MarshalMutations([]Mutation{mutation})
	for i := 0; i < 100; i++ {
		if got := MarshalMutations([]Mutation{mutation}); !bytes.Equal(got, want) {
			t.Fatalf("mutation encoding changed on iteration %d", i)
		}
	}
}
