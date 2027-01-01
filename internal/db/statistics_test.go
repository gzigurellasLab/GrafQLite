package db

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func statisticsOf(t *testing.T, d *DB, call string) map[string]map[string]any {
	t.Helper()
	sections := map[string]map[string]any{}
	for _, row := range rowsOf(t, d, call+" YIELD section, data RETURN section, data") {
		sections[row[0].(string)] = row[1].(map[string]any)
	}
	return sections
}

func statisticsDatabase(t *testing.T) *DB {
	t.Helper()
	d := openTestDB(t)
	for _, query := range []string{
		"CREATE (:Patient {diagnosis: 1})-[:TREATED_BY {since: 1, code: 3}]->(:Doctor {name: 2})",
		"CREATE INDEX FOR (n:Patient) ON (n.diagnosis)",
		"CREATE FULLTEXT INDEX FOR (n:Patient|Doctor) ON EACH [n.diagnosis, n.name]",
		"CREATE INDEX FOR ()-[r:TREATED_BY]-() ON (r.since)",
		"CREATE CONSTRAINT FOR (n:Doctor) REQUIRE n.name IS UNIQUE",
		"CREATE CONSTRAINT FOR ()-[r:TREATED_BY]-() REQUIRE r.code IS UNIQUE",
	} {
		mustQuery(t, d, query)
	}
	return d
}

func TestAnonymizedStatisticsHideNames(t *testing.T) {
	d := statisticsDatabase(t)
	sections := statisticsOf(t, d, "CALL db.stats.retrieveAllAnonymized('customer 7')")
	text := fmt.Sprint(sections["GRAPH COUNTS"])
	for _, name := range []string{"Patient", "Doctor", "TREATED_BY", "diagnosis", "since", "name"} {
		if strings.Contains(text, name) {
			t.Errorf("the anonymized statistics show %s: %s", name, text)
		}
	}
	for _, name := range []string{"label:L0", "label:L1", "relationshipType:R0", "properties:[p", "startLabel:L", "labels:[L"} {
		if !strings.Contains(text, name) {
			t.Errorf("the anonymized statistics lack %s: %s", name, text)
		}
	}
	if token := sections["META"]["graphToken"]; token != "customer 7" {
		t.Errorf("the graph token is %v", token)
	}
	if text := fmt.Sprint(statisticsOf(t, d, "CALL db.stats.retrieve('GRAPH COUNTS')")); !strings.Contains(text, "Patient") {
		t.Errorf("the usual statistics lack the label Patient: %s", text)
	}
}

func TestStatisticsDescribeConstraintsAndSystem(t *testing.T) {
	d := statisticsDatabase(t)
	constraints := statisticsOf(t, d, "CALL db.stats.retrieve('GRAPH COUNTS')")["GRAPH COUNTS"]["constraints"].([]any)
	found := map[string]bool{}
	for _, constraint := range constraints {
		constraint := constraint.(map[string]any)
		found[fmt.Sprintf("%v, %v, %v", constraint["type"], constraint["label"], constraint["relationshipType"])] = true
	}
	if !found["Uniqueness constraint, Doctor, <nil>"] || !found["Uniqueness constraint, <nil>, TREATED_BY"] {
		t.Errorf("the constraints are %v", constraints)
	}
	meta := statisticsOf(t, d, "CALL db.stats.retrieve('META')")["META"]
	if token, given := meta["graphToken"]; !given || token != nil {
		t.Errorf("the graph token is %v", token)
	}
	if fmt.Sprint(meta["internal"]) != "map[numSilentQueryCollectionMisses:0]" {
		t.Errorf("internal is %v", meta["internal"])
	}
	for _, name := range []string{"availableProcessors", "osName", "osArch", "byteOrder", "userTimezone"} {
		if system := meta["system"].(map[string]any); system[name] == nil || system[name] == "" {
			t.Errorf("the system lacks %s: %v", name, system)
		}
	}
	recent := rowsOf(t, d, "CALL db.stats.retrieve('META') YIELD data RETURN data.retrieveTime > datetime() - duration({minutes: 1})")
	if recent[0][0] != true {
		t.Errorf("the statistics were not retrieved just now (%v): %v", time.Now(), meta["retrieveTime"])
	}
}
