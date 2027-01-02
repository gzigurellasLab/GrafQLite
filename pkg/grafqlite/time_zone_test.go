package grafqlite_test

import (
	"testing"
	"time"

	"github.com/gzigurellasLab/GrafQLite/pkg/grafqlite"
)

// Go has names for time zones that Cypher does not know: Local for the zone of
// the computer, and any text for a zone with an offset.
func TestTimeZonesOfParameters(t *testing.T) {
	path := t.TempDir() + "/times.gqlite"
	db, err := grafqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	rome, err := time.LoadLocation("Europe/Rome")
	if err != nil {
		t.Fatal(err)
	}
	local := time.Local
	t.Cleanup(func() { time.Local = local })
	// As if the computer were in Nepal. The name of time.Local is always Local.
	time.Local = time.FixedZone("Local", 20700)
	parsed, err := time.Parse(time.RFC1123, "Wed, 01 Jul 2020 12:00:00 EST") // Go does not know the offset of EST
	if err != nil {
		t.Fatal(err)
	}
	noon := func(zone *time.Location) time.Time { return time.Date(2020, 7, 1, 12, 0, 0, 0, zone) }
	for _, test := range []struct {
		value time.Time
		want  string
	}{
		{noon(time.UTC), "2020-07-01T12:00:00Z"},
		{noon(rome), "2020-07-01T12:00:00+02:00[Europe/Rome]"},
		{noon(time.Local), "2020-07-01T12:00:00+05:45"},
		{noon(time.FixedZone("", -3600)), "2020-07-01T12:00:00-01:00"},
		{noon(time.FixedZone("Offset", 7200)), "2020-07-01T12:00:00+02:00"},
		{noon(time.FixedZone("Europe/Rome", 3600)), "2020-07-01T12:00:00+01:00"}, // not the offset of that day
		{parsed, "2020-07-01T12:00:00Z"},
	} {
		result, err := db.QueryParams("CREATE (n:When {at: $at}) RETURN toString($at), toString(n.at)", map[string]any{"at": test.value})
		if err != nil {
			t.Errorf("%s: %v", test.value, err)
			continue
		}
		if got := result.Rows[0]; got[0] != test.want || got[1] != test.want {
			t.Errorf("%s: %v, want %s", test.value, got, test.want)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if db, err = grafqlite.Open(path); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if result, err := db.Query("MATCH (n:When) WHERE datetime(toString(n.at)) = n.at RETURN count(n)"); err != nil || result.Rows[0][0] != int64(7) {
		t.Errorf("after opening again: %v, %v", result, err)
	}
}
