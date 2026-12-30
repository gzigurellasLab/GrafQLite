package cypher

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

// The results were observed on Neo4j 2026.11.
func TestListComparisonFunctions(t *testing.T) {
	g := fixture(t)
	for call, want := range map[string]any{
		`coll.hasAllOf([1, 2, 3], [1, 3])`:        true,
		`coll.hasAllOf([1, 2, 3], [1, 4])`:        false,
		`coll.hasAllOf([1, 2], [1.0, 1])`:         true,
		`coll.hasAllOf([], [])`:                   true,
		`coll.hasAllOf([], [null])`:               false,
		`coll.hasAllOf([null], [])`:               true,
		`coll.hasAllOf([1], [null])`:              nil,
		`coll.hasAllOf([1, null], [2])`:           nil,
		`coll.hasAllOf([1, 2], [null, 9])`:        false,
		`coll.hasAllOf([[1, null]], [[1, null]])`: nil,
		`coll.hasAllOf([0.0 / 0.0], [0.0 / 0.0])`: false,
		`coll.hasAllOf(null, [1])`:                nil,
		`coll.hasAllOf([1], null)`:                nil,
		`coll.hasAnyOf([1, 2, 3], [4, 3])`:        true,
		`coll.hasAnyOf([1, 2, 3], [4])`:           false,
		`coll.hasAnyOf([1, 2], [null, 1])`:        true,
		`coll.hasAnyOf([1], [null])`:              nil,
		`coll.hasAnyOf([], [null])`:               false,
		`coll.hasAnyOf([1], null)`:                nil,
		`coll.hasNoneOf([1, 2, 3], [4, 3])`:       false,
		`coll.hasNoneOf([1, 2, 3], [4])`:          true,
		`coll.hasNoneOf([1, 2], [null, 1])`:       false,
		`coll.hasNoneOf([1, 2], [null, 9])`:       nil,
		`coll.hasNoneOf(null, [1])`:               nil,
		`COLL.HASANYOF([1], [1])`:                 true,
	} {
		if got := col(run(t, g, "CYPHER 25 RETURN "+call), 0)[0]; got != want {
			t.Errorf("%s = %v, want %v", call, got, want)
		}
	}
}

func TestZipLists(t *testing.T) {
	g := fixture(t)
	type l = []any
	for call, want := range map[string]any{
		`coll.zip([1, 2], ['a', 'b'])`:    l{l{int64(1), "a"}, l{int64(2), "b"}},
		`coll.zip([1, 2], ['a'], [true])`: l{l{int64(1), "a", true}, l{int64(2), nil, nil}},
		`coll.zip([], [1])`:               l{l{nil, int64(1)}},
		`coll.zip([], [])`:                l{},
		`coll.zip(null, [1])`:             nil,
		`coll.zip([1], [2], null)`:        nil,
	} {
		if got := col(run(t, g, "CYPHER 25 RETURN "+call), 0)[0]; !reflect.DeepEqual(got, want) {
			t.Errorf("%s = %v, want %v", call, got, want)
		}
	}
}

func TestListFunctionArguments(t *testing.T) {
	for _, function := range []string{"hasAllOf", "hasAnyOf", "hasNoneOf", "zip"} {
		assertAcceptance(t, "RETURN coll."+function+"([1], [1])", false)
		assertAcceptance(t, "CYPHER 25 RETURN coll."+function+"([1])", false)
		assertAcceptance(t, "CYPHER 25 RETURN coll."+function+"([1], 1)", false)
		assertAcceptance(t, "CYPHER 25 RETURN coll."+function+"([1], [1], [1])", function == "zip")
		_, err := Exec(fixture(t), mustParse(t, "CYPHER 25 UNWIND [1, [1]] AS f RETURN coll."+function+"(f, [1])"))
		if !errors.As(err, new(*TypeError)) || errors.As(err, new(*SyntaxError)) {
			t.Errorf("%s of an integer: %T %v, want a TypeError", function, err, err)
		}
	}
	assertAcceptance(t, `CYPHER 25 RETURN coll.zip([1], [1], [1], 1)`, false)
	assertAcceptance(t, `CYPHER 25 RETURN toUpper(coll.zip([1], [1])[0])`, false)
	assertAcceptance(t, `CYPHER 25 RETURN coll.hasAnyOf([1], [1]) + 1`, false)
}

func TestSignaturesOfVariadicFunctions(t *testing.T) {
	signatures := map[string]string{}
	for _, version := range []string{"5", "25"} {
		for _, function := range RegisteredFunctionsForCypherVersion(version) {
			signatures[version+strings.ToLower(function.Name)] = function.Signature
		}
	}
	for name, want := range map[string]string{
		"5coalesce":  "coalesce(input :: ANY) :: ANY",
		"25coalesce": "coalesce(input :: ANY ...) :: ANY",
		"25coll.zip": "coll.zip(list1 :: LIST<ANY>, list2 :: LIST<ANY> ...) :: LIST<ANY>",
	} {
		if signatures[name] != want {
			t.Errorf("%s: %q, want %q", name, signatures[name], want)
		}
	}
}

func TestDefaultVersionOfTheDatabaseAppliesToTheChecks(t *testing.T) {
	g := fixture(t)
	query := mustParse(t, `RETURN {a: 1} + {b: coll.max([1, 2])} AS x`)
	if _, err := ExecParams(g, query, Params{CypherVersionParam: "25"}); err != nil {
		t.Errorf("default Cypher 25: %v", err)
	}
	if _, err := ExecParams(g, query, Params{}); err == nil {
		t.Error("the query needs Cypher 25")
	}
}
