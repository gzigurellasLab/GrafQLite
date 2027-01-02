package cypher

import (
	"slices"
	"strings"
	"testing"
)

func TestSchemaScript(t *testing.T) {
	script := `// a comment; with a semicolon
CREATE INDEX people IF NOT EXISTS FOR (p:Person) ON (p.name);
CREATE CONSTRAINT ` + "`a;b`" + ` FOR (p:Person) REQUIRE p.age IS :: INTEGER; /* ; */
;
CYPHER 25 CREATE LOOKUP INDEX FOR (n) ON EACH labels(n);
ALTER CURRENT GRAPH TYPE SET { (p:Person => {age :: INTEGER}) };
CYPHER 5
CREATE TEXT INDEX t FOR (p:Person) ON (p.name) OPTIONS {}`
	drops, got, err := SchemaScript(script, false)
	want := []string{
		"CREATE INDEX people IF NOT EXISTS FOR (p:Person) ON (p.name)",
		"CREATE CONSTRAINT `a;b` FOR (p:Person) REQUIRE p.age IS :: INTEGER",
		"CYPHER 25 CREATE LOOKUP INDEX FOR (n) ON EACH labels(n)",
		"CYPHER 25 ALTER CURRENT GRAPH TYPE SET { (p:Person => {age :: INTEGER}) }",
		"CYPHER 5 CREATE TEXT INDEX t FOR (p:Person) ON (p.name) OPTIONS {}",
	}
	if err != nil || drops != nil || !slices.Equal(got, want) {
		t.Errorf("got\n%s\n%v, want\n%s", strings.Join(got, "\n"), err, strings.Join(want, "\n"))
	}
	for script, want := range map[string]string{
		"MATCH (n) DELETE n": "MATCH (n) DELETE n: a schema can only",
		"DROP INDEX people":  "DROP INDEX people: a schema can only",
		"CYPHER 25 ALTER CURRENT GRAPH TYPE ADD { (:A => {x :: STRING}) }": "a schema can only",
		"CREATE INDEX FOR (p:Person) ON":                                   "Invalid input",
		"CREATE INDEX 'x":                                                  "CREATE INDEX 'x: ",
	} {
		if _, got, err := SchemaScript(script, false); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %q, %v, want %q", script, got, err, want)
		}
	}
}

func TestSchemaScriptForChanges(t *testing.T) {
	drops, commands, err := SchemaScript(`CREATE INDEX a FOR (p:P) ON (p.a); DROP CONSTRAINT b;
CYPHER 25 ALTER CURRENT GRAPH TYPE ADD { (:A => {x :: STRING}) }; ALTER CURRENT GRAPH TYPE DROP { (:B => {x :: STRING}) }`, true)
	if want := []string{"DROP CONSTRAINT b", "CYPHER 25 ALTER CURRENT GRAPH TYPE DROP { (:B => {x :: STRING}) }"}; err != nil || !slices.Equal(drops, want) {
		t.Errorf("got %q, %v, want %q", drops, err, want)
	}
	if want := []string{"CREATE INDEX a FOR (p:P) ON (p.a)", "CYPHER 25 ALTER CURRENT GRAPH TYPE ADD { (:A => {x :: STRING}) }"}; !slices.Equal(commands, want) {
		t.Errorf("got %q, want %q", commands, want)
	}
	for _, script := range []string{"CYPHER 25 ALTER CURRENT GRAPH TYPE SET { (:A => {x :: STRING}) }", "MATCH (n) DELETE n"} {
		if _, _, err := SchemaScript(script, true); err == nil || !strings.Contains(err.Error(), "an incremental import can only") {
			t.Errorf("%s: got %v", script, err)
		}
	}
}
