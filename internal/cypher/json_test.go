package cypher

import (
	"encoding/json"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func TestResultAsJSON(t *testing.T) {
	g := graph.New()
	run(t, g, `CREATE (:A {d: date('2020-01-02'), f: 1.0})-[:R {n: 0.0/0.0}]->(:B {p: point({x: 1, y: 2})})`)
	for query, want := range map[string]string{
		`RETURN 1 AS x`:                                    `[[1]]`,
		`RETURN 1.0 AS x`:                                  `[[1.0]]`,
		`RETURN [0.5, -2.0, 1e300, 1e-7] AS x`:             `[[[0.5,-2.0,1e+300,1e-7]]]`,
		`RETURN 9007199254740993 AS x`:                     `[[9007199254740993]]`,
		`RETURN [0.0/0.0, 1.0/0.0, -1.0/0.0] AS x`:         `[[["NaN","Infinity","-Infinity"]]]`,
		`RETURN {a: null, b: [true, 'x']} AS x`:            `[[{"a":null,"b":[true,"x"]}]]`,
		`RETURN {a: duration('P1DT2S')} AS x`:              `[[{"a":"P1DT2S"}]]`,
		`RETURN datetime('2020-01-01T10:00[Europe/Rome]')`: `[["2020-01-01T10:00:00+01:00[Europe/Rome]"]]`,
		`CYPHER 25 RETURN vector([1, 2.5], 2, FLOAT32)`:    `[[{"coordinates":[1.0,2.5],"type":"FLOAT32"}]]`,
		`MATCH (n:A) RETURN n`:                             `[[{"id":0,"labels":["A"],"properties":{"d":"2020-01-02","f":1.0}}]]`,
		`MATCH (n:A) RETURN properties(n) AS x`:            `[[{"d":"2020-01-02","f":1.0}]]`,
		`MATCH ()-[r]->() RETURN [r] AS x`:                 `[[[{"end":1,"id":0,"properties":{"n":"NaN"},"start":0,"type":"R"}]]]`,
		`MATCH p = (:A)-->() RETURN p`:                     `[[[{"id":0,"labels":["A"],"properties":{"d":"2020-01-02","f":1.0}},{"end":1,"id":0,"properties":{"n":"NaN"},"start":0,"type":"R"},{"id":1,"labels":["B"],"properties":{"p":"point({x: 1.0, y: 2.0, crs: 'cartesian'})"}}]]]`,
		`CREATE (n:C) DELETE n`:                            `[]`,
		`MATCH (n:Nothing) RETURN n`:                       `[]`,
	} {
		result := run(t, g, query)
		got, err := json.Marshal(result.JSONRows())
		if err != nil || string(got) != want {
			t.Errorf("%s\n got %s %v\nwant %s", query, got, err, want)
		}
		if columns, _ := json.Marshal(result.JSONColumns()); string(columns) == "null" {
			t.Errorf("%s: no columns", query)
		}
	}
	bytes, err := json.Marshal(runP(t, g, `RETURN $b AS b`, Params{"b": []byte("abc")}).JSONRows())
	if err != nil || string(bytes) != `[["YWJj"]]` {
		t.Errorf("bytes: %s %v", bytes, err)
	}
}

func TestParamsFromJSON(t *testing.T) {
	params, err := ParamsFromJSON([]byte(`{"i": 1, "big": 9007199254740993, "f": 1.0, "e": 1e3, "l": [1, {"x": 2.5}], "n": null, "s": "1"}`))
	if err != nil {
		t.Fatal(err)
	}
	got := runP(t, graph.New(), `RETURN [valueType($i), valueType($f), valueType($e), valueType($l[0]), valueType($l[1].x), valueType($n), valueType($s)] AS types, $big AS big`, params).Rows[0]
	want := `[["INTEGER NOT NULL","FLOAT NOT NULL","FLOAT NOT NULL","INTEGER NOT NULL","FLOAT NOT NULL","NULL","STRING NOT NULL"],9007199254740993]`
	if text, _ := json.Marshal(got); string(text) != want {
		t.Errorf("got %s", text)
	}
	for _, text := range []string{`[1]`, `{"a": 1} {"b": 2}`, `{"a": 1e999}`, `{"a": 99999999999999999999}`, `{`, ``} {
		if params, err := ParamsFromJSON([]byte(text)); err == nil {
			t.Errorf("%s: %v", text, params)
		}
	}
}
