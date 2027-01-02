package cypher

import (
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
)

// The versions of Neo4j whose behaviour the two versions of Cypher have here.
const (
	OldestVersion = "5.26.31"
	NewestVersion = "2026.11.0"
)

// ServerPlan returns a plan or a profile in the form in which a server of Neo4j
// gives it to its clients: the name of the database follows each operator, and
// the first one has a table of all in its arguments.
func ServerPlan(plan map[string]any, database string) map[string]any {
	shown := copyPlan(plan, "@"+database)
	NumberOperators(shown)
	arguments := shown["args"].(map[string]any)
	version := OldestVersion
	if arguments["version"] == "25" {
		version = NewestVersion
	}
	arguments["planner-version"], arguments["runtime-version"] = version, version
	arguments["string-representation"] = planTable(shown)
	return shown
}

func copyPlan(operator map[string]any, suffix string) map[string]any {
	copied := maps.Clone(operator)
	arguments, _ := operator["args"].(map[string]any)
	copied["args"] = maps.Clone(arguments)
	if arguments == nil {
		copied["args"] = map[string]any{}
	}
	if name, _ := operator["operatorType"].(string); !strings.Contains(name, "@") {
		copied["operatorType"] = name + suffix
	}
	if identifiers, ok := operator["identifiers"].([]any); ok {
		quoted := make([]any, len(identifiers))
		for i, identifier := range identifiers {
			quoted[i] = neo4jQuoteIdentifier(fmt.Sprint(identifier))
		}
		copied["identifiers"] = quoted
	}
	children, _ := operator["children"].([]any)
	copies := make([]any, 0, len(children))
	for _, child := range children {
		if child, ok := child.(map[string]any); ok {
			copies = append(copies, copyPlan(child, suffix))
		}
	}
	copied["children"] = copies
	if len(copies) == 1 && keepsOrder[fmt.Sprint(operator["operatorType"])] && arguments["Order"] == nil {
		if order := copies[0].(map[string]any)["args"].(map[string]any)["Order"]; order != nil {
			copied["args"].(map[string]any)["Order"] = order
		}
	}
	return copied
}

// keepsOrder has the operators whose rows have the order of their input.
var keepsOrder = map[string]bool{"ProduceResults": true, "Limit": true, "Skip": true, "Filter": true, "CacheProperties": true}

// planColumn is a column of the table.
type planColumn struct {
	title string
	value func(arguments map[string]any) string
	right bool // numbers are at the right side
	// shared is for a value of several operators, which the table has once.
	shared bool
}

var planColumns = []planColumn{
	{title: "Id", value: planNumber("Id"), right: true},
	{title: "Details", value: shownDetails},
	{title: "Estimated Rows", value: planNumber("EstimatedRows"), right: true},
	{title: "Rows", value: planNumber("Rows"), right: true},
	{title: "DB Hits", value: planNumber("DbHits"), right: true},
	{title: "Page Cache Hits/Misses", value: planPageCache, right: true},
	{title: "Ordered by", value: planDetail("Order"), shared: true},
}

func planDetail(name string) func(map[string]any) string {
	return func(arguments map[string]any) string {
		text, _ := arguments[name].(string)
		return text
	}
}

func shownDetails(arguments map[string]any) string {
	return strings.ReplaceAll(planDetail("Details")(arguments), "\n", " ")
}

func planNumber(name string) func(map[string]any) string {
	return func(arguments map[string]any) string {
		switch number := arguments[name].(type) {
		case int64:
			return fmt.Sprint(number)
		case float64:
			return fmt.Sprintf("%.0f", math.Round(number))
		}
		return ""
	}
}

func planPageCache(arguments map[string]any) string {
	if arguments["PageCacheHits"] == nil {
		return ""
	}
	return fmt.Sprintf("%v/%v", arguments["PageCacheHits"], arguments["PageCacheMisses"])
}

// planRow is an operator in the table. The lines at its left side are in tree,
// and between is what the line below has there.
type planRow struct {
	tree, between string
	arguments     map[string]any
}

func planTable(plan map[string]any) string {
	var rows []planRow
	var add func(operator map[string]any, indent string)
	add = func(operator map[string]any, indent string) {
		name, _ := operator["operatorType"].(string)
		name, _, _ = strings.Cut(name, "@")
		children := operator["children"].([]any)
		arguments := operator["args"].(map[string]any)
		row := planRow{tree: indent + "+" + name, between: indent, arguments: arguments}
		if len(children) != 0 {
			row.between += "|" + strings.Repeat("\\", min(len(children)-1, 1))
		}
		rows = append(rows, row)
		// The operators of the right side come first, as with their numbers.
		for index, child := range slices.Backward(children) {
			inner := indent
			if index > 0 {
				inner += "| "
			}
			add(child.(map[string]any), inner)
			if index > 0 {
				rows[len(rows)-1].between = indent + "|"
			}
		}
	}
	add(plan, "")

	columns := []planColumn{{title: "Operator"}}
	for _, column := range planColumns {
		if slices.ContainsFunc(rows, func(row planRow) bool { return column.value(row.arguments) != "" }) {
			columns = append(columns, column)
		}
	}
	arguments := plan["args"].(map[string]any)
	var text strings.Builder
	fmt.Fprintf(&text, "Cypher %v\n\nPlanner %v\n\nRuntime %v\n\nRuntime version %v\n\n", arguments["version"], arguments["planner"], arguments["runtime"], arguments["runtime-version"])
	writePlanTable(&text, columns, rows)
	accesses, known := int64(0), false
	for _, row := range rows {
		if hits, ok := row.arguments["DbHits"].(int64); ok {
			accesses, known = accesses+hits, true
		}
	}
	if known {
		fmt.Fprintf(&text, "\nTotal database accesses: %d\n", accesses)
	} else {
		text.WriteString("\nTotal database accesses: ?\n")
	}
	return text.String()
}

func writePlanTable(text *strings.Builder, columns []planColumn, rows []planRow) {
	cells := make([][][]string, len(rows)) // the lines of each cell
	widths := make([]int, len(columns))
	for i, column := range columns {
		widths[i] = max(len(column.title), 2)
	}
	for i, row := range rows {
		cells[i] = make([][]string, len(columns))
		for j, column := range columns {
			value := row.tree
			if column.value != nil {
				value = column.value(row.arguments)
			}
			if column.shared && i+1 < len(rows) && value != "" && value == column.value(rows[i+1].arguments) {
				value = ""
			}
			cells[i][j] = []string{value}
			if column.title == "Details" {
				cells[i][j] = wrapPlanDetails(value)
			}
			for _, line := range cells[i][j] {
				widths[j] = max(widths[j], len([]rune(line)))
			}
		}
	}
	rule := func(between string, open func(column int) bool) {
		ruled := false
		corner := func(ruled bool) string {
			if ruled {
				return "+"
			}
			return "|"
		}
		for j, width := range widths {
			cell := strings.Repeat("-", width+2)
			if j == 0 && between != "" {
				cell = fmt.Sprintf(" %-*s ", width, between)
			} else if open(j) {
				cell = strings.Repeat(" ", width+2)
			}
			ruledBefore := ruled
			ruled = cell[0] == '-'
			text.WriteString(corner(ruled || ruledBefore) + cell)
		}
		text.WriteString(corner(ruled) + "\n")
	}
	closed := func(int) bool { return false }
	line := func(values []string, aligned bool) {
		for j, value := range values {
			if aligned && columns[j].right {
				fmt.Fprintf(text, "| %*s ", widths[j], value)
			} else {
				fmt.Fprintf(text, "| %-*s ", widths[j], value)
			}
		}
		text.WriteString("|\n")
	}
	titles := make([]string, len(columns))
	for j, column := range columns {
		titles[j] = column.title
	}
	rule("", closed)
	line(titles, false)
	rule("", closed)
	for i, row := range rows {
		height := 1
		for _, cell := range cells[i] {
			height = max(height, len(cell))
		}
		for k := range height {
			values := make([]string, len(columns))
			for j, cell := range cells[i] {
				if k < len(cell) {
					values[j] = cell[k]
				}
			}
			if k > 0 {
				values[0] = strings.TrimSuffix(row.between, "\\")
			}
			line(values, true)
		}
		if i+1 == len(rows) {
			rule("", closed)
			break
		}
		rule(row.between, func(j int) bool {
			if !columns[j].shared {
				return false
			}
			value := columns[j].value(row.arguments)
			return value != "" && value == columns[j].value(rows[i+1].arguments)
		})
	}
}

// wrapPlanDetails breaks a long text into lines, after commas where possible.
func wrapPlanDetails(text string) []string {
	const limit = 100
	var lines []string
	left := []rune(text)
	for len(left) > limit {
		end := limit
		for i := limit; i > limit/2; i-- {
			if left[i-1] == ',' && left[i] == ' ' {
				end = i
				break
			}
		}
		lines = append(lines, string(left[:end]))
		left = []rune(strings.TrimPrefix(string(left[end:]), " "))
	}
	return append(lines, string(left))
}
