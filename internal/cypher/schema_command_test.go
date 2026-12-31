package cypher

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

func TestIndexCommandsAreParsed(t *testing.T) {
	range1 := SchemaCommand{Kind: "RANGE", Name: "i", Named: true, Tokens: []string{"A"}, Properties: []string{"a"}}
	with := func(change func(*SchemaCommand)) SchemaCommand { c := range1; change(&c); return c }
	for source, want := range map[string]SchemaCommand{
		"CREATE INDEX i FOR (n:A) ON (n.a)":               range1,
		"CREATE INDEX i FOR (n:A) ON n.a":                 range1,
		"CREATE INDEX i FOR(n:A)ON(n.a);":                 range1,
		"create range index i for (n:A) on (n.a)":         range1,
		"USE neo4j CREATE INDEX i FOR (n:A) ON (n.a)":     range1,
		"CYPHER 25 CREATE INDEX i FOR (n:A) ON (n.a)":     range1,
		"CREATE /* c */ INDEX i FOR (n:A) ON (n.a) // c":  range1,
		"CREATE INDEX i IF NOT EXISTS FOR (n:A) ON (n.a)": with(func(c *SchemaCommand) { c.Conditional = true }),
		"CREATE INDEX FOR (n:A) ON (n.a)":                 with(func(c *SchemaCommand) { c.Name, c.Named = "", false }),
		"CREATE INDEX for FOR (n:A) ON (n.a)":             with(func(c *SchemaCommand) { c.Name = "for" }),
		"CREATE INDEX if IF NOT EXISTS FOR (n:A) ON (n.a)": with(func(c *SchemaCommand) {
			c.Name, c.Conditional = "if", true
		}),
		"CREATE INDEX `a``b` FOR (n:`x``y`) ON (n.`p q`)": with(func(c *SchemaCommand) {
			c.Name, c.Tokens, c.Properties = "a`b", []string{"x`y"}, []string{"p q"}
		}),
		"CREATE INDEX $name FOR (n:A) ON (n.a)": with(func(c *SchemaCommand) {
			c.Name, c.Named, c.NameParameter = "", false, "name"
		}),
		"CREATE INDEX i FOR (n:A) ON (n.a, n.b)": with(func(c *SchemaCommand) { c.Properties = []string{"a", "b"} }),
		"CREATE INDEX i FOR ()-[r:A]-() ON (r.a)": with(func(c *SchemaCommand) {
			c.Relationship = true
		}),
		"CREATE INDEX i FOR ()-[r:A]->() ON (r.a)": with(func(c *SchemaCommand) { c.Relationship = true }),
		"CREATE INDEX i FOR ()<-[r:A]-() ON (r.a)": with(func(c *SchemaCommand) { c.Relationship = true }),
		"CREATE TEXT INDEX i FOR (n:A) ON (n.a)":   with(func(c *SchemaCommand) { c.Kind = "TEXT" }),
		"CREATE POINT INDEX i FOR (n:A) ON n.a":    with(func(c *SchemaCommand) { c.Kind = "POINT" }),
		"CREATE LOOKUP INDEX i FOR (n) ON EACH LABELS(n)": {
			Kind: "LOOKUP", Name: "i", Named: true,
		},
		"CREATE LOOKUP INDEX i FOR ()-[r]-() ON type(r)": {
			Kind: "LOOKUP", Name: "i", Named: true, Relationship: true,
		},
		"CREATE FULLTEXT INDEX i FOR (n:A|B) ON EACH [n.a, n.b]": {
			Kind: "FULLTEXT", Name: "i", Named: true, Tokens: []string{"A", "B"}, Properties: []string{"a", "b"},
		},
		"CREATE VECTOR INDEX i FOR (n:A) ON (n.a)": with(func(c *SchemaCommand) { c.Kind = "VECTOR" }),
		"CREATE INDEX i FOR (n:A) ON (n.a) OPTIONS $o": with(func(c *SchemaCommand) {
			c.Options = ParamExpr{Name: "o"}
		}),
		"CREATE INDEX i FOR (n:A) ON (n.a) OPTIONS {}": with(func(c *SchemaCommand) { c.Options = MapExpr{} }),
		"DROP INDEX i":           {Drop: true, Name: "i", Named: true},
		"DROP INDEX i IF EXISTS": {Drop: true, Name: "i", Named: true, Conditional: true},
		"DROP INDEX $name":       {Drop: true, NameParameter: "name"},
		"DROP TEXT INDEX i":      {Drop: true, Kind: "TEXT", Name: "i", Named: true},
	} {
		query, err := Parse(source)
		if err != nil {
			t.Errorf("%s: %v", source, err)
			continue
		}
		if got := query.SchemaCommand(); got == nil || !reflect.DeepEqual(*got, want) {
			t.Errorf("%s:\n got %+v\nwant %+v", source, got, want)
		}
	}
	// Without a name of an index, INDEX is the name of a path.
	if query := mustParse(t, "CREATE INDEX = (n)"); query.SchemaCommand() != nil {
		t.Error("a path with the name INDEX was parsed as a schema command")
	}
}

func TestIndexCommandErrors(t *testing.T) {
	const options = "Failed to create range node property index: Invalid option provided, valid options are `indexProvider` and `indexConfig`."
	for _, test := range []struct{ source, cypher5, cypher25 string }{
		{"CREATE INDEX i FOR (n:A) ON n.a, n.b", "Invalid input ',': expected 'OPTIONS' or <EOF>", ""},
		{"CREATE INDEX i FOR (n:A) ON (m.a)", "Variable `m` not defined", ""},
		{"CREATE INDEX i FOR (n:A|B) ON (n.a)", "Invalid input '|': expected ')'", ""},
		{"CREATE INDEX i FOR (n:A:B) ON (n.a)", "Invalid input ':': expected ')'", ""},
		{"CREATE INDEX i FOR (n) ON (n.a)", "Invalid input ')': expected ':'", ""},
		{"CREATE INDEX i FOR (:A) ON (n.a)", "Invalid input ':': expected a variable name or ')'", ""},
		{"CREATE INDEX i FOR (n IS A) ON (n.a)", "Invalid input 'IS': expected ':'", ""},
		{"CREATE INDEX i FOR (n:A {a: 1}) ON (n.a)", "Invalid input '{': expected ')'", ""},
		{"CREATE INDEX i FOR ()-[r:A|B]-() ON (r.a)", "Invalid input '|': expected ']'", ""},
		{"CREATE INDEX i FOR ()-[r:A]-(b) ON (r.a)", "Invalid input 'b': expected ')'", ""},
		{"CREATE INDEX i FOR ()--() ON (r.a)", "Invalid input '-': expected '['", ""},
		{"CREATE INDEX i FOR (n:A) ON (n.a.b)", "Invalid input '.': expected ')' or ','", ""},
		{"CREATE INDEX i FOR (n:A) ON (n[a])", "Invalid input '[': expected '.'", ""},
		{"CREATE INDEX i FOR (n:A) ON (n.a", "Invalid input '': expected ')' or ','", ""},
		{"CREATE INDEX i", "Invalid input '': expected 'IF NOT EXISTS' or 'FOR'", ""},
		{"CREATE INDEX i IF EXISTS FOR (n:A) ON (n.a)", "Invalid input 'EXISTS': expected 'NOT EXISTS'", ""},
		{"CREATE INDEX i.x FOR (n:A) ON (n.a)", "Invalid input '.': expected 'IF NOT EXISTS' or 'FOR'", ""},
		{"CREATE INDEX i FOR (n:A) ON (n.a) RETURN 1", "Invalid input 'RETURN': expected 'OPTIONS' or <EOF>", ""},
		{"CREATE INDEX i FOR (n:A) ON (n.a) OPTIONS {} OPTIONS {}", "Invalid input 'OPTIONS': expected <EOF>", ""},
		{"CREATE INDEX i FOR (n:A) ON (n.a) OPTIONS 1", "Invalid input '1': expected a parameter or '{'", ""},
		{"CREATE INDEX i FOR (n:A) ON (n.a) OPTIONS {1: 1}", "Invalid input '1': expected an identifier or '}'", ""},
		{"CREATE INDEX i FOR (n:A) ON (n.a) OPTIONS {'a': 1}", options, "Invalid input 'a' for 'OPTIONS'. Expected 'indexConfig'."},
		{"CREATE INDEX i FOR (n:A) ON (n.a) OPTIONS {nope: 1}", options, "Invalid input 'nope' for 'OPTIONS'. Expected 'indexConfig'."},
		{"CREATE INDEX i FOR (n:A) ON (n.a) OPTIONS {indexProvider: 1}", "-", "Invalid input 'indexProvider' for 'OPTIONS'. Expected 'indexConfig'."},
		{"CREATE BTREE INDEX i FOR (n:A) ON (n.a)", "Invalid index type b-tree, use range, point or text index instead.", "Invalid input 'INDEX': expected a graph pattern"},
		{"CREATE INDEX ON :A(a)", "Invalid create index syntax, use `CREATE INDEX FOR ...` instead.", "Invalid input ':': expected 'IF NOT EXISTS' or 'FOR'"},
		{"CREATE OR REPLACE INDEX i FOR (n:A) ON (n.a)", "Failed to create index: `OR REPLACE` cannot be used together with this command.", ""},
		{"CREATE TEXT INDEX i FOR (n:A) ON (n.a, n.b)", "Only single property text indexes are supported", ""},
		{"CREATE LOOKUP INDEX i FOR (n) ON labels(n)", "Invalid input 'labels': expected 'EACH'", ""},
		{"CREATE LOOKUP INDEX i FOR (n) ON EACH type(n)", "Failed to create node lookup index: Function 'type' is not allowed, valid function is 'labels'.", ""},
		{"CREATE LOOKUP INDEX i FOR (n) ON EACH labels(m)", "Variable `m` not defined", ""},
		{"CREATE FULLTEXT INDEX i FOR (n:A|:B) ON EACH [n.a]", "Invalid input ':': expected an identifier", ""},
		{"CREATE FULLTEXT INDEX i FOR (n:A&B) ON EACH [n.a]", "Invalid input '&': expected ')' or '|'", ""},
		{"CREATE FULLTEXT INDEX i FOR (n:A) ON EACH [n.a n.b]", "Invalid input 'n': expected ',' or ']'", ""},
		{"CREATE VECTOR INDEX i FOR (n:A|B) ON (n.a)", "-", ""},
		{"CREATE VECTOR INDEX i FOR (n:A) ON (n.a) WITH [n.b]", "-", ""},
		{"CREATE VECTOR INDEX i FOR (n:A) ON (n.a) WITH [m.b]", "Variable `m` not defined", ""},
		{"CREATE INDEX i FOR (n:A) ON (n.a) OPTIONS {indexConfig: {a: n}}", "Variable `n` not defined", ""},
		{"CREATE INDEX i FOR (n:A) ON ()", "Invalid input ')': expected an identifier", "Invalid input ')': expected a variable name"},
		{"DROP BTREE INDEX i", "'INDEX', 'ROLE', 'SERVER' or 'USER'", "'INDEX', 'ROLE', 'AUTH RULE', 'SECRET', 'SERVER' or 'USER'"},
		{"DROP INDEX i j", "Invalid input 'j': expected 'IF EXISTS' or <EOF>", ""},
		{"DROP INDEX i IF NOT EXISTS", "Invalid input 'NOT': expected 'EXISTS'", ""},
		{"DROP INDEX ON :A(a)", "Indexes cannot be dropped by schema, please drop by name instead: DROP INDEX index_name.", "Invalid input ':': expected 'IF EXISTS' or <EOF>"},
	} {
		for version, want := range map[string]string{"5": test.cypher5, "25": test.cypher25} {
			if want == "" {
				want = test.cypher5
			}
			query, err := Parse("CYPHER " + version + " " + test.source)
			if err == nil {
				err = AnalyzeQuery(query)
			}
			if want == "-" {
				if err != nil {
					t.Errorf("%s: %s: %v", version, test.source, err)
				}
				continue
			}
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("%s: %s: got %v, want %s", version, test.source, err, want)
			} else if !errors.As(err, new(*SyntaxError)) {
				t.Errorf("%s: %s: %T is not a syntax error", version, test.source, err)
			}
		}
	}
}

func TestIndexCommandIsTheWholeQuery(t *testing.T) {
	const command = "CREATE INDEX i FOR (n:A) ON (n.a)"
	for _, source := range []string{
		"MATCH (n) " + command, "RETURN 1 UNION " + command, "CALL { " + command + " }", command + " UNION RETURN 1",
	} {
		if _, err := Parse(source); err == nil {
			t.Errorf("%s was accepted", source)
		}
	}
}

func TestExplainShowsIndexCommands(t *testing.T) {
	for source, want := range map[string]string{
		"EXPLAIN CREATE INDEX i FOR (n:A) ON (n.a)":                                                               "CreateIndex RANGE INDEX i FOR (:A) ON (a)",
		"EXPLAIN CREATE TEXT INDEX FOR ()-[r:`A B`]->() ON (r.a)":                                                 "CreateIndex TEXT INDEX FOR ()-[:`A B`]-() ON (a)",
		"EXPLAIN CREATE LOOKUP INDEX i FOR ()-[x]-() ON EACH type(x)":                                             "CreateIndex LOOKUP INDEX i FOR ()-[r]-() ON EACH type(r)",
		"EXPLAIN CREATE FULLTEXT INDEX i FOR (n:A|B) ON EACH [n.a, n.b]":                                          "CreateIndex FULLTEXT INDEX i FOR (:A|B) ON EACH [a, b]",
		"CYPHER 25 EXPLAIN CREATE VECTOR INDEX i FOR (n:A) ON n.a WITH [n.b]":                                     "CreateIndex VECTOR INDEX i FOR (:A) ON (a) WITH [b]",
		"EXPLAIN CREATE POINT INDEX i FOR (n:A) ON n.a OPTIONS {indexConfig: {`a.b`: [1.0, 2], c: 'x', d: true}}": "CreateIndex POINT INDEX i FOR (:A) ON (a) OPTIONS {indexConfig: {`a.b`: [1.0, 2], c: \"x\", d: true}}",
		"EXPLAIN DROP INDEX $name IF EXISTS":                                                                      "DropIndex INDEX $name IF EXISTS",
	} {
		plan := run(t, fixture(t), source).Plan
		if got := plan["operatorType"].(string) + " " + plan["args"].(map[string]any)["Details"].(string); got != want {
			t.Errorf("%s:\n got %s\nwant %s", source, got, want)
		}
	}
}
