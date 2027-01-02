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
	got, err := SchemaScript(script)
	want := []string{
		"CREATE INDEX people IF NOT EXISTS FOR (p:Person) ON (p.name)",
		"CREATE CONSTRAINT `a;b` FOR (p:Person) REQUIRE p.age IS :: INTEGER",
		"CYPHER 25 CREATE LOOKUP INDEX FOR (n) ON EACH labels(n)",
		"CYPHER 25 ALTER CURRENT GRAPH TYPE SET { (p:Person => {age :: INTEGER}) }",
		"CYPHER 5 CREATE TEXT INDEX t FOR (p:Person) ON (p.name) OPTIONS {}",
	}
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("got\n%s\n%v, want\n%s", strings.Join(got, "\n"), err, strings.Join(want, "\n"))
	}
	for script, want := range map[string]string{
		"MATCH (n) DELETE n": "MATCH (n) DELETE n: a schema can only",
		"DROP INDEX people":  "DROP INDEX people: a schema can only",
		"CYPHER 25 ALTER CURRENT GRAPH TYPE ADD { (:A => {x :: STRING}) }": "a schema can only",
		"CREATE INDEX FOR (p:Person) ON":                                   "Invalid input",
		"CREATE INDEX 'x":                                                  "CREATE INDEX 'x: ",
	} {
		if got, err := SchemaScript(script); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %q, %v, want %q", script, got, err, want)
		}
	}
}
