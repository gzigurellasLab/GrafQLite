package cypher

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"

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
	wasmMu             sync.Mutex
	wasmRuntime        wazero.Runtime
	wasmCallMu         sync.RWMutex
	wasmModuleCounter  atomic.Uint64
	wasmFileMu         sync.Mutex
	wasmFileProcedures = map[string]*wasmFileProcedure{}
	wasmFileFunctions  = map[string]*wasmFileFunction{}
	wasmFileAggregates = map[string]*wasmFileAggregate{}
)

type wasmInstance struct {
	mu     sync.Mutex // protects this module's shared linear memory across concurrent Cypher calls
	module api.Module
	memory api.Memory
	invoke api.Function
}

type wasmFileProcedure struct {
	name, file string
	outs       []string
	mode       TxMode
	instance   *wasmInstance // guarded by wasmCallMu
}

type wasmFileFunction struct {
	name, file             string
	description, signature string
	returnDescription      string
	minArgs, maxArgs       int
	rolesExecution         []string
	rolesBoostedExecution  []string
	instance               *wasmInstance // guarded by wasmCallMu
}

type wasmFileAggregate struct {
	name, file             string
	description, signature string
	returnDescription      string
	minArgs, maxArgs       int
	rolesExecution         []string
	rolesBoostedExecution  []string
	instance               *wasmInstance // guarded by wasmCallMu
}

type wasmAggregateState struct {
	value any
	err   error
}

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
	wasmCallMu.Lock()
	defer wasmCallMu.Unlock()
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
	instance, err := instantiateWASMProcedure(name, wasmbin)
	if err != nil {
		return nil, err
	}
	mode = normalizedWASMMode(mode)
	p := &Procedure{
		Name:    name,
		Outs:    outsToProcOuts(outs),
		Mode:    mode,
		BuiltIn: false,
		Fn:      makeWASMFn(instance),
	}
	RegisterFn(p)
	return p, nil
}

// LoadWASMProcedureFile registers a procedure whose module can later be reloaded
// from the same explicitly configured file by dbms.reloadProcedures(). The path
// is supplied by the embedding host, never by a Cypher argument.
func LoadWASMProcedureFile(name, file string, outs []string, mode TxMode) (*Procedure, error) {
	absolute, err := filepath.Abs(file)
	if err != nil {
		return nil, fmt.Errorf("wasm: resolve plugin path %q: %w", file, err)
	}
	wasmbin, err := os.ReadFile(absolute)
	if err != nil {
		return nil, fmt.Errorf("wasm: read plugin %q: %w", absolute, err)
	}
	instance, err := instantiateWASMProcedure(name, wasmbin)
	if err != nil {
		return nil, err
	}
	mode = normalizedWASMMode(mode)
	wasmFileMu.Lock()
	wasmCallMu.Lock()
	entry := wasmFileProcedures[name]
	if entry == nil {
		entry = &wasmFileProcedure{name: name}
	} else {
		previous := entry.instance
		entry.instance = nil
		previous.close()
	}
	entry.file = absolute
	entry.outs = append([]string(nil), outs...)
	entry.mode = mode
	entry.instance = instance
	p := &Procedure{
		Name: name,
		Outs: outsToProcOuts(outs),
		Mode: mode,
		Fn:   makeReloadableWASMFn(entry),
	}
	RegisterFn(p)
	wasmFileProcedures[name] = entry
	wasmCallMu.Unlock()
	wasmFileMu.Unlock()
	return p, nil
}

// LoadWASMUserFunctionFile registers a scalar UDF backed by an explicitly
// configured WebAssembly file. The module uses the procedure JSON ABI and must
// return exactly one row containing one value (for example [[42]]). Its path
// belongs to host configuration, not the database file, and can be atomically
// reloaded with dbms.reloadFunctions().
func LoadWASMUserFunctionFile(name, file, description, signature, returnDescription string, minArgs, maxArgs int, rolesExecution, rolesBoostedExecution []string) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return fmt.Errorf("wasm: user function name must not be empty")
	}
	absolute, err := filepath.Abs(file)
	if err != nil {
		return fmt.Errorf("wasm: resolve function path %q: %w", file, err)
	}
	wasmbin, err := os.ReadFile(absolute)
	if err != nil {
		return fmt.Errorf("wasm: read function plugin %q: %w", absolute, err)
	}
	instance, err := instantiateWASMProcedure(name, wasmbin)
	if err != nil {
		return err
	}
	key := strings.ToLower(name)
	wasmFileMu.Lock()
	defer wasmFileMu.Unlock()
	if wasmFileFunctions[key] != nil {
		instance.close()
		return fmt.Errorf("wasm: user function %q is already file-backed", name)
	}
	entry := &wasmFileFunction{
		name: name, file: absolute, description: description, signature: signature,
		returnDescription: returnDescription, minArgs: minArgs, maxArgs: maxArgs,
		rolesExecution:        append([]string(nil), rolesExecution...),
		rolesBoostedExecution: append([]string(nil), rolesBoostedExecution...),
		instance:              instance,
	}
	wasmCallMu.Lock()
	err = RegisterUserFunctionWithRoles(name, description, signature, returnDescription, minArgs, maxArgs,
		rolesExecution, rolesBoostedExecution, makeReloadableWASMUserFunction(entry))
	if err == nil {
		wasmFileFunctions[key] = entry
	}
	wasmCallMu.Unlock()
	if err != nil {
		instance.close()
		return err
	}
	return nil
}

// LoadWASMUserAggregateFunctionFile registers an aggregating UDF backed by an
// explicitly configured WebAssembly file. The module receives JSON argument
// arrays prefixed by an operation: ["init"], ["step", state, rowArgs], and
// ["result", state]. Each call must return exactly one row with one value.
// The file remains host-managed and outside the database; reload and withdrawal
// use dbms.reloadFunctions().
func LoadWASMUserAggregateFunctionFile(name, file, description, signature, returnDescription string, minArgs, maxArgs int, rolesExecution, rolesBoostedExecution []string) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return fmt.Errorf("wasm: aggregate function name must not be empty")
	}
	absolute, err := filepath.Abs(file)
	if err != nil {
		return fmt.Errorf("wasm: resolve aggregate function path %q: %w", file, err)
	}
	wasmbin, err := os.ReadFile(absolute)
	if err != nil {
		return fmt.Errorf("wasm: read aggregate function plugin %q: %w", absolute, err)
	}
	instance, err := instantiateWASMProcedure(name, wasmbin)
	if err != nil {
		return err
	}
	key := strings.ToLower(name)
	wasmFileMu.Lock()
	defer wasmFileMu.Unlock()
	if wasmFileAggregates[key] != nil {
		instance.close()
		return fmt.Errorf("wasm: aggregate function %q is already file-backed", name)
	}
	entry := &wasmFileAggregate{
		name: name, file: absolute, description: description, signature: signature,
		returnDescription: returnDescription, minArgs: minArgs, maxArgs: maxArgs,
		rolesExecution:        append([]string(nil), rolesExecution...),
		rolesBoostedExecution: append([]string(nil), rolesBoostedExecution...),
		instance:              instance,
	}
	wasmCallMu.Lock()
	err = RegisterUserAggregateFunction(name, description, signature, returnDescription, minArgs, maxArgs,
		rolesExecution, rolesBoostedExecution,
		func() any {
			value, callErr := invokeWASMUserAggregate(entry, []any{"init"})
			return wasmAggregateState{value: value, err: callErr}
		},
		func(state any, args []any) (any, error) {
			current, ok := state.(wasmAggregateState)
			if !ok {
				return nil, fmt.Errorf("wasm: aggregate function %q received invalid state %T", entry.name, state)
			}
			if current.err != nil {
				return current, current.err
			}
			value, callErr := invokeWASMUserAggregate(entry, []any{"step", current.value, args})
			return wasmAggregateState{value: value, err: callErr}, callErr
		},
		func(state any) (any, error) {
			current, ok := state.(wasmAggregateState)
			if !ok {
				return nil, fmt.Errorf("wasm: aggregate function %q received invalid state %T", entry.name, state)
			}
			if current.err != nil {
				return nil, current.err
			}
			return invokeWASMUserAggregate(entry, []any{"result", current.value})
		})
	if err == nil {
		wasmFileAggregates[key] = entry
	}
	wasmCallMu.Unlock()
	if err != nil {
		instance.close()
		return err
	}
	return nil
}

func invokeWASMUserAggregate(entry *wasmFileAggregate, operation []any) (any, error) {
	wasmCallMu.RLock()
	defer wasmCallMu.RUnlock()
	if entry.instance == nil {
		return nil, fmt.Errorf("wasm: aggregate function %q has been withdrawn", entry.name)
	}
	rows, err := entry.instance.call(operation)
	if err != nil {
		return nil, err
	}
	if len(rows) != 1 || len(rows[0]) != 1 {
		columns := 0
		if len(rows) > 0 {
			columns = len(rows[0])
		}
		return nil, fmt.Errorf("wasm: aggregate function %q %s operation must return exactly one row with one value; got %d rows and %d columns in the first row", entry.name, operation[0], len(rows), columns)
	}
	return rows[0][0], nil
}

func normalizedWASMMode(mode TxMode) TxMode {
	if mode == TxWrite {
		return TxWrite
	}
	return TxReadOnly
}

func instantiateWASMProcedure(name string, wasmbin []byte) (*wasmInstance, error) {
	ctx := context.Background()
	runtime := wasmHost()
	compiled, err := runtime.CompileModule(ctx, wasmbin)
	if err != nil {
		return nil, fmt.Errorf("wasm: compile %q: %w", name, err)
	}
	defer compiled.Close(ctx)
	moduleName := fmt.Sprintf("%s#%d", name, wasmModuleCounter.Add(1))
	module, err := runtime.InstantiateModule(ctx, compiled, wazero.NewModuleConfig().WithName(moduleName))
	if err != nil {
		return nil, fmt.Errorf("wasm: instantiate %q: %w", name, err)
	}
	memory := module.ExportedMemory("memory")
	invoke := module.ExportedFunction("invoke")
	if memory == nil || invoke == nil {
		_ = module.Close(ctx)
		return nil, fmt.Errorf(`wasm: %q must export "memory" and an invoke function (argc i32, argv_off i32, argv_len i32)->i32`, name)
	}
	return &wasmInstance{module: module, memory: memory, invoke: invoke}, nil
}

func (instance *wasmInstance) close() {
	if instance != nil && instance.module != nil {
		_ = instance.module.Close(context.Background())
	}
}

func (instance *wasmInstance) call(args []any) ([][]any, error) {
	instance.mu.Lock()
	defer instance.mu.Unlock()
	ctx := context.Background()
	argJSON, err := encodeWASMArgs(args)
	if err != nil {
		return nil, fmt.Errorf("wasm: encode args: %w", err)
	}
	size := instance.memory.Size()
	if wasmMemoryBase+uint32(len(argJSON)) > size {
		return nil, fmt.Errorf("wasm: module memory (%d bytes) too small for a %d-byte argument buffer; recompile with more initial pages", size, len(argJSON))
	}
	if !instance.memory.Write(wasmMemoryBase, argJSON) {
		return nil, fmt.Errorf("wasm: failed to write the argument buffer into module memory")
	}
	res, err := instance.invoke.Call(ctx, uint64(len(args)), uint64(wasmMemoryBase), uint64(len(argJSON)))
	if err != nil {
		return nil, fmt.Errorf("wasm: invoke failed: %w", err)
	}
	outLen := int(res[0])
	if outLen < 0 || uint32(outLen) > size {
		return nil, fmt.Errorf("wasm: invoke returned an invalid result length %d", outLen)
	}
	buf, ok := instance.memory.Read(0, uint32(outLen))
	if !ok {
		return nil, fmt.Errorf("wasm: failed to read a %d-byte result from module memory", outLen)
	}
	return decodeWASMRows(buf)
}

// makeWASMFn adapts a fixed module instance to Procedure.Fn. The read lock lets
// a reload swap modules only between calls, never while wazero memory is in use.
func makeWASMFn(instance *wasmInstance) func(*Tx, []any) ([][]any, error) {
	return func(_ *Tx, args []any) ([][]any, error) {
		wasmCallMu.RLock()
		defer wasmCallMu.RUnlock()
		return instance.call(args)
	}
}

func makeReloadableWASMFn(entry *wasmFileProcedure) func(*Tx, []any) ([][]any, error) {
	return func(_ *Tx, args []any) ([][]any, error) {
		wasmCallMu.RLock()
		defer wasmCallMu.RUnlock()
		if entry.instance == nil {
			return nil, fmt.Errorf("wasm: procedure %q has been withdrawn", entry.name)
		}
		return entry.instance.call(args)
	}
}

func makeReloadableWASMUserFunction(entry *wasmFileFunction) func([]any) (any, error) {
	return func(args []any) (any, error) {
		wasmCallMu.RLock()
		defer wasmCallMu.RUnlock()
		if entry.instance == nil {
			return nil, fmt.Errorf("wasm: function %q has been withdrawn", entry.name)
		}
		rows, err := entry.instance.call(args)
		if err != nil {
			return nil, err
		}
		if len(rows) != 1 || len(rows[0]) != 1 {
			columns := 0
			if len(rows) > 0 {
				columns = len(rows[0])
			}
			return nil, fmt.Errorf("wasm: function %q must return exactly one row with one value; got %d rows and %d columns in the first row", entry.name, len(rows), columns)
		}
		return rows[0][0], nil
	}
}

// ReloadWASMProcedures reloads file-backed WASM procedures whose names match
// the namespace glob. The complete matching set is compiled before any active
// instance changes, so a corrupt module leaves all currently loaded versions
// intact. A removed source file withdraws that entry from future lookups.
func ReloadWASMProcedures(namespaces string) ([][]any, error) {
	if namespaces == "" {
		namespaces = "*"
	}
	if _, err := path.Match(namespaces, ""); err != nil {
		return nil, fmt.Errorf("dbms.reloadProcedures: invalid namespace glob %q: %w", namespaces, err)
	}
	wasmFileMu.Lock()
	defer wasmFileMu.Unlock()
	names := make([]string, 0, len(wasmFileProcedures))
	for name := range wasmFileProcedures {
		matched, err := path.Match(namespaces, name)
		if err != nil {
			return nil, fmt.Errorf("dbms.reloadProcedures: invalid namespace glob %q: %w", namespaces, err)
		}
		if matched {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	next := make(map[string]*wasmInstance, len(names))
	removed := make([]string, 0)
	for _, name := range names {
		entry := wasmFileProcedures[name]
		wasmbin, err := os.ReadFile(entry.file)
		if os.IsNotExist(err) {
			removed = append(removed, name)
			continue
		}
		if err != nil {
			closeWASMInstances(next)
			return nil, fmt.Errorf("dbms.reloadProcedures: read plugin %q: %w", entry.file, err)
		}
		instance, err := instantiateWASMProcedure(name, wasmbin)
		if err != nil {
			closeWASMInstances(next)
			return nil, err
		}
		next[name] = instance
	}
	wasmCallMu.Lock()
	defer wasmCallMu.Unlock()
	rows := make([][]any, 0, len(next))
	for _, name := range names {
		if instance, ok := next[name]; ok {
			entry := wasmFileProcedures[name]
			old := entry.instance
			entry.instance = instance
			old.close()
			rows = append(rows, []any{name, "PROCEDURE"})
		}
	}
	for _, name := range removed {
		if entry := wasmFileProcedures[name]; entry != nil {
			previous := entry.instance
			entry.instance = nil
			previous.close()
		}
		delete(wasmFileProcedures, name)
		unregisterProcedure(name)
	}
	return rows, nil
}

// ReloadWASMFunctions atomically reloads explicitly file-backed scalar and
// aggregate UDFs matching a namespace glob. Every matching module is compiled
// before any active instance is swapped; a removed file withdraws that UDF.
func ReloadWASMFunctions(namespaces string) ([][]any, error) {
	if namespaces == "" {
		namespaces = "*"
	}
	if _, err := path.Match(namespaces, ""); err != nil {
		return nil, fmt.Errorf("dbms.reloadFunctions: invalid namespace glob %q: %w", namespaces, err)
	}
	wasmFileMu.Lock()
	defer wasmFileMu.Unlock()
	names := make([]string, 0, len(wasmFileFunctions)+len(wasmFileAggregates))
	for _, entry := range wasmFileFunctions {
		matched, err := path.Match(namespaces, entry.name)
		if err != nil {
			return nil, fmt.Errorf("dbms.reloadFunctions: invalid namespace glob %q: %w", namespaces, err)
		}
		if matched {
			names = append(names, entry.name)
		}
	}
	for _, entry := range wasmFileAggregates {
		matched, err := path.Match(namespaces, entry.name)
		if err != nil {
			return nil, fmt.Errorf("dbms.reloadFunctions: invalid namespace glob %q: %w", namespaces, err)
		}
		if matched {
			names = append(names, entry.name)
		}
	}
	sort.Strings(names)
	next := make(map[string]*wasmInstance, len(names))
	removed := make([]string, 0)
	for _, name := range names {
		key := strings.ToLower(name)
		file := ""
		if entry := wasmFileFunctions[key]; entry != nil {
			file = entry.file
		} else if entry := wasmFileAggregates[key]; entry != nil {
			file = entry.file
		}
		wasmbin, err := os.ReadFile(file)
		if os.IsNotExist(err) {
			removed = append(removed, name)
			continue
		}
		if err != nil {
			closeWASMInstances(next)
			return nil, fmt.Errorf("dbms.reloadFunctions: read plugin %q: %w", file, err)
		}
		instance, err := instantiateWASMProcedure(name, wasmbin)
		if err != nil {
			closeWASMInstances(next)
			return nil, err
		}
		next[name] = instance
	}
	wasmCallMu.Lock()
	defer wasmCallMu.Unlock()
	rows := make([][]any, 0, len(next))
	for _, name := range names {
		if instance, ok := next[name]; ok {
			key := strings.ToLower(name)
			var old *wasmInstance
			if entry := wasmFileFunctions[key]; entry != nil {
				old = entry.instance
				entry.instance = instance
			} else if entry := wasmFileAggregates[key]; entry != nil {
				old = entry.instance
				entry.instance = instance
			}
			old.close()
			rows = append(rows, []any{name, "FUNCTION"})
		}
	}
	for _, name := range removed {
		key := strings.ToLower(name)
		if entry := wasmFileFunctions[key]; entry != nil {
			entry.instance.close()
			delete(wasmFileFunctions, key)
			UnregisterUserFunction(name)
		} else if entry := wasmFileAggregates[key]; entry != nil {
			entry.instance.close()
			delete(wasmFileAggregates, key)
			UnregisterUserAggregateFunction(name)
		}
	}
	return rows, nil
}

func closeWASMInstances(instances map[string]*wasmInstance) {
	for _, instance := range instances {
		instance.close()
	}
}

func resetWASMFileProcedures() {
	wasmFileMu.Lock()
	defer wasmFileMu.Unlock()
	wasmCallMu.Lock()
	defer wasmCallMu.Unlock()
	for _, entry := range wasmFileProcedures {
		entry.instance.close()
	}
	wasmFileProcedures = map[string]*wasmFileProcedure{}
	for key, entry := range wasmFileFunctions {
		entry.instance.close()
		UnregisterUserFunction(entry.name)
		delete(wasmFileFunctions, key)
	}
	for key, entry := range wasmFileAggregates {
		entry.instance.close()
		UnregisterUserAggregateFunction(entry.name)
		delete(wasmFileAggregates, key)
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
		case []any, map[string]any:
			vals[i] = a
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
