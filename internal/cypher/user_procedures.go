package cypher

import (
	"errors"
	"fmt"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
	"github.com/gzigurellasLab/GrafQLite/internal/memlimit"
	"github.com/gzigurellasLab/GrafQLite/internal/storage"
)

// ProcedureError is the error of a procedure that a program has registered.
type ProcedureError struct {
	Procedure string
	Err       error
}

func (e *ProcedureError) Error() string {
	return "cypher: Failed to invoke procedure `" + e.Procedure + "`: Caused by: " + strings.TrimPrefix(e.Err.Error(), "cypher: ")
}
func (e *ProcedureError) Unwrap() error                { return e.Err }
func (e *ProcedureError) GQLStatus() *gqlstatus.Status { return gqlstatus.New("52N37", e.Procedure) }

// errorPlace hides the place in a query of the procedure.
func (e *ProcedureError) errorPlace() place { return place{elsewhere: true} }

// RegisterUserProcedure registers a procedure of a program. It checks the types
// of the arguments and of the rows, which RegisterFn does not.
func RegisterUserProcedure(p Procedure) error {
	if !functionNameRE.MatchString(p.Name) {
		return fmt.Errorf("cypher: invalid procedure name %q", p.Name)
	}
	if p.Fn == nil {
		return fmt.Errorf("cypher: procedure %q has no implementation", p.Name)
	}
	types := map[string]*ValueType{}
	seen := map[string]bool{}
	declare := func(kind, name, text string) (string, *ValueType, error) {
		if name == "" || seen[kind+name] {
			return "", nil, fmt.Errorf("cypher: procedure %q has no name for each %s, or the same name twice", p.Name, kind)
		}
		seen[kind+name] = true
		if text == "" {
			text = "ANY"
		}
		typ, err := readValueType(text)
		if err != nil {
			return "", nil, fmt.Errorf("cypher: the %s %s of procedure %q: %w", kind, name, p.Name, err)
		}
		types[kind+name] = typ
		return typ.String(), typ, nil
	}
	p.Args, p.Outs = append([]ProcParam(nil), p.Args...), append([]ProcOut(nil), p.Outs...)
	for i := range p.Args {
		argument := &p.Args[i]
		name, typ, err := declare("argument", argument.Name, argument.Type)
		if err != nil {
			return err
		}
		if i != 0 && p.Args[i-1].Optional && !argument.Optional {
			return fmt.Errorf("cypher: the argument %s of procedure %q follows an optional one", argument.Name, p.Name)
		}
		argument.Type, argument.HasDefault = name, argument.Optional
		if argument.Optional {
			if argument.Default, err = typ.accept(argument.Default); err != nil {
				return fmt.Errorf("cypher: the default of the argument %s of procedure %q: %w", argument.Name, p.Name, err)
			}
		}
	}
	for i := range p.Outs {
		name, _, err := declare("result", p.Outs[i].Name, p.Outs[i].Type)
		if err != nil {
			return err
		}
		p.Outs[i].Type = name
	}
	run, arguments, outputs := p.Fn, p.Args, p.Outs
	p.Fn = func(tx *Tx, args []any) ([][]any, error) {
		values := make([]any, len(arguments))
		for i, argument := range arguments {
			if values[i] = argument.Default; i < len(args) {
				value, err := types["argument"+argument.Name].accept(args[i])
				if err != nil {
					return nil, typeError("the argument %s of %s: %v", argument.Name, p.Name, err)
				}
				values[i] = value
			}
		}
		rows, err := run(tx, values)
		if tx.failed != nil {
			err = tx.failed // its changes are incomplete
		}
		for i := 0; i < len(rows) && err == nil; i++ {
			if len(rows[i]) != len(outputs) {
				err = fmt.Errorf("a row has %d values and the procedure %d results", len(rows[i]), len(outputs))
				break
			}
			for column, output := range outputs {
				if rows[i][column], err = types["result"+output.Name].accept(rows[i][column]); err != nil {
					err = fmt.Errorf("the result %s: %w", output.Name, err)
					break
				}
			}
		}
		if err != nil {
			if endsQuery(err) {
				return nil, err
			}
			return nil, &ProcedureError{p.Name, err}
		}
		return rows, nil
	}
	procMu.Lock()
	defer procMu.Unlock()
	if procs[p.Name] != nil || showCommandTables[p.Name] != nil {
		return fmt.Errorf("cypher: procedure %q is already registered", p.Name)
	}
	storeProcedure(&p)
	return nil
}

// endsQuery reports whether an error is about the query and not the procedure:
// the caller of the query stops it or runs it again.
func endsQuery(err error) bool {
	return errors.Is(err, ErrQueryTerminated) || errors.Is(err, storage.ErrConflict) || errors.As(err, new(*memlimit.Error))
}

// UnregisterUserProcedure removes a procedure of a program.
func UnregisterUserProcedure(name string) bool {
	procMu.Lock()
	defer procMu.Unlock()
	if p := procs[name]; p == nil || p.engineOwned {
		return false
	}
	delete(procs, name)
	return true
}

func readValueType(text string) (*ValueType, error) {
	toks, err := lex(text)
	if err != nil {
		return nil, err
	}
	p := newParser(text, toks)
	typ, err := p.parseValueType()
	if err == nil && p.pos != len(p.toks) && p.peek().kind != tEOF {
		err = errors.New("a type ends before the end of the text")
	}
	if err != nil {
		return nil, fmt.Errorf("%q is not a type: %w", text, err)
	}
	return typ, nil
}

// accept returns a value as the type has it. A FLOAT also takes an integer.
func (t *ValueType) accept(value any) (any, error) {
	if t.matches(value) {
		return value, nil
	}
	if integer, ok := value.(int64); ok && t.matches(float64(integer)) {
		return float64(integer), nil
	}
	return nil, fmt.Errorf("it needs a value of the type %s and not %s", t, labelPredicateValueType(value))
}

// inheritedParams belong to the transaction and not to one of its queries.
var inheritedParams = []string{
	"__gql.cancel", QueryProgressParam, TransactionTimeParam, DatabaseTransactionIDParam, CreateTokenParam,
	TransactionMetadataParam, TransactionMemoryParam, LocalDatabaseNameParam, "__gql.databaseInfo", "__gql.indexNames", "__gql.statsIndexes", "__gql.statsConstraints",
}

// Query runs a query of a procedure in the transaction of the query that calls
// it. After an error the calling query fails too.
func (t *Tx) Query(text string, params Params) (*Result, error) {
	result, err := t.query(text, params)
	if err != nil && t.failed == nil {
		t.failed = err
	}
	return result, err
}

func (t *Tx) query(text string, params Params) (*Result, error) {
	if t.params[UserFunctionAuthorizerParam] != nil {
		return nil, errors.New("cypher: a procedure cannot run queries for a user of the server")
	}
	query, err := Parse(text)
	if err != nil {
		return nil, err
	}
	if query.SchemaCommand() != nil {
		return nil, errors.New("cypher: a procedure cannot run a schema command")
	}
	if HasTransactionalSubquery(query) {
		return nil, errors.New("cypher: a procedure cannot run CALL { ... } IN TRANSACTIONS")
	}
	if HasWrite(query) && !t.CanWrite() {
		return nil, errors.New("cypher: a procedure that only reads cannot run a query that writes")
	}
	all := Params{}
	for name, value := range params {
		all[name] = value
	}
	for _, name := range inheritedParams {
		if value, exists := t.params[name]; exists {
			all[name] = value
		}
	}
	all[runsInPlaceParam] = true
	return ExecParams(t.g, query, all)
}
