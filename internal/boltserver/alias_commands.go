package boltserver

import (
	"fmt"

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
	if command.Verb == "DROP" {
		if command.Conditional && !s.manager.IsAlias(name) {
			return nil
		}
		return s.manager.DropAlias(name)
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
		if command.Conditional && !s.manager.IsAlias(name) {
			return nil
		}
		return s.manager.AlterAlias(name, target, url, user, bytesOf(password), given(properties), given(driver), language(command.Language))
	}
	if command.Conditional && s.manager.IsAlias(name) {
		return nil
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
