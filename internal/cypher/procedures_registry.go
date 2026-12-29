package cypher

import (
	"fmt"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
	"sort"
	"strconv"
	"strings"
	"sync"
)

// ProcParam declares one input parameter of a procedure: its name and, optionally, an
// expected Cypher type ("INTEGER", "STRING", ...). An empty Type accepts any value.
type ProcParam struct {
	Name         string
	Type         string
	Optional     bool
	Default      any
	HasDefault   bool
	Description  string
	IsDeprecated bool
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
	Name         string
	Type         string
	Description  string
	IsDeprecated bool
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
	// PreflightSafe allows a built-in write procedure to run against the
	// disposable authorization snapshot. It must mutate only the supplied graph
	// transaction and perform no external or DBMS side effects.
	PreflightSafe bool
	// WritesSecrets marks procedures that mutate a configured secrets provider.
	// Bolt authorization requires the DBMS WRITE SECRETS privilege before the
	// procedure body is invoked.
	WritesSecrets bool
	// DisplayMode overrides the derived READ/WRITE label in SHOW PROCEDURES
	// for Neo4j modes such as DBMS.
	DisplayMode string
	BuiltIn     bool // registry-owned metadata; RegisterFn ignores caller-supplied values
	// Description and administrative flags are exposed by SHOW PROCEDURES.
	// Keeping them on the registry entry makes the introspection result derive
	// from the same live metadata used to invoke the procedure.
	Description           string
	WorksOnSystem         bool
	WorksOnSystemDatabase bool
	Admin                 bool
	engineOwned           bool // set only by the internal built-in registration path
	RolesExecution        []string
	RolesBoostedExecution []string
	IsDeprecated          bool
	DeprecatedBy          string
	// Options contains procedure configuration metadata exposed by SHOW
	// PROCEDURES. It is copied at registration boundaries by callers that
	// reuse mutable maps.
	Options map[string]any

	// Fn implements the procedure body. args are length-matched against Args when declared.
	Fn func(tx *Tx, args []any) ([][]any, error)
	// ContextFn is the security-aware alternative to Fn. It receives no
	// transaction handle and can inspect only entities passed in call arguments.
	ContextFn func(ctx ProcedureContext, args []any) ([][]any, error)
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
	if p == nil || p.Name == "" || (p.Fn == nil && p.ContextFn == nil) {
		return
	}
	procMu.Lock()
	storeProcedure(p)
	procMu.Unlock()
}

// RegisterContextualProcedure registers a procedure whose callback has no raw
// transaction handle. Entity arguments are opaque UserFunctionEntity values;
// ProcedureContext exposes only privilege-filtered property reads on those
// entities. Authenticated Bolt callers receive boosted reads only when their
// effective roles and DBMS grants authorize them.
func RegisterContextualProcedure(p *Procedure, fn func(ProcedureContext, []any) ([][]any, error)) {
	if p == nil || p.Name == "" || fn == nil {
		return
	}
	copy := *p
	copy.Fn = nil
	copy.ContextFn = fn
	procMu.Lock()
	storeProcedure(&copy)
	procMu.Unlock()
}

// storeProcedure inserts a procedure into the registry. Caller must hold procMu (write).
func storeProcedure(p *Procedure) {
	stored := *p
	// Built-in status affects security and authorization preflight. Never allow
	// callers of the exported plugin registration API to self-assert it.
	stored.BuiltIn = false
	stored.engineOwned = false
	stored.Args = append([]ProcParam(nil), p.Args...)
	stored.Outs = append([]ProcOut(nil), p.Outs...)
	stored.RolesExecution = cloneProcedureRoles(p.RolesExecution)
	stored.RolesBoostedExecution = cloneProcedureRoles(p.RolesBoostedExecution)
	procs[p.Name] = &stored
}

func cloneProcedureRoles(roles []string) []string {
	if roles == nil {
		return nil
	}
	return append([]string{}, roles...)
}

// ResetProcedures clears user- and test-registered procedures, restoring only the built-ins.
// The TCK harness calls it between scenarios so each "there exists a procedure" step starts
// from a clean slate while db.* remain available.
func ResetProcedures() {
	resetWASMFileProcedures()
	procMu.Lock()
	procs = map[string]*Procedure{}
	registerBuiltinsLocked()
	procMu.Unlock()
}

func unregisterProcedure(name string) {
	procMu.Lock()
	defer procMu.Unlock()
	if procedure, ok := procs[name]; ok && !procedure.engineOwned {
		delete(procs, name)
	}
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
		return p.engineOwned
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

// SafeForAuthorizationPreflight reports whether evaluating a query on a graph
// snapshot can be used to resolve dynamic write tokens without invoking
// user-supplied code, unmarked write procedures, administrative procedures, or
// a remote database route. Ordinary graph writes and explicitly preflight-safe
// built-in write procedures are confined to the disposable snapshot.
func SafeForAuthorizationPreflight(query *Query) bool {
	if query == nil {
		return true
	}
	return safePreflightClauses(query.Clauses, true, false) && SafeForAuthorizationPreflight(query.UnionLeft) && SafeForAuthorizationPreflight(query.Union) && SafeForAuthorizationPreflight(query.NextQuery)
}

// SafeForAuthorizationPreflightWithLoadCSV permits LOAD CSV only for callers
// that install a LOAD authorizer and a query-scoped LoadCSVSourceCache. The
// cache ensures the real query consumes the same authorized bytes fetched by
// the disposable authorization snapshot.
func SafeForAuthorizationPreflightWithLoadCSV(query *Query) bool {
	if query == nil {
		return true
	}
	return safePreflightClauses(query.Clauses, true, true) && SafeForAuthorizationPreflightWithLoadCSV(query.UnionLeft) && SafeForAuthorizationPreflightWithLoadCSV(query.Union) && SafeForAuthorizationPreflightWithLoadCSV(query.NextQuery)
}

func safePreflightClauses(clauses []Clause, allowUse, allowLoadCSV bool) bool {
	for _, clause := range clauses {
		switch value := clause.(type) {
		case CallClause:
			procedure, ok := lookupProcedure(value.Proc)
			if !ok || !procedure.engineOwned || procedure.Admin || procedure.DisplayMode == "DBMS" || (procedure.Mode == TxWrite && !procedure.PreflightSafe) {
				return false
			}
		case UnionClause:
			for _, part := range value.Parts() {
				if !safePreflightClauses(part.Clauses, false, allowLoadCSV) {
					return false
				}
			}
		case SubqueryClause:
			if value.InTransactions || !safePreflightClauses(value.Clauses, false, allowLoadCSV) {
				return false
			}
		case UseClause:
			if !allowUse {
				return false
			}
		case LoadCSVClause:
			if !allowLoadCSV {
				// Repeating a CSV fetch during authorization could repeat observable
				// external I/O; keep those queries on the conservative path.
				return false
			}
		case ForeachClause:
			if !safePreflightClauses(value.Updates, allowUse, allowLoadCSV) {
				return false
			}
		}
	}
	return true
}

// HasPreflightSafeWriteProcedure reports whether a query contains a built-in
// write procedure explicitly declared safe to run on an isolated graph copy.
func HasPreflightSafeWriteProcedure(query *Query) bool {
	if query == nil {
		return false
	}
	for _, clause := range query.Clauses {
		switch value := clause.(type) {
		case CallClause:
			if procedure, ok := lookupProcedure(value.Proc); ok && procedure.engineOwned && procedure.Mode == TxWrite && procedure.PreflightSafe && !procedure.Admin && procedure.DisplayMode != "DBMS" {
				return true
			}
		case UnionClause:
			if HasPreflightSafeWriteProcedure(value.Query) {
				return true
			}
		case SubqueryClause:
			if HasPreflightSafeWriteProcedure(&Query{Clauses: value.Clauses}) {
				return true
			}
		case ForeachClause:
			if hasPreflightSafeWriteProcedureInClauses(value.Updates) {
				return true
			}
		}
	}
	return HasPreflightSafeWriteProcedure(query.UnionLeft) || HasPreflightSafeWriteProcedure(query.Union)
}

func hasPreflightSafeWriteProcedureInClauses(clauses []Clause) bool {
	return HasPreflightSafeWriteProcedure(&Query{Clauses: clauses})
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
		name := arg.Name
		if arg.HasDefault || arg.Default != nil {
			name += " = " + procedureDefaultLiteral(arg.Default)
		}
		args[i] = name + " :: " + typ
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

func procedureDefaultLiteral(value any) string {
	if value == nil {
		return "null"
	}
	switch typed := value.(type) {
	case string:
		return typed
	case map[string]any:
		if len(typed) == 0 {
			return "{}"
		}
	}
	return fmt.Sprint(value)
}

// ProcedureArgumentDescription returns Neo4j-shaped argument metadata for
// SHOW PROCEDURES. The result is built from the live registration entry.
func ProcedureArgumentDescription(name string) ([]any, bool) {
	p, ok := lookupProcedure(name)
	if !ok {
		return nil, false
	}
	result := make([]any, 0, len(p.Args))
	for _, arg := range p.Args {
		typ := arg.Type
		if typ == "" {
			typ = "ANY"
		}
		defaultValue := arg.Default
		if value, ok := defaultValue.(map[string]any); ok {
			copy := make(map[string]any, len(value))
			for key, item := range value {
				copy[key] = item
			}
			defaultValue = copy
		}
		argument := map[string]any{
			"name": arg.Name, "type": typ,
			"isDeprecated": arg.IsDeprecated, "description": arg.Description,
		}
		if arg.HasDefault || arg.Default != nil {
			argument["default"] = defaultValue
		}
		result = append(result, argument)
	}
	return result, true
}

// ProcedureReturnDescription returns Neo4j-shaped output metadata for
// SHOW PROCEDURES. The result is built from the live registration entry.
func ProcedureReturnDescription(name string) ([]any, bool) {
	p, ok := lookupProcedure(name)
	if !ok {
		return nil, false
	}
	result := make([]any, 0, len(p.Outs))
	for _, output := range p.Outs {
		typ := output.Type
		if typ == "" {
			typ = "ANY"
		}
		result = append(result, map[string]any{
			"name": output.Name, "type": typ,
			"isDeprecated": output.IsDeprecated, "description": output.Description,
		})
	}
	return result, true
}

// ProcedureDeprecation exposes whether the procedure is deprecated and its
// replacement, if one was registered.
func ProcedureDeprecation(name string) (bool, any, bool) {
	p, ok := lookupProcedure(name)
	if !ok {
		return false, nil, false
	}
	if p.DeprecatedBy == "" {
		return p.IsDeprecated, nil, true
	}
	return p.IsDeprecated, p.DeprecatedBy, true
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

// ProcedureExecutionRoles returns the execution and boosted-execution role
// restrictions registered for a procedure. Nil means unrestricted, matching
// the null role metadata exposed by Neo4j for unrestricted procedures.
func ProcedureExecutionRoles(name string) (execution, boosted []string, ok bool) {
	p, ok := lookupProcedure(name)
	if !ok {
		return nil, nil, false
	}
	return cloneProcedureRoles(p.RolesExecution), cloneProcedureRoles(p.RolesBoostedExecution), true
}

// ProcedureIsBuiltIn reports whether a procedure is part of the engine's
// built-in registry rather than registered by an extension or application.
func ProcedureIsBuiltIn(name string) bool {
	return isBuiltinProcedure(name)
}

// ProcedureIsAdmin reports whether invoking the named procedure requires the
// administrative role. Bolt authorization uses the same live registry metadata
// that SHOW PROCEDURES exposes, keeping both surfaces aligned.
func ProcedureIsAdmin(name string) bool {
	_, _, _, admin := ProcedureMetadata(name)
	return admin
}

// ProcedureIsReadOnly reports whether the registered procedure is declared
// read-only. Callers that execute procedures against a disposable graph view
// use this to avoid silently discarding graph mutations.
func ProcedureIsReadOnly(name string) bool {
	procedure, ok := lookupProcedure(name)
	return ok && procedure.Mode == TxReadOnly
}

// ProcedureWritesSecrets reports whether an invocation mutates secret storage.
func ProcedureWritesSecrets(name string) bool {
	p, ok := lookupProcedure(name)
	return ok && p.WritesSecrets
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

// ProcedureWritesGraph reports whether the procedure may change nodes,
// relationships or names, so a user needs write privileges to call it. The
// other write procedures have privileges of their own.
func ProcedureWritesGraph(name string) bool {
	p, ok := lookupProcedure(name)
	return ok && p.Mode == TxWrite && !p.Admin && !p.WritesSecrets && p.DisplayMode != "DBMS" && p.DisplayMode != "SCHEMA"
}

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
	var valRows [][]any
	var err error
	if p.ContextFn != nil {
		boosted := false
		if boosts, ok := params[ProcedureBoostsParam].(map[string]bool); ok {
			boosted = boosts[strings.ToLower(name)]
		}
		context := ProcedureContext{UserFunctionContext{eval: NewEvalCtx(g, params), boosted: boosted}}
		contextualArgs := make([]any, len(args))
		for index, arg := range args {
			contextualArgs[index] = wrapContextualUserFunctionValue(arg)
		}
		valRows, err = p.ContextFn(context, contextualArgs)
	} else {
		tx := newTx(g, p.Mode, params)
		valRows, err = p.Fn(tx, args)
	}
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
