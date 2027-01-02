package cypher

import (
	"maps"
	"slices"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// parseUse parses what follows USE: a graph, which GRAPH can precede and
// parentheses can enclose.
func (p *parser) parseUse() (UseClause, error) {
	p.selectsGraph = true
	at := p.sourceOffset(p.pos - 1)
	if p.atWord("graph") && !p.peek().quoted && p.graphFollows(1) {
		p.pos++
	}
	switch p.peek().kind {
	case tIdent, tKeyword, tLParen, tString, tParam:
	default:
		return UseClause{}, p.wrongInput("an identifier", "'('", "'GRAPH'")
	}
	p.afterUse = p.pos + 1
	graph, err := p.parsePostfix()
	return UseClause{Graph: graph, at: at, end: p.sourceOffset(p.pos)}, err
}

// graphFollows reports whether the token at the offset starts the name of a
// graph and not a clause, before which GRAPH is itself the name.
func (p *parser) graphFollows(offset int) bool {
	token := p.peekN(offset)
	if token.kind != tKeyword || token.quoted {
		return token.kind == tIdent || token.kind == tLParen
	}
	return !slices.ContainsFunc(slices.Concat(clauseWords, newClauses, adminWords), func(words string) bool {
		first, _, _ := strings.Cut(strings.Trim(words, "'"), " ")
		return strings.EqualFold(first, token.text)
	})
}

// SplitUse splits a query at its leading USE clause: before has the execution
// prefix, and after the rest of the query. The rest need not be valid Cypher.
func SplitUse(query string) (before string, use UseClause, after string, found bool) {
	tokens, err := lex(query)
	if err != nil {
		tokens = append(tokens, token{kind: tEOF, start: len(query)})
	}
	p := newParser(query, tokens)
	if p.parsePrefixes(&Query{}) != nil || !p.atKw("use") {
		return query, UseClause{}, "", false
	}
	start := p.peek().start
	p.pos++
	use, err = p.parseUse()
	if err != nil || p.atEOF() {
		return query, UseClause{}, "", false
	}
	return query[:start], use, query[p.peek().start:], true
}

// Database returns the name of the graph.
func (c UseClause) Database(params Params) (string, error) {
	return resolveUseExpression(c.Graph, params)
}

func isGraphReference(call CallExpr) bool {
	return strings.EqualFold(call.Name, "graph.byName") || strings.EqualFold(call.Name, "graph.byElementId")
}

func resolveUseExpression(expression Expr, params Params) (string, error) {
	return resolveUseExpressionForRow(expression, params, nil)
}

// resolveUseExpressionForRow returns the name of the graph in a USE clause. In
// a subquery it can come from a variable.
func resolveUseExpressionForRow(expression Expr, params Params, bindings map[string]any) (string, error) {
	switch graph := expression.(type) {
	case VarExpr:
		if value, exists := bindings[graph.Name]; exists {
			return graphName(value)
		}
		return graph.Name, nil
	case LitExpr:
		return graphName(graph.Val)
	case ParamExpr:
		value, ok := params[graph.Name]
		if !ok {
			return "", NewMissingParameterError(params, graph.Name)
		}
		return graphName(value)
	case PropExpr:
		if path, ok := dottedName(graph); ok {
			return path, nil
		}
	case CallExpr:
		if isGraphReference(graph) {
			return callGraphReference(graph, params, bindings)
		}
	}
	return "", &placedError{place: place{offset: -1}, about: expression, code: "42N72", message: "Not the name of a graph: " + exprText(expression)}
}

func dottedName(expression Expr) (string, bool) {
	switch name := expression.(type) {
	case VarExpr:
		return name.Name, true
	case PropExpr:
		target, ok := dottedName(name.Target)
		return target + "." + name.Key, ok
	}
	return "", false
}

func callGraphReference(call CallExpr, params Params, bindings map[string]any) (string, error) {
	if len(call.Args) != 1 {
		arity, _ := arityOf(strings.ToLower(call.Name), true)
		return "", arity.wrongArgumentCount(call)
	}
	value, err := evalExpr(row(bindings), NewEvalCtx(graph.New(), params), call.Args[0])
	if err != nil {
		return "", err
	}
	argument, err := graphName(value)
	if err != nil || strings.EqualFold(call.Name, "graph.byName") {
		return argument, err
	}
	name, ok := databaseFromElementID(argument)
	if !ok {
		return "", &GraphNotFoundError{Name: argument, isElementID: true}
	}
	return name, nil
}

func graphName(value any) (string, error) {
	name, ok := value.(string)
	if !ok {
		return "", wrongValueType(value, "STRING", "The name of a graph must be a string, but was %s", literalText(value))
	}
	return name, nil
}

// checkUnionGraphs checks the USE of the later parts of a UNION, if the first
// part has none and so runs on the database of the query.
func checkUnionGraphs(q *Query, params Params) error {
	current, _ := params[ResolvedDatabaseParam].(string)
	if _, selected := firstUse(q); selected || current == "" {
		return nil
	}
	for part := q.Union; part != nil; part = part.Union {
		if use, selected := firstUse(part); selected {
			if err := validateLocalUseTarget(params, use, nil, current); err != nil {
				return err
			}
		}
	}
	return nil
}

func firstUse(q *Query) (UseClause, bool) {
	if len(q.Clauses) == 0 {
		return UseClause{}, false
	}
	use, ok := q.Clauses[0].(UseClause)
	return use, ok
}

// onOwnGraph puts the clauses of a subquery in an expression, or of a branch of
// WHEN, in a CALL (*) if they start with USE: there it selects the graph. If
// countsRows is set, the subquery can end without RETURN.
func onOwnGraph(clauses []Clause, source string, countsRows bool) []Clause {
	if len(clauses) == 0 {
		return clauses
	}
	if _, ok := clauses[0].(UseClause); !ok {
		return clauses
	}
	call := SubqueryClause{Clauses: clauses, Source: source, HasScopeClause: true, replacesNames: true}
	switch last := clauses[len(clauses)-1].(type) {
	case ReturnClause, ConditionalClause:
		returned := ReturnClause{Projection{Star: returnsStar(clauses)}}
		if !returned.Star {
			for _, name := range queryColumns(&Query{Clauses: clauses}) {
				returned.Items = append(returned.Items, ReturnItem{Expr: VarExpr{Name: name}, Alias: name, Text: name})
			}
		}
		return []Clause{call, returned}
	case FinishClause:
		return []Clause{call, last}
	}
	if countsRows {
		call.Clauses = append(slices.Clone(clauses), ReturnClause{Projection{Items: []ReturnItem{{Expr: LitExpr{Val: true}, Alias: "found"}}}})
		call.Source += "\nRETURN true AS found"
	}
	return []Clause{call}
}

func misplacedUse(use UseClause) error {
	return errorAt(use.at, "42N73", nil, "USE clause must be either the first clause in a (sub-)query or preceded by an importing WITH clause in a sub-query.")
}

// swappedUse has where a USE after WITH starts and ends in the text of a query.
type swappedUse struct{ start, end int }

// putUseFirst exchanges an importing WITH and the USE after it, so that the
// clauses of a subquery always start with USE. Both orders mean the same. The
// clauses begin at the first token.
func (p *parser) putUseFirst(first int, clauses []Clause, kind string, hasScopeClause bool) error {
	if len(clauses) < 2 {
		return nil
	}
	with, ok := clauses[0].(WithClause)
	use, selects := clauses[1].(UseClause)
	if !ok || !selects {
		return nil
	}
	if kind == "CALL" && hasScopeClause {
		return errorAt(use.at, "42N73", nil, "USE clause must be the first clause in a (sub-)query.")
	}
	if kind == "" || !onlyImports(with.Projection) {
		return misplacedUse(use)
	}
	clauses[0], clauses[1] = use, with
	if use.at != 0 {
		p.swappedUses[p.toks[first].start] = swappedUse{int(use.at) - 1, int(use.end) - 1}
	}
	if p.clauseStarts != nil {
		before, after := &clauses[0], &clauses[1]
		p.clauseStarts[before], p.clauseStarts[after] = p.clauseStarts[after], p.clauseStarts[before]
	}
	return nil
}

// sourceBetween returns a part of the query, with each USE before the WITH that
// it follows.
func (p *parser) sourceBetween(start, end int) string {
	text := ""
	for _, with := range slices.Sorted(maps.Keys(p.swappedUses)) {
		if use := p.swappedUses[with]; with >= start && use.end <= end {
			text += p.src[start:with] + p.src[use.start:use.end] + " " + p.src[with:use.start]
			start = use.end
		}
	}
	return strings.TrimSpace(text + p.src[start:end])
}

// checkGraphAfterNext checks that the USE after a NEXT names the database that
// the query runs on: what follows is a part of the same transaction.
func checkGraphAfterNext(params Params, next NextClause) error {
	current, _ := params[ResolvedDatabaseParam].(string)
	if next.use == nil || current == "" {
		return nil
	}
	name, err := resolveUseExpression(next.use, params)
	if err != nil || isCurrentDatabase(params, name, current) {
		return err
	}
	return notInSubquery(name)
}

// followsUseSystem reports whether the clauses start with USE system in Cypher 25. A
// SHOW command after it is a clause, also SHOW DATABASES and SHOW CURRENT USER.
func (p *parser) followsUseSystem(clauses []Clause) bool {
	if len(clauses) == 0 || !strings.EqualFold(p.cypherVersion, "25") {
		return false
	}
	use, ok := clauses[0].(UseClause)
	if !ok {
		return false
	}
	name, ok := use.Graph.(VarExpr)
	return ok && strings.EqualFold(name.Name, "system")
}
