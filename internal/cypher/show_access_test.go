package cypher

import (
	"fmt"
	"strings"
	"testing"
)

func TestShowAccessCommands(t *testing.T) {
	for query, want := range map[string]string{
		"SHOW USERS": "USERS",
		"show user;": "USERS",
		"SHOW USERS\nWITH AUTH\nAS COMMANDS\nYIELD *;":                   "USERS auth commands | YIELD *",
		"SHOW USERS\nWHERE user = 'yield'":                               "USERS | WHERE user = 'yield'",
		"SHOW CURRENT USER YIELD user":                                   "CURRENT USER | YIELD user",
		"SHOW ALL ROLES":                                                 "ROLES",
		"SHOW POPULATED ROLE WITH USER AS COMMAND":                       "ROLES populated users commands",
		"SHOW ROLES WITH AUTH RULES":                                     "ROLES rules",
		"SHOW AUTH RULE WHERE enabled":                                   "AUTH RULES | WHERE enabled",
		"SHOW PRIVILEGE AS REVOKE COMMAND":                               "PRIVILEGES commands revoke",
		"SHOW ALL PRIVILEGES":                                            "PRIVILEGES",
		"SHOW SUPPORTED PRIVILEGE":                                       "SUPPORTED PRIVILEGES",
		"SHOW ROLES a, `b ``c`, $d PRIVILEGES":                           "PRIVILEGES of ROLES [a b `c $d]",
		"SHOW ROLE // who\n a PRIVILEGE WHERE true":                      "PRIVILEGES of ROLES [a] | WHERE true",
		"SHOW USER PRIVILEGES":                                           "PRIVILEGES of USERS []",
		"SHOW USER privileges PRIVILEGES":                                "PRIVILEGES of USERS [privileges]",
		"SHOW USER as, with PRIVILEGES":                                  "PRIVILEGES of USERS [as with]",
		"SHOW USER jake, joe PRIVILEGES AS REVOKE COMMANDS WHERE c = ''": "PRIVILEGES commands revoke of USERS [jake joe] | WHERE c = ''",
		"SHOW AUTH RULES x PRIVILEGES":                                   "PRIVILEGES of AUTH RULES [x]",
		"SHOW USER DEFINED FUNCTIONS":                                    "none",
		"SHOW USER defined PRIVILEGES":                                   "PRIVILEGES of USERS [defined]",
		"SHOW TRANSACTIONS":                                              "none",
		"SHOW ALL USERS":                                                 "none",
		"MATCH (n) RETURN n":                                             "none",
		"SHOW PRIVILEGES AS FOO":                                         "Invalid input 'FOO': expected 'COMMAND' or 'COMMANDS'",
		"SHOW PRIVILEGES FOO":                                            "Invalid input 'FOO': expected 'AS', 'WHERE', 'YIELD' or <EOF>",
		"SHOW ROLES WITH FOO":                                            "Invalid input 'FOO': expected 'AUTH RULE', 'AUTH RULES', 'USER' or 'USERS'",
		"SHOW ROLES a b PRIVILEGES":                                      "Invalid input 'b': expected ',', 'PRIVILEGE' or 'PRIVILEGES'",
		"SHOW USERS FOO":                                                 "Invalid input '': expected ',', 'PRIVILEGE' or 'PRIVILEGES'",
	} {
		c, err := ParseShowAccess(query)
		got := "none"
		if err != nil {
			got, _, _ = strings.Cut(strings.TrimPrefix(err.Error(), "cypher: "), " (line")
		} else if c != nil {
			got = describeShowAccess(c)
		}
		if got != want {
			t.Errorf("%s\n got %s\nwant %s", query, got, want)
		}
	}
}

func describeShowAccess(c *ShowAccessCommand) string {
	text := c.Table
	for _, option := range []struct {
		name string
		set  bool
	}{{"populated", c.Populated}, {"users", c.WithUsers}, {"rules", c.WithAuthRules}, {"auth", c.WithAuth}, {"commands", c.AsCommands}, {"revoke", c.AsRevokeCommands}} {
		if option.set {
			text += " " + option.name
		}
	}
	if c.Of != "" {
		names := make([]string, len(c.Names))
		for i, name := range c.Names {
			names[i] = name.text
			if name.parameter != "" {
				names[i] = "$" + name.parameter
			}
		}
		text += fmt.Sprintf(" of %s %v", c.Of, names)
	}
	if c.Rest != "" {
		text += " | " + c.Rest
	}
	return text
}
