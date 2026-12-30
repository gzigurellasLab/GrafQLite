package db

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// CommandError is an error of a command with the code that Neo4j gives it.
type CommandError struct{ Code, Message string }

func (e *CommandError) Error() string { return e.Message }

const (
	invalidArguments = "Neo.ClientError.General.InvalidArguments"
	argumentError    = "Neo.ClientError.Statement.ArgumentError"
)

func commandErrorf(code, format string, args ...any) error {
	return &CommandError{code, fmt.Sprintf(format, args...)}
}

// queryIndexCommand runs a query that creates or drops an index.
func (d *DB) queryIndexCommand(query *cypher.Query, params cypher.Params) (*cypher.Result, error) {
	command, version, err := cypher.PrepareSchemaCommand(query, params)
	if err != nil {
		return nil, err
	}
	if command.Named && strings.TrimSpace(command.Name) == "" {
		return nil, commandErrorf(argumentError, "Schema rule name cannot be the empty string or only contain whitespace.")
	}
	action, metric := "CREATE INDEX", "indexesAdded"
	if command.Drop {
		action, metric = "DROP INDEX", "indexesRemoved"
	}
	if err := d.authorizeSchemaChange(params, action); err != nil {
		return nil, err
	}
	if command.Drop {
		dropped, err := d.dropIndex(command.Name, command.Conditional)
		recordSchemaChange(params, metric, dropped, err)
		return schemaDropResult("INDEX", command.Name, dropped), err
	}
	config, err := indexConfig(command, version, params)
	if err != nil {
		return nil, err
	}
	if err := checkRepeatedNames(command, version); err != nil {
		return nil, err
	}
	existing, err := d.createCommandIndex(command, version, config)
	recordSchemaChange(params, metric, existing == "", err)
	result := &cypher.Result{}
	if err == nil && existing != "" {
		result.Statuses = append(result.Statuses, schemaAlreadyExistsNotification(command.Statement(version), existing))
	}
	return result, err
}

func (d *DB) createCommandIndex(command *cypher.SchemaCommand, version string, config map[string]any) (existing string, err error) {
	entityType := "NODE"
	if command.Relationship {
		entityType = "RELATIONSHIP"
	}
	name := command.Name
	if !command.Named {
		var known bool
		if name, known = neo4jSchemaIndexName(entityType, command.Kind, command.Tokens, command.Properties); !known {
			return "", errors.New("the index has no generated name")
		}
	}
	wanted := indexEntry{
		name: name, kind: command.Kind, entityType: entityType, tokens: command.Tokens,
		properties: command.Properties, filterProperties: command.FilterProperties,
	}
	d.constraintsMu.Lock()
	defer d.constraintsMu.Unlock()
	if existing, err := d.indexConflict(wanted, command.Conditional, tokenSeparator(version)); existing != "" || err != nil {
		return existing, err
	}
	switch command.Kind {
	case "FULLTEXT":
		index := graph.FulltextIndex{Name: name, Properties: command.Properties, EntityType: entityType}
		index.Analyzer, _ = config["fulltext.analyzer"].(string)
		index.EventuallyConsistent, _ = config["fulltext.eventually_consistent"].(bool)
		if command.Relationship {
			index.RelationshipTypes = command.Tokens
		} else {
			index.Labels, index.EntityType = command.Tokens, ""
		}
		return "", d.addFulltextIndex(index)
	case "VECTOR":
		index := vectorIndexFromConfig(config)
		index.Name, index.Property, index.FilterProperties = name, command.Properties[0], command.FilterProperties
		if command.Relationship {
			index.RelationshipTypes, index.EntityType = command.Tokens, entityType
		} else {
			index.Label, index.Labels = command.Tokens[0], command.Tokens
		}
		return "", d.addVectorIndex(index)
	}
	index := propertyIndex{Name: name, Type: command.Kind, EntityType: entityType}
	if len(config) != 0 {
		index.IndexConfig = config
	}
	if command.Kind == "LOOKUP" {
		return "", d.setLookupIndexes(append(slices.Clone(d.lookupIndexes), index))
	}
	if command.Relationship {
		index.RelationshipType = command.Tokens[0]
	} else {
		index.Label = command.Tokens[0]
	}
	if len(command.Properties) == 1 {
		index.Property = command.Properties[0]
	} else {
		index.Properties = command.Properties
	}
	if command.Kind == "POINT" {
		index.IndexConfig = effectivePointIndexConfig(index.IndexConfig)
	}
	return "", d.setPropertyIndexes(append(slices.Clone(d.indexes), index))
}

// checkRepeatedNames rejects an index with the same label or property twice.
func checkRepeatedNames(command *cypher.SchemaCommand, version string) error {
	properties := append(slices.Clone(command.Properties), command.FilterProperties...)
	schema := ":" + quoteSchemaNames(command.Tokens, tokenSeparator(version)) + " {" + quoteSchemaNames(properties, ", ") + "}"
	if command.Relationship {
		schema = "()-[" + schema + "]-()"
	} else {
		schema = "(" + schema + ")"
	}
	if repeats(command.Tokens) {
		return commandErrorf("Neo.ClientError.Schema.RepeatedLabelInSchema", "Index on %s includes a label more than once.", schema)
	}
	if repeats(properties) {
		return commandErrorf("Neo.ClientError.Schema.RepeatedPropertyInCompositeSchema", "Index on %s includes a property more than once.", schema)
	}
	return nil
}

// tokenSeparator stands between the labels of a schema in error messages.
func tokenSeparator(version string) string {
	if version == "25" {
		return "|"
	}
	return ":"
}

func repeats(names []string) bool {
	sorted := slices.Sorted(slices.Values(names))
	return len(slices.Compact(sorted)) != len(names)
}

func quoteSchemaNames(names []string, separator string) string {
	quoted := make([]string, len(names))
	for i, name := range names {
		quoted[i] = constraintSchemaIdentifier(name)
	}
	return strings.Join(quoted, separator)
}
