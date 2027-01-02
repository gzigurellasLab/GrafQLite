package db

import (
	"errors"
	"testing"
)

// The query that repeats a unique value fails, and not only the commit.
func TestQueryFailsThatRepeatsAUniqueValue(t *testing.T) {
	const create = "CREATE (:A {id: 1})"
	for name, test := range map[string]struct {
		before  []string // these succeed
		query   string
		message string // is empty if the query succeeds
	}{
		"committed value":              {nil, "CREATE (:A {id: 0})", "Node(0) already exists with label `A` and property `id` = 0"},
		"value of the transaction":     {[]string{create}, create, "Node(1) already exists with label `A` and property `id` = 1"},
		"twice in a query":             {nil, "UNWIND [1, 1] AS id CREATE (:A {id: id})", "Node(1) already exists with label `A` and property `id` = 1"},
		"changed property":             {[]string{create}, "MATCH (a:A {id: 1}) SET a.id = 0", "Node(0) already exists with label `A` and property `id` = 0"},
		"new label":                    {[]string{"CREATE (:C {id: 0})"}, "MATCH (c:C) SET c:A", "Node(0) already exists with label `A` and property `id` = 0"},
		"key":                          {[]string{"CREATE (:K {id: 1})"}, "CREATE (:K {id: 1})", "Node(1) already exists with label `K` and property `id` = 1"},
		"relationship":                 {[]string{"CREATE ()-[:R {id: 1}]->()"}, "CREATE ()-[:R {id: 1}]->()", "Relationship(0) already exists with type `R` and property `id` = 1"},
		"value that is free again":     {[]string{"MATCH (a:A) DELETE a"}, "CREATE (:A {id: 0})", ""},
		"MERGE":                        {[]string{create}, "MERGE (:A {id: 1})", ""},
		"values that change places":    {[]string{create}, "MATCH (a:A {id: 0}), (b:A {id: 1}) SET a.id = 1, b.id = 0", ""},
		"key that is not complete yet": {nil, "CREATE (:K)", ""},
	} {
		t.Run(name, func(t *testing.T) {
			d := openTestDB(t)
			mustQuery(t, d, "CREATE CONSTRAINT FOR (a:A) REQUIRE a.id IS UNIQUE")
			mustQuery(t, d, "CREATE CONSTRAINT FOR (k:K) REQUIRE k.id IS NODE KEY")
			mustQuery(t, d, "CREATE CONSTRAINT FOR ()-[r:R]-() REQUIRE r.id IS UNIQUE")
			mustQuery(t, d, "CREATE (:A {id: 0})")
			transaction := d.BeginWorking()
			defer d.ReleaseWorkingTxnLocks(transaction)
			for _, query := range test.before {
				if _, err := statement(d, transaction, query); err != nil {
					t.Fatalf("%s: %v", query, err)
				}
			}
			nodes := len(transaction.Work.Nodes())
			_, err := statement(d, transaction, test.query)
			if test.message == "" {
				if err != nil {
					t.Error(err)
				}
				return
			}
			var violated *CommandError
			if !errors.As(err, &violated) || violated.Code != constraintViolated || violated.Message != test.message {
				t.Errorf("got %v, want %s", err, test.message)
			}
			if got := len(transaction.Work.Nodes()); got != nodes {
				t.Errorf("the query left %d nodes, want %d", got, nodes)
			}
		})
	}
}
