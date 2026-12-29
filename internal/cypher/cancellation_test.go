package cypher

import (
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
	neo4j "github.com/neo4j/neo4j-go-driver/v5/neo4j"
)

type cancellationProbe struct {
	checks int
	limit  int
}

type retryCancellationProbe struct {
	cancelled atomic.Bool
	cancelAt  atomic.Int64
}

func (p *retryCancellationProbe) IsCancelled() bool { return p.cancelled.Load() }

func TestTransactionalRetryBackoffHonorsCancellation(t *testing.T) {
	probe := &retryCancellationProbe{}
	commits := 0
	params := Params{
		"__gql.cancel": probe,
		TransactionBatchCommitParam: TransactionBatchCommitFunc(func(_, _ *graph.Graph) error {
			commits++
			if commits == 6 {
				time.AfterFunc(20*time.Millisecond, func() {
					probe.cancelAt.Store(time.Now().UnixNano())
					probe.cancelled.Store(true)
				})
			}
			return transientCommitTestError{}
		}),
	}
	query := mustParse(t, `UNWIND [1] AS x CALL (x) { CREATE (:RetryCancellation {value: x}) RETURN x AS result } IN TRANSACTIONS ON ERROR RETRY FOR 5 SECONDS`)
	started := time.Now()
	_, err := ExecParams(graph.New(), query, params)
	if !errors.Is(err, ErrQueryTerminated) {
		t.Fatalf("canceled retry error = %v, want ErrQueryTerminated", err)
	}
	if commits != 6 {
		t.Fatalf("batch commit attempts after cancellation = %d, want cancellation during sixth backoff to stop before another attempt", commits)
	}
	canceledAt := time.Unix(0, probe.cancelAt.Load())
	if canceledAt.IsZero() {
		t.Fatal("retry cancellation timer did not fire")
	}
	if elapsed := time.Since(canceledAt); elapsed > 150*time.Millisecond {
		t.Fatalf("retry backoff delayed cancellation for %s (total query time %s)", elapsed, time.Since(started))
	}
}

func TestTransactionalErrorModesDoNotSwallowQueryCancellation(t *testing.T) {
	for _, query := range []string{
		`UNWIND [1, 2] AS x CALL (x) { CREATE (:CancelBatch {x: x}) } IN TRANSACTIONS OF 1 ROW ON ERROR CONTINUE REPORT STATUS AS status RETURN x, status.committed`,
		`UNWIND [1, 2] AS x CALL (x) { CREATE (:CancelBatch {x: x}) } IN TRANSACTIONS OF 1 ROW ON ERROR BREAK REPORT STATUS AS status RETURN x, status.committed`,
		`UNWIND [1, 2] AS x CALL (x) { CREATE (:CancelBatch {x: x}) } IN 1 CONCURRENT TRANSACTIONS OF 1 ROW ON ERROR CONTINUE REPORT STATUS AS status RETURN x, status.committed`,
		`UNWIND [1, 2] AS x CALL (x) { CREATE (:CancelBatch {x: x}) } IN 1 CONCURRENT TRANSACTIONS OF 1 ROW ON ERROR BREAK REPORT STATUS AS status RETURN x, status.committed`,
	} {
		t.Run(query, func(t *testing.T) {
			g := graph.New()
			probe := &cancellationProbe{limit: 2}
			_, err := ExecParams(g, mustParse(t, query), Params{"__gql.cancel": probe})
			if !errors.Is(err, ErrQueryTerminated) {
				t.Fatalf("cancellation error = %v, want ErrQueryTerminated", err)
			}
			if probe.checks != 3 {
				t.Fatalf("execution continued after cancellation for %d checks, want immediate propagation after check 3", probe.checks)
			}
			if g.NodeCount() != 0 {
				t.Fatalf("canceled batch committed %d nodes", g.NodeCount())
			}
		})
	}
}

func TestTransactionalErrorModesPropagateRemoteTermination(t *testing.T) {
	for _, concurrency := range []string{"IN ", "IN 1 CONCURRENT "} {
		t.Run(strings.TrimSpace(concurrency), func(t *testing.T) {
			calls := atomic.Int32{}
			params := Params{
				TransactionSubqueryRouterParam: TransactionSubqueryRouter(func(string, *Query, string, Params, []map[string]any) ([]TransactionSubqueryRow, error) {
					calls.Add(1)
					return nil, &neo4j.Neo4jError{Code: "Neo.ClientError.Transaction.Terminated"}
				}),
			}
			query := mustParse(t, `UNWIND [1, 2] AS x CALL (x) { USE remote CREATE (:RemoteBatch {x: x}) RETURN x AS out } `+concurrency+`TRANSACTIONS OF 1 ROW ON ERROR CONTINUE REPORT STATUS AS status RETURN out`)
			_, err := ExecParams(graph.New(), query, params)
			neoErr, ok := err.(*neo4j.Neo4jError)
			if !ok || neoErr.Code != "Neo.ClientError.Transaction.Terminated" {
				t.Fatalf("remote termination error = %v, want Neo.ClientError.Transaction.Terminated", err)
			}
			if got := calls.Load(); got != 1 {
				t.Fatalf("remote batches attempted after termination = %d, want 1", got)
			}
		})
	}
}

func (p *cancellationProbe) IsCancelled() bool {
	p.checks++
	limit := p.limit
	if limit == 0 {
		limit = 2
	}
	return p.checks > limit
}

func TestRangeHonorsCooperativeCancellation(t *testing.T) {
	query, err := Parse("RETURN range(1, 100000000) AS values")
	if err != nil {
		t.Fatal(err)
	}
	probe := &cancellationProbe{}
	_, err = ExecParams(graph.New(), query, Params{"__gql.cancel": probe})
	if !errors.Is(err, ErrQueryTerminated) {
		t.Fatalf("canceled range error = %v, want ErrQueryTerminated", err)
	}
	if probe.checks < 3 {
		t.Fatalf("cancellation checked only %d times", probe.checks)
	}
}

func TestMatcherHonorsCooperativeCancellation(t *testing.T) {
	g := graph.New()
	for i := 0; i < 10000; i++ {
		if _, err := g.AddNode(nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	query, err := Parse("MATCH (n) RETURN n")
	if err != nil {
		t.Fatal(err)
	}
	probe := &cancellationProbe{}
	_, err = ExecParams(g, query, Params{"__gql.cancel": probe})
	if !errors.Is(err, ErrQueryTerminated) {
		t.Fatalf("canceled matcher error = %v, want ErrQueryTerminated", err)
	}
	if probe.checks < 3 {
		t.Fatalf("matcher cancellation checked only %d times", probe.checks)
	}
}

func TestStreamingAggregateHonorsCooperativeCancellation(t *testing.T) {
	g := graph.New()
	start, err := g.AddNode(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	end, err := g.AddNode(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.AddRel("LINK", start, end, nil); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		next, err := g.AddNode(nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := g.AddRel("LINK", start, next, nil); err != nil {
			t.Fatal(err)
		}
	}
	query, err := Parse("MATCH ()-[r:LINK]->() RETURN count(r) AS total")
	if err != nil {
		t.Fatal(err)
	}
	probe := &cancellationProbe{}
	_, err = ExecParams(g, query, Params{"__gql.cancel": probe})
	if !errors.Is(err, ErrQueryTerminated) {
		t.Fatalf("canceled streaming aggregate error = %v, want ErrQueryTerminated", err)
	}
}

func TestDenseStreamingAggregateHonorsCooperativeCancellation(t *testing.T) {
	engine := graph.NewDense()
	start, err := engine.AddNode(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	end, err := engine.AddNode(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	for range 3 {
		engine.AddEdge("LINK", start, end)
	}
	engine.BuildCSR()
	g := graph.NewWithEngine(engine)
	query := mustParse(t, `MATCH ()-[r:LINK]->() RETURN count(*) AS all, count(r) AS rels`)
	probe := &cancellationProbe{}
	_, err = ExecParams(g, query, Params{"__gql.cancel": probe})
	if !errors.Is(err, ErrQueryTerminated) {
		t.Fatalf("canceled dense streaming aggregate error = %v, want ErrQueryTerminated", err)
	}
}

func TestStreamingAggregateChecksCancellationAcrossIsolatedNodes(t *testing.T) {
	g := graph.New()
	for range 3 {
		if _, err := g.AddNode(nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	query := mustParse(t, `MATCH ()-[r:LINK]->() RETURN count(*)`)
	probe := &cancellationProbe{}
	_, err := ExecParams(g, query, Params{"__gql.cancel": probe})
	if !errors.Is(err, ErrQueryTerminated) {
		t.Fatalf("canceled empty streaming scan error = %v, want ErrQueryTerminated", err)
	}
}

func TestStreamingAggregatePreservesResultAfterScan(t *testing.T) {
	g := graph.New()
	start, err := g.AddNode(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	end, err := g.AddNode(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.AddRel("LINK", start, end, nil); err != nil {
		t.Fatal(err)
	}
	query, err := Parse("MATCH (a)-[r:LINK]->(b) RETURN count(b) AS total")
	if err != nil {
		t.Fatal(err)
	}
	result, err := Exec(g, query)
	if err != nil || result.RowCount() != 1 || result.Rows[0][0] != int64(1) {
		t.Fatalf("streaming aggregate result = %#v err=%v", result, err)
	}
}

func TestVariableLengthMatcherHonorsCooperativeCancellation(t *testing.T) {
	g := graph.New()
	var previous uint64
	for i := 0; i < 1000; i++ {
		id, err := g.AddNode(nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if i > 0 {
			if _, err := g.AddRel("LINK", previous, id, nil); err != nil {
				t.Fatal(err)
			}
		}
		previous = id
	}
	query, err := Parse("MATCH p=(a)-[:LINK*1..1000]->(b) RETURN p")
	if err != nil {
		t.Fatal(err)
	}
	probe := &cancellationProbe{limit: 100}
	_, err = ExecParams(g, query, Params{"__gql.cancel": probe})
	if !errors.Is(err, ErrQueryTerminated) {
		t.Fatalf("canceled variable-length matcher error = %v, want ErrQueryTerminated", err)
	}
}

func TestRelationshipMatcherCancellationBoundaries(t *testing.T) {
	g := graph.New()
	start, err := g.AddNode(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	end, err := g.AddNode(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	relID, err := g.AddRel("LINK", start, end, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx := NewEvalCtx(g, Params{"__gql.cancel": &cancellationProbe{limit: -1}})
	frames := []matchFrame{{path: []any{g.Node(start)}}}
	_, _, _, err = expandRel(g, ctx, frames, RelElem{Dir: DirOutgoing, Types: []string{"LINK"}}, NodeElem{})
	if !errors.Is(err, ErrQueryTerminated) {
		t.Fatalf("relationship cancellation error = %v", err)
	}
	ctx = NewEvalCtx(g, Params{"__gql.cancel": &cancellationProbe{limit: -1}})
	_, err = expandVarLengthFromList(g, ctx, frames[0], g.Node(start), RelElem{Dir: DirOutgoing}, NodeElem{}, []any{g.Rel(relID)})
	if !errors.Is(err, ErrQueryTerminated) {
		t.Fatalf("bound-list cancellation error = %v", err)
	}
}

func TestProcedureCancellationABI(t *testing.T) {
	if err := newTx(graph.New(), TxReadOnly, Params{}).CheckCancelled(); err != nil {
		t.Fatalf("uncancelled procedure check = %v", err)
	}
	probe := &cancellationProbe{limit: 2}
	tx := newTx(graph.New(), TxReadOnly, Params{"__gql.cancel": probe})
	procedure := &Procedure{Fn: func(tx *Tx, _ []any) ([][]any, error) {
		for i := 0; i < 100000; i++ {
			if err := tx.CheckCancelled(); err != nil {
				return nil, err
			}
		}
		return nil, nil
	}}
	_, err := procedure.Fn(tx, nil)
	if !errors.Is(err, ErrQueryTerminated) {
		t.Fatalf("custom procedure cancellation error = %v, want ErrQueryTerminated", err)
	}
}

func TestBuiltInSearchProceduresHonorCancellation(t *testing.T) {
	ResetProcedures()
	g := graph.New()
	catalog := graph.NewIndexCatalog()
	catalog.PutFulltext(graph.FulltextIndex{Name: "docs", Labels: []string{"Doc"}, Properties: []string{"text"}})
	catalog.PutFulltext(graph.FulltextIndex{Name: "rels", EntityType: "RELATIONSHIP", RelationshipTypes: []string{"LINK"}, Properties: []string{"text"}})
	catalog.PutVector(graph.VectorIndex{Name: "vectors", Label: "Doc", Property: "embedding", Dimensions: 2})
	catalog.PutVector(graph.VectorIndex{Name: "relVectors", EntityType: "RELATIONSHIP", RelationshipTypes: []string{"LINK"}, Property: "embedding", Dimensions: 2})
	g.SetIndexCatalog(catalog)
	a, err := g.AddNode([]string{"Doc"}, graph.Properties{"text": "graph", "embedding": []any{1.0, 0.0}})
	if err != nil {
		t.Fatal(err)
	}
	b, err := g.AddNode([]string{"Doc"}, graph.Properties{"text": "search", "embedding": []any{0.0, 1.0}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.AddRel("LINK", a, b, graph.Properties{"text": "graph", "embedding": []any{1.0, 0.0}}); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		args []any
	}{
		{"node fulltext", []any{"docs", "graph"}},
		{"relationship fulltext", []any{"rels", "graph"}},
		{"node vector", []any{"vectors", int64(1), []any{1.0, 0.0}}},
		{"relationship vector", []any{"relVectors", int64(1), []any{1.0, 0.0}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := procInvoke(g, map[string]string{
				"node fulltext":         "db.index.fulltext.queryNodes",
				"relationship fulltext": "db.index.fulltext.queryRelationships",
				"node vector":           "db.index.vector.queryNodes",
				"relationship vector":   "db.index.vector.queryRelationships",
			}[tc.name], tc.args, Params{"__gql.cancel": &cancellationProbe{limit: -1}})
			if !errors.Is(err, ErrQueryTerminated) {
				t.Fatalf("canceled procedure error = %v, want ErrQueryTerminated", err)
			}
		})
	}
}
