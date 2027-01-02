package cypher

import (
	"strings"
)

// commandStarts has the words that can follow the start of a command. "+" is
// before those that only Cypher 25 knows, and "-" before those that it does not
// know any more. A start without an entry is complete.
var commandStarts = map[string]string{
	"ALTER":         "ALIAS,+CURRENT,-CURRENT USER SET PASSWORD FROM,DATABASE,+AUTH RULE,SERVER,USER,+USERS",
	"ALTER CURRENT": "USER SET PASSWORD FROM,+GRAPH TYPE",

	"CREATE":           "OR REPLACE," + createdThings,
	"CREATE OR":        "REPLACE",
	"CREATE COMPOSITE": "DATABASE",
	"CREATE IMMUTABLE": "ROLE",
	"CREATE AUTH":      "RULE",

	"CREATE OR REPLACE":           createdThings,
	"CREATE OR REPLACE COMPOSITE": "DATABASE",
	"CREATE OR REPLACE IMMUTABLE": "ROLE",
	"CREATE OR REPLACE AUTH":      "RULE",

	"DROP":           "ALIAS,COMPOSITE,CONSTRAINT,DATABASE,INDEX,ROLE,+AUTH RULE,SERVER,USER",
	"DROP COMPOSITE": "DATABASE",
	"RENAME":         "ROLE,+AUTH RULE,SERVER,USER",
	"START":          "DATABASE",
	"STOP":           "DATABASE",
}

const createdThings = "ALIAS,CONSTRAINT,DATABASE,COMPOSITE DATABASE,+REPLICA DATABASE,IMMUTABLE,INDEX,-BTREE INDEX,FULLTEXT INDEX," +
	"LOOKUP INDEX,POINT INDEX,RANGE INDEX,TEXT INDEX,VECTOR INDEX,ROLE,+AUTH RULE,USER"

func init() {
	for _, start := range []string{"CREATE ", "CREATE OR REPLACE "} {
		commandStarts[start+"REPLICA"] = "DATABASE"
		for _, kind := range []string{"BTREE", "FULLTEXT", "LOOKUP", "POINT", "RANGE", "TEXT", "VECTOR"} {
			commandStarts[start+kind] = "INDEX"
		}
	}
}

// incompleteCommand returns the error for the first word that cannot stand in
// the start of a command. The next token is its first word. The result is nil
// if the start is right, or no command at all.
func (p *parser) incompleteCommand() error {
	before := p.pos
	defer func() { p.pos = before }()
	start := strings.ToUpper(p.peek().text)
	creates := start == "CREATE"
	for commandStarts[start] != "" {
		var words []string
		known := false
		p.pos++
		next := strings.ToUpper(p.peek().text)
		for word := range strings.SplitSeq(commandStarts[start], ",") {
			if p.cypherVersion == "25" && word[0] == '-' || p.cypherVersion != "25" && word[0] == '+' {
				// What the other version has is an extension.
				known = known || strings.HasPrefix(word[1:]+" ", next+" ")
				continue
			}
			word = strings.TrimLeft(word, "+-")
			words = append(words, "'"+word+"'")
			known = known || strings.HasPrefix(word+" ", next+" ")
		}
		if known && !p.peek().quoted && !p.atEOF() {
			start += " " + next
			continue
		}
		if creates && !strings.HasPrefix(start, "CREATE OR REPLACE") {
			if start == "CREATE" && !p.atEOF() || p.at(tLParen) || p.at(tEq) {
				return nil // a pattern
			}
			words = append(words, "a graph pattern")
		}
		return p.wrongInput(words...)
	}
	return nil
}
