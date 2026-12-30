package db

import (
	"fmt"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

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
	index := graph.VectorIndex{
		Name: normalizeSchemaIdentifier(name), Label: normalizeSchemaIdentifier(label),
		Property: normalizeSchemaIdentifier(property), Dimensions: int(dimensions), Similarity: similarity,
	}
	d.constraintsMu.Lock()
	defer d.constraintsMu.Unlock()
	wanted := indexEntry{name: index.Name, kind: "VECTOR", entityType: "NODE", tokens: []string{index.Label}, properties: []string{index.Property}}
	if _, err := d.indexConflict(wanted, false, tokenSeparator("5")); err != nil {
		return &cypher.Result{}, true, err
	}
	return &cypher.Result{}, true, d.addVectorIndex(index)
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

func schemaDropResult(kind, name string, dropped bool) *cypher.Result {
	result := &cypher.Result{}
	if !dropped {
		result.Statuses = append(result.Statuses, schemaDoesNotExistNotification(kind, name))
	}
	return result
}
