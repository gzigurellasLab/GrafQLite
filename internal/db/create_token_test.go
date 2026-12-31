package db

import (
	"fmt"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
)

func TestCreateTokensBesideOtherClauses(t *testing.T) {
	path := t.TempDir()
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	for query, want := range map[string]string{
		"CALL db.createLabel('A') RETURN 1 AS a":                                                       "[[1]]",
		"CALL db.createLabel('B') UNION CALL db.createLabel('C')":                                      "[]",
		"UNWIND ['D', 'E'] AS l CALL db.createLabel(l) RETURN l":                                       "[[D] [E]]",
		"CALL { CALL db.createProperty('p') } RETURN 1 AS a":                                           "[[1]]",
		"CREATE (n:F) WITH n CALL db.createProperty('q') CALL db.createRelationshipType('T') DELETE n": "[]",
		"MATCH (n:None) CALL db.createLabel('Never') RETURN n":                                         "[]",
		"CALL db.createLabel(' ')":                                                                     "[]",
	} {
		result, err := d.Query(query)
		if err != nil {
			t.Errorf("%s: %v", query, err)
		} else if got := fmt.Sprint(result.Rows); got != want {
			t.Errorf("%s: %s, want %s", query, got, want)
		}
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	if d, err = Open(path); err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	labels, types, properties := d.SchemaTokens()
	if got := fmt.Sprint(labels, types, properties); got != "[  A B C D E] [T] [p q]" {
		t.Errorf("names after opening the database again: %s", got)
	}
}

func TestWrongTokens(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	const reason = " is not a valid token name. Token names cannot be empty or contain any null-bytes."
	for _, tc := range []struct {
		query, message, code string
	}{
		{"CALL db.createLabel('')", "''" + reason, "42I11"},
		{"CALL db.createLabel(null)", "Null" + reason, "42I11"},
		{"CALL db.createLabel(1)", "Type mismatch: expected String but was Integer", "22NB1"},
		{"CALL db.createLabel('A') YIELD *", "Cannot yield value from void procedure.", "42I42"},
		{"CALL db.createLabel('A') YIELD label", "Cannot yield value from void procedure.", "42I42"},
	} {
		_, err := d.QueryParams(tc.query, cypher.Params{})
		if err == nil || err.Error() != "cypher: "+tc.message {
			t.Errorf("%s: %v, want %s", tc.query, err, tc.message)
		} else if status := gqlstatus.Of(err); status == nil || status.Cause == nil || status.Cause.Code != tc.code {
			t.Errorf("%s: status %+v, want %s", tc.query, status, tc.code)
		}
	}
	if labels, _, _ := d.SchemaTokens(); len(labels) != 0 {
		t.Errorf("labels %q", labels)
	}
}
