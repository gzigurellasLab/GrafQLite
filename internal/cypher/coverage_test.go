package cypher

import (
	"errors"
	"testing"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
	"github.com/gzigurellasLab/GrafQLite/internal/vectordb"
)

// badExpr is an Expr that evalExpr does not recognize.
type badExpr struct{}

func (badExpr) isExpr() {}

func TestMarkerMethods(t *testing.T) {
	for _, c := range []Clause{
		MatchClause{}, CreateClause{}, MergeClause{}, SetClause{}, RemoveClause{},
		DeleteClause{}, WhereClause{}, ReturnClause{}, WithClause{}, UnwindClause{},
		ForeachClause{}, CallClause{}, SubqueryClause{}, NoopClause{},
	} {
		c.isClause()
	}
	for _, e := range []PatternElem{NodeElem{}, RelElem{}} {
		e.isElem()
	}
	for _, e := range []Expr{
		LitExpr{}, ParamExpr{}, VarExpr{}, PropExpr{}, IndexExpr{}, SliceExpr{},
		ListExpr{}, MapExpr{}, ListCompExpr{}, MapCompExpr{}, PatternCompExpr{}, CaseExpr{},
		BinExpr{}, UnExpr{}, CallExpr{}, ExistsExpr{}, PredCallExpr{}, HasLabelExpr{},
		ReduceExpr{}, AllReduceExpr{}, LabeledExpr{}, SubqueryExpr{}, PatternExpr{}, StarExpr{},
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
		`MATCH (a)-[*-1..2]->(b) RETURN a`,
		`MATCH (a)-[*1.5..2]->(b) RETURN a`,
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

// TestCompatibilityExpressionBranches keeps the coverage gate tied to the
// language surface added for Neo4j compatibility, rather than allowing the
// less common expression branches to regress silently.
func TestCompatibilityExpressionBranches(t *testing.T) {
	g := fixture(t)
	for _, src := range []string{
		`RETURN [1, 2, 3][1..], [1, 2, 3][..-1]`,
		`RETURN [x IN [1, 2, 3] WHERE x > 1 | x * 2]`,
		`RETURN reduce(total = 0, x IN [1, 2, 3] | total + x)`,
		`RETURN CASE WHEN 1 < 2 THEN 'yes' ELSE 'no' END`,
		`RETURN date('2020-02-03').year, localtime('12:34:56').minute`,
		`RETURN datetime('2020-02-03T12:34:56Z').epochMillis`,
		`RETURN duration('P1Y2M3DT4H5M6S').months`,
		`RETURN point({x: 1.0, y: 2.0, crs: 'cartesian'}).x`,
		`RETURN distance(point({x: 0.0, y: 0.0, crs: 'cartesian'}), point({x: 3.0, y: 4.0, crs: 'cartesian'}))`,
		`MATCH (n:Person) RETURN n.name ORDER BY n.name LIMIT 2`,
		`MATCH (n:Person) WHERE n.name =~ 'A.*' RETURN n.name`,
		`MATCH (n:Person) RETURN n.name, n.age IS NOT NULL ORDER BY n.age DESC`,
		`MATCH (n:Person {name: 'Alice'}) SET n.age = n.age + 1 RETURN n.age`,
		`MATCH (n:Person {name: 'Alice'}) SET n += {city: 'Rome'} RETURN n.city`,
	} {
		run(t, g, src)
	}
}

func TestCompatibilityMetadataAndWireValueHelpers(t *testing.T) {
	g := fixture(t)
	ResetProcedures()
	if signature, ok := ProcedureSignature("db.ping"); !ok || signature == "" {
		t.Fatalf("db.ping signature = %q, %v", signature, ok)
	}
	if _, ok := ProcedureSignature("missing.procedure"); ok {
		t.Fatal("unknown procedure unexpectedly has a signature")
	}
	if description, _, _, _ := ProcedureMetadata("db.ping"); description == "" {
		t.Fatal("db.ping metadata has no description")
	}
	if ProcedureIsAdmin("missing.procedure") || !ProcedureIsAdmin("dbms.listConfig") {
		t.Fatal("procedure admin metadata mismatch")
	}
	if _, ok := ProcedureDisplayMode("db.ping"); !ok {
		t.Fatal("db.ping display mode missing")
	}
	if _, ok := ProcedureOptions("db.ping"); !ok {
		t.Fatal("db.ping options missing")
	}
	if names := RegisteredProcedureNames(); len(names) == 0 || !HasWriteProcedure("db.create.setNodeVectorProperty") {
		t.Fatal("procedure registry metadata incomplete")
	}

	now := time.Date(2020, time.February, 3, 4, 5, 6, 7, time.FixedZone("x", 3600))
	if NewDateValue(now).Time() != now || NewDateTimeValue(now).Time() != now || NewLocalDateTimeValue(now).Time() != now || NewTimeValue(now).Time() != now || NewLocalTimeValue(now).Time() != now {
		t.Fatal("temporal constructors did not preserve their value")
	}
	if duration := NewDurationValue(1, 2, 3, 4); duration.Months != 1 || duration.Days != 2 || duration.Seconds != 3 || duration.Nanos != 4 {
		t.Fatalf("duration constructor = %#v", duration)
	}
	if point := NewPoint3DValue(1, 2, 3, 9157); !point.HasZ || point.SRID != 9157 {
		t.Fatalf("3D point constructor = %#v", point)
	}
	if score := vectorSimilarityScore(vectordb.Cosine, 0.25); score != 0.875 {
		t.Fatalf("cosine score = %v", score)
	}
	if score := vectorSimilarityScore(vectordb.L2, 3); score <= 0 || score >= 1 {
		t.Fatalf("euclidean score = %v", score)
	}
	if _, _, _, err := fulltextQueryOptions([]any{nil, nil, "bad"}, "standard"); err == nil {
		t.Fatal("non-map fulltext options should fail")
	}
	if skip, limit, analyzer, err := fulltextQueryOptions([]any{nil, nil, map[string]any{"skip": int64(2), "limit": int64(3), "analyzer": "english"}}, "standard"); err != nil || skip != 2 || limit != 3 || analyzer != "english" {
		t.Fatalf("fulltext options = %d, %d, %q, %v", skip, limit, analyzer, err)
	}
	plain := &Result{Rows: [][]any{{int64(1)}}}
	if len(plain.WireRows()) != 1 {
		t.Fatal("WireRows did not return rendered rows")
	}
	typed := &Result{Rows: [][]any{{"rendered"}}, RawRows: [][]any{{int64(1)}}}
	if typed.WireRows()[0][0] != int64(1) {
		t.Fatal("WireRows did not prefer typed rows")
	}
	if !sameProperty(PropExpr{Target: VarExpr{Name: "n"}, Key: "age"}, VarExpr{Name: "n"}, "age") || sameProperty(PropExpr{Target: VarExpr{Name: "m"}, Key: "age"}, VarExpr{Name: "n"}, "age") {
		t.Fatal("sameProperty identity mismatch")
	}
	item := SetItem{Target: VarExpr{Name: "n"}, Key: "age", Value: BinExpr{Op: "+", L: PropExpr{Target: VarExpr{Name: "n"}, Key: "age"}, R: LitExpr{Val: int64(2)}}}
	if value, ok := additivePropertyDelta(row{"n": g.Node(0)}, NewEvalCtx(g, nil), item); !ok || value != int64(2) {
		t.Fatalf("additive property delta = %#v, %v", value, ok)
	}
	rightItem := item
	rightItem.Value = BinExpr{Op: "+", L: LitExpr{Val: int64(3)}, R: PropExpr{Target: VarExpr{Name: "n"}, Key: "age"}}
	if value, ok := additivePropertyDelta(row{"n": g.Node(0)}, NewEvalCtx(g, nil), rightItem); !ok || value != int64(3) {
		t.Fatalf("right-hand additive property delta = %#v, %v", value, ok)
	}
	for _, invalid := range []SetItem{
		{Target: VarExpr{Name: "n"}, Key: "age", Value: LitExpr{Val: int64(1)}},
		{Target: VarExpr{Name: "n"}, Key: "age", Value: BinExpr{Op: "-", L: PropExpr{Target: VarExpr{Name: "n"}, Key: "age"}, R: LitExpr{Val: int64(1)}}},
		{Target: VarExpr{Name: "n"}, Key: "age", Value: BinExpr{Op: "+", L: PropExpr{Target: VarExpr{Name: "n"}, Key: "other"}, R: LitExpr{Val: int64(1)}}},
		{Target: VarExpr{Name: "n"}, Key: "age", Value: BinExpr{Op: "+", L: PropExpr{Target: VarExpr{Name: "n"}, Key: "age"}, R: LitExpr{Val: "x"}}},
		{Target: VarExpr{Name: "n"}, Key: "age", Value: BinExpr{Op: "+", L: PropExpr{Target: VarExpr{Name: "n"}, Key: "age"}, R: ParamExpr{Name: "missing"}}},
	} {
		if value, ok := additivePropertyDelta(row{"n": g.Node(0)}, NewEvalCtx(g, nil), invalid); ok || value != nil {
			t.Fatalf("invalid additive property delta = %#v, %v", value, ok)
		}
	}
	seconds, nanos, err := splitEpochUnits(float64(7.5), 1)
	if err != nil || seconds != 7 || nanos != 500_000_000 {
		t.Fatalf("epoch unit split = (%d, %d, %v)", seconds, nanos, err)
	}
}

func TestCompatibilitySchemaAndFulltextHelpers(t *testing.T) {
	g := fixture(t)
	tx := newTx(g, TxReadOnly, Params{"__gql.databaseInfo": map[string]any{"name": "neo4j"}})
	if value, ok := tx.ContextValue("__gql.databaseInfo"); !ok || value == nil {
		t.Fatal("transaction context value missing")
	}
	counts := statsGraphCounts(tx)
	if len(counts["nodes"].([]any)) == 0 || len(counts["relationships"].([]any)) == 0 {
		t.Fatalf("graph counts = %#v", counts)
	}
	tokens := statsTokens(tx)
	if tokens["labels"] == nil || databaseContextValue(tx, "name", "fallback") != "neo4j" || databaseContextValue(tx, "missing", "fallback") != "fallback" {
		t.Fatalf("statistics/context helpers = %#v", tokens)
	}
	if rows := derivedSchemaRows(g.Nodes(), g.Rels(), true, "5"); len(rows) == 0 {
		t.Fatal("node schema rows are empty")
	}
	if rows := derivedSchemaRows(g.Nodes(), g.Rels(), false, "5"); len(rows) == 0 {
		t.Fatal("relationship schema rows are empty")
	}
	for _, value := range []any{
		int64(1), float64(1), float32(1), true, "text", DateValue{}, LocalTimeValue{},
		TimeValue{}, LocalDateTimeValue{}, DateTimeValue{}, DurationValue{}, PointValue{},
		graph.Float32List{1, 2}, []any{int64(1)}, []any{}, nil, struct{}{},
	} {
		if schemaTypeName(value) == "" {
			t.Fatalf("schema type missing for %#v", value)
		}
	}
	if schemaCategoryName("NODE", nil) != "<any-labels>" || schemaCategoryName("NODE", []string{"A", "B`C"}) != "NODE`A`:`B``C`" {
		t.Fatal("schema category escaping mismatch")
	}
	terms := fulltextTerms("Graph, search!")
	if fulltextMatchedTerms("Graph Search", "graph", terms, "keyword") != 0 || fulltextMatchedTerms("Graph Search", "graph", terms, "standard") != 2 || fulltextMatchedTerms("graphology", "graph", []string{"graph"}, "whitespace") != 0 {
		t.Fatalf("fulltext matching mismatch: %#v", terms)
	}
	if got := fulltextTermsForAnalyzer("The running dogs", "english"); len(got) == 0 || fulltextTermsForAnalyzer("Graph  Search", "whitespace")[1] != "search" {
		t.Fatalf("analyzer terms = %#v", got)
	}
	if len(fulltextStopWordsForAnalyzer("english")) == 0 || len(fulltextStopWordsForAnalyzer("german")) == 0 || fulltextStopWordsForAnalyzer("keyword") != nil {
		t.Fatal("analyzer stopword catalog mismatch")
	}
	if text := fulltextTextForAnalyzer("The running dogs", "english"); text == "The running dogs" || fulltextTextForAnalyzer("Graph", "keyword") != "Graph" {
		t.Fatalf("analyzer text = %q", text)
	}
	if text := fulltextPropertyText(map[string]any{"title": "Graph", "body": "Search", "count": int64(1)}, []string{"title", "body", "count"}); text != "Graph Search" {
		t.Fatalf("property text = %q", text)
	}
	if start, end := fulltextWindow(10, 20, 2); start != 10 || end != 10 {
		t.Fatalf("fulltext window = %d, %d", start, end)
	}
	SetQueryLogger(nil)
	if QueryLogger() != nil {
		t.Fatal("query logger should be disabled")
	}
}

func TestRemainingCoverageBranches(t *testing.T) {
	// Keep the ordering and temporal accessors executable even when no query
	// happens to project one of the less common value types.
	g := graph.New()
	nID, _ := g.AddNode([]string{"Person"}, map[string]any{"name": "Alice"})
	n := g.Node(nID)
	rID, _ := g.AddRel("KNOWS", nID, nID, nil)
	r := g.Rel(rID)
	values := []struct {
		value any
		want  int
	}{
		{DateTimeValue{}, 0}, {LocalDateTimeValue{}, 1}, {DateValue{}, 2}, {TimeValue{}, 3}, {LocalTimeValue{}, 4},
		{DurationValue{}, 5}, {PointValue{}, 6}, {map[string]any{}, 7}, {n, 8}, {r, 9}, {[]any{}, 10}, {PathValue{}, 11},
		{"text", 12}, {UUIDValue{}, 13}, {true, 14}, {int64(1), 15}, {float64(1), 15}, {nil, 16}, {struct{}{}, 17},
	}
	for _, test := range values {
		value, want := test.value, test.want
		if got := typeRank(value); got != want {
			t.Fatalf("typeRank(%T) = %d, want %d", value, got, want)
		}
	}

	when := time.Date(2024, time.January, 7, 13, 14, 15, 123456789, time.FixedZone("Europe/Rome", 2*60*60))
	for _, key := range []string{"year", "quarter", "month", "week", "weekYear", "day", "ordinalDay", "weekDay", "dayOfWeek", "dayofweek", "dayOfQuarter"} {
		if value, ok := dateComponent(when, key); !ok || value == nil {
			t.Fatalf("dateComponent(%q) = %#v, %v", key, value, ok)
		}
	}
	if _, ok := dateComponent(when, "unknown"); ok {
		t.Fatal("unknown date component unexpectedly resolved")
	}
	for _, key := range []string{"hour", "minute", "second", "millisecond", "microsecond", "nanosecond", "timezone", "offset", "offsetminutes", "offsetMinutes", "offsetseconds", "offsetSeconds", "epochseconds", "epochSeconds", "epochmillis", "epochMillis"} {
		if value, ok := timeComponent(when, key); !ok || value == nil {
			t.Fatalf("timeComponent(%q) = %#v, %v", key, value, ok)
		}
	}
	if timezone, _ := timeComponent(time.Unix(0, 0).UTC(), "timezone"); timezone != "Z" {
		t.Fatalf("UTC timezone = %#v", timezone)
	}
	if offset, _ := timeComponent(time.Date(2024, 1, 1, 0, 0, 0, 0, time.FixedZone("negative", -90*60)), "offset"); offset != "-01:30" {
		t.Fatalf("negative offset = %#v", offset)
	}
	if _, ok := timeComponent(when, "unknown"); ok {
		t.Fatal("unknown time component unexpectedly resolved")
	}

	duration := DurationValue{Months: 14, Days: 15, Seconds: 3661, Nanos: 123456789}
	for _, key := range []string{"years", "quarters", "months", "weeks", "days", "hours", "minutes", "seconds", "milliseconds", "microseconds", "nanoseconds", "quartersofyear", "quartersOfYear", "monthsofquarter", "monthsOfQuarter", "monthsofyear", "monthsOfYear", "daysofweek", "daysOfWeek", "minutesofhour", "minutesOfHour", "secondsofminute", "secondsOfMinute", "millisecondsofsecond", "millisecondsOfSecond", "microsecondsofsecond", "microsecondsOfSecond", "nanosecondsofsecond", "nanosecondsOfSecond"} {
		if value, ok := durationComponent(duration, key); !ok || value == nil {
			t.Fatalf("durationComponent(%q) = %#v, %v", key, value, ok)
		}
	}
	if _, ok := durationComponent(duration, "unknown"); ok {
		t.Fatal("unknown duration component unexpectedly resolved")
	}
	for _, test := range []struct {
		value any
		key   string
	}{
		{NewDateValue(when), "year"}, {NewLocalDateTimeValue(when), "year"}, {NewDateTimeValue(when), "year"},
		{NewTimeValue(when), "hour"}, {NewLocalTimeValue(when), "hour"}, {duration, "days"},
		{NewPoint3DValue(1, 2, 3, 9157), "x"},
	} {
		if value, ok := temporalAccessor(test.value, test.key); !ok || value == nil {
			t.Fatalf("temporalAccessor(%T, %s) = %#v, %v", test.value, test.key, value, ok)
		}
	}
	if _, ok := temporalAccessor(PointValue{X: 1, Y: 2}, "z"); ok {
		t.Fatal("2D point unexpectedly exposed z")
	}
	if _, ok := temporalAccessor(struct{}{}, "year"); ok {
		t.Fatal("unknown temporal type unexpectedly resolved")
	}

	if !dataLeavesCovered(VarExpr{Name: "n"}, map[string]bool{exprText(VarExpr{Name: "n"}): true}) {
		t.Fatal("known variable should be covered")
	}
	if dataLeavesCovered(PropExpr{Target: VarExpr{Name: "n"}, Key: "missing"}, map[string]bool{}) {
		t.Fatal("unknown property should not be covered")
	}
	if dataLeavesCovered(LitExpr{Val: int64(1)}, map[string]bool{}) {
		t.Fatal("literal should not provide a data leaf")
	}
	if dataLeavesCovered(CallExpr{Name: "count", Args: []Expr{VarExpr{Name: "n"}}}, map[string]bool{}) {
		t.Fatal("aggregate arguments should not provide grouping leaves")
	}

	for _, src := range []string{
		`RETURN EXISTS { (n:Person) }`,
		`RETURN EXISTS { (n:Person) WHERE n.name = 'Alice' }`,
		`RETURN EXISTS { MATCH (n:Person) RETURN n }`,
	} {
		if _, err := Parse(src); err != nil {
			t.Fatalf("parse %q: %v", src, err)
		}
	}
	if _, err := Parse(`RETURN EXISTS {}`); err == nil {
		t.Fatal("empty subquery unexpectedly parsed")
	}

	for _, name := range []string{"all", "any", "none", "single"} {
		for _, item := range []any{true, false, nil} {
			pc := PredCallExpr{Name: name, Var: "x", List: ListExpr{Elems: []Expr{LitExpr{Val: item}}}, Where: VarExpr{Name: "x"}}
			if _, err := evalPredCall(row{}, NewEvalCtx(g, nil), pc); err != nil && item != "bad" {
				t.Fatalf("predicate %s(%#v): %v", name, item, err)
			}
		}
	}
	if errString(nil) != "" || errString(errors.New("boom")) != "boom" {
		t.Fatal("errString result mismatch")
	}
	if literal, ok := literalOrRowValue(nil, nil, LitExpr{Val: int64(1)}); !ok || literal != int64(1) {
		t.Fatalf("literal probe = %#v, %v", literal, ok)
	}
	if _, ok := literalOrRowValue(nil, nil, LitExpr{Val: nil}); ok {
		t.Fatal("null literal should not be an index probe")
	}
	if _, ok := literalOrRowValue(nil, nil, VarExpr{Name: "n"}); ok {
		t.Fatal("row expression without context should not be an index probe")
	}
	ctx := NewEvalCtx(g, nil)
	if value, ok := literalOrRowValue(ctx, row{"n": int64(1)}, VarExpr{Name: "n"}); !ok || value != int64(1) {
		t.Fatalf("row probe = %#v, %v", value, ok)
	}
	if _, ok := literalOrRowValue(ctx, row{}, VarExpr{Name: "n"}); ok {
		t.Fatal("missing row value should not be an index probe")
	}

	if !nodeHasAnyLabel(n, nil) || !nodeHasAnyLabel(n, []string{"Missing", "Person"}) || nodeHasAnyLabel(n, []string{"Missing"}) {
		t.Fatal("node label matching mismatch")
	}
	if got := (PointValue{X: 1, Y: 2}).String(); got != "point({x: 1, y: 2})" {
		t.Fatalf("2D point string = %q", got)
	}
	if got := NewPoint3DValue(1, 2, 3, 9157).String(); got != "point({x: 1, y: 2, z: 3})" {
		t.Fatalf("3D point string = %q", got)
	}
	parsed, err := lex("RETURN 1")
	if err != nil {
		t.Fatal(err)
	}
	p := &parser{toks: parsed}
	if p.peekN(1).kind == tEOF || p.peekN(99).kind != tEOF {
		t.Fatal("peekN bounds mismatch")
	}
	tx := newTx(g, TxReadOnly, nil)
	if _, ok := tx.FulltextIndex("missing"); ok {
		t.Fatal("fulltext index unexpectedly found in graph without catalog")
	}
	if _, ok := tx.VectorIndex("missing"); ok {
		t.Fatal("vector index unexpectedly found in graph without catalog")
	}
	for _, input := range []string{"+123456", "-123456"} {
		if seconds, ok := parseOffset(input); !ok || seconds == 0 {
			t.Fatalf("parseOffset(%q) = %d, %v", input, seconds, ok)
		}
	}
	if _, ok := parseOffset("+1234567"); ok {
		t.Fatal("overlong offset unexpectedly parsed")
	}
	if tokens, err := lex(";"); err != nil || len(tokens) < 2 || tokens[0].kind != tSemi {
		t.Fatalf("semicolon lexing = %#v, %v", tokens, err)
	}
	if tokens, err := lex("!="); err != nil || len(tokens) < 2 || tokens[0].kind != tNeq {
		t.Fatalf("not-equal lexing = %#v, %v", tokens, err)
	}
	gs := &groupState{nonAgg: map[int]any{1: "old"}, aggs: map[int]*aggAccum{2: {rows: 1, values: []any{int64(1)}}}}
	gs.merge(&groupState{nonAgg: map[int]any{1: "new"}, aggs: map[int]*aggAccum{2: {rows: 2, values: []any{int64(2)}}, 3: {values: []any{"x"}}}, src: row{"n": n}})
	if gs.nonAgg[1] != "new" || gs.aggs[2].rows != 3 || len(gs.aggs[2].values) != 2 || gs.aggs[3].rows != 1 || gs.src == nil {
		t.Fatalf("group merge result = %#v", gs)
	}
	for _, word := range []string{"finissements", "agissant", "rapidement"} {
		if frenchLightStem(word) == "" {
			t.Fatalf("frenchLightStem(%q) is empty", word)
		}
	}
	ResetProcedures()
	showUser, ok := lookupProcedure("dbms.showCurrentUser")
	if !ok {
		t.Fatal("dbms.showCurrentUser is not registered")
	}
	if rows, err := showUser.Fn(newTx(g, TxReadOnly, nil), nil); err != nil || rows[0][0] != "neo4j" {
		t.Fatalf("default current user = %#v, %v", rows, err)
	}
	if rows, err := showUser.Fn(newTx(g, TxReadOnly, Params{"__gql.principal": "alice"}), nil); err != nil || rows[0][0] != "alice" || rows[0][1] != nil {
		t.Fatalf("authenticated current user = %#v, %v", rows, err)
	}
	stats, ok := lookupProcedure("db.stats.retrieveAllAnonymized")
	if !ok {
		t.Fatal("db.stats.retrieveAllAnonymized is not registered")
	}
	if rows, err := stats.Fn(newTx(g, TxReadOnly, nil), []any{"token"}); err != nil || len(rows) != 4 {
		t.Fatalf("anonymized stats = %#v, %v", rows, err)
	}
}
