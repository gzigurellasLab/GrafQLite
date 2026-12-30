package cypher

import (
	"fmt"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// Two values with a time zone are equal only if the zone is equal too. For the
// same instant, the offset decides the order, then an offset without a name
// comes before a named zone. The expected values come from Neo4j 5.26.
var zonedOrder = map[string][]string{
	"datetime": {
		"2019-12-31T18:59:00-05:00",
		"2019-12-31T19:00:00-05:00",
		"2020-01-01T00:00:00Z",
		"2020-01-01T00:00:00Z[Africa/Abidjan]",
		"2020-01-01T00:00:00Z[Etc/UTC]",
		"2020-01-01T00:00:00Z[UTC]",
		"2020-01-01T01:00:00+01:00",
		"2020-01-01T01:00:00+01:00[Europe/Paris]",
		"2020-01-01T01:00:00+01:00[Europe/Rome]",
		"2020-01-01T00:00:00.000000001Z",
	},
	"time": {
		"12:00:00+14:00",
		"00:00:00Z",
		"01:00:00+01:00",
		"00:00:00.000000001Z",
		"19:00:00-05:00",
		"23:00:00-01:00",
	},
}

func TestZonedValuesOfTheSameInstantHaveAnOrder(t *testing.T) {
	for function, values := range zonedOrder {
		for i, left := range values {
			for j, right := range values {
				query := fmt.Sprintf("WITH %s('%s') AS a, %s('%s') AS b RETURN a = b, a < b, a <= b, a > b, a >= b, a IN [b], size([x IN [a, b] WHERE x = a])",
					function, left, function, right)
				result, err := Exec(graph.New(), mustParse(t, query))
				if err != nil {
					t.Fatalf("%s: %v", query, err)
				}
				size := int64(1)
				if i == j {
					size = 2
				}
				want := fmt.Sprint([]any{i == j, i < j, i <= j, i > j, i >= j, i == j, size})
				if got := fmt.Sprint(result.Rows[0]); got != want {
					t.Errorf("%s = %s, want %s", query, got, want)
				}
			}
		}
	}
}

func TestZonedPropertiesOfTheSameInstantHaveAnOrder(t *testing.T) {
	for _, indexed := range []bool{false, true} {
		g := graph.New()
		run := func(query string) string {
			t.Helper()
			result, err := Exec(g, mustParse(t, query))
			if err != nil {
				t.Fatalf("%s: %v", query, err)
			}
			return fmt.Sprint(result.Rows)
		}
		if indexed {
			catalog := graph.NewIndexCatalog()
			catalog.SetPropertyIndexes([]graph.PropertyIndex{{Name: "zoned", Label: "Zoned", Property: "v", Type: "RANGE"}})
			g.SetIndexCatalog(catalog)
		}
		for i, value := range zonedOrder["datetime"] {
			run(fmt.Sprintf("CREATE (:Zoned {id: %d, v: datetime('%s')})", 9-i, value))
		}
		for query, want := range map[string]string{
			"MATCH (n:Zoned) WHERE n.v = datetime('2020-01-01T00:00Z') RETURN n.id":                              "[[7]]",
			"MATCH (n:Zoned {v: datetime('2020-01-01T01:00+01:00')}) RETURN n.id":                                "[[3]]",
			"MATCH (n:Zoned) WHERE n.v < datetime('2020-01-01T00:00Z') WITH n ORDER BY n.v RETURN n.id":          "[[9] [8]]",
			"MATCH (n:Zoned) WHERE n.v >= datetime('2020-01-01T01:00[Europe/Paris]') RETURN count(n)":            "[[3]]",
			"MATCH (n:Zoned) WHERE n.v > datetime('2000-01-01T00:00Z') WITH n ORDER BY n.v RETURN collect(n.id)": "[[[9 8 7 6 5 4 3 2 1 0]]]",
			"MATCH (n:Zoned) RETURN toString(min(n.v)), toString(max(n.v))":                                      "[[2019-12-31T18:59:00-05:00 2020-01-01T00:00:00.000000001Z]]",
		} {
			if got := run(query); got != want {
				t.Errorf("index %t: %s = %s, want %s", indexed, query, got, want)
			}
		}
	}
}

// A value without a zone does not remember the zone of its source.
func TestLocalValuesIgnoreTheZoneOfTheirSource(t *testing.T) {
	for source, value := range map[string]string{
		"localdatetime": "localdatetime('2020-07-01T01:00')",
		"date":          "date('2020-07-01')",
		"localtime":     "localtime('01:00')",
		"time":          "time('01:00+02:00')",
	} {
		query := "WITH " + source + "(datetime('2020-07-01T01:00[Europe/Rome]')) AS a, " + value + " AS b RETURN a = b, a < b, a > b"
		result, err := Exec(graph.New(), mustParse(t, query))
		if err != nil {
			t.Fatalf("%s: %v", query, err)
		}
		if got := fmt.Sprint(result.Rows[0]); got != "[true false false]" {
			t.Errorf("%s = %s, want [true false false]", query, got)
		}
	}
}
