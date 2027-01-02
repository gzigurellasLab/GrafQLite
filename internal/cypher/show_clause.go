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

// ExecutionCatalogParam is a parameter with an *ExecutionCatalog, for SHOW
// PROCEDURES and SHOW FUNCTIONS on a server with users.
const ExecutionCatalogParam = "__gql.executionCatalog"

// ExecutionCatalog tells who can execute the procedures and the functions that
// are not built in.
type ExecutionCatalog struct {
	// Executable tells if a user, or the current user for "", can execute it.
	Executable func(user, name string, function bool) bool
	// Roles returns the roles that can execute it and those that can do so with
	// elevated privileges. It is nil if the user must not see the roles.
	Roles func(name string, function bool) (execution, boosted []string)
}

// ShowTable returns the table of a SHOW command, with all its columns, that
// the user of a query can see.
type ShowTable func(command string, params Params) (*Result, error)

const terminateTransactions = "TERMINATE TRANSACTIONS"

// showSelectorParam has the value of the expression after SHOW SETTINGS,
// SHOW TRANSACTIONS and TERMINATE TRANSACTIONS, for each row of the query.
const showSelectorParam = "__gql_show_selector"

// showCommandTables has the tables that a SHOW command in the middle of a query
// can have, as procedures without a function. A CallClause with a command
// refers to them.
var showCommandTables = map[string]*Procedure{}

func init() {
	const status = "name STRING, type STRING, aliases LIST<STRING>, access STRING, databaseID STRING, serverID STRING, address STRING, role STRING, writer BOOLEAN, requestedStatus STRING, currentStatus STRING, statusMessage STRING, "
	const copies = "currentPrimariesCount INTEGER, currentSecondariesCount INTEGER, currentPropertyShardReplicas INTEGER, requestedPrimariesCount INTEGER, requestedSecondariesCount INTEGER, requestedPropertyShardReplicas INTEGER, creationTime ZONED DATETIME, lastStartTime ZONED DATETIME, lastStopTime ZONED DATETIME, store STRING, lastCommittedTxn INTEGER, replicationLag INTEGER, shardTxnLag INTEGER, constituents LIST<STRING>, graphShards LIST<STRING>, propertyShards LIST<STRING>, defaultLanguage STRING, options MAP"
	for name, columns := range map[string]string{
		"SHOW DATABASES":        status + "default BOOLEAN, home BOOLEAN, " + copies,
		"SHOW DEFAULT DATABASE": status + copies,
		"SHOW HOME DATABASE":    status + copies,
		"SHOW CURRENT USER":     "user STRING, roles LIST<STRING>, passwordChangeRequired BOOLEAN, suspended BOOLEAN, home STRING, tags LIST<STRING>",
		"SHOW INDEXES":          "id INTEGER, name STRING, state STRING, populationPercent FLOAT, type STRING, entityType STRING, labelsOrTypes LIST<STRING>, properties LIST<STRING>, indexProvider STRING, owningConstraint STRING, lastRead ZONED DATETIME, readCount INTEGER, trackedSince ZONED DATETIME, options MAP, failureMessage STRING, createStatement STRING",
		"SHOW CONSTRAINTS":      "id INTEGER, name STRING, type STRING, entityType STRING, labelsOrTypes LIST<STRING>, properties LIST<STRING>, enforcedLabel STRING, classification STRING, ownedIndex STRING, propertyType STRING, options MAP, createStatement STRING",
		"SHOW FUNCTIONS":        "name STRING, category STRING, description STRING, signature STRING, isBuiltIn BOOLEAN, argumentDescription LIST<MAP>, returnDescription STRING, aggregating BOOLEAN, rolesExecution LIST<STRING>, rolesBoostedExecution LIST<STRING>, isDeprecated BOOLEAN, deprecatedBy STRING",
		"SHOW PROCEDURES":       "name STRING, description STRING, mode STRING, worksOnSystem BOOLEAN, signature STRING, argumentDescription LIST<MAP>, returnDescription LIST<MAP>, admin BOOLEAN, rolesExecution LIST<STRING>, rolesBoostedExecution LIST<STRING>, isDeprecated BOOLEAN, deprecatedBy STRING, option MAP",
		"SHOW SETTINGS":         "name STRING, value STRING, isDynamic BOOLEAN, defaultValue STRING, description STRING, startupValue STRING, isExplicitlySet BOOLEAN, validValues STRING, isDeprecated BOOLEAN",
		"SHOW TRANSACTIONS":     "database STRING, transactionId STRING, currentQueryId STRING, outerTransactionId STRING, connectionId STRING, clientAddress STRING, username STRING, metaData MAP, currentQuery STRING, parameters MAP, planner STRING, runtime STRING, indexes LIST<MAP>, startTime STRING, currentQueryStartTime STRING, protocol STRING, requestUri STRING, status STRING, currentQueryStatus STRING, statusDetails STRING, resourceInformation MAP, activeLockCount INTEGER, currentQueryActiveLockCount INTEGER, elapsedTime DURATION, cpuTime DURATION, waitTime DURATION, idleTime DURATION, currentQueryElapsedTime DURATION, currentQueryCpuTime DURATION, currentQueryWaitTime DURATION, currentQueryIdleTime DURATION, currentQueryAllocatedBytes INTEGER, allocatedDirectBytes INTEGER, estimatedUsedHeapMemory INTEGER, pageHits INTEGER, pageFaults INTEGER, currentQueryPageHits INTEGER, currentQueryPageFaults INTEGER, initializationStackTrace STRING, currentQueryProgress MAP",
		terminateTransactions:   "transactionId STRING, username STRING, message STRING",
	} {
		table := &Procedure{Name: name, DisplayMode: "DBMS", BuiltIn: true, engineOwned: true,
			WorksOnSystem: name != "SHOW INDEXES" && name != "SHOW CONSTRAINTS"}
		for _, column := range strings.Split(columns, ", ") {
			column, columnType, _ := strings.Cut(column, " ")
			table.Outs = append(table.Outs, ProcOut{Name: column, Type: columnType})
		}
		if name == "SHOW SETTINGS" || strings.HasSuffix(name, " TRANSACTIONS") {
			table.Args = []ProcParam{{Name: "names", Type: "ANY", Optional: true}}
		}
		showCommandTables[name] = table
	}
}

// IsShowCommand reports whether the clause is a SHOW command in a query or
// TERMINATE TRANSACTIONS, and not a call of a procedure.
func (c CallClause) IsShowCommand() bool { return c.command != "" }

// ShowCommand returns the text of a SHOW command, without the names after it
// and without YIELD.
func (c CallClause) ShowCommand() string { return c.command }

// BelongsToShow reports whether the clause has what follows YIELD in a SHOW
// command, such as ORDER BY and WHERE.
func (c WithClause) BelongsToShow() bool { return c.yieldAt != 0 }

// parseShowClause parses a SHOW command among other clauses:
// SHOW … YIELD columns [ORDER BY …] [SKIP …] [LIMIT …] [WHERE …]. The second
// clause has what follows the columns. It is nil if nothing does.
func (p *parser) parseShowClause() (Clause, Clause, error) {
	if p.atKw("terminate") {
		return p.parseTerminate()
	}
	start := p.pos
	head, name, err := p.showDatabaseOrUser()
	if err != nil {
		return nil, nil, err
	}
	if name != "" {
		return p.parseShowColumns(CallClause{Proc: name, command: head, ArgsProvided: true, InQuery: true, at: p.sourceOffset(start)})
	}
	head, noun, ok := p.readShowHead()
	name = "SHOW " + noun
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
	return p.parseShowColumns(show)
}

// showDatabaseOrUser reads the start of SHOW DATABASES and SHOW CURRENT USER, up
// to YIELD. It returns its text and the name of its table, or no name and stays
// where it is.
func (p *parser) showDatabaseOrUser() (head, table string, err error) {
	start := p.pos
	if p.atWord("show") && p.peekN(1).text != "" && strings.EqualFold(p.peekN(1).text, "current") && strings.EqualFold(p.peekN(2).text, "user") {
		p.pos += 3
		return "SHOW CURRENT USER", "SHOW CURRENT USER", nil
	}
	command, ok, err := p.readShowDatabases(func(offset int) bool {
		kind := p.peekN(offset).kind
		return kind == tEOF || kind == tSemi || kind == tRBrace
	})
	if !ok || err != nil {
		p.pos = start
		return "", "", err
	}
	table = "SHOW DATABASES"
	if command.Scope != "" {
		table = "SHOW " + command.Scope + " DATABASE"
	}
	return p.src[p.toks[start].start:p.toks[p.pos-1].end], table, nil
}

// parseTerminate parses TERMINATE TRANSACTIONS … YIELD …, which has the form of
// a SHOW command and needs the transactions.
func (p *parser) parseTerminate() (Clause, Clause, error) {
	terminate := CallClause{Proc: terminateTransactions, command: terminateTransactions, ArgsProvided: true, InQuery: true, at: p.sourceOffset(p.pos)}
	p.pos++
	noun := p.peek().text
	if !p.atWord("transaction") && !p.atWord("transactions") {
		return nil, nil, p.wrongInput("'TRANSACTION'", "'TRANSACTIONS'")
	}
	p.pos++
	if p.atEOF() || p.at(tSemi) {
		return nil, nil, p.unexpected("a string or an expression")
	}
	transactions, err := p.parseShowSelector()
	if err != nil {
		return nil, nil, err
	}
	terminate.Args = []Expr{transactions}
	if p.atKw("where") {
		command := "TERMINATE " + strings.ToUpper(noun)
		return nil, nil, errorAt(p.sourceOffset(p.pos), "42N84", []any{command},
			"`WHERE` is not allowed by itself, please use `"+command+" ... YIELD ... WHERE ...` instead")
	}
	return p.parseShowColumns(terminate)
}

// parseShowColumns parses what follows a SHOW command: YIELD and the rest.
func (p *parser) parseShowColumns(show CallClause) (Clause, Clause, error) {
	if p.atKw("yield") {
		show.at = p.sourceOffset(p.pos)
		if err := p.parseYield(&show); err != nil {
			return nil, nil, err
		}
	} else if !p.atKw("where") {
		return show, nil, nil
	}
	if show.YieldStar { // Neo4j has it only in a SHOW command alone
		show.Yields, show.YieldStar = yieldColumns(show, showColumns(show.Proc, p.cypherVersion)), false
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

// defaultColumns returns the columns of a SHOW command without YIELD.
func (p *parser) defaultColumns(show CallClause) []YieldItem {
	noun := strings.TrimPrefix(show.Proc, "SHOW ")
	if strings.HasSuffix(noun, " DATABASE") {
		noun = "SCOPED DATABASE"
	}
	if columns := ShowDefaultColumns(noun, p.cypherVersion); len(columns) != 0 {
		return yieldColumns(show, columns)
	}
	return yieldColumns(show, showColumns(show.Proc, p.cypherVersion))
}

func yieldColumns(show CallClause, columns []string) []YieldItem {
	var items []YieldItem
	for _, column := range columns {
		items = append(items, YieldItem{Col: column, at: show.at, variableAt: show.at})
	}
	return items
}

// isLoneShow reports whether the clauses are one SHOW command, with its own
// ORDER BY and others, and RETURN or not.
func isLoneShow(clauses []Clause) bool {
	clauses = withoutUse(clauses)
	if len(clauses) == 0 {
		return false
	}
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

func withoutUse(clauses []Clause) []Clause {
	if len(clauses) != 0 && onlyUse(clauses[:1]) {
		return clauses[1:]
	}
	return clauses
}

func isLoneTerminate(clauses []Clause) bool {
	return isLoneShow(clauses) && withoutUse(clauses)[0].(CallClause).Proc == terminateTransactions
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
	clauses := withoutUse(parsed.Clauses)
	if len(clauses) == 0 {
		return false
	}
	show, ok := clauses[0].(CallClause)
	return ok && show.IsShowCommand()
}

// startsWithShowRE saves the parsing of most queries. It lets some others pass.
// After PROFILE, one SHOW command alone is a clause too.
var startsWithShowRE = regexp.MustCompile(`(?is)^(?:\s|/|CYPHER\b|EXPLAIN\b|PROFILE\b|USE\b|SHOW\b).*\bSHOW\b.*\bYIELD\b|\bPROFILE\b.*\bSHOW\b`)

// setShownColumns gives RETURN * the columns of the SHOW commands just before
// it. They come after the others, in the order of YIELD.
func setShownColumns(clauses []Clause) {
	if !returnsStar(clauses) {
		return
	}
	last := len(clauses) - 1
	var shown []string
	for i := last - 1; i >= 0; i-- {
		if page, ok := clauses[i].(WithClause); ok && page.BelongsToShow() {
			continue
		}
		show, ok := clauses[i].(CallClause)
		if !ok || !show.IsShowCommand() {
			break
		}
		shown = append(columnsAfter(nil, show), shown...)
	}
	returned := clauses[last].(ReturnClause)
	returned.shown = shown
	clauses[last] = returned
}

// completeLoneShow gives a SHOW command that is a whole subquery, or
// TERMINATE TRANSACTIONS that is a whole query, what it can leave out there:
// the columns, and RETURN. The start of each clause is in starts.
func (p *parser) completeLoneShow(clauses []Clause, starts []int) ([]Clause, []int) {
	if !isLoneShow(clauses) {
		return clauses, starts
	}
	first := len(clauses) - len(withoutUse(clauses))
	show := clauses[first].(CallClause)
	_, returns := clauses[len(clauses)-1].(ReturnClause)
	if len(show.Yields) == 0 {
		show.Yields = p.defaultColumns(show)
		clauses[first] = show
	}
	if !returns {
		clauses = append(clauses, ReturnClause{Projection{Star: true, at: show.at}})
		starts = append(starts, starts[0])
	}
	return clauses, starts
}

// parseShowSelector parses the names after SHOW SETTINGS, SHOW TRANSACTIONS and
// TERMINATE TRANSACTIONS: an expression, or texts with a comma between them.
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
			return unknownShowColumn(item.at, item.Col, columns)
		}
	}
	return nil
}

func unknownShowColumn(at sourceOffset, name string, columns []string) error {
	sorted := slices.Sorted(slices.Values(columns))
	return errorAt(at, "22N04", []any{name, "column name", strings.Replace(listOfColumns(sorted, "'"), " and ", " or ", 1)},
		"Trying to YIELD non-existing column: `"+name+"`")
}

func unnamedColumns(show CallClause) error {
	return &placedError{
		place: place{offset: int(show.at) - 1}, status: "22N93",
		message: "When combining `" + show.Proc + "` with other show and/or terminate commands, `YIELD` is mandatory.",
	}
}

var showColumnsOfCypher25 = []string{
	"enforcedLabel", "classification", "currentQueryProgress",
	"currentPropertyShardReplicas", "requestedPropertyShardReplicas", "shardTxnLag", "graphShards", "propertyShards", "defaultLanguage",
}

func showColumns(name, version string) []string {
	var columns []string
	for _, column := range showCommandTables[name].Outs {
		if version != "25" && slices.Contains(showColumnsOfCypher25, column.Name) {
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
