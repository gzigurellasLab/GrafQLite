package cypher

import (
	"fmt"
	"strings"
)

// SchemaScript returns the commands of a script with semicolons between them,
// which create indexes and constraints or set the graph type. CYPHER 5 or
// CYPHER 25 before a command is also for the commands after it.
func SchemaScript(script string) ([]string, error) {
	tokens, err := lex(script)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", script, err)
	}
	var commands []string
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
		if err := checkSchemaScript(text, version); err != nil {
			return nil, fmt.Errorf("%s: %w", text, err)
		}
		commands = append(commands, version+text)
	}
	return commands, nil
}

func checkSchemaScript(text, version string) error {
	graphType, err := ParseGraphTypeCommand(text)
	if err != nil {
		return err
	}
	if graphType != nil && graphType.Action == "SET" {
		return nil
	}
	if graphType == nil {
		query, err := Parse(version + text)
		if err != nil {
			return err
		}
		if command := query.SchemaCommand(); command != nil && !command.Drop {
			return nil
		}
	}
	return fmt.Errorf("a schema can only have CREATE INDEX, CREATE CONSTRAINT, and ALTER CURRENT GRAPH TYPE SET")
}
