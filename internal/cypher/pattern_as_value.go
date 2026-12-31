package cypher

// parseExistsCall reads exists(pattern).
func (p *parser) parseExistsCall() (Expr, error) {
	start := p.sourceOffset(p.pos)
	p.pos += 2
	first := p.pos
	for p.toks[first].kind == tLParen {
		first++
	}
	argument, err := p.parseExpr()
	if err != nil {
		return nil, err
	}
	if _, err := p.expect(tRParen, "')'"); err != nil {
		return nil, err
	}
	switch argument.(type) {
	case PatternExpr:
		return ExistsExpr{Arg: argument}, nil
	case PropExpr, IndexExpr:
		message := "The property existence syntax `... exists(variable.property)` is no longer supported. Please use `variable.property IS NOT NULL` instead."
		return nil, errorAt(start, "42I52", []any{message}, message)
	}
	return nil, &placedError{
		place: place{offset: int(p.sourceOffset(first)) - 1}, message: "Argument to exists(...) is not a pattern",
		status: "22G03", code: "22N27", args: []any{"argument", "exists", "pattern"},
	}
}

// patternAsValue is the error of a pattern where a value is expected.
func patternAsValue(pattern Expr) error {
	return &placedError{
		place: place{offset: -1}, about: pattern, code: "42I34",
		message: "A pattern expression should only be used in order to test the existence of a pattern. " +
			"It should therefore only be used in contexts that evaluate to a boolean, e.g. inside the function exists() or in a WHERE-clause. " +
			"No other uses are allowed, instead they should be replaced by a pattern comprehension.",
	}
}

func patternInSize(pattern Expr) error {
	message := "A pattern expression should only be used in order to test the existence of a pattern. " +
		"It can no longer be used inside the function size(), an alternative is to replace size() with COUNT {}."
	return &placedError{place: place{offset: -1}, about: pattern, code: "42I52", args: []any{message}, message: message}
}
