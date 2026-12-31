package cypher

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
)

// The results were observed on Neo4j 2026.11.
func TestSelectedNames(t *testing.T) {
	for _, test := range []struct{ command, version, names, rest string }{
		{"SHOW SETTINGS", "25", "all", ""},
		{"SHOW SETTINGS YIELD name", "25", "all", "YIELD name"},
		{"SHOW SETTINGS []", "25", "all", ""},
		{"SHOW SETTING 'a' YIELD name", "25", "[a]", "YIELD name"},
		{`SHOW SETTINGS 'YIELD', "WHERE" WHERE name = 'x'`, "25", "[YIELD WHERE]", "WHERE name = 'x'"},
		{"SHOW TRANSACTIONS ['b', 'a', 'b'] YIELD *", "5", "[b a]", "YIELD *"},
		{"SHOW TRANSACTIONS '';", "5", "[]", ""},
		{"SHOW TRANSACTIONS $ids", "5", "[x y]", ""},
		{"SHOW TRANSACTIONS null", "25", "[<nil>]", ""},
		{"SHOW TRANSACTIONS [null, 'a']", "25", "[<nil> a]", ""},
	} {
		names, rest, err := SelectedNames(test.command, Params{CypherVersionParam: test.version, "ids": []any{"x", "y"}})
		got := fmt.Sprint(names)
		if names == nil {
			got = "all"
		}
		if err != nil || got != test.names || rest != test.rest {
			t.Errorf("%s: %s, %q, %v; want %s, %q", test.command, got, rest, err, test.names, test.rest)
		}
	}
	const list, item = "Expected a string or a list of strings, but got: ", "Expected a string, but got: "
	for _, test := range []struct{ command, version, message, input, wanted string }{
		{"SHOW SETTINGS 1", "25", list + "Long(1)", "1", "STRING or LIST<STRING>"},
		{"SHOW SETTINGS [1.5, 'a']", "25", item + "Double(1.500000e+00)", "1.5", "STRING"},
		{"SHOW SETTINGS date('2020-01-01')", "25", list + "2020-01-01", "2020-01-01", "STRING or LIST<STRING>"},
		{"SHOW TRANSACTIONS null", "5", list + "NO_VALUE", "<null>", "STRING or LIST<STRING>"},
		{"SHOW TRANSACTIONS [null]", "5", item + "NO_VALUE", "<null>", "STRING"},
		{"SHOW TRANSACTIONS {a: 1}", "25", list + "Map{a -> Long(1)}", "{a: 1}", "STRING or LIST<STRING>"},
	} {
		_, _, err := SelectedNames(test.command, Params{CypherVersionParam: test.version})
		if _, ok := err.(*TypeError); !ok || err.Error() != "cypher: "+test.message {
			t.Errorf("%s: %v; want %s", test.command, err, test.message)
			continue
		}
		words := strings.Fields(test.command)
		want := gqlstatus.New("22G03").Because("22N27", test.input, words[0]+" "+words[1], test.wanted)
		if got := gqlstatus.Of(err); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: status %v, want %v", test.command, got, want)
		}
	}
	for _, command := range []string{"SHOW TRANSACTIONS [1", "SHOW TRANSACTIONS missing"} {
		if _, _, err := SelectedNames(command, nil); !IsInputError(err) {
			t.Errorf("%s: %v, want an error of the input", command, err)
		}
	}
}
