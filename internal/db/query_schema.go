package db

import (
	"fmt"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// querySchemaStatement handles schema and index administration before the
// general Cypher parser is invoked.
var dynamicIndexNameRE = regexp.MustCompile(`(?is)^\s*(?:CREATE\s+(?:(?:RANGE|TEXT|POINT|LOOKUP|FULLTEXT|VECTOR)\s+)?INDEX|DROP(?:\s+(?:RANGE|TEXT|POINT|LOOKUP|FULLTEXT|VECTOR))?\s+INDEX)\s+\$([A-Za-z_][A-Za-z0-9_]*)\b`)
var unnamedIndexNamePositionRE = regexp.MustCompile(`(?is)^(\s*CREATE\s+(?:(?:RANGE|TEXT|POINT|FULLTEXT|VECTOR)\s+)?INDEX)(\s+)(?:IF\s+NOT\s+EXISTS\b|FOR\b)`)
var schemaOptionsParameterRE = regexp.MustCompile(`(?is)\bOPTIONS\s+\$([\p{L}_][\p{L}\p{N}_]*)\b`)
var createConstraintParameterRE = regexp.MustCompile(`(?is)^\s*CREATE\s+CONSTRAINT\s+\$([A-Za-z_][A-Za-z0-9_]*)\b`)
var dropConstraintParameterRE = regexp.MustCompile(`(?is)^\s*DROP\s+CONSTRAINT\s+\$([A-Za-z_][A-Za-z0-9_]*)(\s+IF\s+EXISTS)?\s*;?\s*$`)

func addGeneratedIndexName(source string) string {
	match := unnamedIndexNamePositionRE.FindStringSubmatchIndex(source)
	if match == nil {
		return source
	}
	name := generatedSchemaIndexName(source)
	return source[:match[3]] + " " + name + source[match[3]:]
}

func (d *DB) querySchemaStatement(src string, params cypher.Params) (*cypher.Result, bool, error) {
	// Schema statements are dispatched before the general parser so they can
	// update the durable catalog. A leading CYPHER language/options prefix must
	// not turn DDL into the parser's accepted-but-inert NoopClause. EXPLAIN is
	// deliberately left for the ordinary planner and must never mutate schema.
	src, err := cypher.StripComments(src)
	if err != nil || explainPrefixRE.MatchString(strings.TrimSpace(src)) {
		return nil, false, nil
	}
	if fields := strings.Fields(src); len(fields) > 0 && strings.EqualFold(fields[0], "PROFILE") {
		src = strings.TrimSpace(src)[len("PROFILE"):]
	}
	fields := strings.Fields(src)
	queryVersion, _ := params[cypher.CypherVersionParam].(string)
	if len(fields) > 0 {
		mode := strings.ToUpper(fields[0])
		if mode == "CYPHER" {
			// Validate language/runtime/planner options before the schema adapter
			// consumes the prefix. Otherwise prefixed DDL could bypass the same
			// option checks applied to ordinary parsed queries.
			query, err := cypher.Parse(src)
			if err != nil {
				// The ordinary Cypher parser does not own administrative DDL.
				// Validate the actual prefix against a harmless expression, then
				// let the schema dispatcher below parse the DDL body.
				if stripQueryExecutionPrefix(src) == src || len(fields) < 2 {
					return nil, false, nil
				}
				prefixEnd := 2
				for prefixEnd < len(fields) && strings.Contains(fields[prefixEnd], "=") {
					prefixEnd++
				}
				query, err = cypher.Parse(strings.Join(fields[:prefixEnd], " ") + " RETURN 1")
				if err != nil {
					return nil, false, nil
				}
			}
			if err := cypher.ValidateQueryOptions(query); err != nil {
				return &cypher.Result{}, true, err
			}
			if query.CypherVersion != "" {
				queryVersion = query.CypherVersion
			}
		}
	}
	src = stripQueryExecutionPrefix(src)
	src, err = expandSchemaOptionsParameters(src, params)
	if err != nil {
		return &cypher.Result{}, true, err
	}
	dynamicName := ""
	dynamicConstraintName := ""
	if match := createConstraintParameterRE.FindStringSubmatchIndex(src); match != nil {
		parameter := src[match[2]:match[3]]
		value, ok := params[parameter]
		if !ok {
			return &cypher.Result{}, true, &cypher.MissingParameterError{Names: []string{parameter}}
		}
		name, ok := value.(string)
		if !ok || strings.TrimSpace(name) == "" {
			return &cypher.Result{}, true, fmt.Errorf("cypher: constraint name parameter $%s must be a non-empty string", parameter)
		}
		dynamicConstraintName = name
		// Constraint parsers share the identifier-based grammar for static and
		// parameterized names. Substitute a legal placeholder for parsing, then
		// persist the supplied name on the resulting schema object.
		src = src[:match[2]-1] + "gql_dynamic_constraint_name" + src[match[3]:]
	}
	if match := dynamicIndexNameRE.FindStringSubmatchIndex(src); match != nil {
		parameter := src[match[2]:match[3]]
		value, ok := params[parameter]
		if !ok {
			return &cypher.Result{}, true, &cypher.MissingParameterError{Names: []string{parameter}}
		}
		name, ok := value.(string)
		if !ok || strings.TrimSpace(name) == "" {
			return &cypher.Result{}, true, fmt.Errorf("cypher: index name parameter $%s must be a non-empty string", parameter)
		}
		dynamicName = name
		// The schema statement parsers consume an identifier in this position.
		// A fixed legal placeholder lets all index kinds retain their existing
		// grammar while the persisted catalog receives the actual parameter value.
		src = src[:match[2]-1] + "gql_dynamic_index_name" + src[match[3]:]
	}
	src = addGeneratedIndexName(src)
	constraintSrc, constraintOptions := src, map[string]any(nil)
	if strings.HasPrefix(strings.ToUpper(strings.TrimSpace(src)), "CREATE CONSTRAINT") {
		var err error
		constraintSrc, constraintOptions, err = parseGraphTypeOptionsSuffix(src, params)
		if err != nil {
			return &cypher.Result{}, true, fmt.Errorf("constraint options: %w", err)
		}
	}
	if c, ok, err := constraintStatement(constraintSrc); ok {
		if err != nil {
			return &cypher.Result{}, true, err
		}
		if len(constraintOptions) > 0 {
			switch normalizedConstraintKind(c.Kind) {
			case "NODE_UNIQUENESS", "NODE_KEY", "RELATIONSHIP_UNIQUENESS", "RELATIONSHIP_KEY":
			default:
				return &cypher.Result{}, true, fmt.Errorf("constraint OPTIONS are supported only for key and uniqueness constraints")
			}
		}
		c.Options = cloneGraphTypeOptions(constraintOptions)
		c.Name = normalizeSchemaIdentifier(c.Name)
		c.Label = normalizeSchemaIdentifier(c.Label)
		c.Property = normalizeSchemaIdentifier(c.Property)
		for index := range c.Properties {
			c.Properties[index] = normalizeSchemaIdentifier(c.Properties[index])
		}
		if err := d.authorizeSchemaChange(params, "CREATE CONSTRAINT"); err != nil {
			return &cypher.Result{}, true, err
		}
		if dynamicConstraintName != "" {
			c.Name = dynamicConstraintName
		}
		existing, err := d.createConstraint(c)
		recordSchemaChange(params, "constraintsAdded", existing == "", err)
		return schemaNoopResult(src, existing), true, err
	}
	if match := dropConstraintParameterRE.FindStringSubmatch(src); match != nil {
		parameter := match[1]
		value, ok := params[parameter]
		if !ok {
			return &cypher.Result{}, true, &cypher.MissingParameterError{Names: []string{parameter}}
		}
		name, ok := value.(string)
		if !ok || strings.TrimSpace(name) == "" {
			return &cypher.Result{}, true, fmt.Errorf("cypher: constraint name parameter $%s must be a non-empty string", parameter)
		}
		if err := d.authorizeSchemaChange(params, "DROP CONSTRAINT"); err != nil {
			return &cypher.Result{}, true, err
		}
		if dropped, graphTypeErr := d.dropNamedGraphTypeConstraint(name); dropped {
			recordSchemaChange(params, "constraintsRemoved", true, graphTypeErr)
			return &cypher.Result{}, true, graphTypeErr
		}
		dropped, err := d.dropConstraint(name, strings.TrimSpace(match[2]) != "")
		recordSchemaChange(params, "constraintsRemoved", dropped, err)
		return schemaDropResult("CONSTRAINT", name, dropped), true, err
	}
	if m := dropConstraintRE.FindStringSubmatch(src); m != nil {
		if err := d.authorizeSchemaChange(params, "DROP CONSTRAINT"); err != nil {
			return &cypher.Result{}, true, err
		}
		ifExists := strings.TrimSpace(m[2]) != ""
		name := normalizeSchemaIdentifier(m[1])
		if dropped, graphTypeErr := d.dropNamedGraphTypeConstraint(name); dropped {
			recordSchemaChange(params, "constraintsRemoved", true, graphTypeErr)
			return &cypher.Result{}, true, graphTypeErr
		}
		dropped, err := d.dropConstraint(name, ifExists)
		recordSchemaChange(params, "constraintsRemoved", dropped, err)
		return schemaDropResult("CONSTRAINT", name, dropped), true, err
	}
	if idx, ok, err := indexStatementForCypherVersion(src, queryVersion, params); ok {
		if err != nil {
			return &cypher.Result{}, true, err
		}
		if err := d.authorizeSchemaChange(params, "CREATE INDEX"); err != nil {
			return &cypher.Result{}, true, err
		}
		if dynamicName != "" {
			idx.Name = dynamicName
		}
		existing, err := d.createIndex(idx)
		recordSchemaChange(params, "indexesAdded", existing == "", err)
		return schemaNoopResult(src, existing), true, err
	}
	if idx, ok, err := fulltextIndexStatement(src); ok {
		if err != nil {
			return &cypher.Result{}, true, err
		}
		if err := d.authorizeSchemaChange(params, "CREATE INDEX"); err != nil {
			return &cypher.Result{}, true, err
		}
		if dynamicName != "" {
			idx.Name = dynamicName
		}
		existing, err := d.createFulltextIndex(idx)
		recordSchemaChange(params, "indexesAdded", existing == "", err)
		return schemaNoopResult(src, existing), true, err
	}
	if idx, ok, err := vectorIndexStatement(src); ok {
		if err != nil {
			return &cypher.Result{}, true, err
		}
		if len(idx.Labels) > 1 && queryVersion != "25" {
			return &cypher.Result{}, true, fmt.Errorf("multi-label vector indexes require CYPHER 25")
		}
		if err := d.authorizeSchemaChange(params, "CREATE INDEX"); err != nil {
			return &cypher.Result{}, true, err
		}
		if dynamicName != "" {
			idx.Name = dynamicName
		}
		existing, err := d.createVectorIndex(idx)
		recordSchemaChange(params, "indexesAdded", existing == "", err)
		return schemaNoopResult(src, existing), true, err
	}
	if m := dropFulltextIndexRE.FindStringSubmatch(src); m != nil {
		if err := d.authorizeSchemaChange(params, "DROP INDEX"); err != nil {
			return &cypher.Result{}, true, err
		}
		name := normalizeSchemaIdentifier(m[1])
		if dynamicName != "" {
			name = dynamicName
		}
		dropped, err := d.dropFulltextIndex(name, strings.TrimSpace(m[2]) != "")
		recordSchemaChange(params, "indexesRemoved", dropped, err)
		return schemaDropResult("INDEX", name, dropped), true, err
	}
	if m := dropVectorIndexRE.FindStringSubmatch(src); m != nil {
		if err := d.authorizeSchemaChange(params, "DROP INDEX"); err != nil {
			return &cypher.Result{}, true, err
		}
		name := normalizeSchemaIdentifier(m[1])
		if dynamicName != "" {
			name = dynamicName
		}
		dropped, err := d.dropVectorIndex(name, strings.TrimSpace(m[2]) != "")
		recordSchemaChange(params, "indexesRemoved", dropped, err)
		return schemaDropResult("INDEX", name, dropped), true, err
	}
	if m := dropLookupIndexRE.FindStringSubmatch(src); m != nil {
		if err := d.authorizeSchemaChange(params, "DROP INDEX"); err != nil {
			return &cypher.Result{}, true, err
		}
		name := normalizeSchemaIdentifier(m[1])
		if dynamicName != "" {
			name = dynamicName
		}
		dropped, err := d.dropIndex(name, strings.TrimSpace(m[2]) != "")
		recordSchemaChange(params, "indexesRemoved", dropped, err)
		return schemaDropResult("INDEX", name, dropped), true, err
	}
	if m := dropIndexRE.FindStringSubmatch(src); m != nil {
		if err := d.authorizeSchemaChange(params, "DROP INDEX"); err != nil {
			return &cypher.Result{}, true, err
		}
		name := normalizeSchemaIdentifier(m[1])
		if dynamicName != "" {
			name = dynamicName
		}
		dropped, err := d.dropAnyIndex(name, strings.TrimSpace(m[2]) != "")
		recordSchemaChange(params, "indexesRemoved", dropped, err)
		return schemaDropResult("INDEX", name, dropped), true, err
	}
	return nil, false, nil
}

func expandSchemaOptionsParameters(source string, params cypher.Params) (string, error) {
	matches := schemaOptionsParameterRE.FindAllStringSubmatchIndex(source, -1)
	for index := len(matches) - 1; index >= 0; index-- {
		match := matches[index]
		if schemaOffsetInsideQuote(source, match[0]) {
			continue
		}
		parameter := source[match[2]:match[3]]
		value, exists := params[parameter]
		if !exists {
			return "", &cypher.MissingParameterError{Names: []string{parameter}}
		}
		literal, err := renderSchemaOptionMap(value)
		if err != nil {
			return "", fmt.Errorf("Cypher OPTIONS parameter $%s: %w", parameter, err)
		}
		replacement := "OPTIONS " + literal
		source = source[:match[0]] + replacement + source[match[1]:]
	}
	return source, nil
}

func schemaOffsetInsideQuote(source string, offset int) bool {
	var quote byte
	for index := 0; index < offset && index < len(source); index++ {
		current := source[index]
		if quote == 0 {
			if current == '\'' || current == '"' || current == '`' {
				quote = current
			}
			continue
		}
		if current == quote {
			if index+1 < offset && source[index+1] == quote {
				index++
				continue
			}
			quote = 0
		} else if current == '\\' && quote != '`' {
			index++
		}
	}
	return quote != 0
}

func renderSchemaOptionMap(value any) (string, error) {
	options, ok := value.(map[string]any)
	if !ok || options == nil {
		return "", fmt.Errorf("must evaluate to a non-null map")
	}
	keys := make([]string, 0, len(options))
	for key := range options {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	entries := make([]string, 0, len(keys))
	for _, key := range keys {
		formatted, err := renderSchemaOptionValue(options[key])
		if err != nil {
			return "", fmt.Errorf("option %q: %w", key, err)
		}
		quotedKey := key
		if !regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`).MatchString(key) {
			quotedKey = "`" + strings.ReplaceAll(key, "`", "``") + "`"
		}
		entries = append(entries, quotedKey+": "+formatted)
	}
	return "{" + strings.Join(entries, ", ") + "}", nil
}

func renderSchemaOptionValue(value any) (string, error) {
	switch item := value.(type) {
	case string:
		return strconv.Quote(item), nil
	case bool:
		return strconv.FormatBool(item), nil
	case map[string]any:
		return renderSchemaOptionMap(item)
	case []any:
		values := make([]string, len(item))
		for index, entry := range item {
			formatted, err := renderSchemaOptionValue(entry)
			if err != nil {
				return "", err
			}
			values[index] = formatted
		}
		return "[" + strings.Join(values, ", ") + "]", nil
	case []float64:
		values := make([]string, len(item))
		for index, entry := range item {
			if math.IsNaN(entry) || math.IsInf(entry, 0) {
				return "", fmt.Errorf("non-finite number")
			}
			values[index] = strconv.FormatFloat(entry, 'g', -1, 64)
		}
		return "[" + strings.Join(values, ", ") + "]", nil
	default:
		if number, ok := pointIndexCoordinateNumber(value); ok {
			if math.IsNaN(number) || math.IsInf(number, 0) {
				return "", fmt.Errorf("non-finite number")
			}
			return strconv.FormatFloat(number, 'g', -1, 64), nil
		}
		return "", fmt.Errorf("unsupported option value type %T", value)
	}
}

// queryVectorIndexProcedure implements the legacy Neo4j schema procedure via
// the database catalog. It must be handled above the graph-only procedure
// executor so the index is persisted with the selected database's schema.
func (d *DB) queryVectorIndexProcedure(src string, params cypher.Params) (*cypher.Result, bool, error) {
	query, err := cypher.Parse(src)
	if err != nil {
		return nil, false, nil
	}
	if query.Union != nil || len(query.Clauses) != 1 {
		return nil, false, nil
	}
	call, ok := query.Clauses[0].(cypher.CallClause)
	if !ok || !strings.EqualFold(call.Proc, "db.index.vector.createNodeIndex") {
		return nil, false, nil
	}
	if len(call.Args) != 5 || len(call.Yields) != 0 || call.YieldStar || call.InQuery {
		return &cypher.Result{}, true, fmt.Errorf("db.index.vector.createNodeIndex expects five arguments and does not return rows")
	}
	values := make([]any, len(call.Args))
	for i, expression := range call.Args {
		value, constant, evalErr := cypher.EvaluateConstantExpression(expression, params)
		if evalErr != nil {
			return &cypher.Result{}, true, evalErr
		}
		if !constant {
			return &cypher.Result{}, true, fmt.Errorf("db.index.vector.createNodeIndex arguments must be literals or parameters")
		}
		values[i] = value
	}
	name, nameOK := values[0].(string)
	label, labelOK := values[1].(string)
	property, propertyOK := values[2].(string)
	dimensions, dimensionsOK := values[3].(int64)
	similarity, similarityOK := values[4].(string)
	if !nameOK || strings.TrimSpace(name) == "" || !labelOK || strings.TrimSpace(label) == "" || !propertyOK || strings.TrimSpace(property) == "" {
		return &cypher.Result{}, true, fmt.Errorf("db.index.vector.createNodeIndex index, label, and property names must be non-empty strings")
	}
	if !dimensionsOK || dimensions <= 0 {
		return &cypher.Result{}, true, fmt.Errorf("db.index.vector.createNodeIndex vectorDimension must be a positive integer")
	}
	if !similarityOK {
		return &cypher.Result{}, true, fmt.Errorf("db.index.vector.createNodeIndex vectorSimilarityFunction must be a string")
	}
	similarity = strings.ToLower(strings.TrimSpace(similarity))
	if similarity != "cosine" && similarity != "euclidean" {
		return &cypher.Result{}, true, fmt.Errorf("db.index.vector.createNodeIndex vectorSimilarityFunction must be 'cosine' or 'euclidean'")
	}
	if err := d.authorizeSchemaChange(params, "CREATE INDEX"); err != nil {
		return &cypher.Result{}, true, err
	}
	_, createErr := d.createVectorIndex(graph.VectorIndex{
		Name: normalizeSchemaIdentifier(name), Label: normalizeSchemaIdentifier(label),
		Property: normalizeSchemaIdentifier(property), Dimensions: int(dimensions), Similarity: similarity,
	})
	return &cypher.Result{}, true, createErr
}

// authorizeSchemaChange checks the user's privilege where the schema changes, so
// it does not depend on how the command is written.
func (d *DB) authorizeSchemaChange(params cypher.Params, action string) error {
	if authorize, ok := params[cypher.SchemaAuthorizerParam].(cypher.SchemaAuthorizer); ok {
		if err := authorize(d.databaseName, action); err != nil {
			return err
		}
	}
	return d.ensureWritable()
}

// recordSchemaChange counts one schema change for the query summary, unless the
// command failed or found nothing to change.
func recordSchemaChange(params cypher.Params, metric string, changed bool, err error) {
	if changed && err == nil {
		cypher.RecordQueryProgress(params, metric, 1)
	}
}

func schemaNoopResult(commandStatement, existingStatement string) *cypher.Result {
	result := &cypher.Result{}
	if commandStatement != "" && existingStatement != "" {
		result.Statuses = append(result.Statuses, schemaAlreadyExistsNotification(commandStatement, existingStatement))
	}
	return result
}

func schemaDropResult(kind, name string, dropped bool) *cypher.Result {
	result := &cypher.Result{}
	if !dropped {
		result.Statuses = append(result.Statuses, schemaDoesNotExistNotification(kind, name))
	}
	return result
}
