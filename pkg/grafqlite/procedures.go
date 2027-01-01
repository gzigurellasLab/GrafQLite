package grafqlite

import (
	"context"
	"errors"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
)

// Procedure describes a procedure that queries can use with CALL. A type is one
// that Cypher has after IS ::, such as "STRING" or "LIST<NODE NOT NULL>", and
// can be empty for any value.
type Procedure struct {
	Name        string // such as "app.recommend"
	Description string // for SHOW PROCEDURES
	Arguments   []ProcedureArgument
	Results     []ProcedureResult
	Writes      bool // whether it changes the graph
}

// ProcedureArgument is an argument of a procedure. Those that are optional come
// last, and have the default if a call does not name them.
type ProcedureArgument struct {
	Name, Type string
	Optional   bool
	Default    any
}

// ProcedureResult is a column of the rows of a procedure.
type ProcedureResult struct{ Name, Type string }

// ProcedureCall is a running call of a procedure.
type ProcedureCall struct{ tx *cypher.Tx }

// RegisterProcedure registers a procedure for all queries in the current
// process. The implementation receives the arguments, with the types that Result
// has, and returns rows with a value for each of the results. These can also be
// a Node, a Relationship or a Path. A query can run it again after a conflict
// with another transaction, so it must have no effects outside the database.
func RegisterProcedure(procedure Procedure, implementation func(call *ProcedureCall, args []any) ([][]any, error)) error {
	inner := cypher.Procedure{Name: procedure.Name, Description: procedure.Description}
	if procedure.Writes {
		inner.Mode = cypher.TxWrite
	}
	for _, argument := range procedure.Arguments {
		value, err := toEngine(argument.Default)
		if err != nil {
			return err
		}
		inner.Args = append(inner.Args, cypher.ProcParam{Name: argument.Name, Type: argument.Type, Optional: argument.Optional, Default: value})
	}
	for _, result := range procedure.Results {
		inner.Outs = append(inner.Outs, cypher.ProcOut{Name: result.Name, Type: result.Type})
	}
	if implementation != nil {
		inner.Fn = func(tx *cypher.Tx, args []any) ([][]any, error) {
			rows, err := implementation(&ProcedureCall{tx}, listOf(args))
			if err != nil {
				return nil, err
			}
			out := make([][]any, len(rows))
			for i, row := range rows {
				out[i] = make([]any, len(row))
				for column, value := range row {
					if out[i][column], err = (converter{tx}).toEngine(value); err != nil {
						return nil, err
					}
				}
			}
			return out, nil
		}
	}
	return cypher.RegisterUserProcedure(inner)
}

// UnregisterProcedure removes a procedure that RegisterProcedure has registered.
func UnregisterProcedure(name string) bool { return cypher.UnregisterUserProcedure(name) }

// Context returns the context of the query that calls the procedure.
func (c *ProcedureCall) Context() context.Context {
	value, _ := c.tx.ContextValue("__gql.cancel")
	if end, ok := value.(contextEnd); ok {
		return end.ctx
	}
	return context.Background()
}

// Query runs a query in the transaction of the calling query: it sees the
// changes of that one, and its own are stored or dropped together with them.
// After an error the calling query fails too.
func (c *ProcedureCall) Query(query string, params Params) (Result, error) {
	values, err := engineParams(params)
	if err != nil {
		return Result{}, err
	}
	result, err := c.tx.Query(query, values)
	if err != nil {
		if errors.Is(err, cypher.ErrQueryTerminated) {
			return Result{}, endedError(c.Context())
		}
		return Result{}, queryError(err, query)
	}
	return Result{Columns: append([]string(nil), result.Columns...), Rows: rowsOf(result)}, nil
}
