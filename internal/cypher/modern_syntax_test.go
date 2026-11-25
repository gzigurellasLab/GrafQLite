package cypher

import (
	"archive/zip"
	"bufio"
	"bytes"
	"compress/gzip"
	"compress/zlib"
	"context"
	"encoding/base64"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gzigurella/GrafQLite/internal/graph"
	"github.com/gzigurella/GrafQLite/internal/storage"
	neo4j "github.com/neo4j/neo4j-go-driver/v5/neo4j"
)

func TestModernQueryPrefixesAndClauses(t *testing.T) {
	for _, invalid := range []string{
		`EXPLAIN PROFILE RETURN 1`,
		`PROFILE EXPLAIN RETURN 1`,
		`EXPLAIN EXPLAIN RETURN 1`,
		`PROFILE PROFILE RETURN 1`,
	} {
		if _, err := Parse(invalid); err == nil {
			t.Errorf("query accepted duplicate or conflicting plan prefixes: %s", invalid)
		}
	}

	g := graph.New()
	q, err := Parse(`CYPHER 25 runtime=slotted planner=cost FOR x IN [1,2,3] FILTER x > 1 RETURN toString(x) || "!" ORDER BY x OFFSET 0`)
	if err != nil {
		t.Fatal(err)
	}
	if q.Explain || q.CypherVersion != "25" || q.Options["runtime"] != "slotted" {
		t.Fatalf("prefix metadata = %+v", q)
	}
	res, err := Exec(g, q)
	if err != nil {
		t.Fatal(err)
	}
	if got := col(res, 0); !reflect.DeepEqual(got, []any{"2!", "3!"}) {
		t.Fatalf("modern pipeline = %#v", got)
	}

	for _, source := range []string{
		`CYPHER 25 FOR x IN [1,2,3] FILTER x > 1 RETURN x ORDER BY x`,
		`CYPHER 25 FOR x IN [1,2,3] FILTER WHERE x > 1 RETURN x ORDER BY x`,
	} {
		result, err := Exec(g, mustParse(t, source))
		if err != nil {
			t.Fatalf("%s: %v", source, err)
		}
		if got, want := col(result, 0), []any{int64(2), int64(3)}; !reflect.DeepEqual(got, want) {
			t.Errorf("%s => %#v, want %#v", source, got, want)
		}
	}

	res, err = Exec(g, mustParse(t, `CYPHER 25 LET x = 2 LET y = x + 1 RETURN y`))
	if err != nil {
		t.Fatal(err)
	}
	if got := col(res, 0); !reflect.DeepEqual(got, []any{int64(3)}) {
		t.Fatalf("LET = %#v", got)
	}
	res, err = Exec(g, mustParse(t, `CYPHER 25 WITH 2 AS seed LET doubled = seed * 2, incremented = seed + 1 RETURN doubled, incremented`))
	if err != nil {
		t.Fatal(err)
	}
	if got, want := res.Rows, [][]any{{int64(4), int64(3)}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("parallel LET bindings = %#v, want %#v", got, want)
	}
	if _, err := Exec(g, mustParse(t, `CYPHER 25 LET seed = 2, doubled = seed * 2 RETURN doubled`)); err == nil || !strings.Contains(err.Error(), `variable "seed" not defined`) {
		t.Fatalf("same-clause LET binding was visible to a sibling expression: %v", err)
	}

	res, err = ExecParams(g, mustParse(t, `WITH $label AS base CREATE (n:$(toString(base) || "X")) RETURN labels(n)`), Params{"label": "A"})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(res.Rows[0][0], []any{"AX"}) {
		t.Fatalf("expression dynamic label = %#v", res.Rows)
	}
}

func TestCypher25MapComprehensions(t *testing.T) {
	g := graph.New()
	cases := []struct {
		query string
		want  any
	}{
		{`CYPHER 25 RETURN {k: v IN {a: 1, b: 2} | k: v * 10}`, map[string]any{"a": int64(10), "b": int64(20)}},
		{`CYPHER 25 RETURN {v IN [1, 2, 3] WHERE v > 1 | toString(v): v * 2}`, map[string]any{"2": int64(4), "3": int64(6)}},
		{`CYPHER 25 RETURN {k: v IN {a: 1, b: 2} WHERE k = 'b' | k: v}`, map[string]any{"b": int64(2)}},
		{`CYPHER 25 RETURN {v IN [1, 2, 3] | 'same': v}`, map[string]any{"same": int64(3)}},
		{`CYPHER 25 RETURN {v IN [] | toString(v): v}`, map[string]any{}},
	}
	for _, tc := range cases {
		result, err := Exec(g, mustParse(t, tc.query))
		if err != nil {
			t.Errorf("%s: %v", tc.query, err)
			continue
		}
		if got := result.Rows[0][0]; !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s => %#v, want %#v", tc.query, got, tc.want)
		}
	}

	shadow, err := Exec(g, mustParse(t, `CYPHER 25 WITH 'outer' AS v RETURN {v IN [1] | 'inside': v}, v`))
	if err != nil {
		t.Fatal(err)
	}
	if got, want := shadow.Rows[0], []any{map[string]any{"inside": int64(1)}, "outer"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("comprehension scope = %#v, want %#v", got, want)
	}

	for _, query := range []string{
		`RETURN {v IN [1] | 'k': v}`,
		`CYPHER 5 RETURN {v IN [1] | 'k': v}`,
	} {
		if _, err := Exec(g, mustParse(t, query)); err == nil || !strings.Contains(err.Error(), "requires Cypher 25") {
			t.Errorf("%s should require Cypher 25, got %v", query, err)
		}
	}
	if _, err := Exec(g, mustParse(t, `CYPHER 25 RETURN {v IN 1 | 'k': v}`)); err == nil {
		t.Fatal("expected a type error for a non-list comprehension source")
	}
	if _, err := Exec(g, mustParse(t, `CYPHER 25 RETURN {k: v IN [1] | k: v}`)); err == nil {
		t.Fatal("expected a type error for a non-map comprehension source")
	}
	nullInput, err := Exec(g, mustParse(t, `CYPHER 25 RETURN {k: v IN null | k: v}`))
	if err != nil || len(nullInput.Rows) != 1 || nullInput.Rows[0][0] != nil {
		t.Fatalf("null map-comprehension input = %#v, err=%v", nullInput, err)
	}
	if _, err := Exec(g, mustParse(t, `CYPHER 25 RETURN {v IN [1] | v: v}`)); err == nil {
		t.Fatal("expected a type error for a non-string key")
	}
	for _, malformed := range []string{
		`CYPHER 25 RETURN {v IN [1] 'key': v}`,
		`CYPHER 25 RETURN {k: v IN {a: 1} | k v}`,
	} {
		if _, err := Parse(malformed); err == nil {
			t.Errorf("accepted malformed map comprehension %q", malformed)
		}
	}
	for _, invalid := range []string{
		`CYPHER 25 RETURN {v IN [1] WHERE v | 'k': v}`,
		`CYPHER 25 RETURN {v IN [1] WHERE v / 0 > 1 | 'k': v}`,
		`CYPHER 25 RETURN {v IN [1] | 1 / 0: v}`,
		`CYPHER 25 RETURN {v IN [1] | 'k': 1 / 0}`,
		`CYPHER 25 RETURN {v IN 1 / 0 | 'k': v}`,
	} {
		if _, err := Exec(g, mustParse(t, invalid)); err == nil {
			t.Errorf("expected runtime error for %q", invalid)
		}
	}
}

func TestCypher25PathSelectorsExecuteByEndpointPartition(t *testing.T) {
	g := graph.New()
	start, err := g.AddNode([]string{"Start"}, graph.Properties{"name": "start"})
	if err != nil {
		t.Fatal(err)
	}
	mid, err := g.AddNode([]string{"Mid"}, graph.Properties{"name": "mid"})
	if err != nil {
		t.Fatal(err)
	}
	destD, err := g.AddNode([]string{"Target"}, graph.Properties{"name": "D"})
	if err != nil {
		t.Fatal(err)
	}
	destE, err := g.AddNode([]string{"Target"}, graph.Properties{"name": "E"})
	if err != nil {
		t.Fatal(err)
	}
	for _, edge := range [][2]uint64{{start, destD}, {start, destD}, {start, mid}, {mid, destD}, {start, destE}, {mid, destE}} {
		if _, err := g.AddRel("R", edge[0], edge[1], nil); err != nil {
			t.Fatal(err)
		}
	}
	run := func(selector string) *Result {
		t.Helper()
		query := `CYPHER 25 MATCH p = ` + selector + ` (s:Start)-[:R]->+(t:Target) RETURN t.name, length(p) ORDER BY t.name, length(p)`
		result, err := Exec(g, mustParse(t, query))
		if err != nil {
			t.Fatalf("%s: %v", selector, err)
		}
		return result
	}
	assertLengths := func(selector string, want []int64) {
		t.Helper()
		result := run(selector)
		got := make([]int64, len(result.Rows))
		for index, row := range result.Rows {
			got[index] = row[1].(int64)
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s path lengths = %v, want %v (rows: %#v)", selector, got, want, result.Rows)
		}
	}
	assertLengths("SHORTEST 1", []int64{1, 1})
	assertLengths("ALL SHORTEST", []int64{1, 1, 1})
	assertLengths("SHORTEST 2", []int64{1, 1, 1, 2})
	assertLengths("SHORTEST 2 GROUPS", []int64{1, 1, 2, 1, 2})
	assertLengths("SHORTEST GROUP", []int64{1, 1, 1})
	assertLengths("SHORTEST 2 PATHS", []int64{1, 1, 1, 2})
	assertLengths("SHORTEST 2 PATHS GROUPS", []int64{1, 1, 2, 1, 2})
	assertLengths("ANY SHORTEST PATHS", []int64{1, 1})
	if got := len(run("ALL").Rows); got != 5 {
		t.Errorf("ALL returned %d paths, want every matching path", got)
	}
	parameterized, err := ExecParams(g, mustParse(t, `CYPHER 25 MATCH p = SHORTEST $k (s:Start)-[:R]->+(t:Target) RETURN t.name, length(p) ORDER BY t.name, length(p)`), Params{"k": int64(2)})
	if err != nil || parameterized.RowCount() != 4 {
		t.Errorf("parameterized SHORTEST k = %#v, err=%v; want four ranked paths", parameterized, err)
	}
	for _, invalidCount := range []any{int64(0), int64(-1), float64(2)} {
		if _, err := ExecParams(g, mustParse(t, `CYPHER 25 MATCH p = SHORTEST $k (s:Start)-[:R]->+(t:Target) RETURN p`), Params{"k": invalidCount}); err == nil {
			t.Errorf("SHORTEST accepted invalid parameter count %#v", invalidCount)
		}
	}
	if got := len(run("ANY").Rows); got != 2 {
		t.Errorf("ANY returned %d rows, want one reachable path per endpoint", got)
	}
	if got := len(run("ANY 2").Rows); got != 4 {
		t.Errorf("ANY 2 returned %d rows, want up to two paths per endpoint", got)
	}
	if _, err := Exec(g, mustParse(t, `CYPHER 5 MATCH SHORTEST 1 (s:Start)-[:R]->+(t:Target) RETURN t`)); err == nil {
		t.Error("Cypher 5 accepted Cypher 25 path selector syntax")
	}
	qpp, err := Exec(g, mustParse(t, `CYPHER 25 MATCH p = SHORTEST 1 ((s:Start)-[:R]->(t:Target)){1,2} RETURN length(p)`))
	if err != nil || qpp.RowCount() != 2 {
		t.Errorf("shortest selection over a quantified path = %#v, err=%v; want one path per target", qpp, err)
	}
	for _, malformed := range []string{
		`CYPHER 25 MATCH SHORTEST 0 (s)-[:R]->+(t) RETURN t`,
		`CYPHER 25 MATCH SHORTEST 1.5 (s)-[:R]->+(t) RETURN t`,
		`CYPHER 25 MATCH ALL FOO`,
		`CYPHER 25 MATCH p = SHORTEST 1 (s)-[:R]->+(t), q = ALL SHORTEST (x)-[:S]->+(y) RETURN p, q`,
	} {
		if _, err := Parse(malformed); err == nil {
			t.Errorf("malformed path selector accepted: %s", malformed)
		}
	}
}

func TestLegacyShortestPathFunctionsParseAndExecute(t *testing.T) {
	g := graph.New()
	start, err := g.AddNode([]string{"Start"}, graph.Properties{"name": "start"})
	if err != nil {
		t.Fatal(err)
	}
	middle, err := g.AddNode([]string{"Middle"}, graph.Properties{"name": "middle"})
	if err != nil {
		t.Fatal(err)
	}
	target, err := g.AddNode([]string{"Target"}, graph.Properties{"name": "target"})
	if err != nil {
		t.Fatal(err)
	}
	for _, edge := range [][2]uint64{{start, target}, {start, target}, {start, middle}, {middle, target}} {
		if _, err := g.AddRel("R", edge[0], edge[1], nil); err != nil {
			t.Fatal(err)
		}
	}
	for _, test := range []struct {
		name string
		want int
	}{
		{name: "shortestPath chooses one shortest path", want: 1},
		{name: "allShortestPaths returns all shortest paths", want: 2},
	} {
		t.Run(test.name, func(t *testing.T) {
			selector := "shortestPath"
			if strings.HasPrefix(test.name, "allShortestPaths") {
				selector = "allShortestPaths"
			}
			query := `MATCH p = ` + selector + `((s:Start)-[:R*]->(t:Target)) RETURN t.name, length(p)`
			parsed, err := Parse(query)
			if err != nil {
				t.Fatalf("parse legacy path selector %q: %v", query, err)
			}
			pattern := parsed.Clauses[0].(MatchClause).Patterns[0]
			wantSelector := "ANY_SHORTEST"
			if selector == "allShortestPaths" {
				wantSelector = "ALL_SHORTEST"
			}
			if pattern.PathVar != "p" || pattern.PathSelector != wantSelector || pattern.PathSelectorCount != 1 {
				t.Fatalf("legacy path selector AST = %#v, want path variable p and selector %s", pattern, wantSelector)
			}
			result, err := Exec(g, parsed)
			if err != nil {
				t.Fatalf("execute legacy path selector: %v", err)
			}
			if result.RowCount() != test.want {
				t.Fatalf("%s rows = %#v, want %d shortest paths", selector, result.Rows, test.want)
			}
			for _, row := range result.Rows {
				if row[0] != "target" || row[1] != int64(1) {
					t.Errorf("%s returned non-shortest or wrong-target row %#v", selector, row)
				}
			}
		})
	}
	for _, malformed := range []string{
		`MATCH shortestPath(1) RETURN 1`,
		`MATCH allShortestPaths((s)-[:R*]->(t) RETURN 1`,
		`MATCH somePath((s)-[:R*]->(t)) RETURN 1`,
	} {
		if _, err := Parse(malformed); err == nil {
			t.Errorf("malformed or unsupported legacy path selector accepted: %s", malformed)
		}
	}
}

func TestPathSelectorAcrossConsecutiveQuantifiedPathSegments(t *testing.T) {
	g := graph.New()
	for _, statement := range []string{
		`CREATE (:Start {id: 's'}), (:Middle {id: 'x'}), (:Middle {id: 'y'}), (:End {id: 't'})`,
		`MATCH (s:Start {id: 's'}), (x:Middle {id: 'x'}), (y:Middle {id: 'y'}), (t:End {id: 't'}) CREATE (s)-[:R]->(x), (x)-[:R]->(y), (x)-[:S]->(t), (y)-[:S]->(t)`,
	} {
		if _, err := Exec(g, mustParse(t, statement)); err != nil {
			t.Fatal(err)
		}
	}
	query := `CYPHER 25 MATCH p = SHORTEST 1 (s:Start) ((a)-[:R]->(b)){1,2} ((c)-[:S]->(d)){1,2} (t:End) RETURN length(p), [n IN nodes(p) | n.id]`
	result, err := Exec(g, mustParse(t, query))
	if err != nil {
		t.Fatal(err)
	}
	want := [][]any{{int64(2), []any{"s", "x", "t"}}}
	if !reflect.DeepEqual(result.Rows, want) {
		t.Fatalf("shortest result across consecutive quantified segments = %#v, want %#v", result.Rows, want)
	}
}

func TestShortestSelectorUsesSubpathPredicateBeforeSelection(t *testing.T) {
	g := graph.New()
	for _, statement := range []string{
		`CREATE (:Start {id: 's'}), (:Middle {id: 'x'}), (:Middle {id: 'y'}), (:End {id: 't'})`,
		`MATCH (s:Start {id: 's'}), (x:Middle {id: 'x'}), (y:Middle {id: 'y'}), (t:End {id: 't'}) CREATE (s)-[:R]->(t), (s)-[:R]->(x), (x)-[:R]->(y), (y)-[:R]->(t)`,
	} {
		if _, err := Exec(g, mustParse(t, statement)); err != nil {
			t.Fatal(err)
		}
	}
	query := `CYPHER 25 MATCH p = SHORTEST 1 (q = (s:Start)-[:R]->+(t:End) WHERE length(q) > 2) RETURN length(p)`
	result, err := Exec(g, mustParse(t, query))
	if err != nil {
		t.Fatal(err)
	}
	want := [][]any{{int64(3)}}
	if !reflect.DeepEqual(result.Rows, want) {
		t.Fatalf("shortest path after subpath pre-filter = %#v, want %#v", result.Rows, want)
	}
	explained, err := Exec(g, mustParse(t, "EXPLAIN "+query))
	if err != nil {
		t.Fatal(err)
	}
	shortest := findPlanOperatorByType(explained.Plan, "StatefulShortestPath(All)")
	if shortest == nil || !strings.Contains(fmt.Sprint(shortest["args"]), "`q` =") || !strings.Contains(fmt.Sprint(shortest["args"]), "length(q) > 2") {
		t.Fatalf("EXPLAIN omitted subpath predicate from shortest-path details: %#v", explained.Plan)
	}
	profiled, err := Exec(g, mustParse(t, "PROFILE "+query))
	if err != nil {
		t.Fatal(err)
	}
	shortestProfile := findPlanOperatorByType(profiled.Profile, "StatefulShortestPath(All)")
	if shortestProfile == nil || shortestProfile["rows"] != int64(1) || !strings.Contains(fmt.Sprint(shortestProfile["args"]), "length(q) > 2") {
		t.Fatalf("PROFILE shortest-path operator omitted output rows or subpath filter: %#v", profiled.Profile)
	}
	if _, err := Exec(g, mustParse(t, `CYPHER 25 MATCH SHORTEST 1 (q = (s:Start)-[:R]->+(t:End) WHERE length(q) > 2) RETURN q`)); err == nil {
		t.Fatal("subpath variable escaped its parenthesized predicate scope")
	}
	if _, err := Exec(g, mustParse(t, `CYPHER 25 MATCH (q:Start) MATCH SHORTEST 1 (q = (s:Start)-[:R]->+(t:End)) RETURN 1`)); err == nil {
		t.Fatal("subpath variable redeclared an existing query binding")
	}
}

func TestShortestSelectorFiltersQuantifiedPathBeforeSelection(t *testing.T) {
	g := graph.New()
	for _, statement := range []string{
		`CREATE (:Start {id: 's'}), (:Middle {id: 'x'}), (:Middle {id: 'y'}), (:End {id: 't'})`,
		`MATCH (s:Start {id: 's'}), (x:Middle {id: 'x'}), (y:Middle {id: 'y'}), (t:End {id: 't'}) CREATE (s)-[:R]->(t), (s)-[:R]->(x), (x)-[:R]->(y), (y)-[:R]->(t)`,
	} {
		if _, err := Exec(g, mustParse(t, statement)); err != nil {
			t.Fatal(err)
		}
	}
	query := `CYPHER 25 MATCH p = SHORTEST 1 (q = (s:Start) ((a)-[:R]->(b)){1,3} (t:End) WHERE length(q) > 2) RETURN length(p)`
	result, err := Exec(g, mustParse(t, query))
	if err != nil {
		t.Fatal(err)
	}
	want := [][]any{{int64(3)}}
	if !reflect.DeepEqual(result.Rows, want) {
		t.Fatalf("shortest quantified path after subpath pre-filter = %#v, want %#v", result.Rows, want)
	}
	if _, err := Exec(g, mustParse(t, `CYPHER 25 MATCH (q:Start) MATCH SHORTEST 1 (q = (s:Start) ((a)-[:R]->(b)){1,3} (t:End)) RETURN 1`)); err == nil {
		t.Fatal("quantified subpath variable redeclared an existing query binding")
	}
}

func TestBoundShortestPathSearchGuidesExpansionFromTarget(t *testing.T) {
	g := graph.New()
	start, err := g.AddNode([]string{"Start"}, graph.Properties{"name": "start"})
	if err != nil {
		t.Fatal(err)
	}
	deadEnds := make([]uint64, 48)
	for index := range deadEnds {
		deadEnds[index], err = g.AddNode([]string{"DeadEnd"}, graph.Properties{"number": int64(index)})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := g.AddRel("R", start, deadEnds[index], nil); err != nil {
			t.Fatal(err)
		}
	}
	middle, err := g.AddNode([]string{"Middle"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	target, err := g.AddNode([]string{"Target"}, graph.Properties{"name": "target"})
	if err != nil {
		t.Fatal(err)
	}
	for _, edge := range [][2]uint64{{start, target}, {start, target}, {start, middle}, {middle, target}} {
		if _, err := g.AddRel("R", edge[0], edge[1], nil); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := g.AddRel("R", middle, start, nil); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		selector string
		wantRows int
	}{
		{selector: "SHORTEST 1", wantRows: 1},
		{selector: "ANY SHORTEST", wantRows: 1},
		{selector: "ALL SHORTEST", wantRows: 2},
		{selector: "SHORTEST GROUPS", wantRows: 2},
	} {
		t.Run(test.selector, func(t *testing.T) {
			query := `CYPHER 25 MATCH (s:Start), (t:Target) MATCH p = ` + test.selector + ` (s)-[:R]->+(t) RETURN length(p)`
			result, err := Exec(g, mustParse(t, query))
			if err != nil || result.RowCount() != test.wantRows {
				t.Fatalf("bound %s = %#v, err=%v; want %d rows", test.selector, result, err, test.wantRows)
			}
			for _, row := range result.Rows {
				if row[0] != int64(1) {
					t.Errorf("bound %s returned non-shortest length: %#v", test.selector, row)
				}
			}
		})
	}
	for _, test := range []struct {
		name    string
		pattern string
	}{
		{name: "incoming", pattern: `(t)<-[:R]-+(s)`},
		{name: "bounded-hops", pattern: `(s)-[:R]->{1,3}(t)`},
	} {
		t.Run(test.name, func(t *testing.T) {
			query := `CYPHER 25 MATCH (s:Start), (t:Target) MATCH p = ALL SHORTEST ` + test.pattern + ` RETURN length(p)`
			result, err := Exec(g, mustParse(t, query))
			if err != nil || result.RowCount() != 2 {
				t.Fatalf("bound shortest %s = %#v, err=%v; want two tied paths", test.name, result, err)
			}
			for _, row := range result.Rows {
				if row[0] != int64(1) {
					t.Errorf("bound shortest %s returned non-shortest length: %#v", test.name, row)
				}
			}
		})
	}
	for _, test := range []struct {
		selector string
		want     []int64
	}{
		{selector: "SHORTEST 2", want: []int64{1, 1}},
		{selector: "SHORTEST 2 GROUPS", want: []int64{1, 1, 2}},
		{selector: "SHORTEST 3 GROUPS", want: []int64{1, 1, 2, 3, 3}},
		{selector: "SHORTEST 3 ACYCLIC GROUPS", want: []int64{1, 1, 2}},
	} {
		t.Run(test.selector, func(t *testing.T) {
			query := `CYPHER 25 MATCH (s:Start), (t:Target) MATCH p = ` + test.selector + ` (s)-[:R]->+(t) RETURN length(p) ORDER BY length(p)`
			result, err := Exec(g, mustParse(t, query))
			if err != nil || result.RowCount() != len(test.want) {
				t.Fatalf("bound %s = %#v, err=%v; want lengths %#v", test.selector, result, err, test.want)
			}
			for index, row := range result.Rows {
				if row[0] != test.want[index] {
					t.Errorf("bound %s row %d length = %#v, want %d", test.selector, index, row[0], test.want[index])
				}
			}
			fallbackQuery := `CYPHER 25 MATCH (s:Start), (t:Target) MATCH p = ` + test.selector + ` (s)-[r:R WHERE true]->+(t) RETURN length(p) ORDER BY length(p)`
			fallback, err := Exec(g, mustParse(t, fallbackQuery))
			if err != nil || !reflect.DeepEqual(fallback.Rows, result.Rows) {
				t.Errorf("bound %s target-guided rows %#v differ from exhaustive fallback %#v (err=%v)", test.selector, result.Rows, fallback.Rows, err)
			}
		})
	}
	rankedProfile, err := Exec(g, mustParse(t, `PROFILE CYPHER 25 MATCH (s:Start), (t:Target) MATCH p = SHORTEST 2 GROUPS (s)-[:R]->+(t) RETURN p`))
	if err != nil || rankedProfile.RowCount() != 3 {
		t.Fatalf("PROFILE bound SHORTEST 2 GROUPS = %#v, err=%v", rankedProfile, err)
	}
	if hits, ok := rankedProfile.Profile["dbHits"].(int64); !ok || hits >= int64(len(deadEnds)*2) {
		t.Fatalf("target-guided ranked shortest dbHits = %#v, want below %d", rankedProfile.Profile["dbHits"], len(deadEnds)*2)
	}
	zeroLength, err := g.AddNode([]string{"ZeroStart", "ZeroTarget"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	zero, err := Exec(g, mustParse(t, `CYPHER 25 MATCH (s:ZeroStart), (t:ZeroTarget) MATCH p = ALL SHORTEST (s)-[:R*0..3]->(t) RETURN length(p)`))
	if err != nil || zero.RowCount() != 1 || zero.Rows[0][0] != int64(0) {
		t.Fatalf("bound zero-length shortest path for node %d = %#v, err=%v; want one empty path", zeroLength, zero, err)
	}
	// Relationship predicates need the completed relationship-group binding and
	// therefore continue through the ordinary matcher instead of the guide.
	filtered, err := Exec(g, mustParse(t, `CYPHER 25 MATCH (s:Start), (t:Target) MATCH p = ALL SHORTEST (s)-[r:R WHERE r.enabled = true]->+(t) RETURN p`))
	if err != nil || filtered.RowCount() != 0 {
		t.Fatalf("bound shortest path with an inline relationship predicate = %#v, err=%v", filtered, err)
	}
	profiled, err := Exec(g, mustParse(t, `PROFILE CYPHER 25 MATCH (s:Start), (t:Target) MATCH p = ALL SHORTEST (s)-[:R]->+(t) RETURN p`))
	if err != nil || profiled.RowCount() != 2 {
		t.Fatalf("PROFILE bound shortest paths = %#v, err=%v", profiled, err)
	}
	if hits, ok := profiled.Profile["dbHits"].(int64); !ok || hits >= int64(len(deadEnds)*2) {
		t.Fatalf("target-guided shortest search dbHits = %#v, want below %d", profiled.Profile["dbHits"], len(deadEnds)*2)
	}
}

func TestUnsupportedRuntimeIsNotSilentlyIgnored(t *testing.T) {
	for _, runtime := range []string{"parallel", "interpreted"} {
		query := mustParse(t, `CYPHER 5 runtime=`+runtime+` RETURN 1`)
		if _, err := Exec(graph.New(), query); err == nil || !strings.Contains(err.Error(), `unsupported runtime "`+runtime+`"`) {
			t.Errorf("runtime=%s was accepted or silently ignored: %v", runtime, err)
		}
	}
	if _, err := Exec(graph.New(), mustParse(t, `CYPHER 5 runtime=slotted RETURN 1`)); err != nil {
		t.Fatalf("Community slotted runtime rejected: %v", err)
	}
	if _, err := Exec(graph.New(), mustParse(t, `CYPHER 5 runtime=pipelined RETURN 1`)); err != nil {
		t.Fatalf("pipelined runtime rejected: %v", err)
	}
}

func TestCypher25QueryClausesRejectCypher5(t *testing.T) {
	for _, clause := range []string{
		`LET x = 1 RETURN x`,
		`FOR x IN [1] RETURN x`,
		`FILTER true RETURN 1`,
		`RETURN 1 AS value NEXT RETURN value`,
		`FINISH`,
		`MATCH (n) NODETACH DELETE n`,
		`UNWIND [1] AS x WITH ALL x RETURN x`,
		`UNWIND [1] AS x CALL (x) { RETURN x AS value } IN CONCURRENT TRANSACTIONS DISJOINT BY NONE RETURN value`,
	} {
		if _, err := Exec(graph.New(), mustParse(t, `CYPHER 5 `+clause)); err == nil || !strings.Contains(err.Error(), "requires Cypher 25") {
			t.Errorf("Cypher 5 accepted Cypher 25 clause %q: %v", clause, err)
		}
		if _, err := Exec(graph.New(), mustParse(t, `CYPHER 25 `+clause)); err != nil {
			t.Errorf("Cypher 25 rejected clause %q: %v", clause, err)
		}
	}
}

func TestCypher25DisjointByIsVersionGated(t *testing.T) {
	for _, strategy := range []string{"NONE", "AUTO", "(x)"} {
		query := `UNWIND [1] AS x CALL { WITH x RETURN x AS value } ` +
			`IN CONCURRENT TRANSACTIONS DISJOINT BY ` + strategy + ` RETURN value`
		if _, err := Exec(graph.New(), mustParse(t, `CYPHER 25 `+query)); err != nil {
			t.Errorf("Cypher 25 rejected DISJOINT BY %s: %v", strategy, err)
		}
		if _, err := Exec(graph.New(), mustParse(t, `CYPHER 5 `+query)); err == nil || !strings.Contains(err.Error(), "requires Cypher 25") {
			t.Errorf("Cypher 5 accepted DISJOINT BY %s: %v", strategy, err)
		}
	}
}

func TestCypher25NextPassesReturnTableToNextQueryPart(t *testing.T) {
	tests := []struct {
		name  string
		query string
		want  [][]any
	}{
		{
			name:  "renamed columns and ordering",
			query: `CYPHER 25 UNWIND [3, 1, 2] AS value RETURN value AS n NEXT RETURN n * 10 AS scaled ORDER BY scaled`,
			want:  [][]any{{int64(10)}, {int64(20)}, {int64(30)}},
		},
		{
			name:  "aggregation over previous result table",
			query: `CYPHER 25 UNWIND [2, 1, 2, 1, 2] AS value RETURN value AS n NEXT RETURN n, count(*) AS occurrences ORDER BY n`,
			want:  [][]any{{int64(1), int64(2)}, {int64(2), int64(3)}},
		},
		{
			name:  "union arms share the next input table",
			query: `CYPHER 25 UNWIND [1, 2] AS n RETURN n NEXT RETURN n AS value UNION ALL RETURN n + 10 AS value`,
			want:  [][]any{{int64(1)}, {int64(2)}, {int64(11)}, {int64(12)}},
		},
		{
			name:  "next after union receives the combined table",
			query: `CYPHER 25 RETURN 1 AS n UNION ALL RETURN 2 AS n NEXT RETURN n * 10 AS value ORDER BY value`,
			want:  [][]any{{int64(10)}, {int64(20)}},
		},
		{
			name:  "next after union resets scope to union output",
			query: `CYPHER 25 RETURN 1 AS n UNION ALL RETURN 2 AS n NEXT RETURN n + 3 AS n NEXT RETURN n * 2 AS value ORDER BY value`,
			want:  [][]any{{int64(8)}, {int64(10)}},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			result, err := Exec(graph.New(), mustParseT(t, test.query))
			if err != nil {
				t.Fatalf("execute NEXT query: %v", err)
			}
			if !reflect.DeepEqual(result.Rows, test.want) {
				t.Fatalf("NEXT result = %#v, want %#v", result.Rows, test.want)
			}
		})
	}
}

func TestCypher25NextAfterUnionValidatesCombinedOutputScope(t *testing.T) {
	query := mustParseT(t, `CYPHER 25 RETURN 1 AS n UNION ALL RETURN 2 AS n NEXT RETURN missing`)
	if _, err := Exec(graph.New(), query); err == nil || !strings.Contains(err.Error(), "missing") {
		t.Fatalf("NEXT after UNION accepted an undefined variable: %v", err)
	}
}

func TestCypher25NextAfterUnionAppearsInExplainAndProfile(t *testing.T) {
	query := `CYPHER 25 RETURN 1 AS n UNION ALL RETURN 2 AS n NEXT RETURN n * 10 AS value`
	for _, prefix := range []string{"EXPLAIN ", "PROFILE "} {
		result, err := Exec(graph.New(), mustParseT(t, prefix+query))
		if err != nil {
			t.Fatalf("%squery: %v", prefix, err)
		}
		plan := result.Plan
		if prefix == "PROFILE " {
			plan = result.Profile
		}
		if plan == nil || findPlanOperatorByType(plan, "Apply") == nil {
			t.Fatalf("%splan omits sequential query part: %#v", prefix, plan)
		}
	}
}

func TestBuildPlanRetainsSequentialQueryAfterUnion(t *testing.T) {
	query := mustParseT(t, `CYPHER 25 RETURN 1 AS n UNION ALL RETURN 2 AS n NEXT CREATE (:Applied {value: n}) RETURN n`)
	plan := BuildPlan(query)
	if plan.NextQuery == nil || !plan.NextQuery.HasWrite() || !plan.HasWrite() || !plan.HasReturn() {
		t.Fatalf("logical plan dropped sequential continuation semantics: %#v", plan)
	}
	if rendered := plan.String(); !strings.Contains(rendered, "NEXT") || !strings.Contains(rendered, "CREATE") {
		t.Fatalf("logical plan string omits sequential continuation: %q", rendered)
	}
}

func TestCypher25NextUnionEvaluatesItsPrefixOnceAndForksTheTable(t *testing.T) {
	query := `CYPHER 25 CREATE (:NextUnionPrefix) RETURN 1 AS n NEXT RETURN n AS value UNION ALL RETURN n AS value`
	want := [][]any{{int64(1)}, {int64(1)}}
	explainGraph := graph.New()
	explained, err := Exec(explainGraph, mustParseT(t, "EXPLAIN "+query))
	if err != nil || findPlanOperatorByType(explained.Plan, "UnionAll") == nil {
		t.Fatalf("EXPLAIN NEXT UNION = %#v, err=%v", explained, err)
	}
	if explainGraph.NodeCount() != 0 {
		t.Fatal("EXPLAIN executed the side-effecting prefix before NEXT")
	}
	for _, prefix := range []string{"", "PROFILE "} {
		g := graph.New()
		result, err := Exec(g, mustParseT(t, prefix+query))
		if err != nil {
			t.Fatalf("%sexecute sequential UNION: %v", prefix, err)
		}
		if !reflect.DeepEqual(result.Rows, want) {
			t.Fatalf("%sNEXT UNION rows = %#v, want %#v", prefix, result.Rows, want)
		}
		if prefix == "PROFILE " && result.Profile == nil {
			t.Fatal("PROFILE NEXT UNION did not produce a plan")
		}
		if prefix == "PROFILE " {
			create := findPlanOperatorByType(result.Profile, "Create")
			if create == nil || create["rows"] != int64(1) {
				t.Fatalf("PROFILE omitted the single execution of the pre-NEXT CREATE: %#v", create)
			}
		}
		if got := g.NodeCount(); got != 1 {
			t.Fatalf("%sprefix before NEXT UNION ran %d times, want exactly once", prefix, got)
		}
	}
}

func TestCypher25NextResolvesReturnedEntitiesInFollowingMatch(t *testing.T) {
	g := graph.New()
	person, err := g.AddNode([]string{"Person"}, map[string]any{"name": "Ada"})
	if err != nil {
		t.Fatal(err)
	}
	book, err := g.AddNode([]string{"Book"}, map[string]any{"title": "Graphs"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.AddRel("WROTE", person, book, nil); err != nil {
		t.Fatal(err)
	}
	query := `CYPHER 25 MATCH (p:Person) RETURN p AS author NEXT MATCH (author)-[:WROTE]->(b:Book) RETURN author.name AS author, b.title AS title`
	result, err := Exec(g, mustParseT(t, query))
	if err != nil {
		t.Fatalf("execute sequential MATCH: %v", err)
	}
	want := [][]any{{"Ada", "Graphs"}}
	if !reflect.DeepEqual(result.Rows, want) {
		t.Fatalf("NEXT MATCH rows = %#v, want %#v", result.Rows, want)
	}
}

func TestCypher25NextValidatesQueryPartBoundariesAndScope(t *testing.T) {
	for _, query := range []string{
		`CYPHER 25 NEXT RETURN 1`,
		`CYPHER 25 RETURN 1 NEXT`,
		`CYPHER 25 RETURN 1 NEXT NEXT RETURN 2`,
	} {
		if _, err := Parse(query); err == nil {
			t.Errorf("invalid sequential query was accepted: %s", query)
		}
	}
	if _, err := Exec(graph.New(), mustParseT(t, `CYPHER 25 UNWIND [1] AS old RETURN old AS current NEXT RETURN old`)); err == nil {
		t.Fatal("NEXT query part could reference a variable omitted from the preceding result table")
	}
}

func TestCypher25ExplicitAllQuantifierPreservesDuplicates(t *testing.T) {
	for _, query := range []string{
		`CYPHER 25 UNWIND [1, 1, 2] AS value RETURN ALL value ORDER BY value`,
		`CYPHER 25 UNWIND [1, 1, 2] AS value WITH ALL value RETURN value ORDER BY value`,
	} {
		result, err := Exec(graph.New(), mustParse(t, query))
		if err != nil {
			t.Fatalf("%s: %v", query, err)
		}
		if got, want := col(result, 0), []any{int64(1), int64(1), int64(2)}; !reflect.DeepEqual(got, want) {
			t.Errorf("%s => %#v, want %#v", query, got, want)
		}
	}
	legacy := mustParse(t, `CYPHER 25 RETURN all(value IN [1, 2] WHERE value > 0)`)
	result, err := Exec(graph.New(), legacy)
	if err != nil || !reflect.DeepEqual(result.Rows, [][]any{{true}}) {
		t.Fatalf("all() predicate was confused with the ALL quantifier: %#v, %v", result, err)
	}
}

func TestOffsetIsSkipSynonymAndPrecedesLimit(t *testing.T) {
	for _, source := range []string{
		`UNWIND [1, 2, 3, 4] AS n RETURN n ORDER BY n OFFSET 1 LIMIT 2`,
		`UNWIND [1, 2, 3, 4] AS n RETURN n ORDER BY n SKIP 1 LIMIT 2`,
	} {
		result, err := Exec(graph.New(), mustParse(t, source))
		if err != nil {
			t.Fatalf("%s: %v", source, err)
		}
		if got := col(result, 0); !reflect.DeepEqual(got, []any{int64(2), int64(3)}) {
			t.Errorf("%s => %#v, want [2 3]", source, got)
		}
	}
	for _, source := range []string{
		`RETURN 1 SKIP 0 OFFSET 0`,
		`RETURN 1 OFFSET 0 SKIP 0`,
		`RETURN 1 LIMIT 1 OFFSET 0`,
		`RETURN 1 OFFSET 0 LIMIT 1 OFFSET 0`,
	} {
		if _, err := Parse(source); err == nil {
			t.Errorf("invalid pagination order was accepted: %s", source)
		}
	}
}

func TestCypher25StandaloneOrderAndPageClauses(t *testing.T) {
	g := graph.New()
	tests := []struct {
		query string
		want  []any
	}{
		{`CYPHER 25 FOR x IN [3, 1, 2] ORDER BY x RETURN x`, []any{int64(1), int64(2), int64(3)}},
		{`CYPHER 25 FOR x IN [3, 1, 2] OFFSET 1 LIMIT 1 RETURN x`, []any{int64(1)}},
		{`CYPHER 25 FOR x IN [3, 1, 2] ORDER BY x DESC OFFSET 1 LIMIT 1 RETURN x`, []any{int64(2)}},
	}
	for _, test := range tests {
		result, err := Exec(g, mustParse(t, test.query))
		if err != nil {
			t.Fatalf("%s: %v", test.query, err)
		}
		if got := col(result, 0); !reflect.DeepEqual(got, test.want) {
			t.Errorf("%s => %#v, want %#v", test.query, got, test.want)
		}
	}
	cypher5 := mustParse(t, `CYPHER 5 FOR x IN [1] ORDER BY x RETURN x`)
	if _, err := Exec(g, cypher5); err == nil || !strings.Contains(err.Error(), "requires Cypher 25") {
		t.Errorf("Cypher 5 accepted standalone ORDER BY: %v", err)
	}
	if _, err := Parse(`CYPHER 25 FOR x IN [1] LIMIT 1 OFFSET 0 RETURN x`); err == nil {
		t.Error("LIMIT before OFFSET was accepted")
	}
}

func TestCypher25ConditionalQueryChoosesFirstMatchingBranch(t *testing.T) {
	queries := []struct {
		query string
		want  [][]any
	}{
		{`CYPHER 25 WHEN false THEN { RETURN "first" AS value } WHEN true THEN { RETURN "second" AS value } ELSE { RETURN "else" AS value }`, [][]any{{"second"}}},
		{`CYPHER 25 WHEN false THEN { RETURN 1 AS value } ELSE { RETURN 3 AS value }`, [][]any{{int64(3)}}},
		{`CYPHER 25 WHEN true THEN RETURN "direct" AS value`, [][]any{{"direct"}}},
		{`CYPHER 25 WHEN false THEN RETURN 1 AS value ELSE RETURN 4 AS value`, [][]any{{int64(4)}}},
		{`CYPHER 25 WHEN true THEN { RETURN 5 AS value UNION ALL RETURN 6 AS value } ELSE { RETURN 0 AS value }`, [][]any{{int64(5)}, {int64(6)}}},
		{`CYPHER 25 { WHEN true THEN RETURN 5 AS value } UNION ALL { WHEN true THEN RETURN 6 AS value }`, [][]any{{int64(5)}, {int64(6)}}},
		{`CYPHER 25 WHEN null THEN { RETURN 1 AS value }`, nil},
	}
	for _, test := range queries {
		query := mustParse(t, test.query)
		result, err := Exec(graph.New(), query)
		if err != nil {
			t.Fatalf("execute %q: %v", test.query, err)
		}
		if !reflect.DeepEqual(result.Rows, test.want) {
			t.Errorf("%q rows = %#v, want %#v", test.query, result.Rows, test.want)
		}
	}
	if _, err := Exec(graph.New(), mustParse(t, `CYPHER 5 WHEN true THEN { RETURN 1 AS value }`)); err == nil || !strings.Contains(err.Error(), "requires Cypher 25") {
		t.Fatalf("Cypher 5 conditional query error = %v", err)
	}
	perRow := mustParse(t, `CYPHER 25 UNWIND [false, true] AS flag WHEN flag THEN { RETURN "yes" AS value } ELSE { RETURN "no" AS value }`)
	result, err := Exec(graph.New(), perRow)
	if err != nil || !reflect.DeepEqual(result.Rows, [][]any{{"no"}, {"yes"}}) {
		t.Fatalf("row-correlated conditional query = %#v, err=%v", result, err)
	}
	correlated := mustParse(t, `CYPHER 25 UNWIND [1, 2] AS age CALL (age) { WHEN age > 1 THEN { RETURN "older" AS band } ELSE { RETURN "younger" AS band } } RETURN band ORDER BY band`)
	result, err = Exec(graph.New(), correlated)
	if err != nil || !reflect.DeepEqual(result.Rows, [][]any{{"older"}, {"younger"}}) {
		t.Fatalf("conditional CALL subquery = %#v, err=%v", result, err)
	}
	star := mustParse(t, `CYPHER 25 UNWIND [true] AS condition WHEN condition THEN { RETURN 9 AS selected } ELSE { RETURN 0 AS selected } RETURN *`)
	result, err = Exec(graph.New(), star)
	if err != nil || !reflect.DeepEqual(result.Columns, []string{"selected"}) || !reflect.DeepEqual(result.Rows, [][]any{{int64(9)}}) {
		t.Fatalf("conditional output scope for RETURN * = %#v, err=%v", result, err)
	}
	nested := mustParse(t, `CYPHER 25 RETURN EXISTS { WHEN true THEN { RETURN 1 AS value } ELSE { RETURN 2 AS value } } AS found, COUNT { WHEN false THEN { RETURN 1 AS value } ELSE { RETURN 2 AS value } } AS n, COLLECT { WHEN true THEN { RETURN 7 AS value } ELSE { RETURN 8 AS value } } AS values`)
	result, err = Exec(graph.New(), nested)
	if err != nil || !reflect.DeepEqual(result.Rows, [][]any{{true, int64(1), []any{int64(7)}}}) {
		t.Fatalf("conditional subquery expressions = %#v, err=%v", result, err)
	}
	if _, err := Exec(graph.New(), mustParse(t, `CYPHER 25 RETURN COLLECT { WHEN true THEN { RETURN 1 AS a, 2 AS b } } AS values`)); err == nil || !strings.Contains(err.Error(), "exactly one column") {
		t.Fatalf("multi-column COLLECT subquery error = %v", err)
	}
	if _, err := Exec(graph.New(), mustParse(t, `CYPHER 25 WHEN true THEN { RETURN 1 AS x } ELSE { RETURN 1 AS y }`)); err == nil || !strings.Contains(err.Error(), "same columns") {
		t.Fatalf("conditional branches with different columns error = %v", err)
	}
	writeGraph := graph.New()
	writeQuery := mustParse(t, `CYPHER 25 WHEN true THEN { CREATE (n:Conditional {value: 7}) RETURN n.value AS value } ELSE { RETURN 0 AS value }`)
	if _, err := Exec(writeGraph, writeQuery); err != nil {
		t.Fatalf("conditional write: %v", err)
	}
	if got := writeGraph.NodeCount(); got != 1 {
		t.Fatalf("conditional branch created %d nodes, want 1", got)
	}
	rollbackGraph := graph.New()
	rollbackQuery := mustParse(t, `CYPHER 25 WHEN true THEN { CREATE (:ConditionalRollback) RETURN 1 / 0 AS value } ELSE { RETURN 0 AS value }`)
	if _, err := Exec(rollbackGraph, rollbackQuery); err == nil {
		t.Fatal("conditional branch division by zero unexpectedly succeeded")
	}
	if got := rollbackGraph.NodeCount(); got != 0 {
		t.Fatalf("failed conditional query published %d nodes, want rollback", got)
	}
	noResultGraph := graph.New()
	noResult := mustParse(t, `CYPHER 25 WHEN true THEN CREATE (:ConditionalNoResult) ELSE CREATE (:NotSelected)`)
	if result, err := Exec(noResultGraph, noResult); err != nil || result.RowCount() != 0 {
		t.Fatalf("no-result conditional write = %#v, err=%v", result, err)
	}
	if noResultGraph.NodeCount() != 1 {
		t.Fatalf("no-result conditional write left %d nodes", noResultGraph.NodeCount())
	}
}

func TestFinishTerminatesQueryPartWithoutResultOrLaterWrites(t *testing.T) {
	g := graph.New()
	result, err := Exec(g, mustParse(t, `CYPHER 25 CREATE (:BeforeFinish {value: 1}) FINISH`))
	if err != nil {
		t.Fatal(err)
	}
	if result == nil || len(result.Columns) != 0 || len(result.Rows) != 0 {
		t.Fatalf("FINISH result = %#v, want no projected rows", result)
	}
	stored, err := Exec(g, mustParse(t, `MATCH (n:BeforeFinish) RETURN count(n)`))
	if err != nil || !reflect.DeepEqual(stored.Rows, [][]any{{int64(1)}}) {
		t.Fatalf("write before FINISH = %#v, err=%v", stored, err)
	}

	for _, query := range []string{
		`CYPHER 25 FINISH RETURN 1`,
		`CYPHER 25 FINISH CREATE (:AfterFinish)`,
		`CYPHER 25 FINISH FINISH`,
		`CYPHER 25 FINISH UNION RETURN 1`,
		`CYPHER 25 RETURN 1 FINISH`,
		`CYPHER 25 RETURN 1 UNION FINISH`,
	} {
		if _, err := Parse(query); err == nil {
			t.Errorf("query after FINISH was accepted: %s", query)
		}
	}
	if _, err := Exec(g, mustParse(t, `CYPHER 5 FINISH`)); err == nil || !strings.Contains(err.Error(), "requires Cypher 25") {
		t.Fatalf("Cypher 5 accepted FINISH: %v", err)
	}

	// The executor also treats FINISH as terminal if a caller bypasses Parse.
	manual := &Query{Clauses: []Clause{FinishClause{}, CreateClause{Patterns: []Pattern{{Elements: []PatternElem{NodeElem{Labels: []string{"AfterManualFinish"}}}}}}}}
	if _, err := Exec(g, manual); err != nil {
		t.Fatalf("execute manually constructed FINISH query: %v", err)
	}
	absent, err := Exec(g, mustParse(t, `MATCH (n:AfterManualFinish) RETURN count(n)`))
	if err != nil || !reflect.DeepEqual(absent.Rows, [][]any{{int64(0)}}) {
		t.Fatalf("clause after manually constructed FINISH ran: %#v, err=%v", absent, err)
	}
}

func TestPlannerOptionsAreValidatedAtExecution(t *testing.T) {
	for _, planner := range []string{"cost", "idp", "dp", "COST"} {
		query := mustParse(t, `CYPHER 5 planner=`+planner+` MATCH (n) RETURN count(n)`)
		result, err := Exec(graph.New(), query)
		if err != nil {
			t.Errorf("planner=%s execution: %v", planner, err)
			continue
		}
		if result.RowCount() != 1 || result.Rows[0][0] != int64(0) {
			t.Errorf("planner=%s result = %#v", planner, result.Rows)
		}
	}
	for _, queryText := range []string{
		`CYPHER 5 planner=rule RETURN 1`,
		`CYPHER 5 planner=unknown RETURN 1`,
		`EXPLAIN CYPHER 5 planner=rule MATCH (n) RETURN n`,
	} {
		query := mustParse(t, queryText)
		if _, err := Exec(graph.New(), query); err == nil || !strings.Contains(err.Error(), "unsupported planner") {
			t.Errorf("query %q error = %v, want unsupported planner", queryText, err)
		}
	}
}

func TestValidateQueryOptionsChecksNestedQueries(t *testing.T) {
	tests := []struct {
		name  string
		query *Query
		want  string
	}{
		{name: "nil query"},
		{name: "query without options", query: &Query{}},
		{
			name:  "supported top-level options",
			query: &Query{Options: map[string]string{"planner": "IDP", "runtime": "slotted"}},
		},
		{
			name:  "pipelined runtime",
			query: &Query{Options: map[string]string{"runtime": "PIPELINED"}},
		},
		{
			name:  "unsupported top-level planner",
			query: &Query{Options: map[string]string{"planner": "rule"}},
			want:  "unsupported planner",
		},
		{
			name:  "unsupported runtime",
			query: &Query{Options: map[string]string{"runtime": "parallel"}},
			want:  "unsupported runtime",
		},
		{
			name: "union branches",
			query: &Query{
				UnionLeft: &Query{Options: map[string]string{"planner": "cost"}},
				Union:     &Query{Options: map[string]string{"planner": "unknown"}},
			},
			want: "unsupported planner",
		},
		{
			name:  "invalid left union branch",
			query: &Query{UnionLeft: &Query{Options: map[string]string{"planner": "rule"}}},
			want:  "unsupported planner",
		},
		{
			name:  "next query part",
			query: &Query{NextQuery: &Query{Options: map[string]string{"runtime": "parallel"}}},
			want:  "unsupported runtime",
		},
		{
			name: "subquery clause",
			query: &Query{Clauses: []Clause{
				SubqueryClause{Clauses: []Clause{}},
			}},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := ValidateQueryOptions(test.query)
			if test.want == "" {
				if err != nil {
					t.Fatalf("ValidateQueryOptions() error = %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("ValidateQueryOptions() error = %v, want substring %q", err, test.want)
			}
		})
	}
}

func TestCypher25InsertExecutesWithGQLLabelSyntax(t *testing.T) {
	g := graph.New()
	query := mustParse(t, `CYPHER 25 INSERT (a:Person&Actor {name: "Tom"})-[r:KNOWS]->(b:Person {name: "Ada"}) RETURN labels(a), type(r), labels(b)`)
	if len(query.Clauses) == 0 {
		t.Fatal("INSERT did not produce a clause")
	}
	create, ok := query.Clauses[0].(CreateClause)
	if !ok || !create.Insert {
		t.Fatalf("parsed INSERT clause = %#v", query.Clauses[0])
	}
	result, err := Exec(g, query)
	if err != nil {
		t.Fatalf("execute Cypher 25 INSERT: %v", err)
	}
	want := [][]any{{[]any{"Person", "Actor"}, "KNOWS", []any{"Person"}}}
	if !reflect.DeepEqual(result.Rows, want) {
		t.Fatalf("INSERT result = %#v, want %#v", result.Rows, want)
	}
	if g.NodeCount() != 2 || g.RelCount() != 1 {
		t.Fatalf("INSERT graph counts = nodes:%d relationships:%d", g.NodeCount(), g.RelCount())
	}

	for _, legacy := range []string{
		`INSERT (:Person)`,
		`CYPHER 5 INSERT (:Person&Actor)`,
		`EXPLAIN CYPHER 5 INSERT (:Person&Actor)`,
		`CALL { INSERT (:Person&Actor) RETURN 1 AS n } RETURN n`,
	} {
		if _, err := Exec(graph.New(), mustParse(t, legacy)); err == nil || !strings.Contains(err.Error(), "INSERT requires Cypher 25") {
			t.Errorf("legacy-version INSERT %q error = %v", legacy, err)
		}
	}
	for _, invalid := range []string{
		`CYPHER 25 INSERT (:Person:Actor)`,
		`CYPHER 25 INSERT (:Person|Actor)`,
		`CYPHER 25 INSERT (:$("Person"))`,
		`CYPHER 25 INSERT ()-[:$("KNOWS")]->()`,
	} {
		if _, err := Parse(invalid); err == nil {
			t.Errorf("INSERT accepted CREATE-only syntax %q", invalid)
		}
	}
}

func TestDynamicPropertyKeySetUpdatesAndRemovesNodeAndRelationshipProperties(t *testing.T) {
	g := graph.New()
	if _, err := Exec(g, mustParse(t, `CREATE (n:Person {name: "Ada", age: 36})-[:KNOWS {since: 2020}]->(:Person)`)); err != nil {
		t.Fatal(err)
	}
	updated, err := ExecParams(g, mustParse(t, `CYPHER 5 MATCH (n:Person {name: "Ada"}) SET n[toLower($key)] = $value RETURN n.name, n.age`), Params{"key": "AGE", "value": int64(37)})
	if err != nil || !reflect.DeepEqual(updated.Rows, [][]any{{"Ada", int64(37)}}) {
		t.Fatalf("dynamic node property SET = %#v err=%v", updated, err)
	}
	removed, err := ExecParams(g, mustParse(t, `MATCH (:Person {name: "Ada"})-[r:KNOWS]->() SET r[$key] = null RETURN r[$key]`), Params{"key": "since"})
	if err != nil || !reflect.DeepEqual(removed.Rows, [][]any{{nil}}) {
		t.Fatalf("dynamic relationship property removal = %#v err=%v", removed, err)
	}
	for _, key := range []any{int64(7), nil} {
		if _, err := ExecParams(g, mustParse(t, `MATCH (n:Person {name: "Ada"}) SET n[$key] = "bad"`), Params{"key": key}); err == nil {
			t.Errorf("dynamic property key %#v was accepted", key)
		}
	}
	unchanged, err := Exec(g, mustParse(t, `MATCH (n:Person {name: "Ada"}) RETURN n.age`))
	if err != nil || !reflect.DeepEqual(unchanged.Rows, [][]any{{int64(37)}}) {
		t.Fatalf("invalid dynamic SET changed stored data: %#v err=%v", unchanged, err)
	}
}

func TestCypher25GQLTemporalFunctionAliases(t *testing.T) {
	query := `CYPHER 25 RETURN
		zoned_datetime('2020-05-06T12:30:00+01:00') = datetime('2020-05-06T12:30:00+01:00') AS zonedDateTime,
		local_date_time('2020-05-06T12:30:00') = localdatetime('2020-05-06T12:30:00') AS localDateTime,
		local_datetime('2020-05-06T12:30:00') = localdatetime('2020-05-06T12:30:00') AS localDateTimeGQLAlias,
		local_time('12:30:00') = localtime('12:30:00') AS localTime,
		zoned_time('12:30:00+01:00') = time('12:30:00+01:00') AS zonedTime,
		duration_between(date('2020-01-01'), date('2020-01-03')) = duration.between(date('2020-01-01'), date('2020-01-03')) AS durationBetween`
	result, err := Exec(graph.New(), mustParse(t, query))
	if err != nil {
		t.Fatalf("execute Cypher 25 temporal aliases: %v", err)
	}
	want := []any{true, true, true, true, true, true}
	if result.RowCount() != 1 || !reflect.DeepEqual(result.Rows[0], want) {
		t.Fatalf("temporal alias equivalence = %#v, want %#v", result.Rows, want)
	}

	wantFunctions := map[string]string{
		"zoned_datetime":   "ZONED DATETIME",
		"local_datetime":   "LOCAL DATETIME",
		"local_date_time":  "LOCAL DATETIME",
		"local_time":       "LOCAL TIME",
		"zoned_time":       "ZONED TIME",
		"duration_between": "DURATION",
	}
	for _, function := range RegisteredFunctions() {
		if expectedType, exists := wantFunctions[function.Name]; exists {
			if function.Category != "Temporal" || !strings.Contains(function.Signature, expectedType) || strings.HasSuffix(function.Signature, "(...) :: ANY") {
				t.Errorf("%s catalog entry lacks temporal signature metadata: %+v", function.Name, function)
			}
			delete(wantFunctions, function.Name)
		}
	}
	if len(wantFunctions) != 0 {
		t.Fatalf("GQL temporal aliases missing from SHOW FUNCTIONS registry: %v", wantFunctions)
	}
}

func TestLocalDateTimeGQLAliasIsCypher25Only(t *testing.T) {
	if _, err := Exec(graph.New(), mustParse(t, `CYPHER 5 RETURN local_datetime('2020-05-06T12:30:00')`)); err == nil {
		t.Fatal("local_datetime() was accepted in Cypher 5")
	}
	result, err := Exec(graph.New(), mustParse(t, `CYPHER 25 RETURN local_datetime(null) AS value`))
	if err != nil || result.RowCount() != 1 || result.Rows[0][0] != nil {
		t.Fatalf("local_datetime(null) = %#v, err=%v; want null propagation", result, err)
	}
}

func TestCypher25NamespacedStringFunctions(t *testing.T) {
	query := `CYPHER 25 RETURN string.indexOf('héllo', 'l') AS found,
		string.indexOf('héllo', 'z') AS missing,
		string.join(['one', 'two', 'three'], ', ') AS joined,
		string.regexReplace('hello', 'l.', 'w') AS replaced,
		string.indexOf(null, 'x') AS nullInput`
	result, err := Exec(graph.New(), mustParse(t, query))
	if err != nil {
		t.Fatalf("execute Cypher 25 namespaced string functions: %v", err)
	}
	want := [][]any{{int64(2), int64(-1), "one, two, three", "hewo", nil}}
	if !reflect.DeepEqual(result.Rows, want) {
		t.Fatalf("namespaced string function results = %#v, want %#v", result.Rows, want)
	}
	for _, invalid := range []string{
		`CYPHER 25 RETURN string.indexOf(1, 'x')`,
		`CYPHER 25 RETURN string.join(['ok', 1], ',')`,
		`CYPHER 25 RETURN string.join(['ok'], 1)`,
	} {
		if _, err := Exec(graph.New(), mustParse(t, invalid)); err == nil {
			t.Errorf("namespaced string function accepted invalid argument: %s", invalid)
		}
	}
	seen := map[string]bool{}
	for _, function := range RegisteredFunctions() {
		switch function.Name {
		case "string.indexOf":
			seen[function.Name] = function.Category == "String" && function.Signature == "string.indexOf(input :: STRING, value :: STRING) :: INTEGER"
		case "string.join":
			seen[function.Name] = function.Category == "String" && function.Signature == "string.join(input :: LIST<STRING>, delimiter :: STRING) :: STRING"
		case "string.regexReplace":
			seen[function.Name] = function.Category == "String" && function.Signature == "string.regexReplace(original :: STRING, regex :: STRING, replacement :: STRING) :: STRING"
		}
	}
	for _, name := range []string{"string.indexOf", "string.join", "string.regexReplace"} {
		if !seen[name] {
			t.Errorf("%s missing or inaccurately typed in function registry", name)
		}
	}
}

func TestRegexExpressionsUseNeo4jLookaroundAndCaptureSemantics(t *testing.T) {
	translated, groups := translateJavaRegexGroups(`(?<word>foo)\k<word>`)
	if translated != `(foo)\1` || groups["word"] != 1 {
		t.Fatalf("Java named-group translation = %q, %#v", translated, groups)
	}
	compiled, err := compileCypherRegex(`(?<word>foo)\k<word>`)
	if err != nil {
		t.Fatal(err)
	}
	matched, err := compiled.MatchString("foofoo")
	if err != nil || !matched {
		t.Fatalf("Java named backreference direct match = %t, %v", matched, err)
	}
	query := `CYPHER 25 RETURN 'neo4j' =~ 'neo(?<=neo)4j' AS lookbehind,
		'foofoo' =~ '(?<word>foo)\\k<word>' AS namedBackreference,
		'prefix-neo4j-suffix' =~ 'neo.*' AS rejectsPartialMatch,
		'neo4j' =~ 'neo.*' AS acceptsFullMatch,
		string.regexReplace('abc123', '(?<letters>[a-z]+)([0-9]+)', '${letters}:$2') AS replaced`
	result, err := Exec(graph.New(), mustParse(t, query))
	if err != nil {
		t.Fatalf("execute Java-compatible regular expressions: %v", err)
	}
	want := [][]any{{true, true, false, true, "abc:123"}}
	if !reflect.DeepEqual(result.Rows, want) {
		t.Fatalf("Java-compatible regular expression results = %#v, want %#v", result.Rows, want)
	}
	for _, invalid := range []string{
		`RETURN 'x' =~ '('`,
		`CYPHER 25 RETURN string.regexReplace('x', '(', 'y')`,
	} {
		if _, err := Exec(graph.New(), mustParse(t, invalid)); err == nil {
			t.Errorf("invalid regular expression was accepted: %s", invalid)
		}
	}
}

func TestCypher25ReplaceWithLimit(t *testing.T) {
	query := `CYPHER 25 RETURN
		replace('hello', 'l', 'w', 1) AS one,
		replace('hello', 'l', 'w', 2) AS two,
		replace('hello', 'l', 'w', 0) AS zero,
		replace('hello', 'l', 'w', 10) AS aboveMatches,
		replace('hello', 'x', 'w', 1) AS noMatch,
		replace('hello', 'l', 'w', null) AS nullLimit`
	result, err := Exec(graph.New(), mustParse(t, query))
	if err != nil {
		t.Fatalf("execute replace() with limit: %v", err)
	}
	want := []any{"hewlo", "hewwo", "hello", "hewwo", "hello", nil}
	if result.RowCount() != 1 || !reflect.DeepEqual(result.Rows[0], want) {
		t.Fatalf("replace() with limit = %#v, want %#v", result.Rows, want)
	}
	for _, invalid := range []string{
		`CYPHER 25 RETURN replace('aaa', 'a', 'b', '1')`,
		`CYPHER 25 RETURN replace('aaa', 'a', 'b', -1)`,
	} {
		if _, err := Exec(graph.New(), mustParse(t, invalid)); err == nil {
			t.Errorf("replace() accepted invalid limit: %s", invalid)
		}
	}
	if _, err := Exec(graph.New(), mustParse(t, `RETURN replace('aaa', 'a', 'b', 1)`)); err == nil || !strings.Contains(err.Error(), "only available in Cypher 25") {
		t.Fatalf("four-argument replace() should be gated to Cypher 25, got %v", err)
	}
	legacy, err := Exec(graph.New(), mustParse(t, `RETURN replace('hello', 'l', 'w')`))
	if err != nil || !reflect.DeepEqual(legacy.Rows, [][]any{{"hewwo"}}) {
		t.Fatalf("three-argument replace() changed in Cypher 5: rows=%#v err=%v", legacy.Rows, err)
	}
}

func TestExplainBuildsLogicalPlanWithoutExecutingWrites(t *testing.T) {
	g := graph.New()
	if _, err := Exec(g, mustParse(t, `EXPLAIN RETURN missing.value`)); err == nil {
		t.Fatal("EXPLAIN accepted a query with an undefined variable")
	}
	result, err := Exec(g, mustParse(t, `EXPLAIN CREATE (n:Person {name: "Ada"}) RETURN n.name AS name`))
	if err != nil {
		t.Fatal(err)
	}
	if g.NodeCount() != 0 {
		t.Fatalf("EXPLAIN executed CREATE; graph contains %d nodes", g.NodeCount())
	}
	if result.RowCount() != 0 || !reflect.DeepEqual(result.Columns, []string{"name"}) {
		t.Fatalf("EXPLAIN result columns/rows = %#v / %#v", result.Columns, result.Rows)
	}
	if result.Plan["operatorType"] != "ProduceResults" {
		t.Fatalf("EXPLAIN plan root = %#v", result.Plan)
	}
	children, ok := result.Plan["children"].([]any)
	if !ok || len(children) != 1 {
		t.Fatalf("EXPLAIN plan children = %#v", result.Plan["children"])
	}
	create := findPlanOperatorByType(result.Plan, "Create")
	if create == nil {
		t.Fatalf("EXPLAIN omitted write operator: %#v", result.Plan)
	}
	var checkEstimatedRows func(map[string]any)
	checkEstimatedRows = func(operator map[string]any) {
		args, ok := operator["args"].(map[string]any)
		if !ok || args["EstimatedRows"] != operator["estimatedRows"] {
			t.Errorf("plan operator %q estimated-row argument = %#v, estimatedRows=%#v", operator["operatorType"], args, operator["estimatedRows"])
		}
		if children, ok := operator["children"].([]any); ok {
			for _, child := range children {
				if nested, ok := child.(map[string]any); ok {
					checkEstimatedRows(nested)
				}
			}
		}
	}
	checkEstimatedRows(result.Plan)
	profiled, err := Exec(g, mustParse(t, `PROFILE CREATE (:Profiled) RETURN 1 AS value`))
	if err != nil {
		t.Fatal(err)
	}
	if g.NodeCount() != 1 || profiled.Profile == nil || profiled.Profile["operatorType"] != "ProduceResults" || profiled.Profile["rows"] != int64(1) {
		t.Fatalf("PROFILE execution/metadata = nodes %d profile %#v", g.NodeCount(), profiled.Profile)
	}
	createChild := findPlanOperatorByType(profiled.Profile, "Create")
	if createChild == nil || createChild["dbHits"] != int64(1) {
		t.Fatalf("PROFILE write operator = %#v, want one graph mutation hit", createChild)
	}
	checkEstimatedRows(profiled.Profile)
}

func TestProfileKeepsPreExecutionEstimatesForWriteQueries(t *testing.T) {
	g := graph.New()
	if _, err := Exec(g, mustParse(t, `UNWIND range(1, 11) AS i CREATE (:ProfileEstimate {name: "before-" + toString(i)})`)); err != nil {
		t.Fatal(err)
	}
	profiled, err := Exec(g, mustParse(t, `PROFILE MATCH (n:ProfileEstimate) CREATE (:ProfileEstimate {name: "after"}) RETURN n.name AS name`))
	if err != nil {
		t.Fatal(err)
	}
	if len(profiled.Rows) != 11 || g.NodeCount() != 22 {
		t.Fatalf("PROFILE write execution rows=%#v nodes=%d", profiled.Rows, g.NodeCount())
	}
	scan := findPlanOperatorByType(profiled.Profile, "NodeByLabelScan")
	if scan == nil || scan["estimatedRows"] != float64(11) || scan["rows"] != int64(11) {
		t.Fatalf("PROFILE mixed post-write estimates with executed scan: %#v", profiled.Profile)
	}
}

func TestProfileReportsMeasuredGraphAndPropertyHitsPerOperator(t *testing.T) {
	g := graph.New()
	if _, err := Exec(g, mustParse(t, `CREATE (:Person {name: "Ada", age: 17}), (:Person {name: "Lin", age: 25}), (:Person {name: "Grace", age: 31})`)); err != nil {
		t.Fatal(err)
	}
	profiled, err := Exec(g, mustParse(t, `PROFILE MATCH (n:Person) WHERE n.age > 18 RETURN n.name AS name`))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(profiled.Rows, [][]any{{"Lin"}, {"Grace"}}) {
		t.Fatalf("profiled rows = %#v", profiled.Rows)
	}
	var find func(map[string]any, string) map[string]any
	find = func(operator map[string]any, kind string) map[string]any {
		if operator["operatorType"] == kind {
			return operator
		}
		children, _ := operator["children"].([]any)
		for _, child := range children {
			if nested, ok := child.(map[string]any); ok {
				if found := find(nested, kind); found != nil {
					return found
				}
			}
		}
		return nil
	}
	for _, expected := range []struct {
		operator string
		hits     int64
	}{{"NodeByLabelScan", 4}, {"Filter", 3}, {"Projection", 2}} {
		operator := find(profiled.Profile, expected.operator)
		if operator == nil || operator["dbHits"] != expected.hits {
			t.Errorf("PROFILE %s dbHits = %#v, want %d", expected.operator, operator, expected.hits)
		}
	}
	reusedProperty, err := Exec(g, mustParse(t, `PROFILE MATCH (n:Person) WHERE n.age > 18 RETURN n.age AS age`))
	if err != nil {
		t.Fatal(err)
	}
	filter := find(reusedProperty.Profile, "Filter")
	projection := find(reusedProperty.Profile, "Projection")
	if filter == nil || filter["dbHits"] != int64(3) || projection == nil || projection["dbHits"] != int64(0) {
		t.Fatalf("PROFILE counted a cached property read twice: Filter=%#v Projection=%#v", filter, projection)
	}
	if _, err := Exec(g, mustParse(t, `CREATE (:Person {name: "Node A"})-[:KNOWS]->(:Person {name: "Node B"})`)); err != nil {
		t.Fatal(err)
	}
	aggregate, err := Exec(g, mustParse(t, `PROFILE MATCH ()-[r:KNOWS]->() RETURN count(r) AS relationships`))
	if err != nil {
		t.Fatal(err)
	}
	if aggregate.Rows[0][0] != int64(1) || len(aggregate.OperatorMeasurements) != 2 || aggregate.OperatorMeasurements[0].DBHits == 0 || aggregate.Profile["dbHits"] == nil {
		t.Fatalf("PROFILE fast-path aggregate omitted execution measurements: %#v", aggregate)
	}
}

func TestProfilePropertyReadAccountingBranches(t *testing.T) {
	var nilContext *EvalCtx
	nilContext.resetProfiledPropertyReads()
	nilContext.retainProfiledPropertyReads(nil)
	(&EvalCtx{}).resetProfiledPropertyReads()
	dbHits := &atomic.Int64{}
	tracker := &profiledPropertyReadTracker{seen: make(map[profiledPropertyRead]struct{})}
	ctx := NewEvalCtx(graph.New(), Params{
		profileDBHitsParam:         dbHits,
		profiledPropertyReadsParam: tracker,
	})
	node := &graph.Node{ID: 1}
	relationship := &graph.Relationship{ID: 1}
	ctx.recordEntityPropertyRead(node, "name")
	ctx.recordEntityPropertyRead(node, "name")
	ctx.recordEntityPropertyRead(node, "age")
	ctx.recordEntityPropertyRead(relationship, "since")
	ctx.recordEntityPropertyRead(relationship, "since")
	if got := dbHits.Load(); got != 3 {
		t.Fatalf("deduplicated node/relationship property reads = %d, want 3", got)
	}
	ctx.recordEntityPropertyRead("not an entity", "value")
	if got := dbHits.Load(); got != 4 {
		t.Fatalf("non-entity property read hits = %d, want 4", got)
	}
	withoutProfile := NewEvalCtx(graph.New(), nil)
	withoutProfile.recordEntityPropertyRead(node, "name")
	withoutTracker := &EvalCtx{dbHits: dbHits}
	withoutTracker.recordEntityPropertyRead(node, "name")
	otherGraph := NewEvalCtx(graph.New(), Params{profileDBHitsParam: dbHits, profiledPropertyReadsParam: tracker})
	otherGraph.recordEntityPropertyRead(node, "name")
	if got := dbHits.Load(); got != 6 {
		t.Fatalf("fallback and cross-graph profile property read hits = %d, want 6", got)
	}

	retainedGraph := graph.New()
	retainedNode := &graph.Node{ID: 10}
	removedNode := &graph.Node{ID: 11}
	retainedRel := &graph.Relationship{ID: 12}
	retainedTracker := &profiledPropertyReadTracker{seen: make(map[profiledPropertyRead]struct{})}
	retainedHits := &atomic.Int64{}
	retainedCtx := NewEvalCtx(retainedGraph, Params{profileDBHitsParam: retainedHits, profiledPropertyReadsParam: retainedTracker})
	retainedCtx.recordEntityPropertyRead(retainedNode, "name")
	retainedCtx.recordEntityPropertyRead(removedNode, "name")
	retainedCtx.recordEntityPropertyRead(retainedRel, "since")
	retainedCtx.retainProfiledPropertyReads([]row{{"nested": []any{map[string]any{"n": retainedNode}, PathValue{retainedRel}}}})
	retainedCtx.recordEntityPropertyRead(retainedNode, "name")
	retainedCtx.recordEntityPropertyRead(retainedRel, "since")
	retainedCtx.recordEntityPropertyRead(removedNode, "name")
	if got := retainedHits.Load(); got != 4 {
		t.Fatalf("retained-row property cache hits = %d, want 4", got)
	}
	retainedCtx.retainProfiledPropertyReads([]row{{"n": retainedNode}})
	retainedCtx.recordEntityPropertyRead(retainedRel, "since")
	retainedCtx.retainProfiledPropertyReads(nil)
	retainedCtx.recordEntityPropertyRead(retainedNode, "name")
	if got := retainedHits.Load(); got != 6 {
		t.Fatalf("pruned property cache hits = %d, want 6", got)
	}
}

func TestLoadCSVWithHeaders(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "people.csv")
	if err := os.WriteFile(path, []byte("name|age\nAlice|30\nBob|25\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	q := mustParse(t, `LOAD CSV WITH HEADERS FROM $file FIELDTERMINATOR "|" AS row RETURN row.name AS name, row.age AS age ORDER BY name`)
	res, err := ExecParams(graph.New(), q, Params{"file": path})
	if err != nil {
		t.Fatal(err)
	}
	if got := col(res, 0); !reflect.DeepEqual(got, []any{"Alice", "Bob"}) {
		t.Fatalf("CSV names = %#v", got)
	}
	if got := col(res, 1); !reflect.DeepEqual(got, []any{"30", "25"}) {
		t.Fatalf("CSV ages = %#v", got)
	}
	metadata, err := ExecParams(graph.New(), mustParse(t, `LOAD CSV WITH HEADERS FROM $file FIELDTERMINATOR "|" AS row RETURN file(), linenumber(), row.name`), Params{"file": path})
	if err != nil {
		t.Fatalf("LOAD CSV file/line metadata: %v", err)
	}
	wantMetadata := [][]any{{path, int64(2), "Alice"}, {path, int64(3), "Bob"}}
	if !reflect.DeepEqual(metadata.Rows, wantMetadata) {
		t.Fatalf("LOAD CSV file/line metadata = %#v, want %#v", metadata.Rows, wantMetadata)
	}
	projectedMetadata, err := ExecParams(graph.New(), mustParse(t, `LOAD CSV WITH HEADERS FROM $file FIELDTERMINATOR "|" AS row WITH row RETURN file(), linenumber()`), Params{"file": path})
	if err != nil || !reflect.DeepEqual(projectedMetadata.Rows, [][]any{{path, int64(2)}, {path, int64(3)}}) {
		t.Fatalf("LOAD CSV metadata did not survive WITH: %#v err=%v", projectedMetadata.Rows, err)
	}
	withoutCSV, err := Exec(graph.New(), mustParse(t, `RETURN file(), linenumber()`))
	if err != nil || !reflect.DeepEqual(withoutCSV.Rows, [][]any{{nil, nil}}) {
		t.Fatalf("LOAD CSV metadata outside context = %#v err=%v, want nulls", withoutCSV.Rows, err)
	}
}

func TestLoadCSVEmptyFieldsAreNullAndFieldTerminatorFollowsAlias(t *testing.T) {
	path := filepath.Join(t.TempDir(), "empty-fields.csv")
	if err := os.WriteFile(path, []byte("name¦empty¦missing\nAlice¦¦x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	query := mustParse(t, `LOAD CSV WITH HEADERS FROM $file AS row FIELDTERMINATOR '¦' RETURN row.name, row.empty, row.missing`)
	result, err := ExecParams(graph.New(), query, Params{"file": path})
	if err != nil {
		t.Fatal(err)
	}
	want := [][]any{{"Alice", nil, "x"}}
	if !reflect.DeepEqual(result.Rows, want) {
		t.Fatalf("LOAD CSV header row = %#v, want %#v", result.Rows, want)
	}

	query = mustParse(t, `LOAD CSV FROM $file AS row FIELDTERMINATOR '¦' RETURN row`)
	result, err = ExecParams(graph.New(), query, Params{"file": path})
	if err != nil {
		t.Fatal(err)
	}
	want = [][]any{{[]any{"name", "empty", "missing"}}, {[]any{"Alice", nil, "x"}}}
	if !reflect.DeepEqual(result.Rows, want) {
		t.Fatalf("LOAD CSV list rows = %#v, want %#v", result.Rows, want)
	}
}

func TestLoadCSVLegacyBackslashQuoteEscapingAndConfig(t *testing.T) {
	const setting = "db.import.csv.legacy_quote_escaping"
	entry := findDBMSConfigEntry(t, setting)
	originalValue := entry.value
	t.Cleanup(func() { entry.value = originalValue })

	valid, message := checkConfigValue(setting, "true")
	if !valid || message != "requires restart" {
		t.Fatalf("true config validation = %v, %q", valid, message)
	}
	valid, message = checkConfigValue(setting, "false")
	if !valid || message != "requires restart" {
		t.Fatalf("false config validation = %v, %q", valid, message)
	}
	if valid, _ := checkConfigValue(setting, "sometimes"); valid {
		t.Fatal("CSV quote escaping accepted a non-boolean setting value")
	}

	path := filepath.Join(t.TempDir(), "quoted.csv")
	contents := "name\n\"The \\\"Symbol\\\"\"\n\"The \"\"Symbol\"\"\"\n\"C:\\tmp\\file\"\n"
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	query := mustParse(t, `LOAD CSV WITH HEADERS FROM $file AS row RETURN row.name ORDER BY row.name`)
	result, err := ExecParams(graph.New(), query, Params{"file": path})
	want := [][]any{{`C:\tmp\file`}, {`The "Symbol"`}, {`The "Symbol"`}}
	if err != nil || !reflect.DeepEqual(result.Rows, want) {
		t.Fatalf("LOAD CSV with default legacy quote escaping = %#v err=%v, want %#v", result, err, want)
	}

	settings := ConfigurationSettingsResult([]string{setting})
	if len(settings.Rows) != 1 || settings.Rows[0][1] != "true" || settings.Rows[0][2] != false || settings.Rows[0][3] != "true" {
		t.Fatalf("CSV quote escaping setting row = %#v", settings.Rows)
	}
	if err := setDBMSConfigValue(setting, "false"); err == nil || !strings.Contains(err.Error(), "is not dynamic") {
		t.Fatalf("static CSV quote escaping setting was mutable at runtime: %v", err)
	}
	entry.value = "false" // Simulate the startup value loaded from a static server configuration.
	if _, err := ExecParams(graph.New(), query, Params{"file": path}); err == nil {
		t.Fatal("LOAD CSV accepted backslash-escaped quotes when legacy escaping is disabled")
	}
	rfcPath := filepath.Join(t.TempDir(), "rfc.csv")
	if err := os.WriteFile(rfcPath, []byte("name\n\"The \"\"Symbol\"\"\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	rfcResult, err := ExecParams(graph.New(), query, Params{"file": rfcPath})
	if err != nil || !reflect.DeepEqual(rfcResult.Rows, [][]any{{`The "Symbol"`}}) {
		t.Fatalf("LOAD CSV with RFC doubled-quote escaping and legacy mode disabled = %#v err=%v", rfcResult, err)
	}
}

func TestLoadCSVLegacyQuoteEscapingDefaultsOnWhenSettingIsUnregistered(t *testing.T) {
	original := dbmsConfigEntries
	filtered := make([]dbmsConfigEntry, 0, len(original))
	for _, entry := range original {
		if !strings.EqualFold(entry.name, "db.import.csv.legacy_quote_escaping") {
			filtered = append(filtered, entry)
		}
	}
	dbmsConfigEntries = filtered
	t.Cleanup(func() { dbmsConfigEntries = original })
	if !legacyCSVQuoteEscapingEnabled() {
		t.Fatal("LOAD CSV did not retain Neo4j's default backslash-quote escaping when the setting registry entry was absent")
	}
}

func findDBMSConfigEntry(t *testing.T, name string) *dbmsConfigEntry {
	t.Helper()
	for index := range dbmsConfigEntries {
		if strings.EqualFold(dbmsConfigEntries[index].name, name) {
			return &dbmsConfigEntries[index]
		}
	}
	t.Fatalf("configuration setting %q is not registered", name)
	return nil
}

func TestLegacyCSVQuoteEscapingReaderStreamsDelimitedRecords(t *testing.T) {
	input := "\"The \\\"Symbol\\\"\"§\"A \"\"quoted\"\" value\"§C:\\temp\r\nline§\"last\""
	want := "\"The \"\"Symbol\"\"\"§\"A \"\"quoted\"\" value\"§C:\\temp\r\nline§\"last\""
	reader := newLegacyCSVQuoteEscapingReader(strings.NewReader(input), '§')
	if count, err := reader.Read(nil); count != 0 || err != nil {
		t.Fatalf("zero-length reader call = %d, %v", count, err)
	}
	var got strings.Builder
	buffer := make([]byte, 1)
	for {
		count, err := reader.Read(buffer)
		got.Write(buffer[:count])
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	if got.String() != want {
		t.Fatalf("transformed CSV = %q, want %q", got.String(), want)
	}
	parsed := csv.NewReader(strings.NewReader(got.String()))
	parsed.Comma = '§'
	parsed.FieldsPerRecord = -1
	if record, err := parsed.Read(); err != nil || !reflect.DeepEqual(record, []string{`The "Symbol"`, `A "quoted" value`, `C:\temp`}) {
		t.Fatalf("parsed transformed CSV record = %#v err=%v", record, err)
	}
	if record, err := parsed.Read(); err != nil || !reflect.DeepEqual(record, []string{"line", "last"}) {
		t.Fatalf("parsed following CSV record = %#v err=%v", record, err)
	}
}

type failingCSVReader struct {
	remaining []byte
}

func (r *failingCSVReader) Read(destination []byte) (int, error) {
	if len(r.remaining) == 0 {
		return 0, errors.New("CSV source read failed")
	}
	count := copy(destination, r.remaining)
	r.remaining = r.remaining[count:]
	return count, nil
}

func TestLegacyCSVQuoteEscapingReaderPropagatesSourceErrors(t *testing.T) {
	for _, input := range []string{`"cell\`, `"cell"`} {
		reader := newLegacyCSVQuoteEscapingReader(&failingCSVReader{remaining: []byte(input)}, ',')
		if _, err := io.ReadAll(reader); err == nil || !strings.Contains(err.Error(), "CSV source read failed") {
			t.Fatalf("read error for %q = %v", input, err)
		}
	}
}

func TestLoadCSVParserRejectsMalformedClauses(t *testing.T) {
	for _, query := range []string{
		`LOAD LOAD FROM "people.csv" AS row RETURN row`,
		`LOAD CSV WITH COLUMNS FROM "people.csv" AS row RETURN row`,
		`LOAD CSV "people.csv" AS row RETURN row`,
		`LOAD CSV FROM AS row RETURN row`,
		`LOAD CSV FROM "people.csv" FIELDTERMINATOR AS row RETURN row`,
		`LOAD CSV FROM "people.csv"`,
		`LOAD CSV FROM "people.csv" AS RETURN row`,
		`LOAD CSV FROM "people.csv" AS 42 RETURN row`,
	} {
		t.Run(query, func(t *testing.T) {
			if _, err := Parse(query); err == nil {
				t.Fatal("malformed LOAD CSV clause unexpectedly parsed")
			}
		})
	}
}

func TestLoadCSVStaticallyRejectsInvalidURLAndFieldTerminatorTypes(t *testing.T) {
	for _, query := range []string{
		`LOAD CSV FROM 42 AS row RETURN row`,
		`LOAD CSV FROM "people.csv" FIELDTERMINATOR '::' AS row RETURN row`,
	} {
		t.Run(query, func(t *testing.T) {
			if _, err := Exec(graph.New(), mustParse(t, query)); err == nil {
				t.Fatal("statically invalid LOAD CSV argument unexpectedly compiled")
			}
		})
	}
	// Parameter values remain runtime-checked because they are not available
	// to query compilation; the same validator still rejects them on execution.
	if _, err := ExecParams(graph.New(), mustParse(t, `LOAD CSV FROM $url AS row RETURN row`), Params{"url": int64(42)}); err == nil {
		t.Fatal("non-string LOAD CSV URL parameter unexpectedly succeeded")
	}
}

func TestLoadCSVHTTPAndFileURLSources(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/missing.csv" {
			http.Error(w, "missing", http.StatusNotFound)
			return
		}
		if r.URL.Path == "/people.csv.gz" {
			writer := gzip.NewWriter(w)
			_, _ = io.WriteString(writer, "name\nAda\n")
			_ = writer.Close()
			return
		}
		if r.URL.Path == "/people.csv" && strings.Contains(r.Header.Get("Accept-Encoding"), "deflate") {
			w.Header().Set("Content-Encoding", "deflate")
			writer := zlib.NewWriter(w)
			_, _ = io.WriteString(writer, "name\nAda\n")
			_ = writer.Close()
			return
		}
		_, _ = fmt.Fprintln(w, "name")
		_, _ = fmt.Fprintln(w, "Ada")
	}))
	defer server.Close()

	for _, source := range []string{server.URL + "/people.csv", server.URL + "/people.csv.gz", server.URL + "/people-plain.csv"} {
		res, err := ExecParams(graph.New(), mustParse(t, `LOAD CSV WITH HEADERS FROM $file AS row RETURN row.name`), Params{"file": source})
		if err != nil {
			t.Fatalf("LOAD CSV from HTTP: %v", err)
		}
		if !reflect.DeepEqual(res.Rows, [][]any{{"Ada"}}) {
			t.Fatalf("HTTP CSV rows = %#v", res.Rows)
		}
	}
	remoteFile, err := ExecParams(graph.New(), mustParse(t, `LOAD CSV WITH HEADERS FROM $file AS row RETURN file(), row.name`), Params{"file": server.URL + "/people-plain.csv"})
	if err != nil || len(remoteFile.Rows) != 1 || remoteFile.Rows[0][1] != "Ada" {
		t.Fatalf("remote file() rows = %#v err=%v", remoteFile.Rows, err)
	}
	localPath, ok := remoteFile.Rows[0][0].(string)
	if !ok || !filepath.IsAbs(localPath) || localPath == server.URL+"/people-plain.csv" {
		t.Fatalf("remote file() path = %#v, want an absolute staged local path", remoteFile.Rows[0][0])
	}
	if _, err := os.Stat(localPath); !os.IsNotExist(err) {
		t.Fatalf("remote CSV staging file remains after query: stat err=%v", err)
	}
	chained, err := ExecParams(graph.New(), mustParse(t, `LOAD CSV WITH HEADERS FROM $file AS row WITH file() AS source LOAD CSV WITH HEADERS FROM source AS imported RETURN file(), imported.name`), Params{"file": server.URL + "/people-plain.csv"})
	if err != nil || len(chained.Rows) != 1 || chained.Rows[0][1] != "Ada" {
		t.Fatalf("using file() in a later clause = %#v err=%v", chained.Rows, err)
	}
	chainedPath, ok := chained.Rows[0][0].(string)
	if !ok || !filepath.IsAbs(chainedPath) {
		t.Fatalf("chained file() = %#v, want absolute local path", chained.Rows[0][0])
	}
	if _, err := os.Stat(chainedPath); !os.IsNotExist(err) {
		t.Fatalf("chained LOAD CSV spool remains after query: stat err=%v", err)
	}
	_, err = ExecParams(graph.New(), mustParse(t, `LOAD CSV FROM $file AS row RETURN row`), Params{"file": server.URL + "/missing.csv"})
	if err == nil {
		t.Fatal("LOAD CSV accepted a non-success HTTP status")
	}

	path := filepath.Join(t.TempDir(), "people.csv")
	if err := os.WriteFile(path, []byte("Lin\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	fileURL := "file://" + path
	res, err := ExecParams(graph.New(), mustParse(t, `LOAD CSV FROM $file AS row RETURN row[0]`), Params{"file": fileURL})
	if err != nil {
		t.Fatalf("LOAD CSV from file URL: %v", err)
	}
	if !reflect.DeepEqual(res.Rows, [][]any{{"Lin"}}) {
		t.Fatalf("file URL CSV rows = %#v", res.Rows)
	}
}

func TestLoadCSVFTPSourceStreamsAndUsesURLCredentials(t *testing.T) {
	controlListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer controlListener.Close()
	commands := make(chan string, 8)
	serverErr := make(chan error, 1)
	go func() {
		control, err := controlListener.Accept()
		if err != nil {
			serverErr <- err
			return
		}
		defer control.Close()
		reader := bufio.NewReader(control)
		write := func(message string) error {
			_, err := io.WriteString(control, message+"\r\n")
			return err
		}
		if err := write("220 test FTP server ready"); err != nil {
			serverErr <- err
			return
		}
		var dataListener net.Listener
		for {
			line, err := reader.ReadString('\n')
			if err != nil {
				serverErr <- err
				return
			}
			command := strings.TrimSpace(line)
			commands <- command
			switch {
			case strings.HasPrefix(command, "USER "):
				err = write("331 password required")
			case strings.HasPrefix(command, "PASS "):
				err = write("230 logged in")
			case command == "TYPE I":
				err = write("200 binary mode")
			case command == "EPSV":
				dataListener, err = net.Listen("tcp", "127.0.0.1:0")
				if err == nil {
					port := dataListener.Addr().(*net.TCPAddr).Port
					err = write(fmt.Sprintf("229 Entering Extended Passive Mode (|||%d|)", port))
				}
			case strings.HasPrefix(command, "RETR "):
				err = write("150 opening data connection")
				if err == nil {
					var dataConn net.Conn
					dataConn, err = dataListener.Accept()
					if err == nil {
						_, err = io.WriteString(dataConn, "name\nAda\n")
						_ = dataConn.Close()
					}
				}
				if err == nil {
					err = write("226 transfer complete")
				}
				_ = dataListener.Close()
			case command == "QUIT":
				err = write("221 goodbye")
				serverErr <- err
				return
			default:
				err = fmt.Errorf("unexpected FTP command %q", command)
			}
			if err != nil {
				serverErr <- err
				return
			}
		}
	}()

	address := controlListener.Addr().(*net.TCPAddr)
	query := mustParse(t, `LOAD CSV WITH HEADERS FROM $source AS row RETURN row.name`)
	result, err := ExecParams(graph.New(), query, Params{"source": fmt.Sprintf("ftp://csv-user:csv-pass@127.0.0.1:%d/people.csv", address.Port)})
	if err != nil || !reflect.DeepEqual(result.Rows, [][]any{{"Ada"}}) {
		t.Fatalf("FTP LOAD CSV rows = %#v, err=%v", result.Rows, err)
	}
	select {
	case err := <-serverErr:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("FTP server did not finish the passive transfer")
	}
	var gotCommands []string
	for len(commands) > 0 {
		gotCommands = append(gotCommands, <-commands)
	}
	if !reflect.DeepEqual(gotCommands, []string{"USER csv-user", "PASS csv-pass", "TYPE I", "EPSV", "RETR /people.csv", "QUIT"}) {
		t.Fatalf("FTP commands = %v", gotCommands)
	}
}

func TestOpenFTPCSVSourceRejectsInvalidProtocolStates(t *testing.T) {
	tests := []struct {
		name        string
		greeting    string
		replies     map[string]string
		want        string
		path        string
		host        string
		resolve     bool
		credentials bool
		emptyPath   bool
	}{
		{name: "missing host", want: "missing host"},
		{name: "invalid port", want: "invalid LOAD CSV FTP port"},
		{name: "default port and pinned address", host: "127.0.0.1", want: "connect to LOAD CSV FTP server"},
		{name: "default port after resolution", host: "127.0.0.1", resolve: true, want: "connect to LOAD CSV FTP server"},
		{name: "greeting rejected", greeting: "500 no FTP here", want: "greeting failed"},
		{name: "FTP USER command fails", replies: map[string]string{"USER": "CLOSE"}, want: "FTP USER failed"},
		{name: "FTP PASS command fails", replies: map[string]string{"PASS": "CLOSE"}, want: "FTP PASS failed"},
		{name: "login rejected", replies: map[string]string{"USER": "530 denied"}, want: "login rejected"},
		{name: "binary mode rejected", replies: map[string]string{"TYPE": "500 unsupported"}, want: "binary mode failed"},
		{name: "passive mode rejected", replies: map[string]string{"EPSV": "500 no EPSV", "PASV": "500 no PASV"}, want: "passive mode failed"},
		{name: "passive data port unreachable", replies: map[string]string{"EPSV": "229 Entering Extended Passive Mode (|||1|)"}, want: "connect to LOAD CSV FTP data port"},
		{name: "retrieve rejected", replies: map[string]string{"RETR": "550 missing file"}, want: "RETR failed"},
		{name: "empty path defaults to slash", replies: map[string]string{"RETR": "550 missing file"}, want: "RETR failed", emptyPath: true},
		{name: "unsafe credentials", want: "invalid CR/LF or NUL in LOAD CSV FTP credentials", credentials: true},
		{name: "unsafe path", replies: map[string]string{"RETR": "550 unused"}, want: "invalid CR/LF or NUL in LOAD CSV FTP path", path: "/bad\nRETR /other"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if test.name == "missing host" {
				_, err := openFTPCSVSource(&url.URL{Scheme: "ftp"}, LoadCSVAccess{})
				if err == nil || !strings.Contains(err.Error(), test.want) {
					t.Fatalf("error = %v, want %q", err, test.want)
				}
				return
			}
			if test.name == "invalid port" {
				_, err := openFTPCSVSource(&url.URL{Scheme: "ftp", Host: "127.0.0.1:99999"}, LoadCSVAccess{})
				if err == nil || !strings.Contains(err.Error(), test.want) {
					t.Fatalf("error = %v, want %q", err, test.want)
				}
				return
			}
			if test.host != "" {
				parsed, _ := url.Parse("ftp://" + test.host)
				access := LoadCSVAccess{ResolvedIP: "127.0.0.1"}
				if test.resolve {
					access.ResolvedIP = ""
				}
				_, err := openFTPCSVSource(parsed, access)
				if err == nil || !strings.Contains(err.Error(), test.want) {
					t.Fatalf("error = %v, want %q", err, test.want)
				}
				return
			}
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			serverErr := make(chan error, 1)
			go func() {
				conn, acceptErr := listener.Accept()
				if acceptErr != nil {
					serverErr <- acceptErr
					return
				}
				defer conn.Close()
				_, _ = fmt.Fprintln(conn, defaultFTPReply(test.greeting, "220 ready"))
				reader := bufio.NewReader(conn)
				var passive net.Listener
				for {
					line, readErr := reader.ReadString('\n')
					if readErr != nil {
						serverErr <- nil
						return
					}
					command := strings.TrimSpace(line)
					verb := strings.SplitN(command, " ", 2)[0]
					if test.replies[verb] == "CLOSE" {
						serverErr <- nil
						return
					}
					reply := defaultFTPReply(test.replies[verb], map[string]string{"USER": "331 password required", "PASS": "230 logged in", "TYPE": "200 binary", "EPSV": "500 unsupported", "PASV": "500 unsupported", "RETR": "150 opening", "QUIT": "221 bye"}[verb])
					if verb == "EPSV" && test.replies[verb] == "" && test.replies["RETR"] != "" {
						passive, acceptErr = net.Listen("tcp", "127.0.0.1:0")
						if acceptErr != nil {
							serverErr <- acceptErr
							return
						}
						port := passive.Addr().(*net.TCPAddr).Port
						reply = fmt.Sprintf("229 Entering Extended Passive Mode (|||%d|)", port)
					}
					_, writeErr := fmt.Fprintln(conn, reply)
					if writeErr != nil {
						serverErr <- writeErr
						return
					}
					if verb == "RETR" && test.replies[verb] == "" {
						data, dataErr := passive.Accept()
						if dataErr == nil {
							_, _ = io.WriteString(data, "name\\nAda\\n")
							_ = data.Close()
							_, _ = fmt.Fprintln(conn, "226 done")
						}
						_ = passive.Close()
					}
					if verb == "QUIT" {
						serverErr <- nil
						return
					}
				}
			}()
			address := listener.Addr().(*net.TCPAddr)
			path := test.path
			if path == "" && !test.emptyPath {
				path = "/people.csv"
			}
			parsed := &url.URL{Scheme: "ftp", Host: address.String(), Path: path}
			if test.credentials {
				parsed.User = url.UserPassword("bad\nUSER", "pass")
			}
			_, err = openFTPCSVSource(parsed, LoadCSVAccess{ResolvedIP: "127.0.0.1"})
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("error = %v, want %q", err, test.want)
			}
			select {
			case serverErr := <-serverErr:
				if serverErr != nil {
					t.Fatalf("fake FTP server: %v", serverErr)
				}
			case <-time.After(time.Second):
				t.Fatal("fake FTP server did not stop")
			}
		})
	}
}

func defaultFTPReply(reply, fallback string) string {
	if reply != "" {
		return reply
	}
	return fallback
}

func TestFTPPassivePortParsesEPSVAndPASV(t *testing.T) {
	tests := []struct {
		name      string
		responses []string
		wantPort  int
		wantErr   bool
	}{
		{name: "EPSV", responses: []string{"229 Entering Extended Passive Mode (|||2121|)"}, wantPort: 2121},
		{name: "PASV fallback", responses: []string{"500 EPSV unsupported", "227 Entering Passive Mode (203,0,113,8,8,73)"}, wantPort: 2121},
		{name: "malformed EPSV", responses: []string{"229 malformed response"}, wantErr: true},
		{name: "nonnumeric EPSV port", responses: []string{"229 Entering Extended Passive Mode (|||bad|)"}, wantErr: true},
		{name: "malformed PASV tuple", responses: []string{"500 EPSV unsupported", "227 Entering Passive Mode (1,2,3)"}, wantErr: true},
		{name: "invalid PASV port", responses: []string{"500 EPSV unsupported", "227 Entering Passive Mode (1,2,3,4,256,1)"}, wantErr: true},
		{name: "zero PASV port", responses: []string{"500 EPSV unsupported", "227 Entering Passive Mode (1,2,3,4,0,0)"}, wantErr: true},
		{name: "PASV rejected", responses: []string{"500 EPSV unsupported", "500 PASV unsupported"}, wantErr: true},
		{name: "PASV missing tuple", responses: []string{"500 EPSV unsupported", "227 malformed response"}, wantErr: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			client, server := net.Pipe()
			defer client.Close()
			defer server.Close()
			go func() {
				reader := bufio.NewReader(server)
				for _, response := range test.responses {
					if _, err := reader.ReadString('\n'); err != nil {
						return
					}
					_, _ = io.WriteString(server, response+"\r\n")
				}
			}()
			port, err := ftpPassivePort(textproto.NewConn(client))
			if test.wantErr {
				if err == nil {
					t.Fatal("malformed passive-mode reply unexpectedly succeeded")
				}
				return
			}
			if err != nil || port != test.wantPort {
				t.Fatalf("passive port = %d, err=%v; want %d", port, err, test.wantPort)
			}
		})
	}
}

func TestSafeFTPCommandArgumentRejectsControlCharacters(t *testing.T) {
	for _, test := range []struct {
		value string
		want  bool
	}{
		{value: "ordinary path.csv", want: true},
		{value: "user\r\nQUIT"},
		{value: "password\x00suffix"},
	} {
		if got := safeFTPCommandArgument(test.value); got != test.want {
			t.Errorf("safeFTPCommandArgument(%q) = %t, want %t", test.value, got, test.want)
		}
	}
}

func TestFTPCommandReportsClosedControlConnection(t *testing.T) {
	client, server := net.Pipe()
	control := textproto.NewConn(client)
	_ = server.Close()
	defer control.Close()
	if _, _, err := ftpCommand(control, "NOOP"); err == nil {
		t.Fatal("ftpCommand succeeded after its control connection was closed")
	}
}

func TestIsRemoteCSVSource(t *testing.T) {
	for _, test := range []struct {
		source string
		want   bool
	}{
		{source: "https://example.invalid/data.csv", want: true},
		{source: "HTTP://example.invalid/data.csv", want: true},
		{source: "file:///tmp/data.csv"},
		{source: "/tmp/data.csv"},
		{source: "ftp://example.invalid/data.csv"},
		{source: "://invalid"},
	} {
		if got := isRemoteCSVSource(test.source); got != test.want {
			t.Errorf("isRemoteCSVSource(%q) = %t, want %t", test.source, got, test.want)
		}
	}
}

func TestSpoolRemoteCSVSourceCleansUpAndRetainsStream(t *testing.T) {
	var closed atomic.Bool
	reader, path, closeFn, cleanupFn, err := spoolRemoteCSVSource(strings.NewReader("name\nAda\n"), func() { closed.Store(true) })
	if err != nil {
		t.Fatal(err)
	}
	if !filepath.IsAbs(path) {
		t.Fatalf("staged path is not absolute: %q", path)
	}
	contents, err := io.ReadAll(reader)
	if err != nil || string(contents) != "name\nAda\n" {
		t.Fatalf("staged stream = %q, err=%v", contents, err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("staged file unavailable while the stream is open: %v", err)
	}
	closeFn()
	if !closed.Load() {
		t.Fatal("closing the staged source did not close its remote reader")
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("staged file removed before query cleanup: %v", err)
	}
	cleanupFn()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("staged source was not removed: stat err=%v", err)
	}
}

func TestSpoolRemoteCSVSourceReportsStagingFailuresAndClosesSource(t *testing.T) {
	t.Run("create temp failure", func(t *testing.T) {
		var closed atomic.Bool
		_, _, _, _, err := spoolRemoteCSVSourceWith(strings.NewReader("data"), func() { closed.Store(true) },
			func() (*os.File, error) { return nil, errors.New("create denied") }, filepath.Abs)
		if err == nil || !strings.Contains(err.Error(), "create denied") || !closed.Load() {
			t.Fatalf("temp creation failure = %v, source closed=%t", err, closed.Load())
		}
	})

	t.Run("path resolution failure", func(t *testing.T) {
		var closed atomic.Bool
		var stagedPath string
		_, _, _, _, err := spoolRemoteCSVSourceWith(strings.NewReader("data"), func() { closed.Store(true) },
			func() (*os.File, error) {
				file, err := os.CreateTemp(t.TempDir(), "staged-*.csv")
				if err == nil {
					stagedPath = file.Name()
				}
				return file, err
			},
			func(string) (string, error) { return "", errors.New("resolve denied") })
		if err == nil || !strings.Contains(err.Error(), "resolve denied") || !closed.Load() {
			t.Fatalf("path resolution failure = %v, source closed=%t", err, closed.Load())
		}
		if _, err := os.Stat(stagedPath); !os.IsNotExist(err) {
			t.Fatalf("staging file remains after path-resolution failure: %v", err)
		}
	})
}

func TestQueryResourceCleanupRunsOnceInReverseOrder(t *testing.T) {
	var nilCleanup *queryResourceCleanup
	nilCleanup.add(func() { t.Fatal("nil cleanup ran a callback") })
	nilCleanup.close()

	cleanup := &queryResourceCleanup{}
	var order []int
	cleanup.add(func() { order = append(order, 1) })
	cleanup.add(func() { order = append(order, 2) })
	cleanup.close()
	cleanup.close()
	cleanup.add(func() { order = append(order, 3) })
	if !reflect.DeepEqual(order, []int{2, 1, 3}) {
		t.Fatalf("cleanup order = %v, want reverse registration and immediate late cleanup", order)
	}
}

func TestOpenRemoteCSVBodyCompressionModes(t *testing.T) {
	plain := []byte("name\nAda\n")
	var gzipBytes bytes.Buffer
	gzipWriter := gzip.NewWriter(&gzipBytes)
	_, _ = gzipWriter.Write(plain)
	if err := gzipWriter.Close(); err != nil {
		t.Fatal(err)
	}
	var deflateBytes bytes.Buffer
	deflateWriter := zlib.NewWriter(&deflateBytes)
	_, _ = deflateWriter.Write(plain)
	if err := deflateWriter.Close(); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name         string
		source       string
		encoding     string
		uncompressed bool
		body         []byte
		wantErr      string
	}{
		{name: "plain", source: "https://example.invalid/people.csv", body: plain},
		{name: "gzip suffix", source: "https://example.invalid/people.csv.gz", body: gzipBytes.Bytes()},
		{name: "gzip header", source: "https://example.invalid/people.csv", encoding: "gzip", body: gzipBytes.Bytes()},
		{name: "gzip already decoded", source: "https://example.invalid/people.csv.gz", uncompressed: true, body: plain},
		{name: "deflate", source: "https://example.invalid/people.csv", encoding: "deflate", body: deflateBytes.Bytes()},
		{name: "deflate suffix", source: "https://example.invalid/people.csv.deflate", body: deflateBytes.Bytes()},
		{name: "invalid source URL", source: "://", body: plain, wantErr: "invalid LOAD CSV URL"},
		{name: "remote zip unsupported", source: "https://example.invalid/people.zip", body: plain, wantErr: "cannot load ZIP"},
		{name: "unknown encoding", source: "https://example.invalid/people.csv", encoding: "br", body: plain, wantErr: "unsupported remote content encoding"},
		{name: "invalid gzip", source: "https://example.invalid/people.csv.gz", body: []byte("not gzip"), wantErr: "open remote gzip source"},
		{name: "invalid deflate", source: "https://example.invalid/people.csv", encoding: "deflate", body: []byte("not deflate"), wantErr: "open remote deflate source"},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			header := make(http.Header)
			if test.encoding != "" {
				header.Set("Content-Encoding", test.encoding)
			}
			response := &http.Response{Body: io.NopCloser(bytes.NewReader(test.body)), Header: header, Uncompressed: test.uncompressed}
			reader, closeFn, err := openRemoteCSVBody(test.source, response)
			if test.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), test.wantErr) {
					t.Fatalf("openRemoteCSVBody error = %v, want substring %q", err, test.wantErr)
				}
				_ = response.Body.Close()
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			got, readErr := io.ReadAll(reader)
			closeFn()
			if readErr != nil || !bytes.Equal(got, plain) {
				t.Fatalf("decoded body = %q, err=%v", got, readErr)
			}
		})
	}
}

func TestLoadCSVReadsLocalGzipAndSingleFileZipArchives(t *testing.T) {
	root := t.TempDir()
	contents := "name\nAda\nGrace\n"
	plainPath := filepath.Join(root, "people.csv")
	if err := os.WriteFile(plainPath, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	gzipPath := filepath.Join(root, "people.csv.gz")
	gzipFile, err := os.Create(gzipPath)
	if err != nil {
		t.Fatal(err)
	}
	gzipWriter := gzip.NewWriter(gzipFile)
	if _, err := io.WriteString(gzipWriter, contents); err != nil {
		t.Fatal(err)
	}
	if err := gzipWriter.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gzipFile.Close(); err != nil {
		t.Fatal(err)
	}

	zipPath := filepath.Join(root, "people.zip")
	zipFile, err := os.Create(zipPath)
	if err != nil {
		t.Fatal(err)
	}
	zipWriter := zip.NewWriter(zipFile)
	entry, err := zipWriter.Create("nested/people.csv")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(entry, contents); err != nil {
		t.Fatal(err)
	}
	if err := zipWriter.Close(); err != nil {
		t.Fatal(err)
	}
	if err := zipFile.Close(); err != nil {
		t.Fatal(err)
	}

	query, err := Parse(`LOAD CSV WITH HEADERS FROM $source AS row RETURN row.name ORDER BY row.name`)
	if err != nil {
		t.Fatal(err)
	}
	for _, source := range []string{plainPath, gzipPath, "file://" + zipPath} {
		result, err := ExecParams(graph.New(), query, Params{"source": source})
		if err != nil || !reflect.DeepEqual(result.Rows, [][]any{{"Ada"}, {"Grace"}}) {
			t.Fatalf("LOAD CSV source %q rows = %#v, err=%v", source, result.Rows, err)
		}
	}

	badZipPath := filepath.Join(root, "multiple.zip")
	badZipFile, err := os.Create(badZipPath)
	if err != nil {
		t.Fatal(err)
	}
	badZip := zip.NewWriter(badZipFile)
	for _, name := range []string{"first.csv", "second.csv"} {
		entry, err := badZip.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(entry, "x\n"); err != nil {
			t.Fatal(err)
		}
	}
	if err := badZip.Close(); err != nil {
		t.Fatal(err)
	}
	if err := badZipFile.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := ExecParams(graph.New(), query, Params{"source": badZipPath}); err == nil || !strings.Contains(err.Error(), "exactly one file") {
		t.Fatalf("LOAD CSV accepted a ZIP with multiple files: %v", err)
	}

	emptyZipPath := filepath.Join(root, "empty.zip")
	emptyZipFile, err := os.Create(emptyZipPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := zip.NewWriter(emptyZipFile).Close(); err != nil {
		t.Fatal(err)
	}
	if err := emptyZipFile.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := ExecParams(graph.New(), query, Params{"source": emptyZipPath}); err == nil || !strings.Contains(err.Error(), "exactly one file") {
		t.Fatalf("LOAD CSV accepted an empty ZIP: %v", err)
	}
	invalidZipPath := filepath.Join(root, "invalid.zip")
	if err := os.WriteFile(invalidZipPath, []byte("not a ZIP archive"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ExecParams(graph.New(), query, Params{"source": invalidZipPath}); err == nil || !strings.Contains(err.Error(), "open ZIP source") {
		t.Fatalf("LOAD CSV accepted invalid ZIP content: %v", err)
	}

	unsupportedZipPath := filepath.Join(root, "unsupported.zip")
	unsupportedZipFile, err := os.Create(unsupportedZipPath)
	if err != nil {
		t.Fatal(err)
	}
	unsupportedZip := zip.NewWriter(unsupportedZipFile)
	entry, err = unsupportedZip.Create("people.csv")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(entry, contents); err != nil {
		t.Fatal(err)
	}
	if err := unsupportedZip.Close(); err != nil {
		t.Fatal(err)
	}
	if err := unsupportedZipFile.Close(); err != nil {
		t.Fatal(err)
	}
	archiveBytes, err := os.ReadFile(unsupportedZipPath)
	if err != nil {
		t.Fatal(err)
	}
	localHeader := bytes.Index(archiveBytes, []byte{'P', 'K', 3, 4})
	centralHeader := bytes.Index(archiveBytes, []byte{'P', 'K', 1, 2})
	if localHeader < 0 || centralHeader < 0 {
		t.Fatal("generated ZIP did not contain its headers")
	}
	archiveBytes[localHeader+8], archiveBytes[localHeader+9] = 99, 0
	archiveBytes[centralHeader+10], archiveBytes[centralHeader+11] = 99, 0
	if err := os.WriteFile(unsupportedZipPath, archiveBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ExecParams(graph.New(), query, Params{"source": unsupportedZipPath}); err == nil || !strings.Contains(err.Error(), "open ZIP entry") {
		t.Fatalf("LOAD CSV accepted unsupported ZIP compression: %v", err)
	}

	invalidGzipPath := filepath.Join(root, "invalid.csv.gz")
	if err := os.WriteFile(invalidGzipPath, []byte("not gzip"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ExecParams(graph.New(), query, Params{"source": invalidGzipPath}); err == nil || !strings.Contains(err.Error(), "open gzip source") {
		t.Fatalf("LOAD CSV accepted invalid gzip content: %v", err)
	}
}

func TestLoadCSVRejectsRemoteHostInFileURL(t *testing.T) {
	_, err := ExecParams(graph.New(), mustParse(t, `LOAD CSV FROM $source AS row RETURN row`), Params{"source": "file://example.invalid/etc/passwd"})
	if err == nil || !strings.Contains(err.Error(), "must not specify a remote host") {
		t.Fatalf("LOAD CSV file URL with remote host error = %v", err)
	}
}

func TestLoadCSVUsesAuthorizedResolvedIPWithoutChangingHost(t *testing.T) {
	var requestHost string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestHost = r.Host
		_, _ = fmt.Fprintln(w, "name")
		_, _ = fmt.Fprintln(w, "Ada")
	}))
	defer server.Close()

	address := strings.TrimPrefix(server.URL, "http://")
	_, port, ok := strings.Cut(address, ":")
	if !ok {
		t.Fatalf("unexpected test server address %q", address)
	}
	source := "http://csv.example.invalid:" + port + "/people.csv"
	params := Params{
		"file": source,
		LoadCSVAuthorizerParam: LoadCSVAuthorizer(func(got string) (LoadCSVAccess, error) {
			if got != source {
				t.Fatalf("authorization source = %q, want %q", got, source)
			}
			return LoadCSVAccess{ResolvedIP: "127.0.0.1"}, nil
		}),
	}
	result, err := ExecParams(graph.New(), mustParse(t, `LOAD CSV WITH HEADERS FROM $file AS row RETURN row.name`), params)
	if err != nil {
		t.Fatalf("LOAD CSV using authorized IP: %v", err)
	}
	if !reflect.DeepEqual(result.Rows, [][]any{{"Ada"}}) {
		t.Fatalf("CSV rows = %#v, want Ada", result.Rows)
	}
	if requestHost != "csv.example.invalid:"+port {
		t.Fatalf("HTTP Host = %q, want original hostname", requestHost)
	}
}

func TestLoadCSVResolvedIPRejectsCrossHostRedirect(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, port, _ := strings.Cut(r.Host, ":")
		w.Header().Set("Location", "http://other.example.invalid:"+port+"/data.csv")
		w.WriteHeader(http.StatusFound)
	}))
	defer server.Close()

	address := strings.TrimPrefix(server.URL, "http://")
	_, port, ok := strings.Cut(address, ":")
	if !ok {
		t.Fatalf("unexpected test server address %q", server.URL)
	}
	source := "http://csv.example.invalid:" + port + "/redirect.csv"
	params := Params{
		"file": source,
		LoadCSVAuthorizerParam: LoadCSVAuthorizer(func(string) (LoadCSVAccess, error) {
			return LoadCSVAccess{ResolvedIP: "127.0.0.1"}, nil
		}),
	}
	_, err := ExecParams(graph.New(), mustParse(t, `LOAD CSV FROM $file AS row RETURN row`), params)
	if err == nil || !strings.Contains(err.Error(), "cross-host redirects") {
		t.Fatalf("cross-host redirect error = %v", err)
	}
}

func TestLoadCSVSourceCacheReusesAndRemovesPrivateSpool(t *testing.T) {
	var nilCache *LoadCSVSourceCache
	if got := nilCache.path("https://csv.example/labels.csv", LoadCSVAccess{}); got != "" {
		t.Fatalf("nil cache path = %q, want empty", got)
	}
	cache := NewLoadCSVSourceCache()
	var opens int
	opener := func() (io.Reader, func(), error) {
		opens++
		return strings.NewReader("label\nKnown\n"), func() {}, nil
	}
	for i := 0; i < 2; i++ {
		reader, closeFn, err := cache.open("https://csv.example/labels.csv", LoadCSVAccess{ResolvedIP: "192.0.2.1"}, opener)
		if err != nil {
			t.Fatal(err)
		}
		contents, err := io.ReadAll(reader)
		closeFn()
		if err != nil || string(contents) != "label\nKnown\n" {
			t.Fatalf("cached CSV contents = %q, err=%v", contents, err)
		}
	}
	if opens != 1 {
		t.Fatalf("source opener invoked %d times, want once", opens)
	}
	cache.mu.Lock()
	paths := make([]string, 0, len(cache.files))
	for _, path := range cache.files {
		paths = append(paths, path)
	}
	cache.mu.Unlock()
	if len(paths) != 1 {
		t.Fatalf("temporary source files = %v, want one", paths)
	}
	if got := cache.path("https://csv.example/labels.csv", LoadCSVAccess{ResolvedIP: "192.0.2.1"}); got != paths[0] {
		t.Fatalf("cached source path = %q, want %q", got, paths[0])
	}
	if got := cache.path("https://csv.example/labels.csv", LoadCSVAccess{}); got != "" {
		t.Fatalf("cache path ignored resolved-IP key: %q", got)
	}
	if err := cache.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(paths[0]); !os.IsNotExist(err) {
		t.Fatalf("cached CSV spool remains after Close: stat error=%v", err)
	}
}

func TestLoadCSVRejectsInvalidSourcesAndOptions(t *testing.T) {
	malformed := filepath.Join(t.TempDir(), "malformed.csv")
	if err := os.WriteFile(malformed, []byte("\"unterminated\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(t.TempDir(), "missing.csv")
	valid := filepath.Join(t.TempDir(), "valid.csv")
	if err := os.WriteFile(valid, []byte("value\n1\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name   string
		query  string
		params Params
	}{
		{name: "empty URL", query: `LOAD CSV FROM $file AS row RETURN row`, params: Params{"file": ""}},
		{name: "non-string URL", query: `LOAD CSV FROM $file AS row RETURN row`, params: Params{"file": int64(1)}},
		{name: "malformed HTTP URL", query: `LOAD CSV FROM $file AS row RETURN row`, params: Params{"file": "http://"}},
		{name: "missing local file", query: `LOAD CSV FROM $file AS row RETURN row`, params: Params{"file": missing}},
		{name: "malformed CSV", query: `LOAD CSV FROM $file AS row RETURN row`, params: Params{"file": malformed}},
		{name: "invalid field terminator", query: `LOAD CSV FROM $file FIELDTERMINATOR $separator AS row RETURN row`, params: Params{"file": valid, "separator": "||"}},
		{name: "authorizer rejection", query: `LOAD CSV FROM $file AS row RETURN row`, params: Params{
			"file": valid,
			LoadCSVAuthorizerParam: LoadCSVAuthorizer(func(string) (LoadCSVAccess, error) {
				return LoadCSVAccess{}, fmt.Errorf("denied by test policy")
			}),
		}},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			if _, err := ExecParams(graph.New(), mustParse(t, test.query), test.params); err == nil {
				t.Fatal("invalid LOAD CSV input unexpectedly succeeded")
			}
		})
	}
}

func TestCypherTypePredicateValueKinds(t *testing.T) {
	node := &graph.Node{}
	relationship := &graph.Relationship{}
	tests := []struct {
		name  string
		value any
		typ   string
		want  bool
	}{
		{"any", "x", "ANY", true},
		{"any value", nil, "ANY VALUE", true},
		{"integer", int64(1), "INTEGER", true},
		{"integer mismatch", 1.0, "INTEGER", false},
		{"float", 1.0, "FLOAT", true},
		{"string", "x", "STRING", true},
		{"boolean", true, "BOOLEAN", true},
		{"list", []any{1}, "LIST", true},
		{"map", map[string]any{"x": 1}, "MAP", true},
		{"node", node, "NODE", true},
		{"relationship", relationship, "RELATIONSHIP", true},
		{"path", PathValue{}, "PATH", true},
		{"unknown", "x", "UNKNOWN", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := valueMatchesCypherType(tt.value, tt.typ); got != tt.want {
				t.Fatalf("valueMatchesCypherType(%T, %q) = %v, want %v", tt.value, tt.typ, got, tt.want)
			}
		})
	}
}

func TestCypherPropertyValuePredicateMatchesStorageRules(t *testing.T) {
	vector := graph.NewVector("FLOAT32", []any{float32(1)})
	for _, test := range []struct {
		name  string
		value any
		want  bool
	}{
		{name: "null is nullable", value: nil, want: true},
		{name: "empty list", value: []any{}, want: true},
		{name: "homogeneous list", value: []any{int64(1), int64(2)}, want: true},
		{name: "numeric list", value: []any{int64(1), float64(2)}, want: true},
		{name: "heterogeneous list", value: []any{int64(1), "two"}, want: false},
		{name: "null list element", value: []any{int64(1), nil}, want: false},
		{name: "nested list", value: []any{[]any{int64(1)}}, want: false},
		{name: "vector value", value: vector, want: true},
		{name: "vector in list", value: []any{vector}, want: false},
		{name: "map value", value: map[string]any{"x": int64(1)}, want: false},
	} {
		t.Run(test.name, func(t *testing.T) {
			result, err := ExecParams(graph.New(), mustParse(t, `CYPHER 25 RETURN $value IS :: PROPERTY VALUE`), Params{"value": test.value})
			if err != nil || result.RowCount() != 1 || result.Rows[0][0] != test.want {
				t.Fatalf("PROPERTY VALUE predicate for %#v = %#v, err=%v; want %v", test.value, result.Rows, err, test.want)
			}
		})
	}
}

func TestUnwindCollectedVariableNamedRows(t *testing.T) {
	res, err := Exec(graph.New(), mustParse(t, `UNWIND RANGE(1, 2) AS row WITH collect(row) AS rows UNWIND rows AS x RETURN x`))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(col(res, 0), []any{int64(1), int64(2)}) {
		t.Fatalf("UNWIND collected rows = %#v", col(res, 0))
	}

	g := graph.New()
	if _, err := Exec(g, mustParse(t, `CREATE ({id: 1}), ({id: 2})`)); err != nil {
		t.Fatal(err)
	}
	res, err = Exec(g, mustParse(t, `MATCH (row) WITH collect(row) AS rows UNWIND rows AS node RETURN node.id`))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(col(res, 0), []any{int64(1), int64(2)}) {
		t.Fatalf("UNWIND collected graph nodes = %#v", col(res, 0))
	}
}

func TestQuantifiedPatternParserRejectsMalformedBounds(t *testing.T) {
	for _, query := range []string{
		`MATCH ((a)-->(b)){x} RETURN a`,
		`MATCH ((a)-->(b)){2,3 RETURN a`,
		`MATCH ((a)-->(b)){} RETURN a`,
		`MATCH (a)-[:R]->{}(b) RETURN a`,
		`MATCH (a)-[:R]->{3,2}(b) RETURN a`,
	} {
		t.Run(query, func(t *testing.T) {
			if _, err := Parse(query); err == nil {
				t.Fatalf("Parse(%q) unexpectedly succeeded", query)
			}
		})
	}
}

func TestGeneralQuantifierOpenBounds(t *testing.T) {
	g := graph.New()
	if _, err := Exec(g, mustParse(t, `CREATE (:Person {name: "A"})-[:KNOWS]->(:Person {name: "B"})-[:KNOWS]->(:Person {name: "C"})`)); err != nil {
		t.Fatal(err)
	}
	result, err := Exec(g, mustParse(t, `MATCH (a:Person)-[r:KNOWS]->{,}(b:Person) RETURN a.name, b.name, size(r) ORDER BY a.name, b.name`))
	if err != nil {
		t.Fatal(err)
	}
	if result.RowCount() != 6 {
		t.Fatalf("open-bounds relationship quantifier returned %d rows: %#v", result.RowCount(), result.Rows)
	}
	zeroHopRows := 0
	for _, row := range result.Rows {
		if row[0] == row[1] {
			zeroHopRows++
			if row[2] != int64(0) {
				t.Errorf("zero-hop relationship group = %#v", row[2])
			}
		}
	}
	if zeroHopRows != 3 {
		t.Fatalf("zero-hop rows = %d, want one per node; rows=%#v", zeroHopRows, result.Rows)
	}

	parsed, err := Parse(`MATCH ((a)-[:KNOWS]->(b)){,2} RETURN a, b`)
	if err != nil {
		t.Fatalf("parse QPP with omitted lower bound: %v", err)
	}
	match := parsed.Clauses[0].(MatchClause)
	if got := match.Patterns[0].Quantified; got == nil || got.Min != 0 || got.Max != 2 {
		t.Fatalf("QPP {,2} bounds = %#v", got)
	}
}

func TestUndirectedRelationshipPlusAndBoundedQuantifiers(t *testing.T) {
	g := graph.New()
	if _, err := Exec(g, mustParse(t, `CREATE (:N {name: "A"})-[:R]->(:N {name: "B"})-[:R]->(:N {name: "C"})`)); err != nil {
		t.Fatal(err)
	}
	queries := []string{
		`MATCH p = (a:N)-[:R]-+(b:N) RETURN a.name, b.name, length(p) ORDER BY a.name, b.name`,
		`MATCH p = (a:N)-[:R]-{1,3}(b:N) RETURN a.name, b.name, length(p) ORDER BY a.name, b.name`,
	}
	want := [][]any{
		{"A", "B", int64(1)}, {"A", "C", int64(2)},
		{"B", "A", int64(1)}, {"B", "C", int64(1)},
		{"C", "A", int64(2)}, {"C", "B", int64(1)},
	}
	for _, query := range queries {
		result, err := Exec(g, mustParse(t, query))
		if err != nil {
			t.Errorf("execute undirected relationship quantifier %q: %v", query, err)
			continue
		}
		if !reflect.DeepEqual(result.Rows, want) {
			t.Errorf("undirected relationship quantifier %q returned %#v, want %#v", query, result.Rows, want)
		}
	}
}

func TestUndirectedRelationshipQuantifierPreservesParallelEdgesAndSelfLoops(t *testing.T) {
	g := graph.New()
	_, err := Exec(g, mustParse(t, `CREATE (a:Q {id: 1}), (b:Q {id: 2}), (c:Q {id: 3}), (d:Q {id: 4}) CREATE (a)-[:R {id: 1}]->(b), (a)-[:R {id: 2}]->(b), (b)-[:R {id: 3}]->(b), (b)-[:R {id: 4}]->(c)`))
	if err != nil {
		t.Fatal(err)
	}
	result, err := Exec(g, mustParse(t, `CYPHER 25 MATCH p=(a:Q)-[:R]-{1,2}(b:Q) RETURN a.id, b.id, length(p) ORDER BY a.id, b.id, length(p)`))
	if err != nil {
		t.Fatal(err)
	}
	counts := make(map[[3]int64]int)
	for _, row := range result.Rows {
		key := [3]int64{row[0].(int64), row[1].(int64), row[2].(int64)}
		counts[key]++
	}
	want := map[[3]int64]int{
		{1, 1, 2}: 2,
		{1, 2, 1}: 2, {1, 2, 2}: 2,
		{1, 3, 2}: 2,
		{2, 1, 1}: 2, {2, 1, 2}: 2,
		{2, 2, 1}: 1, {2, 2, 2}: 2,
		{2, 3, 1}: 1, {2, 3, 2}: 1,
		{3, 1, 2}: 2,
		{3, 2, 1}: 1, {3, 2, 2}: 1,
	}
	if !reflect.DeepEqual(counts, want) {
		t.Fatalf("undirected quantified path multiplicities = %#v, want %#v (rows=%#v)", counts, want, result.Rows)
	}
	open, err := Exec(g, mustParse(t, `CYPHER 25 MATCH p=(a:Q)-[:R]-+(b:Q) RETURN a.id, b.id, length(p) ORDER BY a.id, b.id, length(p)`))
	if err != nil {
		t.Fatal(err)
	}
	if open.RowCount() != 43 {
		t.Fatalf("open undirected quantified paths returned %d rows, want 43; rows=%#v", open.RowCount(), open.Rows)
	}
	openMultiplicities := make(map[[3]int64]int)
	for _, row := range open.Rows {
		key := [3]int64{row[0].(int64), row[1].(int64), row[2].(int64)}
		openMultiplicities[key]++
	}
	for key, multiplicity := range map[[3]int64]int{{2, 2, 2}: 2, {2, 2, 3}: 4, {2, 3, 4}: 4} {
		if got := openMultiplicities[key]; got != multiplicity {
			t.Errorf("open path multiplicity for %v = %d, want %d", key, got, multiplicity)
		}
	}
}

func TestDirectedQuantifiedRelationshipsAndGroupVariableBindings(t *testing.T) {
	g := graph.New()
	if _, err := Exec(g, mustParse(t, `CREATE (:N {name: "A"})-[:R]->(:N {name: "B"})-[:R]->(:N {name: "C"})`)); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name, query string
		want        [][]any
	}{
		{
			name:  "outgoing plus",
			query: `MATCH (a:N)-[rs:R]->+(b:N) RETURN a.name, b.name, size(rs) ORDER BY a.name, b.name`,
			want:  [][]any{{"A", "B", int64(1)}, {"A", "C", int64(2)}, {"B", "C", int64(1)}},
		},
		{
			name:  "outgoing bounded",
			query: `MATCH (a:N)-[rs:R]->{1,2}(b:N) RETURN a.name, b.name, size(rs) ORDER BY a.name, b.name`,
			want:  [][]any{{"A", "B", int64(1)}, {"A", "C", int64(2)}, {"B", "C", int64(1)}},
		},
		{
			name:  "incoming plus",
			query: `MATCH (a:N)<-[rs:R]-+(b:N) RETURN a.name, b.name, size(rs) ORDER BY a.name, b.name`,
			want:  [][]any{{"B", "A", int64(1)}, {"C", "A", int64(2)}, {"C", "B", int64(1)}},
		},
		{
			name:  "fixed quantified relationship",
			query: `MATCH (a:N)-[rs:R]->{2}(b:N) RETURN a.name, b.name, size(rs)`,
			want:  [][]any{{"A", "C", int64(2)}},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			parsed, err := Parse(test.query)
			if err != nil {
				t.Fatalf("parse quantified relationship: %v", err)
			}
			match := parsed.Clauses[0].(MatchClause)
			if !match.Patterns[0].Elements[1].(RelElem).VarLength {
				t.Fatal("quantified relationship was not represented as a variable-length relation")
			}
			result, err := Exec(g, parsed)
			if err != nil {
				t.Fatalf("execute quantified relationship: %v", err)
			}
			if !reflect.DeepEqual(result.Rows, test.want) {
				t.Fatalf("quantified relationship rows = %#v, want %#v", result.Rows, test.want)
			}
			profiled, err := Exec(g, mustParse(t, `PROFILE `+test.query))
			if err != nil {
				t.Fatalf("profile quantified relationship: %v", err)
			}
			expansion := findPlanOperatorByType(profiled.Profile, "VarLengthExpand(All)")
			if expansion == nil || expansion["rows"] != int64(len(test.want)) || expansion["dbHits"].(int64) == 0 {
				t.Fatalf("quantified relationship PROFILE operator = %#v", expansion)
			}
		})
	}
}

func TestRepeatableElementsMatchMode(t *testing.T) {
	g := graph.New()
	if _, err := Exec(g, mustParse(t, `CREATE (:N {name: "A"})-[:R]->(:N {name: "B"})`)); err != nil {
		t.Fatal(err)
	}
	defaultMode, err := Exec(g, mustParse(t, `MATCH (a:N)-[:R]-{2}(b:N) RETURN a, b`))
	if err != nil {
		t.Fatal(err)
	}
	if defaultMode.RowCount() != 0 {
		t.Fatalf("default MATCH reused a relationship: %#v", defaultMode.Rows)
	}
	differentRelationships, err := Exec(g, mustParse(t, `MATCH DIFFERENT RELATIONSHIPS (a:N)-[:R]-{2}(b:N) RETURN a, b`))
	if err != nil || differentRelationships.RowCount() != 0 {
		t.Fatalf("DIFFERENT RELATIONSHIPS mode = %#v, err=%v", differentRelationships, err)
	}
	differentAcrossPatterns, err := Exec(g, mustParse(t, `MATCH DIFFERENT RELATIONSHIPS (a:N {name: "A"})-[r:R]->(b:N), (c:N {name: "A"})-[s:R]->(d:N) RETURN r, s`))
	if err != nil || differentAcrossPatterns.RowCount() != 0 {
		t.Fatalf("DIFFERENT RELATIONSHIPS reused an edge across comma-separated path patterns: %#v, err=%v", differentAcrossPatterns, err)
	}
	repeatableAcrossPatterns, err := Exec(g, mustParse(t, `MATCH REPEATABLE ELEMENTS (a:N {name: "A"})-[r:R]->(b:N), (c:N {name: "A"})-[s:R]->(d:N) RETURN r, s`))
	if err != nil || repeatableAcrossPatterns.RowCount() != 1 {
		t.Fatalf("REPEATABLE ELEMENTS did not permit reuse across comma-separated path patterns: %#v, err=%v", repeatableAcrossPatterns, err)
	}
	optionalAcrossPatterns, err := Exec(g, mustParse(t, `OPTIONAL MATCH (a:N {name: "A"})-[r:R]->(b:N), (c:N {name: "A"})-[s:R]->(d:N) RETURN a, b, c, d`))
	if err != nil || optionalAcrossPatterns.RowCount() != 1 || optionalAcrossPatterns.Rows[0][0] != nil {
		t.Fatalf("OPTIONAL MATCH did not apply relationship uniqueness across patterns: %#v, err=%v", optionalAcrossPatterns, err)
	}
	separateMatches, err := Exec(g, mustParse(t, `MATCH (a:N {name: "A"})-[r:R]->(b:N) MATCH (c:N {name: "A"})-[s:R]->(d:N) RETURN r = s`))
	if err != nil || !reflect.DeepEqual(separateMatches.Rows, [][]any{{true}}) {
		t.Fatalf("relationship uniqueness leaked across MATCH clauses: %#v, err=%v", separateMatches, err)
	}
	trail, err := Exec(g, mustParse(t, `MATCH p = TRAIL (a:N)-[:R]-{2}(b:N) RETURN p`))
	if err != nil || trail.RowCount() != 0 {
		t.Fatalf("TRAIL path mode reused a relationship: %#v, err=%v", trail, err)
	}
	walkWithoutRepeatableMatch, err := Exec(g, mustParse(t, `MATCH p = WALK (a:N)-[:R]-{2}(b:N) RETURN p`))
	if err != nil || walkWithoutRepeatableMatch.RowCount() != 0 {
		t.Fatalf("WALK alone incorrectly permitted relationship reuse: %#v, err=%v", walkWithoutRepeatableMatch, err)
	}
	walkWithRepeatableMatch, err := Exec(g, mustParse(t, `MATCH REPEATABLE ELEMENTS p = WALK (a:N)-[:R]-{2}(b:N) RETURN p`))
	if err != nil || walkWithRepeatableMatch.RowCount() != 2 {
		t.Fatalf("REPEATABLE ELEMENTS WALK did not permit relationship reuse: %#v, err=%v", walkWithRepeatableMatch, err)
	}
	walkUnbounded, err := Exec(g, mustParse(t, `MATCH WALK (a:N)-[:R]-+(b:N) RETURN a.name, b.name`))
	if err != nil || walkUnbounded.RowCount() != 2 {
		t.Fatalf("WALK with DIFFERENT RELATIONSHIPS should accept an unbounded quantifier: %#v, err=%v", walkUnbounded, err)
	}
	if _, err := Exec(g, mustParse(t, `MATCH REPEATABLE ELEMENTS WALK (a:N)-[:R]-+(b:N) RETURN a`)); err == nil {
		t.Fatal("REPEATABLE ELEMENTS WALK accepted an unbounded quantified relationship")
	}
	repeatable, err := Exec(g, mustParse(t, `MATCH REPEATABLE ELEMENTS p = (a:N)-[r:R]-{2}(b:N) RETURN a.name, b.name, size(r), length(p) ORDER BY a.name`))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(repeatable.Rows, [][]any{{"A", "A", int64(2), int64(2)}, {"B", "B", int64(2), int64(2)}}) {
		t.Fatalf("REPEATABLE ELEMENTS quantified traversal = %#v", repeatable.Rows)
	}

	loop := graph.New()
	if _, err := Exec(loop, mustParse(t, `CREATE (n:N {name: "loop"})-[:R]->(n)`)); err != nil {
		t.Fatal(err)
	}
	fixed, err := Exec(loop, mustParse(t, `MATCH REPEATABLE ELEMENTS (a:N)-[:R]->(b:N)-[:R]->(c:N) RETURN a.name, b.name, c.name`))
	if err != nil || !reflect.DeepEqual(fixed.Rows, [][]any{{"loop", "loop", "loop"}}) {
		t.Fatalf("fixed path relationship reuse = %#v, err=%v", fixed, err)
	}
	if _, err := Exec(g, mustParse(t, `MATCH REPEATABLE ELEMENTS (a)-[:R]-+(b) RETURN a`)); err == nil {
		t.Fatal("REPEATABLE ELEMENTS accepted an unbounded quantified relationship")
	}
	if _, err := Exec(g, mustParse(t, `MATCH REPEATABLE ELEMENTS ((a)-[:R]-(b))+ RETURN a`)); err == nil {
		t.Fatal("REPEATABLE ELEMENTS accepted an unbounded quantified path")
	}
	for _, query := range []string{
		`MATCH REPEATABLE ELEMENTS ((a)-[:R]->(b))+ ((b)-[:S]->(c)){1,2} RETURN a`,
		`MATCH REPEATABLE ELEMENTS (a)-[:R]->+(b) ((b)-[:S]->(c)){1,2} RETURN a`,
	} {
		parsed, err := Parse(query)
		if err != nil {
			t.Fatalf("parse bounded suffix after unbounded prefix %q: %v", query, err)
		}
		if err := AnalyzeQuery(parsed); err == nil {
			t.Errorf("REPEATABLE ELEMENTS accepted an unbounded quantifier hidden in a pattern prefix: %s", query)
		}
	}
}

func TestSearchParserRejectsMalformedClauses(t *testing.T) {
	for _, search := range []string{
		`n IN (UNKNOWN INDEX ix FOR "q" LIMIT 1)`,
		`n IN (VECTOR ix FOR [1.0] LIMIT 1)`,
		`n IN (VECTOR INDEX ix [1.0] LIMIT 1)`,
		`n IN (FULLTEXT INDEX ix FOR "q" WITH tokenizer "standard" LIMIT 1)`,
		`n IN (FULLTEXT INDEX ix FOR "q" WHERE LIMIT 1)`,
		`n IN (FULLTEXT INDEX ix FOR "q" WHERE n.name = "x" LIMIT 1)`,
		`n IN (VECTOR INDEX ix FOR [1.0] OFFSET 1 LIMIT 1)`,
		`n IN (VECTOR INDEX ix FOR [1.0] LIMIT )`,
		`n IN (VECTOR INDEX ix FOR [1.0] LIMIT 1) SCORE x`,
		`n IN (VECTOR INDEX ix FOR [1.0] LIMIT 1) SCORE AS`,
	} {
		t.Run(search, func(t *testing.T) {
			if _, err := Parse(`MATCH (n) SEARCH ` + search + ` RETURN n`); err == nil {
				t.Fatalf("malformed SEARCH clause unexpectedly parsed: %s", search)
			}
		})
	}
}

func TestCypherTypePredicatesSupportCompoundTypes(t *testing.T) {
	query := `CYPHER 25 RETURN
		1 IS :: ANY<INTEGER | STRING>,
		"text" IS :: ANY<INTEGER | STRING>,
		true IS NOT :: ANY<INTEGER | STRING>,
		[1, 2] IS :: LIST<INTEGER NOT NULL>,
		[1, null] IS :: LIST<INTEGER NOT NULL>,
		localdatetime("2024-01-01T00:00:00") IS :: LOCAL DATETIME,
		datetime("2024-01-01T00:00:00Z") IS :: ZONED DATETIME,
		vector([1.0, 2.0], 2, 'FLOAT32') IS :: VECTOR<FLOAT32>(2),
		1 IS :: INTEGER OR false,
		1 IS :: INTEGER AS integerAlias`
	parsed := mustParse(t, query)
	result, err := Exec(graph.New(), parsed)
	if err != nil {
		t.Fatal(err)
	}
	want := [][]any{{true, true, true, true, false, true, true, true, true, true}}
	if !reflect.DeepEqual(result.Rows, want) {
		t.Fatalf("compound Cypher type predicates = %#v, want %#v", result.Rows, want)
	}
}

func TestCypherTypePredicateNullAndVectorSupertypes(t *testing.T) {
	result, err := Exec(graph.New(), mustParse(t, `CYPHER 25 RETURN
		null IS :: INTEGER,
		null IS NOT :: INTEGER,
		null IS :: INTEGER NOT NULL,
		null IS NOT :: INTEGER NOT NULL,
		null IS :: NULL,
		null IS :: NOTHING,
		vector([1, 2, 3], 3, 'INTEGER8') IS :: VECTOR,
		vector([1, 2, 3], 3, 'INTEGER8') IS :: VECTOR<INTEGER8>,
		vector([1, 2, 3], 3, 'INTEGER8') IS :: VECTOR(3),
		vector([1, 2, 3], 3, 'INTEGER8') IS :: VECTOR<INTEGER8>(3),
		vector([1, 2, 3], 3, 'INTEGER8') IS :: VECTOR<INTEGER8>(2),
		vector([1, 2, 3], 3, 'INTEGER8') IS :: VECTOR(3, INTEGER8),
		[1, 2, 3] IS :: VECTOR,
		42 IS TYPED INTEGER,
		42 IS NOT TYPED STRING,
		42 :: INTEGER,
		42 :: INTEGER NOT NULL,
		[1, 2] IS :: INTEGER ARRAY,
		[1, 2] IS :: INTEGER LIST`))
	if err != nil {
		t.Fatal(err)
	}
	want := [][]any{{true, false, false, true, true, false, true, true, true, true, false, true, false, true, true, true, true, true, true}}
	if !reflect.DeepEqual(result.Rows, want) {
		t.Fatalf("null/vector type predicates = %#v, want %#v", result.Rows, want)
	}
}

func TestVectorTypePredicatesRequireCypher25(t *testing.T) {
	for _, query := range []string{
		`CYPHER 5 RETURN [1, 2, 3] IS :: VECTOR`,
		`CYPHER 5 RETURN [1, 2, 3] IS :: VECTOR<FLOAT32>(3)`,
		`CYPHER 5 RETURN [1, 2, 3] IS TYPED VECTOR<INTEGER8>`,
	} {
		if _, err := Exec(graph.New(), mustParse(t, query)); err == nil || !strings.Contains(err.Error(), "requires Cypher 25") {
			t.Errorf("Cypher 5 accepted vector type predicate %q: %v", query, err)
		}
	}
	for _, query := range []string{
		`CYPHER 25 RETURN [1, 2, 3] IS :: VECTOR`,
		`CYPHER 25 RETURN [1, 2, 3] IS :: VECTOR<FLOAT32>(3)`,
		`CYPHER 25 RETURN [1, 2, 3] IS TYPED VECTOR<INTEGER8>`,
	} {
		if _, err := Exec(graph.New(), mustParse(t, query)); err != nil {
			t.Errorf("Cypher 25 rejected vector type predicate %q: %v", query, err)
		}
	}
	if _, err := Exec(graph.New(), mustParse(t, `CYPHER 5 RETURN 42 IS :: INTEGER, "text" IS NORMALIZED`)); err != nil {
		t.Fatalf("Cypher 5 rejected legacy type/normalization predicates: %v", err)
	}
}

func TestTypePredicateSourceRejectsInvalidSpansAndTypes(t *testing.T) {
	tokens, err := lex(`INTEGER`)
	if err != nil {
		t.Fatal(err)
	}
	parser := &parser{src: `INTEGER`, toks: tokens}
	for _, span := range [][2]int{{0, 0}, {0, len(parser.src) + 1}} {
		if _, err := parser.typePredicateSource(span[0], span[1]); err == nil {
			t.Errorf("type predicate source accepted invalid span %v", span)
		}
	}
	parser.src = `UNKNOWN_TYPE`
	if _, err := parser.typePredicateSource(0, len(parser.src)); err == nil {
		t.Fatal("type predicate source accepted an unknown type")
	}
}

func TestScopedTransactionalSubqueryAndTypePredicate(t *testing.T) {
	q := mustParse(t, `CYPHER 25 FOR x IN [1,2] CALL (x) { WITH x RETURN x * 2 AS y } IN TRANSACTIONS OF 1 ROWS RETURN y ORDER BY y`)
	res, err := Exec(graph.New(), q)
	if err != nil {
		t.Fatal(err)
	}
	if got := col(res, 0); !reflect.DeepEqual(got, []any{int64(2), int64(4)}) {
		t.Fatalf("scoped subquery = %#v", got)
	}
	res, err = Exec(graph.New(), mustParse(t, `RETURN 1 IS :: INTEGER, "x" IS NOT :: INTEGER`))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(res.Rows[0], []any{true, true}) {
		t.Fatalf("type predicates = %#v", res.Rows)
	}
}

func TestScopedSubqueryImportsRemainVisibleAfterWith(t *testing.T) {
	result, err := Exec(graph.New(), mustParse(t, `CYPHER 25 UNWIND [2, 3] AS x CALL (x) { WITH 1 AS y WITH y + 1 AS z RETURN x * z AS product } RETURN product ORDER BY product`))
	if err != nil {
		t.Fatal(err)
	}
	want := [][]any{{int64(4)}, {int64(6)}}
	if !reflect.DeepEqual(result.Rows, want) {
		t.Fatalf("scope-clause imports were lost after WITH: got %#v, want %#v", result.Rows, want)
	}

	result, err = Exec(graph.New(), mustParse(t, `CYPHER 25 UNWIND [2, 3] AS x CALL (x) { WITH * RETURN x * 2 AS product } RETURN product ORDER BY product`))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(result.Rows, [][]any{{int64(4)}, {int64(6)}}) {
		t.Fatalf("scope-clause import was lost through WITH *: %#v", result.Rows)
	}

	_, err = Exec(graph.New(), mustParse(t, `CYPHER 25 UNWIND [2] AS x CALL (x) { WITH 99 AS x RETURN x } RETURN x`))
	if err == nil || !strings.Contains(err.Error(), `scope-clause variable "x" cannot be redeclared`) {
		t.Fatalf("expected imported-variable redeclaration error, got %v", err)
	}
}

func TestTransactionalSubqueryOptionsParse(t *testing.T) {
	for _, query := range []struct {
		text        string
		concurrent  bool
		errorMode   string
		retryThen   string
		reportAlias string
		disjoint    string
		keyCount    int
	}{
		{`UNWIND [1] AS x CALL (x) { RETURN x AS out } IN TRANSACTIONS OF 1 ROW ON ERROR CONTINUE REPORT STATUS AS status RETURN out, status`, false, "CONTINUE", "", "status", "", 0},
		{`UNWIND [1] AS x CALL (x) { RETURN x AS out } IN 2 CONCURRENT TRANSACTIONS OF 10 ROWS ON ERROR RETRY FOR 2.5 SECONDS THEN BREAK REPORT STATUS AS status RETURN out, status`, true, "RETRY", "BREAK", "status", "", 0},
		{`UNWIND [1] AS x CALL (x) { RETURN x AS out } IN TRANSACTIONS OF 1 ROW ON ERROR RETRY FOR 2 SECONDS REPORT STATUS AS status RETURN out, status`, false, "RETRY", "", "status", "", 0},
		{`UNWIND [1] AS x CALL (x) { RETURN x AS out } IN TRANSACTIONS ON ERROR RETRY 0.5 SEC RETURN out`, false, "RETRY", "", "", "", 0},
		{`UNWIND [1] AS x CALL (x) { RETURN x AS out } IN TRANSACTIONS ON ERROR RETRY CASE WHEN 1 = 1 THEN 0.5 ELSE 1 END SECONDS RETURN out`, false, "RETRY", "", "", "", 0},
		{`UNWIND [1] AS x CALL (x) { RETURN x AS out } IN CONCURRENT TRANSACTIONS DISJOINT BY NONE ON ERROR CONTINUE REPORT STATUS AS status RETURN out, status`, true, "CONTINUE", "", "status", "NONE", 0},
		{`UNWIND [1] AS x CALL (x) { RETURN x AS out } IN CONCURRENT TRANSACTIONS DISJOINT BY AUTO REPORT STATUS AS status ON ERROR CONTINUE RETURN out, status`, true, "CONTINUE", "", "status", "AUTO", 0},
		{`UNWIND [1] AS x CALL (x) { RETURN x AS out } IN CONCURRENT TRANSACTIONS DISJOINT BY (x, x + 1) REPORT STATUS AS status ON ERROR CONTINUE RETURN out, status`, true, "CONTINUE", "", "status", "EXPRESSIONS", 2},
	} {
		t.Run(query.text, func(t *testing.T) {
			parsed := mustParse(t, query.text)
			if err := AnalyzeQuery(parsed); err != nil {
				t.Fatal(err)
			}
			clause, ok := parsed.Clauses[1].(SubqueryClause)
			if !ok {
				t.Fatalf("parsed clause = %T", parsed.Clauses[1])
			}
			if !clause.InTransactions || clause.Concurrent != query.concurrent || clause.OnError != query.errorMode || clause.RetryThen != query.retryThen || clause.ReportStatus != query.reportAlias || clause.DisjointMode != query.disjoint || len(clause.DisjointBy) != query.keyCount {
				t.Fatalf("subquery options = %+v", clause)
			}
			if query.retryThen != "" && (clause.Concurrency == nil || clause.RetryFor == nil) {
				t.Fatalf("concurrency/retry duration were not retained: %+v", clause)
			}
		})
	}
	invalid, err := Parse(`UNWIND [1] AS x CALL (x) { RETURN x } IN TRANSACTIONS DISJOINT BY (missing) RETURN x`)
	if err != nil {
		t.Fatal(err)
	}
	if err := AnalyzeQuery(invalid); err == nil {
		t.Fatal("undefined DISJOINT BY variable was accepted")
	}
	for _, query := range []string{
		`UNWIND [1] AS x CALL (x) { RETURN x } IN TRANSACTIONS DISJOINT BY NONE RETURN x`,
		`UNWIND [1] AS x WITH x, 2 AS y CALL (x) { RETURN x } IN CONCURRENT TRANSACTIONS DISJOINT BY (y) RETURN x`,
		`UNWIND [1] AS x CALL (x) { RETURN x } IN CONCURRENT TRANSACTIONS DISJOINT BY ([COUNT { RETURN x }]) RETURN x`,
	} {
		parsed, err := Parse(query)
		if err != nil {
			t.Fatal(err)
		}
		if err := AnalyzeQuery(parsed); err == nil {
			t.Errorf("invalid DISJOINT BY scope/placement was accepted: %s", query)
		}
	}
	parsed := mustParse(t, `CALL { RETURN 1 AS x } IN TRANSACTIONS REPORT STATUS AS s RETURN s`)
	if err := AnalyzeQuery(parsed); err == nil {
		t.Fatal("REPORT STATUS was accepted with the default FAIL mode")
	}
	for _, query := range []string{
		`UNWIND [1] AS x CALL (x) { RETURN x } IN TRANSACTIONS ON ERROR CONTINUE ON ERROR FAIL RETURN x`,
		`UNWIND [1] AS x CALL (x) { RETURN x } IN TRANSACTIONS ON ERROR CONTINUE REPORT STATUS AS first REPORT STATUS AS second RETURN x`,
	} {
		if _, err := Parse(query); err == nil {
			t.Errorf("duplicate transactional subquery modifier was accepted: %s", query)
		}
	}
}

func TestTransactionalReportStatusModes(t *testing.T) {
	for mode, want := range map[string]bool{
		"":         false,
		"FAIL":     false,
		"CONTINUE": true,
		"BREAK":    true,
		"RETRY":    true,
	} {
		if got := transactionalReportStatusAllowed(mode); got != want {
			t.Errorf("transactionalReportStatusAllowed(%q) = %t, want %t", mode, got, want)
		}
	}
}

func TestTransactionalSubqueryRetryTimeoutRequiresStaticExpression(t *testing.T) {
	for _, invalid := range []string{
		`UNWIND [0] AS retryTimeout CALL (retryTimeout) { RETURN retryTimeout AS out } IN TRANSACTIONS ON ERROR RETRY retryTimeout + 0.5 SEC RETURN out`,
		`UNWIND [1] AS x CALL (x) { RETURN x AS out } IN TRANSACTIONS ON ERROR RETRY CASE WHEN x = 1 THEN 0.5 ELSE 1 END SECONDS RETURN out`,
	} {
		if _, err := Exec(graph.New(), mustParse(t, invalid)); err == nil || !strings.Contains(err.Error(), "retry duration expression cannot reference variables") {
			t.Errorf("variable-dependent retry duration %q = %v, want semantic rejection", invalid, err)
		}
	}
	query := mustParse(t, `UNWIND [0] AS retryTimeout CALL (retryTimeout) { RETURN retryTimeout AS out } IN TRANSACTIONS ON ERROR RETRY 0.5 SEC RETURN out`)
	result, err := Exec(graph.New(), query)
	if err != nil {
		t.Fatalf("transactional subquery rejected a scoped retry-timeout expression: %v", err)
	}
	if !reflect.DeepEqual(result.Rows, [][]any{{int64(0)}}) {
		t.Fatalf("transactional retry-timeout expression result = %#v", result.Rows)
	}

	caseQuery := mustParse(t, `UNWIND [1] AS x CALL (x) { RETURN x AS out } IN TRANSACTIONS ON ERROR RETRY CASE WHEN 1 = 1 THEN 0.5 ELSE 1 END SECONDS RETURN out`)
	caseResult, err := Exec(graph.New(), caseQuery)
	if err != nil || !reflect.DeepEqual(caseResult.Rows, [][]any{{int64(1)}}) {
		t.Fatalf("CASE retry-timeout expression result = %#v, err=%v", caseResult, err)
	}
}

func TestConcurrentTransactionNegativeConcurrencyMustComeFromParameter(t *testing.T) {
	query := `UNWIND [1, 2] AS x CALL (x) { RETURN x AS value } IN -1 CONCURRENT TRANSACTIONS OF 1 ROW RETURN value`
	if _, err := Exec(graph.New(), mustParse(t, query)); err == nil || !strings.Contains(err.Error(), "supplied as a parameter") {
		t.Fatalf("negative literal concurrency error = %v", err)
	}
	parameterized := `UNWIND [1, 2] AS x CALL (x) { RETURN x AS value } IN $workers CONCURRENT TRANSACTIONS OF 1 ROW RETURN value ORDER BY value`
	for name, value := range map[string]int64{"negative": -1, "minimum-int64": math.MinInt64} {
		result, err := ExecParams(graph.New(), mustParse(t, parameterized), Params{"workers": value})
		if err != nil || !reflect.DeepEqual(result.Rows, [][]any{{int64(1)}, {int64(2)}}) {
			t.Errorf("%s concurrency parameter = rows %#v, err %v", name, result.Rows, err)
		}
	}
}

func TestTransactionalSubqueryContextRestrictions(t *testing.T) {
	for _, source := range []string{
		`CREATE (:Outer) CALL { CREATE (:Inner) } IN TRANSACTIONS`,
		`CALL { CALL { CREATE (:Nested) } IN TRANSACTIONS } RETURN 1`,
		`CALL { CREATE (:Left) } IN TRANSACTIONS RETURN 1 UNION RETURN 2`,
		`CALL { CREATE (:Left) } IN TRANSACTIONS RETURN 1 UNION CALL { CREATE (:Right) } IN TRANSACTIONS RETURN 1`,
		`CALL { CREATE (:Before) RETURN 1 AS value } RETURN value CALL { CREATE (:After) } IN TRANSACTIONS`,
	} {
		t.Run(source, func(t *testing.T) {
			query := mustParse(t, source)
			if err := AnalyzeQuery(query); err == nil {
				t.Fatalf("transactional subquery placement was accepted: %s", source)
			}
		})
	}

	for _, source := range []string{
		`UNWIND [1] AS x CALL (x) { CREATE (:InsideBatch {x: x}) } IN TRANSACTIONS RETURN x`,
		`UNWIND [1] AS x CALL (x) { CREATE (:FirstBatch {x: x}) } IN TRANSACTIONS CALL (x) { CREATE (:SecondBatch {x: x}) } IN TRANSACTIONS RETURN x`,
		`MATCH (n:ReadOnly) CALL (n) { CREATE (:AfterRead {id: n.id}) } IN TRANSACTIONS RETURN n`,
	} {
		t.Run("valid/"+source, func(t *testing.T) {
			query := mustParse(t, source)
			if err := AnalyzeQuery(query); err != nil {
				t.Fatalf("valid transactional subquery placement was rejected: %v", err)
			}
		})
	}
}

func TestDisjointBatchSchedulerSerializesSharedKeys(t *testing.T) {
	key := PropExpr{Target: VarExpr{Name: "item"}, Key: "key"}
	query := SubqueryClause{DisjointMode: "EXPRESSIONS", DisjointBy: []Expr{key}}
	batches := []transactionBatch{
		{scopes: []row{{"item": map[string]any{"key": "shared"}}}},
		{scopes: []row{{"item": map[string]any{"key": "independent"}}}},
		{scopes: []row{{"item": map[string]any{"key": "shared"}}}},
	}
	waves, err := disjointBatchWaves(graph.New(), nil, query, batches, 2)
	if err != nil || !reflect.DeepEqual(waves, [][]int{{0, 1}, {2}}) {
		t.Fatalf("disjoint scheduler waves = %#v, err=%v", waves, err)
	}

	query = SubqueryClause{DisjointMode: "AUTO"}
	batches = []transactionBatch{
		{scopes: []row{{"node": &graph.Node{ID: 42}}}},
		{scopes: []row{{"node": &graph.Node{ID: 42}}}},
	}
	waves, err = disjointBatchWaves(graph.New(), nil, query, batches, 2)
	if err != nil || !reflect.DeepEqual(waves, [][]int{{0, 1}}) {
		t.Fatalf("AUTO without inferred lock expressions over-restricted graph inputs: waves = %#v, err=%v", waves, err)
	}
	batches = []transactionBatch{
		{scopes: []row{{"line": map[string]any{"movieId": int64(7), "year": int64(2020)}}}},
		{scopes: []row{{"line": map[string]any{"movieId": int64(7), "year": int64(2021)}}}},
	}
	waves, err = disjointBatchWaves(graph.New(), nil, query, batches, 2)
	if err != nil || !reflect.DeepEqual(waves, [][]int{{0, 1}}) {
		t.Fatalf("AUTO without inferred lock expressions over-restricted imported maps: waves = %#v, err=%v", waves, err)
	}

	parsed := mustParse(t, `UNWIND [1, 2, 3] AS x CALL (x) { MERGE (p:Person {email: x}) } IN CONCURRENT TRANSACTIONS DISJOINT BY AUTO RETURN x`)
	subquery, ok := parsed.Clauses[1].(SubqueryClause)
	if !ok {
		t.Fatalf("transaction clause type = %T", parsed.Clauses[1])
	}
	batches = []transactionBatch{
		{scopes: []row{{"x": int64(7)}}},
		{scopes: []row{{"x": int64(8)}}},
		{scopes: []row{{"x": int64(7)}}},
	}
	params := Params{"__gql.statsConstraints": []any{
		map[string]any{"type": "NODE_UNIQUENESS", "label": "Person", "properties": []any{"email"}},
	}}
	waves, err = disjointBatchWaves(graph.New(), params, subquery, batches, 2)
	if err != nil || !reflect.DeepEqual(waves, [][]int{{0, 1}, {2}}) {
		t.Fatalf("AUTO did not infer and schedule unique MERGE keys: waves = %#v, err=%v", waves, err)
	}

	composite := mustParse(t, `UNWIND [1, 2, 3] AS x CALL (x) { MERGE (p:TenantRecord {tenant: x.tenant, slug: x.slug}) } IN CONCURRENT TRANSACTIONS DISJOINT BY AUTO RETURN x`)
	subquery, ok = composite.Clauses[1].(SubqueryClause)
	if !ok {
		t.Fatalf("composite transaction clause type = %T", composite.Clauses[1])
	}
	params["__gql.statsConstraints"] = []any{
		map[string]any{"type": "NODE_KEY", "label": "TenantRecord", "properties": []any{"tenant", "slug"}},
	}
	batches = []transactionBatch{
		{scopes: []row{{"x": map[string]any{"tenant": "acme", "slug": "one"}}}},
		{scopes: []row{{"x": map[string]any{"tenant": "acme", "slug": "two"}}}},
		{scopes: []row{{"x": map[string]any{"tenant": "acme", "slug": "one"}}}},
	}
	waves, err = disjointBatchWaves(graph.New(), params, subquery, batches, 2)
	if err != nil || !reflect.DeepEqual(waves, [][]int{{0, 1}, {2}}) {
		t.Fatalf("AUTO composite key inference did not compare full tuples: waves = %#v, err=%v", waves, err)
	}

	relationship := mustParse(t, `UNWIND [1, 2] AS x CALL (x) { MERGE ()-[r:LIKES {key: x}]->() } IN CONCURRENT TRANSACTIONS DISJOINT BY AUTO RETURN x`)
	subquery, ok = relationship.Clauses[1].(SubqueryClause)
	if !ok {
		t.Fatalf("relationship transaction clause type = %T", relationship.Clauses[1])
	}
	params["__gql.statsConstraints"] = []any{
		map[string]any{"type": "RELATIONSHIP_UNIQUENESS", "relationshipTypes": []any{"LIKES"}, "properties": []any{"key"}},
	}
	batches = []transactionBatch{
		{scopes: []row{{"x": int64(7)}}},
		{scopes: []row{{"x": int64(8)}}},
		{scopes: []row{{"x": int64(7)}}},
	}
	waves, err = disjointBatchWaves(graph.New(), params, subquery, batches, 2)
	if err != nil || !reflect.DeepEqual(waves, [][]int{{0, 1}, {2}}) {
		t.Fatalf("AUTO relationship uniqueness inference did not schedule duplicate keys: waves = %#v, err=%v", waves, err)
	}

	create := mustParse(t, `UNWIND [1, 2, 3] AS item CALL (item) { CREATE (:Person {email: item.email}) } IN CONCURRENT TRANSACTIONS DISJOINT BY AUTO RETURN item`)
	subquery, ok = create.Clauses[1].(SubqueryClause)
	if !ok {
		t.Fatalf("CREATE transaction clause type = %T", create.Clauses[1])
	}
	params["__gql.statsConstraints"] = []any{
		map[string]any{"type": "NODE_UNIQUENESS", "label": "Person", "properties": []any{"email"}},
	}
	batches = []transactionBatch{
		{scopes: []row{{"item": map[string]any{"email": "shared"}}}},
		{scopes: []row{{"item": map[string]any{"email": "independent"}}}},
		{scopes: []row{{"item": map[string]any{"email": "shared"}}}},
	}
	waves, err = disjointBatchWaves(graph.New(), params, subquery, batches, 2)
	if err != nil || !reflect.DeepEqual(waves, [][]int{{0, 1}, {2}}) {
		t.Fatalf("AUTO did not infer and schedule constrained CREATE keys: waves = %#v, err=%v", waves, err)
	}
}

func TestAutoDisjointSchedulesComputedUniqueKeysWithoutCallingUnsafeFunctions(t *testing.T) {
	parsed := mustParse(t, `UNWIND $items AS item CALL (item) { CREATE (:Person {email: toLower(item.email)}) } IN CONCURRENT TRANSACTIONS DISJOINT BY AUTO RETURN item`)
	subquery, ok := parsed.Clauses[1].(SubqueryClause)
	if !ok {
		t.Fatalf("transaction clause type = %T", parsed.Clauses[1])
	}
	params := Params{
		"items": []any{
			map[string]any{"email": "Alice"},
			map[string]any{"email": "BOB"},
			map[string]any{"email": "ALICE"},
		},
		"__gql.statsConstraints": []any{
			map[string]any{"type": "NODE_UNIQUENESS", "label": "Person", "properties": []any{"email"}},
		},
	}
	expressions := autoDisjointExpressions(subquery.Clauses, params, map[string]bool{"item": true})
	if len(expressions) != 1 {
		t.Fatalf("inferred AUTO lock expressions = %#v, want one computed unique key", expressions)
	}
	batches := []transactionBatch{
		{scopes: []row{{"item": map[string]any{"email": "Alice"}}}},
		{scopes: []row{{"item": map[string]any{"email": "BOB"}}}},
		{scopes: []row{{"item": map[string]any{"email": "ALICE"}}}},
	}
	waves, err := disjointBatchWaves(graph.New(), params, subquery, batches, 2)
	if err != nil || !reflect.DeepEqual(waves, [][]int{{0, 1}, {2}}) {
		t.Fatalf("AUTO did not serialize equal normalized unique keys: waves = %#v, err=%v", waves, err)
	}

	for _, call := range []CallExpr{
		{Name: "rand"},
		{Name: "randomUUID"},
		{Name: "userCallback"},
	} {
		if isSafeAutoLockExpression(call) {
			t.Errorf("AUTO lock inference accepted unsafe call %q", call.Name)
		}
	}
}

func TestAutoDisjointInfersUniqueKeysFromMatchedWriteTargets(t *testing.T) {
	tests := []struct {
		name        string
		query       string
		constraints []any
		items       []any
	}{
		{
			name:  "node unique key",
			query: `UNWIND $items AS item CALL (item) { MATCH (p:Person) WHERE p.email = item.email SET p.touched = item.value } IN CONCURRENT TRANSACTIONS DISJOINT BY AUTO RETURN item`,
			constraints: []any{
				map[string]any{"type": "NODE_UNIQUENESS", "label": "Person", "properties": []any{"email"}},
			},
			items: []any{
				map[string]any{"email": "alice", "value": 1},
				map[string]any{"email": "bob", "value": 2},
				map[string]any{"email": "alice", "value": 3},
			},
		},
		{
			name:  "relationship unique key",
			query: `UNWIND $items AS item CALL (item) { MATCH ()-[r:LIKES {key: item.key}]->() REMOVE r.touched } IN CONCURRENT TRANSACTIONS DISJOINT BY AUTO RETURN item`,
			constraints: []any{
				map[string]any{"type": "RELATIONSHIP_UNIQUENESS", "relationshipTypes": []any{"LIKES"}, "properties": []any{"key"}},
			},
			items: []any{
				map[string]any{"key": "shared"},
				map[string]any{"key": "other"},
				map[string]any{"key": "shared"},
			},
		},
		{
			name:  "relationship unique key predicate",
			query: `UNWIND $items AS item CALL (item) { MATCH ()-[r:LIKES]->() WHERE r.key = item.key SET r.touched = true } IN CONCURRENT TRANSACTIONS DISJOINT BY AUTO RETURN item`,
			constraints: []any{
				map[string]any{"type": "RELATIONSHIP_UNIQUENESS", "relationshipTypes": []any{"LIKES"}, "properties": []any{"key"}},
			},
			items: []any{
				map[string]any{"key": "shared"},
				map[string]any{"key": "other"},
				map[string]any{"key": "shared"},
			},
		},
		{
			name:  "node composite key",
			query: `UNWIND $items AS item CALL (item) { MATCH (p:Tenant {tenant: item.tenant, slug: item.slug}) SET p.touched = true } IN CONCURRENT TRANSACTIONS DISJOINT BY AUTO RETURN item`,
			constraints: []any{
				map[string]any{"type": "NODE_KEY", "label": "Tenant", "properties": []any{"tenant", "slug"}},
			},
			items: []any{
				map[string]any{"tenant": "acme", "slug": "one"},
				map[string]any{"tenant": "acme", "slug": "two"},
				map[string]any{"tenant": "acme", "slug": "one"},
			},
		},
		{
			name:  "relationship composite key",
			query: `UNWIND $items AS item CALL (item) { MATCH ()-[r:MEMBER_OF {tenant: item.tenant, slug: item.slug}]->() SET r.touched = true } IN CONCURRENT TRANSACTIONS DISJOINT BY AUTO RETURN item`,
			constraints: []any{
				map[string]any{"type": "RELATIONSHIP_KEY", "relationshipTypes": []any{"MEMBER_OF"}, "properties": []any{"tenant", "slug"}},
			},
			items: []any{
				map[string]any{"tenant": "acme", "slug": "one"},
				map[string]any{"tenant": "acme", "slug": "two"},
				map[string]any{"tenant": "acme", "slug": "one"},
			},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			parsed := mustParse(t, test.query)
			subquery, ok := parsed.Clauses[1].(SubqueryClause)
			if !ok {
				t.Fatalf("transaction clause type = %T", parsed.Clauses[1])
			}
			params := Params{"items": test.items, "__gql.statsConstraints": test.constraints}
			batches := make([]transactionBatch, len(test.items))
			for index, item := range test.items {
				batches[index] = transactionBatch{scopes: []row{{"item": item}}}
			}
			inferred := autoDisjointExpressions(subquery.Clauses, params, map[string]bool{"item": true})
			if len(inferred) != 1 {
				t.Fatalf("AUTO inferred lock expressions = %#v, want one unique-key lock", inferred)
			}
			waves, err := disjointBatchWaves(graph.New(), params, subquery, batches, 2)
			if err != nil || !reflect.DeepEqual(waves, [][]int{{0, 1}, {2}}) {
				t.Fatalf("AUTO did not serialize batches targeting the same uniquely matched entity: waves=%#v err=%v", waves, err)
			}
		})
	}
}

func TestAutoDisjointMatchEqualityPropertyExtraction(t *testing.T) {
	equality := func(variable, property, input string) Expr {
		return BinExpr{
			Op: "=",
			L:  PropExpr{Target: VarExpr{Name: variable}, Key: property},
			R:  PropExpr{Target: VarExpr{Name: input}, Key: property},
		}
	}
	patterns := []Pattern{
		{
			Prefix: &Pattern{Elements: []PatternElem{NodeElem{Var: "prefix"}}},
			Elements: []PatternElem{
				NodeElem{Var: "node", Where: equality("node", "age", "item")},
				RelElem{Var: "relationship"},
			},
		},
		{Quantified: &QuantifiedPattern{
			Pattern: Pattern{Elements: []PatternElem{NodeElem{Var: "group"}}},
			Where:   equality("group", "slug", "item"),
		}},
	}
	predicate := BinExpr{Op: "AND", L: equality("prefix", "email", "item"), R: equality("relationship", "key", "item")}
	got := autoDisjointMatchEqualityProperties(patterns, predicate)
	want := map[string]map[string]Expr{
		"prefix":       {"email": PropExpr{Target: VarExpr{Name: "item"}, Key: "email"}},
		"node":         {"age": PropExpr{Target: VarExpr{Name: "item"}, Key: "age"}},
		"relationship": {"key": PropExpr{Target: VarExpr{Name: "item"}, Key: "key"}},
		"group":        {"slug": PropExpr{Target: VarExpr{Name: "item"}, Key: "slug"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("MATCH equality properties = %#v, want %#v", got, want)
	}
	for name, predicate := range map[string]Expr{
		"non-equality":        BinExpr{Op: ">", L: PropExpr{Target: VarExpr{Name: "node"}, Key: "age"}, R: PropExpr{Target: VarExpr{Name: "item"}, Key: "age"}},
		"unsafe-value":        BinExpr{Op: "=", L: PropExpr{Target: VarExpr{Name: "node"}, Key: "age"}, R: CallExpr{Name: "rand"}},
		"unknown-variable":    equality("other", "age", "item"),
		"non-variable-target": BinExpr{Op: "=", L: PropExpr{Target: PropExpr{Target: VarExpr{Name: "node"}, Key: "nested"}, Key: "age"}, R: PropExpr{Target: VarExpr{Name: "item"}, Key: "age"}},
	} {
		if got := autoDisjointMatchEqualityProperties([]Pattern{{Elements: []PatternElem{NodeElem{Var: "node"}}}}, predicate); len(got) != 0 {
			t.Errorf("%s predicate inferred unsafe/unbound MATCH key: %#v", name, got)
		}
	}
}

func TestAutoDisjointSchedulesSharedWrittenNodeEndpoints(t *testing.T) {
	for _, test := range []struct {
		name        string
		query       string
		wantDetails string
	}{
		{
			name:  "CREATE relationship with explicit scope",
			query: `UNWIND [1] AS x CALL (node) { CREATE (node)-[:AUTO_LINK]->(:AutoCreated) } IN CONCURRENT TRANSACTIONS DISJOINT BY AUTO RETURN x`,
		},
		{
			name:  "CREATE relationship with wildcard scope",
			query: `UNWIND [1] AS x CALL (*) { CREATE (node)-[:AUTO_LINK]->(:AutoCreated) } IN CONCURRENT TRANSACTIONS DISJOINT BY AUTO RETURN x`,
		},
		{
			name:  "CREATE relationship with legacy importing WITH",
			query: `UNWIND [1] AS x CALL { WITH node CREATE (node)-[:AUTO_LINK]->(:AutoCreated) } IN CONCURRENT TRANSACTIONS DISJOINT BY AUTO RETURN x`,
		},
		{
			name:  "SET imported node property",
			query: `UNWIND [1] AS x CALL (node) { SET node.value = 1 } IN CONCURRENT TRANSACTIONS DISJOINT BY AUTO RETURN x`,
		},
		{
			name:  "REMOVE imported node property",
			query: `UNWIND [1] AS x CALL (node) { REMOVE node.value } IN CONCURRENT TRANSACTIONS DISJOINT BY AUTO RETURN x`,
		},
		{
			name:  "DELETE imported node",
			query: `UNWIND [1] AS x CALL (node) { DELETE node } IN CONCURRENT TRANSACTIONS DISJOINT BY AUTO RETURN x`,
		},
		{
			name:        "DELETE list of imported nodes",
			query:       `UNWIND [1] AS x CALL (node, other) { DELETE [node, other] } IN CONCURRENT TRANSACTIONS DISJOINT BY AUTO RETURN x`,
			wantDetails: "DISJOINT BY (node, other)",
		},
		{
			name:  "MERGE relationship with explicit scope",
			query: `UNWIND [1] AS x CALL (node) { MERGE (node)-[:AUTO_LINK]->(:AutoMerged) } IN CONCURRENT TRANSACTIONS DISJOINT BY AUTO RETURN x`,
		},
		{
			name:  "MERGE relationship with wildcard scope",
			query: `UNWIND [1] AS x CALL (*) { MERGE (node)-[:AUTO_LINK]->(:AutoMerged) } IN CONCURRENT TRANSACTIONS DISJOINT BY AUTO RETURN x`,
		},
		{
			name:  "MERGE relationship with legacy importing WITH",
			query: `UNWIND [1] AS x CALL { WITH node MERGE (node)-[:AUTO_LINK]->(:AutoMerged) } IN CONCURRENT TRANSACTIONS DISJOINT BY AUTO RETURN x`,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			parsed := mustParse(t, test.query)
			transaction, ok := parsed.Clauses[1].(SubqueryClause)
			if !ok {
				t.Fatalf("transaction clause type = %T", parsed.Clauses[1])
			}
			wantDetails := test.wantDetails
			if wantDetails == "" {
				wantDetails = "DISJOINT BY (node)"
			}
			if details := transactionalSubqueryPlanDetails(transaction, nil, []string{"node", "other"}); !strings.Contains(details, wantDetails) {
				t.Fatalf("AUTO plan details did not include the imported endpoint for %s: %q", test.name, details)
			}
			batches := []transactionBatch{
				{scopes: []row{{"node": &graph.Node{ID: 42}, "other": &graph.Node{ID: 42}}}},
				{scopes: []row{{"node": &graph.Node{ID: 99}, "other": &graph.Node{ID: 99}}}},
				{scopes: []row{{"node": &graph.Node{ID: 42}, "other": &graph.Node{ID: 42}}}},
			}
			waves, err := disjointBatchWaves(graph.New(), nil, transaction, batches, 2)
			if err != nil || !reflect.DeepEqual(waves, [][]int{{0, 1}, {2}}) {
				t.Fatalf("AUTO endpoint lock waves = %#v, err=%v; want shared endpoint serialized", waves, err)
			}
		})
	}
}

func TestTransactionBatchOuterIdentifiers(t *testing.T) {
	for _, test := range []struct {
		name    string
		batches []transactionBatch
		want    []string
	}{
		{name: "no batches"},
		{name: "batch without scopes", batches: []transactionBatch{{}}},
		{
			name:    "sorted outer identifiers",
			batches: []transactionBatch{{scopes: []row{{"z": 1, "a": 2, "m": 3}}}},
			want:    []string{"a", "m", "z"},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := transactionBatchOuterIdentifiers(test.batches); !reflect.DeepEqual(got, test.want) {
				t.Fatalf("outer identifiers = %#v, want %#v", got, test.want)
			}
		})
	}
}

func TestRefreshTransactionalScopeUsesCurrentEntitiesRecursively(t *testing.T) {
	initial := graph.New()
	startID, err := initial.AddNode([]string{"RefreshStart"}, graph.Properties{"version": int64(1)})
	if err != nil {
		t.Fatal(err)
	}
	endID, err := initial.AddNode([]string{"RefreshEnd"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	relID, err := initial.AddRel("REFRESH_LINK", startID, endID, graph.Properties{"version": int64(1)})
	if err != nil {
		t.Fatal(err)
	}
	oldNode, oldRel := initial.Node(startID), initial.Rel(relID)
	current := graph.Clone(initial)
	if err := current.SetNodeProp(startID, "version", int64(2)); err != nil {
		t.Fatal(err)
	}
	if err := current.SetRelProp(relID, "version", int64(2)); err != nil {
		t.Fatal(err)
	}
	path := PathValue{oldNode, oldRel, initial.Node(endID)}
	scope := row{
		"node":    oldNode,
		"rel":     oldRel,
		"path":    path,
		"list":    []any{oldNode, map[string]any{"rel": oldRel}},
		"scalar":  int64(7),
		"nilNode": (*graph.Node)(nil),
		"nilRel":  (*graph.Relationship)(nil),
	}
	refreshed := refreshTransactionalScope(scope, current)
	if refreshed["node"] != current.Node(startID) || refreshed["rel"] != current.Rel(relID) {
		t.Fatalf("direct transactional entities were not refreshed: %#v", refreshed)
	}
	refreshedPath := refreshed["path"].(PathValue)
	if refreshedPath[0] != current.Node(startID) || refreshedPath[1] != current.Rel(relID) || refreshedPath[2] != current.Node(endID) {
		t.Fatalf("path entities were not refreshed: %#v", refreshedPath)
	}
	refreshedList := refreshed["list"].([]any)
	if refreshedList[0] != current.Node(startID) || refreshedList[1].(map[string]any)["rel"] != current.Rel(relID) {
		t.Fatalf("nested entities were not refreshed: %#v", refreshedList)
	}
	if refreshed["scalar"] != int64(7) || refreshed["nilNode"] != (*graph.Node)(nil) || refreshed["nilRel"] != (*graph.Relationship)(nil) {
		t.Fatalf("non-entity scope values changed: %#v", refreshed)
	}
	if oldNode.Props["version"] != int64(1) || oldRel.Props["version"] != int64(1) {
		t.Fatalf("refresh mutated the stale outer snapshot: node=%#v rel=%#v", oldNode.Props, oldRel.Props)
	}
	missing := refreshTransactionalValue(oldNode, graph.New())
	if missing != oldNode {
		t.Fatalf("deleted entity binding changed unexpectedly: %#v", missing)
	}
}

func TestAutoDisjointExpressionTraversalCoversWriteClauseShapes(t *testing.T) {
	boundNode := NodeElem{
		Var: "node", Labels: []string{"Person"},
		Props: map[string]Expr{"email": PropExpr{Target: VarExpr{Name: "item"}, Key: "email"}},
	}
	relationshipPattern := Pattern{Elements: []PatternElem{
		boundNode,
		RelElem{Types: []string{"LIKES"}, Props: map[string]Expr{"key": PropExpr{Target: VarExpr{Name: "item"}, Key: "key"}}},
		NodeElem{},
	}}
	quantifiedPattern := Pattern{
		Elements:   []PatternElem{NodeElem{}},
		Quantified: &QuantifiedPattern{Pattern: Pattern{Elements: []PatternElem{boundNode}}},
	}
	uniqueConstraints := []any{
		"malformed catalog entry",
		map[string]any{"type": "NODE_PROPERTY_TYPE", "label": "Person", "properties": []any{"email"}},
		map[string]any{"type": "NODE_KEY", "label": 42, "properties": []any{"email"}},
		map[string]any{"type": "NODE_KEY", "label": "Other", "properties": []any{"email"}},
		map[string]any{"type": "NODE_KEY", "label": "Person", "properties": []any{"missing"}},
		map[string]any{"type": "NODE_KEY", "label": "Person", "properties": []any{"email"}},
		map[string]any{"type": "RELATIONSHIP_KEY", "relationshipTypes": []any{"LIKES"}, "properties": []any{"key"}},
		map[string]any{"type": "RELATIONSHIP_KEY", "relationshipTypes": []any{"OTHER"}, "properties": []any{"key"}},
	}
	update := MergeClause{
		Pattern:  relationshipPattern,
		OnMatch:  []SetItem{{Kind: SetProp, Target: VarExpr{Name: "node"}}},
		OnCreate: []SetItem{{Kind: SetAllProps, Target: VarExpr{Name: "node"}}},
	}
	clauses := []Clause{
		CreateClause{Patterns: []Pattern{relationshipPattern, quantifiedPattern}},
		MergeClause{Pattern: relationshipPattern},
		ForeachClause{Updates: []Clause{update}},
		ConditionalClause{
			Branches: []ConditionalBranch{
				{Query: &Query{Clauses: []Clause{CreateClause{Patterns: []Pattern{relationshipPattern}}}}},
				{},
			},
			Else: &Query{Clauses: []Clause{MergeClause{Pattern: quantifiedPattern}}},
		},
		ConditionalClause{Branches: []ConditionalBranch{{Query: &Query{}}}},
		FinishClause{},
	}
	got := autoDisjointExpressions(clauses, Params{"__gql.statsConstraints": uniqueConstraints}, map[string]bool{"node": true})
	if len(got) == 0 {
		t.Fatal("AUTO lock inference returned no expressions for nested constrained writes")
	}
}

func TestAutoDisjointTraversesNestedCallScopes(t *testing.T) {
	parsed := mustParse(t, `UNWIND [1, 2] AS delta CALL (node, delta) { CALL (node, delta) { SET node.value = node.value + delta } } IN 2 CONCURRENT TRANSACTIONS OF 1 ROW DISJOINT BY AUTO RETURN delta`)
	outer, ok := parsed.Clauses[1].(SubqueryClause)
	if !ok {
		t.Fatalf("transactional clause type = %T", parsed.Clauses[1])
	}
	expressions := autoDisjointExpressions(outer.Clauses, nil, map[string]bool{"node": true, "delta": true})
	if !reflect.DeepEqual(expressions, []Expr{VarExpr{Name: "node"}}) {
		t.Fatalf("AUTO lock expressions from nested CALL = %#v; want the imported entity target", expressions)
	}

	g := graph.New()
	nodeID, err := g.AddNode([]string{"NestedCallAutoTarget"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	node := g.Node(nodeID)
	batches := []transactionBatch{
		{scopes: []row{{"node": node, "delta": int64(1)}}},
		{scopes: []row{{"node": node, "delta": int64(2)}}},
	}
	waves, err := disjointBatchWaves(g, nil, outer, batches, 2)
	if err != nil || !reflect.DeepEqual(waves, [][]int{{0}, {1}}) {
		t.Fatalf("AUTO did not serialize batches sharing a node written in nested CALL: waves=%#v err=%v", waves, err)
	}

	constantWrite := mustParse(t, `UNWIND [1, 2] AS delta CALL (delta) { CALL () { CREATE (:NestedAutoUnique {email: 'fixed'}) } } IN 2 CONCURRENT TRANSACTIONS OF 1 ROW DISJOINT BY AUTO RETURN delta`)
	constantOuter := constantWrite.Clauses[1].(SubqueryClause)
	uniqueParams := Params{"__gql.statsConstraints": []any{
		map[string]any{"type": "NODE_UNIQUENESS", "label": "NestedAutoUnique", "properties": []any{"email"}},
	}}
	constantExpressions := autoDisjointExpressions(constantOuter.Clauses, uniqueParams, map[string]bool{"delta": true})
	if len(constantExpressions) != 1 {
		t.Fatalf("AUTO lock expressions from an uncorrelated nested CALL = %#v; want its constrained CREATE key", constantExpressions)
	}
	constantBatches := []transactionBatch{
		{scopes: []row{{"delta": int64(1)}}},
		{scopes: []row{{"delta": int64(2)}}},
	}
	constantWaves, err := disjointBatchWaves(g, uniqueParams, constantOuter, constantBatches, 2)
	if err != nil || !reflect.DeepEqual(constantWaves, [][]int{{0}, {1}}) {
		t.Fatalf("AUTO did not schedule identical constrained keys in nested CALL separately: waves=%#v err=%v", constantWaves, err)
	}
}

func TestAutoDisjointDoesNotLeakAcrossNestedCallScopes(t *testing.T) {
	write := SetClause{Items: []SetItem{{Kind: SetProp, Target: VarExpr{Name: "local"}}}}
	nested := SubqueryClause{
		HasScopeClause: true,
		Scope:          []string{"local"},
		Clauses:        []Clause{write},
	}
	got := autoDisjointExpressions([]Clause{nested}, nil, map[string]bool{"outer": true})
	if len(got) != 0 {
		t.Fatalf("AUTO inferred a lock key for a nested CALL variable outside the transactional imports: %#v", got)
	}
	nested.InTransactions = true
	got = autoDisjointExpressions([]Clause{nested}, nil, map[string]bool{"local": true})
	if len(got) != 0 {
		t.Fatalf("AUTO traversed a nested transactional CALL clause: %#v", got)
	}
}

func TestAutoDisjointRecognizesPropertyUniquenessCatalogKinds(t *testing.T) {
	for _, test := range []struct {
		kind       string
		entityKind string
		want       bool
	}{
		{"PROPERTY_UNIQUENESS", "NODE", true},
		{"NODE_PROPERTY_UNIQUENESS", "NODE", true},
		{"NODE_KEY", "NODE", true},
		{"RELATIONSHIP_UNIQUENESS", "RELATIONSHIP", true},
		{"RELATIONSHIP_PROPERTY_UNIQUENESS", "RELATIONSHIP", true},
		{"RELATIONSHIP_KEY", "RELATIONSHIP", true},
		{"NODE_PROPERTY_UNIQUENESS", "RELATIONSHIP", false},
		{"RELATIONSHIP_PROPERTY_UNIQUENESS", "NODE", false},
		{"NODE_PROPERTY_TYPE", "NODE", false},
	} {
		t.Run(test.kind+"/"+test.entityKind, func(t *testing.T) {
			constraint := map[string]any{"type": test.kind}
			if got := autoDisjointUniqueConstraint(constraint, test.entityKind); got != test.want {
				t.Fatalf("autoDisjointUniqueConstraint(%q, %q) = %t, want %t", test.kind, test.entityKind, got, test.want)
			}
		})
	}
}

func TestConfiguredConcurrentBatchStrategyAndExplicitOverrides(t *testing.T) {
	const setting = "dbms.cypher.transactions.default_subquery_batch_strategy"
	if err := setDBMSConfigValue(setting, "AUTO"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := setDBMSConfigValue(setting, ""); err != nil {
			t.Errorf("reset default batch strategy: %v", err)
		}
	})
	parsed := mustParse(t, `UNWIND [1, 2, 1] AS x CALL (x) { MERGE (p:Person {email: x}) } IN 3 CONCURRENT TRANSACTIONS RETURN x`)
	clause, ok := parsed.Clauses[1].(SubqueryClause)
	if !ok || clause.DisjointMode != "" {
		t.Fatalf("implicit batch strategy clause = %#v", parsed.Clauses[1])
	}
	batches := []transactionBatch{
		{scopes: []row{{"x": int64(1)}}},
		{scopes: []row{{"x": int64(2)}}},
		{scopes: []row{{"x": int64(1)}}},
	}
	params := Params{"__gql.statsConstraints": []any{
		map[string]any{"type": "NODE_UNIQUENESS", "label": "Person", "properties": []any{"email"}},
	}}
	waves, err := disjointBatchWaves(graph.New(), params, clause, batches, 3)
	if err != nil || !reflect.DeepEqual(waves, [][]int{{0, 1}, {2}}) {
		t.Fatalf("configured AUTO batch waves = %#v, err=%v", waves, err)
	}
	if err := setDBMSConfigValue(setting, "NONE"); err != nil {
		t.Fatal(err)
	}
	waves, err = disjointBatchWaves(graph.New(), params, clause, batches, 3)
	if err != nil || !reflect.DeepEqual(waves, [][]int{{0, 1, 2}}) {
		t.Fatalf("configured NONE batch waves = %#v, err=%v", waves, err)
	}
	clause.DisjointMode = "AUTO"
	waves, err = disjointBatchWaves(graph.New(), params, clause, batches, 3)
	if err != nil || !reflect.DeepEqual(waves, [][]int{{0, 1}, {2}}) {
		t.Fatalf("query-level AUTO did not override configured NONE: waves=%#v err=%v", waves, err)
	}
	clause.DisjointMode = "NONE"
	waves, err = disjointBatchWaves(graph.New(), params, clause, batches, 3)
	if err != nil || !reflect.DeepEqual(waves, [][]int{{0, 1, 2}}) {
		t.Fatalf("query-level NONE did not override configured AUTO: waves=%#v err=%v", waves, err)
	}
}

func TestTransactionalBatchSizeRejectsGraphEntityReferences(t *testing.T) {
	for _, query := range []string{
		`MATCH (n) CALL { RETURN 1 AS value } IN TRANSACTIONS OF n ROWS RETURN value`,
		`MATCH (n) CALL { RETURN 1 AS value } IN TRANSACTIONS OF n.age ROWS RETURN value`,
		`MATCH ()-[r:R]->() CALL { RETURN 1 AS value } IN TRANSACTIONS OF r.key ROWS RETURN value`,
	} {
		if _, err := Exec(graph.New(), mustParse(t, query)); err == nil || !strings.Contains(err.Error(), "batch size expression cannot reference variables") {
			t.Errorf("entity-dependent transaction batch size %q = %v, want semantic rejection", query, err)
		}
	}

	for _, query := range []string{
		`UNWIND [1, 2] AS batchSize CALL { RETURN 1 AS value } IN TRANSACTIONS OF 1 + 1 ROWS RETURN value ORDER BY value`,
		`MATCH (n) CALL { RETURN 1 AS value } IN TRANSACTIONS OF size([n IN [1, 2] | n]) ROWS RETURN value`,
	} {
		if _, err := Exec(graph.New(), mustParse(t, query)); err != nil {
			t.Errorf("scalar transaction batch-size expression %q rejected: %v", query, err)
		}
	}
}

func TestTransactionalRetryDurationRejectsVariablesAndAcceptsParameter(t *testing.T) {
	query := `UNWIND [1] AS retryFor CALL { RETURN 1 AS value } IN TRANSACTIONS ON ERROR RETRY FOR retryFor SECONDS RETURN value`
	queries := []string{
		query,
		`UNWIND [1] AS retryFor CALL { RETURN 1 AS value } IN TRANSACTIONS ON ERROR RETRY retryFor SECONDS RETURN value`,
	}
	for _, query := range queries {
		if _, err := Exec(graph.New(), mustParse(t, query)); err == nil || !strings.Contains(err.Error(), "retry duration expression cannot reference variables") {
			t.Errorf("variable-dependent retry duration for %q = %v, want semantic rejection", query, err)
		}
	}
	query = `UNWIND [1] AS row CALL { RETURN 1 AS value } IN TRANSACTIONS ON ERROR RETRY FOR $retryFor SECONDS RETURN row, value`
	if _, err := ExecParams(graph.New(), mustParse(t, query), Params{"retryFor": int64(1)}); err != nil {
		t.Fatalf("parameterized retry duration rejected: %v", err)
	}
}

func TestTransactionalSubqueryBatchCommitAndErrorModes(t *testing.T) {
	preserved, err := Exec(graph.New(), mustParse(t, `UNWIND [1, 2] AS x CALL (x) { UNWIND [x, x + 10] AS y RETURN y AS value } IN TRANSACTIONS OF 2 ROWS RETURN x, value ORDER BY x, value`))
	if err != nil || !reflect.DeepEqual(preserved.Rows, [][]any{{int64(1), int64(1)}, {int64(1), int64(11)}, {int64(2), int64(2)}, {int64(2), int64(12)}}) {
		t.Fatalf("transaction batch lost outer-row correlation: %#v err=%v", preserved, err)
	}
	concurrentPreserved, err := Exec(graph.New(), mustParse(t, `UNWIND [1, 2] AS x CALL (x) { UNWIND [x, x + 10] AS y RETURN y AS value } IN 2 CONCURRENT TRANSACTIONS OF 2 ROWS RETURN x, value ORDER BY x, value`))
	if err != nil || !reflect.DeepEqual(concurrentPreserved.Rows, preserved.Rows) {
		t.Fatalf("concurrent transaction batch lost outer-row correlation: %#v err=%v", concurrentPreserved, err)
	}

	g := graph.New()
	query := `UNWIND [1,0,2] AS x CALL (x) { CREATE (:T {x: x}) RETURN 1 / x AS value } IN TRANSACTIONS OF 1 ROW ON ERROR CONTINUE REPORT STATUS AS status RETURN value, status.committed, status.errorMessage`
	res, err := Exec(g, mustParse(t, query))
	if err != nil {
		t.Fatal(err)
	}
	if g.NodeCount() != 2 || res.RowCount() != 3 {
		t.Fatalf("continue committed %d nodes and returned %d rows: %#v", g.NodeCount(), res.RowCount(), res.Rows)
	}
	if !reflect.DeepEqual(res.Rows[0], []any{int64(1), true, nil}) || res.Rows[1][0] != nil || res.Rows[1][1] != false || res.Rows[1][2] != "/ by zero" || !reflect.DeepEqual(res.Rows[2], []any{int64(0), true, nil}) {
		t.Fatalf("continue/status rows = %#v", res.Rows)
	}

	g = graph.New()
	res, err = Exec(g, mustParse(t, `UNWIND [1, 0, 2] AS x CALL (x) { CREATE (:BatchFailure {x: x}) RETURN 1 / x AS value } IN TRANSACTIONS OF 2 ROWS ON ERROR CONTINUE REPORT STATUS AS status RETURN x, value, status.committed ORDER BY x`))
	if err != nil {
		t.Fatal(err)
	}
	if g.NodeCount() != 1 || !reflect.DeepEqual(res.Rows, [][]any{{int64(0), nil, false}, {int64(1), nil, false}, {int64(2), int64(0), true}}) {
		t.Fatalf("failed batch lost outer rows or rollback boundary: nodes=%d rows=%#v", g.NodeCount(), res.Rows)
	}

	g = graph.New()
	res, err = Exec(g, mustParse(t, `UNWIND [1,0,2] AS x CALL (x) { CREATE (:T {x: x}) RETURN 1 / x AS value } IN TRANSACTIONS OF 1 ROW ON ERROR BREAK REPORT STATUS AS status RETURN value, status.started, status.committed`))
	if err != nil {
		t.Fatal(err)
	}
	if g.NodeCount() != 1 || res.RowCount() != 3 || res.Rows[2][1] != false || res.Rows[2][2] != false {
		t.Fatalf("break did not preserve only completed batches: nodes=%d rows=%#v", g.NodeCount(), res.Rows)
	}

	g = graph.New()
	_, err = Exec(g, mustParse(t, `UNWIND [1,0] AS x CALL (x) { CREATE (:CommittedBeforeFailure {x: x}) RETURN 1 / x AS value } IN TRANSACTIONS OF 1 ROW RETURN value`))
	if err == nil || !strings.Contains(err.Error(), "Transactions committed: 1") || g.NodeCount() != 1 {
		t.Fatalf("default transaction failure = %v with %d persisted node(s); want committed-count suffix and first batch durable", err, g.NodeCount())
	}

	g = graph.New()
	_, err = Exec(g, mustParse(t, `UNWIND [1] AS x CALL (x) { CREATE (:IndependentBatch {x: x}) } IN TRANSACTIONS OF 1 ROW CREATE (:OuterWrite) RETURN 1 / 0`))
	if err == nil || g.NodeCount() != 1 {
		t.Fatalf("outer failure after committed transactional batch = %v with %d persisted node(s); want only the independently committed batch", err, g.NodeCount())
	}

	g = graph.New()
	_, err = Exec(g, mustParse(t, `UNWIND [1, 0] AS x CALL (x) { CREATE (:ConcurrentFailBatch {x: x}) RETURN 1 / x AS value } IN 2 CONCURRENT TRANSACTIONS OF 1 ROW RETURN value`))
	if err == nil || !strings.Contains(err.Error(), "Transactions committed: 1") ||
		g.NodeCountByLabel("ConcurrentFailBatch") != 1 {
		t.Fatalf("concurrent batch failure = %v with nodes %#v; want one independently committed batch and one rolled-back failure", err, g.NodesByLabel("ConcurrentFailBatch"))
	}
	if nodes := g.NodesByLabel("ConcurrentFailBatch"); len(nodes) != 1 {
		t.Fatalf("concurrent failure committed %d batch nodes, want exactly the successful batch", len(nodes))
	} else if node := g.Node(nodes[0]); node == nil || node.Props["x"] != int64(1) {
		t.Fatalf("concurrent failure committed unexpected node %#v", node)
	}

	g = graph.New()
	_, err = Exec(g, mustParse(t, `UNWIND [1, 0, 2] AS x CALL (x) { CREATE (:ConcurrentIndependentBatch {x: x}) RETURN 1 / x AS value } IN 3 CONCURRENT TRANSACTIONS OF 1 ROW ON ERROR CONTINUE REPORT STATUS AS status RETURN 1 / 0`))
	if err == nil || g.NodeCountByLabel("ConcurrentIndependentBatch") != 2 {
		t.Fatalf("concurrent outer failure = %v with %d successful batch node(s); want 2", err, g.NodeCountByLabel("ConcurrentIndependentBatch"))
	}
}

func TestTransactionErrorWithCommittedBatchesIsIdempotent(t *testing.T) {
	if got := transactionErrorWithCommittedBatches(nil, 2); got != nil {
		t.Fatalf("nil transaction error became %v", got)
	}
	wrapped := errors.New("batch failure")
	withCount := transactionErrorWithCommittedBatches(wrapped, 2)
	if withCount == nil || !strings.Contains(withCount.Error(), "Transactions committed: 2") {
		t.Fatalf("transaction error missing committed-batch count: %v", withCount)
	}
	if got := transactionErrorWithCommittedBatches(withCount, 7); got != withCount {
		t.Fatalf("already annotated transaction error was changed: got %v, want original %v", got, withCount)
	}
}

type transientCommitTestError struct{}

func (transientCommitTestError) Error() string              { return "transient commit conflict" }
func (transientCommitTestError) IsRetriableTransient() bool { return true }

type retriableSubqueryTestError bool

func (e retriableSubqueryTestError) Error() string     { return "explicitly classified subquery failure" }
func (e retriableSubqueryTestError) IsRetriable() bool { return bool(e) }

type temporaryOnlySubqueryTestError struct{}

func (temporaryOnlySubqueryTestError) Error() string   { return "temporary transport failure" }
func (temporaryOnlySubqueryTestError) Temporary() bool { return true }

type transientOnlySubqueryTestError struct{}

func (transientOnlySubqueryTestError) Error() string              { return "transient subquery failure" }
func (transientOnlySubqueryTestError) IsRetriableTransient() bool { return true }

func TestTransactionalSubqueryRetriesTransientCommitFailure(t *testing.T) {
	g := graph.New()
	commits := 0
	params := Params{TransactionBatchCommitParam: TransactionBatchCommitFunc(func(_, candidate *graph.Graph) error {
		commits++
		if commits == 1 {
			return transientCommitTestError{}
		}
		return nil
	})}
	query := mustParse(t, `UNWIND [7] AS x CALL (x) { CREATE (:Retried {value: x}) RETURN x AS out } IN TRANSACTIONS OF 1 ROW ON ERROR RETRY FOR 1 SECONDS RETURN out`)
	result, err := ExecParams(g, query, params)
	if err != nil {
		t.Fatalf("transaction did not recover from transient commit failure: %v", err)
	}
	if commits != 2 {
		t.Fatalf("commit attempts = %d, want 2", commits)
	}
	if result.RowCount() != 1 || result.Rows[0][0] != int64(7) || g.NodeCount() != 1 {
		t.Fatalf("retried batch result/state = rows %#v, nodes %d", result.Rows, g.NodeCount())
	}

	g = graph.New()
	commits = 0
	params = Params{TransactionBatchCommitParam: TransactionBatchCommitFunc(func(_, _ *graph.Graph) error {
		commits++
		if commits == 1 {
			return transientCommitTestError{}
		}
		return nil
	})}
	query = mustParse(t, `UNWIND [8] AS x CALL (x) { CREATE (:Retried {value: x}) RETURN x AS out } IN TRANSACTIONS OF 1 ROW ON ERROR RETRY FOR 0 SECONDS RETURN out`)
	result, err = ExecParams(g, query, params)
	if err != nil || commits != 2 || result.RowCount() != 1 || result.Rows[0][0] != int64(8) || g.NodeCount() != 1 {
		t.Fatalf("zero-duration retry did not attempt exactly one retry: commits=%d result=%#v err=%v nodes=%d", commits, result, err, g.NodeCount())
	}
}

func TestTransactionalSubqueryUsesConfiguredDefaultRetryTimeout(t *testing.T) {
	const setting = "dbms.cypher.transactions.default_subquery_retry_timeout"
	if err := setDBMSConfigValue(setting, "0s"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := setDBMSConfigValue(setting, ""); err != nil {
			t.Errorf("reset default retry timeout: %v", err)
		}
	})
	g := graph.New()
	attempts := 0
	params := Params{TransactionBatchCommitParam: TransactionBatchCommitFunc(func(_, _ *graph.Graph) error {
		attempts++
		return transientCommitTestError{}
	})}
	query := mustParse(t, `UNWIND [7] AS x CALL (x) { CREATE (:ConfiguredRetry {value: x}) RETURN x AS out } IN TRANSACTIONS OF 1 ROW ON ERROR RETRY RETURN out`)
	_, err := ExecParams(g, query, params)
	if err == nil || attempts != 2 || g.NodeCount() != 0 {
		t.Fatalf("configured zero-duration retry attempts=%d err=%v nodes=%d; want one retry and rollback", attempts, err, g.NodeCount())
	}
}

func TestSubqueryRetryDurationSaturatesAtGoDurationLimit(t *testing.T) {
	tests := []struct {
		name    string
		seconds float64
		want    time.Duration
		valid   bool
	}{
		{name: "zero", seconds: 0, want: 0, valid: true},
		{name: "fractional", seconds: 0.25, want: 250 * time.Millisecond, valid: true},
		{name: "large finite", seconds: 1e100, want: time.Duration(1<<63 - 1), valid: true},
		{name: "negative", seconds: -1, valid: false},
		{name: "positive infinity", seconds: math.Inf(1), valid: false},
		{name: "negative infinity", seconds: math.Inf(-1), valid: false},
		{name: "not a number", seconds: math.NaN(), valid: false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, valid := subqueryRetryDuration(test.seconds)
			if got != test.want || valid != test.valid {
				t.Fatalf("subqueryRetryDuration(%v) = (%v, %v), want (%v, %v)", test.seconds, got, valid, test.want, test.valid)
			}
		})
	}
}

func TestTransactionalSubqueryAcceptsRetryDurationBeyondGoDurationRange(t *testing.T) {
	result, err := Exec(graph.New(), mustParse(t, `UNWIND [1] AS x CALL (x) { RETURN x AS out } IN TRANSACTIONS ON ERROR RETRY FOR 1e100 SECONDS RETURN out`))
	if err != nil || result.RowCount() != 1 || result.Rows[0][0] != int64(1) {
		t.Fatalf("huge retry-duration query result = %#v, err=%v", result, err)
	}
}

func TestTransactionalSubqueryRetryFallbackContinueAndBreak(t *testing.T) {
	for _, test := range []struct {
		name         string
		fallback     string
		wantRows     [][]any
		wantAttempts int
	}{
		{
			name:     "continue",
			fallback: "CONTINUE",
			wantRows: [][]any{
				{int64(1), true, false, "transient commit conflict"},
				{int64(2), true, false, "transient commit conflict"},
			},
			wantAttempts: 4,
		},
		{
			name:     "break",
			fallback: "BREAK",
			wantRows: [][]any{
				{int64(1), true, false, "transient commit conflict"},
				{int64(2), false, false, nil},
			},
			wantAttempts: 2,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			g := graph.New()
			attempts := 0
			params := Params{TransactionBatchCommitParam: TransactionBatchCommitFunc(func(_, _ *graph.Graph) error {
				attempts++
				return transientCommitTestError{}
			})}
			query := mustParse(t, `UNWIND [1, 2] AS x CALL (x) { CREATE (:NeverCommitted {x: x}) RETURN x AS value } IN TRANSACTIONS OF 1 ROW ON ERROR RETRY FOR 0 SECONDS THEN `+test.fallback+` REPORT STATUS AS status RETURN x, status.started, status.committed, status.errorMessage`)
			result, err := ExecParams(g, query, params)
			if err != nil {
				t.Fatalf("retry fallback query failed: %v", err)
			}
			if attempts != test.wantAttempts || !reflect.DeepEqual(result.Rows, test.wantRows) || g.NodeCount() != 0 {
				t.Fatalf("fallback=%s attempts=%d rows=%#v nodes=%d; want attempts=%d rows=%#v nodes=0", test.fallback, attempts, result.Rows, g.NodeCount(), test.wantAttempts, test.wantRows)
			}
		})
	}
}

func TestTransactionalSubqueryRetryThenFailPreservesCommittedPrefix(t *testing.T) {
	g := graph.New()
	attempts := 0
	durable := g
	params := Params{TransactionBatchCommitParam: TransactionBatchCommitFunc(func(_, candidate *graph.Graph) error {
		attempts++
		if attempts > 1 {
			return transientCommitTestError{}
		}
		graph.ReplaceInto(durable, candidate)
		return nil
	})}
	query := mustParse(t, `UNWIND [1, 2] AS x CALL (x) { CREATE (:RetryThenFail {x: x}) RETURN x AS value } IN TRANSACTIONS OF 1 ROW ON ERROR RETRY FOR 0 SECONDS THEN FAIL RETURN value`)
	_, err := ExecParams(g, query, params)
	if err == nil {
		t.Fatal("RETRY THEN FAIL succeeded after exhausting retries")
	}
	if attempts != 3 {
		t.Fatalf("RETRY THEN FAIL commit attempts = %d, want first batch plus two attempts for the failed second batch", attempts)
	}
	if got := g.NodeCount(); got != 1 {
		t.Fatalf("RETRY THEN FAIL left %d nodes after the second batch failed, want the first committed batch only; err=%v", got, err)
	}
	firstBatch, queryErr := Exec(g, mustParse(t, `MATCH (n:RetryThenFail) RETURN n.x AS x`))
	if queryErr != nil || !reflect.DeepEqual(firstBatch.Rows, [][]any{{int64(1)}}) {
		t.Fatalf("RETRY THEN FAIL committed prefix rows = %#v, err=%v; want only batch 1", firstBatch.Rows, queryErr)
	}
}

func TestTransactionalBatchBoundsAvoidIntegerOverflow(t *testing.T) {
	maxInt := int(^uint(0) >> 1)
	if got := transactionBatchCount(2, maxInt); got != 1 {
		t.Fatalf("transactionBatchCount(2, MaxInt) = %d, want 1", got)
	}
	if got := transactionBatchEnd(2, 0, maxInt); got != 2 {
		t.Fatalf("transactionBatchEnd(2, 0, MaxInt) = %d, want 2", got)
	}
	if got := transactionBatchCount(5, 2); got != 3 {
		t.Fatalf("transactionBatchCount(5, 2) = %d, want 3", got)
	}
	for _, test := range []struct {
		offset int
		want   int
	}{{0, 2}, {2, 4}, {4, 5}} {
		if got := transactionBatchEnd(5, test.offset, 2); got != test.want {
			t.Errorf("transactionBatchEnd(5, %d, 2) = %d, want %d", test.offset, got, test.want)
		}
	}
}

func TestTransactionalRetryBackoffUsesExponentialScheduleWithinWindow(t *testing.T) {
	for _, test := range []struct {
		name      string
		duration  time.Duration
		wantWaits []time.Duration
		wantTries int
	}{
		{name: "zero duration still retries once", duration: 0, wantTries: 2},
		{
			name:      "runs the retry already scheduled before the deadline",
			duration:  350 * time.Millisecond,
			wantWaits: []time.Duration{100 * time.Millisecond, 200 * time.Millisecond, 400 * time.Millisecond},
			wantTries: 4,
		},
		{
			name:      "a window shorter than the initial delay schedules one retry",
			duration:  5 * time.Millisecond,
			wantWaits: []time.Duration{100 * time.Millisecond},
			wantTries: 2,
		},
		{
			name:      "stops before a backoff that would cross the window",
			duration:  4 * time.Second,
			wantWaits: []time.Duration{100 * time.Millisecond, 200 * time.Millisecond, 400 * time.Millisecond, 800 * time.Millisecond, time.Second, time.Second, time.Second},
			wantTries: 8,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			clock := time.Unix(0, 0)
			var waits []time.Duration
			attempts := 0
			outcome := retryTransactionBatchWithClock(func() transactionOutcome {
				attempts++
				return transactionOutcome{started: true, err: transientCommitTestError{}}
			}, SubqueryClause{OnError: "RETRY"}, test.duration, nil,
				func() time.Time { return clock },
				func(delay time.Duration, _ Params) error {
					waits = append(waits, delay)
					clock = clock.Add(delay)
					return nil
				},
			)
			if outcome.err == nil || attempts != test.wantTries || !reflect.DeepEqual(waits, test.wantWaits) {
				t.Fatalf("retry outcome=%+v attempts=%d waits=%v; want %d attempts and waits %v", outcome, attempts, waits, test.wantTries, test.wantWaits)
			}
		})
	}

	t.Run("successful first attempt is not retried", func(t *testing.T) {
		attempts := 0
		outcome := retryTransactionBatchWithClock(func() transactionOutcome {
			attempts++
			return transactionOutcome{started: true, rows: []row{{"value": int64(1)}}}
		}, SubqueryClause{OnError: "RETRY"}, time.Second, nil, time.Now,
			func(time.Duration, Params) error { t.Fatal("successful attempt unexpectedly waited"); return nil })
		if outcome.err != nil || attempts != 1 {
			t.Fatalf("successful first attempt outcome=%+v attempts=%d", outcome, attempts)
		}
	})
	t.Run("guaranteed first retry skips backoff after the window expires", func(t *testing.T) {
		const duration = time.Second
		base := time.Unix(0, 0)
		nowCalls := 0
		attempts := 0
		waits := 0
		outcome := retryTransactionBatchWithClock(func() transactionOutcome {
			attempts++
			return transactionOutcome{started: true, err: transientCommitTestError{}}
		}, SubqueryClause{OnError: "RETRY"}, duration, nil,
			func() time.Time {
				nowCalls++
				if nowCalls == 1 {
					return base
				}
				return base.Add(duration)
			}, func(time.Duration, Params) error {
				waits++
				return nil
			})
		if outcome.err == nil || attempts != 2 || waits != 0 {
			t.Fatalf("expired-window first retry outcome=%+v attempts=%d waits=%d; want one immediate guaranteed retry", outcome, attempts, waits)
		}
	})
	t.Run("retry scheduled before deadline still runs after oversleep", func(t *testing.T) {
		attempts := 0
		waits := 0
		clock := time.Unix(0, 0)
		outcome := retryTransactionBatchWithClock(func() transactionOutcome {
			attempts++
			return transactionOutcome{started: true, err: transientCommitTestError{}}
		}, SubqueryClause{OnError: "RETRY"}, time.Second, nil,
			func() time.Time { return clock }, func(delay time.Duration, _ Params) error {
				waits++
				if waits == 1 {
					clock = clock.Add(delay)
				} else {
					clock = clock.Add(time.Second)
				}
				return nil
			})
		if outcome.err == nil || attempts != 3 || waits != 2 {
			t.Fatalf("overslept retry outcome=%+v attempts=%d waits=%d; want one final attempt after the second scheduled wait", outcome, attempts, waits)
		}
	})
	t.Run("successful retry ends the schedule", func(t *testing.T) {
		attempts := 0
		clock := time.Unix(0, 0)
		outcome := retryTransactionBatchWithClock(func() transactionOutcome {
			attempts++
			if attempts == 1 {
				return transactionOutcome{started: true, err: transientCommitTestError{}}
			}
			return transactionOutcome{started: true, rows: []row{{"value": int64(1)}}}
		}, SubqueryClause{OnError: "RETRY"}, time.Second, nil,
			func() time.Time { return clock }, func(delay time.Duration, _ Params) error {
				clock = clock.Add(delay)
				return nil
			})
		if outcome.err != nil || attempts != 2 || !reflect.DeepEqual(outcome.rows, []row{{"value": int64(1)}}) {
			t.Fatalf("successful retry outcome=%+v attempts=%d", outcome, attempts)
		}
	})
	t.Run("non-retry mode returns the first transient failure", func(t *testing.T) {
		attempts := 0
		outcome := retryTransactionBatchWithClock(func() transactionOutcome {
			attempts++
			return transactionOutcome{started: true, err: transientCommitTestError{}}
		}, SubqueryClause{OnError: "CONTINUE"}, time.Second, nil, time.Now,
			func(time.Duration, Params) error { t.Fatal("non-retry mode unexpectedly waited"); return nil })
		if outcome.err == nil || attempts != 1 {
			t.Fatalf("non-retry outcome=%+v attempts=%d", outcome, attempts)
		}
	})
	t.Run("cancellation before retry stops immediately", func(t *testing.T) {
		probe := &retryCancellationProbe{}
		probe.cancelled.Store(true)
		attempts := 0
		outcome := retryTransactionBatchWithClock(func() transactionOutcome {
			attempts++
			return transactionOutcome{started: true, err: transientCommitTestError{}}
		}, SubqueryClause{OnError: "RETRY"}, time.Second, Params{"__gql.cancel": probe},
			time.Now, func(time.Duration, Params) error { t.Fatal("canceled retry unexpectedly waited"); return nil })
		if !errors.Is(outcome.err, ErrQueryTerminated) || attempts != 1 {
			t.Fatalf("canceled retry outcome=%+v attempts=%d", outcome, attempts)
		}
	})
	t.Run("wait failure returns without another attempt", func(t *testing.T) {
		waitErr := errors.New("retry wait interrupted")
		attempts := 0
		outcome := retryTransactionBatchWithClock(func() transactionOutcome {
			attempts++
			return transactionOutcome{started: true, err: transientCommitTestError{}}
		}, SubqueryClause{OnError: "RETRY"}, time.Second, nil, time.Now,
			func(time.Duration, Params) error { return waitErr })
		if !errors.Is(outcome.err, waitErr) || attempts != 1 {
			t.Fatalf("interrupted retry outcome=%+v attempts=%d", outcome, attempts)
		}
	})
	t.Run("later wait failure returns the most recent transient outcome", func(t *testing.T) {
		waitErr := errors.New("later retry wait interrupted")
		attempts := 0
		clock := time.Unix(0, 0)
		waits := 0
		outcome := retryTransactionBatchWithClock(func() transactionOutcome {
			attempts++
			return transactionOutcome{started: true, err: transientCommitTestError{}}
		}, SubqueryClause{OnError: "RETRY"}, time.Second, nil,
			func() time.Time { return clock }, func(delay time.Duration, _ Params) error {
				waits++
				if waits == 2 {
					return waitErr
				}
				clock = clock.Add(delay)
				return nil
			})
		if !errors.Is(outcome.err, waitErr) || attempts != 2 {
			t.Fatalf("later interrupted retry outcome=%+v attempts=%d", outcome, attempts)
		}
	})
	t.Run("cancellation after wait stops before the next attempt", func(t *testing.T) {
		probe := &retryCancellationProbe{}
		attempts := 0
		clock := time.Unix(0, 0)
		outcome := retryTransactionBatchWithClock(func() transactionOutcome {
			attempts++
			return transactionOutcome{started: true, err: transientCommitTestError{}}
		}, SubqueryClause{OnError: "RETRY"}, time.Second, Params{"__gql.cancel": probe},
			func() time.Time { return clock }, func(delay time.Duration, _ Params) error {
				clock = clock.Add(delay)
				probe.cancelled.Store(true)
				return nil
			})
		if !errors.Is(outcome.err, ErrQueryTerminated) || attempts != 1 {
			t.Fatalf("post-wait cancellation outcome=%+v attempts=%d", outcome, attempts)
		}
	})
}

func TestTransactionalSubqueryRetryReportsStatusWithoutFallback(t *testing.T) {
	for _, fallback := range []string{"", " THEN FAIL"} {
		name := "implicit FAIL"
		if fallback != "" {
			name = "explicit THEN FAIL"
		}
		t.Run(name, func(t *testing.T) {
			g := graph.New()
			attempts := 0
			params := Params{TransactionBatchCommitParam: TransactionBatchCommitFunc(func(_, _ *graph.Graph) error {
				attempts++
				if attempts == 1 {
					return transientCommitTestError{}
				}
				return nil
			})}
			queryText := `UNWIND [1] AS x CALL (x) { CREATE (:RetryReportStatus {value: x}) RETURN x AS out } IN TRANSACTIONS OF 1 ROW ON ERROR RETRY FOR 1 SECONDS` + fallback + ` REPORT STATUS AS status RETURN x, out, status.started, status.committed, status.errorMessage`
			result, err := ExecParams(g, mustParse(t, queryText), params)
			if err != nil {
				t.Fatalf("RETRY with REPORT STATUS and %s fallback was rejected: %v", name, err)
			}
			want := [][]any{{int64(1), int64(1), true, true, nil}}
			if attempts != 2 || !reflect.DeepEqual(result.Rows, want) || g.NodeCount() != 1 {
				t.Fatalf("RETRY REPORT STATUS (%s) attempts=%d rows=%#v nodes=%d; want 2 attempts, %#v, and 1 committed node", name, attempts, result.Rows, g.NodeCount(), want)
			}
		})
	}
}

func TestRetryableSubqueryErrorRecognizesWrappedRemoteTransientErrors(t *testing.T) {
	if retryableSubqueryError(nil) {
		t.Fatal("nil error was classified as retryable")
	}
	if !retryableSubqueryError(storage.ErrConflict) {
		t.Fatal("local optimistic commit conflict was not classified as retryable")
	}
	connectivityFailure := &neo4j.ConnectivityError{Inner: errors.New("connection dropped before transaction response")}
	if !retryableSubqueryError(connectivityFailure) {
		t.Fatal("Neo4j driver-retryable connectivity failure was not classified as retryable")
	}
	if !retryableSubqueryError(fmt.Errorf("remote routing failed: %w", connectivityFailure)) {
		t.Fatal("wrapped Neo4j driver-retryable connectivity failure was not classified as retryable")
	}
	if !retryableSubqueryError(transientOnlySubqueryTestError{}) {
		t.Fatal("IsRetriableTransient-only error was not classified as retryable")
	}
	transient := fmt.Errorf("remote transaction failed: %w", &neo4j.Neo4jError{
		Code: "Neo.TransientError.Transaction.Outdated",
	})
	if !retryableSubqueryError(transient) {
		t.Fatal("wrapped Neo4j transient error was not classified as retryable")
	}
	gqlTransient := fmt.Errorf("remote GQLSTATUS failure: %w", &neo4j.Neo4jError{
		GqlStatus:         "50N05",
		GqlClassification: "TRANSIENT_ERROR",
	})
	if !retryableSubqueryError(gqlTransient) {
		t.Fatal("wrapped GQLSTATUS transient error without a legacy Neo4j code was not classified as retryable")
	}
	clusterFailover := fmt.Errorf("remote transaction failed: %w", &neo4j.Neo4jError{
		Code: "Neo.ClientError.Cluster.NotALeader",
	})
	if !retryableSubqueryError(clusterFailover) {
		t.Fatal("wrapped retryable Neo4j cluster error was not classified as retryable")
	}
	for _, code := range []string{
		"Neo.TransientError.General.DatabaseUnavailable",
		"Neo.TransientError.Transaction.DeadlockDetected",
		"Neo.TransientError.Transaction.LockAcquisitionTimeout",
		"Neo.TransientError.Transaction.Outdated",
		"Neo.ClientError.Cluster.NotALeader",
		"Neo.ClientError.General.ForbiddenOnReadOnlyDatabase",
		"Neo.ClientError.Security.AuthorizationExpired",
	} {
		t.Run(code, func(t *testing.T) {
			remote := fmt.Errorf("remote transaction failed: %w", &neo4j.Neo4jError{Code: code})
			if !retryableSubqueryError(remote) {
				t.Fatalf("Neo4j error %q was not classified as retryable", code)
			}
		})
	}
	// Keep the transaction retry classifier aligned with Neo4j's documented
	// transient-error catalog, not only the lock/deadlock cases exercised by
	// the live retry harness. The Neo4j Go driver classifies these by code.
	for _, code := range []string{
		"Neo.TransientError.ChangeDataCapture.FutureIdentifier",
		"Neo.TransientError.Cluster.ReplicationFailure",
		"Neo.TransientError.General.DatabaseUnavailable",
		"Neo.TransientError.General.MemoryPoolOutOfMemoryError",
		"Neo.TransientError.General.OutOfMemoryError",
		"Neo.TransientError.General.StackOverFlowError",
		"Neo.TransientError.General.TransactionMemoryLimit",
		"Neo.TransientError.Invalid.ResourceExhaustion",
		"Neo.TransientError.Request.NoThreadsAvailable",
		"Neo.TransientError.Security.AuthProviderFailed",
		"Neo.TransientError.Security.AuthProviderTimeout",
		"Neo.TransientError.Security.ModifiedConcurrently",
		"Neo.TransientError.Statement.ExecutionTimeout",
		"Neo.TransientError.Statement.RemoteExecutionTransientError",
		"Neo.TransientError.Transaction.BookmarkTimeout",
		"Neo.TransientError.Transaction.ConstraintsChanged",
		"Neo.TransientError.Transaction.DeadlockDetected",
		"Neo.TransientError.Transaction.Interrupted",
		"Neo.TransientError.Transaction.LeaderSwitch",
		"Neo.TransientError.Transaction.LeaseExpired",
		"Neo.TransientError.Transaction.LockAcquisitionTimeout",
		"Neo.TransientError.Transaction.MaximumTransactionLimitReached",
		"Neo.TransientError.Transaction.Outdated",
		"Neo.TransientError.Transaction.QueryExecutionFailedOnTransaction",
	} {
		t.Run("documented transient/"+code, func(t *testing.T) {
			remote := fmt.Errorf("remote transient failure: %w", &neo4j.Neo4jError{Code: code})
			if !retryableSubqueryError(remote) {
				t.Fatalf("documented Neo4j transient error %q was not classified as retryable", code)
			}
		})
	}
	for _, code := range []string{
		"Neo.TransientError.Transaction.LockClientStopped",
		"Neo.TransientError.Transaction.Terminated",
	} {
		t.Run("driver-reclassified legacy error/"+code, func(t *testing.T) {
			remote := fmt.Errorf("legacy server error: %w", &neo4j.Neo4jError{Code: code})
			if retryableSubqueryError(remote) {
				t.Fatalf("driver-reclassified legacy error %q was incorrectly retried", code)
			}
		})
	}
	if retryableSubqueryError(&neo4j.Neo4jError{Code: "Neo.ClientError.Cluster.ReplicaNotCaughtUp"}) {
		t.Fatal("cluster ReplicaNotCaughtUp client error was incorrectly classified as retryable")
	}
	clientError := fmt.Errorf("remote transaction failed: %w", &neo4j.Neo4jError{
		Code: "Neo.ClientError.Statement.SyntaxError",
	})
	if retryableSubqueryError(clientError) {
		t.Fatal("Neo4j client error was incorrectly classified as retryable")
	}
	gqlClientError := &neo4j.Neo4jError{
		GqlStatus:         "42N01",
		GqlClassification: "CLIENT_ERROR",
	}
	if retryableSubqueryError(gqlClientError) {
		t.Fatal("GQLSTATUS client error without a legacy Neo4j code was incorrectly classified as retryable")
	}
	wrappedTransientMarker := fmt.Errorf("wrapped transient commit failure: %w", transientCommitTestError{})
	if !retryableSubqueryError(wrappedTransientMarker) {
		t.Fatal("wrapped explicit transient error was not classified as retryable")
	}
	if retryableSubqueryError(temporaryOnlySubqueryTestError{}) {
		t.Fatal("Temporary() alone was incorrectly classified as a transaction-transient error")
	}
	if !retryableSubqueryError(retriableSubqueryTestError(true)) {
		t.Fatal("explicitly retryable error was not classified as retryable")
	}
	if retryableSubqueryError(retriableSubqueryTestError(false)) {
		t.Fatal("driver-classified non-retryable failure was incorrectly retried")
	}
}

// TestRetryableSubqueryErrorWithDriverPoolTimeout is an opt-in live probe. It
// holds the only connection in a Neo4j Go-driver pool, forces a second session
// to time out while acquiring a connection, and verifies that the transaction
// retry classifier recognizes the driver's real PoolTimeout error.
func TestRetryableSubqueryErrorWithDriverPoolTimeout(t *testing.T) {
	uri := os.Getenv("GQLITE_NEO4J_POOL_TIMEOUT_URI")
	if uri == "" {
		t.Skip("set GQLITE_NEO4J_POOL_TIMEOUT_URI to run the live driver-pool probe")
	}
	username := os.Getenv("GQLITE_NEO4J_POOL_TIMEOUT_USER")
	if username == "" {
		username = "neo4j"
	}
	database := os.Getenv("GQLITE_NEO4J_POOL_TIMEOUT_DATABASE")
	if database == "" {
		database = "neo4j"
	}
	driver, err := neo4j.NewDriverWithContext(uri, neo4j.BasicAuth(username, os.Getenv("GQLITE_NEO4J_POOL_TIMEOUT_PASSWORD"), ""), func(config *neo4j.Config) {
		config.MaxConnectionPoolSize = 1
		config.ConnectionAcquisitionTimeout = 100 * time.Millisecond
	})
	if err != nil {
		t.Fatal(err)
	}
	defer driver.Close(context.Background())

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := driver.VerifyConnectivity(ctx); err != nil {
		t.Fatal(err)
	}
	first := driver.NewSession(ctx, neo4j.SessionConfig{DatabaseName: database})
	defer first.Close(ctx)
	transaction, err := first.BeginTransaction(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer transaction.Rollback(ctx)

	second := driver.NewSession(ctx, neo4j.SessionConfig{DatabaseName: database})
	defer second.Close(ctx)
	result, poolErr := second.Run(ctx, "RETURN 1", nil)
	if poolErr == nil {
		if result != nil {
			_, _ = result.Consume(ctx)
		}
		t.Fatal("second session unexpectedly acquired the only pooled connection")
	}
	if !neo4j.IsRetryable(poolErr) {
		t.Fatalf("driver did not classify the induced pool-acquisition error as retryable: %T: %v", poolErr, poolErr)
	}
	if !retryableSubqueryError(poolErr) {
		t.Fatalf("transaction retry classifier rejected the driver's pool-acquisition error: %T: %v", poolErr, poolErr)
	}

	query := mustParse(t, `UNWIND [1] AS x CALL (x) { USE remote RETURN x AS out } IN TRANSACTIONS OF 1 ROW ON ERROR RETRY FOR 1 SECOND THEN CONTINUE REPORT STATUS AS status RETURN out, status.committed`)
	attempts := 0
	routedResult, execErr := ExecParams(graph.New(), query, Params{
		TransactionSubqueryRouterParam: TransactionSubqueryRouter(func(database string, _ *Query, _ string, _ Params, inputs []map[string]any) ([]TransactionSubqueryRow, error) {
			attempts++
			if database != "remote" || len(inputs) != 1 || inputs[0]["x"] != int64(1) {
				t.Fatalf("pool-timeout routed attempt %d has database=%q inputs=%#v", attempts, database, inputs)
			}
			if attempts == 1 {
				return nil, poolErr
			}
			return []TransactionSubqueryRow{{InputIndex: 0, Values: map[string]any{"out": int64(1)}}}, nil
		}),
	})
	if execErr != nil {
		t.Fatalf("CALL IN TRANSACTIONS pool-timeout retry: %v", execErr)
	}
	if attempts != 2 || routedResult == nil || routedResult.RowCount() != 1 || routedResult.Rows[0][0] != int64(1) || routedResult.Rows[0][1] != true {
		t.Fatalf("CALL IN TRANSACTIONS pool-timeout retry attempts=%d result=%#v", attempts, routedResult)
	}
}

func TestRoutedTransactionalSubqueryRetriesOnlyTransientErrors(t *testing.T) {
	query := mustParse(t, `UNWIND [7] AS x CALL (x) { USE remote CREATE (:RemoteRetried {value: x}) RETURN x AS out } IN TRANSACTIONS OF 1 ROW ON ERROR RETRY FOR 0 SECONDS THEN CONTINUE REPORT STATUS AS status RETURN out, status.committed`)
	attempts := 0
	params := Params{
		TransactionSubqueryRouterParam: TransactionSubqueryRouter(func(database string, _ *Query, _ string, attemptParams Params, inputs []map[string]any) ([]TransactionSubqueryRow, error) {
			attempts++
			if database != "remote" || len(inputs) != 1 || inputs[0]["x"] != int64(7) {
				t.Fatalf("routed retry input database=%q rows=%#v", database, inputs)
			}
			collector, ok := attemptParams[QueryStatusCollectorParam].(*QueryStatusCollector)
			if !ok {
				t.Fatalf("routed retry attempt %d did not receive an isolated status collector", attempts)
			}
			collector.Add(map[string]any{"description": fmt.Sprintf("attempt-%d", attempts)})
			if attempts == 1 {
				return nil, &neo4j.ConnectivityError{Inner: errors.New("connection dropped before transaction response")}
			}
			return []TransactionSubqueryRow{{InputIndex: 0, Values: map[string]any{"out": int64(7)}}}, nil
		}),
	}
	result, err := ExecParams(graph.New(), query, params)
	if err != nil || attempts != 2 || result.RowCount() != 1 || result.Rows[0][0] != int64(7) || result.Rows[0][1] != true {
		t.Fatalf("transient routed retry attempts=%d result=%#v err=%v", attempts, result, err)
	}
	if len(result.Statuses) != 1 || result.Statuses[0].(map[string]any)["description"] != "attempt-2" {
		t.Fatalf("transient retry leaked statuses from rolled-back attempt: %#v", result.Statuses)
	}

	attempts = 0
	params[TransactionSubqueryRouterParam] = TransactionSubqueryRouter(func(string, *Query, string, Params, []map[string]any) ([]TransactionSubqueryRow, error) {
		attempts++
		return nil, &neo4j.Neo4jError{Code: "Neo.ClientError.Statement.SyntaxError"}
	})
	result, err = ExecParams(graph.New(), query, params)
	if err != nil || attempts != 1 || result.RowCount() != 1 || result.Rows[0][1] != false {
		t.Fatalf("non-transient routed error attempts=%d result=%#v err=%v", attempts, result, err)
	}

	attempts = 0
	params[TransactionSubqueryRouterParam] = TransactionSubqueryRouter(func(string, *Query, string, Params, []map[string]any) ([]TransactionSubqueryRow, error) {
		attempts++
		return nil, temporaryOnlySubqueryTestError{}
	})
	result, err = ExecParams(graph.New(), query, params)
	if err != nil || attempts != 1 || result.RowCount() != 1 || result.Rows[0][1] != false {
		t.Fatalf("temporary transport error was retried: attempts=%d result=%#v err=%v", attempts, result, err)
	}
}

func TestTransactionalSubqueryStatusIDsAreUniqueAcrossQueries(t *testing.T) {
	query := `UNWIND [1] AS x CALL (x) { RETURN x AS value } IN TRANSACTIONS ON ERROR CONTINUE REPORT STATUS AS status RETURN status.transactionId`
	first, err := Exec(graph.New(), mustParse(t, query))
	if err != nil {
		t.Fatal(err)
	}
	second, err := Exec(graph.New(), mustParse(t, query))
	if err != nil {
		t.Fatal(err)
	}
	if first.RowCount() != 1 || second.RowCount() != 1 || first.Rows[0][0] == second.Rows[0][0] {
		t.Fatalf("transaction IDs collided across queries: first=%#v second=%#v", first.Rows, second.Rows)
	}
	for _, result := range []*Result{first, second} {
		id, ok := result.Rows[0][0].(string)
		if !ok || !strings.HasPrefix(id, "neo4j-transaction-") {
			t.Errorf("transaction ID = %#v, want Neo4j-compatible transaction ID", result.Rows[0][0])
		}
	}
}

func TestConcurrentTransactionalSubqueryExecutesAndRebasesBatches(t *testing.T) {
	g := graph.New()
	res, err := Exec(g, mustParse(t, `UNWIND range(1, 80) AS x CALL (x) { CREATE (a:Batch {n: x})-[:LINKS_TO]->(b:Batch {n: -x}) RETURN x AS value } IN 4 CONCURRENT TRANSACTIONS OF 1 ROW ON ERROR CONTINUE REPORT STATUS AS status RETURN value, status.committed ORDER BY value`))
	if err != nil {
		t.Fatal(err)
	}
	if res.RowCount() != 80 || g.NodeCount() != 160 || g.RelCount() != 80 {
		t.Fatalf("concurrent transactions returned %d rows and created %d nodes/%d rels", res.RowCount(), g.NodeCount(), g.RelCount())
	}
	for index, result := range res.Rows {
		if result[0] != int64(index+1) || result[1] != true {
			t.Fatalf("concurrent transaction row %d = %#v", index, result)
		}
	}
}

func TestConcurrentTransactionalSubqueryContinueRollsBackFailedBatch(t *testing.T) {
	g := graph.New()
	res, err := Exec(g, mustParse(t, `UNWIND [1, 0, 2] AS x CALL (x) { CREATE (:Batch {n: x}) RETURN 1 / x AS value } IN 3 CONCURRENT TRANSACTIONS OF 1 ROW ON ERROR CONTINUE REPORT STATUS AS status RETURN value, status.committed`))
	if err != nil {
		t.Fatal(err)
	}
	if res.RowCount() != 3 || g.NodeCount() != 2 {
		t.Fatalf("concurrent continue returned %d rows and committed %d nodes: %#v", res.RowCount(), g.NodeCount(), res.Rows)
	}
	if res.Rows[1][0] != nil || res.Rows[1][1] != false {
		t.Fatalf("failed concurrent batch status = %#v", res.Rows[1])
	}
}

func TestConcurrentTransactionalSubqueryBreakReportsScheduledAndUnstartedBatches(t *testing.T) {
	g := graph.New()
	res, err := Exec(g, mustParse(t, `UNWIND [1, 0, 2] AS x CALL (x) { CREATE (:ConcurrentBreakBatch {n: x}) RETURN 1 / x AS value } IN 2 CONCURRENT TRANSACTIONS OF 1 ROW ON ERROR BREAK REPORT STATUS AS status RETURN x, value, status`))
	if err != nil {
		t.Fatal(err)
	}
	if res.RowCount() != 3 {
		t.Fatalf("concurrent BREAK returned %d rows, want one status row per input: %#v", res.RowCount(), res.Rows)
	}
	committed := 0
	for _, result := range res.Rows {
		x, _ := result[0].(int64)
		status, ok := result[2].(map[string]any)
		if !ok {
			t.Fatalf("concurrent BREAK status = %#v, want status map", result[2])
		}
		started, _ := status["started"].(bool)
		wasCommitted, _ := status["committed"].(bool)
		if wasCommitted {
			committed++
			if !started || result[1] == nil || x == 0 {
				t.Errorf("concurrent BREAK committed invalid batch row: %#v", result)
			}
			continue
		}
		if result[1] != nil {
			t.Errorf("uncommitted concurrent BREAK batch leaked a result: %#v", result)
		}
		if started && x == 0 {
			if status["errorMessage"] == nil || status["transactionId"] == nil {
				t.Errorf("failed started batch lacks error/status identity: %#v", status)
			}
		} else if !started && (status["errorMessage"] != nil || status["transactionId"] != nil) {
			t.Errorf("unstarted batch has started-transaction metadata: %#v", status)
		}
	}
	if got := g.NodeCountByLabel("ConcurrentBreakBatch"); got != committed {
		t.Fatalf("concurrent BREAK committed %d status rows but persisted %d nodes", committed, got)
	}
	if nodes := g.NodesByLabel("ConcurrentBreakBatch"); len(nodes) > 0 {
		for _, id := range nodes {
			node := g.Node(id)
			if node == nil || node.Props["n"] == int64(0) {
				t.Fatalf("failed batch left a persisted write: %#v", node)
			}
		}
	}
}

func TestConcurrentTransactionalSubqueryContinueRollsBackCommitFailure(t *testing.T) {
	g := graph.New()
	durable := graph.New()
	var commits atomic.Int64
	params := Params{TransactionBatchCommitParam: TransactionBatchCommitFunc(func(before, candidate *graph.Graph) error {
		if commits.Add(1) == 1 {
			return errors.New("injected concurrent commit failure")
		}
		if err := storage.ApplyMutationsRebased(durable, storage.DiffGraphs(before, candidate)); err != nil {
			return err
		}
		graph.ReplaceInto(candidate, durable)
		return nil
	})}
	query := mustParse(t, `UNWIND [1, 2, 3] AS x CALL (x) { CREATE (:ConcurrentCommitFailure {n: x}) RETURN x AS value } IN 3 CONCURRENT TRANSACTIONS OF 1 ROW ON ERROR CONTINUE REPORT STATUS AS status RETURN x, value, status`)
	result, err := ExecParams(g, query, params)
	if err != nil {
		t.Fatal(err)
	}
	if result.RowCount() != 3 {
		t.Fatalf("concurrent CONTINUE returned %d rows, want status for all three batches: %#v", result.RowCount(), result.Rows)
	}
	failed := 0
	committed := 0
	for _, row := range result.Rows {
		status, ok := row[2].(map[string]any)
		if !ok {
			t.Fatalf("concurrent commit status = %#v, want status map", row[2])
		}
		wasCommitted, _ := status["committed"].(bool)
		if wasCommitted {
			committed++
			if row[1] == nil {
				t.Errorf("committed batch has no returned value: %#v", row)
			}
			continue
		}
		failed++
		if row[1] != row[0] || status["errorMessage"] == nil {
			t.Errorf("failed commit should preserve its subquery RETURN value and report the error: %#v", row)
		}
	}
	if committed != 2 || failed != 1 {
		t.Fatalf("concurrent batch outcomes: committed=%d failed=%d, want 2/1: %#v", committed, failed, result.Rows)
	}
	if persisted := g.NodeCountByLabel("ConcurrentCommitFailure"); persisted != committed {
		t.Fatalf("persisted %d nodes for %d committed batches", persisted, committed)
	}
}

func TestTransactionalBatchCommitFailureDoesNotApplyPartialDelta(t *testing.T) {
	before := graph.New()
	if err := before.AdoptNode(5, []string{"Existing"}, graph.Properties{"n": int64(1)}); err != nil {
		t.Fatal(err)
	}
	candidate := graph.Clone(before)
	// This lower-ID creation sorts before the update below in DiffGraphs.
	if err := candidate.AdoptNode(1, []string{"MustRollback"}, nil); err != nil {
		t.Fatal(err)
	}
	if err := candidate.SetNodeProp(5, "n", int64(2)); err != nil {
		t.Fatal(err)
	}
	// A concurrent commit removed the entity this candidate is updating. Its
	// update therefore fails after the lower-ID node creation has been applied.
	live := graph.Clone(before)
	if err := live.DeleteNode(5, true); err != nil {
		t.Fatal(err)
	}

	if err := commitTransactionalBatch(live, Params{}, before, candidate); err == nil {
		t.Fatal("stale batch commit succeeded after its target node was concurrently deleted")
	}
	if got := live.NodeCountByLabel("MustRollback"); got != 0 {
		t.Fatalf("failed batch left %d partially applied nodes, want 0", got)
	}
	if live.Node(5) != nil {
		t.Fatal("failed batch changed the concurrently committed graph")
	}
}

func TestTransactionalSubqueryContinuePreservesValuesAfterCommitFailure(t *testing.T) {
	g := graph.New()
	params := Params{TransactionBatchCommitParam: TransactionBatchCommitFunc(func(_, _ *graph.Graph) error {
		return errors.New("injected commit constraint failure")
	})}
	query := mustParse(t, `UNWIND [7] AS x CALL (x) { CREATE (:CommitFailureReturnedValue {n: x}) RETURN x AS value } IN TRANSACTIONS OF 1 ROW ON ERROR CONTINUE REPORT STATUS AS status RETURN value, status.committed, status.errorMessage`)
	result, err := ExecParams(g, query, params)
	if err != nil {
		t.Fatal(err)
	}
	if result.RowCount() != 1 || result.Rows[0][0] != int64(7) || result.Rows[0][1] != false || result.Rows[0][2] != "injected commit constraint failure" {
		t.Fatalf("commit failure should preserve the completed subquery result and report rollback: %#v", result.Rows)
	}
	if persisted := g.NodeCountByLabel("CommitFailureReturnedValue"); persisted != 0 {
		t.Fatalf("commit failure persisted %d nodes, want none", persisted)
	}
}

func TestAcyclicPathModeRejectsRepeatedNodesPerPath(t *testing.T) {
	g := graph.New()
	if _, err := Exec(g, mustParse(t, `CREATE (a:N {name: "A"})-[:R]->(b:N {name: "B"}), (b)-[:R]->(c:N {name: "C"}), (c)-[:R]->(a)`)); err != nil {
		t.Fatal(err)
	}
	cyclic, err := Exec(g, mustParse(t, `MATCH p = (a:N {name: "A"})-[:R]->(b:N)-[:R]->(c:N)-[:R]->(a) RETURN length(p)`))
	if err != nil || cyclic.RowCount() != 1 {
		t.Fatalf("default MATCH did not retain the cycle: %#v err=%v", cyclic, err)
	}
	acyclic, err := Exec(g, mustParse(t, `MATCH p = ACYCLIC (a:N {name: "A"})-[:R]->(b:N)-[:R]->(c:N)-[:R]->(a) RETURN length(p)`))
	if err != nil || acyclic.RowCount() != 0 {
		t.Fatalf("ACYCLIC fixed path accepted a repeated node: %#v err=%v", acyclic, err)
	}
	quantifiedCycle, err := Exec(g, mustParse(t, `MATCH p = ACYCLIC ((a:N {name: "A"})-[:R]->(b:N)){3} RETURN p`))
	if err != nil || quantifiedCycle.RowCount() != 0 {
		t.Fatalf("ACYCLIC quantified path accepted a repeated node: %#v err=%v", quantifiedCycle, err)
	}
	paths, err := Exec(g, mustParse(t, `MATCH p = ACYCLIC (a:N {name: "A"})-[:R]-+(b:N) RETURN length(p) ORDER BY length(p)`))
	if err != nil || paths.RowCount() == 0 {
		t.Fatalf("ACYCLIC quantified relationship returned no simple paths: %#v err=%v", paths, err)
	}
	for _, result := range paths.Rows {
		if result[0].(int64) > 2 {
			t.Fatalf("ACYCLIC quantified path revisited a node: %#v", result)
		}
	}
	joined, err := Exec(g, mustParse(t, `MATCH ACYCLIC (a:N)-[:R]->(b:N), ACYCLIC (c:N)-[:R]->(a) RETURN count(*)`))
	if err != nil || joined.Rows[0][0].(int64) == 0 {
		t.Fatalf("ACYCLIC incorrectly prohibited node reuse across path parts: %#v err=%v", joined, err)
	}
	if _, err := Parse(`MATCH REPEATABLE ELEMENTS ACYCLIC (a)-[:R]->(b) RETURN a`); err == nil {
		t.Fatal("incompatible REPEATABLE ELEMENTS and ACYCLIC modes were accepted")
	}
	if _, err := Exec(g, mustParse(t, `MATCH ACYCLIC (a:N)-[:R*1..2]->(b:N) RETURN a`)); err == nil {
		t.Fatal("ACYCLIC accepted a legacy variable-length relationship")
	}
}

func TestLegacyVariableLengthDetectionTraversesPatternPrefixesAndQuantifiers(t *testing.T) {
	legacy := Pattern{Elements: []PatternElem{
		NodeElem{}, RelElem{VarLength: true, LegacyVarLength: true}, NodeElem{},
	}}
	fixed := Pattern{Elements: []PatternElem{NodeElem{}, RelElem{}, NodeElem{}}}
	cases := []struct {
		name    string
		pattern Pattern
		want    bool
	}{
		{name: "direct legacy relationship", pattern: legacy, want: true},
		{name: "direct fixed relationship", pattern: fixed, want: false},
		{name: "legacy prefix", pattern: Pattern{Prefix: &legacy}, want: true},
		{name: "fixed prefix", pattern: Pattern{Prefix: &fixed}, want: false},
		{name: "legacy quantified body", pattern: Pattern{Quantified: &QuantifiedPattern{Pattern: legacy}}, want: true},
		{name: "fixed quantified body", pattern: Pattern{Quantified: &QuantifiedPattern{Pattern: fixed}}, want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := patternsHaveLegacyVariableLengthRelationship([]Pattern{tc.pattern}); got != tc.want {
				t.Fatalf("patternsHaveLegacyVariableLengthRelationship() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestNormalizedLabeledPredicatesAndAllReduce(t *testing.T) {
	defaultNormalized, err := evalNormalizedPredicate("é", "", false)
	if err != nil || defaultNormalized != true {
		t.Fatalf("normalization comparator default form = %v, err=%v; want NFC true", defaultNormalized, err)
	}
	if _, err := evalNormalizedPredicate("text", "UNKNOWN", false); err == nil {
		t.Fatal("normalization comparator accepted an unsupported Unicode form")
	}
	caseQuery := `CYPHER 25 RETURN CASE "é" WHEN IS NORMALIZED THEN "nfc" WHEN IS NFD NORMALIZED THEN "nfd" ELSE "other" END, CASE "é" WHEN IS NOT NORMALIZED THEN "decomposed" ELSE "other" END, CASE "é" WHEN IS NFD NORMALIZED THEN "nfd" WHEN IS NFC NORMALIZED THEN "nfc" END, CASE 42 WHEN IS NORMALIZED THEN "bad" ELSE "non-string" END, CASE null WHEN IS NOT NORMALIZED THEN "bad" ELSE "null" END`
	caseResult, err := Exec(graph.New(), mustParse(t, caseQuery))
	wantCase := [][]any{{"nfc", "decomposed", "nfc", "non-string", "null"}}
	if err != nil || !reflect.DeepEqual(caseResult.Rows, wantCase) {
		t.Fatalf("normalization comparators in extended simple CASE = %#v, want %#v; err=%v", caseResult.Rows, wantCase, err)
	}
	parsedCase, err := Parse(caseQuery)
	if err != nil {
		t.Fatal(err)
	}
	renderedCase := exprText(parsedCase.Clauses[0].(ReturnClause).Items[0].Expr)
	if !strings.Contains(renderedCase, "WHEN IS NORMALIZED") || !strings.Contains(renderedCase, "WHEN IS NFD NORMALIZED") {
		t.Fatalf("normalization comparators lost their syntax during expression rendering: %s", renderedCase)
	}
	for _, query := range []string{
		`CYPHER 5 RETURN CASE "é" WHEN IS NORMALIZED THEN true ELSE false END`,
		`CYPHER 5 RETURN CASE "é" WHEN IS NOT NFD NORMALIZED THEN true ELSE false END`,
	} {
		result, err := Exec(graph.New(), mustParse(t, query))
		if err != nil || !reflect.DeepEqual(result.Rows, [][]any{{true}}) {
			t.Errorf("Cypher 5 normalization CASE comparator = %#v, err=%v for %s", result, err, query)
		}
	}
	if _, err := Parse(`CYPHER 25 RETURN CASE "é" WHEN IS UNKNOWN NORMALIZED THEN true ELSE false END`); err == nil {
		t.Fatal("extended simple CASE accepted an unknown normalization form")
	}

	res, err := Exec(graph.New(), mustParse(t, `RETURN "é" IS NORMALIZED, "é" IS NOT NORMALIZED, "x" IS NOT NORMALIZED`))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(res.Rows, [][]any{{true, true, false}}) {
		t.Fatalf("Unicode normalization predicates = %#v", res.Rows)
	}
	res, err = Exec(graph.New(), mustParse(t, `RETURN "é" IS NFC NORMALIZED, "é" IS NFD NORMALIZED, "é" IS NFD NORMALIZED, "①" IS NFKC NORMALIZED, "1" IS NFKC NORMALIZED, "①" IS NOT NFKD NORMALIZED, null IS NFKC NORMALIZED, 42 IS NORMALIZED`))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(res.Rows, [][]any{{true, false, true, false, true, true, nil, nil}}) {
		t.Fatalf("explicit Unicode normalization forms = %#v", res.Rows)
	}
	negated, err := Exec(graph.New(), mustParse(t, `RETURN "é" IS NOT NFD NORMALIZED`))
	if err != nil || !reflect.DeepEqual(negated.Rows, [][]any{{true}}) {
		t.Fatalf("negated explicit normalization form = %#v, err=%v", negated, err)
	}

	g := graph.New()
	if _, err := Exec(g, mustParse(t, `CREATE (n:Person:Employee)-[:KNOWS]->(:Person)`)); err != nil {
		t.Fatal(err)
	}
	res, err = Exec(g, mustParse(t, `CYPHER 25 MATCH (n:Person)-[r:KNOWS]->() RETURN n IS LABELED (Person&Employee), n IS NOT LABELED Contractor, r IS LABELED KNOWS, n IS NOT (Person&Employee), n IS NOT (Person&Contractor), n IS NOT Contractor`))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(res.Rows, [][]any{{true, true, true, false, true, true}}) {
		t.Fatalf("IS LABELED predicates = %#v", res.Rows)
	}

	res, err = Exec(graph.New(), mustParse(t, `CYPHER 25 RETURN allReduce(acc = 0, x IN [1,2,3] | acc + x, acc <= 6), allReduce(acc = 0, x IN [] | acc + x, acc = 0), allReduce(acc = 0, x IN [1] | acc + x, null)`))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(res.Rows, [][]any{{true, true, nil}}) {
		t.Fatalf("allReduce results = %#v", res.Rows)
	}
	mapAccumulator, err := Exec(graph.New(), mustParse(t, `CYPHER 25 RETURN allReduce(span = {}, value IN [2, 3, 4] | {previous: span.current, current: value}, span.previous IS NULL OR span.previous < span.current), allReduce(span = {}, value IN [2, 1] | {previous: span.current, current: value}, span.previous IS NULL OR span.previous < span.current)`))
	if err != nil || !reflect.DeepEqual(mapAccumulator.Rows, [][]any{{true, false}}) {
		t.Fatalf("allReduce map accumulator with previous/current values = %#v, err=%v; want [[true false]]", mapAccumulator.Rows, err)
	}
	stepwise, err := Exec(graph.New(), mustParse(t, `CYPHER 25 RETURN allReduce(acc = 0, x IN [1, 2] | acc + x, x > 0), allReduce(acc = 0, x IN [1, 2] | acc + x, x = 2), allReduce(acc = 0, x IN [1, 2] | acc + x, CASE WHEN x = 1 THEN null ELSE false END), allReduce(acc = [], x IN [1, 2] | acc + [x], size(acc) >= 0), allReduce(acc = 0.0, x IN [1, 2] | CASE WHEN x = 1 THEN acc + 1 ELSE 1 / 0 END, false)`))
	if err != nil {
		t.Fatalf("execute allReduce step-variable scope, three-valued logic, typed-list accumulator, and short-circuit cases: %v", err)
	}
	if !reflect.DeepEqual(stepwise.Rows, [][]any{{true, false, false, true, false}}) {
		t.Fatalf("allReduce step-variable scope, 3VL, typed-list accumulator, and short-circuit results = %#v, err=%v; want [[true false false true false]]", stepwise.Rows, err)
	}
	nullList, err := Exec(graph.New(), mustParse(t, `CYPHER 25 RETURN allReduce(acc = 0, x IN null | acc + x, true)`))
	if err != nil || !reflect.DeepEqual(nullList.Rows, [][]any{{nil}}) {
		t.Fatalf("allReduce with a null list = %#v, err=%v; want null", nullList.Rows, err)
	}
	nullInitial, err := Exec(graph.New(), mustParse(t, `CYPHER 25 RETURN allReduce(acc = null, x IN [1, 2] | x, acc > 0)`))
	if err != nil || !reflect.DeepEqual(nullInitial.Rows, [][]any{{true}}) {
		t.Fatalf("allReduce null initial accumulator adopting reducer type = %#v, err=%v; want true", nullInitial.Rows, err)
	}
	for _, query := range []string{
		`CYPHER 25 RETURN allReduce(acc = 0, x IN [1] | 'wrong type', true)`,
		`CYPHER 25 RETURN allReduce(acc = 0, x IN [1] | acc + 0.5, true)`,
		`CYPHER 25 RETURN allReduce(acc = [1], x IN [1] | ['wrong type'], true)`,
		`CYPHER 25 RETURN allReduce(acc = 0, x IN [] | 'wrong type', true)`,
		`CYPHER 25 RETURN allReduce(acc = 0, x IN [] | toString(x), true)`,
		`CYPHER 25 RETURN allReduce(acc = '', x IN [] | size(x), true)`,
		`CYPHER 25 RETURN allReduce(acc = [0], x IN [] | [item IN [x] | toString(item)], true)`,
		`CYPHER 25 WITH 0 AS seed RETURN allReduce(acc = seed, x IN [] | toString(x), true)`,
		`CYPHER 25 RETURN 0 AS seed NEXT RETURN allReduce(acc = seed, x IN [] | toString(x), true)`,
		`CYPHER 25 LET seed = 0 RETURN allReduce(acc = seed, x IN [] | toString(x), true)`,
		`CYPHER 25 UNWIND [1] AS seed RETURN allReduce(acc = '', x IN [] | seed, true)`,
		`CYPHER 25 FOR seed IN [1] RETURN allReduce(acc = '', x IN [] | seed, true)`,
	} {
		if _, err := Exec(graph.New(), mustParse(t, query)); err == nil {
			t.Errorf("allReduce semantic analysis accepted reducer type different from its initial accumulator: %s", query)
		}
	}
	dynamicMismatch, err := ExecParams(graph.New(), mustParse(t, `CYPHER 25 RETURN allReduce(acc = 0, x IN [1] | $step, true)`), Params{"step": "wrong type"})
	if err == nil || dynamicMismatch != nil {
		t.Fatalf("runtime allReduce type guard for a dynamic parameter = %#v, err=%v", dynamicMismatch, err)
	}
	nullableAccumulator, err := Exec(graph.New(), mustParse(t, `CYPHER 25 RETURN allReduce(acc = 0, x IN [1, 2] | CASE WHEN x = 1 THEN null ELSE acc END, true)`))
	if err != nil || !reflect.DeepEqual(nullableAccumulator.Rows, [][]any{{true}}) {
		t.Fatalf("allReduce NULL accumulator transition = %#v, err=%v", nullableAccumulator, err)
	}
	validFunctionReducer, err := Exec(graph.New(), mustParse(t, `CYPHER 25 RETURN allReduce(acc = '', x IN [] | toString(x), true)`))
	if err != nil || !reflect.DeepEqual(validFunctionReducer.Rows, [][]any{{true}}) {
		t.Fatalf("allReduce with statically typed function reducer = %#v, err=%v", validFunctionReducer, err)
	}
	validComprehensionReducer, err := Exec(graph.New(), mustParse(t, `CYPHER 25 RETURN allReduce(acc = [''], x IN [] | [item IN [x] | toString(item)], true)`))
	if err != nil || !reflect.DeepEqual(validComprehensionReducer.Rows, [][]any{{true}}) {
		t.Fatalf("allReduce with statically typed list-comprehension reducer = %#v, err=%v", validComprehensionReducer, err)
	}
	aliasedAccumulator, err := Exec(graph.New(), mustParse(t, `CYPHER 25 WITH 0 AS seed RETURN allReduce(acc = seed, x IN [] | seed, true)`))
	if err != nil || !reflect.DeepEqual(aliasedAccumulator.Rows, [][]any{{true}}) {
		t.Fatalf("allReduce with a typed WITH alias = %#v, err=%v", aliasedAccumulator, err)
	}
	nextAccumulator, err := Exec(graph.New(), mustParse(t, `CYPHER 25 RETURN 0 AS seed NEXT RETURN allReduce(acc = seed, x IN [] | seed, true)`))
	if err != nil || !reflect.DeepEqual(nextAccumulator.Rows, [][]any{{true}}) {
		t.Fatalf("allReduce with a typed NEXT alias = %#v, err=%v", nextAccumulator, err)
	}
	if _, err := Exec(graph.New(), mustParse(t, `CYPHER 25 RETURN allReduce(acc = 0, x IN 1 | acc + x, true)`)); err == nil {
		t.Fatal("allReduce accepted a non-list input")
	}
	for _, query := range []string{
		`RETURN allReduce(acc = 0, x IN [1] | acc + x, true)`,
		`CYPHER 5 RETURN allReduce(acc = 0, x IN [1] | acc + x, true)`,
	} {
		if _, err := Exec(graph.New(), mustParse(t, query)); err == nil {
			t.Errorf("allReduce accepted pre-Cypher-25 query %q", query)
		}
	}

	// allReduce is useful with quantified-path group variables: it evaluates
	// the accumulator predicate at each step over the nodes captured by `b`.
	pathGraph := graph.New()
	if _, err := Exec(pathGraph, mustParse(t, `CREATE (:Person {age: 10})-[:KNOWS]->(:Person {age: 20})-[:KNOWS]->(:Person {age: 30})`)); err != nil {
		t.Fatal(err)
	}
	accepted, err := Exec(pathGraph, mustParse(t, `CYPHER 25 MATCH ((a:Person)-[:KNOWS]->(b:Person)){2} WHERE allReduce(total = 0, node IN b | total + node.age, total < 60) RETURN a, b`))
	if err != nil || accepted.RowCount() != 1 {
		t.Fatalf("allReduce over quantified-path group variable = %#v, err=%v", accepted, err)
	}
	rejected, err := Exec(pathGraph, mustParse(t, `CYPHER 25 MATCH ((a:Person)-[:KNOWS]->(b:Person)){2} WHERE allReduce(total = 0, node IN b | total + node.age, total <= 40) RETURN a, b`))
	if err != nil || rejected.RowCount() != 0 {
		t.Fatalf("allReduce did not reject a quantified path at its failing step: %#v, err=%v", rejected, err)
	}
}

func TestExtendedSimpleCaseComparators(t *testing.T) {
	query := `CYPHER 25 RETURN
		CASE 25 WHEN <= 13 THEN "child" WHEN < 30 THEN "young" ELSE "adult" END,
		CASE null WHEN IS NULL, IS NOT TYPED INTEGER | FLOAT THEN "unknown" ELSE "known" END,
		CASE 2 WHEN = 0, = 1, = 2 THEN "small" ELSE "large" END,
		CASE "alphabet" WHEN STARTS WITH "alpha" THEN "prefix" WHEN ENDS WITH "bet" THEN "suffix" ELSE "other" END,
		CASE "abc" WHEN =~ "a.*" THEN "regex" ELSE "other" END,
		CASE 42 WHEN IS TYPED INTEGER THEN "integer" WHEN IS NOT TYPED STRING THEN "not-string" END,
		CASE 42 WHEN IS :: INTEGER THEN "integer-alias" ELSE "other" END,
		CASE "word" WHEN IS NOT :: INTEGER THEN "not-integer-alias" ELSE "integer" END,
		CASE [1, 2] WHEN IS :: LIST<INTEGER NOT NULL> THEN "typed-list" ELSE "other" END,
		CASE "é" WHEN IS NFC NORMALIZED THEN "nfc" ELSE "other" END,
		CASE "e\u0301" WHEN IS NOT NFC NORMALIZED THEN "not-nfc" ELSE "other" END`
	result, err := Exec(graph.New(), mustParse(t, query))
	want := [][]any{{"young", "unknown", "small", "prefix", "regex", "integer", "integer-alias", "not-integer-alias", "typed-list", "nfc", "not-nfc"}}
	if err != nil || !reflect.DeepEqual(result.Rows, want) {
		t.Fatalf("extended simple CASE comparators = %#v, want %#v; err=%v", result.Rows, want, err)
	}
	scopeGraph := graph.New()
	if _, err := scopeGraph.AddNode([]string{"CaseComparatorScope"}, graph.Properties{"age": int64(25), "retirement": int64(65)}); err != nil {
		t.Fatal(err)
	}
	scoped, err := Exec(scopeGraph, mustParse(t, `CYPHER 25 MATCH (n:CaseComparatorScope) RETURN CASE n.age WHEN < n.retirement THEN "working" ELSE "retired" END`))
	if err != nil || !reflect.DeepEqual(scoped.Rows, [][]any{{"working"}}) {
		t.Fatalf("extended CASE comparator variable scope = %#v, err=%v", scoped.Rows, err)
	}
	labelScoped, err := Exec(scopeGraph, mustParse(t, `CYPHER 25 MATCH (n:CaseComparatorScope) RETURN CASE n WHEN IS NOT LABELED CaseComparatorOther THEN "not-other" ELSE "other" END`))
	if err != nil || !reflect.DeepEqual(labelScoped.Rows, [][]any{{"not-other"}}) {
		t.Fatalf("extended CASE negated-label comparator = %#v, err=%v", labelScoped.Rows, err)
	}
	parsed, err := Parse(query)
	if err != nil {
		t.Fatal(err)
	}
	items := parsed.Clauses[0].(ReturnClause).Items
	fragments := make([]string, len(items))
	for index, item := range items {
		fragments[index] = exprText(item.Expr)
	}
	rendered := strings.Join(fragments, "; ")
	for _, fragment := range []string{"WHEN <= 13", "WHEN IS NULL, IS NOT TYPED INTEGER | FLOAT", "WHEN = 0, = 1, = 2", "WHEN STARTS WITH alpha"} {
		if !strings.Contains(rendered, fragment) {
			t.Errorf("rendered extended CASE %q omitted %q", rendered, fragment)
		}
	}
	cypher5, err := Exec(graph.New(), mustParse(t, `CYPHER 5 RETURN CASE 2 WHEN < 3 THEN "operator" ELSE "other" END, CASE "alphabet" WHEN STARTS WITH "alpha" THEN "prefix" ELSE "other" END, CASE 2 WHEN IS TYPED INTEGER THEN "typed" ELSE "other" END, CASE "x" WHEN IS NORMALIZED THEN "normalized" ELSE "other" END`))
	if err != nil || !reflect.DeepEqual(cypher5.Rows, [][]any{{"operator", "prefix", "typed", "normalized"}}) {
		t.Fatalf("Cypher 5 simple CASE comparator forms = %#v, err=%v", cypher5, err)
	}
	for _, legacy := range []string{
		`CYPHER 5 RETURN CASE 1 WHEN IS :: INTEGER THEN true ELSE false END`,
		`CYPHER 5 RETURN CASE null WHEN IS LABELED Person THEN true ELSE false END`,
	} {
		if _, err := Exec(graph.New(), mustParse(t, legacy)); err == nil || !strings.Contains(err.Error(), "requires Cypher 25") {
			t.Errorf("Cypher 5 versioned CASE comparator error = %v for %s", err, legacy)
		}
	}
}

func TestExtendedSimpleCaseComparatorEdges(t *testing.T) {
	g := graph.New()
	if _, err := Exec(g, mustParse(t, `CREATE (:CaseComparatorNode)-[:CaseComparatorRel]->(:CaseComparatorNode)`)); err != nil {
		t.Fatal(err)
	}
	query := `CYPHER 25 MATCH ()-[r:CaseComparatorRel]->() RETURN
		CASE 1 WHEN IS NOT NULL THEN "not-null" ELSE "null" END,
		CASE "word" WHEN IS NOT TYPED INTEGER THEN "not-integer" ELSE "integer" END,
		CASE r WHEN IS LABELED CaseComparatorRel THEN "relationship" ELSE "other" END,
		CASE "word" WHEN =~ "^w.*" THEN "regex" ELSE "other" END,
		CASE null WHEN < 1 THEN "bad" ELSE "fallthrough" END`
	result, err := Exec(g, mustParse(t, query))
	want := [][]any{{"not-null", "not-integer", "relationship", "regex", "fallthrough"}}
	if err != nil || !reflect.DeepEqual(result.Rows, want) {
		t.Fatalf("extended CASE edge comparators = %#v, want %#v; err=%v", result.Rows, want, err)
	}
	for _, invalid := range []string{
		`CYPHER 25 RETURN CASE 1 WHEN IS MISSING THEN true ELSE false END`,
		`CYPHER 25 RETURN CASE 1 WHEN IS TYPED THEN true ELSE false END`,
		`CYPHER 25 RETURN CASE 1 WHEN IS :: THEN true ELSE false END`,
		`CYPHER 25 RETURN CASE 1 WHEN IS : INTEGER THEN true ELSE false END`,
		`CYPHER 25 RETURN CASE 1 WHEN IS LABELED THEN true ELSE false END`,
		`CYPHER 25 RETURN CASE "é" WHEN IS NFD THEN true ELSE false END`,
		`CYPHER 25 RETURN CASE 1 WHEN STARTS 'x' THEN true ELSE false END`,
		`CYPHER 25 RETURN CASE 1 WHEN < THEN true ELSE false END`,
	} {
		if _, err := Parse(invalid); err == nil {
			t.Errorf("accepted malformed extended CASE comparator %q", invalid)
		}
	}
	for _, invalid := range []string{
		`CYPHER 25 RETURN CASE 1 WHEN = 1 / 0 THEN true ELSE false END`,
		`CYPHER 25 RETURN CASE "x" WHEN =~ "[" THEN true ELSE false END`,
	} {
		if _, err := Exec(g, mustParse(t, invalid)); err == nil {
			t.Errorf("extended CASE comparator should fail at runtime: %s", invalid)
		}
	}
	for _, source := range []string{"unknown", ")"} {
		tokens, err := lex(source)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := (&parser{toks: tokens, src: source}).parseCaseComparator(); err == nil {
			t.Errorf("direct comparator parser accepted unexpected token in %q", source)
		}
	}
	ctx := NewEvalCtx(g, nil)
	label := &LabelExpr{Op: "name", Name: "CaseComparatorNode"}
	if matched, err := evalCaseComparator(nil, LitExpr{Val: nil}, CaseComparator{Op: "IS LABELED", Labeled: label}, row{}, ctx); err != nil || matched {
		t.Errorf("null label comparator = %t, %v; want false without error", matched, err)
	}
	if _, err := evalCaseComparator(int64(1), LitExpr{Val: int64(1)}, CaseComparator{Op: "IS LABELED", Labeled: label}, row{}, ctx); err == nil {
		t.Error("label comparator accepted a scalar operand")
	}
	dynamic := &LabelExpr{Op: "dynamic", Dynamic: BinExpr{Op: "/", L: LitExpr{Val: int64(1)}, R: LitExpr{Val: int64(0)}}, DynamicMode: "any"}
	if _, err := evalCaseComparator(g.Node(g.AllNodeIDs()[0]), VarExpr{Name: "n"}, CaseComparator{Op: "IS LABELED", Labeled: dynamic}, row{}, ctx); err == nil {
		t.Error("dynamic label comparator swallowed its evaluation error")
	}
	if _, err := evalCaseComparator(int64(1), LitExpr{Val: int64(1)}, CaseComparator{Op: "=", Value: BinExpr{Op: "/", L: LitExpr{Val: int64(1)}, R: LitExpr{Val: int64(0)}}}, row{}, ctx); err == nil {
		t.Error("comparator value evaluation error was swallowed")
	}
}

func TestAllReducePropagatesExpressionErrorsAndCancellation(t *testing.T) {
	ctx := &EvalCtx{cypherVersion: "25"}
	list := ListExpr{Elems: []Expr{LitExpr{Val: int64(1)}}}
	valid := AllReduceExpr{
		AccVar: "acc", Init: LitExpr{Val: int64(0)}, ListVar: "x", List: list,
		Step: VarExpr{Name: "acc"}, Predicate: LitExpr{Val: true},
	}
	for _, tc := range []struct {
		name string
		edit func(*AllReduceExpr)
	}{
		{"list", func(expr *AllReduceExpr) { expr.List = ParamExpr{Name: "missingList"} }},
		{"initial accumulator", func(expr *AllReduceExpr) { expr.Init = ParamExpr{Name: "missingInitial"} }},
		{"reducer", func(expr *AllReduceExpr) { expr.Step = ParamExpr{Name: "missingStep"} }},
		{"predicate", func(expr *AllReduceExpr) { expr.Predicate = ParamExpr{Name: "missingPredicate"} }},
		{"non-boolean predicate", func(expr *AllReduceExpr) { expr.Predicate = LitExpr{Val: "not a boolean"} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			expr := valid
			tc.edit(&expr)
			if _, err := evalAllReduce(row{}, ctx, expr); err == nil {
				t.Fatal("evalAllReduce accepted an invalid expression")
			}
		})
	}

	probe := &cancellationProbe{limit: -1}
	cancelledCtx := &EvalCtx{cypherVersion: "25", params: Params{"__gql.cancel": probe}}
	_, err := evalAllReduce(row{}, cancelledCtx, valid)
	if !errors.Is(err, ErrQueryTerminated) {
		t.Fatalf("allReduce cancellation error = %v, want ErrQueryTerminated", err)
	}
}

func TestLabelPredicatesRequireGraphEntities(t *testing.T) {
	g := graph.New()
	if _, err := Exec(g, mustParse(t, `CREATE (n:Person {name: "Ada"})`)); err != nil {
		t.Fatal(err)
	}
	result, err := Exec(g, mustParse(t, `MATCH (n) RETURN coalesce(n, null):Person, (CASE WHEN true THEN n ELSE null END):Person`))
	if err != nil {
		t.Fatal(err)
	}
	if want := [][]any{{true, true}}; !reflect.DeepEqual(result.Rows, want) {
		t.Fatalf("colon label predicates on node-valued expressions = %#v, want %#v", result.Rows, want)
	}
	for _, query := range []string{
		`RETURN 1 IS LABELED Person`,
		`RETURN ("Ada"):Person`,
		`CYPHER 25 RETURN [1] IS NOT LABELED Person`,
		`CYPHER 25 RETURN {name: "Ada"} IS LABELED Person`,
		`CYPHER 25 MATCH p = (:Person)-[:KNOWS]->(:Person) RETURN p IS LABELED Person`,
		`CYPHER 25 WITH [1] AS items RETURN items IS LABELED Person`,
		`CYPHER 25 RETURN CASE 1 WHEN IS NOT LABELED Person THEN true ELSE false END`,
	} {
		if _, err := Exec(g, mustParse(t, query)); err == nil || !strings.Contains(err.Error(), "expected Node or Relationship") {
			t.Errorf("label predicate accepted a non-entity expression %q: %v", query, err)
		}
	}
	for _, tc := range []struct {
		query string
		value any
	}{
		{`CYPHER 25 RETURN $entity IS LABELED Person`, "Ada"},
		{`CYPHER 25 RETURN CASE $entity WHEN IS NOT LABELED Person THEN true ELSE false END`, int64(1)},
		{`CYPHER 25 RETURN $entity IS LABELED Person`, map[string]any{"name": "Ada"}},
	} {
		if _, err := ExecParams(g, mustParse(t, tc.query), Params{"entity": tc.value}); err == nil || !strings.Contains(err.Error(), "expected Node or Relationship") {
			t.Errorf("label predicate accepted non-entity parameter in %q: %v", tc.query, err)
		}
	}
	nullCase, err := Exec(g, mustParse(t, `CYPHER 25 RETURN CASE null WHEN IS NOT LABELED Person THEN true ELSE false END`))
	if err != nil || !reflect.DeepEqual(nullCase.Rows, [][]any{{false}}) {
		t.Fatalf("simple CASE label predicate on null = %#v, err=%v", nullCase.Rows, err)
	}
}

func TestLabelPredicateTypeHelpers(t *testing.T) {
	semantic := newSemScope()
	semantic.vars["path"] = semVar{kind: "path"}
	semantic.vars["items"] = semVar{kind: "list"}
	semantic.vars["node"] = semVar{kind: "node"}
	semantic.vars["rel"] = semVar{kind: "rel"}
	semantic.vars["value"] = semVar{kind: "value"}

	for _, expression := range []Expr{
		nil,
		LitExpr{Val: nil},
		VarExpr{Name: "node"},
		VarExpr{Name: "rel"},
		VarExpr{Name: "value"},
		VarExpr{Name: "missing"},
		MapExpr{},
	} {
		if err := checkLabelPredicateOperand(semantic, expression); err != nil {
			t.Errorf("valid or unknown label operand %T: %v", expression, err)
		}
	}
	for _, expression := range []Expr{VarExpr{Name: "path"}, VarExpr{Name: "items"}, LitExpr{Val: int64(1)}} {
		if err := checkLabelPredicateOperand(semantic, expression); err == nil {
			t.Errorf("statically invalid label operand %T was accepted", expression)
		}
	}
	if err := labelPredicateTypeMismatch(nil, ""); err != nil {
		t.Fatalf("null label operand mismatch = %v, want nil", err)
	}

	type customValue struct{}
	values := []struct {
		value any
		want  string
	}{
		{true, "Boolean"}, {int64(1), "Integer"}, {float64(1), "Float"}, {"x", "String"},
		{map[string]any{}, "Map"}, {(*graph.Node)(nil), "Node"},
		{(*graph.Relationship)(nil), "Relationship"}, {PathValue{}, "Path"},
		{DateValue{}, "Date"}, {DateTimeValue{}, "ZonedDateTime"},
		{LocalDateTimeValue{}, "LocalDateTime"}, {TimeValue{}, "ZonedTime"},
		{LocalTimeValue{}, "LocalTime"}, {DurationValue{}, "Duration"},
		{PointValue{}, "Point"}, {UUIDValue{}, "UUID"},
		{graph.NewVector("FLOAT32", []any{float64(1)}), "Vector"},
		{[]any{int64(1), int64(2)}, "List<Integer>"},
		{[]any{[]any{true}}, "List<List<Boolean>>"},
		{[]any{int64(1), "x"}, "List<Any>"}, {[]any{}, "List<Any>"},
		{customValue{}, "Any"},
	}
	for _, test := range values {
		if got := labelPredicateValueType(test.value); got != test.want {
			t.Errorf("labelPredicateValueType(%T) = %q, want %q", test.value, got, test.want)
		}
		if test.value == nil {
			continue
		}
		if err := labelPredicateTypeMismatch(test.value, ""); err == nil || !strings.Contains(err.Error(), "was "+test.want) {
			t.Errorf("labelPredicateTypeMismatch(%T) = %v, want actual type %q", test.value, err, test.want)
		}
	}
	if err := labelPredicateMismatchForExpr("x", ParamExpr{Name: "entity"}); err == nil || !strings.Contains(err.Error(), "parameter 'entity'") {
		t.Fatalf("parameter label type mismatch = %v", err)
	}
	if err := labelPredicateMismatchForExpr("x", LitExpr{Val: "x"}); err == nil || strings.Contains(err.Error(), "parameter") {
		t.Fatalf("literal label type mismatch = %v", err)
	}
}

func TestLabeledPredicateRequiresCypher25(t *testing.T) {
	for _, source := range []string{
		`RETURN null IS LABELED Person`,
		`CYPHER 5 RETURN null IS NOT LABELED Person`,
		`CYPHER 5 RETURN null IS NOT Person`,
		`CYPHER 5 MATCH (n) RETURN CASE n WHEN IS LABELED Person THEN true ELSE false END`,
	} {
		if _, err := Exec(graph.New(), mustParse(t, source)); err == nil || !strings.Contains(err.Error(), "requires Cypher 25") {
			t.Errorf("pre-Cypher-25 labeled predicate %q error = %v", source, err)
		}
	}
	result, err := Exec(graph.New(), mustParse(t, `CYPHER 25 RETURN null IS LABELED Person, null IS NOT LABELED Person, null IS NOT Person`))
	if err != nil || !reflect.DeepEqual(result.Rows, [][]any{{nil, nil, nil}}) {
		t.Fatalf("Cypher 25 null labeled predicate = %#v, err=%v", result, err)
	}
}

func TestLegacyStoredPointRehydration(t *testing.T) {
	for _, tc := range []struct {
		text string
		srid int64
		hasZ bool
		z    float64
	}{
		{"point({x: 1.25, y: -2.5})", 7203, false, 0},
		{"point({x: 1.25, y: -2.5, z: 8.75})", 9157, true, 8.75},
	} {
		value, err := RehydrateTemporal(tc.text)
		point, ok := value.(PointValue)
		if err != nil || !ok || point.SRID != tc.srid || point.HasZ != tc.hasZ || point.Z != tc.z {
			t.Errorf("legacy point %q rehydrated as %#v (typed=%v), err=%v", tc.text, value, ok, err)
		}
	}
}

func TestAllReducePrunesQuantifiedPathPrefixes(t *testing.T) {
	g := graph.New()
	start, err := g.AddNode([]string{"Person"}, graph.Properties{"age": int64(0)})
	if err != nil {
		t.Fatal(err)
	}
	// Each first-hop node has several second-hop continuations. The first
	// allReduce step is already false, so those continuations must not be read.
	for i := 0; i < 5; i++ {
		mid, err := g.AddNode([]string{"Person"}, graph.Properties{"age": int64(20)})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := g.AddRel("KNOWS", start, mid, nil); err != nil {
			t.Fatal(err)
		}
		for j := 0; j < 5; j++ {
			end, err := g.AddNode([]string{"Person"}, graph.Properties{"age": int64(20)})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := g.AddRel("KNOWS", mid, end, nil); err != nil {
				t.Fatal(err)
			}
		}
	}
	allReduce, err := Exec(g, mustParse(t, `PROFILE CYPHER 25 MATCH ((a:Person)-[:KNOWS]->(b:Person)){1,2} WHERE allReduce(total = 0, node IN b | total + node.age, total < 10) RETURN a`))
	if err != nil {
		t.Fatal(err)
	}
	reduce, err := Exec(g, mustParse(t, `PROFILE MATCH ((a:Person)-[:KNOWS]->(b:Person)){1,2} WHERE reduce(total = 0, node IN b | total + node.age) < 10 RETURN a`))
	if err != nil {
		t.Fatal(err)
	}
	if allReduce.RowCount() != reduce.RowCount() || allReduce.RowCount() != 0 {
		t.Fatalf("pruned and complete-path results differ: allReduce=%#v reduce=%#v", allReduce.Rows, reduce.Rows)
	}
	matchHits := func(profile map[string]any) int64 {
		operator := findPlanOperatorByType(profile, "Repeat(Trail)")
		if operator == nil {
			return 0
		}
		var total int64
		if hits, ok := operator["dbHits"].(int64); ok {
			total += hits
		}
		children, _ := operator["children"].([]any)
		if len(children) == 1 {
			if inner, ok := children[0].(map[string]any); ok {
				for _, expansion := range findPlanOperatorsByType(inner, "Expand(All)") {
					if hits, ok := expansion["dbHits"].(int64); ok {
						total += hits
					}
				}
			}
		}
		return total
	}
	prunedHits, completeHits := matchHits(allReduce.Profile), matchHits(reduce.Profile)
	if prunedHits == 0 || prunedHits >= completeHits {
		t.Fatalf("allReduce did not prune quantified path expansion: pruned dbHits=%d complete dbHits=%d", prunedHits, completeHits)
	}
}

func TestCypher25UnderscoredAggregateAliases(t *testing.T) {
	g := graph.New()
	if _, err := Exec(g, mustParse(t, `CREATE (:Metric {value: 1}), (:Metric {value: 2}), (:Metric {value: 4})`)); err != nil {
		t.Fatal(err)
	}
	result, err := Exec(g, mustParse(t, `CYPHER 25 MATCH (n:Metric) RETURN collect_list(n.value), percentile_cont(n.value, 0.5), percentile_disc(n.value, 0.5)`))
	if err != nil {
		t.Fatalf("execute underscored aggregate aliases: %v", err)
	}
	if len(result.Rows) != 1 || !reflect.DeepEqual(result.Rows[0], []any{[]any{int64(1), int64(2), int64(4)}, float64(2), int64(2)}) {
		t.Fatalf("underscored aggregate alias values = %#v", result.Rows)
	}
	names := map[string]bool{}
	for _, function := range RegisteredFunctions() {
		names[function.Name] = true
	}
	for _, name := range []string{"collect_list", "percentileCont", "percentileDisc"} {
		if !names[name] {
			t.Errorf("SHOW FUNCTIONS registry is missing %q", name)
		}
	}
}

func TestPercentileDiscAliasPreservesNumericTypeAndFunctionCatalogSignature(t *testing.T) {
	g := graph.New()
	if _, err := Exec(g, mustParse(t, `CREATE (:Metric {value: 1}), (:Metric {value: 2}), (:Metric {value: 3})`)); err != nil {
		t.Fatal(err)
	}
	result, err := Exec(g, mustParse(t, `CYPHER 25 MATCH (n:Metric) RETURN percentileDisc(n.value, 0.5), percentile_disc(n.value, 0.5)`))
	if err != nil {
		t.Fatal(err)
	}
	if got, want := result.Rows, [][]any{{int64(2), int64(2)}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("canonical and GQL discrete percentile values = %#v, want %#v", got, want)
	}
	large, err := Exec(graph.New(), mustParse(t, `CYPHER 25 UNWIND [9007199254740993, 9007199254740995] AS value RETURN percentile_disc(value, 0.0)`))
	if err != nil || !reflect.DeepEqual(large.Rows, [][]any{{int64(9007199254740993)}}) {
		t.Fatalf("discrete percentile did not preserve exact large INTEGER: %#v err=%v", large.Rows, err)
	}
	wantCatalog := map[string]struct {
		signature string
		returns   string
	}{
		"percentileDisc":  {"percentileDisc(input :: INTEGER | FLOAT, percentile :: FLOAT) :: INTEGER | FLOAT", "INTEGER | FLOAT"},
		"percentile_disc": {"percentile_disc(input :: INTEGER | FLOAT, percentile :: FLOAT) :: INTEGER | FLOAT", "INTEGER | FLOAT"},
	}
	for _, function := range RegisteredFunctions() {
		want, ok := wantCatalog[function.Name]
		if !ok {
			continue
		}
		if function.Signature != want.signature || function.ReturnDescription != want.returns || len(function.ArgumentDescription) != 2 {
			t.Errorf("%s catalog metadata = %+v", function.Name, function)
			continue
		}
		input, inputOK := function.ArgumentDescription[0].(map[string]any)
		percentile, percentileOK := function.ArgumentDescription[1].(map[string]any)
		if !inputOK || !percentileOK || input["name"] != "input" || input["type"] != "INTEGER | FLOAT" || percentile["name"] != "percentile" || percentile["type"] != "FLOAT" {
			t.Errorf("%s argument metadata = %#v", function.Name, function.ArgumentDescription)
		}
		delete(wantCatalog, function.Name)
	}
	if len(wantCatalog) != 0 {
		t.Fatalf("SHOW FUNCTIONS is missing percentile metadata for %v", wantCatalog)
	}
}

func TestAggregateFunctionCatalogUsesTypedSignatures(t *testing.T) {
	want := map[string]string{
		"avg":        "avg(input :: INTEGER | FLOAT | DURATION) :: INTEGER | FLOAT | DURATION",
		"collect":    "collect(input :: ANY) :: LIST<ANY>",
		"count":      "count(input :: ANY) :: INTEGER",
		"max":        "max(input :: ANY) :: ANY",
		"min":        "min(input :: ANY) :: ANY",
		"sum":        "sum(input :: INTEGER | FLOAT | DURATION) :: INTEGER | FLOAT | DURATION",
		"stdev_samp": "stdev_samp(input :: FLOAT) :: FLOAT",
		"stdev_pop":  "stdev_pop(input :: FLOAT) :: FLOAT",
	}
	for _, function := range RegisteredFunctions() {
		signature, ok := want[function.Name]
		if !ok {
			continue
		}
		if function.Signature != signature || strings.Contains(function.Signature, "(...) :: ANY") || len(function.ArgumentDescription) == 0 {
			t.Errorf("aggregate %s has incomplete catalog metadata: %+v", function.Name, function)
		}
		delete(want, function.Name)
	}
	if len(want) != 0 {
		t.Fatalf("SHOW FUNCTIONS is missing aggregate metadata for %v", want)
	}
}

func TestRegisteredFunctionsHaveSpecificCatalogSignatures(t *testing.T) {
	wantSignatures := map[string]string{
		"abs":              "abs(input :: INTEGER | FLOAT) :: INTEGER | FLOAT",
		"acos":             "acos(input :: FLOAT) :: FLOAT",
		"all":              "all(variable :: VARIABLE IN list :: LIST<ANY> WHERE predicate :: ANY) :: BOOLEAN",
		"allReduce":        "allReduce(accumulator :: VARIABLE = initial :: ANY, variable :: VARIABLE IN list :: LIST<ANY> | reducer :: ANY, predicate :: BOOLEAN) :: BOOLEAN",
		"allShortestPaths": "allShortestPaths(pathPattern :: PATH) :: LIST<PATH>",
		"atan2":            "atan2(y :: FLOAT, x :: FLOAT) :: FLOAT",
		"ceil":             "ceil(input :: FLOAT) :: FLOAT",
		"coalesce":         "coalesce(input :: ANY) :: ANY",
		"elementId":        "elementId(input :: NODE | RELATIONSHIP) :: STRING",
		"file":             "file() :: STRING",
		"head":             "head(list :: LIST<ANY>) :: ANY",
		"id":               "id(input :: NODE | RELATIONSHIP) :: INTEGER",
		"isNaN":            "isNaN(input :: INTEGER | FLOAT) :: BOOLEAN",
		"linenumber":       "linenumber() :: INTEGER",
		"rand":             "rand() :: FLOAT",
		"range":            "range(start :: INTEGER, end :: INTEGER) :: LIST<INTEGER>",
		"sign":             "sign(input :: INTEGER | FLOAT) :: INTEGER",
		"shortestPath":     "shortestPath(pathPattern :: PATH) :: PATH",
		"toBoolean":        "toBoolean(input :: BOOLEAN | STRING | INTEGER) :: BOOLEAN",
		"toBooleanOrNull":  "toBooleanOrNull(input :: ANY) :: BOOLEAN",
		"toFloat":          "toFloat(input :: STRING | INTEGER | FLOAT) :: FLOAT",
		"toFloatOrNull":    "toFloatOrNull(input :: ANY) :: FLOAT",
		"toInteger":        "toInteger(input :: BOOLEAN | STRING | INTEGER | FLOAT) :: INTEGER",
		"toIntegerOrNull":  "toIntegerOrNull(input :: ANY) :: INTEGER",
		"toString":         "toString(input :: ANY) :: STRING",
		"toStringOrNull":   "toStringOrNull(input :: ANY) :: STRING",
		"tail":             "tail(input :: LIST<ANY>) :: LIST<ANY>",
		"property_exists":  "PROPERTY_EXISTS(element :: NODE | RELATIONSHIP, propertyName :: STRING) :: BOOLEAN?",
		"nullIf":           "nullIf(v1 :: ANY, v2 :: ANY) :: ANY",
		"normalize":        "normalize(input :: STRING) :: STRING",
		"point":            "point(input :: MAP) :: POINT",
		"point.distance":   "point.distance(from :: POINT, to :: POINT) :: FLOAT",
		"point.withinBBox": "point.withinBBox(point :: POINT, lowerLeft :: POINT, upperRight :: POINT) :: BOOLEAN",
	}
	for _, function := range RegisteredFunctions() {
		if !function.IsBuiltIn {
			continue
		}
		if function.Description == "" || strings.HasPrefix(function.Description, "Built-in ") ||
			function.Signature == "" || strings.Contains(function.Signature, "(...) :: ANY") ||
			function.ReturnDescription == "" {
			t.Errorf("built-in function %q has generic SHOW FUNCTIONS metadata: description=%q signature=%q return=%q", function.Name, function.Description, function.Signature, function.ReturnDescription)
		}
		if expected, exists := wantSignatures[function.Name]; exists {
			if function.Signature != expected {
				t.Errorf("built-in function %q signature = %q, want %q", function.Name, function.Signature, expected)
			}
			delete(wantSignatures, function.Name)
		}
	}
	if len(wantSignatures) > 0 {
		t.Errorf("catalog is missing signature checks for %v", wantSignatures)
	}
}

func TestFunctionCatalogPreservesDocumentedOverloads(t *testing.T) {
	want := map[string]map[string]bool{
		"btrim": {
			"btrim(input :: STRING) :: STRING":                                true,
			"btrim(input :: STRING, trimCharacterString :: STRING) :: STRING": true,
		},
		"ltrim": {
			"ltrim(input :: STRING) :: STRING":                                true,
			"ltrim(input :: STRING, trimCharacterString :: STRING) :: STRING": true,
		},
		"rtrim": {
			"rtrim(input :: STRING) :: STRING":                                true,
			"rtrim(input :: STRING, trimCharacterString :: STRING) :: STRING": true,
		},
		"normalize": {
			"normalize(input :: STRING) :: STRING":                                             true,
			"normalize(input :: STRING, normalForm = NFC :: [NFC, NFD, NFKC, NFKD]) :: STRING": true,
		},
		"range": {
			"range(start :: INTEGER, end :: INTEGER) :: LIST<INTEGER>":                  true,
			"range(start :: INTEGER, end :: INTEGER, step :: INTEGER) :: LIST<INTEGER>": true,
		},
		"round": {
			"round(value :: FLOAT) :: FLOAT":                                               true,
			"round(value :: FLOAT, precision :: INTEGER | FLOAT) :: FLOAT":                 true,
			"round(value :: FLOAT, precision :: INTEGER | FLOAT, mode :: STRING) :: FLOAT": true,
		},
		"substring": {
			"substring(original :: STRING, start :: INTEGER) :: STRING":                    true,
			"substring(original :: STRING, start :: INTEGER, length :: INTEGER) :: STRING": true,
		},
		"trim": {
			"trim(input :: STRING) :: STRING": true,
			"trim([[LEADING | TRAILING | BOTH] [trimCharacterString :: STRING] FROM] input :: STRING) :: STRING": true,
		},
		"replace": {
			"replace(original :: STRING, search :: STRING, replace :: STRING) :: STRING":                   true,
			"replace(original :: STRING, search :: STRING, replace :: STRING, limit :: INTEGER) :: STRING": true,
		},
	}
	for _, function := range RegisteredFunctions() {
		variants, ok := want[function.Name]
		if !ok {
			continue
		}
		delete(variants, function.Signature)
	}
	for name, missing := range want {
		if len(missing) > 0 {
			t.Errorf("function %s is missing documented overload signatures: %v", name, missing)
		}
	}
}

func TestCypher25FunctionCatalogUsesDocumentedEnterpriseOverloads(t *testing.T) {
	type expected struct {
		name, signature, category string
		argumentNames             []string
	}
	want := []expected{
		{"allShortestPaths", "allShortestPaths(pathPattern :: PATH) :: LIST<PATH>", "List", []string{"pathPattern"}},
		{"coll.flatten", "coll.flatten(list :: LIST<ANY>) :: LIST<ANY>", "List", []string{"list"}},
		{"coll.flatten", "coll.flatten(list :: LIST<ANY>, depth :: INTEGER) :: LIST<ANY>", "List", []string{"list", "depth"}},
		{"format", "format(value :: DATE | LOCAL TIME | ZONED TIME | LOCAL DATETIME | ZONED DATETIME | DURATION) :: STRING", "Temporal", []string{"value"}},
		{"format", "format(value :: DATE | LOCAL TIME | ZONED TIME | LOCAL DATETIME | ZONED DATETIME | DURATION, pattern :: STRING) :: STRING", "Temporal", []string{"value", "pattern"}},
		{"graph.propertiesByName", "graph.propertiesByName(graphName :: STRING) :: MAP", "Graph", []string{"graphName"}},
		{"path_length", "path_length(input :: PATH) :: INTEGER", "Scalar", []string{"input"}},
		{"property_exists", "property_exists(element :: NODE | RELATIONSHIP, propertyKeyName :: STRING) :: BOOLEAN", "Predicate", []string{"element", "propertyKeyName"}},
		{"replace", "replace(original :: STRING, search :: STRING, replace :: STRING) :: STRING", "String", []string{"original", "search", "replace"}},
		{"replace", "replace(original :: STRING, search :: STRING, replace :: STRING, limit :: INTEGER) :: STRING", "String", []string{"original", "search", "replace", "limit"}},
		{"shortestPath", "shortestPath(pathPattern :: PATH) :: PATH", "Path", []string{"pathPattern"}},
		{"vector", "vector(vectorValue :: STRING | LIST<INTEGER | FLOAT>, dimension :: INTEGER, coordinateType :: [INTEGER64, INTEGER32, INTEGER16, INTEGER8, FLOAT64, FLOAT32]) :: VECTOR", "Scalar", []string{"vectorValue", "dimension", "coordinateType"}},
		{"vector_dimension_count", "vector_dimension_count(input :: VECTOR) :: INTEGER", "Vector", []string{"input"}},
		{"vector_distance", "vector_distance(vector1 :: VECTOR, vector2 :: VECTOR, coordinateType :: [EUCLIDEAN, EUCLIDEAN_SQUARED, MANHATTAN, COSINE, DOT, HAMMING]) :: FLOAT", "Vector", []string{"vector1", "vector2", "vectorDistanceMetric"}},
		{"vector_norm", "vector_norm(vector :: VECTOR, vectorDistanceMetric :: [EUCLIDEAN, MANHATTAN]) :: FLOAT", "Vector", []string{"vector", "vectorDistanceMetric"}},
	}
	functions := RegisteredFunctionsForCypherVersion("25")
	for _, expected := range want {
		var found *FunctionInfo
		for index := range functions {
			if functions[index].Name == expected.name && functions[index].Signature == expected.signature {
				found = &functions[index]
				break
			}
		}
		if found == nil || found.Category != expected.category || len(found.ArgumentDescription) != len(expected.argumentNames) {
			t.Fatalf("function catalog row missing or malformed: want=%+v found=%+v", expected, found)
		}
		for index, name := range expected.argumentNames {
			argument, ok := found.ArgumentDescription[index].(map[string]any)
			if !ok || argument["name"] != name {
				t.Errorf("%s argument %d = %#v, want name %q", found.Signature, index, found.ArgumentDescription[index], name)
			}
		}
	}
	for _, name := range []string{"cosh", "coth", "sinh", "tanh"} {
		for _, function := range functions {
			if function.Name == name && function.Category != "Trigonometric" {
				t.Errorf("%s category = %q, want Trigonometric", name, function.Category)
			}
		}
	}
	for name, description := range map[string]string{
		"toString":       "Converts a value to a `STRING`.",
		"toStringOrNull": "Converts a value to a `STRING` using the same conversion rules as `toString()`, returning null instead of raising an error for any input it cannot convert.",
	} {
		found := false
		for _, function := range functions {
			if function.Name == name {
				found = true
				if function.Description != description {
					t.Errorf("Cypher 25 %s description = %q, want %q", name, function.Description, description)
				}
			}
		}
		if !found {
			t.Errorf("Cypher 25 catalog is missing %s", name)
		}
	}
	replaceOverloads := 0
	for _, function := range functions {
		if function.Name == "replace" {
			replaceOverloads++
		}
	}
	if replaceOverloads != 2 {
		t.Errorf("Cypher 25 replace overload count = %d, want 2", replaceOverloads)
	}
}

func TestFunctionArgumentCatalogOnlyShowsDeclaredDefaults(t *testing.T) {
	var plain, optional map[string]any
	for _, function := range RegisteredFunctions() {
		if strings.EqualFold(function.Name, "abs") && len(function.ArgumentDescription) > 0 {
			plain, _ = function.ArgumentDescription[0].(map[string]any)
		}
		if strings.EqualFold(function.Name, "date") && len(function.ArgumentDescription) > 0 {
			optional, _ = function.ArgumentDescription[0].(map[string]any)
		}
	}
	if plain == nil || optional == nil {
		t.Fatalf("function argument metadata missing: abs=%#v date=%#v", plain, optional)
	}
	if _, exists := plain["default"]; exists {
		t.Fatalf("argument without a default exposed one: %#v", plain)
	}
	if optional["default"] == nil {
		t.Fatalf("temporal default metadata missing: %#v", optional)
	}
}

func TestCypher25StringInterpolationEvaluationAndRestrictions(t *testing.T) {
	g := graph.New()
	result, err := Exec(g, mustParse(t, `CYPHER 25 WITH 'Alice' AS name, 42 AS age RETURN s"Hello, {name}! Age: {age}." AS greeting, S'Use \{braces\}' AS escaped, s"Nested: {s'Inner, {name}!'}" AS nested`))
	if err != nil {
		t.Fatal(err)
	}
	want := [][]any{{"Hello, Alice! Age: 42.", "Use {braces}", "Nested: Inner, Alice!"}}
	if !reflect.DeepEqual(result.Rows, want) {
		t.Fatalf("interpolated string values = %#v, want %#v", result.Rows, want)
	}
	nestedQuotedInterpolation, err := Exec(g, mustParse(t, `CYPHER 25 RETURN s"Nested: {s'Inner, {'Alice'}!'}"`))
	if err != nil || !reflect.DeepEqual(nestedQuotedInterpolation.Rows, [][]any{{"Nested: Inner, Alice!"}}) {
		t.Fatalf("nested interpolated string with a quoted nested expression = %#v, err=%v", nestedQuotedInterpolation, err)
	}
	slash := string(rune('\\'))
	escapedQuery := "CYPHER 25 RETURN s\"Unicode: " + slash + "u263A, escaped quote: " + slash + "\"!\" AS value"
	result, err = Exec(g, mustParse(t, escapedQuery))
	if err != nil {
		t.Fatal(err)
	}
	if result.Rows[0][0] != "Unicode: ☺, escaped quote: \"!" {
		t.Fatalf("interpolated string escapes = %#v", result.Rows)
	}
	for _, query := range []string{
		`CYPHER 5 RETURN s"Hello, {1}!"`,
		`CYPHER 25 RETURN s"{[1, 2]}"`,
		`CYPHER 25 RETURN s"{{a: 1}}"`,
	} {
		if _, err := Exec(g, mustParse(t, query)); err == nil {
			t.Errorf("invalid or unsupported interpolation succeeded: %s", query)
		}
	}
	if _, err := Exec(g, mustParse(t, `CREATE (:Text)-[:LINK]->(:Text)`)); err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{
		`CYPHER 25 MATCH (n:Text) RETURN s"{n}"`,
		`CYPHER 25 MATCH ()-[r:LINK]->() RETURN s"{r}"`,
		`CYPHER 25 MATCH p = (:Text)-[:LINK]->(:Text) RETURN s"{p}"`,
	} {
		if _, err := Exec(g, mustParse(t, query)); err == nil {
			t.Errorf("interpolation accepted a graph value: %s", query)
		}
	}
}

func TestCypher25ExplicitGroupByAndEmptyGrouping(t *testing.T) {
	g := graph.New()
	query := `CYPHER 25 UNWIND [{genre: "Drama", rating: 4.0}, {genre: "Drama", rating: 5.0}, {genre: "Comedy", rating: 3.0}] AS movie RETURN movie.genre AS genre, avg(movie.rating) AS average GROUP BY genre ORDER BY genre`
	result, err := Exec(g, mustParse(t, query))
	if err != nil {
		t.Fatal(err)
	}
	want := [][]any{{"Comedy", float64(3)}, {"Drama", float64(4.5)}}
	if !reflect.DeepEqual(result.Rows, want) {
		t.Fatalf("explicit GROUP BY alias = %#v, want %#v", result.Rows, want)
	}
	result, err = Exec(g, mustParse(t, `CYPHER 25 UNWIND [{genre: "Drama", rating: 4.0}, {genre: "Drama", rating: 5.0}, {genre: "Comedy", rating: 3.0}] AS movie RETURN avg(movie.rating) AS average GROUP BY movie.genre ORDER BY average`))
	if err != nil || !reflect.DeepEqual(result.Rows, [][]any{{float64(3)}, {float64(4.5)}}) {
		t.Fatalf("unprojected GROUP BY key = %#v err=%v", result, err)
	}
	result, err = Exec(g, mustParse(t, `CYPHER 25 UNWIND [{genre: "Drama", rating: 4.0}, {genre: "Drama", rating: 5.0}, {genre: "Comedy", rating: 3.0}] AS movie RETURN movie.genre + "!" AS label, avg(movie.rating) AS average GROUP BY movie.genre ORDER BY label`))
	if err != nil || !reflect.DeepEqual(result.Rows, [][]any{{"Comedy!", float64(3)}, {"Drama!", float64(4.5)}}) {
		t.Fatalf("projection expression from grouping key = %#v err=%v", result, err)
	}
	result, err = Exec(g, mustParse(t, `CYPHER 25 UNWIND ["a", "a", "b"] AS value RETURN value, count(*) AS total GROUP BY ALL ORDER BY value`))
	if err != nil || !reflect.DeepEqual(result.Rows, [][]any{{"a", int64(2)}, {"b", int64(1)}}) {
		t.Fatalf("GROUP BY ALL = %#v err=%v", result, err)
	}
	result, err = Exec(g, mustParse(t, `CYPHER 25 UNWIND ["a", "a", "b"] AS value RETURN value GROUP BY value ORDER BY value`))
	if err != nil || !reflect.DeepEqual(result.Rows, [][]any{{"a"}, {"b"}}) {
		t.Fatalf("GROUP BY without aggregation = %#v err=%v", result, err)
	}
	result, err = Exec(g, mustParse(t, `CYPHER 25 UNWIND ["a", "a", "b"] AS value WITH value, count(*) AS total GROUP BY value WHERE total > 1 RETURN value, total`))
	if err != nil || !reflect.DeepEqual(result.Rows, [][]any{{"a", int64(2)}}) {
		t.Fatalf("WITH GROUP BY followed by WHERE = %#v err=%v", result, err)
	}
	result, err = Exec(g, mustParse(t, `CYPHER 25 UNWIND [] AS value RETURN count(value) AS total, 7 AS constant GROUP BY ()`))
	if err != nil || !reflect.DeepEqual(result.Rows, [][]any{{int64(0), int64(7)}}) {
		t.Fatalf("empty explicit global group = %#v err=%v", result, err)
	}
	result, err = Exec(g, mustParse(t, `CYPHER 25 UNWIND [] AS value RETURN count(value) AS total GROUP BY ALL`))
	if err != nil || !reflect.DeepEqual(result.Rows, [][]any{{int64(0)}}) {
		t.Fatalf("GROUP BY ALL on empty input = %#v err=%v", result, err)
	}
	if _, err := Exec(g, mustParse(t, `UNWIND [1] AS value RETURN value GROUP BY value`)); err == nil {
		t.Fatal("GROUP BY was accepted in Cypher 5")
	}
	if _, err := Exec(g, mustParse(t, `CYPHER 25 UNWIND [1] AS value RETURN value, count(*) GROUP BY ()`)); err == nil {
		t.Fatal("GROUP BY () accepted a non-grouping projection variable")
	}
	for _, tc := range []struct {
		query string
		want  string
	}{
		{`CYPHER 25 WITH 1 AS prior RETURN 1 AS projected GROUP BY () ORDER BY prior`, "inaccessible variable"},
		{`CYPHER 25 UNWIND [1] AS prior WITH 1 AS projected GROUP BY () WHERE prior = 1 RETURN projected`, "inaccessible variable"},
		{`CYPHER 25 UNWIND [1] AS prior RETURN prior + 1 AS projected, count(*) AS total GROUP BY ALL ORDER BY prior`, "inaccessible variable"},
		{`CYPHER 25 WITH 1 AS prior RETURN prior AS prior, count(*) AS total GROUP BY prior ORDER BY prior + missing`, "not defined"},
		{`WITH 1 AS value RETURN value ORDER BY missing`, "not defined"},
		{`RETURN 1 AS value ORDER BY count(*)`, "require aggregation in the projection"},
		{`RETURN count(*) AS total ORDER BY count(*) + (1 + 2)`, "ambiguous aggregation expression"},
	} {
		if _, err := Exec(g, mustParse(t, tc.query)); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("projection query %q error = %v; want it to contain %q", tc.query, err, tc.want)
		}
	}
	result, err = Exec(g, mustParse(t, `CYPHER 25 UNWIND [1, 1, 2] AS value RETURN value + 1 AS value, count(*) AS total GROUP BY value ORDER BY value`))
	if err != nil || !reflect.DeepEqual(result.Rows, [][]any{{int64(2), int64(2)}, {int64(3), int64(1)}}) {
		t.Fatalf("GROUP BY alias shadowing = %#v err=%v", result.Rows, err)
	}
	result, err = Exec(g, mustParse(t, `CYPHER 25 UNWIND [1, 1, 2] AS raw WITH raw + 1 AS bucket, count(*) AS total GROUP BY bucket WHERE bucket > 1 AND total > 1 RETURN bucket, total ORDER BY bucket`))
	if err != nil || !reflect.DeepEqual(result.Rows, [][]any{{int64(2), int64(2)}}) {
		t.Fatalf("grouped WITH WHERE projected alias and aggregate = %#v err=%v", result.Rows, err)
	}
}

func TestPropertyExistsPredicateRequiresAPropertyIdentifier(t *testing.T) {
	g := graph.New()
	if _, err := Exec(g, mustParse(t, `CREATE (a:Entity {name: "A"})-[:LINK {since: 2020}]->(:Entity)`)); err != nil {
		t.Fatal(err)
	}
	result, err := Exec(g, mustParse(t, `MATCH (n:Entity {name: "A"})-[r:LINK]->() RETURN PROPERTY_EXISTS(n, name), PROPERTY_EXISTS(n, missing), PROPERTY_EXISTS(r, since), PROPERTY_EXISTS(null, name)`))
	want := [][]any{{true, false, true, nil}}
	if err != nil || !reflect.DeepEqual(result.Rows, want) {
		t.Fatalf("PROPERTY_EXISTS result = %#v err=%v; want %#v", result, err, want)
	}
	if _, err := Exec(g, mustParse(t, `RETURN PROPERTY_EXISTS(1, name)`)); err == nil {
		t.Fatal("PROPERTY_EXISTS accepted a scalar instead of a node or relationship")
	}
	for _, query := range []string{
		`RETURN PROPERTY_EXISTS(null, "name")`,
		`RETURN PROPERTY_EXISTS(null, propertyName + "x")`,
	} {
		if _, err := Parse(query); err == nil {
			t.Errorf("PROPERTY_EXISTS accepted a non-identifier property argument: %s", query)
		}
	}
}

func TestSplitSupportsStringAndListOfDelimiters(t *testing.T) {
	for _, test := range []struct {
		query string
		want  [][]any
	}{
		{`RETURN split("one,two;three", [",", ";"])`, [][]any{{[]any{"one", "two", "three"}}}},
		{`RETURN split("one/two:three;four", ["/", ":", ";"])`, [][]any{{[]any{"one", "two", "three", "four"}}}},
		{`RETURN split("abc", [])`, [][]any{{[]any{"abc"}}}},
		{`RETURN split("abc", [""])`, [][]any{{[]any{"a", "b", "c"}}}},
		{`RETURN split("one,two", ",")`, [][]any{{[]any{"one", "two"}}}},
		{`RETURN split("one,two", null), split(null, [","])`, [][]any{{nil, nil}}},
	} {
		result, err := Exec(graph.New(), mustParse(t, test.query))
		if err != nil || !reflect.DeepEqual(result.Rows, test.want) {
			t.Errorf("%s = %#v, err=%v; want %#v", test.query, result, err, test.want)
		}
	}
	if _, err := Exec(graph.New(), mustParse(t, `RETURN split("one,two", [",", 1])`)); err == nil {
		t.Fatal("split() accepted a non-string delimiter in its delimiter list")
	}
	for _, function := range RegisteredFunctions() {
		if function.Name == "split" {
			if function.Signature != "split(original :: STRING, splitDelimiters :: STRING | LIST<STRING>) :: LIST<STRING>" || len(function.ArgumentDescription) != 2 {
				t.Fatalf("split() catalog metadata = %+v", function)
			}
			return
		}
	}
	t.Fatal("split() is missing from the function catalog")
}

func TestFunctionCatalogIncludesExistsAndDeprecatesID(t *testing.T) {
	catalog := map[string]FunctionInfo{}
	for _, function := range RegisteredFunctions() {
		catalog[function.Name] = function
	}
	for name, signature := range map[string]string{
		"exists":                 "exists(input :: ANY) :: BOOLEAN",
		"id":                     "id(input :: NODE | RELATIONSHIP) :: INTEGER",
		"graph.byName":           "graph.byName(name :: STRING) :: GRAPH",
		"graph.byElementId":      "graph.byElementId(elementId :: STRING) :: GRAPH",
		"graph.propertiesByName": "graph.propertiesByName(name :: STRING) :: MAP?",
		"reduce":                 "reduce(accumulator :: VARIABLE = initial :: ANY, variable :: VARIABLE IN list :: LIST<ANY> | expression :: ANY) :: ANY",
	} {
		function, ok := catalog[name]
		if !ok || function.Signature != signature {
			t.Fatalf("registered function %q = %+v, exists=%v", name, function, ok)
		}
	}
	id := catalog["id"]
	if !id.IsDeprecated || id.DeprecatedBy != nil {
		t.Fatalf("id() deprecation metadata = deprecated:%v deprecatedBy:%#v", id.IsDeprecated, id.DeprecatedBy)
	}
	if catalog["exists"].IsDeprecated || catalog["exists"].Category != "Predicate" {
		t.Fatalf("exists() catalog metadata = %+v", catalog["exists"])
	}
	pattern, err := Exec(graph.New(), mustParse(t, `CYPHER 5 RETURN exists(null)`))
	if err != nil || !reflect.DeepEqual(pattern.Rows, [][]any{{false}}) {
		t.Fatalf("exists() runtime behavior changed: %#v err=%v", pattern, err)
	}
	if _, err := Exec(graph.New(), mustParse(t, `RETURN graph.propertiesByName(1)`)); err == nil {
		t.Fatal("graph.propertiesByName() accepted a non-string name")
	}
	for _, query := range []string{`RETURN graph.byName('analytics')`, `RETURN graph.byElementId('gql1:YW5hbHl0aWNz:42')`} {
		if _, err := Exec(graph.New(), mustParse(t, query)); err == nil || !strings.Contains(err.Error(), "only supported in a USE clause") {
			t.Errorf("graph reference escaped the USE-only restriction: query=%q err=%v", query, err)
		}
	}
}

func TestSumAndAvgAggregateDurationValues(t *testing.T) {
	result, err := Exec(graph.New(), mustParse(t, `UNWIND [duration('P2DT3H'), duration('PT1H45S')] AS d RETURN sum(d), avg(d)`))
	if err != nil {
		t.Fatal(err)
	}
	want := [][]any{{
		DurationValue{Days: 2, Seconds: 14445},
		DurationValue{Days: 1, Seconds: 7222, Nanos: 500_000_000},
	}}
	if !reflect.DeepEqual(result.RawRows, want) {
		t.Fatalf("duration sum/avg = %#v, want %#v", result.RawRows, want)
	}
	if _, err := Exec(graph.New(), mustParse(t, `UNWIND [duration('P1D'), 1] AS value RETURN sum(value)`)); err == nil {
		t.Fatal("sum accepted mixed numeric and duration values")
	}
}

func TestCypher25FunctionAliasesExecuteAndAppearInCatalog(t *testing.T) {
	g := graph.New()
	if _, err := Exec(g, mustParse(t, `CREATE (:N {name: "A"})-[:R]->(:N {name: "B"})-[:R]->(:N {name: "C"})`)); err != nil {
		t.Fatal(err)
	}
	if _, err := Exec(g, mustParse(t, `CREATE (:Metric {value: 1}), (:Metric {value: 2}), (:Metric {value: 4})`)); err != nil {
		t.Fatal(err)
	}
	result, err := Exec(g, mustParse(t, `CYPHER 25 MATCH p=(a:N)-[:R*]->(b:N) WHERE a.name = "A" AND b.name = "C" RETURN path_length(p), length(p), character_length("é🍕"), ceiling(1.2), ln(e())`))
	if err != nil || !reflect.DeepEqual(result.Rows, [][]any{{int64(2), int64(2), int64(3), float64(2), float64(1)}}) {
		t.Fatalf("Cypher 25 scalar aliases = %#v, err=%v", result.Rows, err)
	}
	nullResult, err := Exec(graph.New(), mustParse(t, `CYPHER 25 RETURN path_length(null), character_length(null)`))
	if err != nil || !reflect.DeepEqual(nullResult.Rows, [][]any{{nil, nil}}) {
		t.Fatalf("Cypher 25 aliases null semantics = %#v, err=%v", nullResult.Rows, err)
	}
	if _, err := Exec(graph.New(), mustParse(t, `RETURN path_length("not a path")`)); err == nil {
		t.Fatal("path_length accepted a string")
	}

	values, err := Exec(g, mustParse(t, `CYPHER 25 MATCH (n:Metric) RETURN stdev_samp(n.value), stdev(n.value), stdev_pop(n.value), stdevp(n.value)`))
	if err != nil || len(values.Rows) != 1 || values.Rows[0][0] != values.Rows[0][1] || values.Rows[0][2] != values.Rows[0][3] {
		t.Fatalf("Cypher 25 standard-deviation aliases = %#v, err=%v", values.Rows, err)
	}
	catalog := map[string]FunctionInfo{}
	for _, function := range RegisteredFunctions() {
		catalog[function.Name] = function
	}
	for _, name := range []string{"character_length", "path_length", "ceiling", "ln", "stdev_samp", "stdev_pop"} {
		function, ok := catalog[name]
		if !ok || function.Signature == "" || function.ReturnDescription == "" {
			t.Errorf("SHOW FUNCTIONS catalog missing typed alias %q: %#v", name, function)
		}
	}
}

func TestDatabaseNameFromElementIDAndCatalog(t *testing.T) {
	id := "gql1:" + base64.RawURLEncoding.EncodeToString([]byte("analytics")) + ":7"
	result, err := ExecParams(graph.New(), mustParse(t, `CYPHER 25 RETURN db.nameFromElementId($id), db.nameFromElementId(null), db.nameFromElementId("invalid")`), Params{
		"id": id, ResolvedDatabaseParam: "analytics",
	})
	if err != nil || !reflect.DeepEqual(result.Rows, [][]any{{"analytics", nil, nil}}) {
		t.Fatalf("db.nameFromElementId results = %#v, err=%v", result.Rows, err)
	}
	other, err := ExecParams(graph.New(), mustParse(t, `CYPHER 25 RETURN db.nameFromElementId($id)`), Params{
		"id": id, ResolvedDatabaseParam: "gql",
	})
	if err != nil || !reflect.DeepEqual(other.Rows, [][]any{{nil}}) {
		t.Fatalf("database name outside graph scope leaked: %#v, err=%v", other.Rows, err)
	}
	for _, tc := range []struct {
		name     string
		visible  bool
		wantName any
	}{
		{name: "deny overrides graph scope", visible: false, wantName: nil},
		{name: "grant exposes database name", visible: true, wantName: "analytics"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result, err := ExecParams(graph.New(), mustParse(t, `CYPHER 25 RETURN db.nameFromElementId($id)`), Params{
				"id": id, ResolvedDatabaseParam: "gql",
				DatabaseNameVisibilityParam: DatabaseNameVisibility(func(name string) bool {
					return tc.visible && name == "analytics"
				}),
			})
			if err != nil || !reflect.DeepEqual(result.Rows, [][]any{{tc.wantName}}) {
				t.Fatalf("database visibility callback result = %#v, err=%v", result.Rows, err)
			}
		})
	}
	if _, err := Exec(graph.New(), mustParse(t, `CYPHER 25 RETURN db.nameFromElementId(1)`)); err == nil {
		t.Fatal("db.nameFromElementId accepted a non-string")
	}
	if _, err := Exec(graph.New(), mustParse(t, `RETURN db.nameFromElementId("gql1:YW5hbHl0aWNz:7")`)); err == nil {
		t.Fatal("db.nameFromElementId was available in Cypher 5")
	}
	for _, function := range RegisteredFunctions() {
		if function.Name == "db.nameFromElementId" {
			if function.Category != "Database" || function.Signature != "db.nameFromElementId(elementId :: STRING) :: STRING" || function.ReturnDescription != "STRING" {
				t.Fatalf("db.nameFromElementId catalog metadata = %+v", function)
			}
			return
		}
	}
	t.Fatal("SHOW FUNCTIONS is missing db.nameFromElementId")
}

func TestToStringListUsesVersionedCompositeConversionAndCatalogMetadata(t *testing.T) {
	g := graph.New()
	if _, err := Exec(g, mustParse(t, `CREATE (a:Alpha)-[r:LINK]->(b:Beta)`)); err != nil {
		t.Fatal(err)
	}
	legacy, err := Exec(g, mustParse(t, `RETURN toStringList(['x', 2, null, [1], {a: 1}])`))
	if err != nil || !reflect.DeepEqual(legacy.Rows, [][]any{{[]any{"x", "2", nil, nil, nil}}}) {
		t.Fatalf("Cypher 5 toStringList = %#v, err=%v", legacy, err)
	}
	modern, err := Exec(g, mustParse(t, `CYPHER 25 MATCH p=(a:Alpha)-[r:LINK]->(b:Beta) RETURN toStringList(['x', 2, null, [1], {a: 1}, a, r, p])`))
	want := [][]any{{[]any{"x", "2", "null", "[1]", "{a: 1}", "(:Alpha)", "[:LINK]", "(:Alpha)-[:LINK]->(:Beta)"}}}
	if err != nil || !reflect.DeepEqual(modern.Rows, want) {
		t.Fatalf("Cypher 25 toStringList = %#v, err=%v; want %#v", modern, err, want)
	}
	for _, query := range []string{`RETURN toStringList(1)`, `RETURN toStringList()`} {
		if _, err := Exec(g, mustParse(t, query)); err == nil {
			t.Errorf("toStringList accepted invalid call %s", query)
		}
	}
	var info FunctionInfo
	found := false
	for _, candidate := range RegisteredFunctions() {
		if candidate.Name == "toStringList" {
			info, found = candidate, true
			break
		}
	}
	if !found || info.Signature != "toStringList(input :: LIST<ANY>) :: LIST<STRING>" || len(info.ArgumentDescription) != 1 {
		t.Fatalf("toStringList catalog metadata = %+v, found=%v", info, found)
	}
}

func TestCypher25CharacterLengthAliasesAreVersionGated(t *testing.T) {
	result, err := Exec(graph.New(), mustParse(t, `CYPHER 25 RETURN char_length('café'), character_length('🙂')`))
	if err != nil || !reflect.DeepEqual(result.Rows, [][]any{{int64(4), int64(1)}}) {
		t.Fatalf("Cypher 25 character length aliases = %#v, err=%v", result.Rows, err)
	}
	for _, query := range []string{
		`RETURN char_length('abc')`,
		`CYPHER 5 RETURN char_length('abc')`,
		`RETURN character_length('abc')`,
		`CYPHER 5 RETURN character_length('abc')`,
	} {
		if _, err := Exec(graph.New(), mustParse(t, query)); err == nil || !strings.Contains(err.Error(), "only available in Cypher 25") {
			t.Errorf("legacy query %q error = %v; want Cypher 25 availability error", query, err)
		}
	}
	want := map[string]string{
		"char_length":      "char_length(input :: STRING) :: INTEGER",
		"character_length": "character_length(input :: STRING) :: INTEGER",
	}
	for _, function := range RegisteredFunctions() {
		if signature, exists := want[function.Name]; exists {
			if function.Signature != signature {
				t.Errorf("%s signature = %q; want %q", function.Name, function.Signature, signature)
			}
			delete(want, function.Name)
		}
	}
	if len(want) != 0 {
		t.Errorf("SHOW FUNCTIONS catalog missing character-length aliases: %v", want)
	}
}

func TestCypher25VectorMetricFunctionsAndCatalog(t *testing.T) {
	result, err := Exec(graph.New(), mustParse(t, `CYPHER 25 RETURN
		vector_dimension_count([1, 2, 3]),
		vector_distance([1, 2, 3], [1, 2, 4], EUCLIDEAN),
		vector_distance([1, 2, 3], [1, 2, 4], EUCLIDEAN_SQUARED),
		vector_distance([1, 2, 3], [1, 2, 4], MANHATTAN),
		vector_distance([1, 2, 3], [1, 2, 4], COSINE),
		vector_distance([1, 2], [3, 4], DOT),
		vector_distance([1, 2, 3], [1, 2, 4], HAMMING),
		vector_norm([3, 4], EUCLIDEAN), vector_norm([3, 4], MANHATTAN)`))
	if err != nil || len(result.Rows) != 1 {
		t.Fatalf("vector metric functions failed: %#v, err=%v", result, err)
	}
	row := result.Rows[0]
	if row[0] != int64(3) || row[1] != float64(1) || row[2] != float64(1) || row[3] != float64(1) || row[5] != float64(-11) || row[6] != float64(1) || row[7] != float64(5) || row[8] != float64(7) {
		t.Fatalf("vector metric results = %#v", row)
	}
	cosine, ok := row[4].(float64)
	if !ok || cosine <= 0 || cosine >= 0.01 {
		t.Fatalf("cosine vector distance = %#v", row[4])
	}
	nullResult, err := Exec(graph.New(), mustParse(t, `CYPHER 25 RETURN vector_distance(null, [1], COSINE), vector_norm(null, EUCLIDEAN), vector_dimension_count(null)`))
	if err != nil || !reflect.DeepEqual(nullResult.Rows, [][]any{{nil, nil, nil}}) {
		t.Fatalf("vector null semantics = %#v, err=%v", nullResult.Rows, err)
	}
	for _, query := range []string{
		`CYPHER 25 RETURN vector_distance([1], [1, 2], EUCLIDEAN)`,
		`CYPHER 25 RETURN vector_distance([1], [1], JACCARD)`,
		`CYPHER 25 RETURN vector_norm([1], COSINE)`,
		`CYPHER 25 RETURN vector_dimension_count([1, "x"])`,
	} {
		if _, err := Exec(graph.New(), mustParse(t, query)); err == nil {
			t.Errorf("invalid vector function call succeeded: %s", query)
		}
	}
	registry := map[string]FunctionInfo{}
	for _, function := range RegisteredFunctions() {
		registry[function.Name] = function
	}
	for _, name := range []string{"vector_dimension_count", "vector_distance", "vector_norm"} {
		if function, ok := registry[name]; !ok || function.Category != "Vector" || function.Signature == "" {
			t.Errorf("vector function missing from SHOW FUNCTIONS: %q (%#v)", name, function)
		}
	}
	if function, ok := registry["vector"]; !ok || function.Category != "Vector" || function.ReturnDescription != "VECTOR" {
		t.Errorf("vector constructor missing from SHOW FUNCTIONS: %#v", function)
	}

	g := graph.New()
	if _, err := Exec(g, mustParse(t, `CYPHER 25 CREATE (:VectorDoc {embedding: vector("[1, 2, 3]", 3, FLOAT32)})`)); err != nil {
		t.Fatalf("store vector() result as a property: %v", err)
	}
	stored, err := Exec(g, mustParse(t, `CYPHER 25 MATCH (n:VectorDoc) RETURN vector_dimension_count(n.embedding), vector_distance(n.embedding, vector([1, 2, 2], 3, INTEGER16), EUCLIDEAN)`))
	if err != nil || !reflect.DeepEqual(stored.Rows, [][]any{{int64(3), float64(1)}}) {
		t.Fatalf("stored vector constructor result = %#v, err=%v", stored.Rows, err)
	}
	predicates, err := Exec(g, mustParse(t, `CYPHER 25 MATCH (n:VectorDoc) RETURN n.embedding IS :: VECTOR, n.embedding IS :: VECTOR<FLOAT32>(3), [1, 2, 3] IS :: VECTOR`))
	if err != nil || !reflect.DeepEqual(predicates.Rows, [][]any{{true, true, false}}) {
		t.Fatalf("stored vector type predicates = %#v, err=%v", predicates.Rows, err)
	}
	if _, err := Exec(g, mustParse(t, `CYPHER 25 CREATE (:VectorDoc {embedding: vector([1.25, 2.5], 2, FLOAT64)})`)); err != nil {
		t.Fatalf("store FLOAT64 vector: %v", err)
	}
	float64Vector, err := Exec(g, mustParse(t, `CYPHER 25 MATCH (n:VectorDoc) WHERE n.embedding IS :: VECTOR<FLOAT64>(2) RETURN n.embedding IS :: VECTOR<FLOAT64>(2)`))
	if err != nil || !reflect.DeepEqual(float64Vector.Rows, [][]any{{true}}) {
		t.Fatalf("FLOAT64 vector type predicate = %#v, err=%v", float64Vector.Rows, err)
	}
	for _, query := range []string{
		`CYPHER 25 RETURN vector([1, 2], 3, FLOAT32)`,
		`CYPHER 25 RETURN vector([1.5], 1, INTEGER8)`,
		`CYPHER 25 RETURN vector([128], 1, INTEGER8)`,
		`CYPHER 25 RETURN vector("1,2", 2, FLOAT32)`,
		`CYPHER 25 RETURN vector([1], 1, FLOAT128)`,
	} {
		if _, err := Exec(graph.New(), mustParse(t, query)); err == nil {
			t.Errorf("invalid vector constructor succeeded: %s", query)
		}
	}
}

func TestNeo4j5VectorSimilarityFunctionsAndCatalog(t *testing.T) {
	result, err := Exec(graph.New(), mustParse(t, `RETURN
		vector.similarity.cosine([1.0, 0.0], [1.0, 0.0]),
		vector.similarity.cosine([1.0, 0.0], [0.0, 1.0]),
		vector.similarity.cosine([1.0, 0.0], [-1.0, 0.0]),
		vector.similarity.euclidean([1.0, 0.0], [0.0, 1.0]),
		vector.similarity.cosine(null, [1.0, 0.0])`))
	if err != nil {
		t.Fatal(err)
	}
	want := []any{float64(1), float64(0.5), float64(0), float64(float32(1.0 / 3)), nil}
	if !reflect.DeepEqual(result.Rows, [][]any{want}) {
		t.Fatalf("vector similarity scores = %#v, want %#v", result.Rows, want)
	}
	for _, query := range []string{
		`RETURN vector.similarity.euclidean([1.0], [1.0, 2.0])`,
		`RETURN vector.similarity.cosine([0.0, 0.0], [1.0, 0.0])`,
		`RETURN vector.similarity.euclidean([1.0, "x"], [1.0, 2.0])`,
	} {
		if _, err := Exec(graph.New(), mustParse(t, query)); err == nil {
			t.Errorf("invalid vector similarity input succeeded: %s", query)
		}
	}
	for _, call := range []struct {
		name string
		fn   func([]any) (any, error)
	}{
		{name: "cosine", fn: fnVectorSimilarityCosine},
		{name: "euclidean", fn: fnVectorSimilarityEuclidean},
	} {
		if _, err := call.fn([]any{[]any{float64(1)}}); err == nil {
			t.Errorf("%s accepted the wrong argument count", call.name)
		}
		if value, err := call.fn([]any{[]any{float64(1)}, nil}); err != nil || value != nil {
			t.Errorf("%s null propagation = %#v, err=%v", call.name, value, err)
		}
		if _, err := call.fn([]any{[]any{float64(1)}, []any{"not-a-number"}}); err == nil {
			t.Errorf("%s accepted a non-numeric second vector", call.name)
		}
	}
	catalog := map[string]FunctionInfo{}
	for _, function := range RegisteredFunctions() {
		if strings.HasPrefix(function.Name, "vector.similarity.") {
			catalog[function.Name] = function
		}
	}
	for name, expected := range map[string]string{
		"vector.similarity.cosine":    "vector.similarity.cosine(a :: LIST<INTEGER | FLOAT>, b :: LIST<INTEGER | FLOAT>) :: FLOAT",
		"vector.similarity.euclidean": "vector.similarity.euclidean(a :: LIST<INTEGER | FLOAT>, b :: LIST<INTEGER | FLOAT>) :: FLOAT",
	} {
		function, exists := catalog[name]
		if !exists || function.Category != "Vector" || function.Signature != expected || len(function.ArgumentDescription) != 2 {
			t.Errorf("vector function catalog %q = %+v, exists=%v", name, function, exists)
		}
	}
}

func TestCypher25OnlyBuiltinsRejectCypher5(t *testing.T) {
	for _, function := range []string{
		`cardinality([])`,
		`format(date('1986-11-18'), 'yyyy-MM-dd')`,
		`coll.distinct([])`, `coll.flatten([])`, `coll.indexOf([], 1)`,
		`coll.insert([], 0, 1)`, `coll.max([])`, `coll.min([])`, `coll.remove([1], 0)`, `coll.sort([])`,
		`vector([1], 1, FLOAT32)`, `vector_dimension_count([1])`,
		`vector_distance([1], [1], EUCLIDEAN)`, `vector_norm([1], EUCLIDEAN)`,
		`string.indexOf('a', 'b')`, `string.join(['a'], ',')`, `string.regexReplace('a', 'a', 'b')`,
		`collect_list(1)`, `percentile_cont(1, 0.5)`, `percentile_disc(1, 0.5)`, `stdev_samp(1)`, `stdev_pop(1)`,
		`ceiling(1.2)`, `cosh(1.0)`, `coth(1.0)`, `ln(1.0)`, `path_length(null)`, `sinh(1.0)`, `tanh(1.0)`,
	} {
		for _, prefix := range []string{"", "CYPHER 5 "} {
			query := prefix + "RETURN " + function
			if _, err := Exec(graph.New(), mustParse(t, query)); err == nil {
				t.Errorf("Cypher-25-only builtin was accepted by %q", query)
			}
		}
	}
}

func TestCypher25NamespacedCollectionFunctions(t *testing.T) {
	result, err := Exec(graph.New(), mustParse(t, `CYPHER 25 RETURN coll.distinct([1, 1.0, null, null, "a"]) AS distinct, coll.flatten(["a", ["b", ["c"]]], 2) AS flat, coll.indexOf(["a", "b", "c", "c"], "c") AS found, coll.indexOf([1], 2) AS missing, coll.insert([true, "a", 1], 1, false) AS inserted, coll.remove([true, "a", 1], 1) AS removed, coll.sort([true, "a", 1, 2]) AS sorted, coll.max([true, "a", 1, 5.4]) AS maximum, coll.min([true, "a", 1, 5.4]) AS minimum`))
	if err != nil {
		t.Fatal(err)
	}
	want := [][]any{{
		[]any{int64(1), nil, "a"},
		[]any{"a", "b", "c"},
		int64(2), int64(-1),
		[]any{true, false, "a", int64(1)},
		[]any{true, int64(1)},
		[]any{"a", true, int64(1), int64(2)},
		float64(5.4), true,
	}}
	if !reflect.DeepEqual(result.Rows, want) {
		t.Fatalf("namespaced collection functions = %#v, want %#v", result.Rows, want)
	}
	for _, query := range []string{
		`CYPHER 25 RETURN coll.flatten([[1]], -1)`,
		`CYPHER 25 RETURN coll.insert([1], -1, 2)`,
		`CYPHER 25 RETURN coll.insert([1], 2, 2)`,
		`CYPHER 25 RETURN coll.remove([1], -1)`,
		`CYPHER 25 RETURN coll.remove([1], 1)`,
	} {
		if _, err := Exec(graph.New(), mustParse(t, query)); err == nil {
			t.Errorf("%s unexpectedly succeeded", query)
		}
	}
	result, err = Exec(graph.New(), mustParse(t, `CYPHER 25 RETURN coll.flatten([1, [2]], null), coll.indexOf([1], null), coll.insert(null, 0, 1), coll.remove([1], null)`))
	if err != nil || !reflect.DeepEqual(result.Rows, [][]any{{nil, nil, nil, nil}}) {
		t.Fatalf("null collection arguments = %#v, err=%v", result, err)
	}
}

func TestBooleanLabelExpressions(t *testing.T) {
	g := graph.New()
	for _, labels := range [][]string{{"A", "B"}, {"A", "C"}, {"D"}} {
		if _, err := g.AddNode(labels, nil); err != nil {
			t.Fatal(err)
		}
	}
	res, err := Exec(g, mustParse(t, `MATCH (n:A&B|D) RETURN count(n)`))
	if err != nil {
		t.Fatal(err)
	}
	if got := res.Rows[0][0]; got != int64(2) {
		t.Fatalf("label expression count = %#v", got)
	}
	res, err = Exec(g, mustParse(t, `MATCH (n:A&!C) RETURN count(n)`))
	if err != nil {
		t.Fatal(err)
	}
	if got := res.Rows[0][0]; got != int64(1) {
		t.Fatalf("negated label expression count = %#v", got)
	}
}

func TestSimpleCaseSupportsLabeledBranches(t *testing.T) {
	g := graph.New()
	if _, err := Exec(g, mustParse(t, `CREATE (:A:B {name: "both"}), (:A {name: "only-a"}), (:B {name: "only-b"}), ({name: "none"})`)); err != nil {
		t.Fatal(err)
	}
	result, err := Exec(g, mustParse(t, `CYPHER 25 MATCH (n) RETURN n.name, CASE n WHEN IS LABELED (A&B) THEN "both" WHEN IS NOT LABELED A THEN "without-a" ELSE "only-a" END AS kind ORDER BY n.name`))
	if err != nil {
		t.Fatal(err)
	}
	want := [][]any{{"both", "both"}, {"none", "without-a"}, {"only-a", "only-a"}, {"only-b", "without-a"}}
	if !reflect.DeepEqual(result.Rows, want) {
		t.Fatalf("simple CASE label branches = %#v, want %#v", result.Rows, want)
	}
}

func TestWildcardAndExpressionLabelPredicates(t *testing.T) {
	g := graph.New()
	if _, err := Exec(g, mustParse(t, `CREATE (:A:B {name: "both"}), (:A {name: "one"}), ({name: "unlabeled"})-[:LINKS_TO]->(:B)`)); err != nil {
		t.Fatal(err)
	}
	result, err := Exec(g, mustParse(t, `MATCH (n) RETURN n.name, n:%, n:!%, n:%&A, n:A|% ORDER BY n.name`))
	if err != nil {
		t.Fatal(err)
	}
	want := [][]any{
		{"both", true, false, true, true},
		{"one", true, false, true, true},
		{"unlabeled", false, true, false, false},
		{nil, true, false, false, true},
	}
	if !reflect.DeepEqual(result.Rows, want) {
		t.Fatalf("wildcard/boolean label predicates = %#v, want %#v", result.Rows, want)
	}
	result, err = Exec(g, mustParse(t, `MATCH ()-[r]->() RETURN r:%`))
	if err != nil || !reflect.DeepEqual(result.Rows, [][]any{{true}}) {
		t.Fatalf("relationship wildcard label predicate = %#v, err=%v", result, err)
	}
	result, err = Exec(g, mustParse(t, `CYPHER 25 RETURN null IS LABELED %, null IS NOT LABELED %`))
	if err != nil || !reflect.DeepEqual(result.Rows, [][]any{{nil, nil}}) {
		t.Fatalf("null wildcard label predicates = %#v, err=%v", result, err)
	}
	result, err = Exec(g, mustParse(t, `MATCH (n) WHERE n:% RETURN count(n)`))
	if err != nil || !reflect.DeepEqual(result.Rows, [][]any{{int64(3)}}) {
		t.Fatalf("wildcard pattern label expression = %#v, err=%v", result, err)
	}
}

func TestDynamicLabelPredicatesAnyAll(t *testing.T) {
	g := graph.New()
	if _, err := Exec(g, mustParse(t, `CREATE (:A:B {name: "both"}), (:A {name: "one"}), ({name: "none"})`)); err != nil {
		t.Fatal(err)
	}
	query := `CYPHER 25 MATCH (n) RETURN n.name, n:$any(["A", "B"]), n:$all(["A", "B"]) ORDER BY n.name`
	result, err := Exec(g, mustParse(t, query))
	if err != nil {
		t.Fatal(err)
	}
	want := [][]any{
		{"both", true, true},
		{"none", false, false},
		{"one", true, false},
	}
	if !reflect.DeepEqual(result.Rows, want) {
		t.Fatalf("dynamic label predicates = %#v, want %#v", result.Rows, want)
	}
	negated, err := Exec(g, mustParse(t, `CYPHER 25 MATCH (n) RETURN n.name, n IS NOT A&B ORDER BY n.name`))
	if err != nil {
		t.Fatal(err)
	}
	wantNegated := [][]any{{"both", false}, {"none", true}, {"one", true}}
	if !reflect.DeepEqual(negated.Rows, wantNegated) {
		t.Fatalf("IS NOT label-expression negation = %#v, want %#v", negated.Rows, wantNegated)
	}
	parameterized, err := ExecParams(g, mustParse(t, `CYPHER 25 MATCH (n) WHERE n:$any($wanted) RETURN n.name ORDER BY n.name`), Params{"wanted": []any{"B", "C"}})
	if err != nil || !reflect.DeepEqual(col(parameterized, 0), []any{"both"}) {
		t.Fatalf("parameterized dynamic label predicate = %#v, err=%v", parameterized, err)
	}
	for _, tc := range []struct {
		labelExpr string
		want      int64
	}{
		{`$any(["A", "B"])`, 2},
		{`$all(["A", "B"])`, 1},
	} {
		pattern, err := Exec(g, mustParse(t, `CYPHER 25 MATCH (n:`+tc.labelExpr+`) RETURN count(n)`))
		if err != nil || len(pattern.Rows) != 1 || pattern.Rows[0][0] != tc.want {
			t.Errorf("pattern dynamic label expression %s = %#v, err=%v; want %d", tc.labelExpr, pattern, err, tc.want)
		}
	}
	if _, err := Exec(g, mustParse(t, `CYPHER 25 MATCH (n) WHERE n:$all(1) RETURN n`)); err == nil {
		t.Fatal("dynamic label predicate accepted a non-string input")
	}
	for _, source := range []string{
		`MATCH (n) RETURN n:$any(["A"])`,
		`CYPHER 5 MATCH (n) WHERE n:$all(["A"]) RETURN n`,
	} {
		if _, err := Exec(g, mustParse(t, source)); err == nil || !strings.Contains(err.Error(), "requires Cypher 25") {
			t.Errorf("pre-Cypher-25 dynamic label predicate %q error = %v", source, err)
		}
	}
	for _, mode := range []string{"none", "single"} {
		if _, err := Parse(`CYPHER 25 MATCH (n) RETURN n:$` + mode + `(["A"])`); err == nil {
			t.Errorf("unsupported dynamic label predicate $%s was accepted", mode)
		}
	}
}

func TestInlinePatternPredicatesAndQuantifiedRelationships(t *testing.T) {
	g := graph.New()
	if _, err := Exec(g, mustParse(t, `CREATE (:Person {name: "A", age: 17})-[:KNOWS {since: 2010}]->(:Person {name: "B", age: 25})-[:KNOWS {since: 2020}]->(:Person {name: "C", age: 31})`)); err != nil {
		t.Fatal(err)
	}
	res, err := Exec(g, mustParse(t, `MATCH (n:Person WHERE n.age > 18) RETURN n.name ORDER BY n.name`))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(col(res, 0), []any{"B", "C"}) {
		t.Fatalf("inline node predicate = %#v", col(res, 0))
	}
	res, err = Exec(g, mustParse(t, `MATCH (a:Person {name: "A"}) WITH a MATCH (b:Person WHERE b.age > a.age) RETURN b.name ORDER BY b.name`))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(col(res, 0), []any{"B", "C"}) {
		t.Fatalf("inline node predicate referencing an outer-scope binding = %#v", res.Rows)
	}
	priorNodePredicate, err := Exec(g, mustParse(t, `MATCH (a:Person)-[:KNOWS]->(b:Person WHERE b.age > a.age) RETURN a.name, b.name ORDER BY a.name`))
	if err != nil || !reflect.DeepEqual(priorNodePredicate.Rows, [][]any{{"A", "B"}, {"B", "C"}}) {
		t.Fatalf("inline node predicate referencing a prior path variable = %#v, err=%v", priorNodePredicate, err)
	}
	forwardNodePredicate, err := Exec(g, mustParse(t, `MATCH (a:Person WHERE a.age < b.age)-[:KNOWS]->(b:Person) RETURN a.name, b.name ORDER BY a.name`))
	if err != nil || !reflect.DeepEqual(forwardNodePredicate.Rows, [][]any{{"A", "B"}, {"B", "C"}}) {
		t.Fatalf("inline node predicate referencing a later path variable = %#v, err=%v", forwardNodePredicate, err)
	}
	priorRelationshipPredicate, err := Exec(g, mustParse(t, `MATCH (a:Person)-[r:KNOWS WHERE r.since > a.age]->(b) RETURN a.name, b.name ORDER BY a.name`))
	if err != nil || !reflect.DeepEqual(priorRelationshipPredicate.Rows, [][]any{{"A", "B"}, {"B", "C"}}) {
		t.Fatalf("inline relationship predicate referencing a prior path variable = %#v, err=%v", priorRelationshipPredicate, err)
	}
	forwardRelationshipPredicate, err := Exec(g, mustParse(t, `MATCH (a:Person)-[r:KNOWS WHERE r.since > b.age * 70]->(b:Person) RETURN a.name, b.name ORDER BY a.name`))
	if err != nil || !reflect.DeepEqual(forwardRelationshipPredicate.Rows, [][]any{{"A", "B"}}) {
		t.Fatalf("inline relationship predicate referencing a later path variable = %#v, err=%v", forwardRelationshipPredicate, err)
	}
	for _, test := range []struct {
		name  string
		query string
	}{
		{"prior node variable false", `MATCH (a:Person)-[:KNOWS]->(b:Person WHERE b.age < a.age) RETURN a.name, b.name`},
		{"forward node variable false", `MATCH (a:Person WHERE a.age > b.age)-[:KNOWS]->(b:Person) RETURN a.name, b.name`},
		{"prior relationship variable false", `MATCH (a:Person)-[r:KNOWS WHERE r.since < a.age]->(b:Person) RETURN a.name, b.name`},
		{"forward relationship variable false", `MATCH (a:Person)-[r:KNOWS WHERE r.since > b.age * 100]->(b:Person) RETURN a.name, b.name`},
		{"node predicate null", `MATCH (a:Person)-[:KNOWS]->(b:Person WHERE null) RETURN a.name, b.name`},
		{"relationship predicate null", `MATCH (a:Person)-[r:KNOWS WHERE null]->(b:Person) RETURN a.name, b.name`},
	} {
		filtered, filterErr := Exec(g, mustParse(t, test.query))
		if filterErr != nil || len(filtered.Rows) != 0 {
			t.Errorf("inline predicate %s retained candidates: %#v, err=%v", test.name, filtered.Rows, filterErr)
		}
	}
	res, err = Exec(g, mustParse(t, `MATCH (a:Person)-[r:KNOWS WHERE r.since >= 2020]->(b) RETURN a.name, b.name`))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(res.Rows, [][]any{{"B", "C"}}) {
		t.Fatalf("inline relationship predicate = %#v", res.Rows)
	}
	res, err = Exec(g, mustParse(t, `MATCH (a:Person)-[r:KNOWS]->{1,2}(b:Person) RETURN a.name, b.name, size(r) ORDER BY a.name, b.name`))
	if err != nil {
		t.Fatal(err)
	}
	if res.RowCount() != 3 {
		t.Fatalf("bounded relationship quantifier returned %#v", res.Rows)
	}
	res, err = Exec(g, mustParse(t, `MATCH (a:Person)-[r:KNOWS WHERE r.since >= 2020]->{1,2}(b:Person) RETURN a.name, b.name`))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(res.Rows, [][]any{{"B", "C"}}) {
		t.Fatalf("quantified relationship predicate = %#v", res.Rows)
	}
	res, err = Exec(g, mustParse(t, `MATCH (a:Person)-[:KNOWS]-+(b:Person) RETURN a.name, b.name`))
	if err != nil {
		t.Fatal(err)
	}
	if res.RowCount() != 6 {
		t.Fatalf("unbounded undirected relationship quantifier returned %#v", res.Rows)
	}
	res, err = Exec(g, mustParse(t, `MATCH (a:Person {name: "A"})-[:KNOWS]-+(b:Person {name: "C"}) RETURN a.name, b.name`))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(res.Rows, [][]any{{"A", "C"}}) {
		t.Fatalf("unbound undirected open quantifier = %#v, want A-to-C path", res.Rows)
	}
	res, err = Exec(g, mustParse(t, `MATCH (a:Person {name: "A"})-[:KNOWS]-{1,3}(b:Person {name: "C"}) RETURN a.name, b.name`))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(res.Rows, [][]any{{"A", "C"}}) {
		t.Fatalf("unbound undirected bounded quantifier = %#v, want A-to-C path", res.Rows)
	}
	res, err = Exec(g, mustParse(t, `MATCH p = (a:Person)-[:KNOWS]-{1,3}(b:Person) RETURN a.name, b.name, length(p) ORDER BY length(p), a.name, b.name`))
	if err != nil {
		t.Fatal(err)
	}
	if res.RowCount() != 6 || !reflect.DeepEqual(col(res, 2), []any{int64(1), int64(1), int64(1), int64(1), int64(2), int64(2)}) {
		t.Fatalf("bounded undirected relationship quantifier returned %d rows: %#v", res.RowCount(), res.Rows)
	}
	res, err = Exec(g, mustParse(t, `MATCH (a:Person)-[:KNOWS]->{,2}(b:Person) RETURN a.name, b.name`))
	if err != nil {
		t.Fatal(err)
	}
	if res.RowCount() != 6 {
		t.Fatalf("zero-to-two relationship quantifier returned %#v", res.Rows)
	}
	res, err = Exec(g, mustParse(t, `MATCH (a:Person {name: "A"})-[rs:KNOWS]->{1,}(b:Person) RETURN b.name, size(rs) ORDER BY b.name`))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(res.Rows, [][]any{{"B", int64(1)}, {"C", int64(2)}}) {
		t.Fatalf("open-upper relationship quantifier returned %#v", res.Rows)
	}
	res, err = Exec(g, mustParse(t, `MATCH (a:Person)-[:KNOWS]->{2}(b:Person) RETURN a.name, b.name`))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(res.Rows, [][]any{{"A", "C"}}) {
		t.Fatalf("fixed relationship quantifier = %#v", res.Rows)
	}
}

func TestLegacyVariableLengthRelationshipRejectsInlinePredicate(t *testing.T) {
	for _, query := range []string{
		`MATCH (a)-[r:KNOWS* WHERE r.since > 2010]->(b) RETURN a`,
		`CYPHER 25 MATCH (a)-[r:KNOWS*1..3 WHERE r.since > 2010]->(b) RETURN a`,
	} {
		if _, err := Parse(query); err == nil {
			t.Errorf("legacy variable-length relationship accepted inline WHERE: %s", query)
		}
	}
	if _, err := Parse(`CYPHER 25 MATCH (a)-[r:KNOWS WHERE r.since > 2010]->{1,3}(b) RETURN a`); err != nil {
		t.Fatalf("modern quantified relationship rejected inline WHERE: %v", err)
	}
}

func TestNestedQuantifiersInsideQuantifiedPathAreRejectedAtCorrectStage(t *testing.T) {
	legacyVariableLength := `MATCH ((a)-[:KNOWS*1..2]->(b)){2,3} RETURN a`
	if _, err := Parse(legacyVariableLength); err == nil || !strings.Contains(err.Error(), "variable-length relationships cannot be part of a quantified path pattern") {
		t.Fatalf("legacy variable-length relationship error = %v, want parse-time syntax rejection", err)
	}
	nestedQuantified := `MATCH (((a)-[:KNOWS]->(b)){1,2}){2,3} RETURN a`
	parsed, err := Parse(nestedQuantified)
	if err != nil {
		t.Fatalf("nested quantified path should reach semantic validation: %v", err)
	}
	if _, err = Exec(graph.New(), parsed); err == nil || !strings.Contains(err.Error(), "cannot be nested") {
		t.Fatalf("nested quantified pattern error = %v", err)
	}
	// Quantifiers inside a predicate subquery are not nested in the path body;
	// Neo4j explicitly permits this form.
	if _, err := Exec(graph.New(), mustParse(t, `MATCH ((n)-[:R]->(m) WHERE EXISTS { MATCH (n)-[:S]->+(:X) }){2,3} RETURN n`)); err != nil {
		t.Fatalf("quantified relationship inside a predicate subquery was rejected: %v", err)
	}
}

func TestOptionalScopedCallPreservesOuterRow(t *testing.T) {
	values, err := Exec(graph.New(), mustParse(t, `UNWIND [1, 2] AS x CALL (x) { RETURN x + 10 AS value } RETURN x, value ORDER BY x`))
	if err != nil || !reflect.DeepEqual(values.Rows, [][]any{{int64(1), int64(11)}, {int64(2), int64(12)}}) {
		t.Fatalf("scoped CALL did not preserve outer variables: %#v err=%v", values, err)
	}
	q := mustParse(t, `OPTIONAL CALL () { MATCH (n:Missing) RETURN n AS found } RETURN found IS NULL`)
	res, err := Exec(graph.New(), q)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(res.Rows, [][]any{{true}}) {
		t.Fatalf("optional call = %#v", res.Rows)
	}
}

func TestQuantifiedPathPatternExecutes(t *testing.T) {
	g := fixture(t)
	res, err := Exec(g, mustParse(t, `MATCH ((a)-[:KNOWS]->(b))+ RETURN a[0].name AS start, b[0].name AS endName ORDER BY start, endName`))
	if err != nil {
		t.Fatal(err)
	}
	if res.RowCount() != 5 {
		t.Fatalf("quantified path rows = %d, want 5: %#v", res.RowCount(), res.Rows)
	}
	res, err = Exec(g, mustParse(t, `MATCH ((a)-[:KNOWS]->(b)-[:LIKES]->(c))+ RETURN a[0].name, b[0].name, c[0].name`))
	if err != nil {
		t.Fatal(err)
	}
	if res.RowCount() != 1 {
		t.Fatalf("multi-segment quantified path rows = %d, want 1", res.RowCount())
	}
}

func TestQuantifiedPathRelationshipGroupVariableEquijoinsBySequence(t *testing.T) {
	g := graph.New()
	if _, err := Exec(g, mustParse(t, `CREATE (:N {name: "A"})-[:R]->(:N {name: "B"})-[:R]->(:N {name: "C"})`)); err != nil {
		t.Fatal(err)
	}
	query := `MATCH REPEATABLE ELEMENTS ((a:N)-[r:R]->(b:N)){1,2}, ((c:N)-[r:R]->(d:N)){1,2} RETURN a[0].name, b[size(b)-1].name, c[0].name, d[size(d)-1].name, size(r) ORDER BY size(r), a[0].name`
	result, err := Exec(g, mustParse(t, query))
	if err != nil {
		t.Fatal(err)
	}
	want := [][]any{
		{"A", "B", "A", "B", int64(1)},
		{"B", "C", "B", "C", int64(1)},
		{"A", "C", "A", "C", int64(2)},
	}
	if !reflect.DeepEqual(result.Rows, want) {
		t.Fatalf("reused quantified relationship group variable = %#v, want exact ordered-sequence equijoin %#v", result.Rows, want)
	}

	reversed, err := Exec(g, mustParse(t, `MATCH REPEATABLE ELEMENTS ((a:N)-[r:R]->(b:N)){1,2}, ((c:N)<-[r:R]-(d:N)){1,2} RETURN a[0].name, b[size(b)-1].name, c[0].name, d[size(d)-1].name, size(r) ORDER BY a[0].name`))
	if err != nil {
		t.Fatal(err)
	}
	wantReversed := [][]any{{"A", "B", "B", "A", int64(1)}, {"B", "C", "C", "B", int64(1)}}
	if !reflect.DeepEqual(reversed.Rows, wantReversed) {
		t.Fatalf("reversed QPP relationship group variable = %#v, want only one-edge sequence matches %#v", reversed.Rows, wantReversed)
	}

	acrossWith, err := Exec(g, mustParse(t, `MATCH ((a:N)-[r:R]->(b:N)){1,2} WITH r AS rels MATCH ((c:N)-[rels:R]->(d:N)){1,2} RETURN c[0].name, d[size(d)-1].name, size(rels) ORDER BY size(rels), c[0].name`))
	if err != nil {
		t.Fatal(err)
	}
	wantAcrossWith := [][]any{{"A", "B", int64(1)}, {"B", "C", int64(1)}, {"A", "C", int64(2)}}
	if !reflect.DeepEqual(acrossWith.Rows, wantAcrossWith) {
		t.Fatalf("QPP relationship group variable through WITH = %#v, want %#v", acrossWith.Rows, wantAcrossWith)
	}

	nodeGroupJoin, err := Exec(g, mustParse(t, `MATCH REPEATABLE ELEMENTS ((x:N)-[:R]->(b:N)){1,2}, ((x:N)-[:R]->(d:N)){1,2} RETURN x[0].name, size(x), b[size(b)-1].name, d[size(d)-1].name ORDER BY size(x), x[0].name`))
	if err != nil {
		t.Fatal(err)
	}
	wantNodeGroups := [][]any{{"A", int64(1), "B", "B"}, {"B", int64(1), "C", "C"}, {"A", int64(2), "C", "C"}}
	if !reflect.DeepEqual(nodeGroupJoin.Rows, wantNodeGroups) {
		t.Fatalf("QPP node group-variable equijoin = %#v, want %#v", nodeGroupJoin.Rows, wantNodeGroups)
	}
	if _, err := Exec(g, mustParse(t, `WITH [1] AS r MATCH ((a:N)-[r:R]->(b:N)){1} RETURN a`)); err == nil {
		t.Fatal("an ordinary list was accepted as a relationship group variable")
	}
}

func TestConcatenatedQuantifiedPathPatternsKeepIndependentGroupVariables(t *testing.T) {
	g := graph.New()
	if _, err := Exec(g, mustParse(t, `CREATE (:N {name: "A"})-[:R]->(:N {name: "B"})-[:S]->(:N {name: "C"})-[:S]->(:N {name: "D"})`)); err != nil {
		t.Fatal(err)
	}
	query := `MATCH ((a:N)-[:R]->(b:N)){1,2} ((x:N)-[:S]->(y:N)){1,2} RETURN a[0].name, b[0].name, x[0].name, y[0].name, size(y) ORDER BY size(y)`
	result, err := Exec(g, mustParse(t, query))
	if err != nil {
		t.Fatal(err)
	}
	want := [][]any{{"A", "B", "B", "C", int64(1)}, {"A", "B", "B", "C", int64(2)}}
	if !reflect.DeepEqual(result.Rows, want) {
		t.Fatalf("concatenated quantified groups = %#v, want %#v", result.Rows, want)
	}
	path, err := Exec(g, mustParse(t, `MATCH p = ((a:N {name: "A"})-[:R]->(b:N)){1} ((x:N)-[:S]->(y:N)){2} RETURN length(p)`))
	if err != nil || !reflect.DeepEqual(path.Rows, [][]any{{int64(3)}}) {
		t.Fatalf("path variable over concatenated quantified groups = %#v, err=%v", path.Rows, err)
	}
	suffix, err := Exec(g, mustParse(t, `MATCH p = ((a:N {name: "A"})-[:R]->(b:N)){1} (tail:N WHERE tail.name = "B")-[:S]->(last:N) RETURN a[0].name, b[0].name, tail.name, last.name, length(p)`))
	if err != nil || !reflect.DeepEqual(suffix.Rows, [][]any{{"A", "B", "B", "C", int64(2)}}) {
		t.Fatalf("fixed path suffix after quantified group = %#v, err=%v", suffix.Rows, err)
	}
	explained, err := Exec(g, mustParse(t, `EXPLAIN MATCH p = ((a:N {name: "A"})-[:R]->(b:N)){1} (tail:N)-[:S]->(last:N) RETURN length(p)`))
	if err != nil {
		t.Fatal(err)
	}
	if findPlanOperatorByType(explained.Plan, "Repeat(Trail)") == nil || findPlanOperatorByType(explained.Plan, "Expand(All)") == nil {
		t.Fatalf("EXPLAIN omitted quantified expansion or its fixed suffix: %#v", explained.Plan)
	}
	profiled, err := Exec(g, mustParse(t, `PROFILE MATCH p = ((a:N {name: "A"})-[:R]->(b:N)){1} (tail:N)-[:S]->(last:N) RETURN length(p)`))
	if err != nil || !reflect.DeepEqual(profiled.Rows, [][]any{{int64(2)}}) {
		t.Fatalf("PROFILE quantified path with fixed suffix = %#v, err=%v", profiled.Rows, err)
	}
	if findPlanOperatorByType(profiled.Profile, "Repeat(Trail)") == nil || findPlanOperatorByType(profiled.Profile, "Expand(All)") == nil {
		t.Fatalf("PROFILE omitted quantified expansion or its fixed suffix: %#v", profiled.Profile)
	}
	dependentGroups := `MATCH ((a:N)-[:R]->(b:N)){1,2} ((x:N)-[:S]->(y:N)){1,2} RETURN a[0].name, y[0].name, size(y) ORDER BY size(y)`
	dependentExplain, err := Exec(g, mustParse(t, `EXPLAIN `+dependentGroups))
	if err != nil {
		t.Fatal(err)
	}
	if repeats := findPlanOperatorsByType(dependentExplain.Plan, "Repeat(Trail)"); len(repeats) != 2 || findPlanOperatorByType(dependentExplain.Plan, "CartesianProduct") != nil {
		t.Fatalf("EXPLAIN did not correlate consecutive quantified groups: %#v", dependentExplain.Plan)
	}
	dependentProfile, err := Exec(g, mustParse(t, `PROFILE `+dependentGroups))
	if err != nil {
		t.Fatal(err)
	}
	if want := [][]any{{"A", "C", int64(1)}, {"A", "C", int64(2)}}; !reflect.DeepEqual(dependentProfile.Rows, want) {
		t.Fatalf("dependent quantified groups returned %#v, want %#v", dependentProfile.Rows, want)
	}
	if repeats := findPlanOperatorsByType(dependentProfile.Profile, "Repeat(Trail)"); len(repeats) != 2 || findPlanOperatorByType(dependentProfile.Profile, "CartesianProduct") != nil {
		t.Fatalf("PROFILE did not preserve the dependent quantified-group plan: %#v", dependentProfile.Profile)
	}
}

func TestQuantifiedPathInlinePredicatesUseCurrentIterationBindings(t *testing.T) {
	g := graph.New()
	if _, err := Exec(g, mustParse(t, `CREATE (:N {value: 1})-[:R {weight: 2}]->(:N {value: 2})-[:R {weight: 4}]->(:N {value: 3})-[:R {weight: 8}]->(:N {value: 4})`)); err != nil {
		t.Fatal(err)
	}
	query := `MATCH ((a:N)-[r:R WHERE r.weight > a.value]->(b:N WHERE b.value > a.value))+ RETURN count(*)`
	result, err := Exec(g, mustParse(t, query))
	if err != nil {
		t.Fatal(err)
	}
	if got := result.Rows[0][0]; got != int64(6) {
		t.Fatalf("quantified inline predicates produced %#v rows, want 6 paths", got)
	}
}

func TestQuantifiedPathPatternWhereFiltersEachRepeatedSegment(t *testing.T) {
	g := graph.New()
	if _, err := Exec(g, mustParse(t, `CREATE (:N {value: 1})-[:R {weight: 2}]->(:N {value: 2})-[:R {weight: 4}]->(:N {value: 3})-[:R {weight: 8}]->(:N {value: 4})`)); err != nil {
		t.Fatal(err)
	}
	query := `MATCH ((a:N)-[r:R]->(b:N) WHERE r.weight > a.value AND b.value < 4)+ RETURN a[0].value, b[-1].value, size(r) ORDER BY a[0].value, b[-1].value`
	result, err := Exec(g, mustParse(t, query))
	if err != nil {
		t.Fatal(err)
	}
	want := [][]any{{int64(1), int64(2), int64(1)}, {int64(1), int64(3), int64(2)}, {int64(2), int64(3), int64(1)}}
	if !reflect.DeepEqual(result.Rows, want) {
		t.Fatalf("quantified path WHERE did not filter individual repeated segments: got %#v want %#v", result.Rows, want)
	}
	if _, err := Exec(g, mustParse(t, `MATCH ((a)-[:R]->(b) WHERE missing.value > 0)+ RETURN a`)); err == nil {
		t.Fatal("quantified path WHERE accepted an undefined variable")
	}
}

func TestParenthesizedPathPatternWhereFiltersTheWholePath(t *testing.T) {
	g := graph.New()
	if _, err := Exec(g, mustParse(t, `CREATE (:N {value: 1})-[:R]->(:N {value: 2})-[:R]->(:N {value: 3})`)); err != nil {
		t.Fatal(err)
	}
	query := `MATCH p = ((a:N)-[:R]->(b:N) WHERE b.value = 3) RETURN a.value, b.value, length(p)`
	result, err := Exec(g, mustParse(t, query))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(result.Rows, [][]any{{int64(2), int64(3), int64(1)}}) {
		t.Fatalf("parenthesized path predicate = %#v", result.Rows)
	}
}

func TestSearchSubclauseExecutesVectorAndFulltext(t *testing.T) {
	g := graph.New()
	catalog := graph.NewIndexCatalog()
	catalog.PutVector(graph.VectorIndex{Name: "docs_vec", Label: "Doc", Property: "embedding", FilterProperties: []string{"title", "metadata"}, Dimensions: 2})
	catalog.PutFulltext(graph.FulltextIndex{Name: "docs_text", Labels: []string{"Doc"}, Properties: []string{"title"}, Analyzer: "standard"})
	g.SetIndexCatalog(catalog)
	// Insert the less relevant document first. SEARCH must return index ranking,
	// not the order in which MATCH happened to scan the graph.
	if _, err := Exec(g, mustParse(t, `CYPHER 25 CREATE (:Doc {title: "other", embedding: [0.0, 1.0]}), (:Doc {title: "graph database", embedding: [1.0, 0.0]}), (:Doc {title: "typed", metadata: uuid("550e8400-e29b-41d4-a716-446655440000"), embedding: [0.0, 0.2]})`)); err != nil {
		t.Fatal(err)
	}
	res, err := Exec(g, mustParse(t, `CYPHER 25 MATCH (n:Doc) SEARCH n IN (VECTOR INDEX docs_vec FOR [1.0, 0.0] LIMIT 1) SCORE AS score RETURN n.title, score`))
	if err != nil {
		t.Fatal(err)
	}
	if res.RowCount() != 1 || res.Rows[0][0] != "graph database" {
		t.Fatalf("vector SEARCH = %#v", res.Rows)
	}
	res, err = Exec(g, mustParse(t, `CYPHER 25 MATCH (n:Doc) SEARCH n IN (VECTOR INDEX docs_vec FOR [1.0, 0.0] LIMIT 2) SCORE AS score RETURN n.title, score`))
	if err != nil {
		t.Fatal(err)
	}
	if res.RowCount() != 2 || res.Rows[0][0] != "graph database" || res.Rows[1][0] != "other" || res.Rows[0][1].(float64) <= res.Rows[1][1].(float64) {
		t.Fatalf("vector SEARCH did not preserve relevance order and scores: %#v", res.Rows)
	}
	res, err = Exec(g, mustParse(t, `CYPHER 25 MATCH (n:Doc) SEARCH n IN (VECTOR INDEX docs_vec FOR [1.0, 0.0] WHERE n.metadata = uuid("550e8400-e29b-41d4-a716-446655440000") LIMIT 10) RETURN n.title`))
	if err != nil || res.RowCount() != 0 {
		t.Fatalf("unsupported UUID additional property was not indexed as null: rows=%#v err=%v", res.Rows, err)
	}
	res, err = Exec(g, mustParse(t, `CYPHER 25 MATCH (n:Doc) SEARCH n IN (VECTOR INDEX docs_vec FOR [1.0, 0.0] WHERE n.metadata IS NULL AND n.title = "typed" LIMIT 10) RETURN n.title`))
	if err != nil || !reflect.DeepEqual(res.Rows, [][]any{{"typed"}}) {
		var rows [][]any
		if res != nil {
			rows = res.Rows
		}
		t.Fatalf("unsupported UUID additional property did not behave as indexed null: rows=%#v err=%v", rows, err)
	}
	res, err = Exec(g, mustParse(t, `CYPHER 25 MATCH (n:Doc) SEARCH n IN (VECTOR INDEX docs_vec FOR [1.0, 0.0] WHERE n.metadata IS NOT NULL LIMIT 10) RETURN n.title`))
	if err != nil || res.RowCount() != 0 {
		t.Fatalf("unsupported UUID additional property passed an indexed IS NOT NULL filter: result=%#v err=%v", res, err)
	}
	// MATCH-level WHERE is a post-filter regardless of whether it appears
	// before or after SEARCH; SEARCH's own nested WHERE is the in-index filter.
	for _, query := range []string{
		`CYPHER 25 MATCH (n:Doc) WHERE n.title = "other" SEARCH n IN (VECTOR INDEX docs_vec FOR [1.0, 0.0] LIMIT 1) RETURN n.title`,
		`CYPHER 25 MATCH (n:Doc) SEARCH n IN (VECTOR INDEX docs_vec FOR [1.0, 0.0] LIMIT 1) WHERE n.title = "other" RETURN n.title`,
	} {
		postFiltered, err := Exec(g, mustParse(t, query))
		if err != nil || postFiltered.RowCount() != 0 {
			t.Fatalf("MATCH WHERE placement changed SEARCH post-filter semantics for %q: %#v err=%v", query, postFiltered, err)
		}
	}
	res, err = Exec(g, mustParse(t, `CYPHER 25 UNWIND [[1.0, 0.0], [0.0, 1.0]] AS query MATCH (n:Doc) SEARCH n IN (VECTOR INDEX docs_vec FOR query LIMIT 1) RETURN n.title`))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(res.Rows, [][]any{{"graph database"}, {"other"}}) {
		t.Fatalf("correlated vector SEARCH changed input-row grouping: %#v", res.Rows)
	}
	res, err = Exec(g, mustParse(t, `CYPHER 25 MATCH (n:Doc) SEARCH n IN (FULLTEXT INDEX docs_text FOR "graph" LIMIT 1) SCORE AS score RETURN n.title, score`))
	if err != nil {
		t.Fatal(err)
	}
	if res.RowCount() != 1 || res.Rows[0][0] != "graph database" {
		t.Fatalf("fulltext SEARCH = %#v", res.Rows)
	}
	for _, tc := range []struct {
		name, query string
		params      Params
	}{
		{name: "vector", query: `CYPHER 25 MATCH (n:Doc) SEARCH n IN (VECTOR INDEX docs_vec FOR [1.0, 0.0] LIMIT 1) RETURN n.title`},
		{name: "fulltext", query: `CYPHER 25 MATCH (n:Doc) SEARCH n IN (FULLTEXT INDEX $index FOR "graph" LIMIT 1) RETURN n.title`, params: Params{"index": "docs_text"}},
	} {
		t.Run("index selection "+tc.name, func(t *testing.T) {
			result, err := ExecParams(g, mustParse(t, tc.query), tc.params)
			if err != nil || result.RowCount() != 1 || result.Rows[0][0] != "graph database" {
				t.Fatalf("parameterized %s SEARCH = %#v, err=%v", tc.name, result, err)
			}
		})
	}
	parameterized, err := Parse(`CYPHER 25 MATCH (n:Doc) SEARCH n IN (FULLTEXT INDEX $index FOR "graph" LIMIT 1) RETURN n`)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		params Params
	}{
		{name: "missing"},
		{name: "non-string", params: Params{"index": int64(1)}},
		{name: "empty", params: Params{"index": ""}},
	} {
		t.Run("invalid index parameter "+tc.name, func(t *testing.T) {
			if _, err := ExecParams(g, parameterized, tc.params); err == nil || !strings.Contains(err.Error(), "SEARCH index parameter $index") {
				t.Fatalf("invalid index parameter error = %v", err)
			}
		})
	}
	res, err = Exec(g, mustParse(t, `CYPHER 25 MATCH (n:Doc) SEARCH n IN (FULLTEXT INDEX docs_text FOR "graph" WITH ANALYZER "standard" SKIP 0 LIMIT 2) SCORE AS rank WHERE n.title CONTAINS "graph" RETURN n.title, rank`))
	if err != nil {
		t.Fatal(err)
	}
	if res.RowCount() != 1 || res.Rows[0][0] != "graph database" {
		t.Fatalf("fulltext SEARCH analyzer/skip/score = %#v", res.Rows)
	}
	res, err = Exec(g, mustParse(t, `CYPHER 25 MATCH (n:Doc) SEARCH n IN (VECTOR INDEX docs_vec FOR [1.0, 0.0] WHERE n.title = "other" LIMIT 1) RETURN n.title`))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(res.Rows, [][]any{{"other"}}) {
		t.Fatalf("SEARCH vector WHERE filter = %#v", res.Rows)
	}
	res, err = Exec(g, mustParse(t, `CYPHER 25 MATCH (n:Doc) SEARCH n IN (VECTOR INDEX docs_vec FOR [1.0, 0.0] WHERE n.title IN ["other", "typed"] LIMIT 10) RETURN n.title`))
	if err != nil {
		t.Fatal(err)
	}
	matchedTitles := make(map[string]bool, len(res.Rows))
	for _, row := range res.Rows {
		matchedTitles[row[0].(string)] = true
	}
	if len(matchedTitles) != 2 || !matchedTitles["other"] || !matchedTitles["typed"] {
		t.Fatalf("SEARCH vector WHERE IN filter = %#v, want other and typed", res.Rows)
	}
	res, err = Exec(g, mustParse(t, `CYPHER 25 MATCH (n:Doc) SEARCH n IN (VECTOR INDEX docs_vec FOR [1.0, 0.0] WHERE n.title IN ["other", "typed"] AND n.title IN ["typed", "graph database"] LIMIT 10) RETURN n.title`))
	if err != nil || !reflect.DeepEqual(res.Rows, [][]any{{"typed"}}) {
		t.Fatalf("SEARCH vector WHERE intersecting IN filters = %#v, err=%v", res.Rows, err)
	}
	if _, err := Exec(g, mustParse(t, `CYPHER 25 MATCH (n:Doc) SEARCH n IN (VECTOR INDEX docs_vec FOR [1.0, 0.0] WHERE n.unindexed = true LIMIT 1) RETURN n.title`)); err == nil || !strings.Contains(err.Error(), "not stored in vector index") {
		t.Fatalf("SEARCH accepted a filter property absent from vector index WITH list: %v", err)
	}
	res, err = Exec(g, mustParse(t, `CYPHER 25 MATCH (n:Doc) SEARCH n IN (VECTOR INDEX docs_vec FOR [1.0, 0.0] LIMIT 0) RETURN n.title`))
	if err != nil {
		t.Fatal(err)
	}
	if res.RowCount() != 0 {
		t.Fatalf("SEARCH LIMIT 0 returned %#v", res.Rows)
	}
	res, err = Exec(g, mustParse(t, `CYPHER 25 OPTIONAL MATCH (n:Doc) SEARCH n IN (VECTOR INDEX docs_vec FOR [1.0, 0.0] LIMIT 0) RETURN n IS NULL`))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(res.Rows, [][]any{{true}}) {
		t.Fatalf("OPTIONAL SEARCH LIMIT 0 = %#v", res.Rows)
	}
}

func TestSearchIndexParameterParserValidation(t *testing.T) {
	valid := []string{
		`CYPHER 25 MATCH (n) SEARCH n IN (VECTOR INDEX docs FOR [1.0, 0.0] LIMIT 1) RETURN n`,
		`CYPHER 25 MATCH (n) SEARCH n IN (FULLTEXT INDEX $index FOR "graph" WITH ANALYZER $analyzer OFFSET $skip LIMIT $limit) SCORE AS rank RETURN n, rank`,
	}
	for _, query := range valid {
		if _, err := Parse(query); err != nil {
			t.Errorf("parameterized SEARCH did not parse: %v\n%s", err, query)
		}
	}
	invalid := []string{
		`CYPHER 25 MATCH (n) SEARCH (VECTOR INDEX $index FOR [1.0] LIMIT 1) RETURN n`,
		`CYPHER 25 MATCH (n) SEARCH IN (VECTOR INDEX $index FOR [1.0] LIMIT 1) RETURN n`,
		`CYPHER 25 MATCH (n) SEARCH n (VECTOR INDEX $index FOR [1.0] LIMIT 1) RETURN n`,
		`CYPHER 25 MATCH (n) SEARCH n IN VECTOR INDEX $index FOR [1.0] LIMIT 1 RETURN n`,
		`CYPHER 25 MATCH (n) SEARCH n IN (UNKNOWN INDEX $index FOR "graph" LIMIT 1) RETURN n`,
		`CYPHER 25 MATCH (n) SEARCH n IN (VECTOR $index FOR [1.0] LIMIT 1) RETURN n`,
		`CYPHER 25 MATCH (n) SEARCH n IN (VECTOR INDEX $index FOR [1.0] LIMIT 1) RETURN n`,
		`CYPHER 25 MATCH (n) SEARCH n IN (VECTOR INDEX, FOR [1.0] LIMIT 1) RETURN n`,
		`CYPHER 25 MATCH (n) SEARCH n IN (FULLTEXT INDEX FOR "graph" LIMIT 1) RETURN n`,
		`CYPHER 25 MATCH (n) SEARCH n IN (FULLTEXT INDEX $index "graph" LIMIT 1) RETURN n`,
		`CYPHER 25 MATCH (n) SEARCH n IN (VECTOR INDEX $index FOR LIMIT 1) RETURN n`,
		`CYPHER 25 MATCH (n) SEARCH n IN (VECTOR INDEX $index FOR [1.0] WHERE LIMIT 1) RETURN n`,
		`CYPHER 25 MATCH (n) SEARCH n IN (FULLTEXT INDEX $index FOR "graph" WITH wrong "standard" LIMIT 1) RETURN n`,
		`CYPHER 25 MATCH (n) SEARCH n IN (FULLTEXT INDEX $index FOR "graph" WITH ANALYZER LIMIT 1) RETURN n`,
		`CYPHER 25 MATCH (n) SEARCH n IN (FULLTEXT INDEX $index FOR "graph" WHERE true LIMIT 1) RETURN n`,
		`CYPHER 25 MATCH (n) SEARCH n IN (VECTOR INDEX $index FOR [1.0] SKIP 1 LIMIT 1) RETURN n`,
		`CYPHER 25 MATCH (n) SEARCH n IN (FULLTEXT INDEX $index FOR "graph") RETURN n`,
		`CYPHER 25 MATCH (n) SEARCH n IN (FULLTEXT INDEX $index FOR "graph" SKIP 1) RETURN n`,
		`CYPHER 25 MATCH (n) SEARCH n IN (FULLTEXT INDEX $index FOR "graph" SKIP LIMIT 1) RETURN n`,
		`CYPHER 25 MATCH (n) SEARCH n IN (FULLTEXT INDEX $index FOR "graph" LIMIT) RETURN n`,
		`CYPHER 25 MATCH (n) SEARCH n IN (FULLTEXT INDEX $index FOR "graph" LIMIT 1 SCORE AS rank RETURN n`,
		`CYPHER 25 MATCH (n) SEARCH n IN (FULLTEXT INDEX $index FOR "graph" LIMIT 1 SCORE) RETURN n`,
		`CYPHER 25 MATCH (n) SEARCH n IN (FULLTEXT INDEX $index FOR "graph" LIMIT 1 SCORE AS rank) RETURN n`,
		`CYPHER 25 MATCH (n) SEARCH n IN (FULLTEXT INDEX $index FOR "graph" LIMIT 1) SCORE AS`,
		`CYPHER 25 MATCH (n) SEARCH n IN (FULLTEXT INDEX $index FOR "graph" LIMIT 1) SCORE rank RETURN n`,
	}
	for _, query := range invalid {
		if _, err := Parse(query); err == nil {
			t.Errorf("invalid SEARCH syntax unexpectedly parsed: %s", query)
		}
	}
}

func TestSearchVectorFilterRejectsConflictingPredicates(t *testing.T) {
	invalid := []string{
		`n.rating > 0 AND n.rating >= 1`,
		`n.rating < 10 AND n.rating <= 9`,
		`n.rating = 1 AND n.rating > 0`,
		`n.rating IN [1, 2] AND n.rating >= 1`,
		`n.rating = 1 AND n.rating = 2`,
		`n.rating > 0 AND n.rating > -1 AND n.rating < 10`,
		`[1, 2] IN n.rating`,
	}
	for _, predicate := range invalid {
		t.Run(predicate, func(t *testing.T) {
			query := `CYPHER 25 MATCH (n:Doc) SEARCH n IN (VECTOR INDEX missing FOR [1.0, 0.0] WHERE ` + predicate + ` LIMIT 2) RETURN n`
			if _, err := Exec(graph.New(), mustParse(t, query)); err == nil || !strings.Contains(err.Error(), "invalid SEARCH vector WHERE predicate combination") {
				t.Fatalf("conflicting SEARCH predicates %q error = %v", predicate, err)
			}
		})
	}

	for _, predicate := range []string{
		`n.rating >= 0 AND n.rating <= 10`,
		`n.rating > 0 AND n.category = "graph"`,
		`n.rating IN [1, 2] AND n.category IN ["graph", "db"]`,
		`n.rating IN [1, 2] AND n.rating IN [2, 3]`,
	} {
		t.Run("valid "+predicate, func(t *testing.T) {
			query := `CYPHER 25 MATCH (n:Doc) SEARCH n IN (VECTOR INDEX missing FOR [1.0, 0.0] WHERE ` + predicate + ` LIMIT 2) RETURN n`
			_, err := Exec(graph.New(), mustParse(t, query))
			if err == nil || !strings.Contains(err.Error(), `vector index "missing" does not exist`) {
				t.Fatalf("valid SEARCH predicates %q did not proceed to index lookup: %v", predicate, err)
			}
		})
	}
}

func TestValidVectorSearchFilterConstraintBranches(t *testing.T) {
	property := PropExpr{Target: VarExpr{Name: "n"}, Key: "rating"}
	otherProperty := PropExpr{Target: VarExpr{Name: "n"}, Key: "other"}
	literal := LitExpr{Val: int64(1)}
	cases := []struct {
		name string
		expr Expr
		want bool
	}{
		{name: "non predicate", expr: literal},
		{name: "unsupported operator", expr: BinExpr{Op: "CONTAINS", L: property, R: literal}},
		{name: "no property", expr: BinExpr{Op: "=", L: literal, R: LitExpr{Val: int64(2)}}},
		{name: "IN property on right", expr: BinExpr{Op: "IN", L: LitExpr{Val: []any{int64(1)}}, R: property}},
		{name: "two bound properties", expr: BinExpr{Op: "=", L: property, R: otherProperty}},
		{name: "references binding outside property", expr: BinExpr{Op: ">", L: property, R: CallExpr{Name: "coalesce", Args: []Expr{VarExpr{Name: "n"}}}}},
		{name: "lower and upper", expr: BinExpr{Op: "AND", L: BinExpr{Op: ">", L: property, R: literal}, R: BinExpr{Op: "<", L: property, R: LitExpr{Val: int64(10)}}}, want: true},
		{name: "upper with property on right", expr: BinExpr{Op: ">", L: literal, R: property}, want: true},
		{name: "lower with property on right", expr: BinExpr{Op: "<", L: literal, R: property}, want: true},
		{name: "is null", expr: BinExpr{Op: "IS NULL", L: property}, want: true},
		{name: "is not null", expr: BinExpr{Op: "IS NOT NULL", L: property}, want: true},
		{name: "null with right operand", expr: BinExpr{Op: "IS NULL", L: property, R: literal}},
		{name: "exact and exact", expr: BinExpr{Op: "AND", L: BinExpr{Op: "=", L: property, R: literal}, R: BinExpr{Op: "IN", L: property, R: LitExpr{Val: []any{int64(1)}}}}},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			if got := validVectorSearchFilter(test.expr, "n"); got != test.want {
				t.Fatalf("validVectorSearchFilter() = %v, want %v", got, test.want)
			}
		})
	}
	if addSearchPropertyConstraint(map[string]searchPropertyConstraints{}, "rating", "unknown") {
		t.Fatal("unknown vector search constraint kind was accepted")
	}
}

func TestSearchSubclauseExecutesRelationshipIndexes(t *testing.T) {
	g := graph.New()
	catalog := graph.NewIndexCatalog()
	catalog.PutVector(graph.VectorIndex{
		Name: "edge_vec", EntityType: "RELATIONSHIP", RelationshipTypes: []string{"R"},
		Property: "embedding", Dimensions: 2,
	})
	catalog.PutFulltext(graph.FulltextIndex{
		Name: "edge_text", EntityType: "RELATIONSHIP", RelationshipTypes: []string{"R"},
		Properties: []string{"description"}, Analyzer: "standard",
	})
	g.SetIndexCatalog(catalog)
	if _, err := Exec(g, mustParse(t, `
		CREATE (:Source {id: 1})-[:R {embedding: [0.0, 1.0], description: "unrelated note"}]->(:Target {id: 1}),
		       (:Source {id: 2})-[:R {embedding: [1.0, 0.0], description: "graph search"}]->(:Target {id: 2}),
		       (:Source {id: 3})-[:R {embedding: [0.8, 0.2], description: "graph database"}]->(:Target {id: 3})
	`)); err != nil {
		t.Fatal(err)
	}
	vector, err := Exec(g, mustParse(t, `CYPHER 25 MATCH ()-[r:R]->() SEARCH r IN (VECTOR INDEX edge_vec FOR [1.0, 0.0] LIMIT 1) SCORE AS score RETURN r.embedding, score`))
	if err != nil {
		t.Fatal(err)
	}
	if vector.RowCount() != 1 || !reflect.DeepEqual(vector.Rows[0][0], []any{float64(1), float64(0)}) || vector.Rows[0][1].(float64) != 1 {
		t.Fatalf("relationship vector SEARCH = %#v", vector.Rows)
	}
	fulltext, err := Exec(g, mustParse(t, `CYPHER 25 MATCH ()-[r:R]->() SEARCH r IN (FULLTEXT INDEX edge_text FOR "graph" LIMIT 1) SCORE AS score RETURN r.description, score`))
	if err != nil {
		t.Fatal(err)
	}
	if fulltext.RowCount() != 1 || fulltext.Rows[0][0] != "graph search" {
		t.Fatalf("relationship fulltext SEARCH = %#v", fulltext.Rows)
	}
	windowed, err := Exec(g, mustParse(t, `CYPHER 25 MATCH ()-[r:R]->() SEARCH r IN (FULLTEXT INDEX edge_text FOR "graph" SKIP 1 LIMIT 1) RETURN r.description`))
	if err != nil || !reflect.DeepEqual(windowed.Rows, [][]any{{"graph database"}}) {
		t.Fatalf("relationship fulltext SEARCH window = %#v, err=%v", windowed.Rows, err)
	}
	emptyWindow, err := Exec(g, mustParse(t, `CYPHER 25 MATCH ()-[r:R]->() SEARCH r IN (FULLTEXT INDEX edge_text FOR "graph" SKIP 20 LIMIT 1) RETURN r`))
	if err != nil || emptyWindow.RowCount() != 0 {
		t.Fatalf("relationship fulltext SEARCH past end = %#v, err=%v", emptyWindow.Rows, err)
	}
	noCandidates, err := Exec(g, mustParse(t, `CYPHER 25 MATCH ()-[r:R]->() WHERE false SEARCH r IN (FULLTEXT INDEX edge_text FOR "graph" LIMIT 1) RETURN r`))
	if err != nil || noCandidates.RowCount() != 0 {
		t.Fatalf("SEARCH with no MATCH candidates = %#v, err=%v", noCandidates.Rows, err)
	}
	for _, query := range []string{
		`CYPHER 25 MATCH ()-[r:R]->() SEARCH r IN (VECTOR INDEX edge_vec FOR [1.0] LIMIT 1) RETURN r`,
		`CYPHER 25 MATCH ()-[r:R]->() SEARCH r IN (FULLTEXT INDEX edge_text FOR "graph" SKIP -1 LIMIT 1) RETURN r`,
		`CYPHER 25 MATCH ()-[r:R]->() SEARCH r IN (FULLTEXT INDEX edge_text FOR "graph" LIMIT "one") RETURN r`,
		`CYPHER 25 MATCH ()-[r:R]->() SEARCH r IN (FULLTEXT INDEX missing FOR "graph" LIMIT 1) RETURN r`,
		`CYPHER 25 MATCH ()-[r:R]->() SEARCH r IN (FULLTEXT INDEX edge_text FOR "graph" LIMIT 2) WHERE r.description RETURN r`,
	} {
		parsed, parseErr := Parse(query)
		if parseErr == nil {
			_, parseErr = Exec(g, parsed)
		}
		if parseErr == nil {
			t.Errorf("invalid relationship SEARCH query unexpectedly succeeded: %s", query)
		}
	}
	optional, err := Exec(g, mustParse(t, `CYPHER 25 OPTIONAL MATCH ()-[r:Missing]->() SEARCH r IN (VECTOR INDEX edge_vec FOR [1.0, 0.0] LIMIT 1) SCORE AS score RETURN r IS NULL, score`))
	if err != nil || !reflect.DeepEqual(optional.Rows, [][]any{{true, nil}}) {
		t.Fatalf("optional relationship SEARCH = %#v, err=%v", optional.Rows, err)
	}
}

func TestSearchSubclauseRequiresCypher25(t *testing.T) {
	for _, query := range []string{
		`MATCH (n:Doc) SEARCH n IN (VECTOR INDEX docs_vec FOR [1.0] LIMIT 1) RETURN n`,
		`CYPHER 5 MATCH (n:Doc) SEARCH n IN (VECTOR INDEX docs_vec FOR [1.0] LIMIT 1) RETURN n`,
	} {
		if _, err := Exec(graph.New(), mustParse(t, query)); err == nil || !strings.Contains(err.Error(), "requires Cypher 25") {
			t.Errorf("pre-Cypher-25 SEARCH %q error = %v", query, err)
		}
	}
}

func TestSearchExecutorValidationAndOptionalRows(t *testing.T) {
	g := graph.New()
	ctx := NewEvalCtx(g, nil)
	input := []row{{"keep": int64(1)}}
	unchanged, err := execSearch(g, ctx, input, nil, nil)
	if err != nil || len(unchanged) != 1 || unchanged[0]["keep"] != int64(1) {
		t.Fatalf("nil SEARCH clause = %#v, err=%v", unchanged, err)
	}
	for _, test := range []struct {
		name   string
		search SearchClause
		want   string
	}{
		{
			name:   "limit exceeds protocol range",
			search: SearchClause{Skip: LitExpr{Val: int64(0)}, Limit: LitExpr{Val: int64(1 << 31)}},
			want:   "SEARCH LIMIT must not exceed 2147483647",
		},
		{
			name:   "skip and limit overflow",
			search: SearchClause{Skip: LitExpr{Val: int64(^uint64(0) >> 1)}, Limit: LitExpr{Val: int64(1)}},
			want:   "SEARCH window is too large",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, err := execSearch(g, ctx, nil, &test.search, nil); err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("execSearch error = %v, want %q", err, test.want)
			}
		})
	}
	invalidQuery := SearchClause{
		Binding: "n", Kind: "VECTOR", Query: VarExpr{Name: "undefined"},
		Limit: LitExpr{Val: int64(1)},
	}
	if _, err := execSearch(g, ctx, []row{{"n": &graph.Node{ID: 1}}}, &invalidQuery, nil); err == nil || !strings.Contains(err.Error(), `variable "undefined" is not defined`) {
		t.Fatalf("undefined SEARCH expression error = %v", err)
	}
	optional := SearchClause{Binding: "n", Kind: "VECTOR", Limit: LitExpr{Val: int64(1)}, ScoreAlias: "score"}
	rows, err := execSearch(g, ctx, []row{{"n": nil}}, &optional, nil)
	if err != nil || len(rows) != 1 || rows[0]["n"] != nil || rows[0]["score"] != nil {
		t.Fatalf("optional null SEARCH row = %#v, err=%v", rows, err)
	}
}

func TestSearchExecutorValidatesCorrelatedGroupsAndFilters(t *testing.T) {
	g := graph.New()
	catalog := graph.NewIndexCatalog()
	catalog.PutVector(graph.VectorIndex{Name: "group_vec", Label: "Doc", Property: "embedding", Dimensions: 2})
	g.SetIndexCatalog(catalog)
	if _, err := Exec(g, mustParse(t, `CREATE (:Doc {embedding: [1.0, 0.0]})`)); err != nil {
		t.Fatal(err)
	}
	node := g.Nodes()[0]
	ctx := NewEvalCtx(g, nil)
	search := &SearchClause{
		Binding: "n", Kind: "VECTOR", IndexName: "group_vec",
		Query: LitExpr{Val: []float64{1, 0}}, Skip: VarExpr{Name: "skip"}, Limit: VarExpr{Name: "limit"},
	}
	rows := []row{
		{"n": node, "skip": int64(0), "limit": int64(1)},
		{"n": node, "skip": int64(^uint64(0) >> 1), "limit": int64(1)},
	}
	if _, err := execSearch(g, ctx, rows, search, nil); err == nil || !strings.Contains(err.Error(), "SEARCH window is too large") {
		t.Fatalf("correlated SEARCH overflow error = %v", err)
	}
	rows[1]["skip"], rows[1]["limit"] = int64(0), int64(1<<31)
	if _, err := execSearch(g, ctx, rows, search, nil); err == nil || !strings.Contains(err.Error(), "SEARCH LIMIT must not exceed 2147483647") {
		t.Fatalf("correlated SEARCH limit error = %v", err)
	}
	rows[1]["skip"], rows[1]["limit"] = int64(0), int64(1)
	search.Where = VarExpr{Name: "missing"}
	if _, err := execSearch(g, ctx, rows[:1], search, nil); err == nil || !strings.Contains(err.Error(), `variable "missing" is not defined`) {
		t.Fatalf("SEARCH filter evaluation error = %v", err)
	}
	search.Where = LitExpr{Val: "not a boolean"}
	if _, err := execSearch(g, ctx, rows[:1], search, nil); err == nil || !strings.Contains(err.Error(), "expected boolean, got string") {
		t.Fatalf("SEARCH filter type error = %v", err)
	}
	search.Where = nil
	if _, err := execSearch(g, ctx, []row{{"n": "not an entity", "skip": int64(0), "limit": int64(1)}}, search, nil); err == nil || !strings.Contains(err.Error(), "not a node or relationship") {
		t.Fatalf("invalid SEARCH binding error = %v", err)
	}
}

func TestSearchRejectsUnsupportedPatternShapes(t *testing.T) {
	for _, query := range []string{
		`MATCH (n:Doc), (m:Doc) SEARCH n IN (VECTOR INDEX ix FOR [1.0] LIMIT 1) RETURN n`,
		`MATCH (n:Doc)-[r:R]->() SEARCH n IN (VECTOR INDEX ix FOR [1.0] LIMIT 1) RETURN n`,
		`MATCH (:Other)-[r:R]->(n:Doc) SEARCH n IN (VECTOR INDEX ix FOR [1.0] LIMIT 1) RETURN n`,
		`MATCH (n:Doc) SEARCH p IN (VECTOR INDEX ix FOR [1.0] LIMIT 1) RETURN n`,
		`MATCH (n:Doc) SEARCH n IN (VECTOR INDEX ix FOR n.embedding LIMIT 1) RETURN n`,
		`MATCH (n:Doc) SEARCH n IN (VECTOR INDEX ix FOR [1.0] WHERE n.rank <> 3 LIMIT 1) RETURN n`,
		`MATCH (n:Doc) SEARCH n IN (VECTOR INDEX ix FOR [1.0] WHERE n.rank > 3 OR n.rank < 1 LIMIT 1) RETURN n`,
	} {
		t.Run(query, func(t *testing.T) {
			if _, err := Exec(graph.New(), mustParse(t, query)); err == nil {
				t.Fatalf("unsupported SEARCH pattern unexpectedly executed: %s", query)
			}
		})
	}
}

func TestCardinalityAndUnicodeSizeSemantics(t *testing.T) {
	g := graph.New()
	res, err := Exec(g, mustParse(t, `CYPHER 25 RETURN size("é🙂"), size(vector([1, 2, 3], 3, FLOAT32)), size(vector([1, 2], 2, INTEGER32)), cardinality([]), cardinality({a: 1, b: 2}), cardinality(null)`))
	if err != nil {
		t.Fatal(err)
	}
	want := []any{int64(2), int64(3), int64(2), int64(0), int64(2), nil}
	if !reflect.DeepEqual(res.Rows, [][]any{want}) {
		t.Fatalf("scalar cardinality/size results = %#v, want %#v", res.Rows, want)
	}
	if _, err := Exec(g, mustParse(t, `CYPHER 25 RETURN cardinality("abc")`)); err == nil {
		t.Fatal("cardinality(string) should be rejected")
	}
	if _, err := Exec(g, mustParse(t, `RETURN size({a: 1})`)); err == nil {
		t.Fatal("size(map) should be rejected")
	}
	if _, err := Exec(g, mustParse(t, `CREATE (a:CARDINALITY_TEST)-[:R]->(b:CARDINALITY_TEST)`)); err != nil {
		t.Fatal(err)
	}
	res, err = Exec(g, mustParse(t, `CYPHER 25 MATCH p=(a:CARDINALITY_TEST)-[:R]->(b:CARDINALITY_TEST) RETURN cardinality(p), length(p)`))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(res.Rows, [][]any{{int64(3), int64(1)}}) {
		t.Fatalf("path cardinality/length = %#v", res.Rows)
	}

	for _, function := range RegisteredFunctions() {
		if function.Name == "size" {
			if function.Signature != "size(input :: STRING | LIST<ANY>) :: INTEGER" {
				t.Fatalf("default size() signature = %q; want Neo4j 5 signature", function.Signature)
			}
		}
	}
	for _, function := range RegisteredFunctionsForCypherVersion("5") {
		if function.Name == "size" && function.Signature != "size(input :: STRING | LIST<ANY>) :: INTEGER" {
			t.Fatalf("Cypher 5 size() signature = %q; want Neo4j 5 signature", function.Signature)
		}
	}
	var sizeInfo *FunctionInfo
	for _, function := range RegisteredFunctionsForCypherVersion("25") {
		if function.Name == "size" {
			sizeInfo = &function
			break
		}
	}
	if sizeInfo == nil || sizeInfo.Signature != "size(input :: STRING | VECTOR | LIST<ANY>) :: INTEGER" ||
		sizeInfo.Description != "Returns the number of items in a `LIST<ANY>`, the number of Unicode characters in a `STRING` or the dimension of a `VECTOR`." ||
		len(sizeInfo.ArgumentDescription) != 1 {
		t.Fatalf("Cypher 25 size() catalog entry = %#v; want Neo4j's VECTOR-aware signature and description", sizeInfo)
	}
	argument, ok := sizeInfo.ArgumentDescription[0].(map[string]any)
	if !ok || argument["type"] != "STRING | VECTOR | LIST<ANY>" || argument["description"] != "A value whose length is to be calculated." {
		t.Fatalf("size() argument metadata = %#v", sizeInfo.ArgumentDescription)
	}
}

func TestCypher25ValueTypeReportsNormalizedNullability(t *testing.T) {
	g := graph.New()
	modern, err := Exec(g, mustParse(t, `CYPHER 25 RETURN
		valueType(42), valueType([date("2020-01-01")]), valueType([1, null]),
		valueType([]), valueType({x: true}), valueType(vector([1, 2], 2, INTEGER8)),
		valueType(uuid("550e8400-e29b-41d4-a716-446655440000")), valueType(null)`))
	if err != nil {
		t.Fatal(err)
	}
	want := [][]any{{
		"INTEGER NOT NULL", "LIST<DATE NOT NULL> NOT NULL", "LIST<INTEGER> NOT NULL",
		"LIST<NOTHING NOT NULL> NOT NULL", "MAP NOT NULL", "VECTOR<INTEGER8>(2) NOT NULL",
		"UUID NOT NULL", "NULL",
	}}
	if !reflect.DeepEqual(modern.Rows, want) {
		t.Fatalf("Cypher 25 valueType rows = %#v, want %#v", modern.Rows, want)
	}
	legacy, err := Exec(g, mustParse(t, `CYPHER 5 RETURN valueType(42), valueType([1])`))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(legacy.Rows, [][]any{{"INTEGER", "LIST OF ANY?"}}) {
		t.Fatalf("Cypher 5 valueType changed: %#v", legacy.Rows)
	}
}

func TestCypher25ValueTypeOrdersNestedAndVectorTypesDeterministically(t *testing.T) {
	g := graph.New()
	forward, err := Exec(g, mustParse(t, "CYPHER 25 RETURN valueType([[1], [true]]), valueType([vector([1.0, 2.0], 2, FLOAT32), vector([1, 2], 2, INTEGER8)]), valueType([vector([1, 2, 3], 3, INTEGER8), vector([1, 2], 2, INTEGER8)])"))
	if err != nil {
		t.Fatal(err)
	}
	reversed, err := Exec(g, mustParse(t, "CYPHER 25 RETURN valueType([[true], [1]]), valueType([vector([1, 2], 2, INTEGER8), vector([1.0, 2.0], 2, FLOAT32)]), valueType([vector([1, 2], 2, INTEGER8), vector([1, 2, 3], 3, INTEGER8)])"))
	if err != nil {
		t.Fatal(err)
	}
	want := [][]any{{
		"LIST<LIST<BOOLEAN NOT NULL> NOT NULL | LIST<INTEGER NOT NULL> NOT NULL> NOT NULL",
		"LIST<VECTOR<INTEGER8>(2) NOT NULL | VECTOR<FLOAT32>(2) NOT NULL> NOT NULL",
		"LIST<VECTOR<INTEGER8>(2) NOT NULL | VECTOR<INTEGER8>(3) NOT NULL> NOT NULL",
	}}
	if !reflect.DeepEqual(forward.Rows, want) {
		t.Fatalf("forward type order = %#v, want %#v", forward.Rows, want)
	}
	if !reflect.DeepEqual(reversed.Rows, want) {
		t.Fatalf("reversed type order = %#v, want %#v", reversed.Rows, want)
	}
}
