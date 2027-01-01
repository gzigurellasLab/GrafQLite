package boltserver

import (
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
)

func serverCommandRequirement(command *cypher.ServerCommand) privilegeRequirement {
	object := " SERVER"
	if command.Verb == "REALLOCATE" || command.Verb == "DEALLOCATE" {
		object = " DATABASE"
	}
	return privilegeRequirement{Scope: "DBMS", Action: command.Verb + object}
}

// serverCommand is a command with the values of its parameters.
type serverCommand struct {
	*cypher.ServerCommand
	names            []string
	address, newName string
	options          map[string]any
}

func resolveServerCommand(command *cypher.ServerCommand, params cypher.Params) (resolved serverCommand, err error) {
	resolved = serverCommand{ServerCommand: command, names: make([]string, len(command.Names))}
	for i, name := range command.Names {
		if resolved.names[i], err = name.Value(params); err != nil {
			return resolved, err
		}
	}
	if resolved.options, err = command.Options(params); err == nil {
		resolved.options, err = readServerOptions(resolved.options)
	}
	if err == nil && command.Address != nil {
		resolved.address, err = command.Address.Value(params)
	}
	if err == nil && command.Verb == "RENAME" {
		resolved.newName, err = command.NewName.Value(params)
	}
	return resolved, err
}

// changeServers executes a command about servers, or about the databases on them.
func (s *Server) changeServers(unresolved *cypher.ServerCommand, params cypher.Params) (*cypher.Result, error) {
	if s.manager == nil {
		return nil, errNoCatalog
	}
	command, err := resolveServerCommand(unresolved, params)
	if err != nil {
		return nil, err
	}
	names, options := command.names, command.options
	switch command.Verb {
	case "REALLOCATE":
		return s.manager.ReallocateDatabases(command.DryRun)
	case "DEALLOCATE":
		return s.manager.DeallocateServers(names, command.DryRun)
	case "CREATE":
		if options != nil {
			_, err = s.manager.CreateServerWithOptions(names[0], options)
			break
		}
		_, err = s.manager.CreateServer(names[0], command.address)
	case "ENABLE":
		err = s.manager.EnableServer(names[0], options)
	case "ALTER":
		err = s.manager.AlterServer(names[0], options)
	case "RENAME":
		err = s.manager.RenameServer(names[0], command.newName)
	case "DROP":
		err = s.manager.DropServer(names[0])
	}
	if err != nil {
		return nil, err
	}
	result := &cypher.Result{}
	if command.Verb == "ENABLE" || command.Verb == "ALTER" {
		for _, tag := range s.manager.ServerTags(names[0]) {
			if db.DeprecatedServerTag(tag) {
				result.Statuses = append(result.Statuses, deprecatedServerTag(tag))
			}
		}
	}
	return result, nil
}

func deprecatedServerTag(tag string) map[string]any {
	quote := "'"
	if strings.Contains(tag, quote) {
		quote = `"`
	}
	description := "The server tag " + quote + tag + quote + " is deprecated. Expected a string of 1 to 63 characters without whitespace, control or format characters, quotation marks or commas."
	return administrationNotification("WARNING", "01N00", "Neo.ClientNotification.Statement.FeatureDeprecationWarning", "DEPRECATION",
		"This feature is deprecated and will be removed in future versions.", description, "warn: feature deprecated. "+description)
}
