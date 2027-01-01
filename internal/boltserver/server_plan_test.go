package boltserver

import (
	"strings"
	"testing"

	"github.com/neo4j/neo4j-go-driver/v5/neo4j"
)

// operatorName returns the operator without the name of its database.
func operatorName(plan interface{ Operator() string }) string {
	name, _, _ := strings.Cut(plan.Operator(), "@")
	return name
}

// operatorType is operatorName for a plan that a test reads from the protocol.
func operatorType(plan map[string]any) string {
	name, _ := plan["operatorType"].(string)
	name, _, _ = strings.Cut(name, "@")
	return name
}

// Plans have the names and the arguments that tools for Neo4j look for.
func TestPlansForTools(t *testing.T) {
	uri, stop := startServer(t)
	defer stop()
	driver := newDriver(t, uri)
	session := driver.NewSession(neo4j.SessionConfig{})
	defer session.Close()
	summaryOf := func(query string) neo4j.ResultSummary {
		t.Helper()
		result, err := session.Run(query, nil)
		if err != nil {
			t.Fatal(err)
		}
		summary, err := result.Consume()
		if err != nil {
			t.Fatal(err)
		}
		return summary
	}
	plan := summaryOf("EXPLAIN MATCH (n) RETURN n").Plan()
	if plan.Operator() != "ProduceResults@neo4j" || plan.Children()[0].Operator() != "AllNodesScan@neo4j" {
		t.Errorf("operators %s, %s", plan.Operator(), plan.Children()[0].Operator())
	}
	arguments := plan.Arguments()
	if arguments["version"] != "5" || arguments["planner-version"] != "5.26.31" || arguments["runtime-version"] != "5.26.31" {
		t.Errorf("arguments %v", arguments)
	}
	if text, _ := arguments["string-representation"].(string); !strings.Contains(text, "\n| +AllNodesScan   |  1 | n       |") || !strings.HasSuffix(text, "\nTotal database accesses: ?\n") {
		t.Errorf("plan\n%s", text)
	}
	profile := summaryOf("CYPHER 25 PROFILE RETURN 1 AS x").Profile()
	if text, _ := profile.Arguments()["string-representation"].(string); !strings.Contains(text, "| Estimated Rows | Rows | DB Hits | Page Cache Hits/Misses |\n") || !strings.Contains(text, "\nTotal database accesses: 0\n") {
		t.Errorf("profile\n%s", text)
	}
	if command := summaryOf("EXPLAIN SHOW USERS").Plan(); command.Operator() != "AdministrationCommand@system" {
		t.Errorf("command %s", command.Operator())
	}
}
