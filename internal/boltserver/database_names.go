package boltserver

import (
	"fmt"
	"strings"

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
	invalidArguments  = "Neo.ClientError.General.InvalidArguments"
	graphNotFound     = "42N00"
	graphAlreadyFound = "42N11"
)

// check returns the error that a command has because of the meaning of names.
// It also reports whether there is nothing to do, as IF EXISTS allows.
func (c *databaseCommand) check(kindOf func(name string) nameKind) (done bool, err error) {
	kind := kindOf(c.name)
	object := "database"
	if c.Composite {
		object = "composite database"
	}
	verb := map[string]string{"CREATE": "create", "DROP": "delete", "ALTER": "alter", "START": "start", "STOP": "stop"}[c.Verb]
	fail := func(code, reason, cause string) error {
		message := fmt.Sprintf("Failed to %s the specified %s '%s': %s", verb, object, strings.ToLower(c.name), reason)
		if cause == "" {
			return db.NewCommandError(code, message, nil)
		}
		status := gqlstatus.New("42001")
		last := status
		if parameter := c.Name.Parameter(); parameter != "" {
			last = last.Because("42N51", parameter).Cause
		}
		last.Because(cause, strings.ToLower(c.name))
		return db.NewCommandError(code, message, status)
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
	}
	return false, nil
}
