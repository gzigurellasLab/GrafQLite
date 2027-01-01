package boltserver

import (
	"cmp"
	"context"
	"fmt"
	"slices"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
)

// errNoCatalog is the error of a server with a single database file for the
// commands that need more.
var errNoCatalog error = &statementError{"Neo.ClientError.Statement.UnsupportedAdministrationCommand",
	"Unsupported administration command: this server has a single database file. To have several databases, serve a directory with gql serve-root.",
	gqlstatus.New("51N27", "The administration of several databases", "a server with a single database file")}

// databaseCommand is a command on a database with the values of its parameters.
type databaseCommand struct {
	*cypher.DatabaseCommand
	name                   string
	primaries, secondaries int            // -1 without a number
	options                map[string]any // without those that only CREATE uses
	seed                   db.Seed        // of a new database
	replica                *db.ReplicaSource
}

func resolveDatabaseCommand(command *cypher.DatabaseCommand, params cypher.Params) (*databaseCommand, error) {
	c := &databaseCommand{DatabaseCommand: command}
	var err error
	if c.name, err = command.Name.Value(params); err != nil {
		return nil, err
	}
	if c.primaries, c.secondaries, err = command.Topology(params); err != nil {
		return nil, err
	}
	if c.options, err = command.Options(params); err != nil {
		return nil, err
	}
	if c.Replica && !isCypher25(params) {
		return nil, newStatementError("Neo.ClientError.Statement.SyntaxError", "CREATE REPLICA DATABASE needs Cypher 25")
	}
	if c.Replica {
		c.replica, c.seed, err = readReplicaOptions(c.name, c.options)
		c.options = nil
	} else if c.Verb == "CREATE" {
		if c.Composite && len(c.options) > 0 {
			return nil, fmt.Errorf("a composite database has no options")
		}
		c.seed, c.options, err = readCreateOptions(c.name, c.options, isCypher25(params))
	} else {
		err = validateDatabaseOptions(c.options)
	}
	return c, err
}

// databaseCommandOf returns the command on a database that the query is, or nil.
func databaseCommandOf(query string) *cypher.DatabaseCommand {
	text, err := cypher.StripComments(query)
	if err != nil {
		return nil
	}
	_, text, _ = cypher.SplitPrefix(text)
	command, _ := cypher.ParseDatabaseCommand(text)
	return command
}

// changesOnlySettings reports whether a command only edits the configuration of
// a database in the catalog. NOWAIT skips waiting for a database to change its
// state. It does not defer the configuration, which every session must see once
// the statement returns.
func changesOnlySettings(command *cypher.DatabaseCommand) bool {
	return command.Verb == "ALTER" && command.Access == "" && !command.HasTopology()
}

func (c *databaseCommand) changesOnlyLanguage() bool {
	return changesOnlySettings(c.DatabaseCommand) && len(c.options) == 0 && len(c.Removed) == 0
}

// databaseCommandRequirements returns the privileges that a command on a
// database needs.
func databaseCommandRequirements(command *cypher.DatabaseCommand, params cypher.Params, manager *db.Manager) []privilegeRequirement {
	name, err := command.Name.Value(params)
	if err != nil {
		name = "*" // the command fails later
	}
	isComposite := manager != nil && manager.IsCompositeDatabase(name)
	var requirements []privilegeRequirement
	require := func(needed bool, scope, action, element string) {
		if needed {
			requirements = append(requirements, privilegeRequirement{Scope: scope, Action: action, Element: element})
		}
	}
	switch command.Verb {
	case "CREATE":
		require(!command.Composite, "DBMS", "CREATE DATABASE", "*")
		require(command.Composite, "DBMS", "CREATE COMPOSITE DATABASE", name)
		switch {
		case command.Replace && command.Composite:
			requirements = append(requirements, compositeReplacementDropRequirement(manager, name))
		case command.Replace && isComposite:
			require(true, "DBMS", "DROP COMPOSITE DATABASE", name)
		case command.Replace:
			require(true, "DBMS", "DROP DATABASE", "*")
		}
	case "DROP":
		require(command.Composite || isComposite, "DBMS", "DROP COMPOSITE DATABASE", name)
		require(!command.Composite && !isComposite, "DBMS", "DROP DATABASE", name)
		require(command.Cascade && !command.Composite, "DBMS", "DROP ALIAS", "")
	case "START", "STOP":
		require(true, "DATABASE", command.Verb, name)
	case "ALTER":
		if command.Conditional && changesOnlySettings(command) && command.Language == "" && manager != nil && !manager.HasDatabase(name) {
			return nil
		}
		require(command.Access != "", "DATABASE", "SET DATABASE ACCESS", name)
		require(command.HasTopology() || command.ChangesOptions(), "DATABASE", "ALTER DATABASE", name)
		require(command.Language != "" && !isComposite, "DATABASE", "SET DATABASE DEFAULT LANGUAGE", name)
		require(command.Language != "" && isComposite, "DATABASE", "ALTER COMPOSITE DATABASE", name)
	}
	return requirements
}

// changeDatabase executes a command on a database.
func (s *Server) changeDatabase(requester *connState, c *databaseCommand) error {
	if s.manager == nil {
		return errNoCatalog
	}
	if err := c.checkTopology(s.manager); err != nil {
		return err
	}
	if c.Verb != "CREATE" && !s.manager.Exists(c.name) && s.manager.HasDatabase(c.name) {
		c.name = s.manager.CanonicalName(c.name) // the other name of the default database
	}
	if done, err := c.check(s.kindOfName); done || err != nil {
		return err
	}
	switch c.Verb {
	case "CREATE":
		if err := c.checkLimit(s.manager, s.manager.DatabaseStatuses()); err != nil {
			return err
		}
		return s.createDatabase(c)
	case "DROP":
		if s.manager.IsCompositeDatabase(c.name) {
			return s.manager.DropComposite(c.name, c.Cascade)
		}
		return s.manager.DropWithOptions(c.name, c.Cascade, c.Data)
	case "START":
		return s.manager.Start(c.name, requesterBearerToken(requester))
	case "STOP":
		return s.manager.Stop(c.name, requesterBearerToken(requester))
	}
	return s.alterDatabase(c)
}

// checkTopology returns an error if only a cluster can do the command.
func (c *databaseCommand) checkTopology(manager *db.Manager) error {
	if c.primaries >= 0 && c.primaries != 1 && !manager.InCluster() {
		return fmt.Errorf("requested database topology requires %d primary allocation(s); this runtime supports one primary", c.primaries)
	}
	return nil
}

// checkLimit returns an error if the command adds a database to these ones, and
// the server cannot have more. The system database counts too.
func (c *databaseCommand) checkLimit(manager *db.Manager, databases []db.DatabaseStatus) error {
	name := manager.FoldName(c.name)
	exists := slices.ContainsFunc(databases, func(status db.DatabaseStatus) bool { return status.Name == name })
	if c.Verb != "CREATE" || exists || countDatabases(databases)+1 < cypher.MaximumDatabases() {
		return nil
	}
	return db.NewCommandError("Neo.DatabaseError.Database.DatabaseLimitReached",
		"Failed to create the specified database '"+name+"':  The total limit of databases is already reached. To create more you need to either drop databases or change the limit via the config setting 'dbms.max_databases'",
		gqlstatus.New("51N66").Because("51N55", name, "dbms.max_databases"))
}

// countDatabases counts a database with several copies once.
func countDatabases(databases []db.DatabaseStatus) int {
	names := map[string]bool{}
	for _, database := range databases {
		names[database.Name] = true
	}
	return len(names)
}

func validateDatabaseOptions(options map[string]any) error {
	for option, value := range options {
		if err := db.ValidateDatabaseOption(option, value); err != nil {
			return err
		}
	}
	return nil
}

// createInCluster creates a database, in place of an older one if the command
// says so.
func (s *Server) createInCluster(c *databaseCommand) error {
	if c.Replace && c.seed.Server != "" {
		return argumentError("Failed to create the specified database '%s': the option 'existingDataSeedServer' is not possible with CREATE OR REPLACE DATABASE.", c.name)
	}
	if c.seed.Options.Secret != "" { // the catalogs of all servers would have them
		return argumentError("Failed to create the specified database '%s': the option 'seedCredentials' is not possible in a cluster. Give the servers credentials in their environment.", c.name)
	}
	if c.Replace && s.manager.IsCompositeDatabase(c.name) {
		if err := s.manager.DropComposite(c.name, true); err != nil {
			return err
		}
	}
	if c.replica != nil && (c.replica.PullURI == "" || c.seed.Upstream) {
		if err := s.manager.CheckReplicaSource(context.Background(), *c.replica); err != nil {
			return argumentError("Failed to create the specified database '%s': %v.", c.name, err)
		}
	}
	_, primaries, secondaries, _, _, _ := s.manager.TopologyGraphConfig()
	if c.HasTopology() {
		primaries, secondaries = max(c.primaries, 1), max(c.secondaries, 0)
		if c.primaries == 0 {
			primaries = 0 // an error
		}
	}
	return s.manager.CreateInCluster(db.ClusterCreation{
		Name: c.name, Primaries: primaries, Secondaries: secondaries, Language: defaultLanguageOf(c), Options: c.options, Seed: c.seed, Replica: c.replica, Replace: c.Replace,
	})
}

func (s *Server) createDatabase(c *databaseCommand) error {
	if s.manager.InCluster() && !c.Composite {
		return s.createInCluster(c)
	}
	if c.seed.Server != "" {
		return argumentError("Failed to create the specified database '%s': the option 'existingDataSeedServer' needs a cluster.", c.name)
	}
	if c.Replica {
		return argumentError("Failed to create the specified database '%s': a replica of a database in another cluster needs a cluster.", c.name)
	}
	if c.seed.URI != "" {
		archive, remove, err := s.manager.FetchArchive(context.Background(), c.name, c.seed)
		if err != nil {
			return err
		}
		defer remove()
		if err := s.manager.ValidateSeedArchive(archive); err != nil {
			return err
		}
		c.seed.URI = archive
	}
	if c.Replace && s.manager.Exists(c.name) {
		if err := s.dropReplacedDatabase(c.name); err != nil {
			return err
		}
	}
	var err error
	switch {
	case c.Composite:
		err = s.manager.CreateComposite(c.name)
	case c.seed.URI != "":
		err = s.manager.CreateFromArchive(c.name, c.seed.URI)
	default:
		err = s.manager.Create(c.name)
	}
	if err != nil {
		return err
	}
	if err := s.configureNewDatabase(c); err != nil {
		if c.Composite {
			_ = s.manager.DropComposite(c.name, true)
		} else {
			_ = s.manager.Drop(c.name)
		}
		return err
	}
	return nil
}

func (s *Server) dropReplacedDatabase(name string) error {
	if s.manager.IsCompositeDatabase(name) {
		return s.manager.DropComposite(name, true)
	}
	return s.manager.DropWithAliasCascade(name, true)
}

// defaultLanguageOf returns the default language that a command gives a
// database, or "".
func defaultLanguageOf(c *databaseCommand) string {
	language := c.Language
	if c.Verb == "CREATE" {
		language = cmp.Or(language, cypher.DefaultLanguage())
	}
	if language == "" {
		return ""
	}
	return "CYPHER " + language
}

func (s *Server) configureNewDatabase(c *databaseCommand) error {
	if language := defaultLanguageOf(c); language != "" {
		if err := s.manager.SetDefaultLanguage(c.name, language); err != nil {
			return err
		}
	}
	if c.Composite {
		return nil
	}
	for option, value := range c.options {
		if err := s.manager.SetDatabaseOption(c.name, option, value); err != nil {
			return err
		}
	}
	secondaries := max(c.secondaries, 0)
	if !c.HasTopology() {
		_, _, secondaries, _, _, _ = s.manager.TopologyGraphConfig()
	}
	if !c.HasTopology() && secondaries == 0 {
		return nil
	}
	if _, err := s.manager.ReallocateDatabase(c.name, false); err != nil {
		return err
	}
	if secondaries == 0 {
		return nil
	}
	return s.manager.AddSecondaryReplicas(c.name, secondaries)
}

func (s *Server) alterDatabase(c *databaseCommand) error {
	if c.Access != "" {
		if err := s.manager.SetAccess(c.name, c.Access == "READ ONLY"); err != nil {
			return err
		}
	}
	if c.HasTopology() {
		if err := s.manager.SetDatabaseTopology(c.name, cmp.Or(max(c.primaries, 0), 1), max(c.secondaries, 0)); err != nil {
			return err
		}
	}
	for option, value := range c.options {
		if err := s.manager.SetDatabaseOption(c.name, option, value); err != nil {
			return err
		}
	}
	for _, option := range c.Removed {
		if err := s.manager.RemoveDatabaseOption(c.name, option); err != nil {
			return err
		}
	}
	if c.Language != "" {
		return s.manager.SetDefaultLanguage(c.name, "CYPHER "+c.Language)
	}
	return nil
}
