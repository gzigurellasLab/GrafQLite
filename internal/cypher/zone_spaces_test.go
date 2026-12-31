package cypher

import (
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func TestTimeZoneNamesCanHaveSpaces(t *testing.T) {
	g := graph.New()
	for _, expression := range []string{
		`datetime({year: 2024, timezone: 'America/Los Angeles'})`,
		`datetime({year: 2024, timezone: 'america/los angeles'})`,
		`datetime('2024-01-01T00:00[America/Los Angeles]')`,
		`datetime.truncate('day', datetime('2024-01-01T10:00Z'), {timezone: 'America/Los Angeles'})`,
	} {
		if got := run(t, g, "RETURN toString("+expression+")").Rows[0][0]; got != "2024-01-01T00:00:00-08:00[America/Los_Angeles]" && got != "2024-01-01T00:00-08:00[America/Los_Angeles]" {
			t.Errorf("%s = %v", expression, got)
		}
	}
	for _, function := range []string{"date", "datetime", "localdatetime", "localtime", "time"} {
		for _, call := range []string{`({timezone: 'America/Los Angeles'})`, `.realtime('America/Los Angeles')`, `.statement('America/Los Angeles')`, `.transaction('America/Los Angeles')`} {
			run(t, g, "RETURN "+function+call)
		}
	}
	for name, want := range map[string]string{
		"New York":      "Text 'New_York' could not be parsed at index 0\n\"New_York\"\n ^",
		"Europe/Rome x": "Text 'Europe/Rome_x' could not be parsed, unparsed text found at index 11\n\"Europe/Rome_x\"\n            ^",
		"UTC+1":         "Text 'UTC+1' could not be parsed, unparsed text found at index 3\n\"UTC+1\"\n    ^",
	} {
		if err := runErr(t, g, "RETURN datetime({timezone: '"+name+"'})"); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, ok := ZoneByID("America/Los Angeles"); ok {
		t.Error("a driver can send a zone with a space")
	}
}
