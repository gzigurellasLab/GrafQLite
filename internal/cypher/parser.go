package cypher

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

type parser struct {
	selectsGraph      bool // there is a USE
	toks              []token
	literals          literalsRead // nil if nobody asks for them
	pos               int
	src               string
	insertMode        bool
	written           *writtenPattern // in the patterns of CREATE, INSERT and MERGE
	inTypePredicate   bool
	labelsOfIs        int   // the first of several labels after IS in SET or REMOVE
	wrongParameterMap error // the first parameter with properties in a pattern that is not of CREATE
	requiresCypher25  bool
	textKeys          bool // a map can have texts as keys, as in {'a b': 1}
	labelsOfElement   bool // reads the labels of an element of a pattern
	colonEndsLabels   bool // ":" does not join labels, as after IS and in relationship types
	resultAt          int  // the "|" before the result of a comprehension, see findResult
	valueAt           int  // the ":" before the value of a map comprehension, see findValue
	labelsAt          int  // the token after the one that an invalid label is reported at, if it is not 0
	negated           int  // the token after a minus sign that is part of a number
	readsTypes        bool // the names of labels are relationship types
	cypherVersion     string
	selectedPath      sourceOffset // of the first pattern with a path selector, without it
	combinesShow      bool         // see leadingShowCombines
	plans             bool         // EXPLAIN or PROFILE, for which a SHOW command alone is a clause
	wholeQuery        bool         // at the start, and not in a part of a query
	// inBranch says that the next clauses are a branch of WHEN without braces,
	// which ends at WHEN, ELSE or NEXT.
	inBranch                bool
	depth                   int                    // of the syntax tree, see deepen
	unnamed                 int                    // see unnamedVariable
	halfArrow               int                    // position after the arrow whose "<" is read, see skipComparison
	patterns                map[int]patternAttempt // by position, see tryPattern
	names                   []nameRead
	matches                 map[int]matchRead            // by position, see readMatch
	unbounded               map[int][]token              // by position, see readShortestPath
	repeated                map[int]repeatedRelationship // by position
	deprecations            map[int]deprecatedUse        // by position, see noteDeprecated
	searches                map[int]searchRead           // by position
	dynamicReads            map[int]dynamicRead          // by position, see readDynamicProperties
	unmatchable             map[int]LabelExpr            // by position, see readTypeExpression
	variables               map[int]string               // by position, see readVariable
	optionals               map[int]deprecatedUse        // by position, see noteOptional
	conditions              *[]conditionRead             // the parts of a WHERE, if not nil
	exhaustive              map[int][]string             // by position, see parseWhereOfShortestPath
	deprecatedByType        bool
	expressions             *[]expressionRead  // see readExpression
	afterUse                int                // the position after the first token of a graph, which has no map projection
	swappedUses             map[int]swappedUse // by position, see putUseFirst
	clauseStarts            map[*Clause]int    // the token at which each starts, see locateClause
	following               mayFollow          // see follow
	commaPos                int                // where a list could have gone on
	allowMultiPathSelectors bool               // explicit GrafQLite extension; Neo4j-compatible parsing leaves it disabled
}

// Parse parses a single Cypher statement.
func Parse(src string) (query *Query, err error) {
	defer func() {
		if !errors.As(err, new(*ArgumentError)) { // an option of the CYPHER prefix
			err = syntaxError(err)
		}
	}()
	defer recoverPanic(&err)
	src, err = DecodeUnicodeEscapes(src)
	if err != nil {
		return nil, err
	}
	toks, err := lex(src)
	if versioned, ok := err.(*versionedError); ok {
		// The query starts with its version, before the wrong token.
		if p := newParser(src, append(toks, token{kind: tEOF})); p.parsePrefixes(&Query{}) == nil {
			err = p.inVersion(versioned)
		}
	}
	if err != nil {
		if placed, ok := err.(*placedError); ok {
			placed.text = src
		}
		return nil, err
	}
	query, err = parseTokens(src, toks)
	if err == nil {
		markImpossibleJoins(query)
	}
	return query, err
}

func parseTokens(src string, toks []token) (*Query, error) {
	return readTokens(src, toks, nil)
}

// readTokens parses a query, and adds its expressions to a list if it gets one.
func readTokens(src string, toks []token, expressions *[]expressionRead) (*Query, error) {
	return readClauses(src, toks, expressions, nil)
}

func newParser(src string, toks []token) *parser {
	return &parser{toks: toks, src: src, commaPos: -1, wholeQuery: true, matches: map[int]matchRead{}, unbounded: map[int][]token{}, repeated: map[int]repeatedRelationship{}, deprecations: map[int]deprecatedUse{}, searches: map[int]searchRead{}, dynamicReads: map[int]dynamicRead{}, unmatchable: map[int]LabelExpr{}, variables: map[int]string{}, optionals: map[int]deprecatedUse{}, exhaustive: map[int][]string{}, swappedUses: map[int]swappedUse{}}
}

func readClauses(src string, toks []token, expressions *[]expressionRead, clauses map[*Clause]int) (*Query, error) {
	p := newParser(src, toks)
	p.expressions, p.clauseStarts = expressions, clauses
	return p.readStatement()
}

// readStatement reads the whole text of a parser.
func (p *parser) readStatement() (_ *Query, err error) {
	src, toks := p.src, p.toks
	defer func() {
		err = p.inVersion(err)
		placeIn(err, src)
	}()
	query, err := p.parseQuery()
	if err != nil {
		return nil, err
	}
	query.text, query.names, query.matches, query.deprecations = src, p.names, p.matches, p.deprecations
	query.optionals = p.optionals
	query.exhaustive = p.exhaustive
	query.unbounded, query.deprecatedByType, query.dynamicReads = p.unbounded, p.deprecatedByType, p.dynamicReads
	query.repeated, query.unmatchable = p.repeated, p.unmatchable
	query.deprecatedNames, query.onlyInCypher5 = checkNameCharacters(src, toks)
	if err := p.finishStatement(); err != nil {
		return nil, err
	}
	if p.wrongParameterMap != nil {
		return nil, p.wrongParameterMap
	}
	query.parameters, query.searches, query.selectsGraph = parameterNames(toks), p.searches, p.selectsGraph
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
			return errorAt(0, "42I15", []any{statements}, fmt.Sprintf("Expected exactly one statement per query but got: %d", statements))
		case !semicolon || p.at(tSemi):
			if semicolon {
				return p.wrongInput(append(p.statements(), "<EOF>")...)
			}
			return p.wrongInput("<EOF>")
		}
		// An error in a later statement is the more useful one to report.
		p.cypherVersion, p.wholeQuery = "", true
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
func (p *parser) next() token { t := p.toks[p.pos]; p.pos++; return t }
func (p *parser) atEOF() bool { return p.peek().kind == tEOF }
func (p *parser) at(k tokKind) bool {
	if k == tComma {
		p.commaPos = p.pos
	}
	return p.peek().kind == k
}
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
		return next.kind == tIdent || next.kind == tNumber || next.kind == tParam || next.kind == tLParen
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
		return token{}, p.wrongInput(what)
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
	return "", p.wrongInput(what)
}

// expectLabel reads the name of a label or of a relationship type.
func (p *parser) expectLabel() (string, error) {
	expected := "an identifier"
	switch {
	case p.insertMode:
	case p.labelsAt != 0:
		p.follow("'$'")
	default:
		p.follow("'$'", "'%'", "'('")
		expected = "a node label/relationship type name"
	}
	name, err := p.expectName(expected)
	if err == nil && !validTokenName(name) {
		return "", p.invalidLabel(name, p.pos-1)
	}
	return name, err
}

// expectVariable reads the name of a variable.
func (p *parser) expectVariable() (string, error) {
	expected := "an identifier"
	if p.cypherVersion == "25" {
		expected = "a variable name"
	}
	name, err := p.expectName(expected)
	if err != nil {
		return "", err
	}
	name = variableName(token{kind: tIdent, text: name})
	p.readVariable(name, p.toks[p.pos-1])
	return name, nil
}

// takeVariable reads a token that is known to be the name of a variable.
func (p *parser) takeVariable() string {
	t := p.next()
	name := variableName(t)
	p.readVariable(name, t)
	return name
}

// expectProperty reads the name of a property.
func (p *parser) expectProperty() (string, error) {
	name, err := p.expectName("an identifier")
	if err == nil && !validTokenName(name) {
		return "", invalidToken(name, PropertyToken, place{text: p.src, offset: p.toks[p.pos-1].start})
	}
	return name, err
}

// skipListComma moves past a comma in a list between brackets, which needs
// another item after it.
func (p *parser) skipListComma(expected string) error {
	p.pos++
	switch p.peek().kind {
	case tRParen, tRBrace, tRBracket:
		return p.wrongInput(expected)
	}
	return nil
}

func (p *parser) expectKw(kw string) error {
	t := p.peek()
	if t.kind != tKeyword || strings.ToLower(t.text) != kw {
		return p.wrongInput("'" + strings.ToUpper(kw) + "'")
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
	first, _ := t.val.(int)
	for i := range toks {
		toks[i].start += first
		toks[i].end += first
		toks[i].pos += first
	}
	toks[len(toks)-1] = token{kind: tRParen, text: ")", start: t.end - 1, end: t.end, pos: t.end}
	toks = append(toks, token{kind: tEOF, start: t.end, end: t.end, pos: t.end})
	inner := &parser{toks: toks, src: p.src, depth: p.depth, cypherVersion: p.cypherVersion, deprecations: p.deprecations, commaPos: -1, literals: p.literals}
	if p.expressions != nil {
		inner.expressions = &[]expressionRead{}
		defer func() {
			for _, read := range *inner.expressions {
				read.start, read.end = p.pos-1, p.pos
				*p.expressions = append(*p.expressions, read)
			}
		}()
	}
	e, err := inner.parseExpr()
	if err != nil {
		return nil, err
	}
	if _, err := inner.expect(tRParen, "')'"); err != nil {
		return nil, err
	}
	p.requiresCypher25 = p.requiresCypher25 || inner.requiresCypher25
	return e, p.checkConstantLabels(e, p.pos-1)
}

func (p *parser) parseQuery() (*Query, error) {
	start := tokenStart(p.peek())
	q := &Query{}
	groupedLeft := false
	if err := p.parsePrefixes(q); err != nil {
		return nil, err
	}
	if p.composed() {
		p.requiresCypher25, p.wholeQuery = true, false
		clauses, err := p.parseSubqueryBody("", nil, true)
		if err != nil {
			return nil, err
		}
		if union, ok := subqueryUnion(clauses); ok {
			clauses = unionOfTable(union.Query)
		}
		q.Clauses, q.RequiresCypher25 = clauses, true
		q.Source = strings.TrimSpace(p.src[start:p.peek().start])
		return q, nil
	}
	if p.at(tLBrace) {
		p.pos++
		p.requiresCypher25, p.wholeQuery = true, false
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
		wholeQuery := p.wholeQuery
		clauses, err := p.parseClauses()
		if err != nil {
			return nil, err
		}
		if len(clauses) == 0 && (p.atKw("union") || wholeQuery && p.at(tSemi)) {
			return nil, p.wrongClause(true, wholeQuery)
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
		unionAt := p.sourceOffset(p.pos)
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
				unionAt:          unionAt,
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
			q.unionAt = unionAt
			q.RequiresCypher25 = q.RequiresCypher25 || right.RequiresCypher25
		}
		// NEXT after a UNION applies to the combined table, not just the
		// recursively parsed right-hand branch. Hoist that continuation onto
		// the complete UNION node.
		if next := slices.IndexFunc(right.Clauses, isNext); next >= 0 {
			continuation := *right
			continuation.Clauses = right.Clauses[next+1:]
			q.NextQuery = &continuation
			right.Clauses = right.Clauses[:next:next]
			right.Union, right.UnionAll, right.NextQuery = nil, false, nil
		} else {
			q.NextQuery, right.NextQuery = right.NextQuery, nil
		}
	}
	if len(q.Clauses) == 0 && q.UnionLeft == nil && q.Union == nil && q.NextQuery == nil {
		if p.pos != 0 && !p.wholeQuery {
			return nil, p.wrongClause(true, false)
		}
		return nil, fmt.Errorf("cypher: empty statement")
	}
	return q, nil
}

// composed reports whether the query has a group that needs a table of its own:
// a group beside NEXT, or one with a UNION on the right side of another UNION.
func (p *parser) composed() bool {
	group, next, unionInGroup := false, false, false
	depth, right := 0, 0 // right is the depth of the group after a UNION
	startsQuery, afterUnion := true, false
	graph := 0 // the number of tokens since USE
	for i := p.pos; i < len(p.toks); i++ {
		token := p.toks[i]
		if token.kind == tLBrace && p.toks[i+1].kind == tDot { // a map projection
			startsQuery, graph = false, 0
		}
		if token.kind == tLBrace && graph > 1 {
			return true
		}
		if token.kind == tDot || token.kind == tIdent || token.kind == tKeyword {
			if graph > 0 {
				graph++
			}
		} else {
			graph = 0
		}
		starts, union := false, false
		switch token.kind {
		case tLBrace:
			depth++
			starts, group = startsQuery, group || startsQuery
			if startsQuery && afterUnion && right == 0 {
				right = depth
			}
		case tRBrace:
			if depth == right {
				right = 0
			}
			depth--
		case tKeyword:
			switch strings.ToLower(token.text) {
			case "next":
				starts, next = true, true
			case "union":
				starts, union = true, true
				unionInGroup = unionInGroup || right != 0
			case "all", "distinct":
				starts, union = startsQuery, afterUnion
			case "use":
				if startsQuery {
					graph = 1
				}
			}
		}
		if depth < 0 {
			break // the end of the group that has the query
		}
		startsQuery, afterUnion = starts, union
	}
	return group && next || unionInGroup
}

func tokenStart(t token) int {
	if t.kind == tEOF {
		return t.pos
	}
	return t.pos - len(t.text)
}

// parsePrefixes reads EXPLAIN, PROFILE and CYPHER with its version and options.
func (p *parser) parsePrefixes(q *Query) error {
	start := p.pos
	if err := p.parseExecutionMode(q); err != nil {
		return err
	}
	var names []string
	for p.atKw("cypher") {
		p.pos++
		given, err := p.parseQueryOptions(q)
		if err != nil {
			return err
		}
		names = append(names, given...)
		if err := p.parseExecutionMode(q); err != nil {
			return err
		}
	}
	if err := checkQueryOptions(q.Options, names, q.CypherVersion); err != nil {
		return err
	}
	if start == 0 && p.atEOF() {
		return errorAt(1, "42N45", nil, "Unexpected end of input: expected CYPHER, EXPLAIN, PROFILE or Query")
	}
	return nil
}

// parseQueryOptions reads the options after CYPHER and returns their names.
func (p *parser) parseQueryOptions(q *Query) (names []string, err error) {
	if p.at(tNumber) {
		version := p.next().text
		if version != "5" && version != "25" {
			return nil, unknownOptionValue(version, "cypher version", []string{"5", "25"})
		}
		if q.CypherVersion != "" && q.CypherVersion != version {
			return nil, conflictingOptionValues("cypher version")
		}
		q.CypherVersion, p.cypherVersion = version, version
	}
	if q.Options == nil {
		q.Options = map[string]string{}
	}
	for (p.at(tIdent) || p.at(tKeyword)) && !p.atKw("cypher") && p.peekN(1).kind == tEq {
		option := p.next()
		name := strings.ToLower(option.text)
		p.pos++
		if !p.at(tIdent) && !p.at(tKeyword) && !(p.at(tNumber) && (p.cypherVersion == "25" || name == "plannerversion")) {
			return nil, p.wrongInput("an identifier")
		}
		value := strings.ToLower(p.next().text)
		if earlier, given := q.Options[name]; given && earlier != value {
			return nil, conflictingOptionValues(name)
		}
		q.Options[name] = value
		names = append(names, name)
		p.noteDeprecatedOption(option, value)
		if name == multiPathSelectorsOption {
			p.allowMultiPathSelectors = value == "true"
		}
	}
	return names, nil
}

func (p *parser) atExecutionMode() bool {
	return p.atKw("explain") || p.atKw("profile")
}

func (p *parser) parseExecutionMode(q *Query) error {
	for p.atExecutionMode() {
		if p.atKw("explain") {
			q.Explain = true
		} else {
			q.Profile = true
		}
		if q.Explain && q.Profile && p.peekN(1).kind != tEOF {
			return conflictingOptionValues("execution mode")
		}
		p.plans = true
		p.pos++
	}
	return nil
}

func (p *parser) parseClauses() ([]Clause, error) {
	defer p.restoreDepth(p.depth)
	p.deepen()
	var out []Clause
	names := len(p.names)
	defer func() { p.setGraphOfNames(names, out) }()
	wholeQuery, inBranch := p.wholeQuery, p.inBranch
	p.wholeQuery, p.inBranch = false, false
	var starts []int
	for !p.atEOF() && !p.at(tSemi) && !p.atKw("union") && !p.at(tRParen) && !p.at(tRBrace) {
		if p.at(tLBrace) && len(out) != 0 && startsGroup(out[len(out)-1]) {
			return p.placeClauses(out, starts), nil // the caller parses the group
		}
		t := p.peek()
		if t.kind != tKeyword {
			return nil, p.wrongClause(len(out) == 0, wholeQuery)
		}
		if inBranch && len(out) != 0 && (p.atKw("when") || p.atKw("else") || p.atKw("next")) {
			break
		}
		if p.atKw("using") {
			afterMatch := false
			if len(out) != 0 {
				_, afterMatch = out[len(out)-1].(MatchClause)
			}
			if len(out) == 0 && wholeQuery && p.cypherVersion != "25" {
				return nil, p.periodicCommit()
			}
			if !afterMatch {
				return nil, p.wrongClause(len(out) == 0, wholeQuery)
			}
		}
		if p.atKw("else") {
			return nil, p.wrongClause(len(out) == 0, wholeQuery)
		}
		if p.atKw("where") {
			if err := p.checkWherePosition(out, wholeQuery); err != nil {
				return nil, err
			}
		}
		start := p.pos
		var c Clause
		var err error
		var page Clause // ORDER BY and others after the columns of a SHOW command
		if wholeQuery && onlyUse(out) && p.atSchemaCommand() {
			c, err = p.parseSchemaCommand()
		} else if p.atKw("terminate") || p.atKw("show") && (!wholeQuery || p.plans || !onlyUse(out) || p.followsUseSystem(out) || p.leadingShowCombines()) {
			c, page, err = p.parseShowClause()
		} else {
			c, err = p.parseOneClause()
		}
		if err != nil {
			return nil, err
		}
		if _, next := c.(NextClause); next {
			if !strings.EqualFold(p.cypherVersion, "5") {
				if len(out) == 0 || isNext(out[len(out)-1]) {
					p.pos = start
					return nil, p.wrongClause(true, wholeQuery && len(out) == 0)
				}
			}
		}
		if hint, isHint := c.(plannerHintClause); isHint {
			match := out[len(out)-1].(MatchClause)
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
				match.Where = where.Expr
				out[len(out)-1] = match
				continue
			}
		}
		if _, isWhere := c.(WhereClause); isWhere {
			if len(withoutUse(out)) == 1 && p.at(tEOF) {
				return nil, errorAt(p.sourceOffset(start), "42N71", nil, "Cannot use standalone call with WHERE (instead use: `CALL ... WITH * WHERE ... RETURN *`)")
			}
		}
		out = append(out, c)
		starts = append(starts, start)
		if page != nil {
			out = append(out, page)
			starts = append(starts, start)
		}
	}
	if len(out) != 0 && (inBranch || !wholeQuery && p.at(tRBrace) || wholeQuery && (p.plans || p.followsUseSystem(out) || isLoneTerminate(out))) {
		out, starts = p.completeLoneShow(out, starts)
	}
	setShownColumns(out)
	out = p.placeClauses(out, starts)

	if len(out) != 0 {
		if isNext(out[len(out)-1]) && !strings.EqualFold(p.cypherVersion, "5") {
			p.follow("'WHEN'")
			return nil, p.wrongClause(true, false)
		}
		p.followClause()
	}
	return out, nil
}

// placeClauses keeps the token at which each clause starts.
func (p *parser) placeClauses(clauses []Clause, starts []int) []Clause {
	if p.clauseStarts != nil {
		for i := range clauses {
			p.clauseStarts[&clauses[i]] = starts[i]
		}
	}
	return clauses
}

// checkWherePosition rejects a WHERE that belongs to none of the clauses
// before it. MATCH and WITH read their own WHERE, so only YIELD and the hints
// of a MATCH are left.
func (p *parser) checkWherePosition(before []Clause, wholeQuery bool) error {
	if len(before) == 0 {
		return p.wrongClause(true, wholeQuery)
	}
	switch last := before[len(before)-1].(type) {
	case CallClause:
		if len(last.Yields) != 0 {
			return nil
		}
	case MatchClause:
		if last.Where != nil {
			return p.wrongInput("an expression")
		}
		if len(last.PlannerHints) != 0 {
			return nil
		}
	case FilterClause:
		return p.wrongInput("an expression")
	}
	return p.wrongClause(false, false)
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
			}
			return c, nil
		}
		p.follow("'CALL'")
		if err := p.expectKw("match"); err != nil {
			return nil, err
		}
		return p.parseMatch(true)
	case p.atKw("match"):
		p.pos++
		return p.parseMatch(false)
	case p.atKw("create"):
		if p.atSchemaCommand() {
			p.pos += 2
			return nil, p.unexpected("a graph pattern")
		}
		if err := p.incompleteCommand(); err != nil {
			return nil, err
		}
		p.pos++
		first := p.pos
		patterns, written, err := p.parseWritten("CREATE", p.parsePatterns)
		if err != nil {
			return nil, err
		}
		foldWrittenLabels(patterns)
		p.follow("a graph pattern")
		return CreateClause{Patterns: patterns, references: p.referencesTo(first, patterns...), written: written}, nil
	case p.atKw("insert"):
		p.pos++
		if p.atEOF() {
			return nil, p.wrongInput("'('")
		}
		previousMode := p.insertMode
		p.insertMode = true
		patterns, written, err := p.parseWritten("INSERT", p.parsePatterns)
		p.insertMode = previousMode
		if err != nil {
			return nil, err
		}
		for _, pattern := range patterns {
			if pattern.PathVar != "" {
				return nil, errorAt(pattern.at, "42I54", []any{"Named patterns are", "remove the name"}, "Named patterns are not allowed in `INSERT`. Use `CREATE` instead or remove the name.")
			}
		}
		return CreateClause{Patterns: patterns, Insert: true, written: written}, nil
	case p.atKw("drop"):
		if err := p.incompleteCommand(); err != nil {
			return nil, err
		}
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
		first := strings.ToUpper(p.peek().text)
		if first == "ORDER" {
			first = "ORDER BY"
		}
		proj, err := p.parseStandaloneOrderPage()
		if err != nil {
			return nil, err
		}
		// A star projection is scope-preserving and reuses the same stable
		// ordering/pagination implementation as WITH * without requiring a
		// synthetic variable list in the AST.
		page := WithClause{Projection: proj}
		if p.cypherVersion == "25" {
			page.page = first
		}
		return page, nil
	case p.atKw("unwind"):
		p.pos++
		e, err := p.parseExpr()
		if err != nil {
			return nil, err
		}
		if err := p.expectKw("as"); err != nil {
			return nil, err
		}
		v, err := p.expectVariable()
		if err != nil {
			return nil, err
		}
		return UnwindClause{Expr: e, As: v, asAt: p.sourceOffset(p.pos - 1)}, nil
	case p.atKw("use"):
		p.pos++
		use, err := p.parseUse()
		if err != nil {
			return nil, err
		}
		return use, nil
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
		v, err := p.expectVariable()
		if err != nil {
			return nil, err
		}
		at := p.sourceOffset(p.pos - 1)
		if err := p.expectKw("in"); err != nil {
			return nil, err
		}
		e, err := p.parseExpr()
		if err != nil {
			return nil, err
		}
		return ForClause{Var: v, varAt: at, List: e}, nil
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
		word := p.next()
		p.requiresCypher25 = true
		next := NextClause{start: tokenStart(word), end: word.pos}
		if p.atKw("use") && !p.endsOperand(1) {
			p.pos++
			use, err := p.parseUse()
			if err != nil {
				return nil, err
			}
			next.use, next.end = use.Graph, tokenStart(p.peek())
		}
		return next, nil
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
		return nil, p.wrongClause(false, false)
	}
}

// parsePlannerHint parses a complete USING hint and retains its target on the
// preceding MATCH clause for validation and access-path selection.
func (p *parser) parsePlannerHint() (Clause, error) {
	hint := PlannerHint{at: p.sourceOffset(p.pos - 1)}
	typeAt := p.pos
	btree := p.atWord("btree") && p.cypherVersion != "25"
	if btree || p.atWord("range") || p.atWord("text") || p.atWord("point") {
		hint.IndexType = strings.ToUpper(p.next().text)
		if err := p.expectKw("index"); err != nil {
			return nil, err
		}
		hint.Kind = "INDEX"
	} else if p.atWord("expand") {
		return nil, &placedError{place: place{offset: int(hint.at) - 1}, status: "51N26", args: []any{"`USING EXPAND`", "Expand hints"},
			message: "`USING EXPAND` is not available in this implementation of Cypher due to lack of support for Expand hints."}
	} else if !p.atKw("index") && !p.atKw("scan") && !p.atKw("join") {
		return nil, p.wrongInput("'EXPAND'", "'INDEX'", "'POINT INDEX'", "'RANGE INDEX'", "'TEXT INDEX'", "'JOIN ON'", "'SCAN'")
	} else {
		hint.Kind = strings.ToUpper(p.peek().text)
		p.pos++
	}
	if hint.Kind == "JOIN" {
		if err := p.expectKw("on"); err != nil {
			return nil, err
		}
		for {
			variable, err := p.expectVariable()
			if err != nil {
				return nil, err
			}
			hint.JoinVars = append(hint.JoinVars, variable)
			hint.joinVarsAt = append(hint.joinVarsAt, p.sourceOffset(p.pos-1))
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
	if hint.Variable, err = p.expectVariable(); err != nil {
		return nil, err
	}
	if _, err := p.expect(tColon, "':'"); err != nil {
		return nil, err
	}
	hint.variableAt = p.sourceOffset(p.pos - 2)
	if hint.Token, err = p.expectLabel(); err != nil {
		return nil, err
	}
	if hint.Kind == "INDEX" {
		if _, err := p.expect(tLParen, "'('"); err != nil {
			return nil, err
		}
		for {
			property, err := p.expectProperty()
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
	if btree {
		return nil, p.removedSyntax(typeAt, "Index type BTREE is no longer supported for USING index hint. Use TEXT, RANGE or POINT instead.")
	}
	return plannerHintClause{Hint: hint}, nil
}

func (p *parser) parseConditional() (Clause, error) {
	p.requiresCypher25 = true
	conditional := ConditionalClause{}
	for p.atKw("when") {
		at := branchPlace{word: p.sourceOffset(p.pos)}
		p.pos++
		condition, err := p.parseExpr()
		if err != nil {
			return nil, err
		}
		if err := p.expectKw("then"); err != nil {
			return nil, err
		}
		at.query = p.sourceOffset(p.pos)
		branchQuery, err := p.parseConditionalBody()
		if err != nil {
			return nil, err
		}
		conditional.Branches = append(conditional.Branches, ConditionalBranch{Condition: condition, Query: branchQuery, at: at})
	}
	if p.atKw("else") {
		conditional.elseAt.word = p.sourceOffset(p.pos)
		p.pos++
		if p.atKw("then") {
			p.pos++
		}
		conditional.elseAt.query = p.sourceOffset(p.pos)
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
		clauses, err := p.parseGroup()
		if err != nil {
			return nil, err
		}
		return &Query{Clauses: clauses, RequiresCypher25: true}, nil
	}
	if p.atKw("when") { // Neo4j needs braces here
		clause, err := p.parseConditional()
		if err != nil {
			return nil, err
		}
		return &Query{Clauses: []Clause{clause}, RequiresCypher25: true}, nil
	}
	p.inBranch = true
	start := tokenStart(p.peek())
	clauses, err := p.parseClauses()
	if err != nil {
		return nil, err
	}
	if len(clauses) == 0 {
		return nil, p.wrongClause(true, false)
	}
	source := strings.TrimSpace(p.src[start:tokenStart(p.peek())])
	return &Query{Clauses: onOwnGraph(clauses, source, false), RequiresCypher25: p.requiresCypher25}, nil
}

// takeMatchMode moves past a match mode, such as REPEATABLE ELEMENTS or
// REPEATABLE ELEMENT BINDINGS.
func (p *parser) takeMatchMode(element string) error {
	p.pos++
	if p.takeWords(element + "s") {
		return nil
	}
	if !p.takeWords(element) {
		word := strings.ToUpper(element)
		return p.wrongInput("a graph pattern", "'"+word+"'", "'"+word+"S'")
	}
	if p.peekN(1).kind != tEq { // else it is the name of a path
		p.takeWords("bindings")
	}
	return nil
}

func (p *parser) parseMatch(optional bool) (Clause, error) {
	c := MatchClause{Optional: optional}
	var err error
	if p.atKw("repeatable") && !p.endsOperand(1) {
		err = p.takeMatchMode("element")
		c.RepeatableElements = true
	} else if p.atKw("different") && !p.endsOperand(1) {
		err = p.takeMatchMode("relationship")
	}
	if err != nil {
		return nil, err
	}
	previousSelected := p.selectedPath
	p.selectedPath = 0
	start := p.pos
	p.follow("'DIFFERENT'", "'REPEATABLE'")
	c.Patterns, err = p.parsePatterns()
	selected := p.selectedPath
	p.selectedPath = previousSelected
	if err != nil {
		return nil, err
	}
	if selected != 0 && len(c.Patterns) > 1 && !p.allowMultiPathSelectors && !c.RepeatableElements {
		const several = "Multiple path patterns cannot be used in the same clause in combination with a selective path selector."
		const advice = " You may want to use multiple MATCH clauses, or you might want to consider using the REPEATABLE ELEMENTS match mode."
		return nil, &versionedError{
			errorAt(selected, "42I45", []any{several + advice}, several),
			errorAt(selected, "42I45", []any{several + advice}, several+advice),
		}
	}
	if c.RepeatableElements {
		for _, pattern := range c.Patterns {
			if pattern.PathMode == "ACYCLIC" {
				return nil, errorAt(pattern.modeAt, "42N60", []any{"ACYCLIC"}, "REPEATABLE ELEMENTS with ACYCLIC path mode is not supported.")
			}
		}
	}
	p.readMatch(start, c.Patterns)
	if !c.RepeatableElements {
		p.readRepeatedRelationships(start, c.Patterns...)
	}
	p.follow("a graph pattern", "'USING'", "'WHERE'")
	if p.cypherVersion == "25" {
		p.follow("'SEARCH'")
	}
	for p.atKw("search") || p.atKw("where") {
		switch {
		case p.atKw("search"):
			if c.Search != nil {
				p.follow("'WHERE'")
				if c.Search.ScoreAlias == "" {
					p.follow("'SCORE AS'")
				}
				return nil, p.wrongClause(false, false)
			}
			at := p.pos
			p.pos++
			search, searchErr := p.parseSearch()
			if searchErr != nil {
				return nil, searchErr
			}
			c.Search = &search
			if p.searches != nil {
				entity, _ := searchPatternBindingKind(c.Patterns, search.Binding)
				p.searches[at] = searchRead{&search, entity}
			}
		case p.atKw("where"):
			if c.Where != nil {
				return nil, p.wrongInput("an expression")
			}
			p.pos++
			c.Where, err = p.parseWhereOfShortestPath(c.Patterns)
			if err != nil {
				return nil, err
			}
			if p.cypherVersion == "25" && c.Search == nil && !p.atKw("where") {
				p.follow("'SEARCH'")
			}
		}
	}
	c.Patterns, c.Where = p.resolvePatternReferences(c.Patterns, c.Where)
	p.readDynamicProperties(start, c.Patterns, c.Where)
	return c, nil
}

func (p *parser) parseMerge() (Clause, error) {
	first := p.pos
	patterns, written, err := p.parseWritten("MERGE", func() ([]Pattern, error) {
		pattern, err := p.parsePattern()
		return []Pattern{pattern}, err
	})
	if err != nil {
		return nil, err
	}
	foldWrittenLabels(patterns)
	pat := patterns[0]
	p.follow("a graph pattern")
	c := MergeClause{Pattern: pat, references: p.referencesTo(first, pat), written: written}
	p.follow("'ON'")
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
			return nil, p.wrongInput("'CREATE'", "'MATCH'")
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
	items := updatedItems{keyword: p.pos - 1}
	var out []SetItem
	for {
		first := p.pos
		if p.cypherVersion == "25" {
			p.follow("a variable name")
		}
		item, err := p.parseSetItem()
		if err != nil {
			return nil, err
		}
		out = append(out, item)
		items.read(p, first)
		if p.at(tComma) {
			p.pos++
			continue
		}
		return out, items.wrongLabels(p, "SET")
	}
}

func (p *parser) parseSetItem() (SetItem, error) {
	if !p.updatesVariable() {
		target, key, dynamicKey, err := p.parseUpdatedProperty("SET")
		if err != nil {
			return SetItem{}, err
		}
		p.followProperty(dynamicKey)
		if _, err := p.expect(tEq, "'='"); err != nil {
			return SetItem{}, err
		}
		value, err := p.parseExpr()
		return SetItem{Kind: SetProp, Target: target, Key: key, DynamicKey: dynamicKey, Value: value}, err
	}
	target := VarExpr{Name: p.takeVariable()}
	p.readExpression(p.pos-1, p.pos-1, target)
	switch {
	case p.at(tPlus): // +=
		p.pos += 2
		value, at, err := p.parseSetValue()
		return SetItem{Kind: SetMergeProps, Target: target, Value: value, valueAt: at}, err
	case p.at(tEq):
		p.pos++
		value, at, err := p.parseSetValue()
		return SetItem{Kind: SetAllProps, Target: target, Value: value, valueAt: at}, err
	default:
		labels, dynamic, err := p.parseLabelItem()
		return SetItem{Kind: SetAddLabels, Target: target, Labels: labels, DynamicLabels: dynamic}, err
	}
}

// parseSetValue parses the map that SET takes, and gives the offset of a
// variable. A node or a relationship as a map is deprecated.
func (p *parser) parseSetValue() (value Expr, variableAt int, err error) {
	first := p.pos
	if value, err = p.parseExpr(); err != nil {
		return nil, 0, err
	}
	if _, ok := value.(VarExpr); !ok || p.deprecations == nil {
		return value, 0, nil
	}
	for p.toks[first].kind == tLParen {
		first++
	}
	p.deprecatedByType = true
	return value, p.toks[first].start, nil
}

// updatesVariable reports whether SET or REMOVE changes a variable itself,
// n = {}, n += {} or n:Label, and not one property of an expression.
func (p *parser) updatesVariable() bool {
	if !p.atName(0) {
		return false
	}
	switch next := p.peekN(1); next.kind {
	case tEq, tColon:
		return true
	case tPlus:
		return p.peekN(2).kind == tEq
	default:
		return next.kind == tKeyword && strings.EqualFold(next.text, "is")
	}
}

// parseUpdatedProperty parses the property that SET or REMOVE changes: names
// after an expression, as in n.a and (n).a.b, or one computed name, as in n['a'].
func (p *parser) parseUpdatedProperty(clause string) (target Expr, key string, dynamicKey Expr, err error) {
	start := p.pos
	if (p.peekN(1).kind == tDot || p.peekN(1).kind == tLBracket) && p.atName(0) && !p.atWord("null") {
		target = VarExpr{Name: p.takeVariable()} // also a name such as case
		p.readExpression(p.pos-1, p.pos-1, target)
	} else if target, err = p.parsePrimary(); err != nil {
		return nil, "", nil, err
	}
	switch {
	case p.at(tLBracket):
		p.pos++
		if dynamicKey, err = p.parseExpr(); err == nil {
			_, err = p.expect(tRBracket, "']'")
		}
		return target, "", dynamicKey, err
	case !p.at(tDot):
		return nil, "", nil, p.wrongUpdateTarget(clause, start)
	}
	for {
		at := start
		if p.cypherVersion == "25" {
			at = p.pos
		}
		p.pos++ // .
		if p.cypherVersion != "25" {
			p.follow("an expression")
		}
		if key, err = p.expectProperty(); err != nil || !p.at(tDot) {
			return target, key, nil, err
		}
		target = p.readExpression(start, at, PropExpr{Target: target, Key: key})
	}
}

func (p *parser) parseRemoveItems() ([]RemoveItem, error) {
	items := updatedItems{keyword: p.pos - 1}
	var out []RemoveItem
	for {
		first := p.pos
		if p.cypherVersion == "25" {
			p.follow("a variable name")
		}
		item, err := p.parseRemoveItem()
		if err != nil {
			return nil, err
		}
		out = append(out, item)
		items.read(p, first)
		if p.at(tComma) {
			p.pos++
			continue
		}
		return out, items.wrongLabels(p, "REMOVE")
	}
}

func (p *parser) parseRemoveItem() (RemoveItem, error) {
	if !p.updatesVariable() {
		target, key, dynamicKey, err := p.parseUpdatedProperty("REMOVE")
		p.followProperty(dynamicKey)
		return RemoveItem{RemoveProp: true, Target: target, Key: key, DynamicKey: dynamicKey}, err
	}
	target := VarExpr{Name: p.takeVariable()}
	p.readExpression(p.pos-1, p.pos-1, target)
	if !p.at(tColon) && !p.atKw("is") {
		return RemoveItem{}, p.wrongUpdateTarget("REMOVE", p.pos-1)
	}
	labels, dynamic, err := p.parseLabelItem()
	return RemoveItem{Target: target, Labels: labels, DynamicLabels: dynamic}, err
}

// parseLabelItem parses the labels after the variable in SET and REMOVE: one
// label after IS, or a list of labels that each have a ':'.
func (p *parser) parseLabelItem() (labels []string, dynamic []Expr, err error) {
	list := !p.atKw("is")
	p.labelsAt = p.pos // SET and REMOVE place an invalid name at the variable
	defer func() { p.labelsAt = 0 }()
	first := p.pos + 1
	for {
		p.pos++ // ':' or IS
		if p.at(tDynamic) {
			expression, err := p.parseDynamicExpr()
			if err != nil {
				return nil, nil, err
			}
			dynamic = append(dynamic, expression)
		} else {
			label, err := p.expectLabel()
			if err != nil {
				return nil, nil, err
			}
			labels = append(labels, label)
		}
		p.follow("':'")
		if !p.at(tColon) {
			if !list && len(labels)+len(dynamic) > 1 {
				p.labelsOfIs = first
			}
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
	v, err := p.expectVariable()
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
	if len(updates) == 0 {
		return nil, p.wrongInput(p.clauses()...)
	}
	if _, err := p.expect(tRParen, "')'"); err != nil {
		return nil, err
	}
	return ForeachClause{Var: v, List: list, Updates: updates}, nil
}

// parseProjection parses RETURN/WITH body: items, ORDER BY, SKIP, LIMIT.
// For RETURN, WHERE is not allowed here.
func (p *parser) parseProjection(with bool) (Projection, error) {
	first := p.pos
	proj := Projection{at: p.sourceOffset(p.pos - 1)}
	if p.atKw("distinct") && !p.endsOperand(1) {
		p.pos++
		proj.Distinct = true
	} else if p.atKw("all") && !p.isPredicateAllCall() && !p.endsOperand(1) && (p.cypherVersion == "25" || p.peekN(1).kind != tLParen) {
		// ALL is the explicit Cypher 25 set quantifier. Keep all(...) as the
		// legacy predicate function when its argument starts with `x IN ...`.
		p.pos++
		p.requiresCypher25 = true
	}
	if p.at(tStar) {
		p.pos++
		proj.Star = true
	}
	if !proj.Star && !proj.Distinct {
		p.follow("'*'", "'DISTINCT'")
		if p.cypherVersion == "25" {
			p.follow("'ALL'")
		}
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
			p.follow("'AS'")
			item := ReturnItem{Expr: e, Text: p.src[p.toks[first].start:p.toks[p.pos-1].end], at: p.sourceOffset(first)}
			item.aliasAt = item.at
			if p.atKw("as") {
				p.pos++
				a, err := p.expectVariable()
				if err != nil {
					return proj, err
				}
				item.Alias, item.aliasAt = a, p.sourceOffset(p.pos-1)
			}
			if p.cypherVersion == "25" {
				p.follow("'GROUP BY'")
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
		at := p.sourceOffset(p.pos)
		e, err := p.parseRowCount()
		if err != nil {
			return proj, err
		}
		proj.Skip, proj.skipAt = e, at
	}
	if p.atKw("limit") {
		p.pos++
		at := p.sourceOffset(p.pos)
		e, err := p.parseRowCount()
		if err != nil {
			return proj, err
		}
		proj.Limit, proj.limitAt = e, at
	}
	// After WITH, another ORDER BY, SKIP or LIMIT is a clause of its own.
	if !with && (p.atKw("order") || p.atKw("skip") || p.atKw("offset") || p.atKw("limit")) {
		at := p.sourceOffset(first - 1)
		return proj, &versionedError{
			errorAt(at, "42I38", []any{"RETURN"}, "RETURN can only be used at the end of the query."),
			errorAt(at, "42I63", []any{"RETURN"}, "42I63: `ORDER BY`, `SKIP` and `LIMIT` can only be used in this order in `RETURN`."),
		}
	}
	return proj, nil
}

func (p *parser) isPredicateAllCall() bool {
	return p.atKw("all") && p.atPredicateCall() && (p.cypherVersion != "25" || !p.closedWithoutWhere())
}

// atPredicateCall says that a call such as any(x IN list WHERE x) begins here.
func (p *parser) atPredicateCall() bool {
	return p.peekN(1).kind == tLParen && (p.peekN(2).kind == tIdent || p.peekN(2).kind == tKeyword) &&
		strings.EqualFold(p.peekN(3).text, "in")
}

// closedWithoutWhere says that the parentheses after the next word have
// neither WHERE nor "|", so that they can only hold an expression.
func (p *parser) closedWithoutWhere() bool {
	depth := 0
	for i := p.pos + 1; i < len(p.toks); i++ {
		switch t := p.toks[i]; {
		case t.kind == tLParen || t.kind == tLBracket || t.kind == tLBrace:
			depth++
		case t.kind == tRParen || t.kind == tRBracket || t.kind == tRBrace:
			if depth--; depth == 0 {
				return true
			}
		case depth == 1 && (t.kind == tPipe || t.kind == tKeyword && strings.EqualFold(t.text, "where")):
			return false
		}
	}
	return false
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
		at := p.sourceOffset(p.pos)
		expression, err := p.parseRowCount()
		if err != nil {
			return proj, err
		}
		proj.Skip, proj.skipAt = expression, at
	}
	if p.atKw("limit") {
		p.pos++
		at := p.sourceOffset(p.pos)
		expression, err := p.parseRowCount()
		if err != nil {
			return proj, err
		}
		proj.Limit, proj.limitAt = expression, at
	}
	if proj.Order == nil && proj.Skip == nil && proj.Limit == nil {
		return proj, fmt.Errorf("cypher: expected ORDER BY, OFFSET, SKIP, or LIMIT")
	}
	return proj, nil
}

func (p *parser) parseLetItems() ([]ReturnItem, error) {
	var items []ReturnItem
	for {
		name, err := p.expectVariable()
		if err != nil {
			return nil, err
		}
		at := p.sourceOffset(p.pos - 1)
		if _, err := p.expect(tEq, "'='"); err != nil {
			return nil, err
		}
		e, err := p.parseExpr()
		if err != nil {
			return nil, err
		}
		items = append(items, ReturnItem{Expr: e, Alias: name, aliasAt: at})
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
	if !c.WithHeaders {
		p.follow("'WITH HEADERS'")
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
		c.terminatorAt = p.sourceOffset(p.pos)
		c.FieldTerminator, err = p.parseExpr()
		if err != nil {
			return nil, err
		}
	}
	if err := p.expectKw("as"); err != nil {
		return nil, err
	}
	c.As, err = p.expectVariable()
	if err != nil {
		return nil, err
	}
	c.asAt = p.sourceOffset(p.pos - 1)
	if c.FieldTerminator == nil {
		p.follow("'FIELDTERMINATOR'")
	}
	if c.FieldTerminator == nil && p.atKw("fieldterminator") {
		p.pos++
		c.terminatorAt = p.sourceOffset(p.pos)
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
		} else {
			p.follow("'ASC'", "'ASCENDING'", "'DESC'", "'DESCENDING'")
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
