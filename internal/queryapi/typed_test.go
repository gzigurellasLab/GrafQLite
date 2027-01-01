package queryapi

import (
	"strings"
	"testing"
)

const typedJSON = "application/vnd.neo4j.query"

// The answers are those of Neo4j 2026.11.
func TestTypedValues(t *testing.T) {
	api := newTestAPI(t)
	api.query(statement("CREATE (:A {id: 1})-[:R {w: 1.5}]->(:A:B)"))
	first := `{"$type":"Node","_value":{"_element_id":"id 0","_labels":["A"],"_properties":{"id":{"$type":"Integer","_value":"1"}}}}`
	second := `{"$type":"Node","_value":{"_element_id":"id 1","_labels":["A","B"],"_properties":{}}}`
	between := `{"$type":"Relationship","_value":{"_element_id":"id 0","_start_node_element_id":"id 0","_end_node_element_id":"id 1","_type":"R","_properties":{"w":{"$type":"Float","_value":"1.5"}}}}`
	for query, want := range map[string]string{
		"1":                                  `{"$type":"Integer","_value":"1"}`,
		"1e7":                                `{"$type":"Float","_value":"1.0E7"}`,
		"1.0/0":                              `{"$type":"Float","_value":"Infinity"}`,
		"null":                               `{"$type":"Null","_value":null}`,
		"true":                               `{"$type":"Boolean","_value":true}`,
		"'a'":                                `{"$type":"String","_value":"a"}`,
		"{a: [1]}":                           `{"$type":"Map","_value":{"a":{"$type":"List","_value":[{"$type":"Integer","_value":"1"}]}}}`,
		"date('2015-01-01')":                 `{"$type":"Date","_value":"2015-01-01"}`,
		"time('12:50+01:00')":                `{"$type":"Time","_value":"12:50:00+01:00"}`,
		"localtime('12:50')":                 `{"$type":"LocalTime","_value":"12:50:00"}`,
		"localdatetime('2015-07-04T19:32')":  `{"$type":"LocalDateTime","_value":"2015-07-04T19:32:00"}`,
		"datetime('2015-07-04T19:32+01:00')": `{"$type":"OffsetDateTime","_value":"2015-07-04T19:32:00+01:00"}`,
		"datetime('2015-11-21T21:40:32.142[Antarctica/Troll]')": `{"$type":"ZonedDateTime","_value":"2015-11-21T21:40:32.142Z[Antarctica/Troll]"}`,
		"duration('P14DT16H12M')":                               `{"$type":"Duration","_value":"P14DT16H12M"}`,
		"point({x: 1.2, y: 3.4})":                               `{"$type":"Point","_value":"SRID=7203;POINT (1.2 3.4)"}`,
		"COLLECT { MATCH p = (:B)<--() RETURN p }":              `{"$type":"List","_value":[{"$type":"Path","_value":[` + second + "," + between + "," + first + `]}]}`,
	} {
		got := api.query(statement("RETURN "+query+" AS x"), "Accept: "+typedJSON)
		api.want(query, got, 202, `{"data":{"fields":["x"],"values":[[`+want+`]]},"queryType":"r","bookmarks":["B"]}`)
		if kind := got.header.Get("Content-Type"); kind != typedJSON {
			t.Errorf("type %q", kind)
		}
	}
	id := "'550e8400-e29b-41d4-a716-446655440000'"
	for _, test := range []struct{ version, query, want string }{
		{"", "RETURN 1 AS a, vector([1], 1, INT64) AS b", `"a","b"],"values":[[{"$type":"Integer","_value":"1"}]]},"errors":[{"code":"Neo.ClientError.Request.Invalid","message":"Type VECTOR is not supported."}]}`},
		{".v1.0", "RETURN [1, uuid(" + id + ")] AS a", `"a"],"values":[[]]},"errors":[{"code":"Neo.ClientError.Request.Invalid","message":"Type UUID is not supported."}]}`},
		{".v1.1", "RETURN uuid(" + id + ") AS a, vector([1], 1, INT64) AS b", `"a","b"],"values":[[{"$type":"Unsupported","_value":"Type \"UUID\" is not supported in the current MimeType."},` +
			`{"$type":"Vector","_value":{"coordinatesType":"INT64","coordinates":["1"]}}]]},"queryType":"r","bookmarks":["B"]}`},
		{".v1.2", "RETURN uuid(" + id + ") AS a, vector([1.5], 1, FLOAT32) AS b", `"a","b"],"values":[[{"$type":"UUID","_value":"550e8400-e29b-41d4-a716-446655440000"},` +
			`{"$type":"Vector","_value":{"coordinatesType":"FLOAT32","coordinates":["1.5"]}}]]},"queryType":"r","bookmarks":["B"]}`},
	} {
		got := api.query(statement("CYPHER 25 "+test.query), "Accept: "+typedJSON+test.version)
		api.want(test.version, got, 202, `{"data":{"fields":[`+test.want)
	}
}

func TestTypedParameters(t *testing.T) {
	api := newTestAPI(t)
	ask := func(parameter string) answer {
		return api.query(`{"statement":"RETURN $p AS x","parameters":{"p":`+parameter+`}}`, "Accept: "+typedJSON+".v1.2", "Content-Type: "+typedJSON+".v1.2")
	}
	value := func(kind, text string) string { return `{"$type":"` + kind + `","_value":` + text + `}` }
	for _, test := range []struct{ kind, sent, want string }{
		{"Map", `{"a":{"$type":"Integer","_value":"1"}}`, `{"a":{"$type":"Integer","_value":"1"}}`},
		{"List", `[{"$type":"Null","_value":null}]`, `[{"$type":"Null","_value":null}]`},
		{"Boolean", `"TRUE"`, `true`}, {"String", `5`, `"5"`}, {"Integer", `-5`, `"-5"`}, {"Float", `1.5`, `"1.5"`}, {"Float", `"1"`, `"1.0"`},
		{"Float", `"-NaN"`, `"NaN"`}, {"Float", `"-Infinity"`, `"-Infinity"`}, {"Base64", `"A2+/"`, `"A2+/"`},
		{"Date", `"+12015-01-01"`, `"+12015-01-01"`}, {"Time", `"12:50Z"`, `"12:50:00Z"`}, {"LocalTime", `"12:50"`, `"12:50:00"`},
		{"LocalDateTime", `"2015-07-04T19:32"`, `"2015-07-04T19:32:00"`}, {"OffsetDateTime", `"2015-07-04T19:32-01:00"`, `"2015-07-04T19:32:00-01:00"`},
		{"ZonedDateTime", `"2015-11-21T21:40Z[Europe/Rome]"`, `"2015-11-21T22:40:00+01:00[Europe/Rome]"`},
		{"Duration", `"P1Y2M3W4DT5H6M7.8S"`, `"P1Y2M25DT5H6M7.8S"`}, {"Duration", `"P0.5Y"`, `"P6M"`},
		{"Point", `"SRID=4326;POINT(1 2)"`, `"SRID=4326;POINT (1.0 2.0)"`}, {"Point", `"SRID=9157;POINT Z (1 2e1 -3)"`, `"SRID=9157;POINT Z (1.0 20.0 -3.0)"`},
		{"Vector", `{"coordinatesType":"FLOAT32","coordinates":[1,"2.5"]}`, `{"coordinatesType":"FLOAT32","coordinates":["1.0","2.5"]}`},
		{"UUID", `"550e8400-e29b-41d4-a716-446655440000"`, `"550e8400-e29b-41d4-a716-446655440000"`},
	} {
		api.want(test.kind+test.sent, ask(value(test.kind, test.sent)), 202,
			`{"data":{"fields":["x"],"values":[[`+value(test.kind, test.want)+`]]},"queryType":"r","bookmarks":["B"]}`)
	}
	for _, sent := range []string{
		`{"$type":"Null"}`, `null`,
	} {
		if got := ask(sent); !strings.Contains(got.body, `[[{"$type":"Null","_value":null}]]`) {
			t.Errorf("%s: %s", sent, got.body)
		}
	}
	for _, test := range []struct{ kind, sent string }{
		{"Map", `{"a":1}`}, {"Map", `{"a":null}`}, {"List", `[1]`}, {"List", `[null]`}, {"List", `{}`}, {"Boolean", `"yes"`}, {"String", `null`}, {"String", `[]`},
		{"Integer", `1.5`}, {"Integer", `"1.5"`}, {"Integer", `"99999999999999999999"`}, {"Integer", `true`}, {"Float", `"x"`}, {"Base64", `"!!"`}, {"Null", `5`},
		{"Date", `"20150101"`}, {"Date", `"2015-1-1"`}, {"Date", `"2015-02-30"`}, {"Time", `"12:50"`}, {"Time", `"12:50+01"`}, {"LocalTime", `"12:50Z"`},
		{"LocalDateTime", `"2015-07-04"`}, {"OffsetDateTime", `"2015-11-21T21:40"`}, {"OffsetDateTime", `"2015-11-21T21:40Z[Europe/Rome]"`},
		{"ZonedDateTime", `"2015-11-21T21:40+01:00"`}, {"ZonedDateTime", `"2015-11-21T21:40[Europe/Rome]"`}, {"ZonedDateTime", `"2015-11-21T21:40Z[Europe/Nope]"`},
		{"Duration", `"x"`}, {"Point", `"POINT (1 2)"`}, {"Point", `"SRID=7203;POINT (1)"`}, {"UUID", `"nope"`}, {"Vector", `[1]`},
		{"Vector", `{"coordinatesType":"INT8","coordinates":["1000"]}`},
	} {
		api.want(test.kind+test.sent, ask(value(test.kind, test.sent)), 400, errorBody(invalid, "Bad Request"))
	}
	for sent, message := range map[string]string{
		`{}`: "Type null is not supported.", value("Node", `{}`): "Type Node is not supported.", value("integer", `"1"`): "Type integer is not supported.",
		value("Vector", `{"coordinatesType":"INTEGER8","coordinates":["1"]}`): "Type INTEGER8 is not supported.", value("Vector", `{"coordinates":["1"]}`): "Type null is not supported.",
	} {
		api.want(sent, ask(sent), 400, errorBody(invalid, message))
	}
	for _, sent := range []string{`1`, `{"$type":"Integer"}`, `{"$type":"Integer","_value":"1","z":1}`} {
		api.want(sent, ask(sent), 400, errorBody(invalid, "Bad Request"))
	}
	for _, sent := range []string{value("Point", `"SRID=1;POINT (1 2)"`), value("Point", `"SRID=4326;POINT (1 200)"`)} {
		if got := ask(sent); got.status != 400 {
			t.Errorf("%s: %d %s", sent, got.status, got.body)
		}
	}
	for coordinates, message := range map[string]string{
		`[]`:      "22NBE: Invalid vector dimensions. The number of vector dimensions must be between 1 and 4096, but is 0.",
		`["NaN"]`: "22NBG: Invalid vector coordinates. The vector coordinates must be finite, but are [NaN].",
	} {
		api.want(coordinates, ask(value("Vector", `{"coordinatesType":"FLOAT64","coordinates":`+coordinates+`}`)), 400, errorBody("Neo.ClientError.Statement.ArgumentError", message))
	}
	// A version knows only the types of its time.
	got := api.query(`{"statement":"RETURN $p","parameters":{"p":`+value("UUID", `"550e8400-e29b-41d4-a716-446655440000"`)+`}}`, "Content-Type: "+typedJSON)
	api.want("old version", got, 400, errorBody(invalid, "Type UUID is not supported."))
	if got := api.query(statement("RETURN 1"), "Content-Type: "+typedJSON+".v1.3"); got.status != 415 {
		t.Errorf("unknown version: %d", got.status)
	}
}
