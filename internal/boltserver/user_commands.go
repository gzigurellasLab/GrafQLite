package boltserver

import (
	"fmt"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
)

// userCommandRequirements returns the privileges that a command on users needs.
// Changing the own password needs none.
func userCommandRequirements(command *cypher.UserCommand) []privilegeRequirement {
	var requirements []privilegeRequirement
	require := func(needed bool, action string) {
		if needed {
			requirements = append(requirements, privilegeRequirement{Scope: "DBMS", Action: action})
		}
	}
	hasPassword := command.Password != nil || command.ChangeRequired != nil
	single := command.Verb == "ALTER" && !command.Several
	require(command.Verb == "CREATE", "CREATE USER")
	require(command.Verb == "DROP" || command.Replace, "DROP USER")
	require(command.Verb == "RENAME", "RENAME USER")
	require(command.Several, "ALTER USER")
	require(single && hasPassword && !command.NativeAuth, "SET PASSWORDS")
	require(single && (command.NativeAuth || len(command.Auth) > 0 || command.RemovesAuth()), "SET AUTH")
	require(single && command.Suspended != nil, "SET USER STATUS")
	require(single && (command.HomeDatabase != nil || command.RemoveHome), "SET USER HOME DATABASE")
	require(len(command.Tags) > 0, "SET USER METADATA")
	return requirements
}

// passwordValue is a password that a command sets, or its hash.
type passwordValue struct{ text, version, hash, salt string }

// check applies Neo4j's password policy. A password given in encrypted form
// cannot be checked.
func (p *passwordValue) check() error {
	if p.hash != "" {
		return nil
	}
	return validateNewPassword(p.text)
}

func (p *passwordValue) setOn(user *User) {
	user.Password, user.PasswordVersion, user.PasswordHash, user.PasswordSalt = "", p.version, p.hash, p.salt
	if p.hash == "" {
		user.PasswordHash, user.PasswordSalt = hashPassword(p.text)
	}
}

// userTagChange is one change of the tags of a user.
type userTagChange struct {
	verb string
	tags []string
}

func (c userTagChange) of(tags []string) []string {
	switch c.verb {
	case "ADD":
		return appendUniqueStrings(append([]string(nil), tags...), c.tags...)
	case "REMOVE":
		return removeStrings(tags, c.tags)
	}
	return append([]string(nil), c.tags...) // none for REMOVE ALL
}

// userChange is a command on users with the values of its parameters.
type userChange struct {
	*cypher.UserCommand
	password   *passwordValue
	home       string
	removeAuth []string
	auth       []UserAuthProvider
	tags       []userTagChange

	notifications []any
}

func (s *Server) readUserChange(command *cypher.UserCommand, params cypher.Params) (*userChange, error) {
	change := &userChange{UserCommand: command}
	if command.Password != nil {
		text, err := command.Password.Value(params)
		if err != nil {
			return nil, err
		}
		change.password = &passwordValue{text: text}
		if command.Encrypted {
			if change.password, err = encryptedPassword(text); err != nil {
				return nil, err
			}
		}
	}
	for _, clause := range command.Auth {
		id, err := clause.ID.Value(params)
		if err != nil {
			return nil, err
		}
		if id == "" {
			return nil, describedArgumentError(gqlstatus.New("22NB6", "ID"), "Invalid input. ID is not allowed to be an empty string.")
		}
		change.auth = append(change.auth, UserAuthProvider{Name: clause.Provider, ID: id})
		if !s.definesAuthProvider(clause.Provider) {
			text := "The auth provider `" + clause.Provider + "` is not defined in the configuration. " +
				"Verify that the spelling is correct or define `" + clause.Provider + "` in the configuration."
			change.notifications = append(change.notifications, administrationNotification("INFORMATION", "00N72", "Neo.ClientNotification.Security.AuthProviderNotDefined", "SECURITY",
				"The auth provider is not defined.", text, "note: successful completion - undefined auth provider. "+text))
		}
	}
	if len(change.auth) > 0 && !s.needsLocalUser() {
		change.notifications = append(change.notifications, administrationNotification("WARNING", "01N71", "Neo.ClientNotification.Security.ExternalAuthNotEnabled", "SECURITY",
			"External auth for user is not enabled.", "Use setting `dbms.security.require_local_user` to enable external auth.",
			"warn: external auth disabled. Use the setting 'dbms.security.require_local_user' to enable external auth."))
	}
	removed, err := command.RemovedAuth(params)
	if err != nil {
		return nil, err
	}
	for _, value := range removed {
		names, err := namesIn(value)
		if err != nil || len(names) == 0 {
			return nil, argumentError("Expected a non-empty String, non-empty List of non-empty Strings, or Parameter.")
		}
		change.removeAuth = append(change.removeAuth, names...)
	}
	for _, clause := range command.Tags {
		value, err := clause.Values(params)
		if err != nil {
			return nil, err
		}
		tags, err := namesIn(value)
		if err != nil {
			return nil, err
		}
		change.tags = append(change.tags, userTagChange{clause.Verb, tags})
	}
	if command.HomeDatabase == nil {
		return change, nil
	}
	if change.home, err = command.HomeDatabase.Value(params); err != nil {
		return nil, err
	}
	if !s.willHaveDatabase(change.home) {
		change.notifications = append(change.notifications, administrationNotification("INFORMATION", "00N50", "Neo.ClientNotification.Database.HomeDatabaseNotFound", "UNRECOGNIZED",
			"The request referred to a home database that does not exist.",
			"The home database provided does not currently exist in the DBMS. This command will not take effect until this database is created. (HOME DATABASE: `"+change.home+"`)",
			"note: successful completion - home database not found. The database `"+change.home+"` does not exist. Verify that the spelling is correct or create the database for the command to take effect."))
	}
	return change, nil
}

// willHaveDatabase reports whether a name stands for a database, also after the
// earlier commands of the transaction.
func (s *Server) willHaveDatabase(name string) bool {
	switch {
	case s.manager == nil:
		return cypher.IsDefaultDatabaseName(name)
	case s.catalog != nil:
		return s.catalog.kindOfName(name) != unusedName
	}
	return s.expectedKindOfName(name) != unusedName || s.manager.HasDatabase(name)
}

func administrationNotification(severity, status, code, classification, title, description, statusDescription string) map[string]any {
	return map[string]any{
		"gql_status": status, "neo4j_code": code, "title": title, "description": description, "status_description": statusDescription,
		"diagnostic_record": map[string]any{
			"OPERATION": "", "OPERATION_CODE": "0", "CURRENT_SCHEMA": "/",
			"_classification": classification, "_severity": severity,
		},
	}
}

// namesIn returns the different texts of a text or a list. None is empty.
func namesIn(value any) ([]string, error) {
	values, isList := value.([]any)
	if text, isText := value.(string); isText {
		values, isList = []any{text}, true
	}
	var names []string
	for _, value := range values {
		name, isText := value.(string)
		if !isText || name == "" {
			isList = false
			break
		}
		names = appendUniqueStrings(names, name)
	}
	if !isList {
		return nil, argumentError("Expected a non-empty String, List of non-empty Strings, or Parameter.")
	}
	return names, nil
}

// applyTo changes the user, who has these auth providers so far.
func (c *userChange) applyTo(name string, user *User, providers []UserAuthProvider) error {
	for _, provider := range c.removeAuth {
		if !containsAuthProvider(providers, provider) {
			return argumentError("Failed to alter the specified user '%s': The user does not have the auth provider '%s'.", name, provider)
		}
	}
	providers = removeUserAuthProviders(providers, c.removeAuth, c.RemoveAllAuth)
	isNew := !containsAuthProvider(providers, "native")
	if c.password != nil {
		if err := c.password.check(); err != nil {
			return err
		}
		if !isNew && c.password.hash == "" && verifyPassword(*user, c.password.text) {
			return describedArgumentError(samePassword(name), "Failed to alter the specified user '%s': Old password and new password cannot be the same.", name)
		}
		c.password.setOn(user)
		providers = upsertUserAuthProvider(providers, UserAuthProvider{Name: "native"})
	}
	if c.ChangeRequired != nil {
		if isNew && c.password == nil {
			return userSyntaxError("Clause `SET PASSWORD` is mandatory for auth provider `native`.")
		}
		user.PasswordChangeRequired = *c.ChangeRequired
	} else if isNew && c.password != nil {
		user.PasswordChangeRequired = true
	}
	for _, provider := range c.auth {
		providers = upsertUserAuthProvider(providers, provider)
	}
	if len(providers) == 0 {
		return describedArgumentError(gqlstatus.New("42N96"), "Failed to alter the specified user '%s': User has no auth provider. Add at least one auth provider for the user or consider suspending them.", name)
	}
	if !containsAuthProvider(providers, "native") {
		user.Password, user.PasswordVersion, user.PasswordHash, user.PasswordSalt = "", "", "", ""
		user.PasswordChangeRequired = false
	}
	setUserAuthProviders(user, providers)
	if c.Suspended != nil {
		user.Suspended = *c.Suspended
	}
	if c.RemoveHome || c.HomeDatabase != nil {
		user.HomeDatabase = c.home
	}
	for _, change := range c.tags {
		user.Tags = change.of(user.Tags)
	}
	return nil
}

// changeUsers executes a command on users.
func (s *Server) changeUsers(requester *connState, command *cypher.UserCommand, params cypher.Params) (*cypher.Result, error) {
	if command.Verb == "ALTER CURRENT" {
		oldPassword, err := command.OldPassword.Value(params)
		if err != nil {
			return nil, err
		}
		newPassword, err := command.Password.Value(params)
		if err != nil {
			return nil, err
		}
		return s.alterCurrentUser(requester, oldPassword, newPassword)
	}
	names, err := namesOf(command.Names, params)
	if err != nil {
		return nil, err
	}
	name := names[0]
	switch command.Verb {
	case "DROP":
		if isOwnUser(requester, name) {
			return nil, describedArgumentError(gqlstatus.New("42N99"), "Failed to delete the specified user '%s': Deleting yourself is not allowed.", name)
		}
		return s.dropUser(name, command.Names[0], command.Conditional)
	case "RENAME":
		newName, err := command.NewName.Value(params)
		if err != nil {
			return nil, err
		}
		return s.renameUser(name, command.Names[0], newName, command.Conditional)
	}
	change, err := s.readUserChange(command, params)
	if err != nil {
		return nil, err
	}
	if command.Verb == "CREATE" {
		if command.Replace && isOwnUser(requester, name) {
			return nil, describedArgumentError(gqlstatus.New("42N99"), "Failed to replace the specified user '%s': Deleting yourself is not allowed.", name)
		}
		return s.createUser(name, change)
	}
	if command.Suspended != nil && isOwnUser(requester, name) {
		return nil, describedArgumentError(gqlstatus.New("42N98"), "Failed to alter the specified user '%s': Changing your own activation status is not allowed.", name)
	}
	return s.alterUsers(names, change)
}

func (s *Server) createUser(name string, change *userChange) (*cypher.Result, error) {
	s.usersMu.Lock()
	defer s.usersMu.Unlock()
	_, exists := s.users[name]
	if exists && change.Conditional {
		return &cypher.Result{}, nil
	}
	if change.password != nil {
		if err := change.password.check(); err != nil {
			return nil, err
		}
	}
	if err := validateNewUserName(name); err != nil {
		return nil, err
	}
	if exists && !change.Replace {
		return nil, describedArgumentError(userExists(name), "Failed to create the specified user '%s': User already exists.", name)
	}
	user := User{}
	if err := change.applyTo(name, &user, nil); err != nil {
		return nil, err
	}
	if err := s.storeUsersLocked(map[string]User{name: user}); err != nil {
		return nil, err
	}
	updates := 1
	if exists {
		updates = 2 // Neo4j counts the replaced user as well
	}
	return &cypher.Result{SystemUpdates: updates, Statuses: change.notifications}, nil
}

// alterUsers changes all of the users, or none of them after an error.
func (s *Server) alterUsers(names []string, change *userChange) (*cypher.Result, error) {
	s.usersMu.Lock()
	defer s.usersMu.Unlock()
	changed := map[string]User{}
	for index, name := range names {
		user, exists := s.users[name]
		if !exists {
			if change.Conditional {
				continue
			}
			if change.password != nil {
				if err := change.password.check(); err != nil {
					return nil, err
				}
			}
			return nil, describedArgumentError(noSuchUser(name, change.Names[index]), "Failed to alter the specified user '%s': User does not exist.", name)
		}
		if err := change.applyTo(name, &user, authProvidersForUser(user)); err != nil {
			return nil, err
		}
		changed[name] = user
	}
	if len(changed) == 0 {
		return &cypher.Result{}, nil
	}
	return &cypher.Result{SystemUpdates: len(changed), Statuses: change.notifications}, s.storeUsersLocked(changed)
}

// storeUsersLocked stores new and changed users. The caller holds usersMu.
func (s *Server) storeUsersLocked(changed map[string]User) error {
	before := copyUsers(s.users)
	if s.users == nil {
		s.users = map[string]User{}
	}
	for name, user := range changed {
		s.users[name] = user
	}
	if err := s.persistUsersLocked(); err != nil {
		s.users = before
		return fmt.Errorf("persist user catalog: %w", err)
	}
	return nil
}
