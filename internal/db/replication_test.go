package db

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
)

// sharedLog makes databases copies of each other. Only the leader may write.
type sharedLog struct {
	t      *testing.T
	mu     sync.Mutex
	index  uint64
	copies []*Replica
	leader int
}

func replicatedDatabases(t *testing.T, count int) (*sharedLog, []*DB) {
	l := &sharedLog{t: t}
	var databases []*DB
	for i := range count {
		d, err := OpenSingleFile(filepath.Join(t.TempDir(), "copy.gqlite"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = d.Close() })
		databases = append(databases, d)
		replica, err := d.Replicate(l.propose, l.mayWrite(i))
		if err != nil {
			t.Fatal(err)
		}
		l.copies = append(l.copies, replica)
	}
	return l, databases
}

func (l *sharedLog) propose(command []byte) (any, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.index++
	var result any
	for i, replica := range l.copies {
		answer, err := replica.Apply(l.index, command)
		if err != nil {
			return nil, err
		}
		if i == l.leader {
			result = answer
		}
	}
	return result, nil
}

func (l *sharedLog) mayWrite(i int) func() error {
	return func() error {
		l.mu.Lock()
		defer l.mu.Unlock()
		if l.leader != i {
			return ErrNotLeader
		}
		return nil
	}
}

func (l *sharedLog) lead(i int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.leader = i
}

func textOf(t *testing.T, d *DB, query string) string {
	t.Helper()
	return fmt.Sprint(rowsOf(t, d, query))
}

func TestReplicatedDatabaseHasDataAndSchemaOfTheLeader(t *testing.T) {
	l, d := replicatedDatabases(t, 3)
	mustQuery(t, d[0], `CREATE CONSTRAINT one_name FOR (p:Person) REQUIRE p.name IS UNIQUE`)
	mustQuery(t, d[0], `CREATE INDEX ages FOR (p:Person) ON (p.age)`)
	mustQuery(t, d[0], `CREATE FULLTEXT INDEX texts FOR (p:Person) ON EACH [p.text]`)
	mustQuery(t, d[0], `CREATE (:Person {name: 'Ann', age: 30, text: 'likes graphs'})`)
	mustQuery(t, d[0], `CALL db.createLabel('Unused')`)
	for i := range d {
		if got := textOf(t, d[i], `MATCH (p:Person) RETURN p.name, p.age`); got != "[[Ann 30]]" {
			t.Errorf("copy %d has %s", i, got)
		}
		waitUntil(t, "schema", func() bool {
			names := d[i].IndexNames()
			return strings.Contains(fmt.Sprint(names), "ages") && strings.Contains(fmt.Sprint(names), "texts") && d[i].HasLabel("Unused")
		})
		if got := textOf(t, d[i], `CALL db.index.fulltext.queryNodes('texts', 'graphs') YIELD node RETURN node.name`); got != "[[Ann]]" {
			t.Errorf("full-text search in copy %d gives %s", i, got)
		}
		plan, err := d[i].Query(`EXPLAIN MATCH (p:Person) WHERE p.age = 30 RETURN p`)
		if err != nil || !strings.Contains(fmt.Sprint(plan.Plan), "NodeIndexSeek") {
			t.Errorf("copy %d does not use the index: %v %v", i, plan, err)
		}
		if !d[i].HasPropertyKey("text") {
			t.Errorf("copy %d does not know a property", i)
		}
	}
	// The next leader keeps the constraint and goes on with the same IDs.
	l.lead(1)
	if _, err := d[1].Query(`CREATE (:Person {name: 'Ann'})`); err == nil {
		t.Error("the new leader does not know the constraint")
	}
	mustQuery(t, d[1], `CREATE (:Person {name: 'Bob', shoe: 42})`)
	mustQuery(t, d[1], `DROP CONSTRAINT one_name`)
	l.lead(2)
	waitUntil(t, "write without the constraint", func() bool {
		_, err := d[2].Query(`CREATE (:Person {name: 'Ann'})`)
		return err == nil
	})
	want := textOf(t, d[2], `MATCH (p) RETURN elementId(p), p.name ORDER BY p.name, elementId(p)`)
	for i := range d {
		if got := textOf(t, d[i], `MATCH (p) RETURN elementId(p), p.name ORDER BY p.name, elementId(p)`); !strings.Contains(got, "Bob") || cut(got) != cut(want) {
			t.Errorf("copy %d has %s\nwant %s", i, got, want)
		}
		if !d[i].HasPropertyKey("shoe") {
			t.Errorf("copy %d does not know a new property", i)
		}
	}
}

// cut removes the IDs of the databases, which differ here.
func cut(ids string) string {
	var out []string
	for _, field := range strings.Fields(ids) {
		if parts := strings.Split(field, ":"); len(parts) == 3 {
			field = parts[2]
		}
		out = append(out, field)
	}
	return strings.Join(out, " ")
}

func waitUntil(t *testing.T, what string, done func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !done(); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("no %s", what)
		}
	}
}

func TestOnlyTheLeaderTakesWrites(t *testing.T) {
	_, d := replicatedDatabases(t, 2)
	mustQuery(t, d[0], `CREATE (:A)`)
	for _, query := range []string{
		`CREATE (:B)`, `MATCH (a:A) SET a.x = 1`, `CREATE INDEX i FOR (a:A) ON (a.x)`, `CALL db.createLabel('New')`,
		`CREATE CONSTRAINT c FOR (a:A) REQUIRE a.x IS UNIQUE`,
	} {
		_, err := d[1].Query(query)
		var refused *CommandError
		if !errors.As(err, &refused) || refused.Code != "Neo.ClientError.Cluster.NotALeader" {
			t.Errorf("%s gives %v", query, err)
		}
	}
	// A write that changes nothing is no write.
	mustQuery(t, d[1], `MATCH (b:Missing) SET b.x = 1`)
	if got := textOf(t, d[1], `MATCH (n) RETURN count(n)`); got != "[[1]]" {
		t.Errorf("the copy has %s nodes", got)
	}
	txn := d[1].BeginWorking()
	query, err := cypher.Parse(`CREATE (:B)`)
	if err != nil {
		t.Fatal(err)
	}
	_, err = d[1].RunWorking(txn, query, `CREATE (:B)`, cypher.Params{})
	if err == nil {
		err = d[1].CommitWorking(txn)
	}
	if !errors.Is(err, ErrNotLeader) {
		t.Errorf("a transaction gives %v", err)
	}
}

func TestReplicatedDatabaseTakesAWholeState(t *testing.T) {
	l, d := replicatedDatabases(t, 1)
	mustQuery(t, d[0], `CREATE INDEX ages FOR (p:Person) ON (p.age)`)
	mustQuery(t, d[0], `CREATE (:Person {age: 30})`)
	state, err := l.copies[0].Snapshot()()
	if err != nil {
		t.Fatal(err)
	}
	_, others := replicatedDatabases(t, 1)
	other := others[0]
	mustQuery(t, other, `CREATE (:Old)`)
	replica, err := other.Replicate(l.propose, func() error { return ErrNotLeader })
	if err != nil {
		t.Fatal(err)
	}
	if err := replica.Restore(l.index, state); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "index", func() bool { return strings.Contains(fmt.Sprint(other.IndexNames()), "ages") })
	plan, err := other.Query(`EXPLAIN MATCH (p:Person) WHERE p.age = 30 RETURN p`)
	if err != nil || !strings.Contains(fmt.Sprint(plan.Plan), "NodeIndexSeek") {
		t.Errorf("the copy does not use the index: %v %v", plan, err)
	}
	if got := textOf(t, other, `MATCH (n) RETURN labels(n), n.age`); got != "[[[Person] 30]]" {
		t.Errorf("the copy has %s", got)
	}
	if other.Info().ID != d[0].Info().ID {
		t.Errorf("the copy has the ID %s, want %s", other.Info().ID, d[0].Info().ID)
	}
	if replica.Applied() != l.index {
		t.Errorf("the copy is at %d, want %d", replica.Applied(), l.index)
	}
}

// A transaction holds its locks only in one server.
func TestTransactionEndsWhenAnotherLeaderHasWritten(t *testing.T) {
	l, d := replicatedDatabases(t, 2)
	mustQuery(t, d[0], `CREATE (:Sum {v: 0})`)
	run := func(txn *WorkingTxn, text string) error {
		query, err := cypher.Parse(text)
		if err != nil {
			t.Fatal(err)
		}
		_, err = d[0].RunWorking(txn, query, text, cypher.Params{})
		return err
	}
	const add = `MATCH (s:Sum) SET s.v = s.v + 1`
	commits, continues, reads := d[0].BeginWorking(), d[0].BeginWorking(), d[0].BeginWorking()
	for _, err := range []error{run(commits, add), run(continues, `CREATE (:Other)`), run(reads, `MATCH (s:Sum) RETURN s.v`)} {
		if err != nil {
			t.Fatal(err)
		}
	}
	l.lead(1)
	mustQuery(t, d[1], add)
	l.lead(0)
	if err := d[0].CommitWorking(commits); !errors.Is(err, errLeaderChanged) {
		t.Errorf("the commit gives %v", err)
	}
	d[0].ReleaseWorkingTxnLocks(commits)
	if err := run(continues, `RETURN 1`); !errors.Is(err, errLeaderChanged) {
		t.Errorf("the next query gives %v", err)
	}
	if err := run(reads, add); err != nil { // it had changed nothing
		t.Errorf("the other transaction gives %v", err)
	}
	if err := d[0].CommitWorking(reads); err != nil {
		t.Error(err)
	}
	if got := textOf(t, d[1], `MATCH (s:Sum) RETURN s.v`); got != "[[2]]" {
		t.Errorf("the sum is %s, want 2", got)
	}
}

// A server can become the leader while it refuses a write.
func TestRefusedWriteIsReportedWhenTheServerBecomesLeader(t *testing.T) {
	l, d := replicatedDatabases(t, 1)
	asked := 0
	if _, err := d[0].Replicate(l.propose, func() error {
		if asked++; asked == 1 {
			return ErrNotLeader
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := d[0].Query(`CREATE (:A)`); !errors.Is(err, ErrNotLeader) {
		t.Errorf("error = %v, want %v", err, ErrNotLeader)
	}
}

// Many users write while the leader changes. Nobody may see a broken rule.
func TestReplicatedWritesWhileTheLeaderChanges(t *testing.T) {
	l, d := replicatedDatabases(t, 3)
	mustQuery(t, d[0], `CREATE CONSTRAINT c FOR (n:N) REQUIRE n.k IS UNIQUE`)
	mustQuery(t, d[0], `CREATE (:Sum {v: 0})`)
	var writers sync.WaitGroup
	var mu sync.Mutex
	done := 0
	for w := range 6 {
		writers.Go(func() {
			for i := range 60 {
				_, err := d[(w+i)%3].QueryParams(`MATCH (s:Sum) SET s.v = s.v + 1 MERGE (:N {k: $k})`, cypher.Params{"k": int64(i % 20)})
				mu.Lock()
				if err == nil {
					done++
				} else if !errors.Is(err, ErrNotLeader) {
					t.Errorf("error = %v", err)
				}
				mu.Unlock()
				if w == 0 && i%5 == 0 {
					l.lead(i / 5 % 3)
				}
			}
		})
	}
	writers.Wait()
	if done == 0 {
		t.Error("no write succeeded")
	}
	for i := range d {
		if got := textOf(t, d[i], `MATCH (s:Sum) RETURN s.v`); got != fmt.Sprintf("[[%d]]", done) {
			t.Errorf("copy %d counts %s after %d writes", i, got, done)
		}
		if got := textOf(t, d[i], `MATCH (n:N) WITH n.k AS k, count(*) AS c WHERE c > 1 RETURN count(*)`); got != "[[0]]" {
			t.Errorf("copy %d has %s keys twice", i, got)
		}
	}
}
