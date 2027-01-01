package db

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// CommandError is an error of a command with the code that Neo4j gives it.
type CommandError struct {
	Code, Message string
	status        *gqlstatus.Status
}

func (e *CommandError) Error() string { return e.Message }

// GQLStatus returns the status of the error, or nil if it has none.
func (e *CommandError) GQLStatus() *gqlstatus.Status { return e.status }

// NewCommandError returns an error with the status that describes it.
func NewCommandError(code, message string, status *gqlstatus.Status) *CommandError {
	return &CommandError{Code: code, Message: message, status: status}
}

func (e *CommandError) with(status *gqlstatus.Status) *CommandError {
	e.status = status
	return e
}

const (
	invalidArguments = "Neo.ClientError.General.InvalidArguments"
	argumentError    = "Neo.ClientError.Statement.ArgumentError"
)

func commandErrorf(code, format string, args ...any) *CommandError {
	return &CommandError{Code: code, Message: fmt.Sprintf(format, args...)}
}

// querySchemaCommand runs a query that creates or drops an index or a
// constraint.
func (d *DB) querySchemaCommand(query *cypher.Query, params cypher.Params) (*cypher.Result, error) {
	command, version, err := cypher.PrepareSchemaCommand(query, params)
	if err != nil {
		return nil, err
	}
	result, err := d.runSchemaCommand(command, version, params)
	if err == nil && query.Profile {
		result.Profile = cypher.SchemaCommandPlan(command, version)
	}
	return result, err
}

func (d *DB) runSchemaCommand(command *cypher.SchemaCommand, version string, params cypher.Params) (*cypher.Result, error) {
	if command.Named && strings.TrimSpace(command.Name) == "" {
		return nil, commandErrorf(argumentError, "Schema rule name cannot be the empty string or only contain whitespace.")
	}
	what, metric := "INDEX", "indexes"
	drop := func(name string, ifExists bool) (bool, error) { return d.dropIndex(command.Kind, name, ifExists) }
	if command.Constraint {
		what, metric, drop = "CONSTRAINT", "constraints", d.dropConstraint
	}
	if command.Drop {
		if err := d.authorizeSchemaChange(params, "DROP "+what); err != nil {
			return nil, err
		}
		dropped, err := drop(command.Name, command.Conditional)
		recordSchemaChange(params, metric+"Removed", dropped, err)
		return schemaDropResult(what, command.Name, dropped), err
	}
	if err := d.authorizeSchemaChange(params, "CREATE "+what); err != nil {
		return nil, err
	}
	config, provider, err := indexConfig(command, version, params)
	if err != nil {
		return nil, err
	}
	if err := checkRepeatedNames(command, version); err != nil {
		return nil, err
	}
	var existing string
	if command.Constraint {
		existing, err = d.createConstraint(command, version)
	} else {
		existing, err = d.createCommandIndex(command, version, config)
	}
	recordSchemaChange(params, metric+"Added", existing == "", err)
	result := &cypher.Result{}
	if provider {
		result.Statuses = append(result.Statuses, providerNotification())
	}
	if err == nil && existing != "" {
		result.Statuses = append(result.Statuses, schemaAlreadyExistsNotification(command.Statement(version), existing))
	}
	if version == "25" && command.Kind == "VECTOR" && config[vectorDimensions] == nil {
		result.Statuses = append(result.Statuses, dimensionsNotification())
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
		if standard := cypher.DefaultFulltextAnalyzer(); index.Analyzer == "" && standard != defaultFulltextAnalyzer {
			index.Analyzer = standard
		}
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

// checkRepeatedNames rejects the same label or property twice.
func checkRepeatedNames(command *cypher.SchemaCommand, version string) error {
	properties := append(slices.Clone(command.Properties), command.FilterProperties...)
	schema := ":" + quoteSchemaNames(command.Tokens, tokenSeparator(version)) + " {" + quoteSchemaNames(properties, ", ") + "}"
	if command.Relationship {
		schema = "()-[" + schema + "]-()"
	} else {
		schema = "(" + schema + ")"
	}
	what, status := "Index", "22N76"
	if command.Constraint {
		what, status = "Constraint", "22N75"
	}
	repeated := func(code, kind, name string) error {
		entry := indexEntry{entityType: "NODE", tokens: command.Tokens, properties: properties}
		if command.Relationship {
			entry.entityType = "RELATIONSHIP"
		}
		return commandErrorf(code, "%s on %s includes a %s more than once.", what, schema, kind).
			with(gqlstatus.New(status, entry.schema("|"), name))
	}
	if name, found := repeatedName(command.Tokens); found {
		return repeated("Neo.ClientError.Schema.RepeatedLabelInSchema", "label", name)
	}
	if name, found := repeatedName(properties); found {
		return repeated("Neo.ClientError.Schema.RepeatedPropertyInCompositeSchema", "property", name)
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

// repeatedName returns the first name that is there a second time.
func repeatedName(names []string) (string, bool) {
	for i, name := range names {
		if slices.Contains(names[:i], name) {
			return name, true
		}
	}
	return "", false
}

func quoteSchemaNames(names []string, separator string) string {
	quoted := make([]string, len(names))
	for i, name := range names {
		quoted[i] = constraintSchemaIdentifier(name)
	}
	return strings.Join(quoted, separator)
}
