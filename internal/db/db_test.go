package db

import (
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func TestQueryCreateAndRead(t *testing.T) {
	d, err := Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	res, err := d.Query(`CREATE (a:Person {name:"Alice"}) -[:KNOWS]-> (b:Person {name:"Bob"})`)
	if err != nil {
		t.Fatal(err)
	}
	if res.RowCount() != 0 {
		t.Fatalf("create without RETURN should be empty, got %d rows", res.RowCount())
	}

	res, err = d.Query(`MATCH (a:Person)-[:KNOWS]->(b) RETURN a.name, b.name`)
	if err != nil {
		t.Fatal(err)
	}
	if res.RowCount() != 1 || res.Rows[0][0] != "Alice" || res.Rows[0][1] != "Bob" {
		t.Fatalf("unexpected read result: %+v", res.Rows)
	}
}

func TestAdminDDLInDataQueryDoesNotSilentlySucceed(t *testing.T) {
	d, err := Open(filepath.Join(t.TempDir(), "admin-subquery.gqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	for _, test := range []struct {
		name, query string
	}{
		{
			name:  "subquery_noop",
			query: `CALL { CREATE INDEX subquery_noop FOR (n:SubqueryNoop) ON (n.value) RETURN 1 AS value } RETURN value`,
		},
		{
			name:  "foreach_noop",
			query: `FOREACH (x IN [1] | CREATE INDEX foreach_noop FOR (n:ForeachNoop) ON (n.value))`,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, err := d.Query(test.query)
			if err == nil {
				t.Fatal("admin DDL in a data query must not silently succeed")
			}
			if got := err.Error(); !strings.Contains(got, "administrative commands have no data-query execution semantics") {
				t.Fatalf("unexpected error: %v", err)
			}

			indexes, err := d.QueryParams(`SHOW INDEXES YIELD name WHERE name = $name RETURN name`, cypher.Params{"name": test.name})
			if err != nil {
				t.Fatal(err)
			}
			if indexes.RowCount() != 0 {
				t.Fatalf("query unexpectedly created an index: %#v", indexes.Rows)
			}
		})
	}
}

func TestShowAdminPipelineWhereUsesQueryParameters(t *testing.T) {
	source := &cypher.Result{
		Columns: []string{"name", "enabled"},
		Rows:    [][]any{{"finance", true}, {"engineering", false}},
	}
	result, handled, err := ShowAdminPipeline(
		"SHOW AUTH RULES YIELD name, enabled WHERE name = $selected RETURN name, enabled",
		"SHOW AUTH RULES YIELD ",
		source,
		cypher.Params{"selected": "finance"},
	)
	if err != nil || !handled {
		t.Fatalf("SHOW pipeline with a parameterized WHERE: handled=%t err=%v", handled, err)
	}
	if len(result.Rows) != 1 || len(result.Rows[0]) != 2 || result.Rows[0][0] != "finance" || result.Rows[0][1] != true {
		t.Fatalf("parameterized SHOW pipeline rows = %#v; want [[finance true]]", result.Rows)
	}
}

func TestMergeShowQueryParams(t *testing.T) {
	merged := mergeShowQueryParams([]cypher.Params{
		{"selected": "old", "keep": true},
		{"selected": "finance"},
	})
	if len(merged) != 2 || merged["selected"] != "finance" || merged["keep"] != true {
		t.Fatalf("merged SHOW parameters = %#v; want later values to override", merged)
	}
	if empty := mergeShowQueryParams(nil); len(empty) != 0 {
		t.Fatalf("empty SHOW parameter merge = %#v; want empty map", empty)
	}
}

func TestSetReadOnlyWaitsForInflightQueryBeforeFencing(t *testing.T) {
	database, err := Open(filepath.Join(t.TempDir(), "fence.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()

	// Pause a write after it has acquired the statement access lock but before
	// it can validate and publish. The topology fence must wait for that whole
	// statement rather than letting it commit after the snapshot begins.
	database.constraintsMu.Lock()
	constraintsLocked := true
	defer func() {
		if constraintsLocked {
			database.constraintsMu.Unlock()
		}
	}()
	writeDone := make(chan error, 1)
	go func() {
		_, err := database.Query(`CREATE (:BeforeFence)`)
		writeDone <- err
	}()

	deadline := time.Now().Add(time.Second)
	for database.accessMu.TryLock() {
		database.accessMu.Unlock()
		if time.Now().After(deadline) {
			t.Fatal("write statement did not acquire the database access lock")
		}
		time.Sleep(time.Millisecond)
	}
	fenceDone := make(chan error, 1)
	go func() { fenceDone <- database.SetReadOnly(true) }()
	select {
	case err := <-fenceDone:
		t.Fatalf("read-only fence completed while a write statement was in flight: %v", err)
	case <-time.After(10 * time.Millisecond):
	}

	database.constraintsMu.Unlock()
	constraintsLocked = false
	select {
	case err := <-writeDone:
		if err != nil {
			t.Fatalf("in-flight write failed before the fence: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("in-flight write did not finish after releasing schema validation")
	}
	select {
	case err := <-fenceDone:
		if err != nil {
			t.Fatalf("set read-only after in-flight write: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("read-only fence did not finish after the write committed")
	}
	result, err := database.Query(`MATCH (n:BeforeFence) RETURN count(n)`)
	if err != nil || result.Rows[0][0] != int64(1) {
		t.Fatalf("write committed before the completed fence: result=%#v err=%v", result, err)
	}
	if _, err := database.Query(`CREATE (:AfterFence)`); err != errReadOnly {
		t.Fatalf("write after completed fence = %v, want %v", err, errReadOnly)
	}
}

func TestCypherPrefixedSchemaDDLUsesCatalogDispatcher(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()

	if _, err := d.Query(`CYPHER 25 runtime=slotted CREATE INDEX person_name FOR (n:Person) ON (n.name)`); err != nil {
		t.Fatalf("CYPHER-prefixed CREATE INDEX: %v", err)
	}
	if !containsString(d.IndexNames(), "person_name") {
		t.Fatalf("CYPHER-prefixed schema DDL did not persist index: %v", d.IndexNames())
	}
	if _, err := d.Query(`EXPLAIN CYPHER 25 CREATE INDEX explain_only FOR (n:Person) ON (n.email)`); err != nil {
		t.Fatalf("EXPLAIN CYPHER-prefixed CREATE INDEX: %v", err)
	}
	if containsString(d.IndexNames(), "explain_only") {
		t.Fatal("EXPLAIN executed schema DDL instead of remaining side-effect free")
	}
	if _, err := d.Query(`CYPHER 25 runtime=unknown CREATE INDEX invalid_runtime FOR (n:Person) ON (n.email)`); err == nil {
		t.Fatal("prefixed DDL bypassed validation of the runtime option")
	}
	if containsString(d.IndexNames(), "invalid_runtime") {
		t.Fatal("invalid prefixed DDL changed the schema catalog")
	}
}

func TestOpenTxnKeepsTransactionClockStableAcrossQueries(t *testing.T) {
	d, err := Open(filepath.Join(t.TempDir(), "transaction-clock.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	txn := d.OpenTxn(ReadCommitted)
	defer txn.Close()
	params := map[string]any{"value": "unchanged", cypher.TransactionTimeParam: time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)}
	first, err := txn.Query(`RETURN datetime.transaction('UTC') AS now`, params)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(10 * time.Millisecond)
	second, err := txn.Query(`RETURN datetime.transaction('UTC') AS now`, params)
	if err != nil {
		t.Fatal(err)
	}
	if first.RowCount() != 1 || second.RowCount() != 1 || fmt.Sprint(first.Rows[0][0]) != fmt.Sprint(second.Rows[0][0]) {
		t.Fatalf("transaction clock changed across statements: first=%#v second=%#v", first.Rows, second.Rows)
	}
	if got := params[cypher.TransactionTimeParam]; got != time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC) {
		t.Fatalf("Query mutated caller parameters: transaction time = %#v", got)
	}
}

func TestQueryErrorPropagates(t *testing.T) {
	d, err := Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := d.Query(`MATCH (n`); err == nil {
		t.Fatal("expected parse error")
	}
	// Seed a row so the projection is evaluated and the undefined variable
	// errors rather than being skipped over an empty match.
	if _, err := d.Query(`CREATE (n:P {v:1})`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`MATCH (n) RETURN missing`); err == nil {
		t.Fatal("expected exec error")
	}
}

func TestSingleDatabaseUseRejectsDifferentDatabase(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	if _, err := d.Query(`USE gql RETURN 1`); err != nil {
		t.Fatalf("USE of the database bound to the DB handle failed: %v", err)
	}
	if _, err := d.Query(`USE another RETURN 1`); err == nil {
		t.Fatal("single-database DB handle silently routed USE another to its own graph")
	}
	if _, err := d.QueryParams(`USE another RETURN 1`, cypher.Params{
		cypher.ResolvedDatabaseParam: "gql",
	}); err == nil {
		t.Fatal("single-database DB handle trusted a caller-supplied resolved-database marker")
	}
}

func TestUseTargetRoutingRequiresTrustedManagerContext(t *testing.T) {
	for _, test := range []struct {
		name    string
		target  string
		current string
		route   any
		want    bool
	}{
		{name: "standalone same database", target: "gql", current: "GQL", want: true},
		{name: "manager resolved alias", target: "alias", current: "gql", route: managerUseRoutingContext{database: "gql"}, want: true},
		{name: "no manager route", target: "other", current: "gql", want: false},
		{name: "caller supplied legacy marker", target: "other", current: "gql", route: "gql", want: false},
		{name: "manager route belongs to another database", target: "alias", current: "gql", route: managerUseRoutingContext{database: "other"}, want: false},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := useTargetRoutesToDatabase(test.target, test.current, test.route); got != test.want {
				t.Fatalf("useTargetRoutesToDatabase(%q, %q, %#v) = %t, want %t", test.target, test.current, test.route, got, test.want)
			}
		})
	}
}

func TestSchemaVisualizationIncludesIndexesAndConstraints(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	for _, query := range []string{
		`CREATE (:Person {name: "Ada"})`,
		`CREATE INDEX person_name FOR (p:Person) ON (p.name)`,
		`CREATE CONSTRAINT person_email FOR (p:Person) REQUIRE p.email IS UNIQUE`,
	} {
		if _, err := d.Query(query); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
	}
	result, err := d.Query(`CALL db.schema.visualization()`)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.RawRows) != 1 || len(result.RawRows[0]) != 2 {
		t.Fatalf("schema visualization result shape = %#v", result.RawRows)
	}
	nodes, ok := result.RawRows[0][0].([]any)
	if !ok {
		t.Fatalf("schema visualization nodes have type %T", result.RawRows[0][0])
	}
	for _, value := range nodes {
		node, ok := value.(*graph.Node)
		if !ok || node.Props["name"] != "Person" {
			continue
		}
		indexes, indexOK := node.Props["indexes"].([]any)
		constraints, constraintOK := node.Props["constraints"].([]any)
		if !indexOK || len(indexes) != 2 || !constraintOK || len(constraints) != 1 {
			t.Fatalf("schema metadata for Person = indexes %#v, constraints %#v", node.Props["indexes"], node.Props["constraints"])
		}
		indexedProperties := map[string]bool{}
		for _, value := range indexes {
			index, ok := value.(map[string]any)
			if !ok {
				t.Fatalf("schema index metadata has type %T", value)
			}
			properties, _ := index["properties"].([]any)
			for _, property := range properties {
				if name, ok := property.(string); ok {
					indexedProperties[name] = true
				}
			}
		}
		if !indexedProperties["name"] || !indexedProperties["email"] {
			t.Fatalf("schema index properties = %#v", indexedProperties)
		}
		return
	}
	t.Fatalf("Person schema node missing from %#v", nodes)
}

func TestQueryPersistenceAcrossReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "t.db")
	d, _ := Open(path)
	if _, err := d.Query(`CREATE (n:P {v:1})`); err != nil {
		t.Fatal(err)
	}
	d.Close()

	d2, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d2.Close()
	res, err := d2.Query(`MATCH (n:P) RETURN n.v`)
	if err != nil {
		t.Fatal(err)
	}
	if res.RowCount() != 1 || res.Rows[0][0] != int64(1) {
		t.Fatalf("persistence failed: %+v", res.Rows)
	}
}

func TestConcurrentTransactionalSubqueryPersistsEveryBatch(t *testing.T) {
	path := filepath.Join(t.TempDir(), "concurrent-tx.db")
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	res, err := d.Query(`UNWIND range(1, 48) AS x CALL (x) { CREATE (a:ConcurrentBatch {n: x})-[:LINKS_TO]->(b:ConcurrentBatch {n: -x}) RETURN x AS value } IN 4 CONCURRENT TRANSACTIONS OF 1 ROW RETURN value`)
	if err != nil {
		d.Close()
		t.Fatal(err)
	}
	if res.RowCount() != 48 || d.Stats().Nodes != 96 || d.Stats().Relationships != 48 {
		d.Close()
		t.Fatalf("query result rows=%d; stats=%+v", res.RowCount(), d.Stats())
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	d, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	res, err = d.Query(`MATCH (n:ConcurrentBatch) RETURN count(n)`)
	if err != nil {
		t.Fatal(err)
	}
	if res.RowCount() != 1 || res.Rows[0][0] != int64(96) {
		t.Fatalf("persisted concurrent nodes = %#v", res.Rows)
	}
}

func TestTransactionalSubqueryKeepsEarlierBatchAfterLaterFailure(t *testing.T) {
	path := filepath.Join(t.TempDir(), "partial-tx.db")
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	query := `UNWIND [1, 0, 2] AS x CALL (x) { CREATE (:CommittedBatch {n: x}) RETURN 1 / x AS value } IN TRANSACTIONS OF 1 ROW RETURN value`
	if _, err := d.Query(query); err == nil {
		d.Close()
		t.Fatal("transactional subquery succeeded despite a later division-by-zero failure")
	}
	if got := d.Stats().Nodes; got != 1 {
		d.Close()
		t.Fatalf("nodes after later batch failure = %d, want the first committed batch only", got)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	d, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	result, err := d.Query(`MATCH (n:CommittedBatch) RETURN n.n`)
	if err != nil {
		t.Fatal(err)
	}
	if result.RowCount() != 1 || result.Rows[0][0] != int64(1) {
		t.Fatalf("durable earlier transaction batch = %#v", result.Rows)
	}
}

func TestTransactionalSubquerySequentialBatchesSeePriorCommits(t *testing.T) {
	d, err := Open(filepath.Join(t.TempDir(), "sequential-tx.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	result, err := d.Query(`UNWIND [1, 2, 3] AS x CALL (x) { OPTIONAL MATCH (n:CommittedBatch) WITH count(n) AS prior CREATE (:CommittedBatch {value: x}) RETURN prior } IN TRANSACTIONS OF 1 ROW RETURN x, prior ORDER BY x`)
	if err != nil {
		t.Fatal(err)
	}
	want := [][]any{{int64(1), int64(0)}, {int64(2), int64(1)}, {int64(3), int64(2)}}
	if result.RowCount() != len(want) {
		t.Fatalf("sequential batch row count = %d, want %d: %#v", result.RowCount(), len(want), result.Rows)
	}
	for index := range want {
		if len(result.Rows[index]) != len(want[index]) || result.Rows[index][0] != want[index][0] || result.Rows[index][1] != want[index][1] {
			t.Fatalf("sequential batches did not observe earlier commits: got %#v, want %#v", result.Rows, want)
		}
	}
	if got := d.Stats().Nodes; got != 3 {
		t.Fatalf("committed batch writes = %d, want 3", got)
	}
}

func TestTransactionalSubqueryPublishesBatchBeforeNextBatchFinishes(t *testing.T) {
	d, err := Open(filepath.Join(t.TempDir(), "visible-batch.gqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	const functionName = "tests.awaitSecondTransactionalBatch"
	_ = cypher.UnregisterUserFunction(functionName)
	enteredSecondBatch := make(chan struct{})
	releaseSecondBatch := make(chan struct{})
	var enteredOnce sync.Once
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseSecondBatch) }) }
	defer release()
	err = cypher.RegisterUserFunction(functionName, "Blocks the second transaction batch in a test.", "tests.awaitSecondTransactionalBatch(value :: INTEGER) :: INTEGER", "INTEGER", 1, 1, nil, func(args []any) (any, error) {
		if args[0] == int64(2) {
			enteredOnce.Do(func() { close(enteredSecondBatch) })
			<-releaseSecondBatch
		}
		return args[0], nil
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cypher.UnregisterUserFunction(functionName)
	})

	type queryOutcome struct {
		result *cypher.Result
		err    error
	}
	finished := make(chan queryOutcome, 1)
	go func() {
		result, queryErr := d.Query(`UNWIND [1, 2] AS x CALL (x) { CREATE (:VisibleBatch {n: x}) RETURN tests.awaitSecondTransactionalBatch(x) AS value } IN TRANSACTIONS OF 1 ROW RETURN value`)
		finished <- queryOutcome{result: result, err: queryErr}
	}()

	select {
	case <-enteredSecondBatch:
	case outcome := <-finished:
		t.Fatalf("query finished before entering the second batch: result=%#v err=%v", outcome.result, outcome.err)
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for the second batch to pause")
	}

	visible, err := d.Query(`MATCH (n:VisibleBatch) RETURN n.n ORDER BY n.n`)
	if err != nil {
		t.Fatal(err)
	}
	if visible.RowCount() != 1 || visible.Rows[0][0] != int64(1) {
		t.Fatalf("independent reader saw %#v while batch 2 was paused; want only committed batch 1", visible.Rows)
	}

	release()
	select {
	case outcome := <-finished:
		if outcome.err != nil {
			t.Fatal(outcome.err)
		}
		if outcome.result == nil || outcome.result.RowCount() != 2 {
			t.Fatalf("transactional query result = %#v; want both batches", outcome.result)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for transactional query to finish")
	}

	all, err := d.Query(`MATCH (n:VisibleBatch) RETURN n.n ORDER BY n.n`)
	if err != nil {
		t.Fatal(err)
	}
	if all.RowCount() != 2 || all.Rows[0][0] != int64(1) || all.Rows[1][0] != int64(2) {
		t.Fatalf("final committed batches = %#v; want [1, 2]", all.Rows)
	}
}

func TestStats(t *testing.T) {
	d, _ := Open(filepath.Join(t.TempDir(), "t.db"))
	defer d.Close()
	if _, err := d.Query(`CREATE (a:A) -[:R]-> (b:B)`); err != nil {
		t.Fatal(err)
	}
	st := d.Stats()
	if st.Nodes != 2 || st.Relationships != 1 {
		t.Fatalf("stats counts: %+v", st)
	}
	if len(st.Labels) != 2 || len(st.Types) != 1 || st.Types[0] != "R" {
		t.Fatalf("stats schema: %+v", st)
	}
	if d.Path() == "" {
		t.Fatal("path should be set")
	}
}

func TestFailedWriteDoesNotPersist(t *testing.T) {
	path := filepath.Join(t.TempDir(), "t.db")
	d, _ := Open(path)
	// Invalid property type: write must fail and not commit.
	if _, err := d.Query(`CREATE (n:P {v: []int{1}})`); err == nil {
		t.Fatal("expected error")
	}
	d.Close()
	d2, _ := Open(path)
	defer d2.Close()
	st := d2.Stats()
	if st.Nodes != 0 {
		t.Fatalf("failed write must not persist, got %d nodes", st.Nodes)
	}
}
