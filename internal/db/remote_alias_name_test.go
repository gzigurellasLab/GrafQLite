package db

import "testing"

// A remote alias can point to a database with the name of a local one. The
// alias never stands for that local database.
func TestRemoteAliasIsNotTheLocalDatabaseOfTheSameName(t *testing.T) {
	manager, err := OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	if err := manager.Create("sales"); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.QueryParams("sales", "CREATE (:Kept)", nil); err != nil {
		t.Fatal(err)
	}
	if err := manager.CreateRemoteAlias("abroad", "sales", "bolt+s://127.0.0.1:1", "", ""); err != nil {
		t.Fatal(err)
	}
	if err := manager.RecreateDatabaseClearData("abroad"); err == nil {
		t.Error("a remote database cannot be recreated")
	}
	if _, err := manager.Get("abroad"); err == nil {
		t.Error("abroad opens the local database")
	}
	if name := manager.CanonicalName("Abroad"); name != "abroad" {
		t.Errorf("abroad stands for %q", name)
	}
	result, err := manager.QueryParams("sales", "MATCH (n:Kept) RETURN count(n)", nil)
	if err != nil || result.Rows[0][0] != int64(1) {
		t.Errorf("the local database has %v, %v", result, err)
	}
}
