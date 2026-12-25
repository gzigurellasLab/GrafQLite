package cypher

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func TestTemporalClockFunctionsHonorTransactionClockAndTimezone(t *testing.T) {
	transactionTime := time.Date(2024, time.January, 1, 12, 0, 0, 0, time.UTC)
	statementStarted := time.Now()
	result, err := ExecParams(graph.New(), mustParse(t, `CYPHER 25 RETURN time.transaction('America/Los_Angeles'), datetime.statement('+02:00'), localdatetime.transaction('UTC'), date.transaction('Pacific/Kiritimati'), valueType(time.transaction('America/Los_Angeles')), valueType(datetime.statement('+02:00')), valueType(localdatetime.transaction('UTC')), valueType(date.transaction('Pacific/Kiritimati'))`), Params{TransactionTimeParam: transactionTime})
	if err != nil {
		t.Fatal(err)
	}
	wantTypes := []any{"ZONED TIME NOT NULL", "ZONED DATETIME NOT NULL", "LOCAL DATETIME NOT NULL", "DATE NOT NULL"}
	if !reflect.DeepEqual(result.Rows[0][4:], wantTypes) {
		t.Fatalf("clock function types = %#v, want %#v", result.Rows[0][4:], wantTypes)
	}
	if got, ok := result.Rows[0][0].(string); !ok || got != "04:00:00-08:00" {
		t.Fatalf("transaction time in LA = %#v", result.Rows[0][0])
	}
	statementDateTime, ok := result.Rows[0][1].(string)
	if !ok || !strings.HasSuffix(statementDateTime, "+02:00") {
		t.Fatalf("statement datetime timezone = %#v", result.Rows[0][1])
	}
	parsedStatementTime, err := time.Parse(time.RFC3339Nano, statementDateTime)
	if err != nil || parsedStatementTime.Before(statementStarted.Add(-time.Second)) || parsedStatementTime.After(time.Now().Add(time.Second)) {
		t.Fatalf("statement datetime did not use the current statement clock: %q, err=%v", statementDateTime, err)
	}
	if got := result.Rows[0][2]; got != "2024-01-01T12:00:00" {
		t.Fatalf("transaction local datetime in UTC = %#v", got)
	}
	if got := result.Rows[0][3]; got != "2024-01-02" {
		t.Fatalf("transaction date in Kiritimati = %#v", got)
	}

	if _, err := Exec(graph.New(), mustParse(t, `RETURN time.transaction('Mars/Olympus_Mons')`)); err == nil {
		t.Fatal("invalid transaction timezone was accepted")
	}
}

func TestTimeComponentTimezoneUsesCurrentStatementDate(t *testing.T) {
	for _, test := range []struct {
		name string
		now  time.Time
		zone string
		want string
	}{
		{"Los Angeles winter", time.Date(2024, time.January, 15, 12, 0, 0, 0, time.UTC), "America/Los_Angeles", "12:00:00-08:00"},
		{"Los Angeles summer", time.Date(2024, time.July, 15, 12, 0, 0, 0, time.UTC), "America/Los_Angeles", "12:00:00-07:00"},
		{"Stockholm winter", time.Date(2024, time.January, 15, 12, 0, 0, 0, time.UTC), "Europe/Stockholm", "12:00:00+01:00"},
		{"Stockholm summer", time.Date(2024, time.July, 15, 12, 0, 0, 0, time.UTC), "Europe/Stockholm", "12:00:00+02:00"},
	} {
		t.Run(test.name, func(t *testing.T) {
			value, err := fnTime(&EvalCtx{now: test.now}, []any{map[string]any{
				"hour": int64(12), "timezone": test.zone,
			}})
			if err != nil {
				t.Fatalf("time() with timezone %q: %v", test.zone, err)
			}
			if got := value.(TimeValue).String(); got != test.want {
				t.Fatalf("time() in %s = %q, want %q", test.zone, got, test.want)
			}
		})
	}
}

func TestTimeLocationOnStatementDateCoverage(t *testing.T) {
	statementNow := time.Date(2024, time.July, 15, 12, 0, 0, 0, time.UTC)
	location, err := time.LoadLocation("Europe/Stockholm")
	if err != nil {
		t.Fatal(err)
	}
	noZone := map[string]any{"hour": int64(12)}
	if got := timeLocationOnStatementDate(noZone, location, statementNow); got != location {
		t.Fatalf("location without timezone changed to %q", got)
	}
	withBase := map[string]any{"hour": int64(12), "timezone": "Europe/Stockholm", "time": "base"}
	if got := timeLocationOnStatementDate(withBase, location, statementNow); got == location {
		t.Fatal("zoned TIME base did not resolve the target offset for the statement date")
	}
	withZone := map[string]any{"hour": int64(12), "timezone": "Europe/Stockholm"}
	got := timeLocationOnStatementDate(withZone, location, statementNow)
	_, offset := time.Date(2024, time.July, 15, 12, 0, 0, 0, got).Zone()
	if offset != 2*60*60 || len(withZone) != 2 {
		t.Fatalf("location with timezone has offset %d; original components %#v", offset, withZone)
	}
	if got := timeLocationOnStatementDate(withZone, nil, statementNow); got == nil {
		t.Fatal("nil timezone location did not fall back to UTC")
	}
}

func TestTimePatternLocalizedZoneNormalizesToUTC(t *testing.T) {
	for _, test := range []struct {
		name, input, pattern, want string
	}{
		{"specific standard name", "12:34:56 PST", "HH:mm:ss z", "12:34:56Z"},
		{"specific daylight name", "12:34:56 PDT", "HH:mm:ss z", "12:34:56Z"},
		{"generic zone name", "12:34:56 Pacific Time", "HH:mm:ss vvvv", "12:34:56Z"},
	} {
		t.Run(test.name, func(t *testing.T) {
			value, err := fnTime(&EvalCtx{now: time.Date(2024, time.July, 15, 0, 0, 0, 0, time.UTC), cypherVersion: "25"}, []any{test.input, test.pattern})
			if err != nil {
				t.Fatalf("time() with localized timezone: %v", err)
			}
			if got := value.(TimeValue).String(); got != test.want {
				t.Fatalf("time(%q, %q) = %q, want %q", test.input, test.pattern, got, test.want)
			}
		})
	}
	if _, err := fnTime(&EvalCtx{now: time.Now(), cypherVersion: "25"}, []any{"12:34:56 No Such Zone", "HH:mm:ss zzzz"}); err == nil {
		t.Fatal("time() accepted an unknown timezone name")
	}
}
