package db

import "testing"

func TestSchemaCommandWithUnicodeEscapes(t *testing.T) {
	database, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	if _, err := database.Query(`CREATE \u0049NDEX by_name FOR (n:Person) ON (n.n\u0061me)`); err != nil {
		t.Fatal(err)
	}
	result, err := database.Query("SHOW INDEXES YIELD name, properties WHERE name = 'by_name' RETURN properties")
	if err != nil || len(result.Rows) != 1 || result.Rows[0][0].([]any)[0] != "name" {
		t.Fatalf("got %v, %v", result, err)
	}
}
