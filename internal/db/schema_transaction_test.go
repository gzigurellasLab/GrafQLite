package db

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
	"github.com/gzigurellasLab/GrafQLite/internal/storage"
)

// names lists the user's indexes and constraints, as a transaction or, without
// one, as every other connection sees them.
func schemaNames(t *testing.T, d *DB, txn *WorkingTxn) string {
	t.Helper()
	var names []string
	for _, command := range []string{"SHOW INDEXES YIELD name, type WHERE type <> 'LOOKUP' RETURN name ORDER BY name", "SHOW CONSTRAINTS YIELD name RETURN name ORDER BY name"} {
		var result *cypher.Result
		var err error
		if txn == nil {
			result, err = d.QueryParams(command, nil)
		} else {
			result, err = d.QueryWorkingCommand(txn, command, nil)
		}
		if err != nil {
			t.Fatal(err)
		}
		for _, row := range result.Rows {
			names = append(names, row[0].(string))
		}
	}
	return strings.Join(names, " ")
}

func runInTransaction(t *testing.T, d *DB, txn *WorkingTxn, commands ...string) {
	t.Helper()
	for _, command := range commands {
		if _, err := d.QueryWorkingCommand(txn, command, nil); err != nil {
			t.Fatalf("%s: %v", command, err)
		}
	}
}

func TestSchemaCommandsTakeEffectAtCommit(t *testing.T) {
	for _, name := range []string{"directory", "single.gqlite"} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), name)
			d, err := Open(path)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := d.Query("CREATE INDEX old FOR (n:T) ON (n.old)"); err != nil {
				t.Fatal(err)
			}
			txn := d.BeginWorking()
			runInTransaction(t, d, txn,
				"DROP INDEX old",
				"CREATE INDEX a FOR (n:T) ON (n.a)",
				"CREATE TEXT INDEX b FOR (n:T) ON (n.b)",
				"CREATE FULLTEXT INDEX c FOR (n:T) ON EACH [n.c]",
				"CREATE VECTOR INDEX d FOR (n:T) ON (n.d) OPTIONS {indexConfig: {`vector.dimensions`: 2, `vector.similarity_function`: 'cosine'}}",
				"CREATE CONSTRAINT e FOR (n:T) REQUIRE n.e IS UNIQUE")
			if inside := schemaNames(t, d, txn); !strings.HasPrefix(inside, "a b c d") || !strings.HasSuffix(inside, "e") {
				t.Fatalf("the transaction sees %q", inside)
			}
			if outside := schemaNames(t, d, nil); outside != "old" {
				t.Fatalf("other connections see %q before COMMIT", outside)
			}
			if _, found := d.catalog.Fulltext("c"); found {
				t.Fatal("the shared index catalog changed before COMMIT")
			}
			if err := d.CommitWorking(txn); err != nil {
				t.Fatal(err)
			}
			want := schemaNames(t, d, nil)
			if !strings.HasPrefix(want, "a b c d") || !strings.HasSuffix(want, "e") {
				t.Fatalf("after COMMIT: %q", want)
			}
			if _, found := d.catalog.Fulltext("c"); !found {
				t.Fatal("the shared index catalog lacks the full-text index")
			}
			if err := d.Close(); err != nil {
				t.Fatal(err)
			}
			d, err = Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer d.Close()
			if got := schemaNames(t, d, nil); got != want {
				t.Fatalf("after reopening: %q, want %q", got, want)
			}
			if _, err := d.Query("CREATE (:T {e: 1}), (:T {e: 1})"); err == nil {
				t.Fatal("the committed constraint is not enforced")
			}
		})
	}
}

func TestSchemaTransactionConflicts(t *testing.T) {
	d := openTestDB(t)
	rolledBack := d.BeginWorking()
	runInTransaction(t, d, rolledBack, "CREATE INDEX a FOR (n:T) ON (n.a)")
	d.ReleaseWorkingTxnLocks(rolledBack)
	if got := schemaNames(t, d, nil); got != "" {
		t.Fatalf("after ROLLBACK: %q", got)
	}

	first, second := d.BeginWorking(), d.BeginWorking()
	runInTransaction(t, d, first, "CREATE INDEX a FOR (n:T) ON (n.a)")
	runInTransaction(t, d, second, "CREATE INDEX a FOR (n:Other) ON (n.a)")
	if err := d.CommitWorking(first); err != nil {
		t.Fatal(err)
	}
	if err := d.CommitWorking(second); !errors.Is(err, storage.ErrConflict) {
		t.Fatalf("second schema transaction: %v, want a conflict", err)
	}

	// The data can change between the command and COMMIT.
	constraint := d.BeginWorking()
	runInTransaction(t, d, constraint, "CREATE CONSTRAINT u FOR (n:T) REQUIRE n.u IS UNIQUE")
	if _, err := d.Query("CREATE (:T {u: 1}), (:T {u: 1})"); err != nil {
		t.Fatal(err)
	}
	if err := d.CommitWorking(constraint); err == nil {
		t.Fatal("COMMIT accepted a constraint that the data violates")
	}
	if got := schemaNames(t, d, nil); got != "a" {
		t.Fatalf("after the failed COMMIT: %q", got)
	}
}

// failingSchemaStore fails to save one catalog.
type failingSchemaStore struct {
	schemaStore
	name string
}

func (s failingSchemaStore) Save(name string, data []byte) error {
	if name == s.name {
		return errors.New("disk full")
	}
	return s.schemaStore.Save(name, data)
}

func TestFailedSchemaCommitRestoresSavedCatalogs(t *testing.T) {
	path := t.TempDir()
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	d.schemaStore = failingSchemaStore{d.schemaStore, fulltextCatalogName}
	txn := d.BeginWorking()
	runInTransaction(t, d, txn, "CREATE CONSTRAINT u FOR (n:T) REQUIRE n.u IS UNIQUE", "CREATE FULLTEXT INDEX f FOR (n:T) ON EACH [n.f]")
	if err := d.CommitWorking(txn); err == nil {
		t.Fatal("COMMIT succeeded without saving the full-text index")
	}
	if got := schemaNames(t, d, nil); got != "" {
		t.Fatalf("after the failed COMMIT: %q", got)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	d, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if got := schemaNames(t, d, nil); got != "" {
		t.Fatalf("after reopening: %q", got)
	}
}

func TestTransactionCannotMixSchemaCommandsAndWrites(t *testing.T) {
	d := openTestDB(t)
	txn := d.BeginWorking()
	write, command := "CREATE (:T)", "CREATE INDEX a FOR (n:T) ON (n.a)"
	if err := txn.StartWrite(write); err != nil {
		t.Fatal(err)
	}
	wantMixed := func(err error, query, message string) {
		t.Helper()
		var command *CommandError
		if !errors.As(err, &command) || command.Code != "Neo.ClientError.Transaction.ForbiddenDueToTransactionType" || command.Message != "Tried to execute "+message {
			t.Fatalf("%s: %v", query, err)
		}
		if status := gqlstatus.Of(err); status.Code != "25N01" || !strings.Contains(status.Description(), "Failed to execute the query '"+query+"' due to conflicting statement types") {
			t.Errorf("%s: %+v", query, status)
		}
	}
	_, err := d.QueryWorkingCommand(txn, command, nil)
	wantMixed(err, command, "Schema modification after executing Write query")
	txn = d.BeginWorking()
	runInTransaction(t, d, txn, "DROP INDEX missing IF EXISTS")
	wantMixed(txn.StartWrite(write), write, "Write query after executing Schema modification")
}

func TestWorkingCommandRecognition(t *testing.T) {
	for query, want := range map[string]bool{
		"create\n  text index a FOR (n:T) ON (n.a)":                    true,
		"CYPHER 5 CREATE CONSTRAINT FOR (n:T) REQUIRE n.a IS UNIQUE":   true,
		"/* x */ DROP INDEX a":                                         true,
		"SHOW INDEXES":                                                 true,
		"ALTER CURRENT GRAPH TYPE SET {}":                              true,
		"CALL db.index.vector.createNodeIndex('a','T','a',2,'cosine')": true,
		"EXPLAIN CREATE INDEX a FOR (n:T) ON (n.a)":                    false,
		"CREATE index = (:T)":                                          false,
		"CREATE (index:T)":                                             false,
		"MATCH (n) RETURN 'CREATE INDEX'":                              false,
	} {
		if got := IsDatabaseCommand(query); got != want {
			t.Errorf("IsDatabaseCommand(%q) = %t, want %t", query, got, want)
		}
	}
}
