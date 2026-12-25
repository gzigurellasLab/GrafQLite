package cypher

import (
	"fmt"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func TestTCKProbe(t *testing.T) {
	g := graph.New()
	cases := []struct{ name, q string }{
		{"L6 bool", "WITH true AS list, 0 AS idx\nRETURN list[idx]"},
		{"L6 int", "WITH 123 AS list, 0 AS idx\nRETURN list[idx]"},
	}
	for _, c := range cases {
		p, err := Parse(c.q)
		if err != nil {
			fmt.Printf("%-12s PARSE-ERR: %v\n", c.name, err)
			continue
		}
		r, err := Exec(g, p)
		if err != nil {
			fmt.Printf("%-12s EXEC-ERR: %v  [OK for TCK]\n", c.name, err)
			continue
		}
		val := "<no rows>"
		if len(r.Rows) > 0 && len(r.Rows[0]) > 0 {
			val = fmt.Sprintf("%#v", r.Rows[0][0])
		}
		fmt.Printf("%-12s SUCCESS value=%s  [BAD for TCK]\n", c.name, val)
	}
}
