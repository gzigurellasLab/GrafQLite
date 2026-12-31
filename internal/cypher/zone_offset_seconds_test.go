package cypher

import (
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// Neo4j 2026 reads these offsets. The zones of the 19th century have them, so
// toString() writes them too.
func TestZoneOffsetsWithSeconds(t *testing.T) {
	for expression, want := range map[string]any{
		"toString(datetime('2020-07-01T10:20:30+01:00:30'))":                                                        "2020-07-01T10:20:30+01:00:30",
		"toString(time('10:20+010030'))":                                                                            "10:20:00+01:00:30",
		"toString(time('10:20-01:0030'))":                                                                           "10:20:00-01:00:30",
		"toString(datetime('1800-01-01T10:20:30+00:49:56[Europe/Rome]'))":                                           "1800-01-01T10:20:30+00:49:56[Europe/Rome]",
		"datetime(toString(datetime('1800-01-01T00:00[Europe/Rome]'))) = datetime('1800-01-01T00:00[Europe/Rome]')": true,
	} {
		result, err := Exec(graph.New(), mustParse(t, "RETURN "+expression+" AS x"))
		if err != nil {
			t.Errorf("%s: %v", expression, err)
		} else if got := result.Rows[0][0]; got != want {
			t.Errorf("%s is %v, want %v", expression, got, want)
		}
	}
	for _, text := range []string{"10:20+01:00:60", "10:20+18:00:01", "10:20+01003"} {
		if _, err := Exec(graph.New(), mustParse(t, "RETURN time('"+text+"')")); err == nil {
			t.Errorf("time('%s') is not an error", text)
		}
	}
}
