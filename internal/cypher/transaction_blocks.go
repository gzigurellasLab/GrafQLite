package cypher

import (
	"slices"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// CALL { ... } IN CONCURRENT TRANSACTIONS gets batchesAtOnce batches for each
// transaction at once, but not more than rowsAtOnce rows if a batch is smaller.
const (
	batchesAtOnce = 8
	rowsAtOnce    = 4 * largestBatch
)

// transactionBlocks gives a transactional subquery its outer rows, some batches
// at a time.
type transactionBlocks struct {
	calls   *transactionalSubquery
	input   *rowBlocks
	waiting []row // for a full batch
	ended   bool
}

// newTransactionBlocks returns the rows of LOAD CSV, clauses that pass them,
// and a transactional subquery. The last clause is the subquery. It returns nil
// if the rows must be complete before the first transaction, because the
// clauses read what the transactions may write.
func newTransactionBlocks(g *graph.Graph, ctx *EvalCtx, clauses []Clause, input []row, p Params) (*rowBlocks, *transactionalSubquery, error) {
	before, call := clauses[:len(clauses)-1], clauses[len(clauses)-1].(SubqueryClause)
	if _, load := before[0].(LoadCSVClause); !load || slices.ContainsFunc(before[1:], readsGraph) || slices.ContainsFunc(input, hasEntities) {
		return nil, nil, nil
	}
	if len(call.Clauses) != 0 {
		if _, named := call.Clauses[0].(UseClause); named {
			return nil, nil, nil
		}
	}
	calls, err := newTransactionalSubquery(g, p, call)
	if err != nil {
		return nil, nil, err
	}
	rows := newRowBlocks(g, ctx, before, input, p)
	columns, err := rows.columns()
	if err != nil {
		return nil, nil, err
	}
	blocks := &transactionBlocks{calls: calls, input: rows}
	return &rowBlocks{g: g, params: rows.params, start: blocks.next, close: rows.close, known: columnsAfter(columns, call)}, calls, nil
}

// rowsOfTransactions is firstRows for clauses with a transactional subquery at
// the position call. It runs all transactions, and keeps their rows only if a
// clause after them needs them.
func rowsOfTransactions(g *graph.Graph, ctx *EvalCtx, clauses []Clause, call int, input []row, p Params) ([]row, int, []string, error) {
	blocks, calls, err := newTransactionBlocks(g, ctx, clauses[:call+1], input, p)
	if blocks == nil || err != nil {
		return nil, 0, nil, err
	}
	end := call + 1
	if len(subqueryOutputNames(clauses[call].(SubqueryClause).Clauses)) == 0 {
		// The clauses after the subquery see nothing that a later transaction
		// could change.
		for end < len(clauses) && passesRows(clauses[end]) && !readsGraph(clauses[end]) {
			end++
		}
		if end < len(clauses) && groupsItsRows(clauses[end]) && !readsGraph(clauses[end]) {
			blocks.clauses = clauses[call+1 : end]
			rows, columns, err := blocks.forGrouping(ctx)
			return rows, end, columns, err
		}
		end = call + 1
	}
	defer blocks.close()
	var all []row
	for {
		rows, err := blocks.block()
		if err != nil {
			return nil, 0, nil, err
		}
		if len(rows) == 0 {
			break
		}
		if end < len(clauses) {
			all = append(all, rows...)
		}
	}
	columns, err := blocks.columns()
	return calls.currentRows(all), end, columns, err
}

// next runs the next batches. As in Neo4j, a full batch waits for the row after
// it, so that a wrong line there ends the query before the batch.
func (b *transactionBlocks) next(int) ([]row, error) {
	size, batches := b.calls.batchSize, 1
	if b.calls.clause.Concurrent {
		concurrency, err := b.calls.concurrency()
		if err != nil {
			return nil, err
		}
		batches = min(batchesAtOnce*concurrency, max(1, rowsAtOnce/size))
	}
	wanted := size * batches
	for !b.ended && len(b.waiting) <= wanted {
		rows, more, err := b.input.next(min(wanted-len(b.waiting)+1, largestBatch))
		if err != nil {
			return nil, err
		}
		b.waiting, b.ended = append(b.waiting, rows...), !more
	}
	count := len(b.waiting)
	if !b.ended {
		count = (count - 1) / size * size
	}
	if count == 0 {
		return nil, nil
	}
	rows, err := b.calls.run(b.waiting[:count])
	b.waiting = slices.Clone(b.waiting[count:])
	return rows, err
}

func hasEntities(r row) bool {
	for _, value := range r {
		if holdsEntity(value) {
			return true
		}
	}
	return false
}

// readsGraph tells whether a clause can read the graph, other than through the
// values of its rows. It knows only clauses that pass or group their rows.
func readsGraph(clause Clause) bool {
	var expressions []Expr
	switch clause := clause.(type) {
	case watchClause:
		return false
	case WhereClause:
		expressions = []Expr{clause.Expr}
	case FilterClause:
		expressions = []Expr{clause.Expr}
	case UnwindClause:
		expressions = []Expr{clause.Expr}
	case ForClause:
		expressions = []Expr{clause.List}
	case LetClause:
		for _, item := range clause.Items {
			expressions = append(expressions, item.Expr)
		}
	case LoadCSVClause:
		expressions = []Expr{clause.URL, clause.FieldTerminator}
	case WithClause:
		expressions = clause.Projection.expressions()
	case ReturnClause:
		expressions = clause.Projection.expressions()
	default:
		return true
	}
	return slices.ContainsFunc(expressions, func(expression Expr) bool {
		reads := false
		walk(expression, func(e Expr) bool {
			switch e := e.(type) {
			case PatternExpr, PatternCompExpr, SubqueryExpr:
				reads = true
			case CallExpr:
				_, custom := lookupUserFunction(e.Name)
				reads = reads || custom
			}
			return !reads
		})
		return reads
	})
}

func (p Projection) expressions() []Expr {
	expressions := append([]Expr{p.Where}, p.GroupBy...)
	for _, item := range p.Items {
		expressions = append(expressions, item.Expr)
	}
	return expressions
}
