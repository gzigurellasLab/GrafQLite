package main

import (
	"reflect"
	"testing"
)

func TestProfileCounterDifferencesRequireExactLogicalParity(t *testing.T) {
	neo := map[string]profileCounters{
		"0":   {operator: "ProduceResults", records: 2},
		"0.0": {operator: "Expand(All)", records: 2, dbHits: 3},
	}
	local := map[string]profileCounters{
		"0":   {operator: "ProduceResults", records: 2},
		"0.0": {operator: "Expand(All)", records: 2, dbHits: 3},
	}
	if differences := profileCounterDifferences(neo, local); len(differences) != 0 {
		t.Fatalf("matching logical PROFILE counters reported differences: %v", differences)
	}
}

func TestProfileCounterDifferencesDetectMissingOperatorsAndCounterDrift(t *testing.T) {
	neo := map[string]profileCounters{
		"0":   {operator: "ProduceResults", records: 2},
		"0.0": {operator: "Expand(All)", records: 2, dbHits: 3},
		"0.1": {operator: "Filter", records: 2, dbHits: 4},
	}
	local := map[string]profileCounters{
		"0":   {operator: "ProduceResults", records: 2},
		"0.0": {operator: "Expand(All)", records: 1, dbHits: 2},
	}
	want := []string{
		"path=0.0 Neo4j={operator:Expand(All) records:2 dbHits:3} GrafQLite={operator:Expand(All) records:1 dbHits:2}",
		"path=0.1 Neo4j={operator:Filter records:2 dbHits:4} GrafQLite={operator: records:0 dbHits:0}",
	}
	if got := profileCounterDifferences(neo, local); !reflect.DeepEqual(got, want) {
		t.Fatalf("profileCounterDifferences() = %v; want %v", got, want)
	}
}

func TestProfileCounterDifferencesDetectOperatorShapeMismatch(t *testing.T) {
	neo := map[string]profileCounters{"0": {operator: "NodeByLabelScan", records: 4, dbHits: 5}}
	local := map[string]profileCounters{"0": {operator: "AllNodesScan", records: 4, dbHits: 5}}
	if differences := profileCounterDifferences(neo, local); len(differences) != 1 {
		t.Fatalf("operator-shape mismatch reported %d differences, want 1: %v", len(differences), differences)
	}
}
