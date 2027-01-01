package cypher

import (
	"strings"
	"testing"
)

func TestErrorsOfColonsBetweenLabels(t *testing.T) {
	const (
		types = "The semantics of using colon in the separation of alternative relationship types in conjunction with\n" +
			"the use of variable binding, inlined property predicates, or variable length is no longer supported.\n" +
			"Please separate the relationships types using `"
		is = "Mixing the IS keyword with colon (':') between labels is not allowed. This expression could be expressed as "
	)
	for query, want := range map[string]string{
		"MATCH (n) RETURN n:A|:B": "Label expressions are not allowed to contain '|:'.\n" +
			"If you want to express a disjunction of labels, please use `:A|B` instead (line 1, column 21 (offset: 20))",
		"MATCH (n:A|B|:C) RETURN n":         "Label expressions are not allowed to contain '|:'. (line 1, column 13 (offset: 12))",
		"MATCH ()-[r:A&B|:C]->() RETURN r":  types + ":(A&B)|C` instead. (line 1, column 16 (offset: 15))",
		"MATCH ()-[r:!A|:B]->() RETURN r":   types + ":!A|B` instead. (line 1, column 15 (offset: 14))",
		"MATCH ()-[r IS A|:B]->() RETURN r": types + "IS A|B` instead. (line 1, column 17 (offset: 16))",
		"MATCH (n IS A:B) RETURN n":         is + "IS A&B. (line 1, column 14 (offset: 13))",
		"CREATE (n IS A:B)":                 is + "IS A&B. (line 1, column 15 (offset: 14))",
		"MATCH (n) RETURN n IS A:B:`c d`":   is + "IS A&B&`c d`. (line 1, column 26 (offset: 25))",
	} {
		_, err := Parse(query)
		if err == nil {
			t.Errorf("%s is accepted", query)
			continue
		}
		place, _ := ErrorPlace(err, query)
		if got := strings.TrimPrefix(err.Error()+place, "cypher: "); !strings.HasPrefix(got, want) {
			t.Errorf("%s:\n got %s\nwant %s", query, got, want)
		}
	}
	for _, query := range []string{"MATCH ()-[:A|:B]->() RETURN 1", "MATCH (n:A:B&C) RETURN n", "CREATE (n:A&B:C)"} {
		mustParse(t, query)
	}
}
