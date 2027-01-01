package db

import (
	"testing"
)

func TestLoadCSVNotification(t *testing.T) {
	d := openTestDB(t)
	mustQuery(t, d, "UNWIND range(1, 10001) AS i CREATE (:Person {name: 'a' + i})")
	const query = "LOAD CSV FROM 'file:///x.csv' AS line MATCH (p:Person {name: line[0]}) RETURN p"
	got := d.Notifications(query, nil)
	if len(got) != 1 || got[0].(map[string]any)["gql_status"] != "03N93" {
		t.Errorf("notifications %v, want 03N93", got)
	}
	mustQuery(t, d, "CREATE INDEX FOR (p:Person) ON (p.name)")
	if got := d.Notifications(query, nil); len(got) != 0 {
		t.Errorf("notifications with an index: %v", got)
	}
}
