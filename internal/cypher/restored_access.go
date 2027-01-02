package cypher

import "strings"

// RestoredPrivilege returns a GRANT or DENY command for a database that is
// restored from a backup, which has the parameter $database as its name. The
// result is empty if the command does not affect the database.
//
// A privilege for all databases becomes one for this database, since the server
// that restores it can have others. One for the home database counts only for
// the home database of the server. An immutable one becomes an ordinary one,
// since only a server without logins can grant the other. Named tells whether
// the command names the database.
func RestoredPrivilege(command, database string, home bool) (restored string, named bool) {
	toks, err := lex(command)
	if err != nil {
		return "", false
	}
	is := func(i int, word string) bool {
		return i < len(toks) && !toks[i].quoted && toks[i].kind != tString && strings.EqualFold(toks[i].text, word)
	}
	for i := range toks {
		if !is(i, "ON") {
			continue
		}
		scope, name := i+1, i+2
		ofHome := is(scope, "HOME")
		if ofHome {
			scope++
		}
		if !is(scope, "DATABASE") && !is(scope, "GRAPH") || name >= len(toks) {
			continue
		}
		end := toks[name].end
		switch {
		case ofHome:
			if !home {
				return "", false
			}
			end = toks[scope].end
		case toks[name].kind != tStar && !strings.EqualFold(toks[name].text, database):
			return "", false
		}
		start := command[:toks[i].end]
		if is(1, "IMMUTABLE") {
			start = command[:toks[1].start] + command[toks[2].start:toks[i].end]
		}
		return start + " " + strings.ToUpper(toks[scope].text) + " $database" + command[end:], !ofHome && toks[name].kind != tStar
	}
	return "", false
}

// CreatedIfMissing adds IF NOT EXISTS to a command that creates a user, a role,
// or an auth rule.
func CreatedIfMissing(command string) string {
	toks, err := lex(command)
	if err != nil || len(toks) < 4 {
		return command
	}
	name := nameOfCreated(toks)
	return command[:name.end] + " IF NOT EXISTS" + command[name.end:]
}

// CreatedName returns the name in such a command, as it is written there.
func CreatedName(command string) string {
	toks, err := lex(command)
	if err != nil || len(toks) < 4 {
		return ""
	}
	name := nameOfCreated(toks)
	return command[name.start:name.end]
}

// GrantedRole returns the role that a GRANT or DENY command is for.
func GrantedRole(command string) string {
	toks, err := lex(command)
	if err != nil {
		return ""
	}
	for i := len(toks) - 1; i > 0; i-- {
		if toks[i].kind != tEOF {
			return toks[i].text
		}
	}
	return ""
}

func nameOfCreated(toks []token) token {
	if !toks[1].quoted && strings.EqualFold(toks[1].text, "AUTH") {
		return toks[3]
	}
	return toks[2]
}

// QuoteName writes a name so that a command can have it.
func QuoteName(name string) string { return neo4jQuoteIdentifier(name) }
