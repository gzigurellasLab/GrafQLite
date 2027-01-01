package boltserver

import (
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
)

// changeAuthRule executes a command on auth rules.
func changeAuthRule(server *Server, query string) error {
	command, err := cypher.ParseAuthRuleCommand(query)
	if err == nil {
		_, err = server.changeAuthRules(command, nil)
	}
	return err
}

func TestErrorsOfAuthRuleCommands(t *testing.T) {
	server, _ := roleServer(t)
	run := outcomes(server, cypher.Params{"rule": "staff", "nope": "nope"})
	for _, test := range []struct{ query, want string }{
		{"CREATE AUTH RULE $rule SET ENABLED false SET CONDITION 1 = 1", ""},
		{"CREATE AUTH RULE staff SET CONDITION true", "Failed to create the specified auth rule 'staff': Auth rule already exists. 42001 42NAE"},
		{"CREATE AUTH RULE staff IF NOT EXISTS SET CONDITION true", ""},
		{"ALTER AUTH RULE staff SET CONDITION rand() > 0.5", "cypher: Invalid input 'rand' for function in auth rule condition. 42001 22N05"},
		{"ALTER AUTH RULE nope SET ENABLED true", "Failed to alter the specified auth rule 'nope': Auth rule does not exist. 42001 42NAD"},
		{"ALTER AUTH RULE nope IF EXISTS SET ENABLED true", ""},
		{"DROP AUTH RULE $nope", "Failed to delete the specified auth rule 'nope': Auth rule does not exist. 42001 42N51 42NAD"},
		{"DROP AUTH RULE nope IF EXISTS", ""},
		{"RENAME AUTH RULE nope TO b", "Failed to rename the specified auth rule 'nope' to 'b': The auth rule 'nope' does not exist. 42001 42NAD"},
		{"RENAME AUTH RULE nope IF EXISTS TO b", ""},
		{"RENAME AUTH RULE staff TO staff", "Failed to rename the specified auth rule 'staff' to 'staff': Auth rule 'staff' already exists. 42001 42NAE"},
		{"GRANT ROLE reader TO AUTH RULE staff", ""},
		{"RENAME AUTH RULE $rule TO other", ""},
		{"ALTER AUTH RULE other SET ENABLED true SET CONDITION 2 = 2;", ""},
	} {
		if got := run(test.query); got != test.want {
			t.Errorf("%s:\n got %s\nwant %s", test.query, got, test.want)
		}
	}
	rule := server.authRules["other"]
	if len(server.authRules) != 1 || rule.Name != "other" || !rule.Enabled || rule.Condition != "2 = 2" || len(rule.Roles) != 1 {
		t.Errorf("rules: %+v", server.authRules)
	}
	if got := run("CREATE OR REPLACE AUTH RULE other SET CONDITION true"); got != "" || len(server.authRules["other"].Roles) != 0 {
		t.Errorf("replaced: %s, %+v", got, server.authRules)
	}
}
