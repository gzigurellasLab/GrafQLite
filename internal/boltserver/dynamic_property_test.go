package boltserver

import (
	"slices"
	"testing"

	"github.com/neo4j/neo4j-go-driver/v5/neo4j"
)

func TestDynamicPropertiesOfIndexedLabelsGetANotification(t *testing.T) {
	address, _ := startServer(t)
	driver := newDriver(t, address)
	defer driver.Close()
	statuses := func(query string) (codes []string) {
		t.Helper()
		session := driver.NewSession(neo4j.SessionConfig{})
		defer session.Close()
		result, err := session.Run(query, map[string]any{"k": "a"})
		if err != nil {
			t.Fatal(err)
		}
		summary, err := result.Consume()
		if err != nil {
			t.Fatal(err)
		}
		for _, status := range summary.GqlStatusObjects() {
			codes = append(codes, status.GqlStatus())
		}
		return codes
	}
	statuses("CREATE INDEX FOR (n:A) ON (n.a)")
	statuses("CREATE CONSTRAINT FOR (n:C) REQUIRE n.a IS UNIQUE")
	statuses("CREATE (:A:C {a: 1})")
	for _, query := range []string{"MATCH (n:A) WHERE n[$k] = 1 RETURN n", "MATCH (n:C) WHERE n[$k] = 1 RETURN n", "EXPLAIN MATCH (n:A) WHERE n[$k] = 1 RETURN n"} {
		if got := statuses(query); !slices.Contains(got, "03N95") {
			t.Errorf("%s: statuses %q, want 03N95", query, got)
		}
	}
}
