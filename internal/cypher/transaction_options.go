package cypher

import (
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
)

// parseSubquerySuffix reads IN TRANSACTIONS and its options, which can have any
// order.
func (p *parser) parseSubquerySuffix(c SubqueryClause) (Clause, error) {
	p.follow("'IN'")
	if !p.atKw("in") {
		return c, nil
	}
	p.pos++
	c.InTransactions = true
	p.follow("'CONCURRENT'", "'TRANSACTIONS'")
	if !p.atKw("concurrent") && !p.atKw("transactions") {
		var err error
		if c.Concurrency, c.concurrencyText, err = p.parseOptionValue(); err != nil {
			return nil, err
		}
		if !p.atKw("concurrent") {
			return nil, p.wrongInput("'CONCURRENT'")
		}
	}
	if p.atKw("concurrent") {
		p.pos++
		c.Concurrent = true
	}
	if err := p.expectKw("transactions"); err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	for {
		var name string
		var parse func(*SubqueryClause) error
		switch {
		case p.atKw("of"):
			name, parse = "OF ROWS", p.parseBatchSize
		case p.atKw("on"):
			name, parse = "ON ERROR", p.parseOnError
		case p.atKw("report"):
			name, parse = "REPORT STATUS", p.parseReportStatus
		case p.atKw("disjoint"):
			name, parse = "DISJOINT BY", p.parseDisjointBy
		default:
			return c, nil
		}
		at := p.sourceOffset(p.pos)
		if seen[name] {
			return nil, &placedError{place: place{text: p.src, offset: p.peek().start}, code: "42N19", args: []any{name}, message: "Duplicated " + name + " parameters"}
		}
		seen[name] = true
		switch name {
		case "REPORT STATUS":
			c.reportAt = at
		case "DISJOINT BY":
			c.disjointAt = at
		}
		p.pos++
		if err := parse(&c); err != nil {
			return nil, err
		}
	}
}

// parseOptionValue reads the expression of an option, and returns it with its
// text in the query.
func (p *parser) parseOptionValue() (Expr, string, error) {
	first := p.pos
	value, err := p.parseExpr()
	if err != nil {
		return nil, "", err
	}
	return value, p.src[p.toks[first].start:p.toks[p.pos-1].end], nil
}

func (p *parser) parseBatchSize(c *SubqueryClause) (err error) {
	if c.BatchSize, c.batchSizeText, err = p.parseOptionValue(); err != nil {
		return err
	}
	return p.expectWord("ROW", "ROWS")
}

// expectWord reads one of the words, which are not keywords of the lexer.
func (p *parser) expectWord(words ...string) error {
	_, err := p.expectOneOf(words...)
	return err
}

func (p *parser) expectOneOf(words ...string) (string, error) {
	token := p.peek()
	if word := strings.ToUpper(token.text); (token.kind == tIdent || token.kind == tKeyword) && !token.quoted && slices.Contains(words, word) {
		p.pos++
		return word, nil
	}
	quoted := make([]string, len(words))
	for i, word := range words {
		quoted[i] = "'" + word + "'"
	}
	return "", p.wrongInput(quoted...)
}

func (p *parser) parseReportStatus(c *SubqueryClause) error {
	if !p.atKw("status") {
		return p.wrongInput("'STATUS AS'")
	}
	p.pos++
	if err := p.expectKw("as"); err != nil {
		return err
	}
	name, err := p.expectVariable()
	c.ReportStatus, c.reportStatusAt = name, p.sourceOffset(p.pos-1)
	return err
}

// parseDisjointBy reads DISJOINT BY, which came with Cypher 25.
func (p *parser) parseDisjointBy(c *SubqueryClause) error {
	p.requiresCypher25 = true
	if !p.atKw("by") {
		return p.wrongInput("'BY AUTO'")
	}
	p.pos++
	if p.atKw("none") || p.atKw("auto") {
		c.DisjointMode = strings.ToUpper(p.next().text)
		return nil
	}
	p.follow("'AUTO'", "'NONE'")
	if _, err := p.expect(tLParen, "'('"); err != nil {
		return err
	}
	for {
		expression, err := p.parseExpr()
		if err != nil {
			return err
		}
		c.DisjointBy = append(c.DisjointBy, expression)
		if !p.at(tComma) {
			break
		}
		p.pos++
	}
	c.DisjointMode = "EXPRESSIONS"
	_, err := p.expect(tRParen, "')'")
	return err
}

func (p *parser) parseOnError(c *SubqueryClause) (err error) {
	if !p.atKw("error") {
		if p.cypherVersion == "25" {
			return p.wrongInput("'ERROR RETRY'")
		}
		return p.wrongInput("'ERROR'")
	}
	p.pos++
	if p.cypherVersion != "25" && !p.atKw("retry") {
		c.OnError, err = p.expectOneOf("BREAK", "CONTINUE", "FAIL")
		return err
	}
	if c.OnError, err = p.expectOneOf("BREAK", "CONTINUE", "FAIL", "RETRY"); err != nil || c.OnError != "RETRY" {
		return err
	}
	hasFor := p.atKw("for")
	if hasFor {
		p.pos++
	}
	// Do not take the next option for a timeout.
	if hasFor || p.retryDurationExpressionMayStart() {
		if c.RetryFor, c.retryForText, err = p.parseOptionValue(); err != nil {
			return err
		}
		if err := p.expectWord("SEC", "SECOND", "SECONDS"); err != nil {
			return err
		}
	}
	if p.atKw("then") {
		p.pos++
		c.RetryThen, err = p.expectOneOf("BREAK", "CONTINUE", "FAIL")
	}
	return err
}

func (p *parser) retryDurationExpressionMayStart() bool {
	token := p.peek()
	switch token.kind {
	case tNumber, tParam, tIdent, tString, tInterpolatedString, tLParen, tLBracket, tLBrace, tPlus, tMinus:
		return true
	case tKeyword:
		switch strings.ToLower(token.text) {
		case "then", "report", "on", "disjoint",
			"return", "with", "match", "optional", "unwind", "call", "create", "merge",
			"set", "remove", "delete", "detach", "foreach", "load", "use", "finish",
			"insert", "filter", "let", "for", "offset", "skip", "limit", "order", "yield",
			"next", "search", "show", "drop", "alter", "grant", "deny", "revoke", "start",
			"stop", "terminate":
			return false
		default:
			// TRUE/FALSE/NULL, CASE, NOT, and expression keywords are valid
			// starts; the evaluator performs the numeric-duration check.
			return true
		}
	default:
		return false
	}
}

// checkTransactionOptions checks the options of IN TRANSACTIONS that do not
// depend on the subquery.
func (s *semScope) checkTransactionOptions(c SubqueryClause) error {
	positive := []any{"INTEGER NOT NULL", 1, math.MaxInt64}
	if err := s.checkConstant(c.Concurrency, c.concurrencyText, "IN ... CONCURRENT", positive); err != nil {
		return err
	}
	if err := s.checkConstant(c.BatchSize, c.batchSizeText, "OF ... ROWS", positive); err != nil {
		return err
	}
	if err := s.checkConstant(c.RetryFor, c.retryForText, "RETRY ... SECONDS", []any{"NUMBER", "0.0", "1.7976931348623157E308"}); err != nil {
		return err
	}
	if c.DisjointMode != "" && !c.Concurrent {
		return errorAt(c.disjointAt, "42N7A", nil, "DISJOINT BY can only be used in CALL { ... } IN CONCURRENT TRANSACTIONS")
	}
	if c.ReportStatus == "" {
		return nil
	}
	// Neo4j does not accept RETRY. We do: the status tells about the last try.
	if c.OnError == "" || c.OnError == "FAIL" {
		return errorAt(c.reportAt, "42I36", nil, "REPORT STATUS can only be used when specifying ON ERROR CONTINUE or ON ERROR BREAK")
	}
	if err := s.checkNew(c.reportStatusAt, c.ReportStatus); err != nil {
		return err
	}
	if slices.Contains(subqueryOutputNames(c.Clauses), c.ReportStatus) {
		return alreadyDeclared(c.reportStatusAt, c.ReportStatus)
	}
	return nil
}

// checkConstant checks the value of an option, which cannot depend on the rows
// or on the graph. The limits are the type, the minimum and the maximum.
func (s *semScope) checkConstant(value Expr, text, option string, limits []any) error {
	if value == nil {
		return nil
	}
	notConstant := func(about Expr, fromStart bool, reads string) error {
		return &placedError{
			place: place{offset: -1}, about: about, fromStart: fromStart, code: "42N28", args: []any{option},
			message: fmt.Sprintf("It is not allowed to %s %s, so that the value for %s can be statically calculated.", reads, option, option),
		}
	}
	pattern := false
	walk(value, func(part Expr) bool {
		switch part.(type) {
		case SubqueryExpr, PatternExpr, PatternCompExpr:
			pattern = true
		}
		return !pattern
	})
	if pattern {
		return notConstant(value, false, "use patterns in the expression for")
	}
	var variable Expr
	visitVariables(value, func(Expr) bool { return variable != nil }, func(read Expr, _ string) {
		if variable == nil {
			variable = read
		}
	})
	if variable != nil {
		return notConstant(variable, true, "refer to variables in")
	}
	signed, negative := value.(UnExpr)
	if negative = negative && signed.Op == "-"; !negative {
		signed.X = value
	}
	if literal, ok := signed.X.(LitExpr); ok {
		number, isNumber := numericFloat(literal.Val)
		if negative {
			number = -number
		}
		_, isInteger := literal.Val.(int64)
		expected, minimum := "non-negative number", 0.0
		if limits[0] != "NUMBER" {
			expected, minimum, isNumber = "positive integer", 1, isInteger
		}
		if isNumber && number >= minimum {
			return nil
		}
		switch literal := literal.Val.(type) {
		case nil:
			text = "NULL"
		case string:
			text = literal
		default:
			text = strings.Trim(text, "() ")
		}
		return &placedError{
			place: place{offset: -1}, about: value, code: "42N31", args: []any{option, limits[0], limits[1], limits[2], text},
			message: fmt.Sprintf("Invalid input. '%s' is not a valid value. Must be a %s.", text, expected),
		}
	}
	if err := checkExpr(s, value); err != nil {
		return err
	}
	if limits[0] == "NUMBER" {
		return checkStaticType(s, value, "INTEGER", "FLOAT")
	}
	return checkStaticType(s, value, "INTEGER")
}

// wrongOptionValue is the error about the value that an option has when the
// query runs.
func wrongOptionValue(option string, value any, minimum int, rule string) error {
	if value == nil {
		return typeError("%s: Expected a numeric value, but got null (Transactions committed: 0)", option)
	}
	text := boundText(value)
	return &statusError{
		argumentError("%s: Invalid input. '%s' is not a valid value.%s (Transactions committed: 0)", option, text, rule),
		gqlstatus.New("22003", text).Because("22N03", "value", "INTEGER", minimum, math.MaxInt64, text),
	}
}

// checkTransactionPlaces checks that each CALL IN TRANSACTIONS commits only its
// own changes: it cannot be in another subquery, in a UNION, or after a clause
// that changes the graph.
func checkTransactionPlaces(q *Query) error {
	if q == nil || !HasTransactionalSubquery(q) {
		return nil
	}
	if q.UnionLeft != nil {
		if err := checkTransactionPlaces(q.UnionLeft); err != nil {
			return err
		}
	}
	if q.Union != nil {
		return misplacedClause(firstTransactional(q), "42N47", nil, "CALL { ... } IN TRANSACTIONS in a UNION is not supported")
	}
	if err := checkTransactionalClauses(q.Clauses, nil); err != nil {
		return err
	}
	return checkTransactionPlaces(q.NextQuery)
}

// firstTransactional returns the first CALL IN TRANSACTIONS of a UNION.
func firstTransactional(q *Query) *Clause {
	for ; q != nil; q = q.Union {
		for i, clause := range q.Clauses {
			if call, ok := clause.(SubqueryClause); ok && call.InTransactions {
				return &q.Clauses[i]
			}
		}
	}
	return nil
}

// checkTransactionalClauses checks the clauses of a query, or of the subquery
// of a CALL.
func checkTransactionalClauses(clauses []Clause, call *SubqueryClause) error {
	changed := false
	for i, clause := range clauses {
		if union, ok := clause.(UnionClause); ok {
			for _, part := range union.Parts() {
				if err := checkTransactionalClauses(part.Clauses, call); err != nil {
					return err
				}
			}
		}
		subquery, ok := clause.(SubqueryClause)
		if !ok {
			changed = changed || hasWriteClauses([]Clause{clause})
			continue
		}
		if subquery.InTransactions {
			switch {
			case call != nil && call.InTransactions:
				return misplacedClause(&clauses[i], "42N58", nil, "Nested CALL { ... } IN TRANSACTIONS is not supported")
			case call != nil:
				return misplacedClause(&clauses[i], "42N58", nil, "CALL { ... } IN TRANSACTIONS nested in a regular CALL is not supported")
			case changed:
				return misplacedClause(&clauses[i], "42I25", nil, "CALL { ... } IN TRANSACTIONS after a write clause is not supported")
			}
		}
		if err := checkTransactionalClauses(subquery.Clauses, &subquery); err != nil {
			return err
		}
		// What IN TRANSACTIONS changes is committed.
		changed = changed || !subquery.InTransactions && hasWriteClauses(subquery.Clauses)
	}
	return nil
}
