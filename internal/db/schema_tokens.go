package db

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
)

const schemaTokensCatalogName = "schema_tokens.json"

type schemaTokens struct {
	Labels            []string `json:"labels,omitempty"`
	RelationshipTypes []string `json:"relationshipTypes,omitempty"`
	Properties        []string `json:"properties,omitempty"`
}

func loadSchemaTokensFrom(store schemaStore) (schemaTokens, error) {
	data, err := store.Load(schemaTokensCatalogName)
	if err != nil {
		if isNotExist(err) {
			return schemaTokens{}, nil
		}
		return schemaTokens{}, err
	}
	var tokens schemaTokens
	if err := json.Unmarshal(data, &tokens); err != nil {
		return schemaTokens{}, fmt.Errorf("invalid schema tokens catalog: %w", err)
	}
	tokens.Labels = normalizedSchemaTokens(tokens.Labels)
	tokens.RelationshipTypes = normalizedSchemaTokens(tokens.RelationshipTypes)
	tokens.Properties = normalizedSchemaTokens(tokens.Properties)
	return tokens, nil
}

func persistSchemaTokens(store schemaStore, tokens schemaTokens) error {
	tokens.Labels = normalizedSchemaTokens(tokens.Labels)
	tokens.RelationshipTypes = normalizedSchemaTokens(tokens.RelationshipTypes)
	tokens.Properties = normalizedSchemaTokens(tokens.Properties)
	data, err := json.Marshal(tokens)
	if err != nil {
		return err
	}
	return store.Save(schemaTokensCatalogName, data)
}

func normalizedSchemaTokens(values []string) []string {
	seen := make(map[string]struct{}, len(values))
	result := make([]string, 0, len(values))
	for _, value := range values {
		if value == "" {
			continue
		}
		if _, ok := seen[value]; ok {
			continue
		}
		seen[value] = struct{}{}
		result = append(result, value)
	}
	sort.Strings(result)
	return result
}

func (d *DB) schemaTokenSnapshot() map[string]any {
	d.constraintsMu.RLock()
	defer d.constraintsMu.RUnlock()
	return map[string]any{
		"labels":            append([]string(nil), d.tokens.Labels...),
		"relationshipTypes": append([]string(nil), d.tokens.RelationshipTypes...),
		"propertyKeys":      append([]string(nil), d.tokens.Properties...),
	}
}

func (d *DB) querySchemaTokenProcedure(src string, params cypher.Params) (*cypher.Result, bool, error) {
	query, err := cypher.Parse(src)
	if err != nil || query.Union != nil || len(query.Clauses) != 1 {
		return nil, false, nil
	}
	call, ok := query.Clauses[0].(cypher.CallClause)
	if !ok {
		return nil, false, nil
	}
	field, valid := map[string]string{
		"db.createlabel": "labels", "db.createproperty": "properties",
		"db.createrelationshiptype": "relationshipTypes",
	}[strings.ToLower(call.Proc)]
	if !valid {
		return nil, false, nil
	}
	if len(call.Args) != 1 || len(call.Yields) != 0 || call.YieldStar || call.InQuery {
		return &cypher.Result{}, true, fmt.Errorf("%s expects one argument and does not return rows", call.Proc)
	}
	value, constant, err := cypher.EvaluateConstantExpression(call.Args[0], params)
	if err != nil {
		return &cypher.Result{}, true, err
	}
	if !constant {
		return &cypher.Result{}, true, fmt.Errorf("%s argument must be a literal or parameter", call.Proc)
	}
	name, ok := value.(string)
	if !ok || strings.TrimSpace(name) == "" {
		return &cypher.Result{}, true, fmt.Errorf("%s token name must be a non-empty string", call.Proc)
	}
	if err := d.ensureWritable(); err != nil {
		return &cypher.Result{}, true, err
	}
	d.constraintsMu.Lock()
	defer d.constraintsMu.Unlock()
	next := schemaTokens{
		Labels:            append([]string(nil), d.tokens.Labels...),
		RelationshipTypes: append([]string(nil), d.tokens.RelationshipTypes...),
		Properties:        append([]string(nil), d.tokens.Properties...),
	}
	var values *[]string
	switch field {
	case "labels":
		values = &next.Labels
	case "relationshipTypes":
		values = &next.RelationshipTypes
	default:
		values = &next.Properties
	}
	for _, existing := range *values {
		if existing == name {
			return &cypher.Result{}, true, nil
		}
	}
	*values = append(*values, name)
	if err := persistSchemaTokens(d.schemaStore, next); err != nil {
		return &cypher.Result{}, true, err
	}
	d.tokens = next
	return &cypher.Result{}, true, nil
}
