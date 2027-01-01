package boltserver

import (
	"fmt"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
)

func serverCommandRequirement(command *cypher.ServerCommand) privilegeRequirement {
	object := " SERVER"
	if command.Verb == "REALLOCATE" || command.Verb == "DEALLOCATE" {
		object = " DATABASE"
	}
	return privilegeRequirement{Scope: "DBMS", Action: command.Verb + object}
}

// changeServers executes a command about servers, or about the databases on them.
func (s *Server) changeServers(command *cypher.ServerCommand, params cypher.Params) (*cypher.Result, error) {
	if s.manager == nil {
		return nil, fmt.Errorf("server topology requires a catalog server")
	}
	names := make([]string, len(command.Names))
	for i, name := range command.Names {
		var err error
		if names[i], err = name.Value(params); err != nil {
			return nil, err
		}
	}
	options, err := command.Options(params)
	if err == nil {
		options, err = readServerOptions(options)
	}
	if err != nil {
		return nil, err
	}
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
		address := ""
		if command.Address != nil {
			if address, err = command.Address.Value(params); err != nil {
				return nil, err
			}
		}
		_, err = s.manager.CreateServer(names[0], address)
	case "ENABLE":
		err = s.manager.EnableServer(names[0], options)
	case "ALTER":
		err = s.manager.AlterServer(names[0], options)
	case "RENAME":
		var newName string
		if newName, err = command.NewName.Value(params); err == nil {
			err = s.manager.RenameServer(names[0], newName)
		}
	case "DROP":
		err = s.manager.DropServer(names[0])
	}
	if err != nil {
		return nil, err
	}
	return &cypher.Result{}, nil
}
