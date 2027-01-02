package boltserver

import (
	"fmt"
	"maps"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
)

func authRuleCommandRequirements(command *cypher.AuthRuleCommand) []privilegeRequirement {
	requirements := []privilegeRequirement{{Scope: "DBMS", Action: command.Verb + " AUTH RULE"}}
	if command.Replace { // it removes the rule and its roles
		requirements = append(requirements, privilegeRequirement{Scope: "DBMS", Action: "DROP AUTH RULE"})
	}
	return requirements
}

// changeAuthRules executes CREATE, ALTER, DROP or RENAME AUTH RULE.
func (s *Server) changeAuthRules(command *cypher.AuthRuleCommand, params cypher.Params) (*cypher.Result, error) {
	name, err := command.Name.Value(params)
	if err != nil {
		return nil, err
	}
	if command.Condition != "" {
		condition, err := cypher.ParseAuthRuleCondition(command.Condition)
		if err == nil {
			err = condition.Check()
		}
		if err != nil {
			return nil, err
		}
	}
	newName := name
	if command.Verb == "RENAME" {
		if newName, err = command.NewName.Value(params); err != nil {
			return nil, err
		}
	}
	s.usersMu.Lock()
	defer s.usersMu.Unlock()
	rule, exists := s.authRules[name]
	updates := 1
	if command.Verb == "CREATE" {
		if exists && command.Conditional {
			return &cypher.Result{}, nil
		}
		if exists && !command.Replace {
			return nil, describedArgumentError(authRuleExists(name), "Failed to create the specified auth rule '%s': Auth rule already exists.", name)
		}
		if exists {
			updates++
		}
		rule, exists = AuthRule{Name: name, Enabled: true}, true
	}
	switch {
	case exists:
	case command.Conditional:
		return &cypher.Result{}, nil
	case command.Verb == "RENAME":
		return nil, describedArgumentError(noSuch("42NAD", name, command.Name), "Failed to rename the specified auth rule '%s' to '%s': The auth rule '%s' does not exist.", name, newName, name)
	default:
		verb := map[string]string{"ALTER": "alter", "DROP": "delete"}[command.Verb]
		return nil, describedArgumentError(noSuch("42NAD", name, command.Name), "Failed to %s the specified auth rule '%s': Auth rule does not exist.", verb, name)
	}
	if _, taken := s.authRules[newName]; taken && command.Verb == "RENAME" {
		return nil, describedArgumentError(authRuleExists(newName), "Failed to rename the specified auth rule '%s' to '%s': Auth rule '%s' already exists.", name, newName, newName)
	}
	before := s.authRules
	s.authRules = maps.Clone(before)
	if s.authRules == nil {
		s.authRules = map[string]AuthRule{}
	}
	delete(s.authRules, name)
	if command.Verb != "DROP" {
		rule.Name = newName
		if command.Condition != "" {
			rule.Condition = command.Condition
		}
		if command.Enabled != nil {
			rule.Enabled = *command.Enabled
		}
		s.authRules[newName] = rule
	}
	if err := s.persistUsersLocked(); err != nil {
		s.authRules = before
		return nil, fmt.Errorf("persist auth rule: %w", err)
	}
	return &cypher.Result{SystemUpdates: updates}, nil
}

func authRuleExists(name string) *gqlstatus.Status {
	return gqlstatus.New("42001").Because("42NAE", name)
}
