package cypher

import (
	"fmt"
	"strings"
	"testing"
)

func TestParseDatabaseCommand(t *testing.T) {
	params := Params{"n": "named", "p": int64(1), "o": map[string]any{"a": int64(1)}, "v": "FULL"}
	describe := func(c *DatabaseCommand) string {
		name, err := c.Name.Value(params)
		if err != nil {
			return err.Error()
		}
		parts := []string{c.Verb, name}
		add := func(given bool, text string, args ...any) {
			if given {
				parts = append(parts, fmt.Sprintf(text, args...))
			}
		}
		add(c.Replace, "replace")
		add(c.Composite, "composite")
		add(c.Conditional, "if")
		add(c.Language != "", "language %s", c.Language)
		primaries, secondaries, err := c.Topology(params)
		if err != nil {
			return err.Error()
		}
		add(primaries >= 0, "primaries %d", primaries)
		add(secondaries >= 0, "secondaries %d", secondaries)
		options, err := c.Options(params)
		if err != nil {
			return err.Error()
		}
		add(options != nil, "options %v", options)
		add(c.Access != "", "access %s", c.Access)
		add(len(c.Removed) != 0, "removed %v", c.Removed)
		add(c.Cascade, "cascade")
		add(c.Data != "", "data %s", c.Data)
		if c.Wait != nil {
			add(true, "wait %d", *c.Wait)
		}
		add(c.NoWait, "nowait")
		return strings.Join(parts, ", ")
	}
	for query, want := range map[string]string{
		"CREATE DATABASE a.b.c;": "CREATE, a.b.c",
		"CREATE DATABASE a IF NOT EXISTS DEFAULT LANGUAGE CYPHER 5 TOPOLOGY 1 PRIMARY 2 SECONDARIES OPTIONS {a: 1} WAIT 5 SECONDS": "CREATE, a, if, language 5, primaries 1, secondaries 2, options map[a:1], wait 5",
		"CREATE DATABASE a SET DEFAULT LANGUAGE CYPHER 25 SET TOPOLOGY 1 PRIMARY OPTIONS {} NOWAIT":                                "CREATE, a, language 25, primaries 1, options map[], nowait",
		"CREATE DATABASE a OPTIONS {} TOPOLOGY 2 SECONDARY 1 PRIMARY":                                                              "CREATE, a, primaries 1, secondaries 2, options map[]",
		"CREATE OR REPLACE DATABASE `a b` TOPOLOGY $p PRIMARIES OPTIONS $o WAIT":                                                   "CREATE, a b, replace, primaries 1, options map[a:1], wait 300",
		"CREATE OR REPLACE COMPOSITE DATABASE $n OPTIONS {}":                                                                       "CREATE, named, replace, composite, options map[]",
		"CREATE DATABASE options OPTIONS {}":                                                                                       "CREATE, options, options map[]",
		"CREATE DATABASE wait WAIT 0 SEC":                                                                                          "CREATE, wait, wait 0",
		"DROP DATABASE a":                                                                                                          "DROP, a",
		"DROP DATABASE a IF EXISTS RESTRICT DUMP DATA WAIT 1":                                                                      "DROP, a, if, data DUMP, wait 1",
		"DROP COMPOSITE DATABASE a CASCADE ALIAS DESTROY":                                                                          "DROP, a, composite, cascade, data DESTROY",
		"START DATABASE a":                      "START, a",
		"STOP DATABASE $n NOWAIT":               "STOP, named, nowait",
		"ALTER DATABASE a SET ACCESS READ ONLY": "ALTER, a, access READ ONLY",
		"ALTER DATABASE a IF EXISTS SET ACCESS READ WRITE SET TOPOLOGY 1 SECONDARY":             "ALTER, a, if, secondaries 1, access READ WRITE",
		"ALTER DATABASE a SET OPTION x $v SET OPTION `y z` 1 + 1 SET DEFAULT LANGUAGE CYPHER 5": "ALTER, a, language 5, options map[x:FULL y z:2]",
		"ALTER DATABASE a REMOVE OPTION x REMOVE OPTION y":                                      "ALTER, a, removed [x y]",
		"CREATE DATABASE $nope":                   "Expected parameter(s): nope",
		"CREATE DATABASE $p":                      "Expected parameter $p to have type String but was INTEGER NOT NULL",
		"CREATE DATABASE a TOPOLOGY $n PRIMARIES": "Expected parameter $n to have type Integer but was STRING NOT NULL",
	} {
		command, err := ParseDatabaseCommand(query)
		if err != nil || command == nil {
			t.Errorf("%s: %v %v", query, command, err)
			continue
		}
		if got := describe(command); !strings.Contains(got, want) || !strings.HasPrefix(want, "Exp") && got != want {
			t.Errorf("%s:\n got %s\nwant %s", query, got, want)
		}
	}
	for _, query := range []string{"CREATE (database:A)", "CREATE DATABASE = (a) RETURN 1", "CREATE ALIAS database FOR DATABASE a", "DROP INDEX database", "SHOW DATABASE a", "RETURN 1", ""} {
		if command, err := ParseDatabaseCommand(query); command != nil || err != nil {
			t.Errorf("%s: %v, %v", query, command, err)
		}
	}
}

// The texts are those of Neo4j 2026, without the words for sharded databases.
func TestDatabaseCommandErrors(t *testing.T) {
	for query, want := range map[string]string{
		"CREATE DATABASE":                                                "Invalid input '': expected a database name or a parameter (line 1, column 16",
		"CREATE DATABASE a b":                                            "Invalid input 'b': expected a database name, 'DEFAULT LANGUAGE CYPHER', 'IF NOT EXISTS', 'NOWAIT', 'OPTIONS', 'SET', 'TOPOLOGY', 'WAIT' or <EOF> (line 1, column 19",
		"CREATE DATABASE a IF EXISTS":                                    "Invalid input 'EXISTS': expected 'NOT EXISTS' (line 1, column 22",
		"CREATE DATABASE a TOPOLOGY 1 PRIMARY 1 PRIMARY":                 "Duplicate PRIMARY clause (line 1, column 38",
		"CREATE DATABASE a TOPOLOGY 0 PRIMARY":                           "Failed to CREATE DATABASE with `TOPOLOGY 0 PRIMARIES`, PRIMARY must be greater than 0. (line 1, column 1 ",
		"CREATE DATABASE a TOPOLOGY -1 PRIMARY":                          "Invalid input '-': expected a parameter or an integer value (line 1, column 28",
		"CREATE DATABASE a TOPOLOGY 1":                                   "Invalid input '': expected 'PRIMARIES', 'PRIMARY', 'SECONDARIES' or 'SECONDARY' (line 1, column 29",
		"CREATE DATABASE a DEFAULT":                                      "Invalid input '': expected 'LANGUAGE CYPHER' (line 1, column 26",
		"CREATE DATABASE a DEFAULT LANGUAGE CYPHER 7":                    "Invalid Cypher version '7'. Valid Cypher versions are: 5, 25 (line 1, column 43",
		"CREATE DATABASE a OPTIONS 5":                                    "Invalid input '5': expected a parameter or '{' (line 1, column 27",
		"CREATE DATABASE a OPTIONS {} OPTIONS {}":                        "Invalid input 'OPTIONS': expected",
		"CREATE DATABASE a WAIT x":                                       "Invalid input 'x': expected <EOF> or an integer value (line 1, column 24",
		"CREATE DATABASE a WAIT 18446744073709551615":                    "Invalid input '18446744073709551615': expected <EOF> or an integer value (line 1, column 24",
		"CREATE DATABASE a NOWAIT 5":                                     "Invalid input '5': expected <EOF> (line 1, column 26",
		"CREATE DATABASE a SET ACCESS READ ONLY":                         "Invalid input 'ACCESS': expected 'DEFAULT LANGUAGE CYPHER' or 'TOPOLOGY' (line 1, column 23",
		"CREATE OR REPLACE DATABASE a IF NOT EXISTS":                     "Failed to create the specified database 'a': cannot have both `OR REPLACE` and `IF NOT EXISTS`. (line 1, column 1 ",
		"CREATE OR REPLACE COMPOSITE DATABASE a IF NOT EXISTS":           "Failed to create the specified composite database 'a': cannot have both `OR REPLACE` and `IF NOT EXISTS`. (line 1, column 1 ",
		"CREATE COMPOSITE DATABASE a TOPOLOGY 1 PRIMARY":                 "Invalid input 'TOPOLOGY': expected a database name, 'DEFAULT LANGUAGE CYPHER', 'IF NOT EXISTS', 'NOWAIT', 'OPTIONS', 'SET', 'WAIT' or <EOF> (line 1, column 29",
		"DROP DATABASE a IF NOT EXISTS":                                  "Invalid input 'NOT': expected 'EXISTS' (line 1, column 20",
		"DROP DATABASE a RESTRICTED":                                     "Invalid input 'RESTRICTED': expected a database name, 'CASCADE', 'DESTROY', 'DUMP', 'IF EXISTS', 'NOWAIT', 'RESTRICT', 'WAIT' or <EOF> (line 1, column 17",
		"DROP DATABASE a CASCADE":                                        "Invalid input '': expected 'ALIAS' or 'ALIASES' (line 1, column 24",
		"START DATABASE a IF EXISTS":                                     "Invalid input 'IF': expected a database name, 'NOWAIT', 'WAIT' or <EOF> (line 1, column 18",
		"ALTER DATABASE a":                                               "Invalid input '': expected a database name, 'IF EXISTS', 'REMOVE OPTION' or 'SET' (line 1, column 17",
		"ALTER DATABASE a SET":                                           "Invalid input '': expected 'DEFAULT LANGUAGE CYPHER', 'OPTION', 'ACCESS READ' or 'TOPOLOGY' (line 1, column 21",
		"ALTER DATABASE a SET ACCESS READ":                               "Invalid input '': expected 'ONLY' or 'WRITE' (line 1, column 33",
		"ALTER DATABASE a SET ACCESS READ ONLY SET ACCESS READ WRITE":    "Duplicate ACCESS clause (line 1, column 43",
		"ALTER DATABASE a SET TOPOLOGY 1 PRIMARY SET TOPOLOGY 2 PRIMARY": "Duplicate TOPOLOGY clause (line 1, column 45",
		"ALTER DATABASE a SET OPTION a 1 SET OPTION a 2":                 "Duplicate 'SET OPTION a' clause (line 1, column 37",
		"ALTER DATABASE a REMOVE OPTION a REMOVE OPTION a":               "Duplicate 'REMOVE OPTION a' clause (line 1, column 48",
		"ALTER DATABASE a REMOVE OPTION a SET ACCESS READ ONLY":          "Invalid input 'SET': expected 'NOWAIT', 'REMOVE OPTION', 'WAIT' or <EOF> (line 1, column 34",
		"ALTER DATABASE a SET OPTION 'x' 'FULL'":                         "Invalid input ''x'': expected an identifier (line 1, column 29",
	} {
		command, err := ParseDatabaseCommand(query)
		if err == nil {
			t.Errorf("%s: no error, %v", query, command)
			continue
		}
		_, place := ErrorPlace(err, query)
		if got := fmt.Sprintf("%v (line 1, column %v ", err, place["column"]); !strings.Contains(got+"(", want) {
			t.Errorf("%s:\n got %s\nwant %s", query, got, want)
		}
	}
}
