package cypher

import (
	"fmt"
	"strings"
)

type parser struct {
	toks                    []token
	pos                     int
	src                     string
	insertMode              bool
	createMode              bool // in the patterns of CREATE, where a parameter can have the properties
	requiresCypher25        bool
	stopAtColon             bool
	colonEndsLabels         bool // ":" does not join labels, as after IS and in relationship types
	cypherVersion           string
	selectivePathSelector   bool
	depth                   int                    // of the syntax tree, see deepen
	halfArrow               int                    // position after the arrow whose "<" is read, see skipComparison
	patterns                map[int]patternAttempt // by position, see tryPattern
	allowMultiPathSelectors bool                   // explicit GrafQLite extension; Neo4j-compatible parsing leaves it disabled
}

// Parse parses a single Cypher statement.
func Parse(src string) (query *Query, err error) {
	defer func() { err = syntaxError(err) }()
	defer recoverPanic(&err)
	src, err = DecodeUnicodeEscapes(src)
	if err != nil {
		return nil, err
	}
	toks, err := lex(src)
	if err != nil {
		return nil, err
	}
	p := &parser{toks: toks, src: src}
	query, err = p.parseQuery()
	if err != nil {
		return nil, err
	}
	if err := p.finishStatement(); err != nil {
		return nil, err
	}
	return query, nil
}

// finishStatement accepts one semicolon after the statement, and nothing else.
func (p *parser) finishStatement() error {
	for statements := 1; ; statements++ {
		semicolon := p.at(tSemi)
		if semicolon {
			p.pos++
		}
		switch {
		case p.atEOF() && statements == 1:
			return nil
		case p.atEOF():
			return fmt.Errorf("cypher: Expected exactly one statement per query but got: %d", statements)
		case !semicolon || p.at(tSemi):
			return fmt.Errorf("cypher: invalid input %s", p.peek().String())
		}
		// An error in a later statement is the more useful one to report.
		p.cypherVersion = ""
		if _, err := p.parseQuery(); err != nil {
			return err
		}
	}
}

func (p *parser) peek() token { return p.toks[p.pos] }
func (p *parser) peekN(n int) token {
	if p.pos+n < len(p.toks) {
		return p.toks[p.pos+n]
	}
	return p.toks[len(p.toks)-1]
}
func (p *parser) next() token       { t := p.toks[p.pos]; p.pos++; return t }
func (p *parser) atEOF() bool       { return p.peek().kind == tEOF }
func (p *parser) at(k tokKind) bool { return p.peek().kind == k }
func (p *parser) atKw(kw string) bool {
	t := p.peek()
	return t.kind == tKeyword && strings.ToLower(t.text) == kw
}

// atName reports whether a name is at the offset. No keyword is reserved, so
// each one can be a name.
func (p *parser) atName(offset int) bool {
	kind := p.peekN(offset).kind
	return kind == tIdent || kind == tKeyword
}

// endsOperand reports whether the token at the offset can only follow an
// operand. A keyword before it, such as NOT or DISTINCT, is a variable then.
func (p *parser) endsOperand(offset int) bool {
	token, next := p.peekN(offset), p.peekN(offset+1)
	switch token.kind {
	case tEOF, tSemi, tComma, tDot, tDotDot, tColon, tPipe, tRParen, tRBrace, tRBracket,
		tEq, tNeq, tLt, tLe, tGt, tGe, tMatch, tSlash, tPercent, tPow, tConcat:
		return true
	case tStar:
		// RETURN DISTINCT * has all columns, RETURN distinct * 2 a product.
		return next.kind == tIdent || next.kind == tInt || next.kind == tFloat || next.kind == tParam || next.kind == tLParen
	case tLBrace:
		return next.kind == tDot // a map projection
	case tKeyword:
		switch strings.ToLower(token.text) {
		case "as":
			// DISTINCT as AS x has a variable with the name as.
			return p.atName(offset+1) && !(strings.EqualFold(next.text, "as") && p.atName(offset+2))
		case "order":
			return next.kind == tKeyword && strings.EqualFold(next.text, "by")
		case "and", "or", "xor", "in", "is", "starts", "ends", "contains", "skip", "limit", "where", "when", "then", "else":
			return !p.endsOperand(offset + 1)
		}
	}
	return false
}

func (p *parser) atWord(word string) bool {
	t := p.peek()
	return (t.kind == tIdent || t.kind == tKeyword) && strings.EqualFold(t.text, word)
}

func (p *parser) expect(k tokKind, what string) (token, error) {
	t := p.peek()
	if t.kind != k {
		return token{}, fmt.Errorf("cypher: expected %s at %s, got %s", what, t.String(), tokName(t.kind))
	}
	p.pos++
	return t, nil
}

// expectName reads an identifier that may also be a reserved keyword (used
// for labels, property keys, relationship types, and aliases, which in Cypher
// may be any word).
func (p *parser) expectName(what string) (string, error) {
	t := p.peek()
	if t.kind == tIdent || t.kind == tKeyword {
		p.pos++
		return t.text, nil
	}
	return "", fmt.Errorf("cypher: expected %s at %s, got %s", what, t.String(), tokName(t.kind))
}

func (p *parser) expectKw(kw string) error {
	t := p.peek()
	if t.kind != tKeyword || strings.ToLower(t.text) != kw {
		return fmt.Errorf("cypher: expected %q at %s, got %s", kw, t.String(), tokName(t.kind))
	}
	p.pos++
	return nil
}

// parseDynamicExpr parses the expression inside a dynamic token such as
// :$(labels[0]) or :$(prefix + "Person"). The lexer keeps the balanced inner
// source intact so nested calls, lists, parameters and property access work.
func (p *parser) parseDynamicExpr() (Expr, error) {
	t := p.peek()
	if t.kind != tDynamic {
		return nil, fmt.Errorf("cypher: expected dynamic token expression at %s", t.String())
	}
	p.pos++
	toks, err := lex(t.text)
	if err != nil {
		return nil, err
	}
	dp := &parser{toks: toks, src: t.text, depth: p.depth}
	e, err := dp.parseExpr()
	if err != nil {
		return nil, err
	}
	if !dp.atEOF() {
		return nil, fmt.Errorf("cypher: invalid dynamic token expression %q", t.text)
	}
	return e, nil
}

func (p *parser) parseQuery() (*Query, error) {
	start := tokenStart(p.peek())
	q := &Query{}
	groupedLeft := false
	if err := p.parsePrefixes(q); err != nil {
		return nil, err
	}
	if p.at(tLBrace) {
		p.pos++
		p.requiresCypher25 = true
		grouped, err := p.parseQuery()
		if err != nil {
			return nil, err
		}
		if _, err := p.expect(tRBrace, "'}'"); err != nil {
			return nil, err
		}
		if grouped.CypherVersion == "" {
			grouped.CypherVersion = q.CypherVersion
			grouped.Options = q.Options
		}
		grouped.Explain = grouped.Explain || q.Explain
		grouped.Profile = grouped.Profile || q.Profile
		grouped.RequiresCypher25 = grouped.RequiresCypher25 || p.requiresCypher25
		q = grouped
		groupedLeft = true
	} else {
		clauses, err := p.parseClauses()
		if err != nil {
			return nil, err
		}
		q.Clauses = clauses
		q.RequiresCypher25 = p.requiresCypher25
		p.synthesizeStandaloneCall(q)
	}
	end := tokenStart(p.peek())
	if p.atEOF() {
		end = p.peek().pos
	}
	if !groupedLeft && start >= 0 && end >= start && end <= len(p.src) {
		q.Source = strings.TrimSpace(p.src[start:end])
	}
	if p.atKw("union") {
		p.pos++
		all := false
		if p.atKw("all") {
			p.pos++
			all = true
		} else if p.atKw("distinct") {
			p.pos++
		}
		right, err := p.parseQuery()
		if err != nil {
			return nil, err
		}
		if groupedLeft {
			left := q
			q = &Query{
				UnionLeft:        left,
				Union:            right,
				UnionAll:         all,
				Source:           left.Source,
				Explain:          left.Explain,
				Profile:          left.Profile,
				CypherVersion:    left.CypherVersion,
				RequiresCypher25: left.RequiresCypher25 || right.RequiresCypher25,
				Options:          left.Options,
			}
		} else {
			q.Union = right
			q.UnionAll = all
			q.RequiresCypher25 = q.RequiresCypher25 || right.RequiresCypher25
		}
		// NEXT after a UNION applies to the combined table, not just the
		// recursively parsed right-hand branch. Hoist that continuation onto
		// the complete UNION node.
		if q.Union != nil {
			if q.Union.NextQuery != nil {
				q.NextQuery = q.Union.NextQuery
				q.Union.NextQuery = nil
			} else if q.Union.Union == nil {
				for index, clause := range q.Union.Clauses {
					if _, ok := clause.(NextClause); !ok {
						continue
					}
					q.NextQuery = &Query{
						Clauses:          append([]Clause(nil), q.Union.Clauses[index+1:]...),
						CypherVersion:    q.Union.CypherVersion,
						RequiresCypher25: q.Union.RequiresCypher25,
						Options:          q.Union.Options,
					}
					q.Union.Clauses = append([]Clause(nil), q.Union.Clauses[:index]...)
					break
				}
			}
		}
	}
	if len(q.Clauses) == 0 && q.UnionLeft == nil && q.Union == nil && q.NextQuery == nil {
		return nil, fmt.Errorf("cypher: empty statement")
	}
	return q, nil
}

func tokenStart(t token) int {
	if t.kind == tEOF {
		return t.pos
	}
	return t.pos - len(t.text)
}

// parsePrefixes accepts the query options emitted by Neo4j drivers. Planner
// options are validated before execution; runtime options remain metadata
// because GrafQLite has one embedded execution engine. EXPLAIN/PROFILE and
// CYPHER prefixes are parsed so portable queries reach the engine.
func (p *parser) parsePrefixes(q *Query) error {
	if err := p.parseExecutionMode(q); err != nil {
		return err
	}
	if !p.atKw("cypher") {
		return nil
	}
	p.pos++
	if p.at(tNumber) || ((p.at(tIdent) || p.at(tKeyword)) && !p.atExecutionMode() && p.peekN(1).kind != tEq) {
		q.CypherVersion = p.next().text
		p.cypherVersion = q.CypherVersion
	}
	q.Options = map[string]string{}
	for !p.atEOF() && !p.at(tSemi) && !p.isClauseStart() && !p.atExecutionMode() {
		name, err := p.expectName("CYPHER option")
		if err != nil {
			return err
		}
		if p.at(tEq) {
			p.pos++
			value, err := p.expectName("CYPHER option value")
			if err != nil {
				return err
			}
			q.Options[strings.ToLower(name)] = value
			if strings.EqualFold(name, "gqlite_multi_path_selectors") {
				p.allowMultiPathSelectors = strings.EqualFold(value, "true")
			}
			continue
		}
		// A second bare token is not a valid option and is more likely the
		// first clause, so leave it for the regular parser.
		return fmt.Errorf("cypher: expected '=' after CYPHER option %q", name)
	}
	return p.parseExecutionMode(q)
}

func (p *parser) atExecutionMode() bool {
	return p.atKw("explain") || p.atKw("profile")
}

func (p *parser) parseExecutionMode(q *Query) error {
	for p.atExecutionMode() {
		if q.Explain || q.Profile {
			return fmt.Errorf("cypher: EXPLAIN and PROFILE are mutually exclusive and may only appear once")
		}
		if p.atKw("explain") {
			q.Explain = true
		} else {
			q.Profile = true
		}
		p.pos++
	}
	return nil
}

func (p *parser) isClauseStart() bool {
	if p.at(tLBrace) {
		return true
	}
	if p.peek().kind != tKeyword {
		return false
	}
	switch strings.ToLower(p.peek().text) {
	case "match", "optional", "create", "insert", "merge", "set", "remove", "delete", "detach",
		"where", "return", "with", "unwind", "foreach", "using", "call", "use", "load", "let",
		"for", "filter", "next", "finish", "nodetach", "order", "skip", "offset", "limit",
		"union", "show", "drop", "when":
		return true
	default:
		return false
	}
}

func (p *parser) parseClauses() ([]Clause, error) {
	defer p.restoreDepth(p.depth)
	p.deepen()
	var out []Clause
	sawReturn := false
	for !p.atEOF() && !p.at(tSemi) && !p.atKw("union") && !p.at(tRParen) && !p.at(tRBrace) {
		if len(out) != 0 {
			if _, finished := out[len(out)-1].(FinishClause); finished {
				return nil, fmt.Errorf("cypher: FINISH must be the last clause in a query part")
			}
			if _, returned := out[len(out)-1].(ReturnClause); returned && p.atKw("finish") {
				return nil, fmt.Errorf("cypher: FINISH cannot follow RETURN")
			}
		}
		t := p.peek()
		if t.kind != tKeyword {
			return nil, fmt.Errorf("cypher: expected clause keyword at %s, got %s", t.String(), tokName(t.kind))
		}
		if strings.ToLower(t.text) == "return" {
			if sawReturn {
				return nil, fmt.Errorf("cypher: only one RETURN clause is allowed")
			}
			sawReturn = true
		}
		c, err := p.parseOneClause()
		if err != nil {
			return nil, err
		}
		if _, next := c.(NextClause); next {
			if !strings.EqualFold(p.cypherVersion, "5") {
				if len(out) == 0 {
					return nil, fmt.Errorf("cypher: NEXT must follow a query part that returns a table")
				}
				switch out[len(out)-1].(type) {
				case ReturnClause, ConditionalClause:
				default:
					return nil, fmt.Errorf("cypher: NEXT must follow RETURN or a conditional query")
				}
			}
			sawReturn = false
		}
		if hint, isHint := c.(plannerHintClause); isHint {
			if len(out) == 0 {
				return nil, fmt.Errorf("cypher: planner hint must follow a MATCH clause")
			}
			match, isMatch := out[len(out)-1].(MatchClause)
			if !isMatch {
				return nil, fmt.Errorf("cypher: planner hint must follow a MATCH clause")
			}
			match.PlannerHints = append(match.PlannerHints, hint.Hint)
			out[len(out)-1] = match
			continue
		}
		if where, isWhere := c.(WhereClause); isWhere && len(out) != 0 {
			if match, isMatch := out[len(out)-1].(MatchClause); isMatch && len(match.PlannerHints) != 0 {
				// A USING hint is parsed after MATCH's pattern. Cypher permits a
				// WHERE after the hint as part of that same MATCH; keep the
				// predicate on the hinted match so index planning can consume it
				// (and retain only any genuinely residual terms).
				if match.Where != nil {
					return nil, fmt.Errorf("cypher: MATCH cannot have multiple WHERE predicates")
				}
				match.Where = where.Expr
				out[len(out)-1] = match
				continue
			}
		}
		out = append(out, c)
	}
	if len(out) != 0 {
		if _, next := out[len(out)-1].(NextClause); next && !strings.EqualFold(p.cypherVersion, "5") {
			return nil, fmt.Errorf("cypher: NEXT must be followed by a query part")
		}
	}
	return out, nil
}

func (p *parser) parseOneClause() (Clause, error) {
	switch {
	case p.atKw("when"):
		return p.parseConditional()
	case p.atKw("optional"):
		p.pos++
		if p.atKw("call") {
			p.pos++
			c, err := p.parseCallClause()
			if err != nil {
				return nil, err
			}
			switch call := c.(type) {
			case CallClause:
				call.Optional = true
				return call, nil
			case SubqueryClause:
				call.Optional = true
				return call, nil
			default:
				return nil, fmt.Errorf("cypher: invalid OPTIONAL CALL")
			}
		}
		if err := p.expectKw("match"); err != nil {
			return nil, err
		}
		return p.parseMatch(true)
	case p.atKw("match"):
		p.pos++
		return p.parseMatch(false)
	case p.atKw("create"):
		// CREATE INDEX/CONSTRAINT are accepted as no-ops (no real indexes).
		if p.peekN(1).kind == tKeyword && p.peekN(2).kind != tEq && (strings.ToLower(p.peekN(1).text) == "index" || strings.ToLower(p.peekN(1).text) == "constraint") {
			return p.skipAdmin()
		}
		p.pos++
		previousMode := p.createMode
		p.createMode = true
		patterns, err := p.parsePatterns()
		p.createMode = previousMode
		if err != nil {
			return nil, err
		}
		foldWrittenLabels(patterns)
		return CreateClause{Patterns: patterns}, nil
	case p.atKw("insert"):
		p.pos++
		previousMode := p.insertMode
		p.insertMode = true
		patterns, err := p.parsePatterns()
		p.insertMode = previousMode
		if err != nil {
			return nil, err
		}
		for _, pattern := range patterns {
			if pattern.PathVar != "" {
				return nil, fmt.Errorf("cypher: Named patterns are not allowed in `INSERT`. Use `CREATE` instead or remove the name.")
			}
		}
		return CreateClause{Patterns: patterns, Insert: true}, nil
	case p.atKw("drop"):
		return p.skipAdmin()
	case p.atKw("show"):
		return p.skipAdmin()
	case p.atKw("merge"):
		p.pos++
		return p.parseMerge()
	case p.atKw("set"):
		p.pos++
		items, err := p.parseSetItems()
		if err != nil {
			return nil, err
		}
		return SetClause{Items: items}, nil
	case p.atKw("remove"):
		p.pos++
		items, err := p.parseRemoveItems()
		if err != nil {
			return nil, err
		}
		return RemoveClause{Items: items}, nil
	case p.atKw("detach"):
		p.pos++
		if err := p.expectKw("delete"); err != nil {
			return nil, err
		}
		items, err := p.parseDeleteItems()
		if err != nil {
			return nil, err
		}
		return DeleteClause{Detach: true, Items: items}, nil
	case p.atKw("nodetach"):
		p.pos++
		if err := p.expectKw("delete"); err != nil {
			return nil, err
		}
		items, err := p.parseDeleteItems()
		if err != nil {
			return nil, err
		}
		return DeleteClause{Items: items}, nil
	case p.atKw("delete"):
		p.pos++
		items, err := p.parseDeleteItems()
		if err != nil {
			return nil, err
		}
		return DeleteClause{Items: items}, nil
	case p.atKw("where"):
		p.pos++
		e, err := p.parseExpr()
		if err != nil {
			return nil, err
		}
		return WhereClause{Expr: e}, nil
	case p.atKw("return"):
		p.pos++
		proj, err := p.parseProjection(false)
		if err != nil {
			return nil, err
		}
		return ReturnClause{Projection: proj}, nil
	case p.atKw("with"):
		p.pos++
		proj, err := p.parseProjection(true)
		if err != nil {
			return nil, err
		}
		// WITH allows a trailing WHERE on the projected rows.
		if p.atKw("where") {
			p.pos++
			e, err := p.parseExpr()
			if err != nil {
				return nil, err
			}
			proj.Where = e
		}
		return WithClause{Projection: proj}, nil
	case p.atKw("order") || p.atKw("skip") || p.atKw("offset") || p.atKw("limit"):
		proj, err := p.parseStandaloneOrderPage()
		if err != nil {
			return nil, err
		}
		// A star projection is scope-preserving and reuses the same stable
		// ordering/pagination implementation as WITH * without requiring a
		// synthetic variable list in the AST.
		return WithClause{Projection: proj}, nil
	case p.atKw("unwind"):
		p.pos++
		e, err := p.parseExpr()
		if err != nil {
			return nil, err
		}
		if err := p.expectKw("as"); err != nil {
			return nil, err
		}
		v, err := p.expectName("variable name")
		if err != nil {
			return nil, err
		}
		return UnwindClause{Expr: e, As: v}, nil
	case p.atKw("use"):
		p.pos++
		e, err := p.parseExpr()
		if err != nil {
			return nil, err
		}
		return UseClause{Graph: e}, nil
	case p.atKw("load"):
		return p.parseLoadCSV()
	case p.atKw("let"):
		p.pos++
		p.requiresCypher25 = true
		items, err := p.parseLetItems()
		if err != nil {
			return nil, err
		}
		return LetClause{Items: items}, nil
	case p.atKw("for"):
		p.pos++
		p.requiresCypher25 = true
		v, err := p.expectName("FOR variable")
		if err != nil {
			return nil, err
		}
		if err := p.expectKw("in"); err != nil {
			return nil, err
		}
		e, err := p.parseExpr()
		if err != nil {
			return nil, err
		}
		return ForClause{Var: v, List: e}, nil
	case p.atKw("filter"):
		p.pos++
		p.requiresCypher25 = true
		// Cypher 25's grammar permits FILTER WHERE <condition> as well as
		// FILTER <condition>.
		if p.atKw("where") {
			p.pos++
		}
		e, err := p.parseExpr()
		if err != nil {
			return nil, err
		}
		return FilterClause{Expr: e}, nil
	case p.atKw("next"):
		p.pos++
		p.requiresCypher25 = true
		return NextClause{}, nil
	case p.atKw("finish"):
		p.pos++
		return FinishClause{}, nil
	case p.atKw("foreach"):
		p.pos++
		return p.parseForeach()
	case p.atKw("using"):
		p.pos++
		return p.parsePlannerHint()
	case p.atKw("call"):
		p.pos++
		return p.parseCallClause()
	default:
		return nil, fmt.Errorf("cypher: unexpected keyword %q", p.peek().text)
	}
}

// parsePlannerHint parses a complete USING hint and retains its target on the
// preceding MATCH clause for validation and access-path selection.
func (p *parser) parsePlannerHint() (Clause, error) {
	hint := PlannerHint{}
	if p.atWord("range") || p.atWord("text") || p.atWord("point") {
		hint.IndexType = strings.ToUpper(p.next().text)
		if err := p.expectKw("index"); err != nil {
			return nil, err
		}
		hint.Kind = "INDEX"
	} else if !p.atKw("index") && !p.atKw("scan") && !p.atKw("join") {
		return nil, fmt.Errorf("cypher: expected INDEX, SCAN, or JOIN after USING")
	} else {
		hint.Kind = strings.ToUpper(p.peek().text)
		p.pos++
	}
	if hint.Kind == "JOIN" {
		if err := p.expectKw("on"); err != nil {
			return nil, err
		}
		for {
			variable, err := p.expectName("JOIN hint variable")
			if err != nil {
				return nil, err
			}
			hint.JoinVars = append(hint.JoinVars, variable)
			if !p.at(tComma) {
				break
			}
			p.pos++
		}
		return plannerHintClause{Hint: hint}, nil
	}
	if hint.Kind == "INDEX" && p.atWord("seek") {
		hint.Seek = true
		p.pos++
	}
	var err error
	if hint.Variable, err = p.expectName("planner hint variable"); err != nil {
		return nil, err
	}
	if _, err := p.expect(tColon, "':'"); err != nil {
		return nil, err
	}
	if hint.Token, err = p.expectName("planner hint label or relationship type"); err != nil {
		return nil, err
	}
	if hint.Kind == "INDEX" {
		if _, err := p.expect(tLParen, "'('"); err != nil {
			return nil, err
		}
		for {
			property, err := p.expectName("planner hint property")
			if err != nil {
				return nil, err
			}
			hint.Properties = append(hint.Properties, property)
			if !p.at(tComma) {
				break
			}
			p.pos++
		}
		if _, err := p.expect(tRParen, "')'"); err != nil {
			return nil, err
		}
	}
	return plannerHintClause{Hint: hint}, nil
}

func (p *parser) parseConditional() (Clause, error) {
	p.requiresCypher25 = true
	conditional := ConditionalClause{}
	for p.atKw("when") {
		p.pos++
		condition, err := p.parseExpr()
		if err != nil {
			return nil, err
		}
		if err := p.expectKw("then"); err != nil {
			return nil, err
		}
		branchQuery, err := p.parseConditionalBody()
		if err != nil {
			return nil, err
		}
		conditional.Branches = append(conditional.Branches, ConditionalBranch{Condition: condition, Query: branchQuery})
	}
	if p.atKw("else") {
		p.pos++
		if p.atKw("then") {
			p.pos++
		}
		elseQuery, err := p.parseConditionalBody()
		if err != nil {
			return nil, err
		}
		conditional.Else = elseQuery
	}
	if len(conditional.Branches) == 0 {
		return nil, fmt.Errorf("cypher: conditional query requires at least one WHEN branch")
	}
	return conditional, nil
}

func (p *parser) parseConditionalBody() (*Query, error) {
	if p.at(tLBrace) {
		p.pos++
		query, err := p.parseQuery()
		if err != nil {
			return nil, err
		}
		if len(query.Clauses) == 0 {
			return nil, fmt.Errorf("cypher: conditional branch cannot be empty")
		}
		if _, err := p.expect(tRBrace, "'}'"); err != nil {
			return nil, err
		}
		return query, nil
	}
	// A single linear clause may appear directly after THEN or ELSE. Multi-
	// clause branch bodies require braces so branch boundaries stay explicit.
	clause, err := p.parseOneClause()
	if err != nil {
		return nil, err
	}
	return &Query{Clauses: []Clause{clause}, RequiresCypher25: p.requiresCypher25}, nil
}

func (p *parser) parseMatch(optional bool) (Clause, error) {
	c := MatchClause{Optional: optional}
	if p.atKw("repeatable") && !p.endsOperand(1) {
		p.pos++
		if err := p.expectKw("elements"); err != nil {
			return nil, err
		}
		c.RepeatableElements = true
	} else if p.atKw("different") && !p.endsOperand(1) {
		p.pos++
		word, err := p.expectName("RELATIONSHIPS")
		if err != nil {
			return nil, err
		}
		if !strings.EqualFold(word, "relationships") {
			return nil, fmt.Errorf("cypher: expected %q at %s", "relationships", p.peek().String())
		}
	}
	var err error
	previousSelectiveSelector := p.selectivePathSelector
	p.selectivePathSelector = false
	c.Patterns, err = p.parsePatterns()
	hasSelectiveSelector := p.selectivePathSelector
	p.selectivePathSelector = previousSelectiveSelector
	if err != nil {
		return nil, err
	}
	if err := validateSelectivePathPatternCount(c.Patterns, hasSelectiveSelector && !p.allowMultiPathSelectors); err != nil {
		return nil, err
	}
	if c.RepeatableElements {
		for _, pattern := range c.Patterns {
			if pattern.PathMode == "ACYCLIC" {
				return nil, fmt.Errorf("cypher: ACYCLIC and REPEATABLE ELEMENTS are incompatible path modes")
			}
		}
	}
	for p.atKw("search") || p.atKw("where") {
		switch {
		case p.atKw("search"):
			if c.Search != nil {
				return nil, fmt.Errorf("cypher: MATCH may contain only one SEARCH subclause")
			}
			p.pos++
			search, searchErr := p.parseSearch()
			if searchErr != nil {
				return nil, searchErr
			}
			c.Search = &search
		case p.atKw("where"):
			if c.Where != nil {
				return nil, fmt.Errorf("cypher: MATCH may contain only one WHERE subclause")
			}
			p.pos++
			c.Where, err = p.parseExpr()
			if err != nil {
				return nil, err
			}
		}
	}
	return c, nil
}

func validateSelectivePathPatternCount(patterns []Pattern, hasSelectiveSelector bool) error {
	if hasSelectiveSelector && len(patterns) > 1 {
		return fmt.Errorf("cypher: multiple path patterns cannot be used in the same clause with a selective path selector")
	}
	return nil
}

func (p *parser) parseMerge() (Clause, error) {
	pat, err := p.parsePattern()
	if err != nil {
		return nil, err
	}
	foldWrittenLabels([]Pattern{pat})
	c := MergeClause{Pattern: pat}
	for p.atKw("on") {
		p.pos++
		var target *[]SetItem
		switch {
		case p.atKw("match"):
			p.pos++
			target = &c.OnMatch
		case p.atKw("create"):
			p.pos++
			target = &c.OnCreate
		default:
			return nil, fmt.Errorf("cypher: expected MATCH or CREATE after ON")
		}
		if err := p.expectKw("set"); err != nil {
			return nil, err
		}
		items, err := p.parseSetItems()
		if err != nil {
			return nil, err
		}
		*target = append(*target, items...)
	}
	return c, nil
}

func (p *parser) parseSetItems() ([]SetItem, error) {
	var out []SetItem
	for {
		item, err := p.parseSetItem()
		if err != nil {
			return nil, err
		}
		out = append(out, item)
		if p.at(tComma) {
			p.pos++
			continue
		}
		return out, nil
	}
}

func (p *parser) parseSetItem() (SetItem, error) {
	// parenthesized base property assignment: SET (n).prop = expr
	if p.at(tLParen) {
		p.pos++ // (
		base, err := p.parseExpr()
		if err != nil {
			return SetItem{}, err
		}
		if _, err := p.expect(tRParen, "')'"); err != nil {
			return SetItem{}, err
		}
		if !p.at(tDot) {
			return SetItem{}, fmt.Errorf("cypher: invalid SET target at %s", p.peek().String())
		}
		p.pos++ // .
		k, err := p.expectName("property name")
		if err != nil {
			return SetItem{}, err
		}
		if _, err := p.expect(tEq, "'='"); err != nil {
			return SetItem{}, err
		}
		val, err := p.parseExpr()
		if err != nil {
			return SetItem{}, err
		}
		return SetItem{Kind: SetProp, Target: base, Key: k, Value: val}, nil
	}
	// SET n.prop = expr | SET n = {map} | SET n:Label
	if p.at(tColon) {
		// label set on a variable already parsed? Not valid standalone; handled below.
	}
	// property assignment: parse a primary var, then '.', key, '=', value
	if p.atName(0) && p.peekN(1).kind == tLBracket {
		v := p.next().text
		p.pos++ // [
		key, err := p.parseExpr()
		if err != nil {
			return SetItem{}, err
		}
		if _, err := p.expect(tRBracket, "']'"); err != nil {
			return SetItem{}, err
		}
		if _, err := p.expect(tEq, "'='"); err != nil {
			return SetItem{}, err
		}
		val, err := p.parseExpr()
		if err != nil {
			return SetItem{}, err
		}
		return SetItem{Kind: SetProp, Target: VarExpr{Name: v}, DynamicKey: key, Value: val}, nil
	}
	if p.atName(0) && p.peekN(1).kind == tDot {
		v := p.next().text
		p.pos++ // .
		k, err := p.expectName("property name")
		if err != nil {
			return SetItem{}, err
		}
		if _, err := p.expect(tEq, "'='"); err != nil {
			return SetItem{}, err
		}
		val, err := p.parseExpr()
		if err != nil {
			return SetItem{}, err
		}
		return SetItem{Kind: SetProp, Target: VarExpr{Name: v}, Key: k, Value: val}, nil
	}
	// label set or property-map set on a variable: SET n:Label OR SET n = {...}
	if p.atName(0) {
		v := p.next().text
		if p.at(tPlus) && p.peekN(1).kind == tEq {
			p.pos += 2 // +=
			val, err := p.parseExpr()
			if err != nil {
				return SetItem{}, err
			}
			return SetItem{Kind: SetMergeProps, Target: VarExpr{Name: v}, Value: val}, nil
		}
		if p.at(tEq) {
			p.pos++
			val, err := p.parseExpr()
			if err != nil {
				return SetItem{}, err
			}
			return SetItem{Kind: SetAllProps, Target: VarExpr{Name: v}, Value: val}, nil
		}
		if p.at(tColon) || p.atKw("is") {
			labels, dynamic, err := p.parseLabelItem()
			if err != nil {
				return SetItem{}, err
			}
			return SetItem{Kind: SetAddLabels, Target: VarExpr{Name: v}, Labels: labels, DynamicLabels: dynamic}, nil
		}
		return SetItem{}, fmt.Errorf("cypher: invalid SET target at %s", p.peek().String())
	}
	return SetItem{}, fmt.Errorf("cypher: invalid SET target at %s", p.peek().String())
}

func (p *parser) parseRemoveItems() ([]RemoveItem, error) {
	var out []RemoveItem
	for {
		item, err := p.parseRemoveItem()
		if err != nil {
			return nil, err
		}
		out = append(out, item)
		if p.at(tComma) {
			p.pos++
			continue
		}
		return out, nil
	}
}

func (p *parser) parseRemoveItem() (RemoveItem, error) {
	if p.atName(0) {
		v := p.next().text
		if p.at(tDot) {
			p.pos++
			k, err := p.expectName("property name")
			if err != nil {
				return RemoveItem{}, err
			}
			return RemoveItem{RemoveProp: true, Target: VarExpr{Name: v}, Key: k}, nil
		}
		if !p.at(tColon) && !p.atKw("is") {
			return RemoveItem{}, fmt.Errorf("cypher: invalid REMOVE target at %s", p.peek().String())
		}
		labels, dynamic, err := p.parseLabelItem()
		if err != nil {
			return RemoveItem{}, err
		}
		return RemoveItem{Target: VarExpr{Name: v}, Labels: labels, DynamicLabels: dynamic}, nil
	}
	return RemoveItem{}, fmt.Errorf("cypher: invalid REMOVE target at %s", p.peek().String())
}

// parseLabelItem parses the labels after the variable in SET and REMOVE: one
// label after IS, or a list of labels that each have a ':'.
func (p *parser) parseLabelItem() (labels []string, dynamic []Expr, err error) {
	list := !p.atKw("is")
	for {
		p.pos++ // ':' or IS
		if p.at(tDynamic) {
			expression, err := p.parseDynamicExpr()
			if err != nil {
				return nil, nil, err
			}
			dynamic = append(dynamic, expression)
		} else {
			label, err := p.expectName("label name")
			if err != nil {
				return nil, nil, err
			}
			labels = append(labels, label)
		}
		if !list || !p.at(tColon) {
			return labels, dynamic, nil
		}
	}
}

func (p *parser) parseDeleteItems() ([]Expr, error) {
	var out []Expr
	for {
		e, err := p.parseExpr()
		if err != nil {
			return nil, err
		}
		out = append(out, e)
		if p.at(tComma) {
			p.pos++
			continue
		}
		return out, nil
	}
}

func (p *parser) parseForeach() (Clause, error) {
	if _, err := p.expect(tLParen, "'('"); err != nil {
		return nil, err
	}
	v, err := p.expectName("variable name")
	if err != nil {
		return nil, err
	}
	if err := p.expectKw("in"); err != nil {
		return nil, err
	}
	list, err := p.parseExpr()
	if err != nil {
		return nil, err
	}
	if _, err := p.expect(tPipe, "'|'"); err != nil {
		return nil, err
	}
	updates, err := p.parseClauses()
	if err != nil {
		return nil, err
	}
	if _, err := p.expect(tRParen, "')'"); err != nil {
		return nil, err
	}
	return ForeachClause{Var: v, List: list, Updates: updates}, nil
}

// parseProjection parses RETURN/WITH body: items, ORDER BY, SKIP, LIMIT.
// For RETURN, WHERE is not allowed here.
func (p *parser) parseProjection(with bool) (Projection, error) {
	proj := Projection{}
	if p.atKw("distinct") && !p.endsOperand(1) {
		p.pos++
		proj.Distinct = true
	} else if p.atKw("all") && !p.isPredicateAllCall() && !p.endsOperand(1) {
		// ALL is the explicit Cypher 25 set quantifier. Keep all(...) as the
		// legacy predicate function when its argument starts with `x IN ...`.
		p.pos++
		p.requiresCypher25 = true
	}
	if p.at(tStar) {
		p.pos++
		proj.Star = true
	}
	if !proj.Star || p.at(tComma) {
		if proj.Star {
			p.pos++
		}
		for {
			first := p.pos
			e, err := p.parseExpr()
			if err != nil {
				return proj, err
			}
			item := ReturnItem{Expr: e, Text: p.src[p.toks[first].start:p.toks[p.pos-1].end]}
			if p.atKw("as") {
				p.pos++
				a, err := p.expectName("alias")
				if err != nil {
					return proj, err
				}
				item.Alias = a
			}
			proj.Items = append(proj.Items, item)
			if p.at(tComma) {
				p.pos++
				continue
			}
			break
		}
	}
	if (p.at(tIdent) || p.at(tKeyword)) && strings.EqualFold(p.peek().text, "group") {
		p.pos++
		if err := p.expectKw("by"); err != nil {
			return proj, err
		}
		proj.GroupBySet = true
		if p.atKw("all") {
			p.pos++
			proj.GroupByAll = true
		} else if p.at(tLParen) && p.peekN(1).kind == tRParen {
			p.pos += 2 // GROUP BY () explicitly requests one global group.
		} else {
			for {
				key, err := p.parseExpr()
				if err != nil {
					return proj, err
				}
				proj.GroupBy = append(proj.GroupBy, key)
				if !p.at(tComma) {
					break
				}
				p.pos++
			}
		}
	}
	if p.atKw("order") {
		p.pos++
		oc, err := p.parseOrderBy()
		if err != nil {
			return proj, err
		}
		proj.Order = &oc
	}
	// Cypher's OFFSET and SKIP are synonyms and share one grammar slot. The
	// optional LIMIT follows that slot (not vice versa).
	if p.atKw("skip") || p.atKw("offset") {
		p.pos++
		e, err := p.parseExpr()
		if err != nil {
			return proj, err
		}
		proj.Skip = e
	}
	if p.atKw("limit") {
		p.pos++
		e, err := p.parseExpr()
		if err != nil {
			return proj, err
		}
		proj.Limit = e
	}
	// After WITH, another ORDER BY, SKIP or LIMIT is a clause of its own.
	if !with && (p.atKw("order") || p.atKw("skip") || p.atKw("offset") || p.atKw("limit")) {
		return proj, fmt.Errorf("cypher: invalid pagination clause order or duplicate clause")
	}
	return proj, nil
}

func (p *parser) isPredicateAllCall() bool {
	return p.atKw("all") && p.peekN(1).kind == tLParen &&
		(p.peekN(2).kind == tIdent || p.peekN(2).kind == tKeyword) &&
		strings.EqualFold(p.peekN(3).text, "in")
}

// parseStandaloneOrderPage parses one ORDER BY, OFFSET/SKIP and LIMIT, each of
// them optional. What follows in another order is the next clause.
func (p *parser) parseStandaloneOrderPage() (Projection, error) {
	proj := Projection{Star: true}
	if p.atKw("order") {
		p.pos++
		order, err := p.parseOrderBy()
		if err != nil {
			return proj, err
		}
		proj.Order = &order
	}
	if p.atKw("skip") || p.atKw("offset") {
		p.pos++
		expression, err := p.parseExpr()
		if err != nil {
			return proj, err
		}
		proj.Skip = expression
	}
	if p.atKw("limit") {
		p.pos++
		expression, err := p.parseExpr()
		if err != nil {
			return proj, err
		}
		proj.Limit = expression
	}
	if proj.Order == nil && proj.Skip == nil && proj.Limit == nil {
		return proj, fmt.Errorf("cypher: expected ORDER BY, OFFSET, SKIP, or LIMIT")
	}
	return proj, nil
}

func (p *parser) parseLetItems() ([]ReturnItem, error) {
	var items []ReturnItem
	for {
		name, err := p.expectName("LET variable")
		if err != nil {
			return nil, err
		}
		if _, err := p.expect(tEq, "'='"); err != nil {
			return nil, err
		}
		e, err := p.parseExpr()
		if err != nil {
			return nil, err
		}
		items = append(items, ReturnItem{Expr: e, Alias: name})
		if !p.at(tComma) {
			return items, nil
		}
		p.pos++
	}
}

func (p *parser) parseLoadCSV() (Clause, error) {
	p.pos++ // LOAD
	if err := p.expectKw("csv"); err != nil {
		return nil, err
	}
	c := LoadCSVClause{}
	if p.atKw("with") {
		p.pos++
		if err := p.expectKw("headers"); err != nil {
			return nil, err
		}
		c.WithHeaders = true
	}
	if err := p.expectKw("from"); err != nil {
		return nil, err
	}
	url, err := p.parseExpr()
	if err != nil {
		return nil, err
	}
	c.URL = url
	if p.atKw("fieldterminator") {
		p.pos++
		c.FieldTerminator, err = p.parseExpr()
		if err != nil {
			return nil, err
		}
	}
	if err := p.expectKw("as"); err != nil {
		return nil, err
	}
	c.As, err = p.expectName("LOAD CSV variable")
	if err != nil {
		return nil, err
	}
	if c.FieldTerminator == nil && p.atKw("fieldterminator") {
		p.pos++
		c.FieldTerminator, err = p.parseExpr()
		if err != nil {
			return nil, err
		}
	}
	return c, nil
}

func (p *parser) parseOrderBy() (OrderClause, error) {
	if err := p.expectKw("by"); err != nil {
		return OrderClause{}, err
	}
	c := OrderClause{}
	for {
		e, err := p.parseExpr()
		if err != nil {
			return c, err
		}
		item := OrderItem{Expr: e}
		if p.atKw("asc") || p.atKw("desc") || p.atKw("ascending") || p.atKw("descending") {
			txt := strings.ToLower(p.next().text)
			item.Desc = txt == "desc" || txt == "descending"
		}
		c.Items = append(c.Items, item)
		if p.at(tComma) {
			p.pos++
			continue
		}
		return c, nil
	}
}

// ---- Patterns ----
