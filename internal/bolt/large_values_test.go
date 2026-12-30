package bolt

import (
	"bufio"
	"bytes"
	"reflect"
	"strings"
	"testing"
)

func TestSizesAroundTheLengthTags(t *testing.T) {
	for _, size := range []int{255, 256, 65_535, 65_536, 70_000} {
		list := make([]any, size)
		entries := make(map[string]any, size)
		for i := range list {
			list[i] = int64(i)
			entries[strings.Repeat("k", i%7)+string(rune(i+0x10000))] = int64(i)
		}
		for name, value := range map[string]any{
			"string": strings.Repeat("s", size),
			"bytes":  bytes.Repeat([]byte{7}, size),
			"list":   list,
			"map":    entries,
		} {
			packer := NewPacker()
			EncodeValue(packer, value)
			var wire bytes.Buffer
			if err := WriteMessage(bufio.NewWriter(&wire), packer.Bytes()); err != nil {
				t.Fatal(err)
			}
			message, err := ReadMessage(bufio.NewReader(&wire))
			if err != nil {
				t.Fatal(err)
			}
			unpacker := NewUnpacker(message)
			got, err := unpacker.ReadValue()
			if err != nil || !reflect.DeepEqual(got, value) || unpacker.remaining() != 0 {
				t.Errorf("%s of size %d changed on the wire: err=%v, %d bytes left", name, size, err, unpacker.remaining())
			}
		}
	}
}

// A message can declare billions of elements in a few bytes.
func TestDeclaredSizeBeyondTheMessage(t *testing.T) {
	for _, tag := range []byte{bytes32Tag, string32Tag, list32Tag, map32Tag} {
		if value, err := NewUnpacker([]byte{tag, 0xFF, 0xFF, 0xFF, 0xFF, 0x01}).ReadValue(); err == nil {
			t.Errorf("tag %X: got %T, want an error", tag, value)
		}
	}
}
