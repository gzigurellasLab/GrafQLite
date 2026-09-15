package cypher

import (
	"testing"

	"github.com/gzigurella/GrafQLite/internal/graph"
)

// leb128s encodes v as a signed LEB128 integer (the form WebAssembly uses for i32.const).
func leb128s(v int32) []byte {
	var b []byte
	for {
		byte_ := byte(v & 0x7f)
		v >>= 7
		more := (v != 0 && v != -1) || (v == 0 && byte_&0x40 != 0)
		if more {
			b = append(b, byte_|0x80)
		} else {
			return append(b, byte_)
		}
	}
}

// leb128u encodes v as an unsigned LEB128 integer (used for lengths and section sizes).
func leb128u(v uint32) []byte {
	var b []byte
	for {
		d := byte(v & 0x7f)
		v >>= 7
		if v != 0 {
			b = append(b, d|0x80)
		} else {
			return append(b, d)
		}
	}
}

// u32leb is a convenience for the common case of prefixing a value with its LEB128 length.
func section(id byte, content []byte) []byte {
	out := []byte{id}
	out = append(out, leb128u(uint32(len(content)))...)
	return append(out, content...)
}

// buildWASMPlugin assembles a minimal WebAssembly module that exports "memory" (70 pages) and an
// invoke(argc,argv_off,argv_len)->outlen function. The body writes the fixed payload to memory at
// offset 0 and returns its length — enough to exercise the full load→CALL→decode path without any
// external wasm toolchain.
func buildWASMPlugin(payload []byte) []byte {
	var b []byte
	b = append(b, 0x00, 'a', 's', 'm', 0x01, 0x00, 0x00, 0x00) // magic + version

	// (1) type section: one func type (i32 i32 i32)->(i32).
	var ts []byte
	ts = append(ts, 0x01) // count=1
	ts = append(ts, 0x60) // func
	ts = append(ts, 0x03, 0x7f, 0x7f, 0x7f)
	ts = append(ts, 0x01, 0x7f)
	b = append(b, section(1, ts)...)

	// (3) function section: one function of type 0.
	var fs []byte
	fs = append(fs, 0x01, 0x00)
	b = append(b, section(3, fs)...)

	// (5) memory section: one memory, min=70 pages, no max.
	var ms []byte
	ms = append(ms, 0x01, 0x00, 0x46) // count=1; limits flags=0; min=0x46=70
	b = append(b, section(5, ms)...)

	// (7) export section: "memory" (memidx 0) and "invoke" (funcidx 0).
	var es []byte
	es = append(es, 0x02) // count=2
	es = append(es, leb128u(6)...)
	es = append(es, 'm', 'e', 'm', 'o', 'r', 'y')
	es = append(es, 0x02, 0x00)
	es = append(es, leb128u(6)...)
	es = append(es, 'i', 'n', 'v', 'o', 'k', 'e')
	es = append(es, 0x00, 0x00)
	b = append(b, section(7, es)...)

	// (10) code section: one body that stores payload[0..L] at offset 0 and returns L.
	var code []byte
	code = append(code, 0x00) // zero local declarations
	for i, c := range payload {
		code = append(code, 0x41) // i32.const (address)
		code = append(code, leb128s(int32(i))...)
		code = append(code, 0x41) // i32.const (value)
		code = append(code, leb128s(int32(c))...)
		code = append(code, 0x36, 0x02, 0x00) // i32.store align_log2=2 (4 bytes), offset=0
	}
	code = append(code, 0x41) // i32.const (result length)
	code = append(code, leb128s(int32(len(payload)))...)
	code = append(code, 0x0b) // end

	var cs []byte
	cs = append(cs, 0x01) // count=1
	cs = append(cs, leb128u(uint32(len(code)))...)
	cs = append(cs, code...)
	b = append(b, section(10, cs)...)

	return b
}

// TestWASMProcedureLoadAndCall verifies the full plugin path: a .wasm module is compiled by wazero,
// registered as a procedure, invoked via CALL with arguments, and its JSON result decoded into rows.
func TestWASMProcedureLoadAndCall(t *testing.T) {
	ResetProcedures()
	// The plugin ignores its inputs and returns the fixed payload [[1,"a"],[2,null]].
	wasmBin := buildWASMPlugin([]byte(`[[1,"a"],[2,null]]`))

	p, err := LoadWASMProcedure("test.wasm.echo", wasmBin, []string{"n", "s"}, TxReadOnly)
	if err != nil {
		t.Fatalf("LoadWASMProcedure: %v", err)
	}
	if p == nil || p.Name != "test.wasm.echo" || len(p.Outs) != 2 {
		t.Fatalf("unexpected registered procedure: %+v", p)
	}

	g := graph.New()
	res := run(t, g, `CALL test.wasm.echo() YIELD n, s RETURN n, s`)
	if res.RowCount() != 2 {
		t.Fatalf("expected 2 rows from the wasm procedure, got %d", res.RowCount())
	}
	colN := col(res, 0)
	colS := col(res, 1)
	if len(colN) != 2 || colN[0] != int64(1) || colN[1] != int64(2) {
		t.Fatalf("column n: got %v", colN)
	}
	if len(colS) != 2 || colS[0] != "a" || colS[1] != nil {
		t.Fatalf("column s: got %v", colS)
	}
}

// TestWASMProcedureInvalidModule verifies that a malformed module is rejected with an error rather
// than panicking.
func TestWASMProcedureInvalidModule(t *testing.T) {
	ResetProcedures()
	if _, err := LoadWASMProcedure("test.wasm.bad", []byte{0x00, 'a', 's', 'm'}, nil, TxReadOnly); err == nil {
		t.Fatalf("expected an error for a truncated wasm module")
	}
}

// TestWASMLeb128 sanity-checks the LEB128 encoder used by buildWASMPlugin.
func TestWASMLeb128(t *testing.T) {
	if got := leb128u(0); len(got) != 1 || got[0] != 0 {
		t.Fatalf("leb128u(0) = %v", got)
	}
	if got := leb128u(70); len(got) != 1 || got[0] != 70 {
		t.Fatalf("leb128u(70) should be the single byte 70, got %v", got)
	}
	// 300 encodes to two bytes in LEB128.
	if got := leb128u(300); len(got) != 2 {
		t.Fatalf("leb128u(300) should be two bytes, got %v", got)
	}
}
