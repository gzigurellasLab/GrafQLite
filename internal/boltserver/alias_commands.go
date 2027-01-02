package boltserver

import (
	"slices"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
)

// aliasCommand is a command on an alias with the values of its parameters.
type aliasCommand struct {
	*cypher.AliasCommand
	name                        string
	target, url, user, password *string
	driver, properties          map[string]any
}

func resolveAliasCommand(command *cypher.AliasCommand, params cypher.Params) (*aliasCommand, error) {
	c := &aliasCommand{AliasCommand: command}
	var err error
	if c.name, err = command.Name.Value(params); err != nil {
		return nil, err
	}
	values := []**string{&c.target, &c.url, &c.user, &c.password}
	for i, text := range []*cypher.CommandText{command.Target, command.URL, command.User, command.Password} {
		if text == nil {
			continue
		}
		value, err := text.Value(params)
		if err != nil {
			return nil, err
		}
		*values[i] = &value
	}
	if c.driver, err = command.Driver(params); err == nil {
		c.driver, err = aliasDriver(c.driver)
	}
	if err != nil {
		return nil, err
	}
	c.properties, err = command.Properties(params)
	return c, err
}

// checkAliasCommand is check for a command on an alias.
func (s *Server) checkAliasCommand(c *aliasCommand, kindOf func(name string) nameKind) (done bool, err error) {
	if s.manager == nil {
		return false, errNoCatalog
	}
	var local *string
	if c.target != nil && c.url == nil && (c.Verb == "CREATE" || !s.manager.IsRemoteAlias(c.name)) {
		if !s.manager.Exists(*c.target) && s.manager.HasDatabase(*c.target) {
			*c.target = s.manager.CanonicalName(*c.target) // the other name of the default database
		}
		local = c.target
	}
	return checkAlias(c.AliasCommand, c.name, local, kindOf)
}

func (s *Server) executeAliasCommand(c *aliasCommand) error {
	if done, err := s.checkAliasCommand(c, s.kindOfName); done || err != nil {
		return err
	}
	switch {
	case c.Verb == "DROP":
		return s.manager.DropAlias(c.name)
	case c.Verb == "ALTER":
		return s.manager.AlterAlias(c.name, c.target, c.url, c.user, bytesOf(c.password), given(c.properties), given(c.driver), language(c.Language))
	case c.url == nil && c.Replace:
		return s.manager.CreateOrReplaceAliasWithProperties(c.name, *c.target, c.properties)
	case c.url == nil:
		return s.manager.CreateAliasWithProperties(c.name, *c.target, c.properties)
	}
	var user, password string // none with OIDC CREDENTIAL FORWARDING
	if c.user != nil {
		user, password = *c.user, *c.password
	}
	create := s.manager.CreateRemoteAliasWithOptions
	if c.Replace {
		create = s.manager.CreateOrReplaceRemoteAliasWithOptions
	}
	return create(c.name, *c.target, *c.url, user, password, c.driver, c.Language, c.properties)
}

func (c *aliasCommand) notifications() []any {
	if c.Verb != "CREATE" || c.url == nil || c.user != nil || cypher.ForwardsTokens() {
		return nil
	}
	return []any{administrationNotification("WARNING", "01N74", "Neo.ClientNotification.Security.OidcCredentialForwardingNotEnabled", "SECURITY",
		"OIDC credential forwarding is not enabled.", "Use setting '"+cypher.TokenForwardingSetting+"' to enable OIDC credential forwarding.",
		"warn: OIDC credential forwarding disabled. Use the setting '"+cypher.TokenForwardingSetting+"' to enable OIDC credential forwarding.")}
}

func given(values map[string]any) *map[string]any {
	if values == nil {
		return nil
	}
	return &values
}

func language(version string) *string {
	if version == "" {
		return nil
	}
	return &version
}

func bytesOf(text *string) *[]byte {
	if text == nil {
		return nil
	}
	value := []byte(*text)
	return &value
}

func (s *Server) showAliases(requester *connState, command *cypher.ShowAliasesCommand, params cypher.Params) (*cypher.Result, bool, error) {
	if s.manager == nil {
		return nil, true, errNoCatalog
	}
	aliases := s.filterAliasTargetVisibility(requester, s.manager.ShowAliases())
	if command.Name != nil {
		name, err := command.Name.Value(params)
		if err != nil {
			return nil, true, err
		}
		name = s.manager.FoldName(name)
		aliases.Rows = slices.DeleteFunc(aliases.Rows, func(row []any) bool { return row[0] != name })
	}
	if len(command.Rest) > 5 && strings.EqualFold(command.Rest[:5], "YIELD") {
		return s.showPipelineWithSelectedDatabase(requester, "SHOW ALIASES YIELD "+command.Rest[5:], "SHOW ALIASES YIELD ", aliases, params)
	}
	// The other columns need YIELD.
	columns := slices.Index(aliases.Columns, "driver")
	shown := &cypher.Result{Columns: aliases.Columns[:columns]}
	for _, row := range aliases.Rows {
		shown.Rows = append(shown.Rows, row[:columns])
	}
	if command.Rest == "" {
		return shown, true, nil
	}
	return s.showPipelineWithSelectedDatabase(requester, "SHOW ALIASES YIELD * "+command.Rest, "SHOW ALIASES YIELD ", shown, params)
}
