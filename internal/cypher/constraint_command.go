package cypher

import (
	"fmt"
	"strings"
)

const oldConstraintSyntax = "Invalid constraint syntax, "

// unexpectedIn is the error for the next token where Cypher 5 allows a keyword
// of the old syntax that Cypher 25 does not have.
func (p *parser) unexpectedIn(cypher5, cypher25 string) error {
	return &versionedError{p.unexpected(cypher5), p.unexpected(cypher25)}
}

func (p *parser) parseCreateConstraint(c *SchemaCommand, replace bool) (err error) {
	p.pos++ // CONSTRAINT
	if p.wordAt(0, "on") && p.peekN(1).kind == tLParen {
		at := p.sourceOffset(p.pos)
		p.pos++
		return p.parseOldConstraint(at, p.unexpected("'IF NOT EXISTS' or 'FOR'"))
	}
	if !p.atName(0) && !p.at(tParam) {
		const expected = "a graph pattern, a parameter, an identifier, 'IF NOT EXISTS'"
		return p.unexpectedIn(expected+", 'FOR' or 'ON'", expected+" or 'FOR'")
	}
	if err := p.parseSchemaName(c, ""); err != nil {
		return err
	}
	expected5, expected25 := "'IF NOT EXISTS', 'FOR' or 'ON'", "'IF NOT EXISTS' or 'FOR'"
	if err := p.parseIfNotExists(c); err != nil {
		return err
	}
	if c.Conditional {
		expected5, expected25 = "'FOR' or 'ON'", "'FOR'"
	}
	if p.wordAt(0, "on") {
		invalid := p.unexpected(expected25)
		at := p.sourceOffset(p.pos)
		p.pos++
		return p.parseOldConstraint(at, invalid)
	}
	if !p.takeWords("for") {
		return p.unexpectedIn(expected5, expected25)
	}
	if c.Variable, err = p.parseSchemaPattern(c); err != nil {
		return err
	}
	if p.wordAt(0, "assert") {
		return &versionedError{
			oldSyntax(p.sourceOffset(p.pos), oldConstraintSyntax+"FOR should not be used in combination with ASSERT. Replace ASSERT with REQUIRE."),
			p.unexpected("'REQUIRE'"),
		}
	}
	if !p.takeWords("require") {
		return p.unexpectedIn("'ASSERT' or 'REQUIRE'", "'REQUIRE'")
	}
	if p.at(tLParen) && !p.atName(1) {
		p.pos++
		return p.unexpected("a variable name")
	}
	if c.Properties, err = p.parseIndexedProperties(c, c.Variable); err != nil {
		return err
	}
	if err := p.parseRequirement(c); err != nil {
		return err
	}
	if err := p.parseSchemaOptions(c); err != nil {
		return err
	}
	if replace {
		c.rejectReplace(c.Subject("5", true), c.Subject("25", true))
	}
	return p.endOfSchemaCommand(c)
}

// parseRequirement reads what the constraint requires of the properties.
func (p *parser) parseRequirement(c *SchemaCommand) error {
	switch {
	case p.takeTypeColons():
		c.Kind = "TYPED"
	case !p.takeWords("is"):
		return p.unexpected("'::' or 'IS'")
	case p.takeTypeColons(), p.takeWords("typed"):
		c.Kind = "TYPED"
	case p.takeWords("not"):
		if !p.takeWords("null") {
			return p.unexpected("'NULL'")
		}
		c.Kind = "NOT NULL"
	case p.wordAt(0, "key"), p.wordAt(0, "unique"):
		c.Kind = strings.ToUpper(p.next().text)
	case p.wordAt(0, "node"), p.wordAt(0, "rel"), p.wordAt(0, "relationship"):
		entity, other := "NODE", "relationship"
		if !p.takeWords("node") {
			entity, other = "RELATIONSHIP", "node"
			p.pos++
		}
		if !p.wordAt(0, "key") && !p.wordAt(0, "unique") {
			return p.unexpected("'KEY' or 'UNIQUE'")
		}
		c.Kind = strings.ToUpper(p.next().text)
		if c.Relationship != (entity == "RELATIONSHIP") {
			c.wrongKind(wrongPattern(c, entity+" "+c.Kind, other))
		}
		return nil
	default:
		return p.unexpected("'::', 'KEY', 'NODE', 'NOT NULL', 'REL', 'RELATIONSHIP', 'TYPED' or 'UNIQUE'")
	}
	if c.Kind == "TYPED" {
		if err := p.takePropertyType(c); err != nil {
			return err
		}
	}
	if c.Kind == "TYPED" || c.Kind == "NOT NULL" {
		c.needsOneProperty()
	}
	return nil
}

func (c *SchemaCommand) needsOneProperty() {
	if len(c.Properties) > 1 {
		c.wrongKind(errorAt(c.places.secondDot, "42N16", []any{"property 'IS " + c.Kind + "' constraints"},
			"Constraint type 'IS "+c.Kind+"' does not allow multiple properties"))
	}
}

// wrongPattern is the error for a constraint of nodes on relationships, or the
// reverse. The entity is that of the pattern.
func wrongPattern(c *SchemaCommand, kind, entity string) error {
	valid := "node"
	if entity == valid {
		valid = "relationship"
	}
	return errorAt(c.places.pattern, "22N04", []any{entity + " pattern", "IS " + kind, "'" + valid + " patterns'"},
		fmt.Sprintf("'IS %s' does not allow %s patterns", kind, entity))
}

func (p *parser) takeTypeColons() bool {
	if !p.at(tColon) || p.peekN(1).kind != tColon || p.peek().end != p.peekN(1).start {
		return false
	}
	p.pos += 2
	return true
}

// parseOldConstraint reads what follows ON to tell how to write it now. The
// other error is that of Cypher 25, which does not know the syntax at all.
func (p *parser) parseOldConstraint(at sourceOffset, cypher25 error) error {
	message := "ON should not be used in combination with REQUIRE. Replace ON with FOR."
	if _, err := p.parseSchemaPattern(&SchemaCommand{}); err != nil {
		return &versionedError{err, cypher25}
	}
	if p.takeWords("assert") {
		message = "ON and ASSERT should not be used. Replace ON with FOR and ASSERT with REQUIRE."
		if p.atExists() {
			message = "ON and ASSERT EXISTS should not be used. Replace ON with FOR and ASSERT EXISTS with REQUIRE ... IS NOT NULL."
		}
	} else if !p.wordAt(0, "require") {
		return &versionedError{p.unexpected("'ASSERT' or 'REQUIRE'"), cypher25}
	}
	return &versionedError{oldSyntax(at, oldConstraintSyntax+message), cypher25}
}

func (p *parser) atExists() bool { return p.wordAt(0, "exists") && p.peekN(1).kind == tLParen }

func (p *parser) parseDropConstraint(c *SchemaCommand) error {
	if p.wordAt(0, "on") && p.peekN(1).kind == tLParen {
		p.pos++
		cypher25 := p.unexpected("'IF EXISTS' or <EOF>")
		return &versionedError{p.oldConstraintDrop(), cypher25}
	}
	if !p.atName(0) && !p.at(tParam) {
		return p.unexpectedIn("a parameter, an identifier or 'ON'", "a parameter or an identifier")
	}
	return p.parseDroppedName(c)
}

// oldConstraintDrop is the error for DROP CONSTRAINT ON.
func (p *parser) oldConstraintDrop() error {
	at := p.sourceOffset(p.pos - 2)
	c := &SchemaCommand{}
	variable, err := p.parseSchemaPattern(c)
	if err != nil {
		return err
	}
	if !p.takeWords("assert") {
		return p.unexpected("'ASSERT'")
	}
	kind := "Node property existence"
	if p.atExists() {
		if c.Relationship {
			kind = "Relationship property existence"
		}
	} else {
		if _, err := p.parseIndexedProperties(c, variable); err != nil {
			return err
		}
		if !p.takeWords("is") {
			return p.unexpected("'IS'")
		}
		switch {
		case p.takeWords("not", "null"):
			return oldSyntax(at, "Unsupported drop constraint command: Please delete the constraint by name instead")
		case p.takeWords("unique"):
			kind = "Uniqueness"
		case p.takeWords("node", "key"):
			kind = "Node key"
		default:
			return p.unexpected("'NODE KEY', 'NOT NULL' or 'UNIQUE'")
		}
		if c.Relationship {
			return wrongPattern(c, map[string]string{"Uniqueness": "NODE UNIQUE", "Node key": "NODE KEY"}[kind], "relationship")
		}
	}
	return oldSyntax(at, kind+" constraints cannot be dropped by schema, please drop by name instead: DROP CONSTRAINT constraint_name. The constraint name can be found using SHOW CONSTRAINTS.")
}
