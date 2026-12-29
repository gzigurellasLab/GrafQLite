package db

import (
	"fmt"
	"strings"
	"testing"
)

func TestSchemaCommandsWithCommentsAndPrefixes(t *testing.T) {
	const index = "INDEX i FOR (n:T) ON (n.a)"
	for _, command := range []string{
		"/* c */ CREATE " + index,
		"// c\nCREATE " + index,
		"CREATE /* c */ " + index,
		"CREATE INDEX i // c\n FOR (n:T) ON (n.a)",
		"CREATE " + index + " // c",
		"CREATE " + index + "; // c",
		"/* c */ CREATE TEXT " + index,
		"/* c */ CREATE CONSTRAINT i FOR (n:T) REQUIRE n.a IS UNIQUE",
		"CYPHER 5 /* c */ CREATE " + index,
		"PROFILE CREATE " + index,
		"PROFILE CYPHER 5 CREATE TEXT " + index,
		"CYPHER 5 PROFILE CREATE " + index,
	} {
		d := openTestDB(t)
		if _, err := d.Query(command); err != nil {
			t.Errorf("%s: %v", command, err)
		} else if got := schemaNames(t, d, nil); !strings.HasPrefix(got, "i") {
			t.Errorf("%s created %q", command, got)
		}
		txn := d.BeginWorking()
		if _, err := d.QueryWorkingCommand(txn, "/* c */ DROP CONSTRAINT i IF EXISTS", nil); err != nil {
			t.Error(err)
		}
		if _, err := d.QueryWorkingCommand(txn, "DROP /* c */ INDEX i IF EXISTS", nil); err != nil {
			t.Error(err)
		}
		if got := schemaNames(t, d, txn); got != "" {
			t.Errorf("commented DROP commands kept %q", got)
		}
	}

	d := openTestDB(t)
	if _, err := d.Query("CREATE INDEX `i // x` FOR (n:`T /* m */`) ON (n.a) // c"); err != nil {
		t.Fatal(err)
	}
	result, err := d.Query("/* c */ SHOW INDEXES YIELD name, labelsOrTypes WHERE name = 'i // x' RETURN labelsOrTypes")
	if err != nil || len(result.Rows) != 1 || fmt.Sprint(result.Rows[0][0]) != "[T /* m */]" {
		t.Fatalf("comment markers inside names: %v, %v", result, err)
	}
	for _, command := range []string{"EXPLAIN CREATE " + index, "CYPHER 5 EXPLAIN CREATE " + index, "/* c */ EXPLAIN CREATE " + index} {
		if _, err := d.Query(command); err != nil {
			t.Errorf("%s: %v", command, err)
		}
		if got := schemaNames(t, d, nil); got != "i // x" {
			t.Fatalf("%s changed the schema: %q", command, got)
		}
	}
	// A command that nothing executes must not look like a success.
	if _, err := d.Query("CREATE USER bob"); err == nil {
		t.Error("CREATE USER on an embedded database reported success")
	}
}
