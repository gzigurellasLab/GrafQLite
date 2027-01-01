package cypher

// SubqueryOnSystem returns an error if a query on the system database, which
// has no graph, reads one in an expression.
func SubqueryOnSystem(query *Query) error {
	err := subqueryOnSystem(query)
	if placed, found := err.(*placedError); found {
		placed.locateExpression(query.text, func(tokens []token) error {
			query, err := parseTokens(query.text, tokens)
			if err != nil {
				return err
			}
			return subqueryOnSystem(query)
		})
		placeIn(err, query.text)
	}
	return err
}

func subqueryOnSystem(query *Query) (err error) {
	refuse := func(e Expr, name string) {
		article := "a "
		if name == "EXISTS" {
			article = "an "
		}
		err = &placedError{
			place: place{offset: -1}, about: e, fromStart: true, code: "42N17", args: []any{name + " expression"},
			message: "You cannot include " + article + name + " expression on a system database",
		}
	}
	check := func(expressions ...Expr) {
		for _, expression := range expressions {
			walk(expression, func(e Expr) bool {
				if err != nil {
					return false
				}
				switch e := e.(type) {
				case SubqueryExpr:
					refuse(e, map[string]string{"exists": "EXISTS", "count": "COUNT", "collect": "COLLECT"}[e.Kind])
				case PatternExpr:
					refuse(e, "EXISTS")
				case PatternCompExpr:
					refuse(e, "COLLECT")
				case CallExpr:
					if len(e.Args) == 1 && e.Name == "size" {
						if pattern, isPattern := e.Args[0].(PatternCompExpr); isPattern {
							refuse(pattern, "COUNT")
						}
					}
				}
				return err == nil
			})
		}
	}
	checkProjection := func(p Projection) {
		if p.Order != nil {
			for _, item := range p.Order.Items {
				check(item.Expr)
			}
		}
		check(p.Skip, p.Limit)
		check(p.expressions()...)
	}
	for _, clause := range query.Clauses {
		switch clause := clause.(type) {
		case CallClause:
			check(clause.Args...)
		case WhereClause:
			check(clause.Expr)
		case WithClause:
			checkProjection(clause.Projection)
		case ReturnClause:
			checkProjection(clause.Projection)
		}
	}
	return err
}
