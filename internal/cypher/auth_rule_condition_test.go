package cypher

import (
	"testing"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
)

// The statuses are those of Neo4j 2026.11.
func TestCheckAuthRuleCondition(t *testing.T) {
	const (
		subquery = "22N04: Invalid input 'subquery expression' for auth rule condition. Expected 'boolean expression'."
		clock    = " cannot be used in auth rule conditions as it retrieves the current time. Only transaction start time is available at the time of auth rule evaluation. Use "
	)
	function := func(name string) string {
		return "22N05: Invalid input '" + name + "' for function in auth rule condition."
	}
	parameter := "22N05: Invalid input '$p' for auth rule condition."
	for _, test := range [][2]string{
		{"1 = $p", parameter},
		{"$p.a", parameter},
		{"trim(BOTH 'a' FROM $p)", parameter},
		{"nope($p)", parameter},
		{"$p = EXISTS { (a) }", parameter},
		{"EXISTS { (a) } = $p", subquery},
		{"nope() = COUNT { (a) }", subquery},
		{"COLLECT { MATCH (a) RETURN a } = []", subquery},
		{"(a)-->()", subquery},
		{"exists((a)-->())", subquery},
		{"[(a)-->() | 1] = []", subquery},
		{"RAND() > 0.5", function("RAND")},
		{"'rand()' = nope.fn('nope()')", function("nope.fn")},
		{"nope(rand())", function("nope")},
		{"date() = nope()", function("date")},
		{"date.truncate('day', date()) = 1", function("date")},
		{"datetime.statement() > 1", function("datetime.statement")},
		{"elementId(1) = 1", function("elementId")},
		{"abac.foo.user_attribute('a') = 1", function("abac.foo.user_attribute")},
		{"DATE({timezone: 'UTC'}) = 1", "42NAM: 'DATE({timezone: 'UTC'})'" + clock + "'DATE.transaction('UTC')' instead."},
		{"localtime({timezone: a.b}) = 1", "42NAM: 'localtime({timezone: a.b})'" + clock + "'localtime.transaction()' instead."},
		{"abac.oidc.user_attribute('a', 'b') = 1", "42I13: The procedure or function call does not provide the required number of arguments; expected 1 but got 2. The procedure or function abac.oidc.user_attribute() has the signature: abac.oidc.user_attribute(attributeKey :: STRING) :: ANY."},
		{"abac.native.user_tags('a') = 1", "42I13: The procedure or function call does not provide the required number of arguments; expected 0 but got 1. The procedure or function abac.native.user_tags() has the signature: abac.native.user_tags() :: LIST<STRING>."},
		{"abac.oidc.user_attribute(1) = 1", "22NB1: Type mismatch: expected to be STRING but was 'INTEGER'."},
		{"Abac.Oidc.User_Attribute(toUpper('a')) = ABAC.native.user_tags()", ""},
		{"abac.oidc.user_attribute(abac.oidc.user_attribute('a')) = x", ""},
		{"'rand()' = \"$p\" AND `nope()` = `EXISTS {}`", ""},
		{"date({year: 2020}) > date('2020-01-01') OR datetime({timezone: 'a', year: 1}) = 1", ""},
		{"any(x IN [1] WHERE y = 1) OR reduce(a = 1, x IN [1] | a + x) > 1 OR allReduce(a = 1, x IN [1] | a + x, a > 1)", ""},
		{"CASE WHEN (true) THEN {a: 1} ELSE (a.b) END", ""},
		{"n:A AND a{.*} = ceiling(1)", ""},
		{"count(*) > 1", ""},
		{"count(1) > 1", function("count")},
	} {
		condition, err := ParseAuthRuleCondition(test[0])
		if err == nil {
			err = condition.Check()
		}
		got := ""
		if status := gqlstatus.Of(err); err != nil && status != nil {
			for status.Cause != nil {
				status = status.Cause
			}
			got = status.Code + ": " + status.Message
		} else if err != nil {
			got = err.Error()
		}
		if got != test[1] {
			t.Errorf("%s:\n got %s\nwant %s", test[0], got, test[1])
		}
	}
	for _, text := range []string{"", "(", "true)", "1 2"} {
		if _, err := ParseAuthRuleCondition(text); err == nil {
			t.Errorf("%q is accepted", text)
		}
	}
}

func TestAuthRuleConditionHolds(t *testing.T) {
	user := UserAttributes{Tags: []string{"a"}, Claims: map[string]any{"x": map[string]any{"y": "z"}, "z": "a"}}
	for text, want := range map[string]bool{
		"'a' IN abac.native.user_tags()":                                  true,
		"'b' IN ABAC.NATIVE.user_tags()":                                  false,
		"abac.native . user_tags() = ['a']":                               true,
		"abac.oidc.user_attribute('x').y = 'z'":                           true,
		"abac.oidc.user_attribute(abac.oidc.user_attribute('x').y) = 'a'": true,
		"abac.oidc.user_attribute('nope') IS NULL":                        true,
		"abac.plugin.user_tags() = []":                                    true,
		"date.transaction('UTC') = date('2020-02-03')":                    true,
		"1":                           false,
		"null":                        false,
		"1 / 0 = 1":                   false,
		"x":                           false,
		"count(*) = 1":                false,
		"abac.oidc.user_attribute(1)": false,
	} {
		condition, err := ParseAuthRuleCondition(text)
		if err != nil {
			t.Fatalf("%s: %v", text, err)
		}
		if got := condition.Holds(user, time.Date(2020, 2, 3, 4, 5, 6, 0, time.UTC)); got != want {
			t.Errorf("%s: %v", text, got)
		}
	}
	condition, _ := ParseAuthRuleCondition("'abac.oidc.user_attribute()' = Abac.native.user_tags()")
	if condition.Calls(OIDCUserAttribute) || !condition.Calls(NativeUserTags) {
		t.Error("wrong calls")
	}
}

func TestUserAttributesInQueries(t *testing.T) {
	g := fixture(t)
	for _, call := range []string{"abac.native.user_tags()", "abac.plugin.user_tags()", "abac.oidc.user_attribute('a')"} {
		if err := runErr(t, g, "CYPHER 25 MATCH (n:Nope) RETURN "+call); err == nil || gqlstatus.Of(err).Cause.Code != "42N48" {
			t.Errorf("%s: %v", call, err)
		}
	}
}
