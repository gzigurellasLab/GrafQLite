package boltserver

import (
	"slices"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
)

// catalogChanges are the commands on databases, aliases and servers in an explicit
// transaction. They run when it commits; until then it only checks them.
type catalogChanges struct {
	server   *Server // the one that will run them
	kinds    map[string]nameKind
	commands []*databaseCommand
	servers  map[string]bool // new names
}

// kindOfName tells what a name stands for after the commands.
func (c *catalogChanges) kindOfName(name string) nameKind {
	if kind, changed := c.kinds[c.server.manager.FoldName(name)]; changed {
		return kind
	}
	return c.server.expectedKindOfName(name)
}

func (c *catalogChanges) setKind(verb, name string, kind nameKind) {
	switch verb {
	case "CREATE":
		c.kinds[c.server.manager.FoldName(name)] = kind
	case "DROP":
		c.kinds[c.server.manager.FoldName(name)] = unusedName
	}
}

// add checks a command on a database, an alias or a server for the end of the
// transaction. It reports whether the text is one.
func (c *catalogChanges) add(text string, params cypher.Params) (result *cypher.Result, handled bool, err error) {
	if command, err := cypher.ParseServerCommand(text); command != nil || err != nil {
		if err == nil {
			result, err = c.addServerCommand(command, params)
		}
		return result, true, err
	}
	updates, handled, err := c.addCommand(text, params)
	return &cypher.Result{SystemUpdates: updates}, handled, err
}

// addServerCommand finds wrong names and options. The state of a server can
// still be a wrong one at the end of the transaction.
func (c *catalogChanges) addServerCommand(unresolved *cypher.ServerCommand, params cypher.Params) (*cypher.Result, error) {
	if c.server.manager == nil {
		return nil, errNoCatalog
	}
	command, err := resolveServerCommand(unresolved, params)
	if err != nil {
		return nil, err
	}
	switch command.Verb {
	case "ENABLE", "ALTER", "RENAME", "DROP":
		if name := command.names[0]; !c.servers[name] {
			if err := c.server.manager.CheckServer(command.Verb, name, command.options); err != nil {
				return nil, err
			}
		}
	}
	switch command.Verb {
	case "CREATE":
		c.servers[command.names[0]] = true
	case "RENAME":
		c.servers[command.newName] = true
	case "REALLOCATE", "DEALLOCATE":
		if len(c.servers) == 0 {
			return c.server.changeServers(&cypher.ServerCommand{Verb: command.Verb, Names: command.Names, DryRun: true}, params)
		}
		return &cypher.Result{}, nil
	}
	return &cypher.Result{SystemUpdates: 1}, nil
}

func (c *catalogChanges) addCommand(text string, params cypher.Params) (updates int, handled bool, err error) {
	if command, err := cypher.ParseDatabaseCommand(text); command != nil || err != nil {
		if err == nil {
			updates, err = c.addDatabaseCommand(command, params)
		}
		return updates, true, err
	}
	command, err := cypher.ParseAliasCommand(text)
	if command == nil || err != nil {
		return 0, err != nil, err
	}
	resolved, err := resolveAliasCommand(command, params)
	if err != nil {
		return 0, true, err
	}
	done, err := c.server.checkAliasCommand(resolved, c.kindOfName)
	if err == nil && !done {
		updates = c.server.aliasUpdates(resolved, c.kindOfName)
		c.setKind(command.Verb, resolved.name, databaseAlias)
	}
	return updates, true, err
}

func (c *catalogChanges) addDatabaseCommand(command *cypher.DatabaseCommand, params cypher.Params) (updates int, err error) {
	if c.server.manager == nil {
		return 0, errNoCatalog
	}
	resolved, err := resolveDatabaseCommand(command, params)
	if err != nil {
		return 0, err
	}
	if err := resolved.checkTopology(c.server.manager); err != nil {
		return 0, err
	}
	done, err := resolved.check(c.kindOfName)
	if done || err != nil {
		return 0, err
	}
	if err := resolved.checkLimit(c.server.manager, c.applyTo(c.server.manager.DatabaseStatuses())); err != nil {
		return 0, err
	}
	updates = c.server.databaseUpdates(resolved, c.kindOfName)
	kind := standardDatabase
	if command.Composite {
		kind = compositeDatabase
	}
	c.setKind(command.Verb, resolved.name, kind)
	c.commands = append(c.commands, resolved)
	return updates, nil
}

// applyTo changes the rows of SHOW DATABASES as the commands will do.
func (c *catalogChanges) applyTo(statuses []db.DatabaseStatus) []db.DatabaseStatus {
	for _, command := range c.commands {
		name := c.server.manager.FoldName(command.name)
		if command.Verb == "DROP" || command.Verb == "CREATE" {
			statuses = slices.DeleteFunc(statuses, func(status db.DatabaseStatus) bool { return status.Name == name })
		}
		switch command.Verb {
		case "DROP":
			continue
		case "CREATE":
			kind := c.kinds[name]
			statuses = append(statuses, db.DatabaseStatus{Name: name, Type: string(kind), RequestedStatus: "online", CurrentStatus: "creating", DefaultLanguage: defaultLanguageOf(command)})
			continue
		}
		for i := range statuses { // a cluster has a row for each copy
			status := &statuses[i]
			switch {
			case status.Name != name:
				continue
			case command.Verb == "START":
				status.RequestedStatus = "online"
			case command.Verb == "STOP":
				status.RequestedStatus = "offline"
			case command.Language != "":
				status.DefaultLanguage = defaultLanguageOf(command)
			}
			if command.Access != "" {
				status.ReadOnly = command.Access == "READ ONLY"
			}
		}
	}
	return statuses
}
