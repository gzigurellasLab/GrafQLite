package cypher

import (
	"math"
	"reflect"
	"testing"
)

// TestWASMEncodeArgs exercises every branch of the argument serializer.
func TestWASMEncodeArgs(t *testing.T) {
	cases := []struct {
		name string
		args []any
		want string
		err  bool
	}{
		{"nil", nil, `[]`, false},
		{"bool", []any{true}, `[true]`, false},
		{"int", []any{int64(5)}, `[5]`, false},
		{"float", []any{1.5}, `[1.5]`, false},
		{"nan", []any{math.NaN()}, ``, true},
		{"string", []any{"hi"}, `["hi"]`, false},
		{"default", []any{struct{}{}}, `["{}"]`, false},
	}
	for _, c := range cases {
		got, err := encodeWASMArgs(c.args)
		if c.err != (err != nil) {
			t.Fatalf("%s: error=%v wantErr=%v", c.name, err, c.err)
		}
		if !c.err && string(got) != c.want {
			t.Fatalf("%s: got %q want %q", c.name, got, c.want)
		}
	}
}

// TestWASMDecodeRows exercises the result decoder across every JSON cell type and the error paths.
func TestWASMDecodeRows(t *testing.T) {
	rows, err := decodeWASMRows([]byte(`[[null,true,false,"s",3,2.5]]`))
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	want := []any{nil, true, false, "s", int64(3), 2.5}
	if len(rows) != 1 || len(rows[0]) != len(want) {
		t.Fatalf("rows shape: got %d rows of %v", len(rows), rows)
	}
	for i := range want {
		if !reflect.DeepEqual(rows[0][i], want[i]) {
			t.Fatalf("row 0 col %d: got %#v want %#v", i, rows[0][i], want[i])
		}
	}
	if _, err := decodeWASMRows([]byte(`{not json`)); err == nil {
		t.Fatalf("expected an error for malformed result JSON")
	}
	if _, err := decodeWASMRows([]byte(`{"a":1}`)); err == nil {
		t.Fatalf("expected an error when the result is not an array of rows")
	}
}

// TestWASMLoadMissingInvoke verifies a module that exports memory but no invoke function is rejected.
func TestWASMLoadMissingInvoke(t *testing.T) {
	ResetProcedures()
	bin := buildMemoryOnlyModule(1) // valid module exporting only "memory"
	if _, err := LoadWASMProcedure("test.wasm.noinvoke", bin, nil, TxReadOnly); err == nil {
		t.Fatalf("expected an error for a module with no invoke export")
	}
}

// TestWASMCloseRuntime verifies CloseWASMRuntime is idempotent and lets the runtime be rebuilt.
func TestWASMCloseRuntime(t *testing.T) {
	CloseWASMRuntime() // closes (or is a no-op when already closed)
	CloseWASMRuntime() // second call must not panic on the nil runtime
	if rt := wasmHost(); rt == nil {
		t.Fatalf("wasmHost should lazily rebuild after CloseWASMRuntime")
	}
	CloseWASMRuntime()
}

// buildMemoryOnlyModule emits a minimal valid module that exports only linear memory (no invoke),
// used to exercise the loader's missing-export error path.
func buildMemoryOnlyModule(pages uint32) []byte {
	var b []byte
	b = append(b, 0x00, 'a', 's', 'm', 0x01, 0x00, 0x00, 0x00)

	var ms []byte
	ms = append(ms, 0x01, 0x00) // count=1; limits flags=0 (no max)
	ms = append(ms, leb128u(pages)...)
	b = append(b, section(5, ms)...)

	var es []byte
	es = append(es, 0x01) // count=1
	es = append(es, leb128u(6)...)
	es = append(es, 'm', 'e', 'm', 'o', 'r', 'y')
	es = append(es, 0x02, 0x00) // kind=memory, index=0
	b = append(b, section(7, es)...)

	return b
}
