// Package tck runs the openCypher Technology Compatibility Kit feature files
// (the same behavior suite Neo4j uses to validate Cypher) against the graphdb
// engine.
package tck

import (
	"fmt"
	"os"
	"regexp"
	"strings"
)

// Feature is a parsed .feature file.
type Feature struct {
	Name      string
	Path      string
	Scenarios []Scenario
}

// Scenario is one test scenario: setup steps, a query, and expected outcome.
type Scenario struct {
	Name  string
	Steps []Step
}

// Step is one Gherkin step. Body is the multi-line text following "text:"
// (a query block or result table).
type Step struct {
	Keyword string
	Text    string
	Body    string
}

var (
	stepRe    = regexp.MustCompile(`^    (Given|And|When|Then)\s+(.*)$`)
	scenRe    = regexp.MustCompile(`^\s*Scenario(?:\s*Outline)?:\s*(.*)$`)
	exRe      = regexp.MustCompile(`^\s*Examples:\s*$`)
	featureRe = regexp.MustCompile(`^\s*Feature:\s*(.*)$`)
)

// expandExamples clones steps replacing <placeholder> cells from an example row.
func expandExamples(steps []Step, row map[string]string) []Step {
	out := make([]Step, len(steps))
	for i, s := range steps {
		ns := Step{Keyword: s.Keyword, Text: replaceVars(s.Text, row), Body: s.Body}
		if s.Body != "" {
			ns.Body = replaceVars(s.Body, row)
		}
		out[i] = ns
	}
	return out
}

func replaceVars(s string, row map[string]string) string {
	for k, v := range row {
		s = strings.ReplaceAll(s, "<"+k+">", v)
	}
	return s
}

// ParseFile parses a single .feature file.
func ParseFile(path string) (*Feature, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	lines := strings.Split(string(data), "\n")
	feat := &Feature{Path: path}
	var cur *Scenario
	var examples []map[string]string
	isOutline := false
	var bg []Step
	i := 0
	parseStep := func(line string) (Step, int) {
		m := stepRe.FindStringSubmatch(line)
		text := strings.TrimSpace(m[2])
		s := Step{Keyword: m[1], Text: text}
		consumed := 0
		if strings.HasSuffix(text, ":") {
			body, n := collectBody(lines[i+1:])
			s.Body = body
			consumed = n
		}
		return s, consumed
	}
	finalize := func() {
		if cur == nil {
			return
		}
		if isOutline && len(examples) > 0 {
			base := cur.Steps
			for _, row := range examples {
				ns := &Scenario{Name: cur.Name, Steps: expandExamples(base, row)}
				feat.Scenarios = append(feat.Scenarios, *ns)
			}
		} else {
			feat.Scenarios = append(feat.Scenarios, *cur)
		}
	}
	for i < len(lines) {
		line := lines[i]
		switch {
		case featureRe.MatchString(line):
			feat.Name = featureRe.FindStringSubmatch(line)[1]
		case strings.HasPrefix(strings.TrimSpace(line), "Background:"):
			// Background steps apply to every scenario.
			i++
			for i < len(lines) {
				if stepRe.MatchString(lines[i]) {
					s, n := parseStep(lines[i])
					bg = append(bg, s)
					i += n + 1 // the step line itself + any consumed body lines
				} else {
					break
				}
			}
			continue
		case scenRe.MatchString(line):
			// Finalize the previous scenario (its steps are complete).
			finalize()
			cur = &Scenario{Name: scenRe.FindStringSubmatch(line)[1]}
			isOutline = strings.Contains(line, "Outline")
			examples = nil
			if len(bg) > 0 {
				cur.Steps = append(cur.Steps, bg...)
			}
		case exRe.MatchString(line):
			// Examples table: header + data rows.
			rows, n := collectTable(lines[i+1:])
			i += n + 1
			if len(rows) > 1 {
				header := rows[0]
				for _, data := range rows[1:] {
					row := map[string]string{}
					for j, h := range header {
						if j < len(data) {
							row[h] = data[j]
						}
					}
					examples = append(examples, row)
				}
			}
			continue
		case stepRe.MatchString(line):
			if cur == nil {
				break
			}
			s, consumed := parseStep(line)
			cur.Steps = append(cur.Steps, s)
			i += consumed
		}
		i++
	}
	finalize()
	return feat, nil
}

// collectTable reads consecutive '|' lines, returning a slice of cell slices.
func collectTable(lines []string) ([][]string, int) {
	var rows [][]string
	consumed := 0
	for i := 0; i < len(lines); i++ {
		line := strings.TrimSpace(lines[i])
		if !strings.HasPrefix(line, "|") {
			if strings.HasPrefix(line, "#") && consumed > 0 {
				consumed++ // skip comment lines inside a table
				continue
			}
			break
		}
		consumed++
		line = strings.Trim(line, "|")
		var cells []string
		for _, c := range strings.Split(line, "|") {
			cells = append(cells, strings.TrimSpace(c))
		}
		rows = append(rows, cells)
	}
	return rows, consumed
}

// collectBody reads a step body from the remaining lines. Returns the body
// and how many lines it consumed. Recognizes:
//   - triple-quoted blocks:  """ ... """
//   - tables:               consecutive lines starting with '|'
func collectBody(lines []string) (string, int) {
	var b strings.Builder
	consumed := 0
	if len(lines) == 0 {
		return "", 0
	}
	first := strings.TrimSpace(lines[0])
	if strings.HasPrefix(first, `"""`) {
		// Triple-quoted block. The delimiter is on its own line in the TCK.
		consumed = 1
		if first == `"""` {
			// Opening delimiter on its own line; read until the closing one.
			for i := 1; i < len(lines); i++ {
				consumed++
				if strings.TrimSpace(lines[i]) == `"""` {
					break
				}
				b.WriteString(strings.TrimRight(lines[i], "\r"))
				b.WriteByte('\n')
			}
		} else if strings.HasSuffix(first, `"""`) {
			// Content on the same line as the delimiters.
			b.WriteString(strings.TrimSuffix(strings.TrimPrefix(first, `"""`), `"""`))
		}
		return strings.TrimRight(b.String(), "\n"), consumed
	}
	if strings.HasPrefix(first, "|") {
		// Table: consume consecutive '|' lines.
		for i := 0; i < len(lines); i++ {
			if !strings.HasPrefix(strings.TrimSpace(lines[i]), "|") {
				break
			}
			b.WriteString(strings.TrimRight(lines[i], "\r"))
			b.WriteByte('\n')
			consumed++
		}
		return strings.TrimRight(b.String(), "\n"), consumed
	}
	// No recognized body.
	return "", 0
}

// FormatError is a helper for parse errors.
func FormatError(path string, err error) error {
	return fmt.Errorf("tck: %s: %w", path, err)
}
