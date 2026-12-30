package db

import (
	"errors"
	"fmt"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
)

func TestShowCommandsAreQueriesOnTheirTable(t *testing.T) {
	database, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	if _, err := database.Query("CREATE (:Person)"); err != nil {
		t.Fatal(err)
	}
	params := cypher.Params{"name": "abs", "two": int64(2)}
	for command, want := range map[string]string{
		"YIELD name, category WHERE name = 'abs'":                                                       "[name category] [[abs Numeric]]",
		"YIELD name AS z, category AS a WHERE name = 'abs'":                                             "[z a] [[abs Numeric]]",
		"YIELD name AS z, category AS a WHERE z = 'abs' RETURN *":                                       "[z a] [[abs Numeric]]",
		"YIELD name, category WHERE name = 'abs' RETURN DISTINCT *, 1 AS b":                             "[name category b] [[abs Numeric 1]]",
		"YIELD name AS `a b` WHERE `a b` = 'abs' RETURN `a b`":                                          "[a b] [[abs]]",
		"YIELD * WHERE name = 'abs' RETURN name":                                                        "[name] [[abs]]",
		"YIELD name WHERE name = ' RETURN ' RETURN name":                                                "[name] []",
		"YIELD name WHERE name = $name RETURN name + $name AS r":                                        "[r] [[absabs]]",
		"YIELD name WHERE name = 'abs' /* c */ RETURN toUpper(name) AS r // d":                          "[r] [[ABS]]",
		"YIELD name WHERE name = 'abs' // d":                                                            "[name] [[abs]]",
		"YIELD name, category WHERE name IN ['abs', 'e', 'sin'] RETURN DISTINCT count(*) AS r":          "[r] [[3]]",
		"YIELD name WHERE name IN ['abs', 'e', 'sin'] RETURN size(name) AS s, count(*) AS r ORDER BY s": "[s r] [[1 1] [3 2]]",
		"YIELD name, argumentDescription AS a WHERE name = 'abs' RETURN a[0].name AS r":                 "[r] [[input]]",
		"YIELD name ORDER BY size(name), name SKIP 0 LIMIT 1 RETURN name":                               "[name] [[e]]",
		"YIELD name ORDER BY name LIMIT 5 WHERE name STARTS WITH 'a' RETURN count(*) AS r":              "[r] [[5]]",
		"YIELD name RETURN count(*) > 10 AS r":                                                          "[r] [[true]]",
		"YIELD name LIMIT $two RETURN count(*) AS r":                                                    "[r] [[2]]",
		"YIELD name WHERE name = 'abs' RETURN COUNT { MATCH (:Person) } AS r":                           "[r] [[1]]",
		"YIELD name WHERE name = 'abs' AND EXISTS { MATCH (:Person) }":                                  "[name] [[abs]]",
		"YIELD name WHERE name = 'abs' MATCH (n) RETURN name, count(n) AS r":                            "[name r] [[abs 1]]",
		"YIELD name WHERE name = 'abs' WITH name AS n RETURN n;":                                        "[n] [[abs]]",
	} {
		result, err := database.QueryParams("SHOW FUNCTIONS "+command, params)
		if err != nil || fmt.Sprint(result.Columns, result.Rows) != want {
			t.Errorf("%s: got %v, %v, want %s", command, result, err, want)
		}
	}
	for command, want := range map[string]string{
		"YIELD x":                               "cypher: trying to YIELD non-existing column: `x`",
		"YIELD NAME":                            "cypher: trying to YIELD non-existing column: `NAME`",
		"YIELD name, name":                      "cypher: variable `name` already declared",
		"YIELD name WHERE category = 'Numeric'": "",
		"YIELD name ORDER BY category":          "",
		"YIELD name AS n RETURN name":           "",
		"YIELD name WHERE":                      "",
		"YIELD toUpper(name)":                   "",
	} {
		_, err := database.Query("SHOW FUNCTIONS " + command)
		syntax := new(cypher.SyntaxError)
		if !errors.As(err, &syntax) || want != "" && err.Error() != want {
			t.Errorf("%s: got %v, want a syntax error %s", command, err, want)
		}
	}
}

func TestShowKeepsValueTypes(t *testing.T) {
	database, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	source, err := database.Query("RETURN duration('PT1S') AS elapsedTime")
	if err != nil {
		t.Fatal(err)
	}
	result, _, err := database.ShowAdminPipelineWithCypher("SHOW X YIELD elapsedTime RETURN valueType(elapsedTime)", "SHOW X YIELD ", source)
	if err != nil {
		t.Fatal(err)
	}
	if got := result.Rows[0][0]; got != "DURATION NOT NULL" {
		t.Fatalf("got %v, want a duration", got)
	}
}
