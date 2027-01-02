package bolt

import (
	"bytes"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// Without an order of their own, maps and properties have one that is always
// the same.
func TestOrderOfMapKeys(t *testing.T) {
	properties := map[string]any{"zebra": int64(1), "apple": int64(2), "name": int64(3), "age": int64(4), "b": int64(5)}
	wanted := NewPacker()
	wanted.PackMapStart(5)
	for _, key := range []string{"age", "apple", "b", "name", "zebra"} {
		wanted.PackString(key)
		wanted.PackInt(properties[key].(int64))
	}
	for _, value := range []any{properties, &graph.Node{ID: 1, Props: properties}, &graph.Relationship{ID: 1, Type: "R", Props: properties}} {
		packer := NewPacker()
		DialectFor(5, 8).Encode(packer, value)
		if !bytes.Contains(packer.Bytes(), wanted.Bytes()) {
			t.Errorf("the keys of %T are not in order", value)
		}
	}
}

func BenchmarkEncodeMap(b *testing.B) {
	properties, packer := map[string]any{"zebra": int64(1), "apple": int64(2), "name": "a name", "age": int64(4), "b": int64(5)}, NewPacker()
	for b.Loop() {
		packer.Reset()
		DialectFor(5, 8).Encode(packer, properties)
	}
}
