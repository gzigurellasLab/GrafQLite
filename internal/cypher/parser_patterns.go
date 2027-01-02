package cypher

import (
	"fmt"
	"math"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
)

func (p *parser) parseSearch() (SearchClause, error) {
	var c SearchClause
	p.requiresCypher25 = true
	var err error
	c.bindingAt = p.sourceOffset(p.pos)
	c.Binding, err = p.expectVariable()
	if err != nil {
		return c, err
	}
	if err := p.expectKw("in"); err != nil {
		return c, err
	}
	if _, err := p.expect(tLParen, "'('"); err != nil {
		return c, err
	}
	if !p.wordAt(0, "vector") && !p.wordAt(0, "fulltext") {
		return c, p.wrongInput("'FULLTEXT INDEX'", "'VECTOR INDEX'")
	}
	c.Kind = strings.ToUpper(p.next().text)
	if err := p.expectKw("index"); err != nil {
		return c, err
	}
	if p.at(tParam) {
		if c.Kind == "VECTOR" {
			return c, errorAt(p.sourceOffset(p.pos), "42I04", []any{"Parameter", "VECTOR INDEX"}, "Parameter cannot be used in a VECTOR INDEX clause.")
		}
		c.IndexNameParam = p.next().text
	} else {
		c.nameAt = p.sourceOffset(p.pos)
		c.IndexName, err = p.expectName("an identifier")
		if err != nil {
			return c, err
		}
		p.deprecatedByType = true
	}
	if err := p.expectKw("for"); err != nil {
		return c, err
	}
	c.Query, err = p.parseExpr()
	if err != nil {
		return c, err
	}
	if c.Kind == "FULLTEXT" && p.atKw("with") {
		p.pos++
		if !p.wordAt(0, "analyzer") {
			return c, p.wrongInput("'ANALYZER'")
		}
		p.pos++
		c.Analyzer, err = p.parseExpr()
		if err != nil {
			return c, err
		}
	}
	if p.atKw("where") {
		if c.Kind != "VECTOR" {
			return c, p.notInSearch("WHERE", "FULLTEXT INDEX")
		}
		p.pos++
		c.Where, err = p.parseExpr()
		if err != nil {
			return c, err
		}
		c.Where = comparePropertiesOf(c.Binding, c.Where)
	}
	if p.atKw("skip") || p.atKw("offset") {
		if c.Kind != "FULLTEXT" {
			return c, p.notInSearch("SKIP", "VECTOR INDEX")
		}
		p.pos++
		c.skipAt = p.sourceOffset(p.pos)
		c.Skip, err = p.parseRowCount()
		if err != nil {
			return c, err
		}
	}
	if err := p.expectKw("limit"); err != nil {
		return c, err
	}
	c.limitAt = p.sourceOffset(p.pos)
	c.Limit, err = p.parseRowCount()
	if err != nil {
		return c, err
	}
	if _, err := p.expect(tRParen, "')'"); err != nil {
		return c, err
	}
	if (p.at(tIdent) || p.at(tKeyword)) && strings.EqualFold(p.peek().text, "score") {
		p.pos++
		if err := p.expectKw("as"); err != nil {
			return c, err
		}
		c.scoreAt = p.sourceOffset(p.pos)
		c.ScoreAlias, err = p.expectVariable()
		if err != nil {
			return c, err
		}
	}
	return c, nil
}

func (p *parser) notInSearch(word, index string) error {
	return errorAt(p.sourceOffset(p.pos), "42N14", []any{word, index}, word+" cannot be used together with "+index+".")
}

func (p *parser) parsePatterns() ([]Pattern, error) {
	var out []Pattern
	for {
		pat, err := p.parsePattern()
		if err != nil {
			return nil, err
		}
		out = append(out, pat)
		if p.at(tComma) {
			p.pos++
			continue
		}
		return out, nil
	}
}

func (p *parser) parsePattern() (Pattern, error) {
	defer p.restoreDepth(p.depth)
	p.deepen()
	var pat Pattern
	first := p.pos
	pat.at = p.sourceOffset(first)
	// Optional path assignment: var = pattern
	if p.atName(0) && p.peekN(1).kind == tEq {
		pat.PathVar = p.takeVariable()
		p.pos++
	}
	if function, ok := p.atShortestPathName(); ok {
		start := p.pos
		p.pos++
		if !p.at(tLParen) {
			return Pattern{}, p.wrongInput("'('")
		}
		p.pos++
		if !p.at(tLParen) {
			return Pattern{}, p.wrongInput("'('")
		}
		inner, err := p.parsePattern()
		if err != nil {
			return Pattern{}, err
		}
		if !p.at(tRParen) {
			return Pattern{}, p.wrongInput("'('", "')'", "'-'", "'<'")
		}
		p.pos++
		p.readShortestPath(start, inner)
		p.written.wrongForm(p, start, function+"(...)")
		inner.PathVar, inner.functionAt = pat.PathVar, p.sourceOffset(start)
		return p.legacyShortestPath(function, start, inner)
	}
	if p.atKw("any") || p.atKw("shortest") || p.atKw("all") {
		if err := p.parsePathSelector(&pat); err != nil {
			return pat, err
		}
		p.written.wrongSelector(p, first, pat)
		if p.selectedPath == 0 {
			p.selectedPath = p.sourceOffset(p.pos)
		}
		if function, ok := p.atShortestPath(); ok {
			return pat, errorAt(p.sourceOffset(p.pos), "42I39", []any{function}, "Mixing shortestPath/allShortestPaths with path selectors (e.g. `ANY SHORTEST`), "+
				"explicit match modes (e.g. `DIFFERENT RELATIONSHIPS`) or explicit path modes (e.g. `ACYCLIC`) is not allowed.")
		}
	}
	if p.atKw("acyclic") || p.atKw("trail") || p.atKw("walk") {
		pat.modeAt = p.sourceOffset(p.pos)
		pat.PathMode = strings.ToUpper(p.next().text)
		_ = p.takeWords("path") || p.takeWords("paths")
	}
	// A selective path search may wrap a subpath declaration and a predicate,
	// e.g. SHORTEST 1 (p = (a)-[:R]->+(b) WHERE length(p) > 3). The predicate
	// is a pre-filter: it participates in candidate generation before path
	// selection, unlike the graph-pattern WHERE clause parsed by parseMatch.
	if pat.PathSelector != "" && p.at(tLParen) && (p.peekN(1).kind == tIdent || p.peekN(1).kind == tKeyword) && p.peekN(2).kind == tEq {
		p.pos++
		subpathVar := p.takeVariable()
		p.pos++ // '='
		inner, err := p.parsePattern()
		if err != nil {
			return Pattern{}, err
		}
		var where Expr
		if p.atKw("where") {
			p.pos++
			where, err = p.parseExpr()
			if err != nil {
				return Pattern{}, err
			}
		}
		if _, err := p.expect(tRParen, "')'"); err != nil {
			return Pattern{}, err
		}
		inner.PathVar = pat.PathVar
		inner.PathMode = pat.PathMode
		inner.PathSelector = pat.PathSelector
		inner.PathSelectorCount = pat.PathSelectorCount
		inner.PathSelectorCountExpr = pat.PathSelectorCountExpr
		inner.SubpathVar = subpathVar
		inner.Where = where
		return p.parseFollowingQuantifiedPathPatterns(inner)
	}
	at, nodeAt := pat.at, p.sourceOffset(p.pos)
	pat.nodeAt = nodeAt
	if p.at(tLParen) && p.peekN(1).kind == tLParen {
		start := p.pos
		quantified, err := p.parseQuantifiedPattern(pat.PathVar)
		quantified.PathMode = pat.PathMode
		quantified.PathSelector = pat.PathSelector
		quantified.PathSelectorCount = pat.PathSelectorCount
		quantified.PathSelectorCountExpr = pat.PathSelectorCountExpr
		if err != nil {
			return quantified, err
		}
		pat, err = p.parseFollowingQuantifiedPathPatterns(quantified)
		pat.at, pat.nodeAt = at, nodeAt
		if err == nil && !hasOneNode(pat) {
			pat.mayBeEmpty = errorAt(p.sourceOffset(start), "42N64", nil,
				"A top-level path pattern in a `MATCH` clause must be written such that it always evaluates to at least one node pattern.\n"+
					"In this case, `"+emptyPatternText(p.src, p.toks[start:p.pos])+"` would result in an empty pattern.")
		}
		return pat, err
	}
	if !p.at(tLParen) {
		if pat.PathVar != "" {
			return pat, p.wrongInput("'('", "'allShortestPaths'", "'shortestPath'")
		}
		if p.atName(0) && p.peekN(1).kind == tEOF {
			p.pos++ // it could be the name of a path
		}
		return pat, p.wrongInput("a graph pattern")
	}
	node, err := p.parseNodePattern()
	if err != nil {
		return pat, err
	}
	pat.Elements = append(pat.Elements, node)
	for {
		if !p.at(tMinus) && !p.at(tArrowL) {
			// Cypher permits a quantified path pattern to continue directly
			// from a preceding node pattern, e.g. (s) (()-[:R]->(n)){2}.
			if p.at(tLParen) && p.peekN(1).kind == tLParen {
				quantified, err := p.parseQuantifiedPattern("")
				if err != nil {
					return pat, err
				}
				prefix := pat.asPart()
				quantified.Prefix = &prefix
				quantified.PathVar = pat.PathVar
				quantified.PathMode = pat.PathMode
				quantified.PathSelector = pat.PathSelector
				quantified.PathSelectorCount = pat.PathSelectorCount
				quantified.PathSelectorCountExpr = pat.PathSelectorCountExpr
				return p.parseFollowingQuantifiedPathPatterns(quantified)
			}
			if p.at(tArrowR) { // (a)->(b)
				return pat, p.unexpectedAt(p.peek().start+1, ">", p.relationshipStart())
			}
			return pat, nil
		}
		rel, err := p.parseRelPattern()
		if err != nil {
			return pat, err
		}
		pat.Elements = append(pat.Elements, rel)
		node, err := p.parseNodePattern()
		if err != nil {
			return pat, err
		}
		pat.Elements = append(pat.Elements, node)
	}
}

// atShortestPath returns the name of the function that wraps the next pattern.
func (p *parser) atShortestPath() (string, bool) {
	if p.peekN(1).kind != tLParen || p.peekN(2).kind != tLParen {
		return "", false
	}
	return p.atShortestPathName()
}

func (p *parser) atShortestPathName() (string, bool) {
	if !p.at(tIdent) && !p.at(tKeyword) || p.peek().quoted {
		return "", false
	}
	switch strings.ToLower(p.peek().text) {
	case "shortestpath":
		return "shortestPath", true
	case "allshortestpaths":
		return "allShortestPaths", true
	default:
		return "", false
	}
}

// parsePathSelector parses the selectors of both languages. Cypher 5 has them
// too, but without path modes, parameter counts, or a bare SHORTEST.
func (p *parser) parsePathSelector(pattern *Pattern) error {
	bareShortest := false
	switch {
	case p.atKw("any"):
		p.pos++
		if p.atKw("shortest") {
			p.pos++
			pattern.PathSelector = "ANY_SHORTEST"
			pattern.PathSelectorCount = 1
		} else {
			if p.at(tParam) {
				pattern.PathSelector = "ANY"
				if err := p.parsePathCount(pattern); err != nil {
					return err
				}
			} else if p.at(tNumber) {
				if err := p.checkNumber("an integer value"); err != nil {
					return err
				}
				pattern.PathSelector = "ANY"
				count, ok := p.peek().val.(int64)
				if !ok || count < 1 {
					return p.wrongPathCount(count, ok, false)
				}
				pattern.PathSelectorCount = int(count)
				p.pos++
			} else {
				// In Cypher, ANY without an explicit count is the reachability
				// selector and returns one shortest path per endpoint pair.
				pattern.PathSelector = "ANY_SHORTEST"
				pattern.PathSelectorCount = 1
			}
		}
	case p.atKw("all"):
		p.pos++
		pattern.PathSelector = "ALL"
		if p.atKw("shortest") {
			p.pos++
			pattern.PathSelector = "ALL_SHORTEST"
		}
		pattern.PathSelectorCount = 1
	case p.atKw("shortest"):
		p.pos++
		pattern.PathSelector = "SHORTEST"
		pattern.PathSelectorCount = 1
		bareShortest = !p.at(tNumber)
		if p.at(tParam) {
			if err := p.parsePathCount(pattern); err != nil {
				return err
			}
		} else if p.at(tNumber) {
			if err := p.checkNumber("an integer value"); err != nil {
				return err
			}
			count, ok := p.peek().val.(int64)
			if !ok || count < 1 {
				return p.wrongPathCount(count, ok, p.wordAt(1, "group") || p.wordAt(1, "groups"))
			}
			pattern.PathSelectorCount = int(count)
			p.pos++
		}
	}
	if p.atKw("acyclic") || p.atKw("trail") || p.atKw("walk") {
		p.requiresCypher25 = true
		pattern.modeAt = p.sourceOffset(p.pos)
		pattern.PathMode = strings.ToUpper(p.next().text)
	}
	_ = p.takeWords("path") || p.takeWords("paths")
	if pattern.PathSelector == "SHORTEST" && (p.at(tIdent) || p.at(tKeyword)) && (strings.EqualFold(p.peek().text, "group") || strings.EqualFold(p.peek().text, "groups")) {
		p.pos++
		pattern.PathSelector = "SHORTEST_GROUPS"
	}
	if bareShortest && pattern.PathSelector == "SHORTEST" {
		p.requiresCypher25 = true
	}
	return nil
}

// parsePathCount parses a count of paths that starts with a parameter.
func (p *parser) parsePathCount(pattern *Pattern) (err error) {
	p.requiresCypher25 = true
	pattern.PathSelectorCount = 1
	pattern.PathSelectorCountExpr, err = p.parseExpr()
	return err
}

// pathCount reads the value of a count of paths.
func pathCount(value any) (int, error) {
	count, isInteger := value.(int64)
	if !isInteger {
		text := ValueText(value)
		if end := strings.IndexAny(text, "({"); end > 0 {
			text = text[:end]
		}
		return 0, wrongValueType(value, "INTEGER", "Expected Integer but got %s", text)
	}
	if count < 1 {
		return 0, &IndexError{invalidArgumentsCode, fmt.Sprintf("Count requires positive integer argument, got `%d`", count),
			gqlstatus.New("22003", count).Because("22N02", "count", count)}
	}
	return int(min(count, math.MaxInt)), nil
}

// wrongPathCount is the error for the next token, a number after ANY or SHORTEST.
func (p *parser) wrongPathCount(count int64, isInteger, groups bool) error {
	if !isInteger {
		return p.wrongInput("a graph pattern")
	}
	of := "path"
	if groups {
		of = "group"
	}
	return errorAt(p.sourceOffset(p.pos), "42N31", []any{of + " count", "INTEGER", 1, int64(math.MaxInt64), count}, "The "+of+" count needs to be greater than 0.")
}

// parseFollowingQuantifiedPathPatterns parses adjacent quantified path
// patterns as one path expression. Prefix is recursive, so retaining the
// previous phrase there preserves each repetition's independent bounds and
// group-variable scope for matching and semantic analysis.
func (p *parser) parseFollowingQuantifiedPathPatterns(pattern Pattern) (Pattern, error) {
	pathVar, pathMode := pattern.PathVar, pattern.PathMode
	pathSelector, pathSelectorCount := pattern.PathSelector, pattern.PathSelectorCount
	pathSelectorCountExpr := pattern.PathSelectorCountExpr
	for {
		if p.at(tLParen) && p.peekN(1).kind == tLParen {
			next, err := p.parseQuantifiedPattern("")
			if err != nil {
				return Pattern{}, err
			}
			prefix := pattern.asPart()
			next.Prefix = &prefix
			next.PathVar = pathVar
			next.PathMode = pathMode
			next.PathSelector = pathSelector
			next.PathSelectorCount = pathSelectorCount
			next.PathSelectorCountExpr = pathSelectorCountExpr
			pattern = next
			continue
		}
		if !p.at(tLParen) {
			break
		}
		// A simple node/path phrase may follow a quantified phrase. Store it
		// as the suffix elements with the existing phrase as its recursive
		// prefix; matching merges the adjacent boundary-node patterns.
		node, err := p.parseNodePattern()
		if err != nil {
			return Pattern{}, err
		}
		suffix := Pattern{Elements: []PatternElem{node}}
		for p.at(tMinus) || p.at(tArrowL) {
			relationship, err := p.parseRelPattern()
			if err != nil {
				return Pattern{}, err
			}
			nextNode, err := p.parseNodePattern()
			if err != nil {
				return Pattern{}, err
			}
			suffix.Elements = append(suffix.Elements, relationship, nextNode)
		}
		prefix := pattern.asPart()
		pattern = Pattern{Prefix: &prefix, Elements: suffix.Elements, PathVar: pathVar, PathMode: pathMode, PathSelector: pathSelector, PathSelectorCount: pathSelectorCount, PathSelectorCountExpr: pathSelectorCountExpr}
	}
	return pattern, nil
}

func (p *parser) parseQuantifiedPattern(pathVar string) (Pattern, error) {
	first := p.pos
	if _, err := p.expect(tLParen, "'('"); err != nil {
		return Pattern{}, err
	}
	inner, err := p.parsePattern()
	if err != nil {
		return Pattern{}, err
	}
	var where Expr
	if p.atKw("where") {
		p.pos++
		where, err = p.parseExpr()
		if err != nil {
			return Pattern{}, err
		}
	}
	if _, err := p.expect(tRParen, "')'"); err != nil {
		return Pattern{}, err
	}
	min, max := 1, -1
	switch {
	case p.at(tPlus):
		p.pos++
	case p.at(tStar):
		p.pos++
		min = 0
	case p.at(tLBrace):
		min, max, err = p.parseGeneralQuantifier()
		if err != nil {
			return Pattern{}, err
		}
	default:
		inner.PathVar = pathVar
		inner.Where = where
		return inner, nil
	}
	if containsLegacyVariableLengthRelationship(inner) {
		return Pattern{}, errorAt(p.variableLengthFrom(first), "42I41", []any{"a quantified path pattern"}, "Variable length relationships cannot be part of a quantified path pattern.")
	}
	p.written.wrongQuantifier(p, first, p.src[p.toks[first].start:p.toks[p.pos-1].end])
	return Pattern{PathVar: pathVar, Quantified: &QuantifiedPattern{Pattern: inner, Min: min, Max: max, Where: where}}, nil
}

// variableLengthFrom returns where the first relationship with [*] is, from the
// token at the position first on.
func (p *parser) variableLengthFrom(first int) sourceOffset {
	bracket := first
	for i := first + 1; i < p.pos; i++ {
		switch previous := p.toks[i-1].kind; {
		case p.toks[i].kind == tLBracket && (previous == tMinus || previous == tArrowL):
			bracket = i
		case p.toks[i].kind == tStar && bracket != first:
			return p.sourceOffset(bracket - 1)
		}
	}
	return p.sourceOffset(first)
}

func containsLegacyVariableLengthRelationship(pattern Pattern) bool {
	for _, element := range pattern.Elements {
		if relationship, ok := element.(RelElem); ok && relationship.VarLength {
			return true
		}
	}
	if pattern.Quantified != nil && containsLegacyVariableLengthRelationship(pattern.Quantified.Pattern) {
		return true
	}
	return pattern.Prefix != nil && containsLegacyVariableLengthRelationship(*pattern.Prefix)
}

// assignedSubpath is the error for a name of a part of a path, as in
// (p = (a)-->(b)), whose name is the token at.
func (p *parser) assignedSubpath(at int) error {
	p.pos++ // '='
	if _, shortest := p.atShortestPathName(); !shortest && !p.at(tLParen) {
		return p.wrongInput("'('", "'allShortestPaths'", "'shortestPath'")
	}
	if _, err := p.parsePattern(); err != nil {
		return err
	}
	if p.atKw("where") {
		p.pos++
		if _, err := p.parseExpr(); err != nil {
			return err
		}
	}
	if !p.at(tRParen) {
		return p.wrongInput("a graph pattern", "')'", "'WHERE'")
	}
	p.pos++
	if p.at(tPlus) || p.at(tStar) || p.at(tLBrace) {
		return errorAt(p.sourceOffset(at), "42N34", nil, "Assigning a path in a quantified path pattern is not yet supported.")
	}
	return errorAt(p.sourceOffset(at), "42N42", nil, "Sub-path assignment is currently not supported.")
}

// atConditionOfElement reports whether the WHERE at the start of a node or a
// relationship is a condition, as in (WHERE true), and not a variable.
func (p *parser) atConditionOfElement() bool {
	if !p.atKw("where") || p.insertMode {
		return false
	}
	switch next := p.peekN(1); next.kind {
	case tRParen, tRBracket, tColon, tStar, tEq:
		return false
	case tKeyword:
		if strings.EqualFold(next.text, "where") { // the variable is the first one, or the second
			return p.endsOperand(2)
		}
		return !strings.EqualFold(next.text, "is")
	case tLBrace: // properties or a map
		at := 2
		for depth := 1; depth > 0; at++ {
			switch p.peekN(at).kind {
			case tLBrace:
				depth++
			case tRBrace:
				depth--
			case tEOF:
				return false
			}
		}
		end := p.peekN(at)
		return end.kind != tRParen && end.kind != tRBracket && (end.kind != tKeyword || !strings.EqualFold(end.text, "where"))
	}
	return true
}

func (p *parser) parseNodePattern() (NodeElem, error) {
	e := NodeElem{}
	if _, err := p.expect(tLParen, "'('"); err != nil {
		return e, err
	}
	labels := labelsRead{}
	if (p.at(tIdent) || p.at(tKeyword)) && !p.atIsBeforeLabels() && !p.atConditionOfElement() {
		e.Var = p.takeVariable()
		if p.at(tEq) {
			return e, p.assignedSubpath(p.pos - 1)
		}
		if p.insertMode {
			p.follow("':'", "'IS'", "'{'")
		} else {
			p.follow("a graph pattern", "a parameter", "':'", "'IS'", "'WHERE'", "'{'")
		}
	}
	if e.Var == "" && !p.insertMode {
		p.follow("a graph pattern", "a parameter", "a variable name", "':'", "'IS'", "'WHERE'", "'{'")
	}
	names, first := len(p.names), p.pos
	afterIs := p.atKw("is")
	if afterIs {
		labels.start = p.pos + 1
		if err := p.parseNodeIsLabels(&e); err != nil {
			return e, err
		}
		labels.end = p.pos
	} else if p.insertMode && p.at(tColon) {
		p.pos++
		label, err := p.expectLabel()
		if err != nil {
			return e, err
		}
		e.Labels = append(e.Labels, label)
		for p.at(tAmp) {
			p.pos++
			label, err = p.expectLabel()
			if err != nil {
				return e, err
			}
			e.Labels = append(e.Labels, label)
		}
		if p.at(tColon) {
			return e, &placedError{
				place: place{text: p.src, offset: p.peek().start}, code: "42I54", args: []any{"Colon `:` conjunction is", "conjunction with ampersand `&` instead"},
				message: "Colon `:` conjunction is not allowed in INSERT. Use `CREATE` or conjunction with ampersand `&` instead.",
			}
		}
		p.follow("'&'", "':'", "'{'")
	} else if p.at(tColon) && p.labelExprAhead() {
		p.pos++
		labels.start = p.pos
		done := p.readLabelsOfElement()
		labelExpr, err := p.parseLabelOr()
		done()
		if err != nil {
			return e, err
		}
		labels.end = p.pos
		e.LabelExpr = &labelExpr
	}
	for !p.insertMode && !afterIs && p.at(tColon) {
		p.pos++
		if err := p.parseNodeLabel(&e); err != nil {
			return e, err
		}
	}
	p.decideNames(names, labelName, nil)
	if p.pos > first && !p.insertMode {
		p.follow("a parameter", "'&'", "'WHERE'", "'{'", "'|'")
		if !afterIs {
			p.follow("':'")
		}
	}
	if p.at(tLBrace) {
		props, err := p.parsePropMap()
		if err != nil {
			return e, err
		}
		e.Props = props
	} else if p.at(tParam) && !p.insertMode {
		e.PropsMap = p.parseParameterMap()
		p.follow("'WHERE'")
	}
	if p.atKw("where") && !p.insertMode {
		p.pos++
		where, err := p.parseExpr()
		if err != nil {
			return e, err
		}
		e.Where = where
	}
	if _, err := p.expect(tRParen, "')'"); err != nil {
		return e, err
	}
	p.written.node(p, e, labels)
	return e, nil
}

// parseNodeLabel parses one of the labels that each have a ':'.
func (p *parser) parseNodeLabel(e *NodeElem) error {
	if len(e.Labels)+len(e.DynamicLabels) > 0 {
		p.labelsAt = p.pos // at the ':', as in labelOperand
		defer func() { p.labelsAt = 0 }()
	}
	if p.at(tDynamic) {
		dynamic, err := p.parseDynamicExpr()
		e.DynamicLabels = append(e.DynamicLabels, dynamic)
		return err
	}
	if p.at(tParam) && p.peekN(1).kind != tLParen {
		_, err := p.parseLabelUnary()
		return err
	}
	label, err := p.expectLabel()
	if err != nil {
		return err
	}
	p.readName(labelName, nil)
	e.Labels = append(e.Labels, label)
	return nil
}

// atIsBeforeLabels reports whether IS starts the labels of an element without a
// variable, as in (IS Person). In (is), (is:Person) and (is IS Person) it is
// the variable.
func (p *parser) atIsBeforeLabels() bool {
	if !p.atKw("is") {
		return false
	}
	endsElement := func(offset int) bool {
		switch p.peekN(offset).kind {
		case tRParen, tRBracket, tColon, tLBrace, tStar, tEOF:
			return true
		}
		return strings.EqualFold(p.peekN(offset).text, "where") && p.peekN(offset).kind == tKeyword
	}
	if endsElement(1) {
		return false
	}
	return !strings.EqualFold(p.peekN(1).text, "is") || endsElement(2)
}

// parseIsLabels parses IS and a label expression.
func (p *parser) parseIsLabels() (LabelExpr, error) {
	if err := p.expectKw("is"); err != nil {
		return LabelExpr{}, err
	}
	defer p.readLabelsOfElement()()
	return p.parseLabelsAfterIs()
}

// parseLabelsAfterIs parses the label expression after IS, which cannot use ':'
// between the labels.
func (p *parser) parseLabelsAfterIs() (LabelExpr, error) {
	previous := p.colonEndsLabels
	p.colonEndsLabels = true
	defer func() { p.colonEndsLabels = previous }()
	labels, err := p.parseLabelOr()
	if err != nil || !p.at(tColon) || p.pos == p.resultAt {
		return labels, err
	}
	var at sourceOffset
	wrong := labelText(labels)
	for p.at(tColon) {
		at = p.sourceOffset(p.pos)
		p.pos++
		next, err := p.parseLabelAnd()
		if err != nil {
			return LabelExpr{}, err
		}
		wrong += ":" + labelText(next)
		left := labels
		labels = LabelExpr{Op: "and", Left: &left, Right: &next}
	}
	text := labelText(labels)
	return LabelExpr{}, errorAt(at, "42I29", []any{"IS " + wrong, "IS " + text},
		"Mixing the IS keyword with colon (':') between labels is not allowed. This expression could be expressed as IS "+text+".")
}

// readLabelsOfElement notes that the parser reads the labels of an element of a
// pattern, until the caller runs the result.
func (p *parser) readLabelsOfElement() func() {
	previous := p.labelsOfElement
	p.labelsOfElement = true
	return func() { p.labelsOfElement = previous }
}

// labelText writes a label expression with parentheses only around parts with
// another operator.
func labelText(expression LabelExpr) string {
	operand := func(part LabelExpr) string {
		text := labelText(part)
		if (part.Op == "and" || part.Op == "or") && part.Op != expression.Op {
			return "(" + text + ")"
		}
		return text
	}
	switch expression.Op {
	case "name":
		return neo4jQuoteIdentifier(expression.Name)
	case "not":
		return "!" + operand(*expression.Left)
	case "and":
		return operand(*expression.Left) + "&" + operand(*expression.Right)
	case "or":
		return operand(*expression.Left) + "|" + operand(*expression.Right)
	}
	return labelExprText(expression)
}

// labelsAfterPipeColon is the error about '|:' between labels.
func (p *parser) labelsAfterPipeColon(at sourceOffset, labels LabelExpr) error {
	message := "Label expressions are not allowed to contain '|:'."
	if !p.labelsOfElement {
		message += "\nIf you want to express a disjunction of labels, please use `:" + labelText(labels) + "` instead"
	}
	return errorAt(at, "42I20", nil, message)
}

func (p *parser) parseNodeIsLabels(e *NodeElem) error {
	at := p.sourceOffset(p.pos)
	expression, err := p.parseIsLabels()
	if err != nil {
		return err
	}
	labels, dynamic, ok := writtenLabels(expression)
	switch {
	case p.insertMode:
		if !ok || len(dynamic) != 0 {
			return errorAt(at, "42I54", []any{"Label expressions are", "label names with ampersand `&` between them"}, "INSERT needs label names, with '&' between them")
		}
		e.Labels = labels
	case expression.Op == "name", expression.Op == "dynamic" && expression.DynamicMode == "":
		e.Labels, e.DynamicLabels = labels, dynamic
	default:
		e.LabelExpr = &expression
	}
	return nil
}

// foldWrittenLabels turns the label conjunctions that CREATE and MERGE accept,
// such as :A&B and :$all(labels), into the plain and dynamic label lists that
// the write executors apply, and :$all(types) in the same way. Any other label expression stays in place and is
// rejected, see writtenPattern.
func foldWrittenLabels(patterns []Pattern) {
	for _, pattern := range patterns {
		for index, element := range pattern.Elements {
			if relationship, ok := element.(RelElem); ok {
				if expression, ok := relTypeExpression(relationship); ok && expression.Op == "dynamic" && expression.DynamicMode == "all" {
					relationship.DynamicTypes = []Expr{expression.Dynamic}
					pattern.Elements[index] = relationship
				}
				continue
			}
			node, ok := element.(NodeElem)
			if !ok || node.LabelExpr == nil {
				continue
			}
			labels, dynamic, ok := writtenLabels(*node.LabelExpr)
			if !ok {
				continue
			}
			node.Labels = append(node.Labels, labels...)
			node.DynamicLabels = append(node.DynamicLabels, dynamic...)
			node.LabelExpr = nil
			pattern.Elements[index] = node
		}
	}
}

func writtenLabels(expression LabelExpr) (labels []string, dynamic []Expr, ok bool) {
	switch {
	case expression.Op == "name":
		return []string{expression.Name}, nil, true
	case expression.Op == "dynamic" && expression.DynamicMode != "any":
		return nil, []Expr{expression.Dynamic}, true
	case expression.Op == "and":
		left, leftDynamic, leftOK := writtenLabels(*expression.Left)
		right, rightDynamic, rightOK := writtenLabels(*expression.Right)
		return append(left, right...), append(leftDynamic, rightDynamic...), leftOK && rightOK
	default:
		return nil, nil, false
	}
}

func (p *parser) labelExprAhead() bool {
	for i := 0; ; i++ {
		t := p.peekN(i)
		switch t.kind {
		case tAmp, tPipe, tBang, tPercent:
			return true
		case tParam:
			if p.peekN(i+1).kind == tLParen {
				return true
			}
		case tLBrace, tRParen, tEOF:
			return false
		}
	}
}

func labelExprIsDynamic(expression LabelExpr) bool {
	return expression.Op == "dynamic" ||
		expression.Left != nil && labelExprIsDynamic(*expression.Left) ||
		expression.Right != nil && labelExprIsDynamic(*expression.Right)
}

func (p *parser) parseLabelOr() (LabelExpr, error) {
	defer p.restoreDepth(p.depth)
	p.deepen()
	left, err := p.parseLabelAnd()
	if err != nil {
		return LabelExpr{}, err
	}
	var pipeColon sourceOffset
	for p.at(tPipe) && p.pos != p.resultAt {
		if p.peekN(1).kind == tColon {
			pipeColon = max(pipeColon, p.sourceOffset(p.pos))
			p.pos++
		}
		p.pos++
		p.deepen()
		right, err := p.labelOperand(p.parseLabelAnd)
		if err != nil {
			return LabelExpr{}, err
		}
		leftCopy, rightCopy := left, right
		left = LabelExpr{Op: "or", Left: &leftCopy, Right: &rightCopy}
	}
	if pipeColon != 0 {
		return LabelExpr{}, p.labelsAfterPipeColon(pipeColon, left)
	}
	return normalizeLabelExpression(left), nil
}

func (p *parser) parseLabelAnd() (LabelExpr, error) {
	left, err := p.parseLabelUnary()
	if err != nil {
		return LabelExpr{}, err
	}
	for p.at(tAmp) || p.at(tColon) && !p.colonEndsLabels {
		p.pos++
		p.deepen()
		right, err := p.labelOperand(p.parseLabelUnary)
		if err != nil {
			return LabelExpr{}, err
		}
		leftCopy, rightCopy := left, right
		left = LabelExpr{Op: "and", Left: &leftCopy, Right: &rightCopy}
	}
	return normalizeLabelExpression(left), nil
}

func (p *parser) parseLabelUnary() (LabelExpr, error) {
	if p.at(tLParen) {
		p.pos++
		expr, err := p.parseLabelOr()
		if err != nil {
			return LabelExpr{}, err
		}
		if _, err := p.expect(tRParen, "')'"); err != nil {
			return LabelExpr{}, err
		}
		return expr, nil
	}
	if p.at(tBang) {
		p.pos++
		p.deepen()
		inner, err := p.labelOperand(p.parseLabelUnary)
		if err != nil {
			return LabelExpr{}, err
		}
		return LabelExpr{Op: "not", Left: &inner}, nil
	}
	if p.at(tPercent) {
		p.pos++
		return LabelExpr{Op: "wildcard"}, nil
	}
	if p.at(tDynamic) {
		e, err := p.parseDynamicExpr()
		if err != nil {
			return LabelExpr{}, err
		}
		return LabelExpr{Op: "dynamic", Dynamic: e}, nil
	}
	if p.at(tParam) {
		at := p.pos
		word := p.next().text
		mode := strings.ToLower(word)
		if mode != "any" && mode != "all" {
			return LabelExpr{}, p.unexpectedAt(p.toks[at].start+1, word, "'(', 'ALL' or 'ANY'")
		}
		if _, err := p.expect(tLParen, "'('"); err != nil {
			return LabelExpr{}, err
		}
		expression, err := p.parseExpr()
		if err != nil {
			return LabelExpr{}, err
		}
		if _, err := p.expect(tRParen, "')'"); err != nil {
			return LabelExpr{}, err
		}
		return LabelExpr{Op: "dynamic", Dynamic: expression, DynamicMode: mode}, p.checkConstantLabels(expression, at)
	}
	name, err := p.expectLabel()
	if err != nil {
		return LabelExpr{}, err
	}
	p.readName(undecidedName, nil)
	return LabelExpr{Op: "name", Name: name}, nil
}

func (p *parser) parseRelPattern() (RelElem, error) {
	first := p.pos
	e, types, err := p.parseRelPart()
	if err != nil {
		return e, err
	}
	e.at = p.sourceOffset(first)
	arrow := p.pos
	e, err = p.parseRelationshipQuantifier(e)
	if err == nil {
		p.written.relationship(p, e, first, arrow, types)
	}
	return e, err
}

// parseRelPart parses a relationship without its quantifier.
func (p *parser) parseRelPart() (e RelElem, types labelsRead, err error) {
	t := p.peek()
	if p.insertMode && p.peekN(1).kind != tLBracket && (t.kind == tArrowL || t.kind == tMinus) {
		p.pos++
		return e, types, p.wrongInput("'['")
	}
	switch t.kind {
	case tArrowL: // <- [body] -  OR  <- [body] -> (bidirectional)
		p.pos++
		if p.at(tLBracket) {
			if types, err = p.parseRelBody(&e); err != nil {
				return e, types, err
			}
			if p.at(tArrowR) {
				p.pos++
				e.Dir = DirEither
				return e, types, nil
			}
		}
		if p.at(tArrowR) { // <--> bidirectional, no body
			p.pos++
			e.Dir = DirEither
			return e, types, nil
		}
		if _, err := p.expect(tMinus, "'-'"); err != nil {
			return e, types, err
		}
		e.Dir = DirIncoming
	case tMinus:
		p.pos++
		if p.at(tLBracket) {
			if types, err = p.parseRelBody(&e); err != nil {
				return e, types, err
			}
			if p.at(tArrowR) {
				p.pos++
				e.Dir = DirOutgoing
			} else if p.at(tMinus) {
				p.pos++
				e.Dir = DirEither
			} else {
				return e, types, p.wrongInput("'-'")
			}
		} else if p.at(tMinus) { // '--' undirected, no body
			p.pos++
			e.Dir = DirEither
		} else if p.at(tArrowR) { // '->' bare
			p.pos++
			e.Dir = DirOutgoing
		} else {
			return e, types, p.unexpected(p.relationshipStart())
		}
	default:
		return e, types, p.wrongInput("'-'", "'<'")
	}
	return e, types, nil
}

// parseRelationshipQuantifier handles the modern suffix form, for example
// -[r:KNOWS]->{1,3} or -[:KNOWS]-+.
func (p *parser) parseRelationshipQuantifier(e RelElem) (RelElem, error) {
	switch {
	case p.at(tPlus):
		p.pos++
		e.VarLength, e.MinHops, e.MaxHops = true, 1, -1
	case p.at(tStar):
		p.pos++
		e.VarLength, e.MinHops, e.MaxHops = true, 0, -1
	case p.at(tLBrace):
		e.VarLength = true
		minHops, maxHops, err := p.parseGeneralQuantifier()
		if err != nil {
			return e, err
		}
		e.MinHops, e.MaxHops = minHops, maxHops
	}
	return e, nil
}

func colonBetweenTypes(at sourceOffset, prefix string, alternatives []LabelExpr) error {
	text := labelText(alternatives[0])
	if len(alternatives) > 1 {
		parts := make([]string, len(alternatives))
		for i, alternative := range alternatives {
			parts[i] = labelText(alternative)
			if alternative.Op == "and" {
				parts[i] = "(" + parts[i] + ")"
			}
		}
		text = strings.Join(parts, "|")
	}
	return errorAt(at, "42I20", nil, "The semantics of using colon in the separation of alternative relationship types in conjunction with\n"+
		"the use of variable binding, inlined property predicates, or variable length is no longer supported.\n"+
		"Please separate the relationships types using `"+prefix+text+"` instead.")
}

// parseRelTypes parses a type expression. The old form [:A|:B] is possible
// after a colon, and withColon is the error about it in the patterns where Neo4j rejects it.
func (p *parser) parseRelTypes(e *RelElem, colon bool) (withColon, err error) {
	previous := p.colonEndsLabels
	p.colonEndsLabels, p.readsTypes = true, true
	start := p.pos
	defer func() { p.colonEndsLabels, p.readsTypes = previous, false }()
	names := len(p.names)
	defer func() { p.decideNames(names, relationshipTypeName, nil) }()
	var alternatives []LabelExpr
	var written typeAlternatives
	var colonBeforeType sourceOffset
	separator := ""
	read := p.parseLabelAnd
	for {
		alternative, err := read()
		if err != nil {
			return nil, err
		}
		alternatives = append(alternatives, alternative)
		written.add(separator, alternativeText(alternative))
		if !p.at(tPipe) {
			break
		}
		separator = "|"
		p.pos++
		read = func() (LabelExpr, error) { return p.labelOperand(p.parseLabelAnd) }
		if p.at(tColon) {
			written.offset = p.toks[p.pos-1].start
			separator = "|:"
			p.pos++
			colonBeforeType = p.sourceOffset(p.pos - 2)
		}
	}
	if colonBeforeType != 0 {
		if !colon {
			return nil, colonBetweenTypes(colonBeforeType, "IS ", alternatives)
		}
		withColon = colonBetweenTypes(colonBeforeType, ":", alternatives)
		p.noteDeprecated(written.offset, written.status)
	}
	// Names, with or without one $(expression) at the end, have fields of
	// their own, which the planner knows.
	for index, alternative := range alternatives {
		switch {
		case alternative.Op == "name":
			e.Types = append(e.Types, alternative.Name)
			continue
		case alternative.Op == "dynamic" && alternative.DynamicMode == "" && index == len(alternatives)-1:
			e.DynamicTypes = []Expr{alternative.Dynamic}
			continue
		}
		expression := alternatives[0]
		for _, next := range alternatives[1:] {
			left, right := expression, next
			expression = LabelExpr{Op: "or", Left: &left, Right: &right}
		}
		e.Types = nil
		expression = normalizeLabelExpression(expression)
		p.readTypeExpression(start, expression)
		e.DynamicTypes = []Expr{LabeledExpr{Value: LitExpr{}, Expr: expression}}
		break
	}
	return withColon, nil
}

// relTypeExpression returns the type expression of a relationship whose types
// are more than a list of names.
func relTypeExpression(e RelElem) (LabelExpr, bool) {
	if len(e.DynamicTypes) == 1 {
		if labeled, ok := e.DynamicTypes[0].(LabeledExpr); ok && labeled.Value == (LitExpr{}) {
			return labeled.Expr, true
		}
	}
	return LabelExpr{}, false
}

// labelExprIsAlternatives reports whether the expression is only names and
// dynamic types with '|' between them.
func labelExprIsAlternatives(expression LabelExpr) bool {
	switch expression.Op {
	case "name", "dynamic":
		return true
	case "or":
		return labelExprIsAlternatives(*expression.Left) && labelExprIsAlternatives(*expression.Right)
	}
	return false
}

func (p *parser) parseRelBody(e *RelElem) (types labelsRead, err error) {
	var withColon error
	if _, err := p.expect(tLBracket, "'['"); err != nil {
		return types, err
	}
	if (p.at(tIdent) || p.at(tKeyword)) && !p.atIsBeforeLabels() && !p.atConditionOfElement() {
		e.Var = p.takeVariable()
		if !p.insertMode {
			p.follow("a parameter", "'*'", "':'", "'IS'", "'WHERE'", "'{'")
		} else if !p.at(tColon) && !p.atKw("is") {
			return types, p.wrongInput("':'", "'IS'")
		}
	} else if p.insertMode && !p.at(tColon) && !p.atKw("is") {
		return types, p.wrongInput("a variable name", "':'", "'IS'")
	} else if !p.insertMode {
		p.follow("a parameter", "a variable name", "'*'", "':'", "'IS'", "'WHERE'", "'{'")
	}
	if p.at(tColon) || p.atKw("is") {
		colon := p.at(tColon)
		p.pos++
		types.start = p.pos
		if p.insertMode {
			p.readsTypes = true
			typ, err := p.expectLabel()
			p.readsTypes = false
			if err != nil {
				return types, err
			}
			e.Types = append(e.Types, typ)
			p.follow("'{'")
		} else {
			if withColon, err = p.parseRelTypes(e, colon); err != nil {
				return types, err
			}
		}
		types.end = p.pos
	}
	if p.at(tLBrace) {
		props, err := p.parsePropMap()
		if err != nil {
			return types, err
		}
		e.Props = props
	} else if p.at(tParam) && !p.insertMode {
		e.PropsMap = p.parseParameterMap()
	}
	if p.at(tStar) && !p.insertMode {
		p.pos++
		e.VarLength, e.LegacyVarLength = true, true
		// [*], [*2], [*1..3], [*..3], [*1..]
		e.MinHops, e.MaxHops = -1, -1
		if p.at(tNumber) {
			n, err := p.parseIntVal()
			if err != nil {
				return types, err
			}
			e.MinHops = n
		} else {
			p.follow("an integer value")
		}
		if p.at(tDotDot) {
			p.pos++
			if p.at(tNumber) {
				n, err := p.parseIntVal()
				if err != nil {
					return types, err
				}
				e.MaxHops = n
			}
			if e.MaxHops < 0 {
				p.follow("an integer value")
			}
		} else {
			p.follow("'..'")
			e.MaxHops = e.MinHops // [*2] means exactly 2 hops
		}
		p.follow("a parameter", "'WHERE'", "'{'")
		// Properties may follow the var-length spec: [:T* {props}].
		if p.at(tLBrace) {
			props, err := p.parsePropMap()
			if err != nil {
				return types, err
			}
			e.Props = props
		} else if p.at(tParam) && !p.insertMode {
			e.PropsMap = p.parseParameterMap()
		}
	}
	if p.atKw("where") && !p.insertMode {
		p.pos++
		var err error
		e.Where, err = p.parseExpr()
		if err != nil {
			return types, err
		}
	}
	if _, err := p.expect(tRBracket, "']'"); err != nil {
		return types, err
	}
	if withColon != nil && (e.Var != "" || e.Props != nil || e.Where != nil || e.VarLength) {
		return types, withColon
	}
	if expression, ok := relTypeExpression(*e); ok && e.VarLength && !labelExprIsAlternatives(expression) {
		return types, errorAt(p.typeExpressionAt(types), "42I41", []any{"combination with relationship type expressions"}, "Variable length relationships must not use relationship type expressions.")
	}
	return types, nil
}

// typeExpressionAt returns where the first operator of a type expression is.
func (p *parser) typeExpressionAt(types labelsRead) sourceOffset {
	for i := types.start; i < types.end; i++ {
		switch p.toks[i].kind {
		case tAmp, tBang, tPercent, tPipe:
			return p.sourceOffset(i)
		}
	}
	return p.sourceOffset(types.start)
}

func (p *parser) parseIntVal() (int, error) {
	if err := p.checkNumber("an integer value"); err != nil {
		return 0, err
	}
	value, ok := p.peek().val.(int64)
	if !ok {
		return 0, p.wrongInput("a parameter", "'..'", "'WHERE'", "']'", "'{'", "an integer value")
	}
	p.pos++
	return int(value), nil
}

// parseGeneralQuantifier parses {n}, {m,n}, {m,}, {,n}, and {,} into
// inclusive minimum/maximum bounds. A maximum of -1 represents no upper bound.
func (p *parser) parseGeneralQuantifier() (int, int, error) {
	start := p.sourceOffset(p.pos)
	if _, err := p.expect(tLBrace, "'{'"); err != nil {
		return 0, 0, err
	}
	min, max := 0, -1
	zero := "quantifier upperbound for a path pattern"
	if !p.at(tComma) {
		if _, whole := p.peek().val.(int64); !p.at(tNumber) || !whole {
			return 0, 0, p.wrongInput("','", "an integer value")
		}
		var err error
		min, err = p.parseIntVal()
		if err != nil {
			return 0, 0, err
		}
		max = min
		if !p.at(tComma) {
			zero = "quantifier for a path pattern"
		}
	}
	if p.at(tComma) {
		p.pos++
		max = -1
		if !p.at(tRBrace) {
			var err error
			max, err = p.parseIntVal()
			if err != nil {
				return 0, 0, err
			}
		}
	}
	if _, err := p.expect(tRBrace, "'}'"); err != nil {
		return 0, 0, err
	}
	if max == 0 {
		return 0, 0, errorAt(start, "42N31", []any{zero, "INTEGER", 1, math.MaxInt64, 0}, "A quantifier for a path pattern must not be limited by 0.")
	}
	if max >= 0 && max < min {
		return 0, 0, errorAt(start, "42I17", nil, fmt.Sprintf("A quantifier for a path pattern must not have a lower bound which exceeds its upper bound.\n"+
			"In this case, the lower bound %d is greater than the upper bound %d.", min, max))
	}
	return min, max, nil
}

// parseParameterMap parses a parameter in the place of a property map.
func (p *parser) parseParameterMap() Expr {
	clause := "MATCH"
	if p.written != nil {
		clause = p.written.clause
	}
	at := p.sourceOffset(p.pos)
	name := p.next().text
	if clause != "CREATE" && p.wrongParameterMap == nil {
		message := fmt.Sprintf("Parameter maps cannot be used in `%s` patterns (use a literal map instead, e.g. `{id: $%s.id}`)", clause, name)
		p.wrongParameterMap = errorAt(at, "42N32", []any{clause}, message)
	}
	return p.readExpression(p.pos-1, p.pos-1, ParamExpr{Name: name})
}

func (p *parser) parsePropMap() (map[string]Expr, error) {
	if _, err := p.expect(tLBrace, "'{'"); err != nil {
		return nil, err
	}
	m := map[string]Expr{}
	p.follow("'}'")
	for !p.at(tRBrace) {
		kt, err := p.expectProperty()
		if err != nil {
			return nil, err
		}
		p.readName(propertyName, nil)
		if _, err := p.expect(tColon, "':'"); err != nil {
			return nil, err
		}
		val, err := p.parseExpr()
		if err != nil {
			return nil, err
		}
		m[kt] = val
		if !p.at(tComma) {
			break
		}
		if err := p.skipListComma("an identifier"); err != nil {
			return nil, err
		}
	}
	if _, err := p.expect(tRBrace, "'}'"); err != nil {
		return nil, err
	}
	return m, nil
}
