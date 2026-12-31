package cypher

import "testing"

func TestSplitPrefix(t *testing.T) {
	for query, want := range map[string]struct {
		prefix QueryPrefix
		rest   string
	}{
		"SHOW USERS":           {rest: "SHOW USERS"},
		"cypher SHOW USERS":    {rest: "SHOW USERS"},
		"CYPHER 25 SHOW USERS": {QueryPrefix{Version: "25"}, "SHOW USERS"},
		"CYPHER 5 planner = cost runtime=slotted DROP USER a": {QueryPrefix{Version: "5"}, "DROP USER a"},
		"CYPHER planner=cost CYPHER 25 SHOW USERS":            {QueryPrefix{Version: "25"}, "SHOW USERS"},
		"EXPLAIN CYPHER 25 SHOW USERS":                        {QueryPrefix{Version: "25", Explain: true}, "SHOW USERS"},
		"PROFILE SHOW USERS":                                  {QueryPrefix{Profile: true}, "SHOW USERS"},
	} {
		if prefix, rest, err := SplitPrefix(query); err != nil || prefix != want.prefix || rest != want.rest {
			t.Errorf("%s: got %+v, %q, %v; want %+v, %q", query, prefix, rest, err, want.prefix, want.rest)
		}
	}
	for query, want := range map[string]struct{ message, rest string }{
		"CYPHER 6 SHOW USERS":           {"6 is not a valid option for cypher version. Valid options are: 5, 25", "CYPHER 6 SHOW USERS"},
		"CYPHER foo=bar SHOW USERS":     {"Unsupported options: foo", "SHOW USERS"},
		"CYPHER 25 CYPHER 5 SHOW USERS": {"Can't specify multiple conflicting values for cypher version", "CYPHER 25 CYPHER 5 SHOW USERS"},
	} {
		if _, rest, err := SplitPrefix(query); err == nil || err.Error() != "cypher: "+want.message || rest != want.rest {
			t.Errorf("%s: got %q, %v; want %q", query, rest, err, want)
		}
	}
}
