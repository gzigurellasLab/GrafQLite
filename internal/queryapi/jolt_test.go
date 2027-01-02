package queryapi

import (
	"strings"
	"testing"
)

const joltType = "application/vnd.neo4j.jolt"

// The answers are those of Neo4j 2026.11.
func TestJolt(t *testing.T) {
	api := newTestAPI(t)
	ask := func(form, body string) answer {
		t.Helper()
		got := api.older(olderPath+"/commit", body, "Accept: "+joltType+form)
		if got.status != 200 || got.header.Get("Content-Type") != joltType+form {
			t.Errorf("%s: %d %v", form, got.status, got.header)
		}
		return got
	}
	info := `{"info":{` + deprecated + `,"lastBookmarks":["B"]}}` + "\n"
	query := "RETURN null AS a, true AS b, 1 AS c, 3000000000 AS d, 1.5 AS e, 'x' AS f, date('2020-01-02') AS g, localtime('00:00') AS h, duration('PT0S') AS i, " +
		"point({x: 1, y: 2}) AS j, point({longitude: 1.5, latitude: 2, height: 3}) AS k, [1, null] AS l, {m: 2147483647, n: -2147483648} AS m"
	header := `{"header":{"fields":["a","b","c","d","e","f","g","h","i","j","k","l","m"]}}` + "\n"
	same := `{"T":"2020-01-02"},{"T":"00:00:00"},{"T":"PT0S"},{"@":"SRID=7203;POINT(1.0 2.0)"},{"@":"SRID=4979;POINT Z (1.5 2.0 3.0)"},`
	end := `{"summary":{}}` + "\n"
	api.want("sparse", ask("-v2", statements(query, "UNWIND [1, 2] AS x RETURN x")), 200,
		header+`{"data":[null,true,1,{"Z":"3000000000"},{"R":"1.5"},"x",`+same+`[1,null],{"{}":{"m":2147483647,"n":-2147483648}}]}`+"\n"+end+
			`{"header":{"fields":["x"]}}`+"\n"+`{"data":[1]}`+"\n"+`{"data":[2]}`+"\n"+end+info)
	api.want("strict", ask("-v2;strict=true", statements(query)), 200,
		header+`{"data":[null,{"?":"true"},{"Z":"1"},{"R":"3000000000"},{"R":"1.5"},{"U":"x"},`+same+`{"[]":[{"Z":"1"},null]},{"{}":{"m":{"Z":"2147483647"},"n":{"Z":"-2147483648"}}}]}`+"\n"+end+info)
	api.want("sequence", ask("-v2+json-seq", statements("RETURN 1 AS x")), 200,
		"\x1e"+`{"header":{"fields":["x"]}}`+"\n\x1e"+`{"data":[1]}`+"\n\x1e"+end+"\x1e"+info)

	api.older(olderPath+"/commit", statements("CREATE (:A {a: 1})-[:R {c: 2}]->(:A:B)"))
	for form, want := range map[string]string{
		"-v2": `{"data":[{"()":["id 1",["A","B"],{}]},{"->":["id 0","id 0","R","id 1",{"c":2}]},` +
			`{"..":[{"()":["id 1",["A","B"],{}]},{"<-":["id 0","id 1","R","id 0",{"c":2}]},{"()":["id 0",["A"],{"a":1}]}]}]}`,
		"-v2;strict=true": `{"data":[{"()":["id 1",["A","B"],{}]},{"->":["id 0","id 0","R","id 1",{"c":{"Z":"2"}}]},` +
			`{"..":[{"()":["id 1",["A","B"],{}]},{"<-":["id 0","id 1","R","id 0",{"c":{"Z":"2"}}]},{"()":["id 0",["A"],{"a":{"Z":"1"}}]}]}]}`,
		"-v1": `{"data":[{"()":[1,["A","B"],{}]},{"->":[0,0,"R",1,{"c":2}]},{"..":[{"()":[1,["A","B"],{}]},{"<-":[0,1,"R",0,{"c":2}]},{"()":[0,["A"],{"a":1}]}]}]}`,
	} {
		if got := ask(form, statements("MATCH p = (n:B)<-[r]-() RETURN n, r, p")).body; !strings.Contains(got, want+"\n") {
			t.Errorf("%s: %s\nwant %s", form, got, want)
		}
	}
	api.want("error", ask("-v2", statements("RETURN 1/0 AS x", "RETURN 1")), 200, `{"header":{"fields":["x"]}}`+"\n"+
		`{"error":{"errors":[`+olderError("Neo.ClientError.Statement.ArithmeticError", "/ by zero")+"]}}\n"+`{"info":{`+deprecated+"}}\n")
	counted := ask("-v2;strict=true", `{"statements":[{"statement":"EXPLAIN CREATE (:A)","includeStats":true}]}`).body
	if !strings.Contains(counted, `{"summary":{"stats":{"contains_updates":false,"nodes_created":0,`) || !strings.Contains(counted, `"plan":{"root":{"operatorType":{"U":"ProduceResults@neo4j"},`) {
		t.Errorf("summary: %s", counted)
	}
	for _, form := range []string{"", "-v1"} {
		if got := ask(form, "").body; strings.Count(got, "Neo.ClientNotification.Request.DeprecatedFormat") != 1 {
			t.Errorf("deprecated %q: %s", form, got)
		}
	}
	got := api.older(olderPath, "", "Accept: "+joltType+"-v2")
	api.want("transaction", got, 201, `{"info":{`+deprecated+`,"commit":"/db/neo4j/tx/N/commit","transaction":{"expires":"E"}}}`+"\n")
	if got := api.older(olderPath, "", "Accept: "+joltType+"-v3"); got.status != 406 {
		t.Errorf("unknown version: %d", got.status)
	}
}
