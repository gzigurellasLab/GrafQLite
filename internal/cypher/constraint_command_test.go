package cypher

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

func TestParseConstraintCommands(t *testing.T) {
	unique := SchemaCommand{Constraint: true, Kind: "UNIQUE", Name: "c", Named: true, Variable: "n", Tokens: []string{"A"}, Properties: []string{"a"}}
	with := func(change func(*SchemaCommand)) SchemaCommand { c := unique; change(&c); return c }
	kind := func(kind string) SchemaCommand { return with(func(c *SchemaCommand) { c.Kind = kind }) }
	relationship := func(kind string) SchemaCommand {
		return with(func(c *SchemaCommand) { c.Kind, c.Relationship, c.Variable = kind, true, "r" })
	}
	typed := with(func(c *SchemaCommand) { c.Kind, c.PropertyType = "TYPED", "INTEGER" })
	for source, want := range map[string]SchemaCommand{
		"CREATE CONSTRAINT c FOR (n:A) REQUIRE n.a IS UNIQUE":                    unique,
		"CREATE CONSTRAINT c FOR (n:A) REQUIRE (n.a) IS NODE UNIQUE;":            unique,
		"create /* c */ constraint c for (n:A) require n.a is unique":            unique,
		"CREATE CONSTRAINT c FOR ()-[r:A]-() REQUIRE r.a IS UNIQUE":              relationship("UNIQUE"),
		"CREATE CONSTRAINT c FOR ()-[r:A]->() REQUIRE r.a IS REL UNIQUE":         relationship("UNIQUE"),
		"CREATE CONSTRAINT c FOR ()<-[r:A]-() REQUIRE r.a IS RELATIONSHIP KEY":   relationship("KEY"),
		"CREATE CONSTRAINT c FOR (n:A) REQUIRE n.a IS KEY":                       kind("KEY"),
		"CREATE CONSTRAINT c FOR (n:A) REQUIRE n.a IS NODE KEY":                  kind("KEY"),
		"CREATE CONSTRAINT c FOR (n:A) REQUIRE n.a IS NOT NULL":                  kind("NOT NULL"),
		"CREATE CONSTRAINT c FOR (n:A) REQUIRE n.a IS :: INTEGER":                typed,
		"CREATE CONSTRAINT c FOR (n:A) REQUIRE n.a IS TYPED INT":                 typed,
		"CREATE CONSTRAINT c FOR (n:A) REQUIRE n.a :: SIGNED INTEGER":            typed,
		"CREATE CONSTRAINT c FOR (n:A) REQUIRE (n.a, n.b) IS UNIQUE":             with(func(c *SchemaCommand) { c.Properties = []string{"a", "b"} }),
		"CREATE CONSTRAINT c IF NOT EXISTS FOR (n:A) REQUIRE n.a IS UNIQUE":      with(func(c *SchemaCommand) { c.Conditional = true }),
		"CREATE CONSTRAINT FOR (n:A) REQUIRE n.a IS UNIQUE":                      with(func(c *SchemaCommand) { c.Name, c.Named = "", false }),
		"CREATE CONSTRAINT `a``b` FOR (`x y`:`p.q`) REQUIRE `x y`.`,` IS UNIQUE": {Constraint: true, Kind: "UNIQUE", Name: "a`b", Named: true, Variable: "x y", Tokens: []string{"p.q"}, Properties: []string{","}},
		"CREATE CONSTRAINT $c FOR (n:A) REQUIRE n.a IS UNIQUE":                   with(func(c *SchemaCommand) { c.Name, c.Named, c.NameParameter = "", false, "c" }),
		"CREATE CONSTRAINT c FOR (n:A) REQUIRE n.a IS UNIQUE OPTIONS $o":         with(func(c *SchemaCommand) { c.Options = ParamExpr{Name: "o"} }),
		"DROP CONSTRAINT c":            {Drop: true, Constraint: true, Name: "c", Named: true},
		"DROP CONSTRAINT $c IF EXISTS": {Drop: true, Constraint: true, NameParameter: "c", Conditional: true},
	} {
		query, err := Parse(source)
		if err != nil {
			t.Errorf("%s: %v", source, err)
		} else if got := query.SchemaCommand(); got == nil || !reflect.DeepEqual(*got, want) {
			t.Errorf("%s:\n got %+v\nwant %+v", source, got, want)
		}
	}
	if query := mustParse(t, "CREATE CONSTRAINT = (n)"); query.SchemaCommand() != nil {
		t.Error("a path with the name CONSTRAINT was parsed as a schema command")
	}
}

func TestConstraintPropertyTypes(t *testing.T) {
	invalid := func(name string) string {
		return "Failed to create node property type constraint: Invalid property type `" + name + "`."
	}
	const (
		cypher25Only  = "expected 'ARRAY', 'LIST', 'ANY', 'BOOL', 'BOOLEAN',"
		notNullable   = " Lists cannot have nullable inner types."
		closedUnion   = "Closed Dynamic Union Types can not be appended with `NOT NULL`, specify `NOT NULL` on all inner types instead."
		allComponents = " Property type constraints for vectors need to define both coordinate type and dimension."
		dimensions    = " The dimension of property type constraints for vectors needs to be between 1 and 4096."
	)
	// A want without the name of a type is an error.
	for _, test := range []struct{ source, cypher5, cypher25 string }{
		{"integer", "INTEGER", ""},
		{"BOOL", "BOOLEAN", ""},
		{"VARCHAR", "STRING", ""},
		{"INTEGER64", cypher25Only, "INTEGER"},
		{"FLOAT64", cypher25Only, "FLOAT"},
		{"UUID", cypher25Only, "UUID"},
		{"Local  DateTime", "LOCAL DATETIME", ""},
		{"ZONED", "Invalid input '': expected 'DATETIME' or 'TIME'", ""},
		{"SIGNED INT", "Invalid input 'INT': expected 'INTEGER'", ""},
		{"TIME", "Invalid input '': expected 'WITH' or 'WITHOUT'", ""},
		{"TIME WITH", "Invalid input '': expected 'TIMEZONE' or 'TIME ZONE'", ""},
		{"TIME WITH TIMEZONE", "ZONED TIME", ""},
		{"TIMESTAMP WITHOUT TIME ZONE", "LOCAL DATETIME", ""},
		{"DATETIME", "Invalid input 'DATETIME': " + cypher25Only, "Invalid input 'DATETIME': expected 'ANY', 'ARRAY', 'BOOL',"},
		{"`INTEGER`", "Invalid input '`INTEGER`': expected", ""},
		{"INTEGER, STRING", "Invalid input ',': expected '!', 'ARRAY', 'LIST', 'NOT NULL', 'OPTIONS', '|' or <EOF>", ""},

		{"INTEGER | STRING", "STRING | INTEGER", ""},
		{"INTEGER | INT", "INTEGER", ""},
		{"INTEGER | NULL", "INTEGER", ""},
		{"ANY<INTEGER | STRING>", "STRING | INTEGER", ""},
		{"ANY VALUE<INTEGER>", "INTEGER", ""},
		{"INTEGER |", "Invalid input '|': expected '!',", ""},
		{"BOOL | UUID", "Invalid input '|': expected '!',", "BOOLEAN | UUID"},
		{"POINT | DURATION | ZONED DATETIME | LOCAL DATETIME | ZONED TIME | LOCAL TIME | DATE | FLOAT | INTEGER | STRING | BOOLEAN",
			"BOOLEAN | STRING | INTEGER | FLOAT | DATE | LOCAL TIME | ZONED TIME | LOCAL DATETIME | ZONED DATETIME | DURATION | POINT", ""},
		{"INTEGER | MAP", invalid("INTEGER | MAP"), ""},
		{"INTEGER NOT NULL | STRING", invalid("STRING | INTEGER NOT NULL"), ""},
		{"ANY<INTEGER | STRING> NOT NULL", closedUnion, ""},

		{"INTEGER NOT NULL", invalid("INTEGER NOT NULL"), ""},
		{"INTEGER!", invalid("INTEGER NOT NULL"), ""},
		{"ANY", invalid("ANY"), ""},
		{"VERTEX", invalid("NODE"), ""},
		{"ANY EDGE", invalid("RELATIONSHIP"), ""},
		{"PATHS", invalid("PATH"), ""},
		{"ANY PROPERTY VALUE", invalid("PROPERTY VALUE"), ""},

		{"LIST<INTEGER!>", "LIST<INTEGER NOT NULL>", ""},
		{"ARRAY<INTEGER NOT NULL>", "LIST<INTEGER NOT NULL>", ""},
		{"INTEGER! LIST | STRING", "STRING | LIST<INTEGER NOT NULL>", ""},
		{"LIST<POINT NOT NULL> | LIST<STRING NOT NULL> | POINT", "POINT | LIST<STRING NOT NULL> | LIST<POINT NOT NULL>", ""},
		{"LIST", "Invalid input '': expected '<'", ""},
		{"LIST<INTEGER", "Invalid input '': expected '!', '>', 'ARRAY', 'LIST', 'NOT NULL' or '|'", ""},
		{"LIST<INTEGER>", invalid("LIST<INTEGER>") + notNullable, ""},
		{"INTEGER | LIST<INTEGER>", invalid("INTEGER | LIST<INTEGER>") + notNullable, ""},
		{"LIST<NODE NOT NULL>", invalid("LIST<NODE NOT NULL>"), ""},
		{"LIST<INTEGER NOT NULL> NOT NULL", invalid("LIST<INTEGER NOT NULL> NOT NULL"), ""},
		{"LIST<LIST<INTEGER NOT NULL> NOT NULL>", invalid("LIST<LIST<INTEGER NOT NULL> NOT NULL>") + " Lists cannot have lists as an inner type.", ""},
		{"LIST<INTEGER NOT NULL | STRING NOT NULL>", invalid("LIST<STRING NOT NULL | INTEGER NOT NULL>") + " Lists cannot have a union of types as an inner type.", ""},

		{"VECTOR<INT>(3)", "Invalid input 'VECTOR': " + cypher25Only, "VECTOR<INTEGER NOT NULL>(3)"},
		{"VECTOR<FLOAT32 NOT NULL>(4096)", cypher25Only, "VECTOR<FLOAT32 NOT NULL>(4096)"},
		{"VECTOR(3, INT8)", cypher25Only, "VECTOR<INTEGER8 NOT NULL>(3)"},
		{"VECTOR<FLOAT>(2) | LIST<STRING NOT NULL> | VECTOR<INT8>(10) | VECTOR<INT8>(9) | POINT", cypher25Only,
			"POINT | VECTOR<INTEGER8 NOT NULL>(9) | VECTOR<INTEGER8 NOT NULL>(10) | VECTOR<FLOAT NOT NULL>(2) | LIST<STRING NOT NULL>"},
		{"VECTOR", cypher25Only, invalid("VECTOR") + allComponents},
		{"VECTOR(3)", cypher25Only, invalid("VECTOR(3)") + allComponents},
		{"VECTOR<INTEGER>", cypher25Only, invalid("VECTOR<INTEGER NOT NULL>") + allComponents},
		{"VECTOR<INTEGER>(0)", cypher25Only, invalid("VECTOR<INTEGER NOT NULL>(0)") + dimensions},
		{"VECTOR<INTEGER>(-1)", cypher25Only, invalid("VECTOR<INTEGER NOT NULL>(-1)") + dimensions},
		{"VECTOR<INTEGER>(4097)", cypher25Only, invalid("VECTOR<INTEGER NOT NULL>(4097)") + dimensions},
		{"VECTOR<STRING>(3)", cypher25Only, "Invalid input '<': expected '!', '(', '<', 'ARRAY', 'LIST', 'NOT NULL', 'OPTIONS', '|' or <EOF>"},
		{"LIST<VECTOR<INTEGER>(3)>", cypher25Only, invalid("LIST<VECTOR<INTEGER NOT NULL>(3)>") + " Lists cannot have a vector as an inner type."},
	} {
		for version, want := range map[string]string{"5": test.cypher5, "25": test.cypher25} {
			if want == "" {
				want = test.cypher5
			}
			got := ""
			query, err := Parse("CYPHER " + version + " CREATE CONSTRAINT c FOR (n:A) REQUIRE n.a IS :: " + test.source)
			if err == nil {
				err = AnalyzeQuery(query)
			}
			if err != nil {
				got = err.Error()
			} else {
				got = query.SchemaCommand().PropertyType
			}
			if err == nil && got != want || !strings.Contains(got, want) {
				t.Errorf("%s: %s:\n got %s\nwant %s", version, test.source, got, want)
			}
		}
	}
}

func TestConstraintCommandErrors(t *testing.T) {
	const (
		kinds   = "expected '::', 'KEY', 'NODE', 'NOT NULL', 'REL', 'RELATIONSHIP', 'TYPED' or 'UNIQUE'"
		options = "Invalid option provided, valid options are `indexProvider` and `indexConfig`."
		replace = "`OR REPLACE` cannot be used together with this command."
		byName  = " constraints cannot be dropped by schema, please drop by name instead: DROP CONSTRAINT constraint_name. The constraint name can be found using SHOW CONSTRAINTS."
	)
	for _, test := range []struct{ source, cypher5, cypher25 string }{
		{"CREATE CONSTRAINT", "expected a graph pattern, a parameter, an identifier, 'IF NOT EXISTS', 'FOR' or 'ON'", "an identifier, 'IF NOT EXISTS' or 'FOR'"},
		{"CREATE CONSTRAINT c", "Invalid input '': expected 'IF NOT EXISTS', 'FOR' or 'ON'", "Invalid input '': expected 'IF NOT EXISTS' or 'FOR'"},
		{"CREATE CONSTRAINT c IF NOT", "Invalid input '': expected 'EXISTS'", ""},
		{"CREATE CONSTRAINT c IF NOT EXISTS", "Invalid input '': expected 'FOR' or 'ON'", "Invalid input '': expected 'FOR'"},
		{"CREATE CONSTRAINT c FOR (n:A)", "Invalid input '': expected 'ASSERT' or 'REQUIRE'", "Invalid input '': expected 'REQUIRE'"},
		{"CREATE CONSTRAINT c FOR (n:A|B) REQUIRE n.a IS UNIQUE", "Invalid input '|': expected ')'", ""},
		{"CREATE CONSTRAINT c FOR (n:A) REQUIRE", "Invalid input '': expected a variable name or '('", ""},
		{"CREATE CONSTRAINT c FOR (n:A) REQUIRE () IS UNIQUE", "Invalid input ')': expected a variable name", ""},
		{"CREATE CONSTRAINT c FOR (n:A) REQUIRE exists(n.a)", "Invalid input '(': expected '.'", ""},
		{"CREATE CONSTRAINT c FOR (n:A) REQUIRE n.a, n.b IS UNIQUE", "Invalid input ',': expected '::' or 'IS'", ""},
		{"CREATE CONSTRAINT c FOR (n:A) REQUIRE (n.a n.b) IS UNIQUE", "Invalid input 'n': expected ')' or ','", ""},
		{"CREATE CONSTRAINT c FOR (n:A) REQUIRE n.a : INTEGER", "Invalid input ':': expected '::' or 'IS'", ""},
		{"CREATE CONSTRAINT c FOR (n:A) REQUIRE n.a IS", "Invalid input '': " + kinds, ""},
		{"CREATE CONSTRAINT c FOR (n:A) REQUIRE n.a IS NULL", "Invalid input 'NULL': " + kinds, ""},
		{"CREATE CONSTRAINT c FOR (n:A) REQUIRE n.a IS NOT", "Invalid input '': expected 'NULL'", ""},
		{"CREATE CONSTRAINT c FOR (n:A) REQUIRE n.a IS NODE PROPERTY UNIQUE", "Invalid input 'PROPERTY': expected 'KEY' or 'UNIQUE'", ""},
		{"CREATE CONSTRAINT c FOR (n:A) REQUIRE n.a IS UNIQUE RETURN 1", "Invalid input 'RETURN': expected 'OPTIONS' or <EOF>", ""},
		{"CREATE CONSTRAINT c FOR (n:A) REQUIRE n.a :: INTEGER RETURN 1", "Invalid input 'RETURN': expected '!', 'ARRAY',", ""},
		{"CREATE CONSTRAINT c FOR (n:A) REQUIRE n.a :: INTEGER OPTIONS {} 1", "Invalid input '1': expected <EOF>", ""},
		{"CREATE CONSTRAINT c FOR (n:A) REQUIRE m.a IS UNIQUE", "Variable `m` not defined", ""},
		{"CREATE CONSTRAINT c FOR (n:A) REQUIRE (n.a, m.a) IS KEY", "Variable `m` not defined", ""},
		{"CREATE CONSTRAINT c FOR (n:A) REQUIRE (n.a, n.b) IS NOT NULL", "Constraint type 'IS NOT NULL' does not allow multiple properties", ""},
		{"CREATE CONSTRAINT c FOR (n:A) REQUIRE (n.a, n.b) :: INTEGER", "Constraint type 'IS TYPED' does not allow multiple properties", ""},
		{"CREATE CONSTRAINT c FOR (n:A) REQUIRE n.a IS REL KEY", "'IS RELATIONSHIP KEY' does not allow node patterns", ""},
		{"CREATE CONSTRAINT c FOR ()-[r:A]-() REQUIRE r.a IS NODE UNIQUE", "'IS NODE UNIQUE' does not allow relationship patterns", ""},
		{"CREATE OR REPLACE CONSTRAINT c FOR (n:A) REQUIRE n.a IS UNIQUE", "Failed to create uniqueness constraint: " + replace, "Failed to create node property uniqueness constraint: " + replace},
		{"CREATE OR REPLACE CONSTRAINT c FOR ()-[r:A]-() REQUIRE r.a IS KEY", "Failed to create relationship key constraint: " + replace, ""},
		{"CREATE CONSTRAINT c FOR (n:A) REQUIRE n.a IS NOT NULL OPTIONS {x: 1}", "Failed to create node property existence constraint: " + options, "Invalid input 'x' for 'OPTIONS'. Expected 'indexConfig'."},
		{"CREATE CONSTRAINT c FOR ()-[r:A]-() REQUIRE r.a IS UNIQUE OPTIONS {x: 1}", "Failed to create relationship uniqueness constraint: " + options, "Invalid input 'x' for 'OPTIONS'."},

		// The errors of the meaning come after those of the syntax, in this order.
		{"CREATE CONSTRAINT c FOR (n:A) REQUIRE m.a IS UNIQUE RETURN 1", "Invalid input 'RETURN': expected 'OPTIONS' or <EOF>", ""},
		{"CREATE OR REPLACE CONSTRAINT c FOR (n:A) REQUIRE m.a IS REL KEY", "'IS RELATIONSHIP KEY' does not allow node patterns", ""},
		{"CREATE CONSTRAINT c FOR (n:A) REQUIRE n.a IS REL KEY OPTIONS {x: 1}", "'IS RELATIONSHIP KEY' does not allow node patterns", ""},
		{"CREATE OR REPLACE CONSTRAINT c FOR (n:A) REQUIRE (m.a, n.b) :: MAP", "Constraint type 'IS TYPED' does not allow multiple properties", ""},
		{"CREATE OR REPLACE CONSTRAINT c FOR (n:A) REQUIRE m.a :: MAP OPTIONS {x: 1}", replace, ""},
		{"CREATE CONSTRAINT c FOR (n:A) REQUIRE m.a :: MAP OPTIONS {x: 1}", options, "Invalid input 'x' for 'OPTIONS'."},
		{"CREATE CONSTRAINT c FOR (n:A) REQUIRE m.a :: MAP", "Failed to create node property type constraint: Invalid property type `MAP`.", ""},
		{"CREATE OR REPLACE INDEX i FOR (n:A) ON (m.a) OPTIONS {x: 1}", replace, ""},
		{"CREATE INDEX i FOR (n:A) ON (m.a) OPTIONS {x: 1}", options, "Invalid input 'x' for 'OPTIONS'."},
		{"CREATE INDEX i FOR (n:A) ON (m.a) RETURN 1", "Invalid input 'RETURN': expected 'OPTIONS' or <EOF>", ""},

		{"CREATE CONSTRAINT ON (n:A) ASSERT n.a IS UNIQUE", "Invalid constraint syntax, ON and ASSERT should not be used. Replace ON with FOR and ASSERT with REQUIRE.", "Invalid input '(': expected 'IF NOT EXISTS' or 'FOR'"},
		{"CREATE CONSTRAINT c ON (n:A) ASSERT exists(n.a)", "Invalid constraint syntax, ON and ASSERT EXISTS should not be used. Replace ON with FOR and ASSERT EXISTS with REQUIRE ... IS NOT NULL.", "Invalid input 'ON': expected 'IF NOT EXISTS' or 'FOR'"},
		{"CREATE CONSTRAINT c ON (n:A) REQUIRE n.a IS UNIQUE", "Invalid constraint syntax, ON should not be used in combination with REQUIRE. Replace ON with FOR.", "Invalid input 'ON': expected 'IF NOT EXISTS' or 'FOR'"},
		{"CREATE CONSTRAINT c IF NOT EXISTS ON (n:A)", "Invalid input '': expected 'ASSERT' or 'REQUIRE'", "Invalid input 'ON': expected 'FOR'"},
		{"CREATE CONSTRAINT c FOR (n:A) ASSERT n.a IS UNIQUE", "Invalid constraint syntax, FOR should not be used in combination with ASSERT. Replace ASSERT with REQUIRE.", "Invalid input 'ASSERT': expected 'REQUIRE'"},

		{"DROP CONSTRAINT", "Invalid input '': expected a parameter, an identifier or 'ON'", "Invalid input '': expected a parameter or an identifier"},
		{"DROP CONSTRAINT c, d", "Invalid input ',': expected 'IF EXISTS' or <EOF>", ""},
		{"DROP CONSTRAINT ON (n:A) ASSERT n.a IS UNIQUE", "Uniqueness" + byName, "Invalid input '(': expected 'IF EXISTS' or <EOF>"},
		{"DROP CONSTRAINT ON (n:A) ASSERT (n.a, n.b) IS NODE KEY", "Node key" + byName, "Invalid input '('"},
		{"DROP CONSTRAINT ON (n:A) ASSERT exists(n.a)", "Node property existence" + byName, "Invalid input '('"},
		{"DROP CONSTRAINT ON ()-[r:A]-() ASSERT exists(r.a)", "Relationship property existence" + byName, "Invalid input '('"},
		{"DROP CONSTRAINT ON ()-[r:A]-() ASSERT r.a IS UNIQUE", "'IS NODE UNIQUE' does not allow relationship patterns", "Invalid input '('"},
		{"DROP CONSTRAINT ON (n:A) ASSERT n.a IS NOT NULL", "Unsupported drop constraint command: Please delete the constraint by name instead", "Invalid input '('"},
		{"DROP CONSTRAINT ON (n:A) ASSERT n.a IS KEY", "Invalid input 'KEY': expected 'NODE KEY', 'NOT NULL' or 'UNIQUE'", "Invalid input '('"},
	} {
		for version, want := range map[string]string{"5": test.cypher5, "25": test.cypher25} {
			if want == "" {
				want = test.cypher5
			}
			query, err := Parse("CYPHER " + version + " " + test.source)
			if err == nil {
				err = AnalyzeQuery(query)
			}
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("%s: %s:\n got %v\nwant %s", version, test.source, err, want)
			} else if !errors.As(err, new(*SyntaxError)) {
				t.Errorf("%s: %s: %T is not a syntax error", version, test.source, err)
			}
		}
	}
}

func TestExplainShowsConstraintCommands(t *testing.T) {
	for source, want := range map[string]string{
		"EXPLAIN CREATE CONSTRAINT c FOR (x:`A b`) REQUIRE x.`p q` IS NODE UNIQUE":         "CreateConstraint CONSTRAINT c FOR (x:`A b`) REQUIRE (x.`p q`) IS UNIQUE",
		"EXPLAIN CREATE CONSTRAINT FOR ()<-[x:R]-() REQUIRE (x.a, x.b) IS KEY":             "CreateConstraint CONSTRAINT FOR ()-[x:R]-() REQUIRE (x.a, x.b) IS RELATIONSHIP KEY",
		"CYPHER 25 EXPLAIN CREATE CONSTRAINT FOR ()-[x:R]-() REQUIRE x.a IS KEY":           "CreateConstraint CONSTRAINT FOR ()-[x:R]-() REQUIRE (x.a) IS KEY",
		"EXPLAIN CREATE CONSTRAINT c FOR (x:A) REQUIRE x.a IS NODE KEY OPTIONS {}":         "CreateConstraint CONSTRAINT c FOR (x:A) REQUIRE (x.a) IS NODE KEY OPTIONS {}",
		"EXPLAIN CREATE CONSTRAINT c FOR (x:A) REQUIRE x.a IS NOT NULL":                    "CreateConstraint CONSTRAINT c FOR (x:A) REQUIRE (x.a) IS NOT NULL",
		"EXPLAIN CREATE CONSTRAINT $c IF NOT EXISTS FOR (x:A) REQUIRE x.a :: INT | STRING": "CreateConstraint CONSTRAINT $c FOR (x:A) REQUIRE (x.a) IS :: STRING | INTEGER",
		"EXPLAIN DROP CONSTRAINT $c IF EXISTS":                                             "DropConstraint CONSTRAINT $c IF EXISTS",
	} {
		plan := run(t, fixture(t), source).Plan
		if got := plan["operatorType"].(string) + " " + plan["args"].(map[string]any)["Details"].(string); got != want {
			t.Errorf("%s:\n got %s\nwant %s", source, got, want)
		}
		children := plan["children"].([]any)
		if strings.Contains(source, "IF NOT EXISTS") && (len(children) != 1 || children[0].(map[string]any)["operatorType"] != "DoNothingIfExists(CONSTRAINT)") {
			t.Errorf("%s: children %v", source, children)
		}
	}
}
