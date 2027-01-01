package boltserver

import (
	"testing"
	"time"

	"github.com/neo4j/neo4j-go-driver/v5/neo4j"
)

func TestBoltLocalDateTimeGQLAlias(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()
	driver := newDriver(t, uri)
	defer driver.Close()

	records := runQuery(t, driver, `CYPHER 25 RETURN
		local_datetime('2020-05-06T12:30:00') = localdatetime('2020-05-06T12:30:00') AS equivalent,
		local_datetime(null) AS nullValue`, nil)
	if len(records) != 1 || col(t, records[0], "equivalent") != true || col(t, records[0], "nullValue") != nil {
		t.Fatalf("local_datetime() Bolt result = %#v; want equivalent=true and null propagation", records)
	}

	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "neo4j"})
	defer session.Close()
	result, err := session.Run(`CYPHER 5 RETURN local_datetime('2020-05-06T12:30:00')`, nil)
	if err == nil {
		_, err = result.Consume()
	}
	if err == nil {
		t.Fatal("local_datetime() was accepted over Bolt in Cypher 5")
	}
}

func TestBoltCypherVersionedSizeCatalog(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()
	driver := newDriver(t, uri)
	defer driver.Close()

	for _, test := range []struct {
		query     string
		signature string
		argType   string
	}{
		{"CYPHER 5 SHOW FUNCTIONS YIELD name, signature, argumentDescription WHERE name = 'size' RETURN signature, argumentDescription", "size(input :: STRING | LIST<ANY>) :: INTEGER", "STRING | LIST<ANY>"},
		{"CYPHER 25 SHOW FUNCTIONS YIELD name, signature, argumentDescription WHERE name = 'size' RETURN signature, argumentDescription", "size(input :: STRING | VECTOR | LIST<ANY>) :: INTEGER", "STRING | VECTOR | LIST<ANY>"},
	} {
		records := runQuery(t, driver, test.query, nil)
		if len(records) != 1 || col(t, records[0], "signature") != test.signature {
			t.Fatalf("%s records = %#v; want signature %q", test.query, records, test.signature)
		}
		arguments, ok := col(t, records[0], "argumentDescription").([]any)
		if !ok || len(arguments) != 1 {
			t.Fatalf("%s argumentDescription = %#v; want one argument", test.query, col(t, records[0], "argumentDescription"))
		}
		metadata, ok := arguments[0].(map[string]any)
		if !ok || metadata["type"] != test.argType {
			t.Errorf("%s argument metadata = %#v; want type %q", test.query, arguments[0], test.argType)
		}
	}
}

func TestBoltCypher25DatePatternParsingAndCatalog(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()
	driver := newDriver(t, uri)
	defer driver.Close()

	rows := runQuery(t, driver, `CYPHER 25 RETURN toString(date('11/18/1986', 'MM/dd/yyyy')) AS parsed`, nil)
	if len(rows) != 1 || col(t, rows[0], "parsed") != "1986-11-18" {
		t.Fatalf("Cypher 25 date pattern over Bolt = %#v", rows)
	}
	rows = runQuery(t, driver, `CYPHER 25 RETURN format(date('2024-10-15'), 'Q|QQQ|QQQQ|QQQQQ') AS formattedQuarter`, nil)
	if len(rows) != 1 || col(t, rows[0], "formattedQuarter") != "4|Q4|4th quarter|4" {
		t.Fatalf("Cypher 25 quarter patterns over Bolt = %#v", rows)
	}
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "neo4j"})
	defer session.Close()
	for _, query := range []string{
		`CYPHER 25 RETURN date('2024 Q3', 'yyyy QQQ')`,
		`CYPHER 25 RETURN datetime('2024 Q2 12:34Z', 'yyyy QQQ HH:mmX')`,
		`CYPHER 25 RETURN localdatetime('2024 1 03:04', 'yyyy q HH:mm')`,
	} {
		result, err := session.Run(query, nil)
		if err == nil {
			_, err = result.Consume()
		}
		neoErr, ok := err.(*neo4j.Neo4jError)
		if !ok || neoErr.Code != "Neo.ClientError.Statement.SyntaxError" || neoErr.GqlStatus != "22007" {
			t.Errorf("constructor quarter pattern %q error = %v; want SyntaxError with GQL status 22007", query, err)
		}
	}
	rows = runQuery(t, driver, `CYPHER 25 SHOW FUNCTIONS YIELD name, signature WHERE name = 'date' RETURN signature`, nil)
	wantSignature := "date(input = DEFAULT_TEMPORAL_ARGUMENT :: ANY, pattern = DEFAULT_TEMPORAL_ARGUMENT :: STRING) :: DATE"
	if len(rows) != 1 || col(t, rows[0], "signature") != wantSignature {
		t.Fatalf("Cypher 25 date catalog over Bolt = %#v; want %q", rows, wantSignature)
	}
	rows = runQuery(t, driver, `CYPHER 5 SHOW FUNCTIONS YIELD name, signature WHERE name = 'date' RETURN signature`, nil)
	if len(rows) != 1 || col(t, rows[0], "signature") != "date(input = DEFAULT_TEMPORAL_ARGUMENT :: ANY) :: DATE" {
		t.Fatalf("Cypher 5 date catalog over Bolt = %#v", rows)
	}
	result, err := session.Run(`CYPHER 5 RETURN date('2024-02-29', 'yyyy-MM-dd')`, nil)
	if err == nil {
		_, err = result.Consume()
	}
	if err == nil {
		t.Fatal("date(input, pattern) was accepted over Bolt in Cypher 5")
	}
}

func TestBoltCypher25LocalTimeLocalizedZoneNames(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()
	driver := newDriver(t, uri)
	defer driver.Close()

	rows := runQuery(t, driver, `CYPHER 25 RETURN
		toString(localtime('12:34:56 PST', 'HH:mm:ss z')) AS standard,
		toString(localtime('12:34:56 PDT', 'HH:mm:ss z')) AS daylight,
		toString(localtime('12:34:56 Pacific Time', 'HH:mm:ss vvvv')) AS generic`, nil)
	if len(rows) != 1 || col(t, rows[0], "standard") != "12:34:56" ||
		col(t, rows[0], "daylight") != "12:34:56" || col(t, rows[0], "generic") != "12:34:56" {
		t.Fatalf("localtime localized zone names over Bolt = %#v", rows)
	}
	location, err := time.LoadLocation("America/Los_Angeles")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().In(location)
	expectedOffset := time.Date(now.Year(), now.Month(), now.Day(), 12, 0, 0, 0, location).Format("-07:00")
	rows = runQuery(t, driver, `CYPHER 25 RETURN
		toString(time({hour: 12, timezone: 'America/Los_Angeles'})) AS componentTime,
		toString(time('12:34:56 Pacific Time', 'HH:mm:ss vvvv')) AS genericPatternTime,
		toString(time('12:34:56 PST', 'HH:mm:ss z')) AS specificPatternTime`, nil)
	if len(rows) != 1 || col(t, rows[0], "componentTime") != "12:00:00"+expectedOffset ||
		col(t, rows[0], "genericPatternTime") != "12:34:56Z" ||
		col(t, rows[0], "specificPatternTime") != "12:34:56Z" {
		t.Fatalf("zoned time timezone names over Bolt = %#v; component offset %s, named-pattern values 12:34:56Z", rows, expectedOffset)
	}
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "neo4j"})
	defer session.Close()
	result, err := session.Run(`CYPHER 25 RETURN localtime('12:34:56 Not A Zone', 'HH:mm:ss zzzz')`, nil)
	if err == nil {
		_, err = result.Consume()
	}
	if err == nil {
		t.Fatal("localtime accepted an unknown localized timezone name over Bolt")
	}
}
