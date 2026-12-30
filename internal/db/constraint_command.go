package db

import (
	"fmt"
	"slices"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
)

var constraintKinds = map[string]string{
	"UNIQUE": "_UNIQUENESS", "KEY": "_KEY", "NOT NULL": "_PROPERTY_EXISTENCE", "TYPED": "_PROPERTY_TYPE",
}

// constraintOf returns the constraint that a command creates.
func constraintOf(command *cypher.SchemaCommand) uniqueConstraint {
	constraint := uniqueConstraint{Name: command.Name, Label: command.Tokens[0], Kind: "NODE" + constraintKinds[command.Kind]}
	if command.Relationship {
		constraint.EntityType, constraint.Kind = "RELATIONSHIP", "RELATIONSHIP"+constraintKinds[command.Kind]
	}
	switch command.Kind {
	case "UNIQUE", "KEY":
		constraint.Properties = command.Properties
	case "TYPED":
		constraint.ValueType = command.PropertyType
		constraint.Required = strings.HasSuffix(command.PropertyType, " NOT NULL")
		fallthrough
	default:
		constraint.Property = command.Properties[0]
	}
	return constraint
}

// commandKind returns the kind of the command that creates the constraint.
func (c uniqueConstraint) commandKind() string {
	for command, kind := range constraintKinds {
		if strings.HasSuffix(normalizedConstraintKind(c.Kind), kind) {
			return command
		}
	}
	return ""
}

// statement writes the command that creates the constraint.
func (c uniqueConstraint) statement(version string) string {
	command := cypher.SchemaCommand{
		Constraint: true, Kind: c.commandKind(), Name: c.Name, Named: true, Relationship: c.EntityType == "RELATIONSHIP",
		Tokens: []string{c.Label}, Properties: constraintProperties(c), PropertyType: c.ValueType,
	}
	return command.Statement(version)
}

func (c uniqueConstraint) schema() string {
	return indexEntry{entityType: c.EntityType, tokens: []string{c.Label}, properties: constraintProperties(c)}.schema("")
}

// ownsIndex reports whether the constraint needs an index of its own.
func (c uniqueConstraint) ownsIndex() bool {
	kind := c.commandKind()
	return kind == "UNIQUE" || kind == "KEY"
}

// allConstraints lists the constraints, also those that the graph type names.
// The caller holds constraintsMu.
func (d *DB) allConstraints() []uniqueConstraint {
	constraints := slices.Clone(d.constraints)
	for _, existing := range d.graphType.Constraints {
		constraint := uniqueConstraint{
			Name: existing.Name, EntityType: existing.EntityType, Label: existing.Element, Properties: existing.Properties,
		}
		kind := "TYPED"
		switch {
		case existing.Key:
			kind = "KEY"
		case existing.Unique:
			kind = "UNIQUE"
		case existing.Required:
			kind = "NOT NULL"
		default:
			constraint.ValueType = existing.Type
		}
		constraint.Kind = normalizedConstraintEntity(existing.EntityType) + constraintKinds[kind]
		constraints = append(constraints, constraint)
	}
	return constraints
}

// describe writes the constraint as error messages show it. The head and the
// tail go around the type and the schema.
func (c uniqueConstraint) describe(head, tail, version string) string {
	entity, kind := normalizedConstraintEntity(c.EntityType), c.commandKind()
	name := map[string]string{
		"UNIQUE": " PROPERTY UNIQUENESS", "KEY": " KEY", "NOT NULL": " PROPERTY EXISTENCE", "TYPED": " PROPERTY TYPE",
	}[kind]
	name = entity + name
	if version == "25" {
		dependence := "INDEPENDENT"
		if c.ownsIndex() {
			dependence = "UNDESIGNATED"
		}
		tail += ", graphTypeDependence='" + dependence + "'"
	} else if kind == "UNIQUE" {
		name = strings.TrimPrefix(strings.Replace(name, " PROPERTY", "", 1), "NODE ")
	}
	if c.ValueType != "" {
		tail += ", propertyType=" + c.ValueType
	}
	return fmt.Sprintf("Constraint( %stype='%s', schema=%s%s )", head, name, c.schema(), tail)
}

// describeConstraint describes the constraint with this position in the list.
func (d *DB) describeConstraint(c uniqueConstraint, position int, version string) string {
	ownedIndex := ""
	if c.ownsIndex() {
		index := slices.IndexFunc(d.indexEntries(), func(entry indexEntry) bool { return entry.owner != nil && entry.name == c.Name })
		ownedIndex = fmt.Sprintf(", ownedIndex=%d", index)
	}
	return c.describe(fmt.Sprintf("id=%d, name='%s', ", position, c.Name), ownedIndex, version)
}

// constraintConflict looks for what prevents the creation of a constraint. With
// IF NOT EXISTS an equal constraint or one with the same name is no error, and
// the result is the command that creates it. The caller holds constraintsMu.
func (d *DB) constraintConflict(wanted uniqueConstraint, ifNotExists bool, version string) (existing string, err error) {
	constraints, indexes := d.allConstraints(), d.indexEntries()
	sameName := func(c uniqueConstraint) bool { return c.Name == wanted.Name }
	onSameSchema := func(c uniqueConstraint) bool {
		return normalizedConstraintEntity(c.EntityType) == normalizedConstraintEntity(wanted.EntityType) &&
			c.Label == wanted.Label && slices.Equal(constraintProperties(c), constraintProperties(wanted))
	}
	equal := func(c uniqueConstraint) bool {
		return onSameSchema(c) && c.commandKind() == wanted.commandKind() && normalizeGraphTypeName(c.ValueType) == normalizeGraphTypeName(wanted.ValueType)
	}
	named, similar := slices.IndexFunc(constraints, sameName), slices.IndexFunc(constraints, equal)
	if ifNotExists && similar >= 0 {
		return constraints[similar].statement(version), nil
	}
	if ifNotExists && named >= 0 {
		return constraints[named].statement(version), nil
	}
	if slices.ContainsFunc(indexes, func(index indexEntry) bool { return index.name == wanted.Name && index.owner == nil }) {
		return "", commandErrorf(indexNameTaken, "There already exists an index called '%s'.", wanted.Name).with(gqlstatus.New("22N71", wanted.Name))
	}
	if named >= 0 {
		if equal(constraints[named]) {
			return "", commandErrorf(equivalentSchema, "An equivalent constraint already exists, '%s'.",
				d.describeConstraint(constraints[named], named, version)).with(gqlstatus.New("22N65", wanted.Name))
		}
		return "", commandErrorf(constraintNameTaken, "There already exists a constraint called '%s'.", wanted.Name).with(gqlstatus.New("22N67", wanted.Name))
	}
	if similar >= 0 {
		description := d.describeConstraint(constraints[similar], similar, version)
		return "", commandErrorf(constraintExists, "Constraint already exists: %s", description).with(gqlstatus.New("22N65", description))
	}
	// A property cannot be both unique and a key, nor have two types.
	conflicting := slices.IndexFunc(constraints, func(c uniqueConstraint) bool {
		return onSameSchema(c) && (c.ownsIndex() && wanted.ownsIndex() || c.commandKind() == "TYPED" && wanted.commandKind() == "TYPED")
	})
	if conflicting >= 0 {
		problem := "Constraint already exists"
		if version == "25" {
			problem = "Conflicting constraint already exists"
		}
		description := d.describeConstraint(constraints[conflicting], conflicting, version)
		return "", commandErrorf(constraintExists, "%s: %s", problem, description).with(gqlstatus.New("22N66", description))
	}
	index := indexEntry{
		kind: "RANGE", entityType: normalizedConstraintEntity(wanted.EntityType), tokens: []string{wanted.Label}, properties: constraintProperties(wanted),
	}
	if wanted.ownsIndex() && slices.ContainsFunc(indexes, index.sameSchema) {
		return "", commandErrorf(indexExists, "There already exists an index %s. A constraint cannot be created until the index has been dropped.", wanted.schema()).
			with(gqlstatus.New("22N73", index.schema("|")))
	}
	return "", nil
}

func (d *DB) createConstraint(command *cypher.SchemaCommand, version string) (existing string, err error) {
	wanted := constraintOf(command)
	if !command.Named {
		wanted.Name = generatedConstraintName(wanted)
	}
	d.constraintsMu.Lock()
	defer d.constraintsMu.Unlock()
	if existing, err := d.constraintConflict(wanted, command.Conditional, version); existing != "" || err != nil {
		return existing, err
	}
	next := append(slices.Clone(d.constraints), wanted)
	if err := validateGraphTypeConstraintBindings(d.graphType, next); err != nil {
		return "", err
	}
	if err := validateNewConstraint(d.ds.Graph(), wanted, version); err != nil {
		return "", err
	}
	return "", d.setConstraints(next)
}

func (d *DB) setConstraints(constraints []uniqueConstraint) error {
	if err := persistConstraintsTo(d.schemaStore, constraints); err != nil {
		return err
	}
	d.constraints = constraints
	d.catalog.SetPropertyIndexes(propertyIndexesForCatalog(d.indexes, constraints))
	return nil
}

const constraintDropFailed = "Neo.DatabaseError.Schema.ConstraintDropFailed"

// dropConstraint drops a constraint and reports whether there was one.
func (d *DB) dropConstraint(name string, ifExists bool) (bool, error) {
	if dropped, err := d.dropNamedGraphTypeConstraint(name); dropped {
		return true, err
	}
	d.constraintsMu.Lock()
	defer d.constraintsMu.Unlock()
	next := slices.DeleteFunc(slices.Clone(d.constraints), func(c uniqueConstraint) bool { return c.Name == name })
	if len(next) != len(d.constraints) {
		return true, d.setConstraints(next)
	}
	if ifExists {
		return false, nil
	}
	return false, commandErrorf(constraintDropFailed, "Unable to drop constraint `%s`: No such constraint %s.", name, name).
		with(gqlstatus.New("50N12", name).Because("22N64", name))
}
