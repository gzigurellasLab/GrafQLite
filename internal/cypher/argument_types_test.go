package cypher

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// valuesOfKnownType are expressions whose type is known before a query runs.
// n, r and p are a node, a relationship and a path that match nothing.
var valuesOfKnownType = map[string]string{
	"Integer":       `1`,
	"Float":         `1.5`,
	"String":        `'a'`,
	"Boolean":       `true`,
	"ListInt":       `[1]`,
	"ListStr":       `['a']`,
	"ListAny":       `[1,'a']`,
	"ListEmpty":     `[]`,
	"ListNull":      `[null]`,
	"Map":           `{a:1}`,
	"Date":          `date('2020-01-01')`,
	"Time":          `time('10:00Z')`,
	"LocalTime":     `localtime('10:00')`,
	"LocalDateTime": `localdatetime('2020-01-01T10:00')`,
	"DateTime":      `datetime('2020-01-01T10:00Z')`,
	"Duration":      `duration('P1D')`,
	"Point":         `point({x:1,y:2})`,
	"Node":          `n`,
	"Rel":           `r`,
	"Path":          `p`,
	"Null":          `null`,
	"Any":           `n.x`,
}

// The accepted types were observed on Neo4j 5.26.31.
func TestArgumentTypesAreCheckedBeforeTheQueryRuns(t *testing.T) {
	for _, group := range []struct {
		accepted string
		calls    []string
	}{
		{`Integer Float Null Any`, []string{
			`abs(@)`, `acos(@)`, `asin(@)`, `atan(@)`,
			`atan2(@, 1.0)`, `atan2(1.0, @)`, `ceil(@)`, `cos(@)`,
			`cot(@)`, `datetime.fromepoch(@, 1)`, `datetime.fromepoch(1, @)`, `datetime.fromepochmillis(@)`,
			`degrees(@)`, `exp(@)`, `floor(@)`, `haversin(@)`,
			`isNaN(@)`, `log(@)`, `log10(@)`, `percentileCont(@, 1.0)`,
			`percentileDisc(@, 1.0)`, `radians(@)`, `round(@)`, `round(@, 1)`,
			`round(1.0, @)`, `round(@, 1, 'a')`, `round(1.0, @, 'a')`, `sign(@)`,
			`sin(@)`, `sqrt(@)`, `stdev(@)`, `stdevp(@)`,
			`tan(@)`,
		}},
		{`Integer Float Duration Null Any`, []string{
			`avg(@)`, `sum(@)`,
		}},
		{`String Null Any`, []string{
			`btrim(@)`, `btrim(@, 'a')`, `btrim('a', @)`, `char_length(@)`,
			`character_length(@)`, `date.truncate(@, 1, {x: 1, y: 2})`, `datetime.truncate(@, 1, {x: 1, y: 2})`, `left(@, 1)`,
			`localdatetime.truncate(@, 1, {x: 1, y: 2})`, `localtime.truncate(@, 1, {x: 1, y: 2})`, `lower(@)`, `ltrim(@)`,
			`ltrim(@, 'a')`, `ltrim('a', @)`, `replace(@, 'a', 'a')`, `replace('a', @, 'a')`,
			`replace('a', 'a', @)`, `right(@, 1)`, `round(1.0, 1, @)`, `rtrim(@)`,
			`rtrim(@, 'a')`, `rtrim('a', @)`, `split(@, 'a')`, `substring(@, 1)`,
			`substring(@, 1, 1)`, `time.truncate(@, 1, {x: 1, y: 2})`, `toLower(@)`, `toUpper(@)`,
			`upper(@)`, `trim(@)`, `trim(BOTH @ FROM 'a')`, `trim(BOTH 'a' FROM @)`,
			`normalize(@)`,
		}},
		{`Integer Float String Boolean ListInt ListStr ListAny ListEmpty ListNull Map Date Time LocalTime LocalDateTime DateTime Duration Point Node Rel Path Null Any`, []string{
			`date.truncate('a', @, {x: 1, y: 2})`, `duration.between(@, 1)`, `duration.between(1, @)`, `point.distance(@, point({x: 1, y: 2}))`,
			`point.distance(point({x: 1, y: 2}), @)`,
		}},
		{`Map Node Rel Null`, []string{
			`date.truncate('a', 1, @)`, `datetime.truncate('a', 1, @)`, `keys(@)`, `localdatetime.truncate('a', 1, @)`,
			`localtime.truncate('a', 1, @)`, `properties(@)`, `time.truncate('a', 1, @)`,
		}},
		{`Node Rel Null`, []string{
			`elementId(@)`, `id(@)`, `point(@)`,
		}},
		{`Rel Null`, []string{
			`endNode(@)`, `startNode(@)`, `type(@)`,
		}},
		{`ListInt ListStr ListAny ListEmpty ListNull Null Any`, []string{
			`head(@)`, `last(@)`, `tail(@)`, `toBooleanList(@)`,
			`toFloatList(@)`, `toIntegerList(@)`, `toStringList(@)`,
		}},
		{`String ListInt ListStr ListAny ListEmpty ListNull Map Node Rel Null Any`, []string{
			`isEmpty(@)`,
		}},
		{`Node Null`, []string{
			`labels(@)`,
		}},
		{`Integer Null Any`, []string{
			`left('a', @)`, `range(@, 1)`, `range(1, @)`, `range(@, 1, 1)`,
			`range(1, @, 1)`, `range(1, 1, @)`, `right('a', @)`, `substring('a', @)`,
			`substring('a', @, 1)`, `substring('a', 1, @)`,
		}},
		{`Path Null`, []string{
			`length(@)`, `nodes(@)`, `relationships(@)`,
		}},
		{`Integer Any`, []string{
			`percentileCont(1.0, @)`, `percentileDisc(1, @)`,
		}},
		{`String ListInt ListStr ListAny ListEmpty ListNull Null Any`, []string{
			`reverse(@)`, `size(@)`,
		}},
		{`String ListStr ListAny ListEmpty ListNull Null Any`, []string{
			`split('a', @)`,
		}},
		{`Integer String Boolean Null Any`, []string{
			`toBoolean(@)`,
		}},
		{`Integer Float String Null Any`, []string{
			`toFloat(@)`,
		}},
		{`Integer Float String Boolean ListInt ListStr ListAny ListEmpty ListNull Null Any`, []string{
			`toInteger(@)`,
		}},
		{`Integer Float String Boolean Date Time LocalTime LocalDateTime DateTime Duration Point Null Any`, []string{
			`toString(@)`,
		}},
		{`ListInt ListAny ListEmpty ListNull Null Any`, []string{
			`vector.similarity.cosine(@, [1.0])`, `vector.similarity.cosine([1.0], @)`, `vector.similarity.euclidean(@, [1.0])`, `vector.similarity.euclidean([1.0], @)`,
		}},
	} {
		for _, call := range group.calls {
			assertAcceptedTypes(t, call, strings.Fields(group.accepted))
		}
	}
}

func TestLiteralMapOfPointNeedsCoordinates(t *testing.T) {
	for keys, valid := range map[string]bool{
		"":                            false,
		"x: 1":                        false,
		"X: 1, Y: 2":                  false,
		"x: 1, latitude: 2":           false,
		"longitude: 1":                false,
		"x: 1, y: 2, foo: 3":          true,
		"x: null, y: n.y":             true,
		"latitude: 1, longitude: 'a'": true,
	} {
		query := "MATCH (n:Nope) RETURN point({" + keys + "}) AS point"
		_, err := Exec(graph.New(), mustParse(t, query))
		var syntax *SyntaxError
		if valid && err != nil || !valid && !errors.As(err, &syntax) {
			t.Errorf("%s: %v", query, err)
		}
	}
}

// A string plus a property can be a list, and the division of integers is an
// integer.
func TestArgumentTypesOfOperators(t *testing.T) {
	for _, query := range []string{
		`MATCH (n:Nope) RETURN head('a' + n.list) AS result`,
		`RETURN head('a' + ['b']) AS result`,
		`RETURN left('abc', 5 / 2) AS result`,
		`CYPHER 25 RETURN allReduce(sum = 1.5, x IN [1, 2] | x / 2, sum >= 0) AS result`,
	} {
		if _, err := Exec(graph.New(), mustParse(t, query)); err != nil {
			t.Errorf("%s: %v", query, err)
		}
	}
}

// assertAcceptedTypes checks which of the values of a known type can stand for
// the @ of an expression in a query that finds no rows.
func assertAcceptedTypes(t *testing.T, expression string, accepted []string) {
	t.Helper()
	for name, value := range valuesOfKnownType {
		query := "MATCH p = (n:Nope)-[r:NOPE]->() RETURN " + strings.ReplaceAll(expression, "@", value) + " AS result"
		_, err := Exec(graph.New(), mustParse(t, query))
		var syntax *SyntaxError
		switch {
		case slices.Contains(accepted, name):
			if err != nil {
				t.Errorf("%s: %v, want no error", query, err)
			}
		case !errors.As(err, &syntax):
			t.Errorf("%s: %v, want a syntax error", query, err)
		}
	}
}

func TestBooleanTypesAreCheckedBeforeTheQueryRuns(t *testing.T) {
	for _, expression := range []string{
		`NOT @`, `@ AND true`, `true OR @`, `@ XOR null`,
		`CASE WHEN @ THEN 1 END`, `CASE WHEN true THEN 1 WHEN @ THEN 2 END`,
		`[x IN [1] WHERE @]`, `[x IN [1] WHERE @ | x]`, `[(n)-->(m) WHERE @ | 1]`,
		`any(x IN [1] WHERE @)`, `all(x IN [1] WHERE @)`, `none(x IN [1] WHERE @)`, `single(x IN [1] WHERE @)`,
		`EXISTS { MATCH (m) WHERE @ }`,
	} {
		assertAcceptedTypes(t, expression, []string{"Boolean", "Null", "Any"})
	}
}

func TestConditionsMustBeBoolean(t *testing.T) {
	for _, query := range []string{
		`MATCH (n:Nope) WHERE 1 RETURN n`,
		`MATCH (n:Nope) WHERE [n] RETURN n`,
		`MATCH (n:Nope) WHERE n RETURN n`,
		`MATCH (n:Nope) WITH n, 'a' AS text WHERE text RETURN n`,
		`UNWIND [1, 2] AS x WITH x WHERE x RETURN x`,
		`RETURN [x IN ['a'] WHERE x] AS list`,
	} {
		_, err := Exec(graph.New(), mustParse(t, query))
		var syntax *SyntaxError
		if !errors.As(err, &syntax) {
			t.Errorf("%s: %v, want a syntax error", query, err)
		}
	}
}
