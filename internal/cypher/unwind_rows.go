package cypher

// unwindRows makes the rows of UNWIND, for one input row after the other.
type unwindRows struct {
	ctx    *EvalCtx
	clause UnwindClause
	// input returns the next input rows, and none at the end.
	input func() ([]row, error)

	waiting []row // the first is that of the items
	items   []any
	numbers integerRange // the items after them, if the list is a range()
	open    bool         // the items are those of the first row
}

func execUnwind(ctx *EvalCtx, rows []row, c UnwindClause) ([]row, error) {
	source := &unwindRows{ctx: ctx, clause: c, input: onlyOnce(rows)}
	var all []row
	for {
		next, err := source.next(largestBatch)
		if err != nil {
			return nil, err
		}
		ctx.memory.keepRows(next)
		if all = append(all, next...); len(next) < largestBatch {
			return all, nil
		}
	}
}

func onlyOnce(rows []row) func() ([]row, error) {
	return func() ([]row, error) {
		given := rows
		rows = nil
		return given, nil
	}
}

// next returns the next rows: fewer than count only at the end.
func (s *unwindRows) next(count int) ([]row, error) {
	if err := s.ctx.checkCancelled(); err != nil {
		return nil, err
	}
	var rows []row
	for {
		for len(s.items) != 0 || s.numbers.left != 0 {
			if len(rows) == count {
				return rows, nil
			}
			if len(s.items) == 0 {
				s.items = s.numbers.take(count - len(rows))
			}
			next := cloneRow(s.waiting[0])
			next[s.clause.As] = s.items[0]
			s.items = s.items[1:]
			rows = append(rows, next)
		}
		if s.open {
			s.waiting, s.open = s.waiting[1:], false
		}
		if len(s.waiting) == 0 {
			waiting, err := s.input()
			if err != nil || len(waiting) == 0 {
				return rows, err
			}
			s.waiting = waiting
		}
		s.open = true
		if numbers, found := s.rangeFor(s.waiting[0]); found {
			s.numbers = numbers
			continue
		}
		list, err := evalExpr(s.waiting[0], s.ctx, s.clause.Expr)
		if err != nil {
			return nil, err
		}
		s.items = itemsOf(list)
	}
}

// rangeFor returns the list of a range() without making it. An error in the
// arguments is left to the function.
func (s *unwindRows) rangeFor(input row) (numbers integerRange, found bool) {
	call, isCall := s.clause.Expr.(CallExpr)
	if !isCall || call.Name != "range" {
		return numbers, false
	}
	arguments := make([]any, len(call.Args))
	for i, argument := range call.Args {
		var err error
		if arguments[i], err = evalExpr(input, s.ctx, argument); err != nil {
			return numbers, false
		}
	}
	numbers, err := newIntegerRange(arguments)
	return numbers, err == nil
}

// asUnwind returns the UNWIND that a FOR stands for, too.
func asUnwind(clause Clause) (UnwindClause, bool) {
	switch clause := clause.(type) {
	case UnwindClause:
		return clause, true
	case ForClause:
		return UnwindClause{Expr: clause.List, As: clause.Var}, true
	}
	return UnwindClause{}, false
}
