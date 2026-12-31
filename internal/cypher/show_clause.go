package cypher

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
)

// ShowTableParam is a parameter with a ShowTable function. A query without it
// cannot use a SHOW command as one of its clauses.
const ShowTableParam = "__gql.showTable"

// ShowTable returns the table of a SHOW command, with all its columns, that
// the user of a query can see.
type ShowTable func(command string, params Params) (*Result, error)

// showSelectorParam has the value of the expression after SHOW SETTINGS and
// SHOW TRANSACTIONS, for each row of the query.
const showSelectorParam = "__gql_show_selector"

// showCommandTables has the tables that a SHOW command in the middle of a query
// can have, as procedures without a function. A CallClause with a command
// refers to them.
var showCommandTables = map[string]*Procedure{}

func init() {
	for name, columns := range map[string]string{
		"SHOW INDEXES":      "id INTEGER, name STRING, state STRING, populationPercent FLOAT, type STRING, entityType STRING, labelsOrTypes LIST<STRING>, properties LIST<STRING>, indexProvider STRING, owningConstraint STRING, lastRead ZONED DATETIME, readCount INTEGER, trackedSince ZONED DATETIME, options MAP, failureMessage STRING, createStatement STRING",
		"SHOW CONSTRAINTS":  "id INTEGER, name STRING, type STRING, entityType STRING, labelsOrTypes LIST<STRING>, properties LIST<STRING>, enforcedLabel STRING, classification STRING, ownedIndex STRING, propertyType STRING, options MAP, createStatement STRING",
		"SHOW FUNCTIONS":    "name STRING, category STRING, description STRING, signature STRING, isBuiltIn BOOLEAN, argumentDescription LIST<MAP>, returnDescription STRING, aggregating BOOLEAN, rolesExecution LIST<STRING>, rolesBoostedExecution LIST<STRING>, isDeprecated BOOLEAN, deprecatedBy STRING",
		"SHOW PROCEDURES":   "name STRING, description STRING, mode STRING, worksOnSystem BOOLEAN, signature STRING, argumentDescription LIST<MAP>, returnDescription LIST<MAP>, admin BOOLEAN, rolesExecution LIST<STRING>, rolesBoostedExecution LIST<STRING>, isDeprecated BOOLEAN, deprecatedBy STRING, option MAP",
		"SHOW SETTINGS":     "name STRING, value STRING, isDynamic BOOLEAN, defaultValue STRING, description STRING, startupValue STRING, isExplicitlySet BOOLEAN, validValues STRING, isDeprecated BOOLEAN",
		"SHOW TRANSACTIONS": "database STRING, transactionId STRING, currentQueryId STRING, outerTransactionId STRING, connectionId STRING, clientAddress STRING, username STRING, metaData MAP, currentQuery STRING, parameters MAP, planner STRING, runtime STRING, indexes LIST<MAP>, startTime STRING, currentQueryStartTime STRING, protocol STRING, requestUri STRING, status STRING, currentQueryStatus STRING, statusDetails STRING, resourceInformation MAP, activeLockCount INTEGER, currentQueryActiveLockCount INTEGER, elapsedTime DURATION, cpuTime DURATION, waitTime DURATION, idleTime DURATION, currentQueryElapsedTime DURATION, currentQueryCpuTime DURATION, currentQueryWaitTime DURATION, currentQueryIdleTime DURATION, currentQueryAllocatedBytes INTEGER, allocatedDirectBytes INTEGER, estimatedUsedHeapMemory INTEGER, pageHits INTEGER, pageFaults INTEGER, currentQueryPageHits INTEGER, currentQueryPageFaults INTEGER, initializationStackTrace STRING, currentQueryProgress MAP",
	} {
		table := &Procedure{Name: name, DisplayMode: "DBMS", BuiltIn: true, engineOwned: true, WorksOnSystem: true}
		for _, column := range strings.Split(columns, ", ") {
			column, columnType, _ := strings.Cut(column, " ")
			table.Outs = append(table.Outs, ProcOut{Name: column, Type: columnType})
		}
		if name == "SHOW SETTINGS" || name == "SHOW TRANSACTIONS" {
			table.Args = []ProcParam{{Name: "names", Type: "ANY", Optional: true}}
		}
		showCommandTables[name] = table
	}
}

// IsShowCommand reports whether the clause is a SHOW command in a query, and
// not a call of a procedure.
func (c CallClause) IsShowCommand() bool { return c.command != "" }

// ShowCommand returns the text of a SHOW command, without the names after it
// and without YIELD.
func (c CallClause) ShowCommand() string { return c.command }

// parseShowClause parses a SHOW command among other clauses:
// SHOW … YIELD columns [ORDER BY …] [SKIP …] [LIMIT …] [WHERE …]. The second
// clause has what follows the columns. It is nil if nothing does.
func (p *parser) parseShowClause() (Clause, Clause, error) {
	start := p.pos
	head, noun, ok := p.readShowHead()
	name := "SHOW " + noun
	if _, combines := showCommandTables[name]; !ok || !combines {
		p.pos = start
		clause, err := p.skipAdmin()
		return clause, nil, err
	}
	if (noun == "FUNCTIONS" || noun == "PROCEDURES") && p.atWord("executable") {
		p.pos++
		head += " EXECUTABLE"
		if p.atWord("by") {
			p.pos++
			user := p.peek()
			if _, err := p.expectName("an identifier"); err != nil {
				return nil, nil, err
			}
			if strings.EqualFold(user.text, "current") && !user.quoted && p.atWord("user") {
				p.pos++
				head += " BY CURRENT USER"
			} else {
				head += " BY " + p.src[user.start:user.end]
			}
		}
	}
	show := CallClause{Proc: name, command: head, ArgsProvided: true, InQuery: true, at: p.sourceOffset(start)}
	if len(showCommandTables[name].Args) != 0 && !p.atKw("yield") && !p.atKw("where") && !p.atEOF() {
		selector, err := p.parseShowSelector()
		if err != nil {
			return nil, nil, err
		}
		show.Args = []Expr{selector}
	}
	if p.atKw("yield") {
		show.at = p.sourceOffset(p.pos)
		if err := p.parseYield(&show); err != nil {
			return nil, nil, err
		}
	} else if !p.atKw("where") {
		return show, nil, nil
	}
	if show.YieldStar { // Neo4j has it only in a SHOW command alone
		show.Yields, show.YieldStar = p.allColumns(show), false
	}
	var items []YieldItem // a column can be named twice
	for _, item := range show.Yields {
		if !slices.ContainsFunc(items, func(other YieldItem) bool { return other.Col == item.Col && other.Alias == item.Alias }) {
			items = append(items, item)
		}
	}
	show.Yields = items
	if !p.atKw("order") && !p.atKw("skip") && !p.atKw("offset") && !p.atKw("limit") && !p.atKw("where") {
		return show, nil, nil
	}
	page := Projection{Star: true}
	if !p.atKw("where") {
		var err error
		if page, err = p.parseStandaloneOrderPage(); err != nil {
			return nil, nil, err
		}
	}
	if p.atKw("where") {
		p.pos++
		var err error
		if page.Where, err = p.parseExpr(); err != nil {
			return nil, nil, err
		}
	}
	return show, WithClause{Projection: page, yieldAt: show.at}, nil
}

func (p *parser) allColumns(show CallClause) []YieldItem {
	var items []YieldItem
	for _, column := range showColumns(show.Proc, p.cypherVersion) {
		items = append(items, YieldItem{Col: column, at: show.at, variableAt: show.at})
	}
	return items
}

// isLoneShow reports whether the clauses are one SHOW command, with its own
// ORDER BY and others, and RETURN or not.
func isLoneShow(clauses []Clause) bool {
	show, ok := clauses[0].(CallClause)
	if !ok || !show.IsShowCommand() {
		return false
	}
	rest := clauses[1:]
	if len(rest) != 0 {
		if page, ok := rest[0].(WithClause); ok && page.yieldAt != 0 {
			rest = rest[1:]
		}
	}
	if len(rest) != 0 {
		if _, ok := rest[0].(ReturnClause); ok {
			rest = rest[1:]
		}
	}
	return len(rest) == 0
}

// leadingShowCombines reports whether the SHOW command at the start of the
// query is one of several clauses or parts. A SHOW command alone is a command
// of the database, or of the server.
func (p *parser) leadingShowCombines() bool {
	if p.combinesShow {
		return true
	}
	ahead := newParser(p.src, p.toks)
	ahead.pos, ahead.cypherVersion, ahead.combinesShow = p.pos, p.cypherVersion, true
	query, err := ahead.parseQuery()
	return err == nil && len(query.Clauses) != 0 && (query.Union != nil || query.NextQuery != nil || !isLoneShow(query.Clauses)) &&
		(ahead.atEOF() || ahead.at(tSemi))
}

// IsCombinedShow reports whether a query starts with a SHOW command that is one
// of several clauses or parts. Such a query runs like any other one.
func IsCombinedShow(query string) bool {
	if !startsWithShowRE.MatchString(query) {
		return false
	}
	parsed, err := Parse(query)
	if err != nil {
		return false
	}
	for parsed.UnionLeft != nil {
		parsed = parsed.UnionLeft
	}
	clauses := parsed.Clauses
	if len(clauses) != 0 && onlyUse(clauses[:1]) {
		clauses = clauses[1:]
	}
	if len(clauses) == 0 {
		return false
	}
	show, ok := clauses[0].(CallClause)
	return ok && show.IsShowCommand()
}

// startsWithShowRE saves the parsing of most queries. It lets some others pass.
var startsWithShowRE = regexp.MustCompile(`(?is)^(?:\s|/|CYPHER\b|EXPLAIN\b|PROFILE\b|USE\b|SHOW\b).*\bSHOW\b.*\bYIELD\b|^SHOW\b.*\bYIELD\b`)

// completeLoneShow gives a SHOW command that is a whole subquery what it can
// leave out there: the columns, and RETURN. The start of each clause is in
// starts.
func (p *parser) completeLoneShow(clauses []Clause, starts []int) ([]Clause, []int) {
	if !isLoneShow(clauses) {
		return clauses, starts
	}
	show := clauses[0].(CallClause)
	_, returns := clauses[len(clauses)-1].(ReturnClause)
	if len(show.Yields) == 0 {
		show.Yields = p.allColumns(show)
		clauses[0] = show
	}
	if !returns {
		clauses = append(clauses, ReturnClause{Projection{Star: true, at: show.at}})
		starts = append(starts, starts[0])
	}
	return clauses, starts
}

// parseShowSelector parses the names after SHOW SETTINGS or SHOW TRANSACTIONS:
// an expression, or texts with a comma between them.
func (p *parser) parseShowSelector() (Expr, error) {
	if p.at(tString) && p.peekN(1).kind == tComma {
		var names []Expr
		for {
			name, err := p.expect(tString, "a string")
			if err != nil {
				return nil, err
			}
			names = append(names, LitExpr{Val: name.val})
			if !p.at(tComma) {
				return ListExpr{Elems: names}, nil
			}
			p.pos++
		}
	}
	return p.parseExpr()
}

// unfinishedShow is the error of a query that ends with the columns of a SHOW
// command.
func unfinishedShow(clauses []Clause, yieldAt sourceOffset) error {
	for _, clause := range clauses {
		show, ok := clause.(CallClause)
		page, isPage := clause.(WithClause)
		if ok && show.IsShowCommand() || isPage && page.yieldAt != 0 {
			continue
		}
		return errorAt(yieldAt, "42N71", nil, "Query cannot conclude with YIELD (must be a RETURN clause, a FINISH clause, an update clause, a unit subquery call, or a procedure call with no YIELD).")
	}
	return &placedError{
		place: place{offset: int(yieldAt) - 1}, status: "22N92",
		message: "When combining show and/or terminate commands, `RETURN` isn't optional.",
	}
}

// checkShowClause rejects a SHOW command among other clauses that does not name
// its columns, or that names one that the table does not have.
func checkShowClause(show CallClause, version string) error {
	if len(show.Yields) == 0 {
		return unnamedColumns(show)
	}
	columns := showColumns(show.Proc, version)
	for _, item := range show.Yields {
		if !slices.Contains(columns, item.Col) {
			sorted := slices.Sorted(slices.Values(columns))
			return errorAt(item.at, "22N04", []any{item.Col, "column name", strings.Replace(listOfColumns(sorted, "'"), " and ", " or ", 1)},
				"Trying to YIELD non-existing column: `"+item.Col+"`")
		}
	}
	return nil
}

func unnamedColumns(show CallClause) error {
	return &placedError{
		place: place{offset: int(show.at) - 1}, status: "22N93",
		message: "When combining `" + show.Proc + "` with other show and/or terminate commands, `YIELD` is mandatory.",
	}
}

func showColumns(name, version string) []string {
	var columns []string
	for _, column := range showCommandTables[name].Outs {
		if version != "25" && slices.Contains([]string{"enforcedLabel", "classification", "currentQueryProgress"}, column.Name) {
			continue
		}
		columns = append(columns, column.Name)
	}
	return columns
}

// showRows runs a SHOW command among other clauses. The selector is the value
// of the expression after the command.
func showRows(show CallClause, selector []any, params Params, version string) ([]row, error) {
	source, ok := params[ShowTableParam].(ShowTable)
	if !ok {
		return nil, fmt.Errorf("cypher: %s is not supported here", show.Proc)
	}
	command := show.command
	params = maps.Clone(params)
	params[CypherVersionParam] = version
	if len(selector) != 0 {
		command += " $" + showSelectorParam
		params[showSelectorParam] = selector[0]
	}
	table, err := source(command, params)
	if err != nil {
		return nil, err
	}
	rows := make([]row, len(table.Rows))
	for i, values := range table.Rows {
		if len(table.RawRows) == len(table.Rows) {
			values = table.RawRows[i]
		}
		rows[i] = row{}
		for column, name := range table.Columns {
			if column < len(values) {
				rows[i][name] = values[column]
			}
		}
	}
	return rows, nil
}
