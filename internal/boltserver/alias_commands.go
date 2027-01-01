package boltserver

import (
	"fmt"
	"slices"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
)

func (s *Server) executeAliasCommand(command *cypher.AliasCommand, params cypher.Params) error {
	if s.manager == nil {
		return fmt.Errorf("database administration requires a catalog server")
	}
	name, err := command.Name.Value(params)
	if err != nil {
		return err
	}
	texts := make([]*string, 4)
	for i, text := range []*cypher.CommandText{command.Target, command.URL, command.User, command.Password} {
		if text != nil {
			value, err := text.Value(params)
			if err != nil {
				return err
			}
			texts[i] = &value
		}
	}
	target, url, user, password := texts[0], texts[1], texts[2], texts[3]
	var local *string
	if target != nil && url == nil && (command.Verb == "CREATE" || !s.manager.IsRemoteAlias(name)) {
		if !s.manager.Exists(*target) && s.manager.HasDatabase(*target) {
			*target = s.manager.CanonicalName(*target) // the other name of the default database
		}
		local = target
	}
	if done, err := checkAlias(command, name, local, s.kindOfName); done || err != nil {
		return err
	}
	if command.Verb == "DROP" {
		return s.manager.DropAlias(name)
	}
	driver, err := command.Driver(params)
	if err == nil {
		driver, err = aliasDriver(driver)
	}
	if err != nil {
		return err
	}
	properties, err := command.Properties(params)
	if err != nil {
		return err
	}
	if command.Verb == "ALTER" {
		return s.manager.AlterAlias(name, target, url, user, bytesOf(password), given(properties), given(driver), language(command.Language))
	}
	if url == nil {
		if command.Replace {
			return s.manager.CreateOrReplaceAliasWithProperties(name, *target, properties)
		}
		return s.manager.CreateAliasWithProperties(name, *target, properties)
	}
	if user == nil { // OIDC CREDENTIAL FORWARDING
		user, password = new(string), new(string)
	}
	create := s.manager.CreateRemoteAliasWithOptions
	if command.Replace {
		create = s.manager.CreateOrReplaceRemoteAliasWithOptions
	}
	return create(name, *target, *url, *user, *password, driver, command.Language, properties)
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
		return nil, true, fmt.Errorf("database administration requires a catalog server")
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
