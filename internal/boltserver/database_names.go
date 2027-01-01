package boltserver

import (
	"fmt"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
)

// nameKind is what the name of a database stands for.
type nameKind string

const (
	unusedName        nameKind = ""
	standardDatabase  nameKind = "standard"
	compositeDatabase nameKind = "composite"
	systemDatabase    nameKind = "system"
	databaseAlias     nameKind = "alias"
)

// kindOfName tells what a name stands for now.
func (s *Server) kindOfName(name string) nameKind {
	name = s.manager.FoldName(name)
	switch {
	case name == "system":
		return systemDatabase
	case s.manager.IsAlias(name):
		return databaseAlias
	case !s.manager.Exists(name):
		return unusedName
	case s.manager.IsCompositeDatabase(name):
		return compositeDatabase
	}
	return standardDatabase
}

// expectedKindOfName tells what a name stands for when the commands that
// already wait have run.
func (s *Server) expectedKindOfName(name string) nameKind {
	s.lifecycleMu.Lock()
	job, pending := s.lifecycleStates[s.manager.FoldName(name)]
	s.lifecycleMu.Unlock()
	switch {
	case !pending || job.state == "failed":
		return s.kindOfName(name)
	case job.state == "dropping":
		return unusedName
	}
	return nameKind(job.databaseType) // other commands need a database that exists
}

const (
	databaseNotFound  = "Neo.ClientError.Database.DatabaseNotFound"
	databaseFound     = "Neo.ClientError.Database.ExistingDatabaseFound"
	aliasFound        = "Neo.ClientError.Database.ExistingAliasFound"
	invalidArguments  = "Neo.ClientError.General.InvalidArguments"
	graphNotFound     = "42N00"
	graphAlreadyFound = "42N11"
)

var commandVerbs = map[string]string{"CREATE": "create", "DROP": "delete", "ALTER": "alter", "START": "start", "STOP": "stop"}

// nameError is the error of a command on a database or an alias. Its cause, if
// it has one, is about the name that the text in the command gives.
func nameError(verb, object, name, code, reason, cause string, text cypher.CommandText, causeName string) error {
	message := fmt.Sprintf("Failed to %s the specified %s '%s': %s", verb, object, strings.ToLower(name), reason)
	if cause == "" {
		return db.NewCommandError(code, message, nil)
	}
	status := gqlstatus.New("42001")
	last := status
	if parameter := text.Parameter(); parameter != "" {
		last = last.Because("42N51", parameter).Cause
	}
	last.Because(cause, strings.ToLower(causeName))
	return db.NewCommandError(code, message, status)
}

// checkAlias is check for a command on an alias. The target is nil if the
// command gives none or if it is on another server.
func checkAlias(command *cypher.AliasCommand, name string, target *string, kindOf func(name string) nameKind) (done bool, err error) {
	kind := kindOf(name)
	fail := func(code, reason, cause string, text cypher.CommandText, causeName string) error {
		return nameError(commandVerbs[command.Verb], "database alias", name, code, reason, cause, text, causeName)
	}
	switch {
	case command.Verb != "CREATE" && kind != databaseAlias:
		if command.Conditional {
			return true, nil
		}
		return false, fail(databaseNotFound, "Database alias does not exist.", graphNotFound, command.Name, name)
	case command.Verb == "CREATE" && kind == databaseAlias && command.Conditional:
		return true, nil
	case command.Verb == "CREATE" && kind != unusedName && (kind != databaseAlias || !command.Replace):
		return false, fail(aliasFound, "Database name or alias already exists.", graphAlreadyFound, command.Name, name)
	case target == nil:
		return false, nil
	}
	switch kindOf(*target) {
	case standardDatabase:
		return false, nil
	case compositeDatabase:
		err := fail(invalidArguments, "Database '"+strings.ToLower(*target)+"' is composite.", "", command.Name, "")
		return false, db.NewCommandError(invalidArguments, err.Error(), gqlstatus.New("42NA6"))
	case systemDatabase:
		return false, fail(invalidArguments, "Database 'system' cannot have aliases.", "", command.Name, "")
	}
	return false, fail(databaseNotFound, "Database '"+strings.ToLower(*target)+"' does not exist.", graphNotFound, *command.Target, *target)
}

// check returns the error that a command has because of the meaning of names.
// It also reports whether there is nothing to do, as IF EXISTS allows.
func (c *databaseCommand) check(kindOf func(name string) nameKind) (done bool, err error) {
	kind := kindOf(c.name)
	object := "database"
	if c.Composite {
		object = "composite database"
	}
	verb := commandVerbs[c.Verb]
	fail := func(code, reason, cause string) error {
		return nameError(verb, object, c.name, code, reason, cause, c.Name, c.name)
	}
	if c.Verb == "CREATE" {
		switch {
		case kind == unusedName:
			return false, nil
		case c.Conditional:
			return true, nil
		case kind == databaseAlias:
			return false, fail(databaseFound, "Database name or alias already exists.", graphAlreadyFound)
		case c.Replace && kind != systemDatabase:
			return false, nil
		}
		return false, fail(databaseFound, "Database already exists.", graphAlreadyFound)
	}
	missing := kind == unusedName || c.Verb == "DROP" && (kind == databaseAlias || c.Composite && kind != compositeDatabase)
	switch {
	case missing && c.Conditional:
		return true, nil
	case missing:
		return false, fail(databaseNotFound, "Database does not exist.", graphNotFound)
	case kind == systemDatabase && c.Verb == "DROP":
		return false, fail(invalidArguments, "The system database cannot be deleted.", "")
	case kind == systemDatabase && c.Verb != "ALTER":
		return false, fail(invalidArguments, "The system database cannot be "+map[string]string{"START": "started", "STOP": "stopped"}[c.Verb]+".", "")
	case kind == systemDatabase && !c.changesOnlyLanguage():
		return false, fail(invalidArguments, "Only the default language of the system database can be altered.", "")
	}
	return false, nil
}
