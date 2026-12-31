package cypher

import "testing"

func TestPropertyOfAValueThatMayHaveProperties(t *testing.T) {
	g := fixture(t)
	for _, query := range []string{
		"RETURN (localtime('10:00') + null).minute",
		"RETURN (null + time('10:00Z')).minute",
		"CYPHER 25 RETURN ({a: 1} + null).a",
	} {
		if got := run(t, g, query).Rows[0][0]; got != nil {
			t.Errorf("%s gives %v, want null", query, got)
		}
	}
	for _, query := range []string{
		"RETURN ('a' + null).x", "RETURN ([1] + null).x", "RETURN (1 + null).x",
		"RETURN (null - 1).x", "RETURN (1 / null).x",
	} {
		runErr(t, g, query)
	}
}
