package cypher

import "testing"

// A name that is not a plain word is quoted in the text of a value.
func TestNamesAreQuotedInTexts(t *testing.T) {
	g := fixture(t)
	for expression, want := range map[string]string{
		"toString({``: 1, `a b`: 2, `1a`: 3, `a``b`: 4, _x: 5, a1é: 6, 漢: 7})": "{``: 1, `1a`: 3, _x: 5, `a b`: 2, a1é: 6, `a``b`: 4, 漢: 7}",
		"toString([{`a b`: [{`c-d`: 'x y'}]}])":                                "[{`a b`: [{`c-d`: x y}]}]",
	} {
		if got := run(t, g, "CYPHER 25 RETURN "+expression).Rows[0][0]; got != want {
			t.Errorf("%s = %v, want %s", expression, got, want)
		}
	}
	const created = "CYPHER 25 CREATE (n:`M z`)-[r:`T t`]->(m:é) RETURN "
	if row := run(t, g, created+"toString(n), toString(r), toString(m)").Rows[0]; row[0] != "(:`M z`)" || row[1] != "[:`T t`]" || row[2] != "(:é)" {
		t.Errorf("texts of elements: %v", row)
	}
}
