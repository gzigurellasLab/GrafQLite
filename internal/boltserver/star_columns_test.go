package boltserver

import (
	"reflect"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
)

// A star with more columns needs the privileges of the same projection with
// all names written out.
func TestPrivilegesOfColumnsAfterStar(t *testing.T) {
	const match = "MATCH (n:Public), (m:Secret) "
	for star, written := range map[string]string{
		"WITH *, 1 AS a RETURN n.p, m.q":                                         "WITH m, n, 1 AS a RETURN n.p, m.q",
		"WITH *, m AS n RETURN n.p":                                              "WITH m, m AS n RETURN n.p",
		"WITH *, m AS o RETURN o.p, n.q":                                         "WITH m, n, m AS o RETURN o.p, n.q",
		"WITH *, head([m]) AS n RETURN n.p":                                      "WITH m, head([m]) AS n RETURN n.p",
		"WITH *, head(collect(m)) AS n RETURN n.p":                               "WITH m, head(collect(m)) AS n RETURN n.p",
		"WITH *, coalesce(null, m) AS n RETURN n.p":                              "WITH m, coalesce(null, m) AS n RETURN n.p",
		"WITH *, [m] AS n UNWIND n AS x RETURN x.p":                              "WITH m, [m] AS n UNWIND n AS x RETURN x.p",
		"WITH *, m AS n SET n.p = 1":                                             "WITH m, m AS n SET n.p = 1",
		"WITH *, coalesce(null, m) AS n SET n.p = 1":                             "WITH m, coalesce(null, m) AS n SET n.p = 1",
		"WITH *, coalesce(null, m) AS n REMOVE n:Public":                         "WITH m, coalesce(null, m) AS n REMOVE n:Public",
		"CALL (*) { WITH *, m AS o RETURN o } RETURN o.p":                        "CALL (m, n) { WITH m, n, m AS o RETURN o } RETURN o.p",
		"RETURN *, coalesce(null, m) AS n NEXT RETURN n.p":                       "RETURN m, coalesce(null, m) AS n NEXT RETURN n.p",
		"RETURN *, m AS n NEXT RETURN n.p":                                       "RETURN m, m AS n NEXT RETURN n.p",
		"CALL { MATCH (x:Public), (y:Secret) RETURN *, x AS z } RETURN z.p, y.q": "CALL { MATCH (x:Public), (y:Secret) RETURN x, y, x AS z } RETURN z.p, y.q",
	} {
		requirements := func(query string) map[privilegeRequirement]bool {
			source := "CYPHER 25 " + match + query
			parsed, err := cypher.Parse(source)
			if err != nil {
				t.Fatalf("%s: %v", source, err)
			}
			set := map[privilegeRequirement]bool{}
			for _, requirement := range queryPrivilegeRequirements(parsed, source, nil) {
				set[requirement] = true
			}
			return set
		}
		if got, want := requirements(star), requirements(written); !reflect.DeepEqual(got, want) {
			t.Errorf("%s:\n got %v\nwant %v", star, got, want)
		}
	}
}
