package cypher

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

// Neo4j 5.26.31 and 2026.11 do not know these names.
func TestFunctionsThatNeo4jDoesNotHave(t *testing.T) {
	names := strings.Fields(`collDistinct collFlatten collIndexOf collInsert collMax collMin collRemove collSort
		cellDistinct cellDistinctAlias stringIndexOf stringJoin stringRegexReplace withinBBox distance durationBetween
		zonedDateTime zonedTime local_date_time stdDev stdDevP date.fromClock datetime.fromClock localdatetime.fromClock
		localtime.fromClock time.fromClock duration.transaction duration.statement date.year date.dayOfWeek`)
	for _, name := range names {
		for _, version := range []string{"5", "25"} {
			query := "CYPHER " + version + " UNWIND [] AS l RETURN " + name + "(l)"
			_, err := Exec(fixture(t), mustParse(t, query))
			if !errors.As(err, new(*SyntaxError)) || !strings.Contains(err.Error(), "unknown function") {
				t.Errorf("%s: %v, want an unknown function", query, err)
			}
			if slices.ContainsFunc(RegisteredFunctionsForCypherVersion(version), func(f FunctionInfo) bool { return strings.EqualFold(f.Name, name) }) {
				t.Errorf("SHOW FUNCTIONS of Cypher %s has %s", version, name)
			}
		}
	}
}

// Neo4j 5.26 does not know these names, and 2026.11 has them.
func TestFunctionsOfCypher25(t *testing.T) {
	names := strings.Fields(`duration_between local_time local_datetime zoned_time zoned_datetime property_exists ln ceiling
		coll.sort uuid allReduce vector string.join`)
	for _, name := range names {
		if slices.ContainsFunc(RegisteredFunctionsForCypherVersion("5"), func(f FunctionInfo) bool { return strings.EqualFold(f.Name, name) }) {
			t.Errorf("SHOW FUNCTIONS of Cypher 5 has %s", name)
		}
		if !slices.ContainsFunc(RegisteredFunctionsForCypherVersion("25"), func(f FunctionInfo) bool { return strings.EqualFold(f.Name, name) }) {
			t.Errorf("SHOW FUNCTIONS of Cypher 25 omits %s", name)
		}
	}
	for _, call := range []string{"local_time('00:00')", "zoned_time('00:00Z')", "zoned_datetime('2020-01-01T00:00Z')", "duration_between(date(), date())"} {
		assertAcceptance(t, "RETURN "+call, false)
		assertAcceptance(t, "CYPHER 25 RETURN "+call, true)
	}
}
