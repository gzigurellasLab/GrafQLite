package grafqlite_test

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/pkg/grafqlite"
)

func TestPublicAPIQueryAndPersistence(t *testing.T) {
	path := filepath.Join(t.TempDir(), "public.gqlite")
	database, err := grafqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := database.Query(`CREATE (:Person {name: "Alice"})`); err != nil {
		t.Fatal(err)
	}
	result, err := database.Query(`MATCH (p:Person) RETURN p.name`)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Columns) != 1 || result.Columns[0] != "p.name" {
		t.Fatalf("unexpected columns: %#v", result.Columns)
	}
	if len(result.Rows) != 1 || result.Rows[0][0] != "Alice" {
		t.Fatalf("unexpected rows: %#v", result.Rows)
	}
	if got := database.Stats().Nodes; got != 1 {
		t.Fatalf("node count = %d, want 1", got)
	}
	if err := database.CheckIntegrity(); err != nil {
		t.Fatal(err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := grafqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if got := reopened.Stats().Nodes; got != 1 {
		t.Fatalf("reopened node count = %d, want 1", got)
	}
}

func TestPublicAPISingleFileChangeCapture(t *testing.T) {
	path := filepath.Join(t.TempDir(), "public-cdc.gqlite")
	database, err := grafqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := database.ChangeCaptureMode(); got != "OFF" {
		t.Fatalf("new public database CDC mode = %q", got)
	}
	if err := database.SetChangeCaptureMode("FULL"); err != nil {
		t.Fatal(err)
	}
	baseline, err := database.Query(`CALL db.cdc.current() YIELD id RETURN id`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Query(`CREATE (:PublicCDC {value: 1})`); err != nil {
		t.Fatal(err)
	}
	changes, err := database.QueryParams(`CALL db.cdc.query($cursor) YIELD event RETURN event`, grafqlite.Params{"cursor": baseline.Rows[0][0]})
	if err != nil || len(changes.Rows) != 1 {
		t.Fatalf("public CDC query = %#v, err=%v", changes.Rows, err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	database, err = grafqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close() //nolint:errcheck
	if got := database.ChangeCaptureMode(); got != "FULL" {
		t.Fatalf("reopened public database CDC mode = %q", got)
	}
}

func TestPublicAPISingleFileDoesNotRequireManagedCatalog(t *testing.T) {
	directory := t.TempDir()
	path := filepath.Join(directory, "standalone.gqlite")
	database, err := grafqlite.Open(path)
	if err != nil {
		t.Fatalf("open standalone database through public API: %v", err)
	}
	if _, err := database.Query(`CREATE (:SDKStandalone {value: 42})`); err != nil {
		t.Fatalf("write standalone database: %v", err)
	}
	if _, err := database.Query(`UNWIND [1, 0, 2] AS x CALL (x) { CREATE (:SDKCommittedBatch {value: x}) RETURN 1 / x AS value } IN TRANSACTIONS OF 1 ROW ON ERROR FAIL RETURN x`); err == nil {
		t.Fatal("transactional subquery succeeded despite a failing second batch")
	}
	if err := database.CheckIntegrity(); err != nil {
		t.Fatalf("check single-file integrity after a failed outer query: %v", err)
	}
	if err := database.Close(); err != nil {
		t.Fatalf("close standalone database: %v", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat standalone database: %v", err)
	}
	if !info.Mode().IsRegular() {
		t.Fatalf("standalone database is not a regular file: mode=%v", info.Mode())
	}
	assertNoManagedCatalog := func() {
		t.Helper()
		if _, err := os.Stat(filepath.Join(directory, ".databases")); !os.IsNotExist(err) {
			t.Fatalf("single-file SDK workflow created a managed catalog: stat error=%v", err)
		}
	}
	assertNoManagedCatalog()

	backupPath := filepath.Join(directory, "standalone-backup.gqlite")
	reopened, err := grafqlite.Open(path)
	if err != nil {
		t.Fatalf("reopen standalone database through public API: %v", err)
	}
	if err := reopened.Backup(backupPath); err != nil {
		t.Fatalf("backup standalone database: %v", err)
	}
	if err := reopened.Close(); err != nil {
		t.Fatalf("close reopened standalone database: %v", err)
	}

	restoredPath := filepath.Join(directory, "restored.gqlite")
	if err := grafqlite.RestoreSingleFile(backupPath, restoredPath); err != nil {
		t.Fatalf("restore standalone database through public API: %v", err)
	}
	restored, err := grafqlite.Open(restoredPath)
	if err != nil {
		t.Fatalf("open restored standalone database through public API: %v", err)
	}
	defer restored.Close()
	result, err := restored.Query(`MATCH (n:SDKStandalone) RETURN n.value AS value`)
	if err != nil || len(result.Rows) != 1 || result.Rows[0][0] != int64(42) {
		t.Fatalf("query restored standalone database = %#v, err=%v", result, err)
	}
	result, err = restored.Query(`MATCH (n:SDKCommittedBatch) RETURN n.value AS value ORDER BY value`)
	if err != nil || len(result.Rows) != 1 || result.Rows[0][0] != int64(1) {
		t.Fatalf("committed batches after failure and restore = %#v, err=%v; want only the first batch", result, err)
	}
	if err := restored.CheckIntegrity(); err != nil {
		t.Fatalf("check restored standalone database integrity: %v", err)
	}
	assertNoManagedCatalog()
}

func TestPublicAPIQueryParams(t *testing.T) {
	database, err := grafqlite.Open(filepath.Join(t.TempDir(), "params.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()

	if _, err := database.Query(`CREATE (:Person {name: "Alice"})`); err != nil {
		t.Fatal(err)
	}
	result, err := database.QueryParams(
		`MATCH (p:Person) WHERE p.name = $name RETURN p.name`,
		grafqlite.Params{"name": "Alice"},
	)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Rows) != 1 || result.Rows[0][0] != "Alice" {
		t.Fatalf("unexpected parameterized result: %#v", result.Rows)
	}
}

func TestPublicUserDefinedFunction(t *testing.T) {
	name := "public.concatSuffix"
	grafqlite.UnregisterUserFunction(name)
	t.Cleanup(func() { grafqlite.UnregisterUserFunction(name) })
	if err := grafqlite.RegisterUserFunction(grafqlite.UserFunction{
		Name: name, Description: "Appends a suffix.",
		Signature:         "public.concatSuffix(value :: STRING, suffix :: STRING) :: STRING",
		ReturnDescription: "STRING", MinArgs: 2, MaxArgs: 2,
		RolesExecution: []string{"reader"}, RolesBoostedExecution: []string{"publisher"},
	}, func(args []any) (any, error) {
		return args[0].(string) + args[1].(string), nil
	}); err != nil {
		t.Fatal(err)
	}
	database, err := grafqlite.Open(filepath.Join(t.TempDir(), "udf.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	result, err := database.Query(`RETURN public.concatSuffix("graf", "qlite")`)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Rows) != 1 || result.Rows[0][0] != "grafqlite" {
		t.Fatalf("user-defined function result = %#v", result.Rows)
	}
	catalog, err := database.Query(`SHOW USER DEFINED FUNCTIONS YIELD name, rolesExecution, rolesBoostedExecution WHERE name = "public.concatSuffix"`)
	if err != nil || len(catalog.Rows) != 1 || !reflect.DeepEqual(catalog.Rows[0][1], []string{"reader"}) || !reflect.DeepEqual(catalog.Rows[0][2], []string{"publisher"}) {
		t.Fatalf("public function role metadata = %#v err=%v", catalog.Rows, err)
	}
}

func TestPublicContextualUserFunction(t *testing.T) {
	name := "public.readContextProperty"
	grafqlite.UnregisterUserFunction(name)
	t.Cleanup(func() { grafqlite.UnregisterUserFunction(name) })
	if err := grafqlite.RegisterContextualUserFunction(grafqlite.UserFunction{
		Name: name, Description: "Reads a passed entity property.",
		Signature: "public.readContextProperty(entity :: ANY) :: STRING", ReturnDescription: "STRING",
		MinArgs: 1, MaxArgs: 1,
	}, func(ctx grafqlite.UserFunctionContext, args []any) (any, error) {
		value, exists, err := ctx.Property(args[0], "secret")
		if err != nil || !exists {
			return nil, err
		}
		return value, nil
	}); err != nil {
		t.Fatal(err)
	}
	database, err := grafqlite.Open(filepath.Join(t.TempDir(), "contextual-udf.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	if _, err := database.Query(`CREATE (:Document {secret: "classified"})`); err != nil {
		t.Fatal(err)
	}
	result, err := database.Query(`MATCH (n:Document) RETURN public.readContextProperty(n) AS secret`)
	if err != nil || !reflect.DeepEqual(result.Rows, [][]any{{"classified"}}) {
		t.Fatalf("public contextual UDF rows=%#v err=%v", result.Rows, err)
	}
}

func TestPublicUserDefinedAggregateFunction(t *testing.T) {
	name := "public.countStrings"
	grafqlite.UnregisterUserAggregateFunction(name)
	t.Cleanup(func() { grafqlite.UnregisterUserAggregateFunction(name) })
	if err := grafqlite.RegisterUserAggregateFunction(grafqlite.UserAggregateFunction{
		Name: name, Description: "Counts non-null strings.",
		Signature:         "public.countStrings(value :: STRING) :: INTEGER",
		ReturnDescription: "INTEGER", MinArgs: 1, MaxArgs: 1,
		RolesExecution: []string{"reader"},
		Initialize:     func() any { return int64(0) },
		Step: func(state any, args []any) (any, error) {
			if args[0] == nil {
				return state, nil
			}
			return state.(int64) + 1, nil
		},
		Result: func(state any) (any, error) { return state, nil },
	}); err != nil {
		t.Fatal(err)
	}
	database, err := grafqlite.Open(filepath.Join(t.TempDir(), "aggregate-udf.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	result, err := database.Query(`UNWIND ["a", null, "b"] AS value RETURN public.countStrings(value) AS count`)
	if err != nil || !reflect.DeepEqual(result.Rows, [][]any{{int64(2)}}) {
		t.Fatalf("public aggregate result = %#v err=%v", result.Rows, err)
	}
	catalog, err := database.Query(`SHOW USER DEFINED FUNCTIONS YIELD name, isBuiltIn, signature WHERE name = "public.countStrings"`)
	if err != nil || len(catalog.Rows) != 1 || catalog.Rows[0][1] != false || catalog.Rows[0][2] != "public.countStrings(value :: STRING) :: INTEGER" {
		t.Fatalf("public aggregate catalog = %#v err=%v", catalog.Rows, err)
	}
}
