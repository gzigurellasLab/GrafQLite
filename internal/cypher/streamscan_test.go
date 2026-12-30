package cypher

import (
	"errors"
	"reflect"
	"slices"
	"sort"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// buildDenseEdges builds a small dense graph and returns it plus the node IDs. Edges:
//
//	0: A -E-> B
//	1: A -E-> C
//	2: B -E-> C
//	3: C -X-> A
func buildDenseEdges(t *testing.T) (*graph.Graph, uint64, uint64, uint64) {
	t.Helper()
	d := graph.NewDense()
	a, eA := d.AddNode([]string{"A"}, nil)
	b, eB := d.AddNode([]string{"B"}, nil)
	c, eC := d.AddNode([]string{"C"}, nil)
	if eA != nil || eB != nil || eC != nil {
		t.Fatalf("AddNode: %v / %v / %v", eA, eB, eC)
	}
	d.AddEdge("E", a, b)
	d.AddEdge("E", a, c)
	d.AddEdge("E", b, c)
	d.AddEdge("X", c, a)
	d.BuildCSR() // finalize buffered edges into CSR so they are traversable
	return graph.NewWithEngine(d), a, b, c
}

func eqInt(t *testing.T, col []any, want int64, msg string) {
	t.Helper()
	if len(col) != 1 || !reflect.DeepEqual(col[0], want) {
		t.Fatalf("%s: got %v, want [%d]", msg, col, want)
	}
}

// TestStreamScanPlainCountFastPath verifies plain counts over a dense full-scan take the allocation-free CSR fast path and return
// correct totals, with and without a single-type filter.
func TestStreamScanPlainCountFastPath(t *testing.T) {
	g, _, _, _ := buildDenseEdges(t)
	res := run(t, g, `MATCH ()-[r:E]->() RETURN count(r) AS c`)
	eqInt(t, col(res, 0), 3, "count(r)")
	res = run(t, g, `MATCH ()-[r]->() RETURN count(*) AS c`)
	eqInt(t, col(res, 0), 4, "count(*)")
}

// TestStreamScanConstrainedFallsBack verifies that an end-node constraint routes to the generic per-edge path (fresh Relationship +
// nodeMatches on the endpoint) and filters correctly.
func TestStreamScanConstrainedFallsBack(t *testing.T) {
	g, _, bID, _ := buildDenseEdges(t)
	_ = bID
	res := run(t, g, `MATCH ()-[r:E]->(x:B) RETURN count(r) AS c`)
	eqInt(t, col(res, 0), 1, "constrained count(r)") // only A -E-> B ends at a :B node
}

func TestStreamScanFallsBackForFiltersAndProjectionModifiers(t *testing.T) {
	g, _, _, _ := buildDenseEdges(t)
	for _, query := range []string{
		`MATCH ()-[r:E]->() WHERE r.missing = 1 RETURN count(r)`,
		`MATCH (n WHERE n:A)-[r:E]->() RETURN count(r)`,
		`MATCH ()-[r:E WHERE r.missing = 1]->() RETURN count(r)`,
		`MATCH ()-[r:E]->(n WHERE n:A) RETURN count(r)`,
		`MATCH p = ()-[r:E]->() RETURN count(r)`,
		`MATCH (n)-[r:E]->(n) RETURN count(r)`,
		`MATCH ()-[r:E]-() RETURN count(r)`,
		`MATCH ()-[r:E]->() RETURN DISTINCT count(r)`,
		`MATCH ()-[r:E]->() RETURN count(r) LIMIT 0`,
	} {
		parsed, err := Parse(query)
		if err != nil {
			t.Fatalf("parse fallback query %q: %v", query, err)
		}
		if _, _, _, _, _, ok := detectStreamShape(parsed); ok {
			t.Errorf("stream detector accepted query with semantics it does not model: %s", query)
		}
	}
	malformed := mustParse(t, `MATCH ()-[r:E]->() RETURN count(r)`)
	match := malformed.Clauses[0].(MatchClause)
	pattern := match.Patterns[0]
	pattern.Elements[1] = NodeElem{}
	match.Patterns[0] = pattern
	malformed.Clauses[0] = match
	if _, _, _, _, _, ok := detectStreamShape(malformed); ok {
		t.Fatal("stream detector accepted an AST with a non-relationship middle element")
	}
	unsupportedDirection := mustParse(t, `MATCH ()-[r:E]->() RETURN count(r)`)
	match = unsupportedDirection.Clauses[0].(MatchClause)
	pattern = match.Patterns[0]
	relationship := pattern.Elements[1].(RelElem)
	relationship.Dir = Direction(99)
	pattern.Elements[1] = relationship
	match.Patterns[0] = pattern
	unsupportedDirection.Clauses[0] = match
	if _, _, _, _, _, ok := detectStreamShape(unsupportedDirection); ok {
		t.Fatal("stream detector accepted an unknown relationship direction")
	}
	nonAggregateProjection := mustParse(t, `MATCH ()-[r:E]->() RETURN count(r)`)
	returnClause := nonAggregateProjection.Clauses[1].(ReturnClause)
	returnClause.Projection.Items[0].Expr = LitExpr{Val: int64(1)}
	nonAggregateProjection.Clauses[1] = returnClause
	if _, _, _, _, _, ok := detectStreamShape(nonAggregateProjection); ok {
		t.Fatal("stream detector accepted a non-aggregate projection")
	}
	for _, deniedKind := range []string{"NODE", "RELATIONSHIP"} {
		filtered, err := ExecParams(g, mustParse(t, `MATCH ()-[r:E]->() RETURN count(*)`), Params{
			EntityAccessFilterParam: EntityAccessFilter(func(kind string, _ any, _ *graph.Graph) (bool, error) {
				return kind != deniedKind, nil
			}),
		})
		if err != nil || !reflect.DeepEqual(col(filtered, 0), []any{int64(0)}) {
			t.Fatalf("streaming count bypassed %s visibility filtering: result=%#v err=%v", deniedKind, filtered, err)
		}
	}
}

func TestStreamScanDoesNotCountDanglingRelationships(t *testing.T) {
	makeMemory := func() *graph.Graph {
		g := graph.New()
		start, err := g.AddNode(nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := g.AddRel("REL", start, 99, nil); err != nil {
			t.Fatal(err)
		}
		return g
	}
	makeDense := func() *graph.Graph {
		engine := graph.NewDense()
		start, err := engine.AddNode(nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		engine.AddEdge("REL", start, 99)
		engine.BuildCSR()
		return graph.NewWithEngine(engine)
	}
	for name, g := range map[string]*graph.Graph{"memory": makeMemory(), "dense": makeDense()} {
		t.Run(name, func(t *testing.T) {
			res := run(t, g, `MATCH ()-[r:REL]->() RETURN count(r)`)
			eqInt(t, col(res, 0), 0, "dangling relationship count")
		})
	}
}

func TestStreamScanIncomingAndEmptyDenseCounts(t *testing.T) {
	g, _, _, _ := buildDenseEdges(t)
	incoming := run(t, g, `MATCH ()<-[r:E]-() RETURN count(r)`)
	eqInt(t, col(incoming, 0), 3, "incoming relationship count")

	empty := graph.NewDense()
	empty.BuildCSR()
	res := run(t, graph.NewWithEngine(empty), `MATCH ()-[r]->() RETURN count(*)`)
	eqInt(t, col(res, 0), 0, "empty dense relationship count")
}

func TestDenseStreamingAggregateMultiCountAndTypeFilter(t *testing.T) {
	g, _, _, _ := buildDenseEdges(t)
	result := run(t, g, `MATCH ()-[r:E]->() RETURN count(*), count(r)`)
	if !reflect.DeepEqual(result.Rows, [][]any{{int64(3), int64(3)}}) {
		t.Fatalf("dense streaming aggregate counts = %#v, want [[3 3]]", result.Rows)
	}
}

func TestMemoryStreamingAggregateBindsStartVariable(t *testing.T) {
	g := graph.New()
	start, _ := g.AddNode(nil, nil)
	firstEnd, _ := g.AddNode(nil, nil)
	secondEnd, _ := g.AddNode(nil, nil)
	for _, end := range []uint64{firstEnd, secondEnd} {
		if _, err := g.AddRel("LINK", start, end, nil); err != nil {
			t.Fatal(err)
		}
	}
	result := run(t, g, `MATCH (s)-[:LINK]->() RETURN count(s)`)
	eqInt(t, col(result, 0), 2, "start-variable count")
}

func TestStreamingAggregateReportsReductionErrors(t *testing.T) {
	g := graph.New()
	start, _ := g.AddNode(nil, nil)
	end, _ := g.AddNode(nil, nil)
	if _, err := g.AddRel("LINK", start, end, graph.Properties{"value": "not a number"}); err != nil {
		t.Fatal(err)
	}
	query := mustParse(t, `MATCH ()-[r:LINK]->() RETURN sum(r.value)`)
	if _, err := Exec(g, query); err == nil {
		t.Fatal("streaming SUM accepted a non-numeric relationship value")
	}
}

func TestCountArgIsRelVarCoverage(t *testing.T) {
	for _, test := range []struct {
		call CallExpr
		name string
		want bool
	}{
		{CallExpr{Args: []Expr{VarExpr{Name: "r"}}}, "r", true},
		{CallExpr{Args: []Expr{VarExpr{Name: "r"}}}, "", false},
		{CallExpr{Args: []Expr{LitExpr{Val: int64(1)}}}, "r", false},
		{CallExpr{Args: []Expr{VarExpr{Name: "r"}, VarExpr{Name: "s"}}}, "r", false},
	} {
		if got := countArgIsRelVar(&test.call, test.name); got != test.want {
			t.Errorf("countArgIsRelVar(%#v, %q) = %t, want %t", test.call, test.name, got, test.want)
		}
	}
}

func TestStreamingAggregateDoesNotRetryUserFunctionAfterError(t *testing.T) {
	const functionName = "tests.streamScanFailureOnce"
	wantErr := errors.New("streaming UDF failed once")
	for _, storage := range []string{"memory", "dense"} {
		t.Run(storage, func(t *testing.T) {
			UnregisterUserFunction(functionName)
			calls := 0
			if err := RegisterUserFunction(functionName, "Fails on its first call.", "tests.streamScanFailureOnce(value :: ANY) :: ANY", "ANY", 1, 1, nil, func(args []any) (any, error) {
				calls++
				if calls == 1 {
					return nil, wantErr
				}
				return args[0], nil
			}); err != nil {
				t.Fatal(err)
			}
			defer UnregisterUserFunction(functionName)

			var g *graph.Graph
			if storage == "memory" {
				g = graph.New()
			} else {
				engine := graph.NewDense()
				start, err := engine.AddNode(nil, nil)
				if err != nil {
					t.Fatal(err)
				}
				end, err := engine.AddNode(nil, nil)
				if err != nil {
					t.Fatal(err)
				}
				for range 2 {
					engine.AddEdge("LINK", start, end)
				}
				engine.BuildCSR()
				g = graph.NewWithEngine(engine)
			}
			if storage == "memory" {
				start, _ := g.AddNode(nil, nil)
				end, _ := g.AddNode(nil, nil)
				for range 2 {
					if _, err := g.AddRel("LINK", start, end, graph.Properties{"value": int64(1)}); err != nil {
						t.Fatal(err)
					}
				}
			}
			query := mustParse(t, `MATCH ()-[r:LINK]->() RETURN sum(tests.streamScanFailureOnce(r.value))`)
			if _, err := Exec(g, query); !errors.Is(err, wantErr) {
				t.Fatalf("query error = %v, want original streaming UDF error", err)
			}
			if calls != 1 {
				t.Fatalf("streaming UDF was invoked %d times after its first-call failure, want once", calls)
			}
		})
	}
}

// TestStreamScanCollectNoAliasing verifies that a value-retaining aggregate (collect) is not corrupted by Relationship-object reuse:
// the three E edges must come back as distinct IDs {0,1,2}, not three copies of one edge.
func TestStreamScanCollectNoAliasing(t *testing.T) {
	g, _, _, _ := buildDenseEdges(t)
	res := run(t, g, `MATCH ()-[r:E]->() RETURN collect(r) AS rs`)
	raw, ok := col(res, 0)[0].([]any)
	if !ok {
		t.Fatalf("collect(r) is not a list: %T", col(res, 0)[0])
	}
	ids := make([]int64, len(raw))
	for i, el := range raw {
		m, okM := el.(map[string]any)
		id, okID := m["id"].(int64)
		if !okM || !okID {
			t.Fatalf("collected element %d is not a rendered relationship: %#v", i, el)
		}
		ids[i] = id
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	if !reflect.DeepEqual(ids, []int64{0, 1, 2}) {
		t.Fatalf("collect(r) IDs: %v, want [0 1 2]", ids)
	}
}

func TestReturnAllColumnsOfARelationshipMatch(t *testing.T) {
	g := graph.New()
	run(t, g, "CREATE (:A {id: 1})-[:N]->(:B {id: 2})-[:N]->(:B {id: 3})")
	for _, query := range []string{"MATCH (a)-[r]->(b) RETURN *", "MATCH (b)<-[r:N]-(a) RETURN *", "MATCH (a)-[r:N]->(b:B) RETURN *"} {
		result := run(t, g, query)
		columns := slices.Sorted(slices.Values(result.Columns))
		if len(result.Rows) != 2 || !slices.Equal(columns, []string{"a", "b", "r"}) {
			t.Errorf("%s returns %d rows of %v, want 2 rows of a, b and r", query, len(result.Rows), result.Columns)
		}
	}
}
