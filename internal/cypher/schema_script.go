package cypher

import (
	"errors"
	"fmt"
	"strings"
)

// SchemaScript returns the commands of a script with semicolons between them. For
// a new database these create indexes and constraints, or set the graph type. For
// one that changes they can drop something too, which drops has, or change the
// graph type. CYPHER 5 or CYPHER 25 before a command is also for the commands
// after it.
func SchemaScript(script string, changes bool) (drops, commands []string, err error) {
	tokens, err := lex(script)
	if err != nil {
		return nil, nil, fmt.Errorf("%s: %w", script, err)
	}
	version := ""
	for len(tokens) > 0 {
		var command []token
		for len(tokens) > 0 {
			next := tokens[0]
			tokens = tokens[1:]
			if next.kind == tEOF || next.kind == tSemi {
				break
			}
			command = append(command, next)
		}
		if len(command) > 2 && strings.EqualFold(command[0].text, "cypher") && (command[1].text == "5" || command[1].text == "25") {
			version, command = "CYPHER "+command[1].text+" ", command[2:]
		}
		if len(command) == 0 {
			continue
		}
		text := script[command[0].start:command[len(command)-1].end]
		drop, err := readSchemaCommand(text, version, changes)
		switch {
		case err != nil:
			return nil, nil, fmt.Errorf("%s: %w", text, err)
		case drop:
			drops = append(drops, version+text)
		default:
			commands = append(commands, version+text)
		}
	}
	return drops, commands, nil
}

func readSchemaCommand(text, version string, changes bool) (drop bool, err error) {
	graphType, err := ParseGraphTypeCommand(text)
	if err != nil {
		return false, err
	}
	if graphType != nil && (graphType.Action != "SET") == changes {
		return graphType.Action == "DROP", nil
	}
	if graphType == nil {
		query, err := Parse(version + text)
		if err != nil {
			return false, err
		}
		if command := query.SchemaCommand(); command != nil && (changes || !command.Drop) {
			return command.Drop, nil
		}
	}
	if changes {
		return false, errors.New("the schema of an incremental import can only have CREATE and DROP for indexes and constraints, and ALTER CURRENT GRAPH TYPE with ADD, DROP, or ALTER")
	}
	return false, errors.New("a schema can only have CREATE INDEX, CREATE CONSTRAINT, and ALTER CURRENT GRAPH TYPE SET")
}
