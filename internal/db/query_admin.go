package db

import (
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

var showConstraintHeadRE = regexp.MustCompile(`(?is)^\s*SHOW\s+(?:(ALL|NODE(?:\s+PROPERTY)?\s+UNIQUE(?:NESS)?|REL(?:ATIONSHIP)?\s+(?:PROPERTY\s+)?UNIQUE(?:NESS)?|(?:PROPERTY\s+)?UNIQUE(?:NESS)?|NODE(?:\s+PROPERTY)?\s+EXIST(?:ENCE)?|REL(?:ATIONSHIP)?(?:\s+PROPERTY)?\s+EXIST(?:ENCE)?|(?:PROPERTY\s+)?EXIST(?:ENCE)?|NODE\s+PROPERTY\s+TYPE|REL(?:ATIONSHIP)?\s+PROPERTY\s+TYPE|PROPERTY\s+TYPE|NODE\s+KEY|REL(?:ATIONSHIP)?\s+KEY|KEY)\s+)?CONSTRAINTS?\b(.*)$`)
var invalidShowConstraintFilterRE = regexp.MustCompile(`(?is)^\s*SHOW\s+.+\s+CONSTRAINTS?\b`)
var showUnionYieldRE = regexp.MustCompile(`(?is)\bYIELD\b`)
var showUnionYieldStarRE = regexp.MustCompile(`(?is)\bYIELD\s+\*`)
var quotedTransactionIDListRE = regexp.MustCompile(`(?is)^\s*(?:'(?:''|[^'])*'|"(?:""|[^"])*")(?:\s*,\s*(?:'(?:''|[^'])*'|"(?:""|[^"])*"))*\s*$`)

// showCommandText removes the comments of a command, and the version before a
// SHOW command, which goes to the parameters.
func showCommandText(src string, p cypher.Params) (string, cypher.Params) {
	if stripped, err := cypher.StripComments(src); err == nil {
		src = stripped
	}
	// Administration table sources are dispatched before Cypher's executor, so
	// capture a per-query language prefix here as well. Neo4j exposes
	// currentQueryProgress only under Cypher 25; managed databases may supply
	// their default version through params when no explicit prefix is present.
	fields := strings.Fields(strings.TrimSpace(src))
	versionless := stripQueryExecutionPrefix(src)
	if len(fields) >= 2 && strings.EqualFold(fields[0], "CYPHER") && strings.HasPrefix(strings.ToUpper(strings.TrimSpace(versionless)), "SHOW ") {
		version := fields[1]
		versionParams := make(cypher.Params, len(p)+1)
		for key, value := range p {
			versionParams[key] = value
		}
		versionParams[cypher.CypherVersionParam] = version
		p = versionParams
		src = versionless
	}
	return src, p
}

// queryAdministration handles the SHOW table sources and their projections.
// These commands are intentionally kept outside the Cypher execution path.
func (d *DB) queryAdministration(src string, p cypher.Params) (*cypher.Result, bool, error) {
	src, p = showCommandText(src, p)
	if parts, unionAll, found := splitShowUnion(src); found {
		result, handled, err := d.queryShowUnion(parts, unionAll, p)
		if handled || err != nil {
			return result, handled, err
		}
	}
	// Every statement passes through here, while everything below only matches
	// SHOW. Decline the rest now: the table sources below are built eagerly, and
	// the function and procedure catalogs cost milliseconds per statement.
	if head := strings.Fields(src); len(head) == 0 || !strings.EqualFold(head[0], "SHOW") {
		return nil, false, nil
	}
	version, _ := p[cypher.CypherVersionParam].(string)
	src = cypher.CanonicalShowCommand(src, version)
	if match := showConstraintHeadRE.FindStringSubmatch(src); match != nil {
		kind := strings.ToUpper(strings.Join(strings.Fields(match[1]), " "))
		return d.showTable(filterShowConstraints(d.showConstraints(version), kind), "CONSTRAINTS", match[2], p)
	}
	if invalidShowConstraintFilterRE.MatchString(src) {
		return nil, true, fmt.Errorf("cypher: invalid SHOW CONSTRAINTS type filter")
	}
	if match := showIndexesRE.FindStringSubmatch(src); match != nil {
		indexes := d.showIndexes()
		if match[1] != "" {
			indexes = d.showIndexesByType(strings.ToUpper(match[1]))
		}
		if version == "25" {
			indexes = withoutProviderInOptions(indexes)
		}
		return d.showTable(indexes, "INDEXES", match[2], p)
	}
	if result, ok, err := showCatalog(src, p, d.queryParamsWithInitialVariables); ok || err != nil {
		return result, ok, err
	}
	if command, ok, err := cypher.ParseShowDatabases(src); ok || err != nil {
		if err != nil {
			return nil, true, err
		}
		statuses, err := SelectDatabases([]DatabaseStatus{d.Status()}, command, p)
		if err != nil {
			return nil, true, err
		}
		tail := ""
		if command.Yield != "" {
			tail = "YIELD " + command.Yield
		}
		return d.showTable(DatabaseTable(statuses, command, version), command.Noun(), tail, p)
	}
	if result, handled, err := d.queryShowTransactionsSelector(src, p); handled || err != nil {
		return result, handled, err
	}
	if match := showTransactionsRE.FindStringSubmatch(src); match != nil {
		transactions := d.showTransactions(p)
		return d.showTable(transactions, "TRANSACTIONS", match[1], p)
	}
	return nil, false, nil
}

var (
	showIndexesRE      = regexp.MustCompile(`(?is)^SHOW\s+(?:(FULLTEXT|LOOKUP|POINT|RANGE|TEXT|VECTOR)\s+)?INDEXES\b(.*)$`)
	showFunctionsRE    = regexp.MustCompile(`(?is)^SHOW\s+(?:(BUILT\s+IN|USER\s+DEFINED)\s+)?FUNCTIONS\b(?:\s+EXECUTABLE\b(?:\s+BY\s+CURRENT\s+USER\b)?)?(.*)$`)
	showProceduresRE   = regexp.MustCompile(`(?is)^SHOW\s+(?:(BUILT\s+IN|USER\s+DEFINED)\s+)?PROCEDURES\b(?:\s+EXECUTABLE\b(?:\s+BY\s+CURRENT\s+USER\b)?)?(.*)$`)
	showTransactionsRE = regexp.MustCompile(`(?is)^SHOW\s+TRANSACTIONS\b(.*)$`)
)

// showTable returns the default columns of the table with this name, or all
// columns when it has no name, or runs the query that begins with YIELD in the tail.
// ShowCatalog runs SHOW FUNCTIONS and SHOW PROCEDURES, which need no database.
func ShowCatalog(src string, p cypher.Params) (*cypher.Result, bool, error) {
	src, p = showCommandText(src, p)
	return showCatalog(cypher.CanonicalShowCommand(src, ""), p, nil)
}

func showCatalog(src string, p cypher.Params, execute showExecutor) (*cypher.Result, bool, error) {
	if match := showFunctionsRE.FindStringSubmatch(src); match != nil {
		functions := showFunctions(p)
		switch strings.ToUpper(strings.Join(strings.Fields(match[1]), " ")) {
		case "BUILT IN":
			functions = filterBuiltInFunctions(functions)
		case "USER DEFINED":
			functions = filterUserDefinedFunctions(functions)
		}
		return showTable(functions, "FUNCTIONS", match[2], p, execute)
	}
	if match := showProceduresRE.FindStringSubmatch(src); match != nil {
		version, _ := p[cypher.CypherVersionParam].(string)
		kind := "ALL"
		if match[1] != "" {
			kind = strings.ToUpper(strings.Join(strings.Fields(match[1]), " "))
		}
		return showTable(filterProcedureKind(showProcedures(version), kind), "PROCEDURES", match[2], p, execute)
	}
	return nil, false, nil
}

func (d *DB) showTable(table *cypher.Result, noun, tail string, params cypher.Params) (*cypher.Result, bool, error) {
	return showTable(table, noun, tail, params, d.queryParamsWithInitialVariables)
}

func showTable(table *cypher.Result, noun, tail string, params cypher.Params, execute showExecutor) (*cypher.Result, bool, error) {
	tail = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(tail), ";"))
	if tail == "" {
		version, _ := params[cypher.CypherVersionParam].(string)
		defaults := cypher.ShowDefaultColumns(noun, version)
		if defaults == nil {
			return table, true, nil
		}
		tail = "YIELD " + strings.Join(defaults, ", ")
	}
	word := strings.Fields(tail)[0]
	if !strings.EqualFold(word, "YIELD") {
		return nil, true, fmt.Errorf("cypher: SHOW expects YIELD or WHERE after the command, not %q", word)
	}
	result, err := showYield(tail[len(word):], table, execute, "", params)
	return result, true, err
}

// DefaultShowView returns the columns that a SHOW command has without YIELD.
func DefaultShowView(table *cypher.Result, noun string) *cypher.Result {
	result := &cypher.Result{Columns: cypher.ShowDefaultColumns(noun, "")}
	for _, row := range table.Rows {
		values := make([]any, len(result.Columns))
		for i, column := range result.Columns {
			if at := slices.Index(table.Columns, column); at >= 0 && at < len(row) {
				values[i] = row[at]
			}
		}
		result.Rows = append(result.Rows, values)
		result.RawRows = append(result.RawRows, values)
	}
	return result
}

func (d *DB) queryShowTransactionsSelector(query string, params cypher.Params) (*cypher.Result, bool, error) {
	ids, suffix, selected, err := ResolveShowTransactionSelector(query, params)
	if err != nil || !selected {
		return nil, selected, err
	}
	filtered := make(cypher.Params, len(params)+2)
	for key, value := range params {
		filtered[key] = value
	}
	filtered["__gql.transactionIDs"] = ids
	filtered["__gql.transactionIDsSpecified"] = true
	base := d.showTransactions(filtered)
	if suffix == "" {
		return DefaultShowView(base, "TRANSACTIONS"), true, nil
	}
	result, handled, err := ShowAdminPipelineWithExecutor("SHOW TRANSACTIONS "+suffix, "SHOW TRANSACTIONS YIELD ", base, d.queryParamsWithInitialVariables, params)
	return result, handled, err
}

// ResolveShowTransactionSelector evaluates the optional transaction-ID
// expression in a SHOW TRANSACTIONS command. It is exported for the Bolt
// authorization adapter, which must apply ID selection before filtering rows
// and projecting only fields the caller is allowed to see.
func ResolveShowTransactionSelector(query string, params cypher.Params) (ids []string, suffix string, selected bool, err error) {
	trimmed := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(query), ";"))
	if !strings.HasPrefix(strings.ToUpper(trimmed), "SHOW TRANSACTION") {
		return nil, "", false, nil
	}
	headEnd := len("SHOW TRANSACTION")
	if len(trimmed) > headEnd && (trimmed[headEnd] == 'S' || trimmed[headEnd] == 's') {
		headEnd++
	}
	if headEnd < len(trimmed) && isAdminWordByte(trimmed[headEnd]) {
		return nil, "", false, nil
	}
	rest := strings.TrimSpace(trimmed[headEnd:])
	if rest == "" {
		return nil, "", false, nil
	}
	cut := len(rest)
	for _, keyword := range []string{"YIELD", "WHERE", "RETURN", "ORDER", "SKIP", "LIMIT"} {
		if offset := adminTopLevelWordOffset(rest, keyword); offset >= 0 && offset < cut {
			cut = offset
		}
	}
	spec := strings.TrimSpace(rest[:cut])
	suffix = strings.TrimSpace(rest[cut:])
	if spec == "" {
		return nil, suffix, false, nil
	}
	selectorExpression := spec
	if strings.Contains(spec, ",") && quotedTransactionIDListRE.MatchString(spec) {
		// Neo4j also accepts the legacy comma-separated quoted-ID form outside
		// a list literal. Normalize it to the expression form for evaluation.
		selectorExpression = "[" + spec + "]"
	}
	parsed, parseErr := cypher.Parse("RETURN (" + selectorExpression + ") AS __gql_transaction_selector")
	if parseErr != nil {
		return nil, "", true, parseErr
	}
	result, evalErr := cypher.ExecParams(graph.New(), parsed, params)
	if evalErr != nil {
		return nil, "", true, evalErr
	}
	if result == nil || len(result.Rows) == 0 || len(result.Rows[0]) == 0 {
		return []string{}, suffix, true, nil
	}
	version, _ := params[cypher.CypherVersionParam].(string)
	ignoreNull := strings.HasPrefix(strings.TrimSpace(version), "25")
	ids, idErr := showTransactionIDsFromValue(result.Rows[0][0], ignoreNull)
	if idErr != nil {
		return nil, "", true, idErr
	}
	return ids, suffix, true, nil
}

func showTransactionIDsFromValue(value any, ignoreNull bool) ([]string, error) {
	if value == nil {
		if ignoreNull {
			return []string{}, nil
		}
		return nil, fmt.Errorf("transaction IDs must be strings or a list of strings")
	}
	items, isList := value.([]any)
	if !isList {
		if stringItems, ok := value.([]string); ok {
			items = make([]any, len(stringItems))
			for index, item := range stringItems {
				items[index] = item
			}
			isList = true
		}
	}
	if !isList {
		id, ok := value.(string)
		if !ok || id == "" {
			return nil, fmt.Errorf("transaction IDs must be strings")
		}
		return []string{id}, nil
	}
	ids := make([]string, 0, len(items))
	for _, item := range items {
		if item == nil && ignoreNull {
			continue
		}
		id, ok := item.(string)
		if !ok || id == "" {
			return nil, fmt.Errorf("transaction IDs must be strings")
		}
		ids = append(ids, id)
	}
	return ids, nil
}

func adminTopLevelWordOffset(source, word string) int {
	var quote byte
	paren, bracket, brace := 0, 0, 0
	for index := 0; index < len(source); index++ {
		ch := source[index]
		if quote != 0 {
			if ch == quote {
				if index+1 < len(source) && source[index+1] == quote {
					index++
				} else {
					quote = 0
				}
			} else if ch == '\\' && quote != '`' && index+1 < len(source) {
				index++
			}
			continue
		}
		if ch == '\'' || ch == '"' || ch == '`' {
			quote = ch
			continue
		}
		if ch == '/' && index+1 < len(source) && source[index+1] == '/' {
			for index < len(source) && source[index] != '\n' {
				index++
			}
			continue
		}
		if ch == '/' && index+1 < len(source) && source[index+1] == '*' {
			index += 2
			for index+1 < len(source) && !(source[index] == '*' && source[index+1] == '/') {
				index++
			}
			index++
			continue
		}
		switch ch {
		case '(':
			paren++
		case ')':
			paren--
		case '[':
			bracket++
		case ']':
			bracket--
		case '{':
			brace++
		case '}':
			brace--
		}
		if paren != 0 || bracket != 0 || brace != 0 || index+len(word) > len(source) || !strings.EqualFold(source[index:index+len(word)], word) {
			continue
		}
		if index == 0 || isCypherSpace(source[index-1]) {
			if index+len(word) == len(source) || isCypherSpace(source[index+len(word)]) {
				return index
			}
		}
	}
	return -1
}

// ShowUnionParts returns the SHOW commands that a UNION combines, or nil for
// any other query.
func ShowUnionParts(query string) []string {
	parts, _, _ := splitShowUnion(query)
	for _, part := range parts {
		if !strings.HasPrefix(strings.ToUpper(part), "SHOW ") {
			return nil
		}
	}
	return parts
}

// queryShowUnion executes the modern SHOW ... YIELD ... UNION ... form by
// evaluating each SHOW table source independently, then applying Cypher's
// left-associative UNION/UNION ALL row semantics. All branches must be SHOW
// commands handled by this database adapter; ordinary Cypher UNION remains
// with the standard parser/executor.
func (d *DB) queryShowUnion(parts []string, unionAll []bool, params cypher.Params) (*cypher.Result, bool, error) {
	if len(parts) < 2 || len(unionAll) != len(parts)-1 {
		return nil, false, nil
	}
	var columns []string
	var rows [][]any
	for index, part := range parts {
		upper := strings.ToUpper(strings.TrimSpace(part))
		if !strings.HasPrefix(upper, "SHOW ") {
			return nil, false, nil
		}
		if !showUnionYieldRE.MatchString(part) {
			return nil, true, fmt.Errorf("cypher: YIELD is required for SHOW commands combined with UNION")
		}
		if showUnionYieldStarRE.MatchString(part) {
			return nil, true, fmt.Errorf("cypher: YIELD * is not permitted for SHOW commands combined with UNION")
		}
		result, handled, err := d.queryAdministration(part, params)
		if err != nil {
			return nil, true, err
		}
		if !handled {
			return nil, false, nil
		}
		if index == 0 {
			columns = append([]string(nil), result.Columns...)
			rows = append(rows, result.Rows...)
			continue
		}
		if !reflect.DeepEqual(columns, result.Columns) {
			return nil, true, fmt.Errorf("cypher: UNION branches must return the same column names in the same order")
		}
		rows = append(rows, result.Rows...)
		if !unionAll[index-1] {
			unique := make([][]any, 0, len(rows))
			for _, row := range rows {
				duplicate := false
				for _, existing := range unique {
					if reflect.DeepEqual(existing, row) {
						duplicate = true
						break
					}
				}
				if !duplicate {
					unique = append(unique, row)
				}
			}
			rows = unique
		}
	}
	return &cypher.Result{Columns: columns, Rows: rows, RawRows: append([][]any(nil), rows...)}, true, nil
}

// splitShowUnion separates UNION operators outside nested expressions,
// comments, and quoted values. The result records whether each operator is
// UNION ALL; ordinary UNION is distinct.
func splitShowUnion(source string) (parts []string, unionAll []bool, found bool) {
	start := 0
	depth := 0
	var quote byte
	for index := 0; index < len(source); {
		char := source[index]
		if quote != 0 {
			if char == '\\' && quote != '`' && index+1 < len(source) {
				index += 2
				continue
			}
			if char == quote {
				if index+1 < len(source) && source[index+1] == quote {
					index += 2
					continue
				}
				quote = 0
			}
			index++
			continue
		}
		if char == '\'' || char == '"' || char == '`' {
			quote = char
			index++
			continue
		}
		if index+1 < len(source) && source[index:index+2] == "//" {
			for index < len(source) && source[index] != '\n' {
				index++
			}
			continue
		}
		if index+1 < len(source) && source[index:index+2] == "/*" {
			index += 2
			for index+1 < len(source) && source[index:index+2] != "*/" {
				index++
			}
			if index+1 < len(source) {
				index += 2
			}
			continue
		}
		switch char {
		case '(', '[', '{':
			depth++
		case ')', ']', '}':
			if depth > 0 {
				depth--
			}
		}
		if depth == 0 && index+5 <= len(source) && strings.EqualFold(source[index:index+5], "UNION") &&
			(index == 0 || !isAdminWordByte(source[index-1])) &&
			(index+5 == len(source) || !isAdminWordByte(source[index+5])) {
			parts = append(parts, strings.TrimSpace(source[start:index]))
			index += 5
			for index < len(source) && strings.ContainsRune(" \t\r\n", rune(source[index])) {
				index++
			}
			all := index+3 <= len(source) && strings.EqualFold(source[index:index+3], "ALL") &&
				(index+3 == len(source) || !isAdminWordByte(source[index+3]))
			if all {
				index += 3
			} else if distinct := index+8 <= len(source) && strings.EqualFold(source[index:index+8], "DISTINCT") &&
				(index+8 == len(source) || !isAdminWordByte(source[index+8])); distinct {
				index += 8
			}
			unionAll = append(unionAll, all)
			start = index
			found = true
			continue
		}
		index++
	}
	if !found {
		return nil, nil, false
	}
	parts = append(parts, strings.TrimSpace(source[start:]))
	return parts, unionAll, true
}

func filterShowConstraints(source *cypher.Result, filter string) *cypher.Result {
	if source == nil || filter == "" || filter == "ALL" {
		return source
	}
	typeColumn, entityColumn := -1, -1
	for index, column := range source.Columns {
		switch column {
		case "type":
			typeColumn = index
		case "entityType":
			entityColumn = index
		}
	}
	if typeColumn < 0 {
		return &cypher.Result{Columns: append([]string(nil), source.Columns...)}
	}
	entityFilter := ""
	if strings.HasPrefix(filter, "NODE ") {
		entityFilter = "NODE"
	} else if strings.HasPrefix(filter, "RELATIONSHIP ") || strings.HasPrefix(filter, "REL ") {
		entityFilter = "RELATIONSHIP"
	}
	uniqueFilter := strings.Contains(filter, "UNIQUE")
	keyFilter := strings.Contains(filter, "KEY")
	typeFilter := strings.Contains(filter, "PROPERTY TYPE") || filter == "PROPERTY TYPE"
	existenceFilter := strings.Contains(filter, "EXIST")
	propertyFilter := strings.Contains(filter, "PROPERTY")
	result := &cypher.Result{Columns: append([]string(nil), source.Columns...)}
	for index, row := range source.Rows {
		if typeColumn >= len(row) {
			continue
		}
		kind, _ := row[typeColumn].(string)
		kind = strings.ToUpper(kind)
		entity := ""
		if entityColumn >= 0 && entityColumn < len(row) {
			entity, _ = row[entityColumn].(string)
			entity = strings.ToUpper(entity)
		}
		if entityFilter != "" && entity != entityFilter {
			continue
		}
		isUnique := kind == "UNIQUENESS" || strings.HasSuffix(kind, "_UNIQUENESS")
		isKey := kind == "KEY" || strings.HasSuffix(kind, "_KEY")
		isPropertyExistence := strings.HasSuffix(kind, "_PROPERTY_EXISTENCE")
		isNodeExistence := kind == "NODE_EXISTENCE" || kind == "NODE_LABEL_EXISTENCE"
		isRelationshipExistence := kind == "RELATIONSHIP_EXISTENCE" || kind == "RELATIONSHIP_SOURCE_LABEL" || kind == "RELATIONSHIP_TARGET_LABEL"
		isPropertyType := strings.HasSuffix(kind, "_PROPERTY_TYPE")
		matches := false
		switch {
		case uniqueFilter:
			matches = isUnique
		case keyFilter:
			matches = isKey
		case typeFilter:
			matches = isPropertyType
		case existenceFilter && propertyFilter:
			matches = isPropertyExistence && (entityFilter == "" || entity == entityFilter)
		case existenceFilter && entityFilter == "NODE":
			matches = isNodeExistence || isPropertyExistence && entity == "NODE"
		case existenceFilter && entityFilter == "RELATIONSHIP":
			matches = isRelationshipExistence || isPropertyExistence && entity == "RELATIONSHIP"
		case existenceFilter:
			matches = isPropertyExistence || isNodeExistence || isRelationshipExistence
		}
		if matches {
			result.Rows = append(result.Rows, row)
			if index < len(source.RawRows) {
				result.RawRows = append(result.RawRows, source.RawRows[index])
			}
		}
	}
	return result
}

func filterProcedureKind(catalog *cypher.Result, kind string) *cypher.Result {
	if catalog == nil {
		return catalog
	}
	nameIndex := -1
	for i, name := range catalog.Columns {
		if strings.EqualFold(name, "name") {
			nameIndex = i
			break
		}
	}
	filtered := &cypher.Result{Columns: append([]string(nil), catalog.Columns...)}
	for i, row := range catalog.Rows {
		if nameIndex < 0 || nameIndex >= len(row) {
			continue
		}
		name, _ := row[nameIndex].(string)
		builtIn := cypher.ProcedureIsBuiltIn(name)
		if (strings.EqualFold(kind, "BUILT IN") && !builtIn) || (strings.EqualFold(kind, "USER DEFINED") && builtIn) {
			continue
		}
		executionRoles, _, _ := cypher.ProcedureExecutionRoles(name)
		if executionRoles != nil {
			continue // the unauthenticated DB API has no assigned user roles
		}
		filtered.Rows = append(filtered.Rows, row)
		if i < len(catalog.RawRows) {
			filtered.RawRows = append(filtered.RawRows, catalog.RawRows[i])
		} else {
			filtered.RawRows = append(filtered.RawRows, row)
		}
	}
	return filtered
}

func filterBuiltInFunctions(source *cypher.Result) *cypher.Result {
	filtered := &cypher.Result{Columns: append([]string(nil), source.Columns...)}
	for index, row := range source.Rows {
		if len(row) < 5 || row[4] != true {
			continue
		}
		filtered.Rows = append(filtered.Rows, row)
		if index < len(source.RawRows) {
			filtered.RawRows = append(filtered.RawRows, source.RawRows[index])
		}
	}
	return filtered
}

func filterUserDefinedFunctions(source *cypher.Result) *cypher.Result {
	filtered := &cypher.Result{Columns: append([]string(nil), source.Columns...)}
	for index, row := range source.Rows {
		if len(row) < 5 || row[4] == true {
			continue
		}
		filtered.Rows = append(filtered.Rows, row)
		if index < len(source.RawRows) {
			filtered.RawRows = append(filtered.RawRows, source.RawRows[index])
		} else {
			filtered.RawRows = append(filtered.RawRows, row)
		}
	}
	return filtered
}
