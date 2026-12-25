// Command nrefcmp runs Cypher queries from a file (one per line, blank lines and
// '#' comments ignored) against the in-memory GrafQLite engine and prints one
// normalized result value per query for side-by-side comparison with Neo4j.
package main

import (
	"bufio"
	"fmt"
	"os"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func norm(v any) string {
	if v == nil {
		return "null"
	}
	switch t := v.(type) {
	case bool:
		if t {
			return "true"
		}
		return "false"
	case int64:
		return fmt.Sprintf("%d", t)
	default:
		s := fmt.Sprintf("%v", v)
		return strings.ReplaceAll(s, "\n", "\\n")
	}
}

func main() {
	f, err := os.Open(os.Args[1])
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		g := graph.New()
		q, err := cypher.Parse(line)
		if err != nil {
			fmt.Printf("PARSE-ERR\t%v\n", err)
			continue
		}
		r, err := cypher.Exec(g, q)
		if err != nil {
			fmt.Printf("EXEC-ERR\t%v\n", err)
			continue
		}
		vals := ""
		if len(r.Rows) > 0 && len(r.Rows[0]) > 0 {
			vals = norm(r.Rows[0][0])
		}
		fmt.Printf("%s\n", vals)
	}
}
