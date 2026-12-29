package cypher

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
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

// buildWASMOperationPlugin returns distinct payloads for init (argc=1),
// step (argc=3), and result (argc=2), validating the aggregate host protocol.
func buildWASMOperationPlugin(initPayload, stepPayload, resultPayload []byte) []byte {
	var b []byte
	b = append(b, 0x00, 'a', 's', 'm', 0x01, 0x00, 0x00, 0x00)
	var ts []byte
	ts = append(ts, 0x01, 0x60, 0x03, 0x7f, 0x7f, 0x7f, 0x01, 0x7f)
	b = append(b, section(1, ts)...)
	b = append(b, section(3, []byte{0x01, 0x00})...)
	b = append(b, section(5, []byte{0x01, 0x00, 0x46})...)
	var es []byte
	es = append(es, 0x02)
	es = append(es, leb128u(6)...)
	es = append(es, 'm', 'e', 'm', 'o', 'r', 'y', 0x02, 0x00)
	es = append(es, leb128u(6)...)
	es = append(es, 'i', 'n', 'v', 'o', 'k', 'e', 0x00, 0x00)
	b = append(b, section(7, es)...)
	var code []byte
	code = append(code, 0x00)                                     // no locals
	code = append(code, 0x20, 0x00, 0x41, 0x01, 0x46, 0x04, 0x7f) // argc == 1 ?
	code = appendWASMPayloadResult(code, initPayload)
	code = append(code, 0x05)                                     // else
	code = append(code, 0x20, 0x00, 0x41, 0x03, 0x46, 0x04, 0x7f) // argc == 3 ?
	code = appendWASMPayloadResult(code, stepPayload)
	code = append(code, 0x05)
	code = appendWASMPayloadResult(code, resultPayload)
	code = append(code, 0x0b, 0x0b, 0x0b) // end inner if, outer if, function
	var cs []byte
	cs = append(cs, 0x01)
	cs = append(cs, leb128u(uint32(len(code)))...)
	cs = append(cs, code...)
	b = append(b, section(10, cs)...)
	return b
}

func appendWASMPayloadResult(code, payload []byte) []byte {
	for i, value := range payload {
		code = append(code, 0x41)
		code = append(code, leb128s(int32(i))...)
		code = append(code, 0x41)
		code = append(code, leb128s(int32(value))...)
		code = append(code, 0x36, 0x02, 0x00)
	}
	code = append(code, 0x41)
	return append(code, leb128s(int32(len(payload)))...)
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

func TestWASMProcedureFileReloadSwapsOnlyMatchingNamespace(t *testing.T) {
	ResetProcedures()
	t.Cleanup(ResetProcedures)
	directory := t.TempDir()
	firstPath := filepath.Join(directory, "first.wasm")
	secondPath := filepath.Join(directory, "second.wasm")
	if err := os.WriteFile(firstPath, buildWASMPlugin([]byte(`[[1]]`)), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(secondPath, buildWASMPlugin([]byte(`[[10]]`)), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadWASMProcedureFile("reload.demo.first", firstPath, []string{"value"}, TxReadOnly); err != nil {
		t.Fatalf("load first WASM procedure file: %v", err)
	}
	if _, err := LoadWASMProcedureFile("other.demo.second", secondPath, []string{"value"}, TxReadOnly); err != nil {
		t.Fatalf("load second WASM procedure file: %v", err)
	}

	if err := os.WriteFile(firstPath, buildWASMPlugin([]byte(`[[2]]`)), 0o600); err != nil {
		t.Fatal(err)
	}
	rows, err := Exec(graph.New(), mustParse(t, `CALL dbms.reloadProcedures('reload.*')`))
	if err != nil {
		t.Fatalf("reload matching namespace: %v", err)
	}
	if len(rows.Columns) != 2 || len(rows.Rows) != 1 || rows.Rows[0][0] != "reload.demo.first" || rows.Rows[0][1] != "PROCEDURE" {
		t.Fatalf("reload result = %#v; want one reloaded procedure row", rows)
	}
	first := run(t, graph.New(), `CALL reload.demo.first() YIELD value RETURN value`)
	second := run(t, graph.New(), `CALL other.demo.second() YIELD value RETURN value`)
	if len(first.Rows) != 1 || first.Rows[0][0] != int64(2) {
		t.Fatalf("reloaded procedure result = %#v; want [[2]]", first.Rows)
	}
	if len(second.Rows) != 1 || second.Rows[0][0] != int64(10) {
		t.Fatalf("unselected namespace changed: %#v; want [[10]]", second.Rows)
	}

	if err := os.Remove(firstPath); err != nil {
		t.Fatal(err)
	}
	withdrawn, err := Exec(graph.New(), mustParse(t, `CALL dbms.reloadProcedures('reload.*')`))
	if err != nil {
		t.Fatalf("withdraw removed plugin file: %v", err)
	}
	if len(withdrawn.Rows) != 0 {
		t.Fatalf("withdraw result = %#v; want no reloaded entry points", withdrawn.Rows)
	}
	if _, err := Exec(graph.New(), mustParse(t, `CALL reload.demo.first()`)); err == nil {
		t.Fatal("withdrawn WASM procedure remained available to new queries")
	}
}

func TestWASMProcedureFileReloadIsAtomicOnInvalidModule(t *testing.T) {
	ResetProcedures()
	t.Cleanup(ResetProcedures)
	directory := t.TempDir()
	firstPath := filepath.Join(directory, "first.wasm")
	secondPath := filepath.Join(directory, "second.wasm")
	for file, payload := range map[string]string{firstPath: `[[1]]`, secondPath: `[[10]]`} {
		if err := os.WriteFile(file, buildWASMPlugin([]byte(payload)), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := LoadWASMProcedureFile("atomic.demo.first", firstPath, []string{"value"}, TxReadOnly); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadWASMProcedureFile("atomic.demo.second", secondPath, []string{"value"}, TxReadOnly); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(firstPath, buildWASMPlugin([]byte(`[[2]]`)), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(secondPath, []byte("not wasm"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Exec(graph.New(), mustParse(t, `CALL dbms.reloadProcedures('atomic.*')`)); err == nil {
		t.Fatal("invalid module did not abort the complete namespace reload")
	}
	for procedure, want := range map[string]int64{"atomic.demo.first": 1, "atomic.demo.second": 10} {
		result := run(t, graph.New(), `CALL `+procedure+`() YIELD value RETURN value`)
		if len(result.Rows) != 1 || result.Rows[0][0] != want {
			t.Errorf("%s after failed reload = %#v; want [[%d]]", procedure, result.Rows, want)
		}
	}
}

func TestWASMUserFunctionFileReloadAndWithdrawal(t *testing.T) {
	ResetProcedures()
	t.Cleanup(ResetProcedures)
	const firstName = "reload.function.first"
	const secondName = "other.function.second"
	t.Cleanup(func() {
		UnregisterUserFunction(firstName)
		UnregisterUserFunction(secondName)
	})
	directory := t.TempDir()
	firstPath := filepath.Join(directory, "first.wasm")
	secondPath := filepath.Join(directory, "second.wasm")
	if err := os.WriteFile(firstPath, buildWASMPlugin([]byte(`[[1]]`)), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(secondPath, buildWASMPlugin([]byte(`[[10]]`)), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := LoadWASMUserFunctionFile(firstName, firstPath, "first plugin value", "reload.function.first(value :: INTEGER) :: INTEGER", "INTEGER", 1, 1, nil, nil); err != nil {
		t.Fatalf("load first WASM UDF: %v", err)
	}
	if err := LoadWASMUserFunctionFile(secondName, secondPath, "second plugin value", "other.function.second(value :: INTEGER) :: INTEGER", "INTEGER", 1, 1, nil, nil); err != nil {
		t.Fatalf("load second WASM UDF: %v", err)
	}
	call := func(name string, want int64) {
		t.Helper()
		result := run(t, graph.New(), `RETURN `+name+`(1) AS value`)
		if len(result.Rows) != 1 || result.Rows[0][0] != want {
			t.Fatalf("%s() = %#v; want [[%d]]", name, result.Rows, want)
		}
	}
	call(firstName, 1)
	call(secondName, 10)
	if err := os.WriteFile(firstPath, buildWASMPlugin([]byte(`[[2]]`)), 0o600); err != nil {
		t.Fatal(err)
	}
	rows := run(t, graph.New(), `CALL dbms.reloadFunctions('reload.*') YIELD name, type RETURN name, type`)
	if !reflect.DeepEqual(rows.Rows, [][]any{{firstName, "FUNCTION"}}) {
		t.Fatalf("reload selected UDF rows = %#v", rows.Rows)
	}
	call(firstName, 2)
	call(secondName, 10)

	if err := os.WriteFile(secondPath, []byte("not wasm"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReloadWASMFunctions("*"); err == nil {
		t.Fatal("invalid matching module did not abort the full function reload")
	}
	call(firstName, 2)
	call(secondName, 10)

	if err := os.Remove(firstPath); err != nil {
		t.Fatal(err)
	}
	rows = run(t, graph.New(), `CALL dbms.reloadFunctions('reload.*') YIELD name, type RETURN name, type`)
	if len(rows.Rows) != 0 {
		t.Fatalf("withdrawn function reload rows = %#v; want none", rows.Rows)
	}
	if _, err := Exec(graph.New(), mustParse(t, `RETURN reload.function.first(1)`)); err == nil {
		t.Fatal("withdrawn WASM UDF remains registered")
	}
	call(secondName, 10)
}

func TestWASMUserAggregateFileReloadAndWithdrawal(t *testing.T) {
	ResetProcedures()
	t.Cleanup(ResetProcedures)
	const name = "reload.aggregate.fold"
	file := filepath.Join(t.TempDir(), "aggregate.wasm")
	writeModule := func(initPayload, stepPayload, resultPayload string) {
		t.Helper()
		wasmbin := buildWASMOperationPlugin([]byte(initPayload), []byte(stepPayload), []byte(resultPayload))
		if err := os.WriteFile(file, wasmbin, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeModule(`[[0]]`, `[[1]]`, `[[42]]`)
	if err := LoadWASMUserAggregateFunctionFile(name, file, "WASM aggregate", "reload.aggregate.fold(value :: INTEGER) :: INTEGER", "INTEGER", 1, 1, nil, nil); err != nil {
		t.Fatalf("load WASM aggregate: %v", err)
	}
	query := `UNWIND [{group: 'a', value: 1}, {group: 'a', value: 2}, {group: 'b', value: 3}] AS row RETURN row.group, reload.aggregate.fold(row.value) AS total ORDER BY row.group`
	result := run(t, graph.New(), query)
	if !reflect.DeepEqual(result.Rows, [][]any{{"a", int64(42)}, {"b", int64(42)}}) {
		t.Fatalf("WASM aggregate rows = %#v; want one finalized value for each group", result.Rows)
	}
	writeModule(`[[0]]`, `[[2]]`, `[[84]]`)
	reloaded := run(t, graph.New(), `CALL dbms.reloadFunctions('reload.aggregate.*') YIELD name, type RETURN name, type`)
	if !reflect.DeepEqual(reloaded.Rows, [][]any{{name, "FUNCTION"}}) {
		t.Fatalf("reload WASM aggregate rows = %#v", reloaded.Rows)
	}
	result = run(t, graph.New(), query)
	if !reflect.DeepEqual(result.Rows, [][]any{{"a", int64(84)}, {"b", int64(84)}}) {
		t.Fatalf("reloaded WASM aggregate rows = %#v", result.Rows)
	}
	writeModule(`[[0]]`, `[[2]]`, `[[1], [2]]`)
	if _, err := ReloadWASMFunctions("reload.aggregate.*"); err != nil {
		t.Fatalf("reload WASM aggregate with valid module but invalid result shape: %v", err)
	}
	if _, err := Exec(graph.New(), mustParse(t, query)); err == nil {
		t.Fatal("WASM aggregate accepted a result with more than one row")
	}
	writeModule(`[[0]]`, `[[2]]`, `[[84]]`)
	if _, err := ReloadWASMFunctions("reload.aggregate.*"); err != nil {
		t.Fatalf("restore valid WASM aggregate module: %v", err)
	}

	if err := os.WriteFile(file, []byte("not wasm"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReloadWASMFunctions("reload.aggregate.*"); err == nil {
		t.Fatal("invalid aggregate module did not abort reload")
	}
	result = run(t, graph.New(), query)
	if !reflect.DeepEqual(result.Rows, [][]any{{"a", int64(84)}, {"b", int64(84)}}) {
		t.Fatalf("aggregate result changed after invalid ABI call: %#v", result.Rows)
	}

	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	withdrawn := run(t, graph.New(), `CALL dbms.reloadFunctions('reload.aggregate.*') YIELD name, type RETURN name, type`)
	if len(withdrawn.Rows) != 0 {
		t.Fatalf("withdrawn aggregate reload rows = %#v; want none", withdrawn.Rows)
	}
	if _, err := Exec(graph.New(), mustParse(t, `UNWIND [1] AS value RETURN reload.aggregate.fold(value)`)); err == nil {
		t.Fatal("withdrawn WASM aggregate remains registered")
	}
}

func TestEncodeWASMArgsPreservesAggregateJSONState(t *testing.T) {
	got, err := encodeWASMArgs([]any{"step", map[string]any{"sum": int64(3)}, []any{int64(4), "x"}})
	if err != nil {
		t.Fatal(err)
	}
	want := `["step",{"sum":3},[4,"x"]]`
	if string(got) != want {
		t.Fatalf("encoded aggregate state = %s, want %s", got, want)
	}
}

func TestWASMInstanceSerializesConcurrentCalls(t *testing.T) {
	instance, err := instantiateWASMProcedure("test.concurrent", buildWASMPlugin([]byte(`[[7]]`)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(instance.close)
	const workers = 24
	var wait sync.WaitGroup
	errors := make(chan error, workers)
	for range workers {
		wait.Add(1)
		go func() {
			defer wait.Done()
			rows, callErr := instance.call([]any{"parallel"})
			if callErr != nil {
				errors <- callErr
				return
			}
			if len(rows) != 1 || len(rows[0]) != 1 || rows[0][0] != int64(7) {
				errors <- fmt.Errorf("concurrent WASM result = %#v, want [[7]]", rows)
			}
		}()
	}
	wait.Wait()
	close(errors)
	for callErr := range errors {
		t.Error(callErr)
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
