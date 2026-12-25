package tck

import (
	"fmt"
	"os"
	"regexp"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// Result is the outcome of one scenario.
type Result struct {
	Feature  string
	Scenario string
	Passed   bool
	Failed   bool
	Skipped  bool
	Reason   string
}

// Runner executes TCK scenarios against the engine.
type Runner struct {
	SkipFunc func(sc *Scenario) bool
	Strict   bool // treat scenarios selected by SkipFunc as failures instead of silently skipping them
	Total    int
	Passed   int
	Failed   int
	Skipped  int
	Failures []Result
}

// NewRunner returns a Runner.
func NewRunner() *Runner {
	r := &Runner{SkipFunc: defaultSkip}
	return r
}

var errStepRe = regexp.MustCompile(`(?i)(SyntaxError|TypeError|ArgumentError|EntityNotFound|SemanticError|ProcedureError|ParameterMissing|ConstraintVerificationFailed|UnknownError) should be raised`)

func defaultSkip(sc *Scenario) bool {
	for _, s := range sc.Steps {
		if strings.Contains(s.Text, "result sorted by") {
			return true
		}
	}
	return false
}

// RunFeature executes all scenarios in a feature file.
func (r *Runner) RunFeature(f *Feature) {
	for _, sc := range f.Scenarios {
		r.RunScenario(f.Name, &sc)
	}
}

// RunScenario executes one scenario on a fresh graph.
func (r *Runner) RunScenario(feature string, sc *Scenario) {
	res := Result{Feature: feature, Scenario: sc.Name}
	if r.SkipFunc(sc) {
		if r.Strict {
			res.Failed = true
			res.Reason = "scenario skipped in strict TCK mode: unsupported setup"
			r.Failed++
			r.Total++
			r.Failures = append(r.Failures, res)
			return
		}
		res.Skipped = true
		res.Reason = "unsupported setup"
		r.Skipped++
		r.Failures = append(r.Failures, res)
		return
	}
	if err := r.run(sc); err != nil {
		res.Failed = true
		res.Reason = err.Error()
		r.Failed++
		r.Failures = append(r.Failures, res)
		return
	}
	res.Passed = true
	r.Passed++
	r.Total++
	r.Failures = append(r.Failures, res)
}

// graphCounts snapshots structural counts for side-effect verification.
type graphCounts struct {
	nodes  map[uint64]bool
	rels   map[uint64]bool
	labels map[string]bool // distinct labels (Neo4j counts distinct label tokens)
	// props tracks each property as "entityID.key" -> rendered value so that
	// updates (value changes) count as +1 property side effect like Neo4j.
	props map[string]string
}

func countGraph(g *graph.Graph) graphCounts {
	c := graphCounts{nodes: map[uint64]bool{}, rels: map[uint64]bool{}, labels: map[string]bool{}, props: map[string]string{}}
	for _, n := range g.Nodes() {
		c.nodes[n.ID] = true
		for _, l := range n.Labels {
			c.labels[l] = true
		}
		for k, v := range n.Props {
			c.props[fmt.Sprintf("n%d.%s", n.ID, k)] = fmt.Sprintf("%v", v)
		}
	}
	for _, rel := range g.Rels() {
		c.rels[rel.ID] = true
		for k, v := range rel.Props {
			c.props[fmt.Sprintf("r%d.%s", rel.ID, k)] = fmt.Sprintf("%v", v)
		}
	}
	return c
}

// entityDelta returns added and removed counts for a set-valued field.
func entityDelta(before, after map[uint64]bool) (added, removed int) {
	for id := range after {
		if !before[id] {
			added++
		}
	}
	for id := range before {
		if !after[id] {
			removed++
		}
	}
	return added, removed
}

// labelDelta returns distinct labels added (after) and removed (before).
func labelDelta(before, after graphCounts) (added, removed int) {
	for l := range after.labels {
		if !before.labels[l] {
			added++
		}
	}
	for l := range before.labels {
		if !after.labels[l] {
			removed++
		}
	}
	return added, removed
}

// propDelta returns the number of properties added/changed (after) and the
// number removed/changed (before), matching Neo4j's +properties/-properties.
// A value change on an existing key counts as both +1 (new value set) and
// -1 (old value removed).
func propDelta(before, after graphCounts) (addedChanged, removed int) {
	for k, v := range after.props {
		if bv, ok := before.props[k]; !ok || bv != v {
			addedChanged++
		}
	}
	for k := range before.props {
		av, ok := after.props[k]
		if !ok || av != before.props[k] {
			removed++
		}
	}
	return addedChanged, removed
}

func (r *Runner) run(sc *Scenario) error {
	g := newBaseGraph()
	var before, after graphCounts
	var query string
	var params cypher.Params
	expectErr := false

	exec := func(q string, p cypher.Params) (*cypher.Result, error) {
		parsed, err := cypher.Parse(q)
		if err != nil {
			return nil, err
		}
		return cypher.ExecParams(g, parsed, p)
	}

	cypher.ResetProcedures()

	for _, step := range sc.Steps {
		text := step.Text
		switch {
		case strings.Contains(text, "the binary-tree-1 graph"):
			var err error
			g, err = buildNamedGraph("binary-tree-1")
			if err != nil {
				return err
			}
		case strings.Contains(text, "the binary-tree-2 graph"):
			var err error
			g, err = buildNamedGraph("binary-tree-2")
			if err != nil {
				return err
			}
		case strings.Contains(text, "empty graph") || strings.Contains(text, "any graph"):
			g = newBaseGraph()
		case strings.Contains(text, "having executed"):
			q := strings.TrimSpace(step.Body)
			if strings.HasPrefix(q, "%") {
				// Control query in setup: execute against a clone so its
				// effects do not change the persistent graph.
				parsed, err := cypher.Parse(strings.TrimPrefix(q, "%"))
				if err != nil {
					return fmt.Errorf("setup control query parse: %v", err)
				}
				if _, err := cypher.ExecParams(graph.Clone(g), parsed, nil); err != nil {
					return fmt.Errorf("setup control query failed: %v", err)
				}
				break
			}
			if _, err := exec(q, nil); err != nil {
				return fmt.Errorf("setup query failed: %v", err)
			}
		case strings.Contains(text, "executing control query"):
			// A control query verifies graph state after the main query; its
			// result is compared but its side effects do not count.
			query = step.Body
		case strings.Contains(text, "parameters are"):
			params = parseParamsTable(step.Body)
		case strings.Contains(text, "there exists a procedure"):
			if err := registerProcedureStep(text, step.Body); err != nil {
				return err
			}
		case strings.Contains(text, "executing query"):
			query = step.Body
			before = countGraph(g)
		case strings.Contains(text, "the result should be empty"):
			res, err := exec(query, params)
			if err != nil {
				return fmt.Errorf("query error: %v", err)
			}
			if res.RowCount() != 0 {
				return fmt.Errorf("expected empty result, got %d rows", res.RowCount())
			}
			after = countGraph(g)
		case strings.Contains(text, "the result should be"):
			inOrder := strings.Contains(text, "in order") && !strings.Contains(text, "in any order")
			unorderedLists := strings.Contains(text, "ignoring element order for lists")
			res, err := exec(query, params)
			if err != nil {
				return fmt.Errorf("query error: %v", err)
			}
			if err := compareResult(res, step.Body, inOrder, unorderedLists); err != nil {
				return err
			}
			after = countGraph(g)
		case strings.Contains(text, "no side effects"):
			after = countGraph(g)
			if err := checkSideEffects(before, after, ""); err != nil {
				return err
			}
		case strings.Contains(text, "the side effects should be"):
			after = countGraph(g)
			if err := checkSideEffects(before, after, step.Body); err != nil {
				return err
			}
		case errStepRe.MatchString(text):
			expectErr = true
			dbgRes, dbgErr := exec(query, params)
			if os.Getenv("TCKDBG") != "" {
				n := -1
				if dbgRes != nil {
					n = dbgRes.RowCount()
				}
				fmt.Fprintf(os.Stderr, "TCKDBG query=%q err=%v resRows=%d\n", query, dbgErr, n)
			}
			if dbgErr == nil {
				return fmt.Errorf("expected query to fail but it succeeded")
			}
		default:
			return fmt.Errorf("unknown step: %s", text)
		}
	}
	_ = expectErr
	return nil
}

func checkSideEffects(before, after graphCounts, table string) error {
	// Without a table ("no side effects"), all deltas must be zero.
	if table == "" {
		addChanged, removed := propDelta(before, after)
		labelsAdd, labelsRem := labelDelta(before, after)
		nodesAdd, nodesRem := entityDelta(before.nodes, after.nodes)
		relsAdd, relsRem := entityDelta(before.rels, after.rels)
		if nodesAdd != 0 || nodesRem != 0 || relsAdd != 0 || relsRem != 0 ||
			labelsAdd != 0 || labelsRem != 0 || addChanged != 0 || removed != 0 {
			return fmt.Errorf("side effects detected: nodes +%d/-%d rels +%d/-%d labels +%d/-%d props +%d/-%d",
				nodesAdd, nodesRem, relsAdd, relsRem, labelsAdd, labelsRem, addChanged, removed)
		}
		return nil
	}
	addChanged, removed := propDelta(before, after)
	labelsAdd, labelsRem := labelDelta(before, after)
	nodesAdd, nodesRem := entityDelta(before.nodes, after.nodes)
	relsAdd, relsRem := entityDelta(before.rels, after.rels)
	// Parse table rows: | signmetric | N |
	d := struct{ nodesAdd, nodesRem, relsAdd, relsRem, labelsAdd, labelsRem, propsAdd, propsRem int }{
		nodesAdd,
		nodesRem,
		relsAdd,
		relsRem,
		labelsAdd,
		labelsRem,
		addChanged,
		removed,
	}
	for _, line := range strings.Split(table, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "|") {
			continue
		}
		cells := strings.Split(strings.Trim(line, "|"), "|")
		if len(cells) != 2 {
			continue
		}
		metric := strings.TrimSpace(cells[0])
		var wantN int
		if _, err := fmt.Sscanf(strings.TrimSpace(cells[1]), "%d", &wantN); err != nil {
			continue
		}
		var got int
		switch metric {
		case "+nodes":
			got = d.nodesAdd
		case "-nodes":
			got = d.nodesRem
		case "+relationships":
			got = d.relsAdd
		case "-relationships":
			got = d.relsRem
		case "+labels":
			got = d.labelsAdd
		case "-labels":
			got = d.labelsRem
		case "+properties":
			got = d.propsAdd
		case "-properties":
			got = d.propsRem
		default:
			continue
		}
		if got != wantN {
			return fmt.Errorf("side effect %s: want %d, got %d", metric, wantN, got)
		}
	}
	return nil
}

func compareResult(res *cypher.Result, table string, inOrder, unorderedLists bool) error {
	rows, err := parseResultTable(table)
	if err != nil {
		return err
	}
	if len(rows) == 0 {
		if res.RowCount() != 0 {
			return fmt.Errorf("expected 0 rows, got %d", res.RowCount())
		}
		return nil
	}
	header := rows[0]
	expectedRows := rows[1:]
	actualRows := tckComparableRows(res)
	if len(res.Columns) != len(header) {
		return fmt.Errorf("column count: expected %d (%v), got %d (%v)", len(header), header, len(res.Columns), res.Columns)
	}
	if inOrder {
		if len(actualRows) != len(expectedRows) {
			return fmt.Errorf("row count: expected %d, got %d", len(expectedRows), len(actualRows))
		}
		for i, erow := range expectedRows {
			for j, ecell := range erow {
				ok, err := matchesExpected(actualRows[i][j], ecell, unorderedLists)
				if err != nil {
					return err
				}
				if !ok {
					return fmt.Errorf("row %d col %d: expected %q, got %v", i, j, ecell, actualRows[i][j])
				}
			}
		}
		return nil
	}
	// Any-order matching must account for expected rows that are supersets of
	// more than one actual row (e.g. (:A:B) matches both [A,B] and [A,B,C]),
	// so a greedy match is order-dependent. Use backtracking to find a full
	// one-to-one matching of expected rows to actual rows.
	used := make([]bool, len(actualRows))
	var match func(ei int) (bool, error)
	match = func(ei int) (bool, error) {
		if ei == len(expectedRows) {
			return true, nil
		}
		erow := expectedRows[ei]
		for ai, arow := range actualRows {
			if used[ai] {
				continue
			}
			ok, err := rowMatches(arow, erow, unorderedLists)
			if err != nil {
				return false, err
			}
			if !ok {
				continue
			}
			used[ai] = true
			ok, err = match(ei + 1)
			if err != nil {
				return false, err
			}
			if ok {
				return true, nil
			}
			used[ai] = false
		}
		return false, nil
	}
	found, err := match(0)
	if err != nil {
		return err
	}
	if !found {
		actuals := make([]string, len(actualRows))
		for i, r := range actualRows {
			actuals[i] = fmt.Sprintf("%v", r[0])
		}
		return fmt.Errorf("expected row not found: %v (actual: %v)", expectedRows[0], actuals)
	}
	for i, m := range used {
		if !m {
			return fmt.Errorf("unexpected extra row: %v", actualRows[i])
		}
	}
	return nil
}

// tckComparableRows prefers the engine's typed result values so the TCK can
// distinguish temporal values from ordinary strings. Entities are converted
// to the same map shape exposed in Result.Rows, while recursively preserving
// their typed properties.
func tckComparableRows(res *cypher.Result) [][]any {
	if res == nil || len(res.RawRows) != len(res.Rows) {
		if res == nil {
			return nil
		}
		return res.Rows
	}
	rows := make([][]any, len(res.RawRows))
	for i, row := range res.RawRows {
		rows[i] = make([]any, len(row))
		for j, value := range row {
			rows[i][j] = tckComparableValue(value)
		}
	}
	return rows
}

func tckComparableValue(value any) any {
	switch v := value.(type) {
	case *graph.Node:
		return map[string]any{
			"id":         int64(v.ID),
			"labels":     v.Labels,
			"properties": tckComparableValue(v.Props),
		}
	case *graph.Relationship:
		return map[string]any{
			"id":         int64(v.ID),
			"type":       v.Type,
			"start":      int64(v.Start),
			"end":        int64(v.End),
			"properties": tckComparableValue(v.Props),
		}
	case []any:
		values := make([]any, len(v))
		for i, item := range v {
			values[i] = tckComparableValue(item)
		}
		return values
	case map[string]any:
		values := make(map[string]any, len(v))
		for key, item := range v {
			values[key] = tckComparableValue(item)
		}
		return values
	case cypher.PathValue:
		values := make([]any, len(v))
		for i, item := range v {
			values[i] = tckComparableValue(item)
		}
		return values
	default:
		return value
	}
}

// rowMatches reports whether an actual row satisfies an expected row.
func rowMatches(arow []any, erow []string, unorderedLists bool) (bool, error) {
	for j, ecell := range erow {
		ok, err := matchesExpected(arow[j], ecell, unorderedLists)
		if err != nil {
			return false, err
		}
		if !ok {
			return false, nil
		}
	}
	return true, nil
}

func parseParamsTable(table string) cypher.Params {
	params := cypher.Params{}
	for _, line := range strings.Split(table, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "|") {
			continue
		}
		cells := strings.Split(strings.Trim(line, "|"), "|")
		if len(cells) != 2 {
			continue
		}
		if v, ok := parseParamScalar(strings.TrimSpace(cells[1])); ok {
			params[strings.TrimSpace(cells[0])] = v
		}
	}
	return params
}

func parseParamScalar(s string) (any, bool) {
	s = strings.TrimSpace(s)
	switch {
	case s == "null":
		return nil, true
	case s == "true":
		return true, true
	case s == "false":
		return false, true
	case strings.HasPrefix(s, "'"):
		return strings.Trim(s, "'"), true
	case strings.HasPrefix(s, "["):
		elems, err := splitList(s)
		if err != nil {
			return nil, false
		}
		var out []any
		for _, e := range elems {
			if v, ok := parseParamScalar(e); ok {
				out = append(out, v)
			}
		}
		return out, true
	case strings.HasPrefix(s, "{"):
		if !strings.HasSuffix(s, "}") {
			return nil, false
		}
		m := map[string]any{}
		for _, part := range splitTop(s[1:len(s)-1], ',') {
			kv := strings.SplitN(part, ":", 2)
			if len(kv) != 2 {
				continue
			}
			k := strings.TrimSpace(kv[0])
			key := strings.Trim(strings.Trim(k, `"`), `'`)
			val, ok := parseParamScalar(strings.TrimSpace(kv[1]))
			if !ok {
				return nil, false
			}
			m[key] = val
		}
		return m, true
	}
	var i int64
	if _, err := fmt.Sscanf(s, "%d", &i); err == nil && !strings.ContainsAny(s, ".eE") {
		return i, true
	}
	var f float64
	if _, err := fmt.Sscanf(s, "%g", &f); err == nil {
		return f, true
	}
	return nil, false
}

func parseResultTable(table string) ([][]string, error) {
	var rows [][]string
	for _, line := range strings.Split(table, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "|") {
			continue
		}
		inner := strings.Trim(line, "|")
		var cells []string
		for _, c := range splitTop(inner, '|') {
			cells = append(cells, strings.TrimSpace(c))
		}
		rows = append(rows, cells)
	}
	return rows, nil
}
