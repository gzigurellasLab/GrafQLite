package cypher

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Neo4j 2026.11 gave these results with the same setting.
func TestDefaultTimeZone(t *testing.T) {
	startWith(t, timeZoneSetting+"=Europe/Rome")
	rome, err := time.LoadLocation("Europe/Rome")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().In(rome).Format("-07:00")
	for call, want := range map[string]string{
		`datetime('2026-07-01T10:00')`:                                                       "2026-07-01T10:00:00+02:00[Europe/Rome]",
		`datetime('2026-07-01T10:00Z')`:                                                      "2026-07-01T10:00:00Z",
		`datetime('2026-07-01T10:00[Asia/Tokyo]')`:                                           "2026-07-01T10:00:00+09:00[Asia/Tokyo]",
		`datetime('2026')`:                                                                   "2026-01-01T00:00:00+01:00[Europe/Rome]",
		`datetime({year: 2026})`:                                                             "2026-01-01T00:00:00+01:00[Europe/Rome]",
		`datetime({epochSeconds: 0})`:                                                        "1970-01-01T01:00:00+01:00[Europe/Rome]",
		`datetime({epochMillis: 0, timezone: '+02:00'})`:                                     "1970-01-01T02:00:00+02:00",
		`datetime({date: date('2026-07-01')})`:                                               "2026-07-01T00:00:00+02:00[Europe/Rome]",
		`datetime({datetime: datetime('2026-07-01T10:00Z')})`:                                "2026-07-01T10:00:00Z",
		`datetime({time: localtime('10:00'), date: date('2026-07-01')})`:                     "2026-07-01T10:00:00+02:00[Europe/Rome]",
		`datetime(localdatetime('2026-07-01T10:00'))`:                                        "2026-07-01T10:00:00+02:00[Europe/Rome]",
		`localdatetime(datetime('2026-07-01T10:00Z'))`:                                       "2026-07-01T10:00:00",
		`datetime.truncate('month', localdatetime('2026-07-01T10:00'), {day: 5})`:            "2026-07-05T00:00:00+02:00[Europe/Rome]",
		`datetime.truncate('day', date('2026-07-01'))`:                                       "2026-07-01T00:00:00+02:00[Europe/Rome]",
		`datetime.truncate('day', datetime('2026-07-01T10:00Z'))`:                            "2026-07-01T00:00:00Z",
		`datetime.fromEpoch(0, 0)`:                                                           "1970-01-01T00:00:00Z",
		`datetime('01/07/2026 10:00', 'dd/MM/yyyy HH:mm')`:                                   "2026-07-01T10:00:00+02:00[Europe/Rome]",
		`datetime('2026-03-29T02:30')`:                                                       "2026-03-29T03:30:00+02:00[Europe/Rome]",
		`time('10:00')`:                                                                      "10:00:00" + now,
		`time('10:00Z')`:                                                                     "10:00:00Z",
		`time({hour: 3})`:                                                                    "03:00:00" + now,
		`time(localtime('10:00'))`:                                                           "10:00:00" + now,
		`time.truncate('hour', localtime('10:20'))`:                                          "10:00:00" + now,
		`time('10:00', 'HH:mm')`:                                                             "10:00:00" + now,
		`duration.between(localdatetime('2026-07-01T10:00'), datetime('2026-07-01T10:00Z'))`: "PT0S",
		`datetime().timezone`:                                                                "Europe/Rome",
		`datetime.transaction().timezone`:                                                    "Europe/Rome",
		`datetime.realtime().timezone`:                                                       "Europe/Rome",
		`time().offset`:                                                                      now,
	} {
		got := run(t, fixture(t), `CYPHER 25 RETURN toString(`+call+`)`).Rows[0][0]
		if got != want {
			t.Errorf("%s = %v, want %s", call, got, want)
		}
	}
	hour := run(t, fixture(t), `RETURN localtime().hour`).Rows[0][0]
	if want := int64(time.Now().In(rome).Hour()); hour != want {
		t.Errorf("localtime() has the hour %v, want %d", hour, want)
	}
}

func TestNoFilesForLoadCSV(t *testing.T) {
	file := filepath.Join(t.TempDir(), "a.csv")
	if err := os.WriteFile(file, []byte("a"), 0o600); err != nil {
		t.Fatal(err)
	}
	startWith(t, fileURLSetting+"=false")
	for _, source := range []string{file, "file://" + file, "FILE:" + file, "x://../.." + file, "file://localhost" + file} {
		err := runErr(t, fixture(t), `LOAD CSV FROM '`+source+`' AS row RETURN row`)
		if want := "Cannot load from URL '" + source + "': configuration property 'dbms.security.allow_csv_import_from_file_urls' is false"; err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("got %v, want %s", err, want)
		}
	}
}
