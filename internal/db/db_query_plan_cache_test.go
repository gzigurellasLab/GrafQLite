package db

import (
	"strconv"
	"testing"
)

func TestExplainedPlanKeyNormalizesExecutionPrefixes(t *testing.T) {
	query := "MATCH (n) RETURN n"
	for _, source := range []string{
		query,
		"EXPLAIN " + query,
		"PROFILE " + query,
		"  explain  " + query + "  ",
		" profile\n" + query,
	} {
		if got := explainedPlanKey(source); got != query {
			t.Errorf("explainedPlanKey(%q) = %q, want %q", source, got, query)
		}
	}
	if got := explainedPlanKey("EXPLAIN PROFILE " + query); got != "PROFILE "+query {
		t.Fatalf("explainedPlanKey should remove only the execution prefix, got %q", got)
	}
}

func TestExplainedPlanCacheIsBoundedAndPerDatabase(t *testing.T) {
	database := &DB{}
	otherDatabase := &DB{}
	var nilDatabase *DB
	nilDatabase.rememberExplainedPlan("MATCH (n) RETURN n")
	if nilDatabase.hasExplainedPlan("MATCH (n) RETURN n") {
		t.Fatal("nil database reported an explained-plan cache hit")
	}
	database.rememberExplainedPlan("")
	if database.hasExplainedPlan("MATCH (n) RETURN n") || database.hasExplainedPlan("") {
		t.Fatal("empty explained-plan cache reported a hit")
	}
	database.rememberExplainedPlan("EXPLAIN MATCH (n) RETURN n")
	if !database.hasExplainedPlan("PROFILE MATCH (n) RETURN n") {
		t.Fatal("EXPLAIN plan was not shared with the matching PROFILE source")
	}
	if otherDatabase.hasExplainedPlan("MATCH (n) RETURN n") {
		t.Fatal("explained-plan state leaked to another single-file database handle")
	}
	for index := range maxRememberedExplainedPlans - 1 {
		database.rememberExplainedPlan("MATCH (n) RETURN n // " + strconv.Itoa(index+1))
	}
	database.rememberExplainedPlan("MATCH (n) RETURN n // overflow")
	if database.hasExplainedPlan("PROFILE MATCH (n) RETURN n") {
		t.Fatal("bounded cache did not evict old entries after reaching its limit")
	}
	if !database.hasExplainedPlan("PROFILE MATCH (n) RETURN n // overflow") {
		t.Fatal("bounded cache did not retain the most recently explained source")
	}
}
