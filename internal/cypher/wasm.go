package cypher

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"sync"

	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
)

// WASM plugin ABI. A WebAssembly module is a first-class procedure: it is compiled by wazero at
// load time (no engine recompilation, no JVM) and exposed to Cypher through the same Procedure
// interface as native Go code. This is the Go-native answer to Neo4j's Java plugin system — Rust,
// C, Zig, JS or any other WASM target can ship procedures against one stable binary format.
//
// A module must export:
//   - "memory": linear memory (large enough for its argument/result buffers).
//   - "invoke(argc i32, argv_off i32, argv_len i32) -> outlen i32".
//
// Calling convention: the engine JSON-encodes the argument list and writes it to wasm memory at
// offset argv_off; invoke() returns the byte length of a JSON result — an array whose elements are
// rows, each row an array of values in the order of the procedure's declared outputs. The engine
// reads that many bytes back from offset 0. Plugins exchange data purely through this memory
// protocol, so they run sandboxed with no shared address space and stay portable across hosts.
const wasmMemoryBase = uint32(4 << 20) // argument buffer is placed at a high, stable offset

var (
	wasmMu      sync.Mutex
	wasmRuntime wazero.Runtime
)

// wasmHost returns the lazily-created shared wazero runtime that hosts all plugin modules. It is
// created on first use and rebuilt after CloseWASMRuntime, so a server can release and re-acquire
// the runtime across its lifetime (and tests can reset it safely).
func wasmHost() wazero.Runtime {
	wasmMu.Lock()
	defer wasmMu.Unlock()
	if wasmRuntime == nil {
		wasmRuntime = wazero.NewRuntimeWithConfig(context.Background(), wazero.NewRuntimeConfig())
	}
	return wasmRuntime
}

// CloseWASMRuntime releases every instantiated plugin module and the shared runtime. Call it on
// engine teardown so long-running servers do not leak module memory; a later wasmHost() rebuilds
// the runtime lazily.
func CloseWASMRuntime() {
	wasmMu.Lock()
	defer wasmMu.Unlock()
	if wasmRuntime != nil {
		_ = wasmRuntime.Close(context.Background()) //nolint:errcheck
		wasmRuntime = nil
	}
}

// LoadWASMProcedure compiles wasmbin and registers it as a procedure named name. The declared
// output column names shape how invoke()'s JSON result is split into columns; pass nil for a
// procedure that yields no output columns. mode defaults to TxReadOnly unless TxWrite is given, in
// which case the call routes through the query's atomic write boundary (see HasWrite).
func LoadWASMProcedure(name string, wasmbin []byte, outs []string, mode TxMode) (*Procedure, error) {
	rt := wasmHost()
	ctx := context.Background()

	compiled, err := rt.CompileModule(ctx, wasmbin)
	if err != nil {
		return nil, fmt.Errorf("wasm: compile %q: %w", name, err)
	}
	inst, err := rt.InstantiateModule(ctx, compiled, wazero.NewModuleConfig().WithName(name))
	if err != nil {
		return nil, fmt.Errorf("wasm: instantiate %q: %w", name, err)
	}
	memory := inst.ExportedMemory("memory")
	fn := inst.ExportedFunction("invoke")
	if memory == nil || fn == nil {
		inst.Close(ctx) //nolint:errcheck
		return nil, fmt.Errorf(`wasm: %q must export "memory" and an invoke function (argc i32, argv_off i32, argv_len i32)->i32`, name)
	}
	if mode == TxWrite {
		mode = TxWrite
	} else {
		mode = TxReadOnly
	}

	p := &Procedure{
		Name:    name,
		Outs:    outsToProcOuts(outs),
		Mode:    mode,
		BuiltIn: false,
		Fn:      makeWASMFn(ctx, memory, fn),
	}
	RegisterFn(p)
	return p, nil
}

// makeWASMFn adapts an instantiated module's invoke export to the Procedure.Fn signature. It holds
// no shared mutable state, so concurrent CALLs are safe (wazero serializes per-module calls).
func makeWASMFn(ctx context.Context, memory api.Memory, fn api.Function) func(*Tx, []any) ([][]any, error) {
	return func(_ *Tx, args []any) ([][]any, error) {
		argJSON, err := encodeWASMArgs(args)
		if err != nil {
			return nil, fmt.Errorf("wasm: encode args: %w", err)
		}
		size := memory.Size()
		if wasmMemoryBase+uint32(len(argJSON)) > size {
			return nil, fmt.Errorf("wasm: module memory (%d bytes) too small for a %d-byte argument buffer; recompile with more initial pages", size, len(argJSON))
		}
		if !memory.Write(wasmMemoryBase, argJSON) {
			return nil, fmt.Errorf("wasm: failed to write the argument buffer into module memory")
		}

		res, err := fn.Call(ctx, uint64(len(args)), uint64(wasmMemoryBase), uint64(len(argJSON)))
		if err != nil {
			return nil, fmt.Errorf("wasm: invoke failed: %w", err)
		}
		outLen := int(res[0])
		if outLen < 0 || uint32(outLen) > size {
			return nil, fmt.Errorf("wasm: invoke returned an invalid result length %d", outLen)
		}
		buf, ok := memory.Read(0, uint32(outLen))
		if !ok {
			return nil, fmt.Errorf("wasm: failed to read a %d-byte result from module memory", outLen)
		}
		return decodeWASMRows(buf)
	}
}

// outsToProcOuts turns declared output names into ProcOut values (types left empty).
func outsToProcOuts(names []string) []ProcOut {
	out := make([]ProcOut, len(names))
	for i, n := range names {
		out[i] = ProcOut{Name: n}
	}
	return out
}

// encodeWASMArgs serializes procedure arguments as a JSON array. Only Cypher value types can be
// passed to a procedure; anything unexpected is encoded via its string form so a plugin always sees
// well-formed JSON.
func encodeWASMArgs(args []any) ([]byte, error) {
	if args == nil {
		return []byte("[]"), nil
	}
	vals := make([]any, len(args))
	for i, a := range args {
		switch v := a.(type) {
		case nil:
			vals[i] = nil
		case bool:
			vals[i] = v
		case int64:
			vals[i] = v
		case float64:
			if math.IsNaN(v) || math.IsInf(v, 0) {
				return nil, fmt.Errorf("argument %d is not a finite number", i+1)
			}
			vals[i] = v
		case string:
			vals[i] = v
		default:
			vals[i] = fmt.Sprint(a)
		}
	}
	return json.Marshal(vals)
}

// decodeWASMRows parses the JSON result (an array of rows, each an array of values) into engine
// value rows. Integral numbers become int64; everything else keeps its natural Go type.
func decodeWASMRows(buf []byte) ([][]any, error) {
	var raw [][]json.RawMessage
	if err := json.Unmarshal(buf, &raw); err != nil {
		return nil, fmt.Errorf("wasm: result is not a JSON array of rows: %w", err)
	}
	rows := make([][]any, len(raw))
	for i, r := range raw {
		vals := make([]any, len(r))
		for j, cell := range r {
			v, err := wasmCellValue(cell)
			if err != nil {
				return nil, fmt.Errorf("wasm: result row %d col %d: %w", i+1, j+1, err)
			}
			vals[j] = v
		}
		rows[i] = vals
	}
	return rows, nil
}

// wasmCellValue converts one JSON cell to an engine value.
func wasmCellValue(cell json.RawMessage) (any, error) {
	s := string(cell)
	switch s {
	case "null":
		return nil, nil
	case "true":
		return true, nil
	case "false":
		return false, nil
	}
	if len(s) > 0 && s[0] == '"' {
		var str string
		if err := json.Unmarshal(cell, &str); err != nil {
			return nil, err
		}
		return str, nil
	}
	var num float64
	if err := json.Unmarshal(cell, &num); err != nil {
		return nil, fmt.Errorf("unsupported JSON cell %q", s)
	}
	if num == math.Trunc(num) && math.Abs(num) < 1<<53 {
		return int64(num), nil
	}
	return num, nil
}
