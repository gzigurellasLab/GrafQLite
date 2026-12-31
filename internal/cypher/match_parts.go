package cypher

import "slices"

// matchPart is the place of a clause that separatePatterns made.
type matchPart struct{ follows, moreFollow bool }

// separatePatterns makes a clause of each pattern of a MATCH that has no
// variable of the patterns before it. All combinations of such patterns match,
// so the rows can be too many for one block.
func separatePatterns(clauses []Clause) []Clause {
	var separated []Clause
	for i, clause := range clauses {
		match, ok := clause.(MatchClause)
		if parts := partsOfMatch(match); ok && len(parts) > 1 {
			if separated == nil {
				separated = slices.Clone(clauses[:i])
			}
			separated = append(separated, parts...)
		} else if separated != nil {
			separated = append(separated, clause)
		}
	}
	if separated == nil {
		return clauses
	}
	return separated
}

func partsOfMatch(match MatchClause) []Clause {
	if len(match.Patterns) < 2 || match.Optional || match.Search != nil || len(match.PlannerHints) != 0 ||
		match.RangeIndexOrder != nil || match.PreservedInputOrder != nil || match.OrderedOutputLimit != 0 {
		return nil
	}
	var parts []Clause
	conditions := earlyConditions(match.Where)
	from := 0
	for i := 1; i <= len(match.Patterns); i++ {
		if pattern := match.Patterns[i-1]; len(pattern.Elements) != 1 && !plainPath(pattern) || pattern.PathSelector != "" {
			return nil
		}
		if i < len(match.Patterns) && sharesVariable(match.Patterns[from:i], match.Patterns[i]) {
			continue
		}
		part := match
		part.Patterns = match.Patterns[from:i:i]
		part.partOfMatch = matchPart{follows: from > 0, moreFollow: i < len(match.Patterns)}
		if part.partOfMatch.moreFollow {
			later := matchBoundVars(nil, match.Patterns[i:])
			part.Where = nil
			for _, condition := range conditions {
				if slices.ContainsFunc(later, func(name string) bool { return condition.variables[name] }) {
					continue
				}
				if part.Where != nil {
					part.Where = BinExpr{Op: "AND", L: part.Where, R: condition.expression}
				} else {
					part.Where = condition.expression
				}
			}
		}
		parts = append(parts, part)
		from = i
	}
	return parts
}

func sharesVariable(patterns []Pattern, next Pattern) bool {
	names := matchBoundVars(nil, patterns)
	return slices.ContainsFunc(matchBoundVars(nil, []Pattern{next}), func(name string) bool { return slices.Contains(names, name) })
}

// passedRows gives the input rows in blocks of another size.
type passedRows struct {
	input   func() ([]row, error)
	waiting []row
}

func (s *passedRows) next(count int) ([]row, error) {
	if len(s.waiting) == 0 {
		var err error
		if s.waiting, err = s.input(); err != nil {
			return nil, err
		}
	}
	count = min(count, len(s.waiting))
	rows := s.waiting[:count:count]
	s.waiting = s.waiting[count:]
	return rows, nil
}
