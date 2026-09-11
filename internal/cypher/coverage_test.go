package cypher

import (
	"testing"

	"graphdb/internal/graph"
)

// badExpr is an Expr that evalExpr does not recognize.
type badExpr struct{}

func (badExpr) isExpr() {}

func TestMarkerMethods(t *testing.T) {
	for _, c := range []Clause{
		MatchClause{}, CreateClause{}, MergeClause{}, SetClause{}, RemoveClause{},
		DeleteClause{}, WhereClause{}, ReturnClause{}, WithClause{}, UnwindClause{},
		ForeachClause{}, CallClause{}, NoopClause{},
	} {
		c.isClause()
	}
	for _, e := range []PatternElem{NodeElem{}, RelElem{}} {
		e.isElem()
	}
	for _, e := range []Expr{
		LitExpr{}, ParamExpr{}, VarExpr{}, PropExpr{}, IndexExpr{}, SliceExpr{},
		ListExpr{}, MapExpr{}, ListCompExpr{}, PatternCompExpr{}, CaseExpr{},
		BinExpr{}, UnExpr{}, CallExpr{}, ExistsExpr{}, PredCallExpr{}, HasLabelExpr{},
		ReduceExpr{}, SubqueryExpr{}, PatternExpr{}, StarExpr{},
	} {
		e.isExpr()
	}
}

func TestEvalExprUnknownType(t *testing.T) {
	if _, err := evalExpr(row{}, NewEvalCtx(graph.New(), nil), badExpr{}); err == nil {
		t.Fatal("expected error for unknown expression type")
	}
}

func TestHasWrite(t *testing.T) {
	q, _ := Parse(`MATCH (n) RETURN n`)
	if HasWrite(q) {
		t.Fatal("read query must not report write")
	}
	for _, src := range []string{
		`CREATE (n:P)`, `MERGE (n:P)`, `MATCH (n) SET n.x=1`, `MATCH (n) REMOVE n.x`,
		`MATCH (n) DELETE n`, `FOREACH (x IN [1] | CREATE (n))`, `MATCH (n) RETURN n UNION CREATE (x)`,
	} {
		q, err := Parse(src)
		if err != nil {
			t.Fatalf("parse %q: %v", src, err)
		}
		if !HasWrite(q) {
			t.Fatalf("expected write for %q", src)
		}
	}
}

func TestTokName(t *testing.T) {
	kinds := []tokKind{tEOF, tIdent, tKeyword, tString, tNumber, tParam, tLParen, tRParen,
		tLBrace, tRBrace, tLBracket, tRBracket, tComma, tDot, tDotDot, tColon, tSemi,
		tPipe, tEq, tNeq, tLt, tLe, tGt, tGe, tPlus, tMinus, tStar, tSlash, tPercent,
		tMatch, tArrowL, tArrowR}
	for _, k := range kinds {
		if tokName(k) == "" {
			t.Fatalf("tokName(%d) empty", k)
		}
	}
	if tokName(tokKind(999)) == "" {
		t.Fatal("default branch empty")
	}
}

// TestParserErrorBranches covers the parser's many error returns.
func TestParserErrorBranches(t *testing.T) {
	cases := []string{
		``,
		`MATCH`,
		`MATCH (n RETURN n`,
		`MATCH (n {x:}) RETURN n`,
		`MATCH (n {x`,
		`MATCH (n-`,
		`MATCH (n)-[r:T] RETURN n`,
		`MATCH (n)-[r:T]- RETURN n`,
		`MATCH (n)-[r:T {x]`,
		`MATCH (n)-[r:*x]->(m)`,
		`MATCH (n)-[r:*1..x]->(m)`,
		`MATCH (n) RETURN n LIMIT`,
		`MATCH (n) RETURN n AS`,
		`MATCH (n) RETURN n,`,
		`MATCH (n) RETURN 1+`,
		`MATCH (n) RETURN (n`,
		`MATCH (n) RETURN @`,
		`MATCH (n) RETURN n ORDER n`,
		`MATCH (n) RETURN n LIMIT 99999999999999999999`,
		`MATCH (n) RETURN CASE`,
		`MATCH (n) RETURN CASE WHEN 1 THEN 2`,
		`CALL .labels()`,
		`MATCH (n) USING INDEX`,
		`RETURN [1,2`,
		`RETURN [x IN [1] |`,
		`RETURN [(a)-->(b`,
		`RETURN {a:`,
		`MATCH (n) SET`,
		`MATCH (n) SET n`,
		`MATCH (n) REMOVE`,
		`MATCH (n) UNWIND`,
		`MATCH (n) UNWIND x`,
		`FOREACH (x IN [1]`,
		`FOREACH (x IN [1] |`,
		`MERGE (n) ON`,
		`MERGE (n) ON X SET n.x=1`,
		`WITH`,
		`OPTIONAL`,
		`RETURN DISTINCT DISTINCT n`,
		`MATCH (n) RETURN n RETURN n`,
		`MATCH (n) RETURN [1,2][x`,
	}
	for _, src := range cases {
		if _, err := Parse(src); err == nil {
			t.Fatalf("expected parse error for %q", src)
		}
	}
}

// TestFunctionArgErrors covers each function's wrong-arity/type branches.
func TestFunctionArgErrors(t *testing.T) {
	g := fixture(t)
	cases := []string{
		`RETURN id()`, `RETURN id(1,2)`, `RETURN id(5)`,
		`RETURN type()`, `RETURN type(n)`,
		`RETURN labels()`, `RETURN labels(1)`,
		`RETURN keys()`, `RETURN keys(1)`,
		`RETURN properties()`, `RETURN properties(1)`,
		`RETURN nodes()`, `RETURN nodes(n)`,
		`RETURN relationships()`, `RETURN relationships(n)`,
		`RETURN length()`, `RETURN length(n)`,
		`RETURN size()`, `RETURN size(n)`,
		`RETURN head()`, `RETURN head(n)`,
		`RETURN last()`, `RETURN last(n)`,
		`RETURN tail()`, `RETURN tail(n)`,
		`RETURN reverse()`, `RETURN reverse(n)`,
		`RETURN range()`, `RETURN range(1)`, `RETURN range(1,2,3,4)`, `RETURN range(1,"x")`, `RETURN range(1,2,0)`,
		`RETURN coalesce()`,
		`RETURN isEmpty()`, `RETURN isEmpty(n)`,
		`RETURN toUpper()`, `RETURN toUpper(1)`,
		`RETURN toLower()`,
		`RETURN substring()`, `RETURN substring("a")`, `RETURN substring(1,2)`,
		`RETURN split()`, `RETURN split("a")`, `RETURN split(1,2)`,
		`RETURN replace()`, `RETURN replace("a")`, `RETURN replace(1,2,3)`,
		`RETURN toString()`,
		`RETURN toInteger()`, `RETURN toFloat()`, `RETURN toBoolean()`,
		`RETURN left()`, `RETURN left("a")`, `RETURN left(1,2)`,
		`RETURN right()`,
		`RETURN abs()`, `RETURN ceil()`, `RETURN floor()`, `RETURN sqrt()`,
		`RETURN exp()`, `RETURN log()`, `RETURN log10()`, `RETURN sign()`,
		`RETURN round()`, `RETURN round(1,2,3)`, `RETURN round("x")`,
		`RETURN sin()`, `RETURN cos()`, `RETURN tan()`, `RETURN degrees()`, `RETURN radians()`,
		`RETURN unknownfn(1)`,

		`RETURN [x IN n WHERE true]`, // comprehension over non-list

		`RETURN "a" * 2`,
		`RETURN [1,2][x]`,
		`RETURN all(1)`,
	}
	for _, src := range cases {
		if err := runErr(t, g, src); err == nil {
			t.Fatalf("expected error for %q", src)
		}
	}
}

// TestEvalErrorBranches covers evaluator error paths.
func TestEvalErrorBranches(t *testing.T) {
	g := fixture(t)
	cases := []string{
		`RETURN NOT 5`,
		`RETURN -"x"`,
		`MATCH (n) WHERE 5 RETURN n`,
		`MATCH (n) WHERE n.age AND true RETURN n`,
		`MATCH (n) WHERE n.name OR true RETURN n`,
		`MATCH (n) RETURN missing`,
		`RETURN $missing`,
	}
	for _, src := range cases {
		if err := runErr(t, g, src); err == nil {
			t.Fatalf("expected error for %q", src)
		}
	}
	// Executor write-target errors.
	if err := runErr(t, g, `MATCH (n) SET n.x = 5`); err != nil {
		t.Fatal("valid SET should not error")
	}
	if err := runErr(t, g, `MATCH (n)-[r]->() DELETE 5`); err == nil {
		t.Fatal("expected DELETE non-element error")
	}
	if err := runErr(t, g, `MATCH (n) SET 5.x = 1`); err == nil {
		t.Fatal("expected SET on literal error")
	}
	if err := runErr(t, g, `MATCH (n) REMOVE 5.x`); err == nil {
		t.Fatal("expected REMOVE on literal error")
	}
}

// TestLexerErrorBranches covers lexer failure paths.
func TestLexerErrorBranches(t *testing.T) {
	cases := []string{
		`'unterminated`,
		`"unterminated`,
		`MATCH /* unterminated`,
		`MATCH $`,
		`MATCH #`,
	}
	for _, src := range cases {
		if _, err := lex(src); err == nil {
			t.Fatalf("expected lex error for %q", src)
		}
	}
}

func TestExecutorWriteErrorPaths(t *testing.T) {
	g := graph.New()
	_, _ = g.AddNode([]string{"A"}, nil)
	_, _ = g.AddNode([]string{"B"}, nil)
	_, _ = g.AddRel("R", 0, 1, nil)
	if err := runErr(t, g, `MATCH (a:A) DELETE a`); err == nil {
		t.Fatal("expected error deleting node with rels (non-detach)")
	}
	// MERGE create path with invalid prop.
	if err := runErr(t, g, `MERGE (n:P {bad: []int{1}})`); err == nil {
		t.Fatal("expected error for invalid MERGE prop")
	}
}
