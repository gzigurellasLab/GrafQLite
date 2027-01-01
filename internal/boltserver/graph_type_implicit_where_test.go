package boltserver

import (
	"testing"

	"github.com/neo4j/neo4j-go-driver/v5/neo4j"
)

func TestBoltGraphTypeWhereWithoutYieldSupportsExplainAndProfile(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()
	driver := newDriver(t, uri)
	defer driver.Close()
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "neo4j"})
	defer session.Close()
	runQuery(t, driver, `ALTER CURRENT GRAPH TYPE SET { (:Person => {name :: STRING NOT NULL}) }`, nil)

	for _, query := range []string{
		`SHOW CURRENT GRAPH TYPE WHERE specification CONTAINS 'Person'`,
		`SHOW CURRENT GRAPH TYPE AS GRAPH WHERE size(nodes) > 0`,
	} {
		t.Run(query, func(t *testing.T) {
			explained, err := session.Run("EXPLAIN "+query, nil)
			if err != nil {
				t.Fatalf("EXPLAIN %s: %v", query, err)
			}
			explainSummary, err := explained.Consume()
			if err != nil {
				t.Fatalf("consume EXPLAIN %s: %v", query, err)
			}
			if !boltPlanContainsOperator(explainSummary.Plan(), "ShowCurrentGraphType") || !boltPlanContainsOperator(explainSummary.Plan(), "Filter") {
				t.Fatalf("EXPLAIN %s omitted the SHOW source or WHERE filter: %#v", query, explainSummary.Plan())
			}

			profiled, err := session.Run("PROFILE "+query, nil)
			if err != nil {
				t.Fatalf("PROFILE %s: %v", query, err)
			}
			rows, err := profiled.Collect()
			if err != nil || len(rows) != 1 {
				t.Fatalf("PROFILE %s rows = %#v, err=%v; want one row", query, rows, err)
			}
			profileSummary, err := profiled.Consume()
			if err != nil {
				t.Fatalf("consume PROFILE %s: %v", query, err)
			}
			plan := profileSummary.Profile()
			if !boltProfileContainsOperator(plan, "ShowCurrentGraphType") || !boltProfileContainsOperator(plan, "Filter") {
				t.Fatalf("PROFILE %s omitted the SHOW source or WHERE filter: %#v", query, plan)
			}
		})
	}
}
