package bolt

import (
	"math"
	"reflect"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// The bytes are those of Neo4j 2026.11.
func TestVectorsOfBolt6(t *testing.T) {
	for _, test := range []struct {
		vector graph.Vector
		mark   byte
		data   []byte
	}{
		{graph.NewVector("INTEGER8", []any{int64(5), int64(-6)}), 0xC8, []byte{5, 0xFA}},
		{graph.NewVector("INTEGER16", []any{int64(-4), int64(math.MaxInt16)}), 0xC9, []byte{0xFF, 0xFC, 0x7F, 0xFF}},
		{graph.NewVector("INTEGER32", []any{int64(3), int64(math.MinInt32)}), 0xCA, []byte{0, 0, 0, 3, 0x80, 0, 0, 0}},
		{graph.NewVector("INTEGER64", []any{int64(math.MinInt64), int64(-2)}), 0xCB, []byte{0x80, 0, 0, 0, 0, 0, 0, 0, 255, 255, 255, 255, 255, 255, 255, 254}},
		{graph.NewVector("FLOAT32", []any{float32(1), float32(2.5)}), 0xC6, []byte{0x3F, 0x80, 0, 0, 0x40, 0x20, 0, 0}},
		{graph.NewVector("FLOAT64", []any{1.5}), 0xC1, []byte{0x3F, 0xF8, 0, 0, 0, 0, 0, 0}},
	} {
		packer := NewPacker()
		DialectFor(6, 0).Encode(packer, test.vector)
		sent, err := NewUnpacker(packer.Bytes()).ReadValue()
		if want := (&PackStruct{Tag: tagVector, Fields: []any{[]byte{test.mark}, test.data}}); err != nil || !reflect.DeepEqual(sent, want) {
			t.Errorf("%v is sent as %v, %v", test.vector, sent, err)
		}
		if got, err := DialectFor(6, 0).Decode(sent); err != nil || !reflect.DeepEqual(got, test.vector) {
			t.Errorf("%v is read as %#v, %v", test.vector, got, err)
		}
		if _, err := DialectFor(5, 8).Decode(sent); err == nil {
			t.Error("Bolt 5.8 reads a vector")
		}

		packer = NewPacker()
		DialectFor(5, 8).Encode(packer, test.vector)
		if list, err := NewUnpacker(packer.Bytes()).ReadValue(); err != nil || len(list.([]any)) != len(test.vector.Coordinates()) {
			t.Errorf("Bolt 5.8 sends %v, %v", list, err)
		}
	}
	for _, test := range []struct {
		fields []any
		want   string
	}{
		{[]any{[]byte{0xC7}, []byte{0}}, `Illegal value for field "type": Given type is not a valid vector value type`},
		{[]any{[]byte{0xC6, 0xC6}, []byte{0}}, "Value of size 2 exceeded limit of 1"},
		{[]any{[]byte{0xC6}, "text"}, "Unexpected type: Expected BYTES but got STRING"},
		{[]any{[]byte{0xC6}, []byte{}}, "cypher: 22NBE: Invalid vector dimensions. The number of vector dimensions must be between 1 and 4096, but is 0."},
		{[]any{[]byte{0xC8}, make([]byte, 4097)}, "cypher: 22NBE: Invalid vector dimensions. The number of vector dimensions must be between 1 and 4096, but is 4097."},
		{[]any{[]byte{0xC6}, []byte{0x7F, 0x80, 0, 0}}, "cypher: 22NBG: Invalid vector coordinates. The vector coordinates must be finite, but are [Infinity]."},
	} {
		if value, err := DialectFor(6, 0).Decode(&PackStruct{Tag: tagVector, Fields: test.fields}); err == nil || err.Error() != test.want {
			t.Errorf("%v, %v; want %s", value, err, test.want)
		}
	}
}

func TestUUIDsOfBolt61(t *testing.T) {
	id := cypher.UUIDValue{0x55, 0x0e, 0x84, 0x00, 0xe2, 0x9b, 0x41, 0xd4, 0xa7, 0x16, 0x44, 0x66, 0x55, 0x44, 0x00, 0x01}
	for minor, want := range []any{id.String(), id} {
		packer := NewPacker()
		dialect := DialectFor(6, byte(minor))
		dialect.Encode(packer, id)
		sent, err := NewUnpacker(packer.Bytes()).ReadValue()
		if err != nil || sent != want {
			t.Errorf("Bolt 6.%d sends %v, %v", minor, sent, err)
		}
		if got, err := dialect.Decode(id); (err == nil) != (minor == 1) || minor == 1 && got != id {
			t.Errorf("Bolt 6.%d reads %v, %v", minor, got, err)
		}
	}
}
