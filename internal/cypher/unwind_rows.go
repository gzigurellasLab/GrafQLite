package cypher

// unwindRows makes the rows of UNWIND, for one input row after the other.
type unwindRows struct {
	ctx    *EvalCtx
	clause UnwindClause
	// input returns the next input rows, and none at the end.
	input func() ([]row, error)

	waiting []row // the first is that of the items
	items   []any
	open    bool // the items are those of the first row
}

func execUnwind(ctx *EvalCtx, rows []row, c UnwindClause) ([]row, error) {
	source := &unwindRows{ctx: ctx, clause: c, input: onlyOnce(rows)}
	var all []row
	for {
		next, err := source.next(largestBatch)
		if err != nil {
			return nil, err
		}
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
		for len(s.items) != 0 {
			if len(rows) == count {
				return rows, nil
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
		list, err := evalExpr(s.waiting[0], s.ctx, s.clause.Expr)
		if err != nil {
			return nil, err
		}
		s.items, s.open = itemsOf(list), true
	}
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
