package cypher

import (
	"fmt"
	"github.com/gzigurella/GrafQLite/internal/graph"
	"sort"
	"strconv"
	"strings"
	"sync"
)

// ProcParam declares one input parameter of a procedure: its name and, optionally, an
// expected Cypher type ("INTEGER", "STRING", ...). An empty Type accepts any value.
type ProcParam struct {
	Name     string
	Type     string
	Optional bool
}

func procMinParamCount(name string) (int, bool) {
	p, ok := lookupProcedure(name)
	if !ok {
		return 0, false
	}
	min := 0
	for _, arg := range p.Args {
		if !arg.Optional {
			min++
		}
	}
	return min, true
}

// ProcOut declares one output column of a procedure.
type ProcOut struct {
	Name string
	Type string
}

// Procedure is the engine's plugin ABI: a named, callable unit that receives evaluated
// arguments plus a transaction handle and yields zero or more rows. Each returned row must
// be a slice of values in the exact order of Outs (or empty when there are no outputs).
// A procedure runs inside the enclosing query's write boundary — for write-mode procedures
// the graph is a working copy that commits only if the whole query succeeds — so Fn may
// perform arbitrary logic and mutation against Tx. This is how built-ins, TCK test
// procedures, and (later) dynamically loaded WASM plugins all plug in behind one interface.
type Procedure struct {
	Name string
	Args []ProcParam
	Outs []ProcOut
	Mode TxMode // default TxReadOnly; set to TxWrite for mutating procedures
	// DisplayMode overrides the derived READ/WRITE label in SHOW PROCEDURES
	// for Neo4j modes such as DBMS.
	DisplayMode string
	BuiltIn     bool // engine-provided (survives ResetProcedures)
	// Description and administrative flags are exposed by SHOW PROCEDURES.
	// Keeping them on the registry entry makes the introspection result derive
	// from the same live metadata used to invoke the procedure.
	Description           string
	WorksOnSystem         bool
	WorksOnSystemDatabase bool
	Admin                 bool
	// Options contains procedure configuration metadata exposed by SHOW
	// PROCEDURES. It is copied at registration boundaries by callers that
	// reuse mutable maps.
	Options map[string]any

	// Fn implements the procedure body. args are length-matched against Args when declared.
	Fn func(tx *Tx, args []any) ([][]any, error)
}

var (
	procMu sync.RWMutex
	procs  = map[string]*Procedure{}
)

func init() { registerBuiltins() }

// ProcSpec describes a row-table procedure: its signature plus the table of rows that define
// its behavior (each row lists argument values followed by output values, in the order of
// Args then Outs). Registering one is equivalent to registering an equal-length function
// whose body matches declared parameters against the supplied arguments. It exists so static
// fixtures — such as the openCypher TCK's "there exists a procedure" step and unit tests — can
// declare procedures declaratively without writing Go; real, logic-bearing procedures should
// use RegisterFn directly.
type ProcSpec struct {
	Name string
	Args []ProcParam
	Outs []ProcOut
	Rows [][]any
}

// RegisterProcedure registers a row-table procedure (a convenience over RegisterRowTable).
func RegisterProcedure(s *ProcSpec) {
	if s == nil || s.Name == "" {
		return
	}
	RegisterRowTable(s.Name, s.Args, s.Outs, s.Rows)
}

// RegisterFn makes a function-based procedure available to CALL clauses. It is the primary
// registration path: built-ins, test procedures and dynamically loaded plugins all use it.
func RegisterFn(p *Procedure) {
	if p == nil || p.Name == "" || p.Fn == nil {
		return
	}
	procMu.Lock()
	storeProcedure(p)
	procMu.Unlock()
}

// storeProcedure inserts a procedure into the registry. Caller must hold procMu (write).
func storeProcedure(p *Procedure) { procs[p.Name] = p }

// ResetProcedures clears user- and test-registered procedures, restoring only the built-ins.
// The TCK harness calls it between scenarios so each "there exists a procedure" step starts
// from a clean slate while db.* remain available.
func ResetProcedures() {
	procMu.Lock()
	procs = map[string]*Procedure{}
	registerBuiltinsLocked()
	procMu.Unlock()
}

// lookupProcedure returns a registered procedure by name, if any.
func lookupProcedure(name string) (*Procedure, bool) {
	procMu.RLock()
	defer procMu.RUnlock()
	p, ok := procs[name]
	return p, ok
}

// isBuiltinProcedure reports whether the engine provides the named built-in procedure.
func isBuiltinProcedure(name string) bool {
	if p, ok := lookupProcedure(name); ok {
		return p.BuiltIn
	}
	return false
}

// procedureIsWrite reports whether the named registered procedure is declared with write mode,
// i.e. its body may mutate the graph. Used by HasWrite to route such calls through the query's
// atomic working-copy boundary so their mutations commit or roll back as a unit.
func procedureIsWrite(name string) bool {
	if p, ok := lookupProcedure(name); ok {
		return p.Mode == TxWrite
	}
	return false
}

// procOutputs returns the ordered output column names for a registered procedure. It reports
// found=false when the procedure is unknown.
func procOutputs(name string) ([]string, bool) {
	p, ok := lookupProcedure(name)
	if !ok {
		return nil, false
	}
	names := make([]string, len(p.Outs))
	for i, o := range p.Outs {
		names[i] = o.Name
	}
	return names, true
}

// procParamCount returns the number of declared parameters for a procedure.
func procParamCount(name string) (int, bool) {
	p, ok := lookupProcedure(name)
	if !ok {
		return 0, false
	}
	return len(p.Args), true
}

// procArgNames returns the declared parameter names for a procedure.
func procArgNames(name string) []string {
	p, ok := lookupProcedure(name)
	if !ok {
		return nil
	}
	names := make([]string, len(p.Args))
	for i, a := range p.Args {
		names[i] = a.Name
	}
	return names
}

// procArgTypes returns the declared parameter types (e.g. "INTEGER", "STRING") for a procedure.
func procArgTypes(name string) []string {
	p, ok := lookupProcedure(name)
	if !ok {
		return nil
	}
	types := make([]string, len(p.Args))
	for i, a := range p.Args {
		types[i] = a.Type
	}
	return types
}

// ProcedureSignature returns the Neo4j-style textual signature for a visible
// procedure, derived from the live registry.
func ProcedureSignature(name string) (string, bool) {
	p, ok := lookupProcedure(name)
	if !ok {
		return "", false
	}
	args := make([]string, len(p.Args))
	for i, arg := range p.Args {
		typ := arg.Type
		if typ == "" {
			typ = "ANY"
		}
		args[i] = arg.Name + " :: " + typ
	}
	outs := make([]string, len(p.Outs))
	for i, out := range p.Outs {
		typ := out.Type
		if typ == "" {
			typ = "ANY"
		}
		outs[i] = out.Name + " :: " + typ
	}
	signature := name + "(" + strings.Join(args, ", ") + ")"
	if len(outs) > 0 {
		signature += " :: (" + strings.Join(outs, ", ") + ")"
	}
	return signature, true
}

// ProcedureMetadata returns the administrative metadata exposed by SHOW
// PROCEDURES. The boolean reports whether the procedure was found.
func ProcedureMetadata(name string) (description string, worksOnSystem, worksOnSystemDatabase, admin bool) {
	p, ok := lookupProcedure(name)
	if !ok {
		return "", false, false, false
	}
	return p.Description, p.WorksOnSystem, p.WorksOnSystemDatabase, p.Admin
}

// ProcedureIsAdmin reports whether invoking the named procedure requires the
// administrative role. Bolt authorization uses the same live registry metadata
// that SHOW PROCEDURES exposes, keeping both surfaces aligned.
func ProcedureIsAdmin(name string) bool {
	_, _, _, admin := ProcedureMetadata(name)
	return admin
}

// ProcedureDisplayMode returns a Neo4j SHOW PROCEDURES mode override when the
// procedure is not represented by the graph transaction's READ/WRITE modes.
func ProcedureDisplayMode(name string) (string, bool) {
	p, ok := lookupProcedure(name)
	if !ok {
		return "", false
	}
	return p.DisplayMode, true
}

// ProcedureOptions returns a defensive copy of a procedure's configuration
// metadata. The boolean reports whether the procedure was found.
func ProcedureOptions(name string) (map[string]any, bool) {
	p, ok := lookupProcedure(name)
	if !ok {
		return nil, false
	}
	options := make(map[string]any, len(p.Options))
	for k, v := range p.Options {
		options[k] = v
	}
	return options, true
}

// RegisteredProcedureNames returns the currently visible procedures in stable
// order. It is used by administrative adapters without exposing the registry
// map itself.
func RegisteredProcedureNames() []string {
	procMu.RLock()
	defer procMu.RUnlock()
	names := make([]string, 0, len(procs))
	for name := range procs {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// HasWriteProcedure reports whether a visible procedure may mutate its transaction.
func HasWriteProcedure(name string) bool { return procedureIsWrite(name) }

// procImplicitArgs resolves argument values from the query parameters for a procedure called
// without an explicit argument list but with declared parameter names.
func procImplicitArgs(name string, p Params) []any {
	names := procArgNames(name)
	if len(names) == 0 {
		return nil
	}
	args := make([]any, len(names))
	for i, n := range names {
		v, _ := p[n]
		args[i] = v
	}
	return args
}

// procInvoke executes a registered procedure: it builds the transaction handle for its mode,
// calls its body with the evaluated arguments, and converts the resulting value rows into
// named output rows keyed by the declared Outs.
func procInvoke(g *graph.Graph, name string, args []any, params Params) ([]row, error) {
	p, ok := lookupProcedure(name)
	if !ok {
		return nil, fmt.Errorf("cypher: unknown procedure %q", name)
	}
	tx := newTx(g, p.Mode, params)
	valRows, err := p.Fn(tx, args)
	if err != nil {
		return nil, err
	}
	out := make([]row, 0, len(valRows))
	for _, vals := range valRows {
		r := row{}
		for i, o := range p.Outs {
			var v any
			if i < len(vals) {
				v = vals[i]
			}
			r[o.Name] = v
		}
		out = append(out, r)
	}
	return out, nil
}

// --- row-table adapter (TCK test procedures) ------------------------------------

// RegisterRowTable registers a procedure whose behavior is defined by a static table of
// rows: each row lists argument values followed by output values, in the order of Args then
// Outs. Calling it yields every row whose declared parameters match the supplied arguments
// (type-aware equality), one result row per match. This backs the openCypher TCK's "there
// exists a procedure" step without any test code needing to build a function.
func RegisterRowTable(name string, args []ProcParam, outs []ProcOut, rows [][]any) {
	RegisterFn(&Procedure{
		Name: name,
		Args: args,
		Outs: outs,
		Fn: func(tx *Tx, callArgs []any) ([][]any, error) {
			return matchRowTable(args, outs, rows, callArgs), nil
		},
	})
}

func matchRowTable(args []ProcParam, outs []ProcOut, rows [][]any, callArgs []any) [][]any {
	var out [][]any
	for _, r := range rows {
		if len(r) < len(args)+len(outs) {
			continue
		}
		argVals := r[:len(args)]
		outVals := r[len(args) : len(args)+len(outs)]
		match := true
		for i, param := range args {
			if !procValueMatch(param.Type, argVals[i], callArgs[i]) {
				match = false
				break
			}
		}
		if match {
			out = append(out, outVals)
		}
	}
	return out
}

// --- argument type checking (shared by explicit-arg calls and row-table matching) -

// procArgTypeMatch reports whether a concrete argument value satisfies a declared parameter type.
func procArgTypeMatch(decl string, got any) bool {
	if got == nil {
		return true
	}
	switch strings.ToUpper(decl) {
	case "INTEGER", "FLOAT", "NUMBER":
		if _, ok := asFloat(got); ok {
			return true
		}
		return false
	case "STRING":
		_, ok := got.(string)
		return ok
	case "BOOLEAN":
		_, ok := got.(bool)
		return ok
	default:
		return true // unknown type: accept
	}
}

// procValueMatch reports whether a supplied argument value satisfies the declared parameter
// type AND equals the expected table value. Used by row-table procedures.
func procValueMatch(decl string, want any, got any) bool {
	want = normalizeProcValue(want)
	got = normalizeProcValue(got)
	if want == nil || got == nil {
		return want == nil && got == nil
	}
	base := decl
	switch base {
	case "INTEGER", "FLOAT", "NUMBER":
		a, aok := asFloat(want)
		b, bok := asFloat(got)
		if !aok || !bok {
			return false
		}
		return a == b
	case "STRING":
		ws, wok := want.(string)
		gs, gok := got.(string)
		return wok && gok && ws == gs
	case "BOOLEAN":
		wb, wok := want.(bool)
		gb, gok := got.(bool)
		return wok && gok && wb == gb
	default:
		if a, aok := asFloat(want); aok {
			b, bok := asFloat(got)
			if bok {
				return a == b
			}
		}
		return fmt.Sprint(want) == fmt.Sprint(got)
	}
}

// asFloat converts an engine numeric value (int64, float64 or a plain number string from a
// TCK table cell) to float64 for numeric comparisons. Reports false when the value is not
// interpretable as a number.
func asFloat(v any) (float64, bool) {
	switch n := v.(type) {
	case int64:
		return float64(n), true
	case int:
		return float64(n), true
	case float64:
		return n, true
	case string:
		if f, err := strconv.ParseFloat(strings.TrimSpace(n), 64); err == nil {
			return f, true
		}
	}
	return 0, false
}

// normalizeProcValue canonicalizes TCK table cell values so row-table argument matching is
// type-aware: integral strings become int64 and fractional strings become float64.
func normalizeProcValue(v any) any {
	s, ok := v.(string)
	if !ok {
		return v
	}
	t := strings.TrimSpace(s)
	if i, err := strconv.ParseInt(t, 10, 64); err == nil {
		return i
	}
	if f, err := strconv.ParseFloat(t, 64); err == nil && !strings.ContainsAny(t, " ") {
		return f
	}
	return v
}
