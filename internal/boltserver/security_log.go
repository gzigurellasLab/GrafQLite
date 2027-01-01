package boltserver

import (
	"errors"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
)

// securityLog writes an entry for each login, administration command and
// request without the necessary privilege. A nil securityLog writes nothing.
type securityLog struct{ *serverLog }

// forbiddenCode is the code of a request without the necessary privilege.
const forbiddenCode = "Neo.ClientError.Security.Forbidden"

func (l *securityLog) event(level, user, text string) {
	if l != nil {
		l.write(level, "["+user+"]: "+text)
	}
}

// login logs a login of a user that ended with err.
func (l *securityLog) login(user string, err error) {
	switch {
	case err == nil && cypher.LogsSuccessfulLogins():
		l.event("INFO ", user, "logged in")
	case errors.Is(err, errWrongCredentials):
		l.event("ERROR", user, "failed to log in: invalid principal or credentials")
	case err != nil:
		l.event("ERROR", user, "failed to log in: "+err.Error())
	}
}

// executed logs the current query of a connection after its end, if it is an
// administration command. A refused command already has an entry.
func (l *securityLog) executed(cs *connState) {
	if l == nil || cs.failureCode == forbiddenCode {
		return
	}
	if _, administration := administrationCommand(cs.statement); !administration {
		return
	}
	command, parameters := cypher.HidePasswords(cs.statement, cs.parameters)
	text := command
	if len(parameters) > 0 {
		text += " " + cypher.LiteralText(parameters)
	}
	switch {
	case cs.failure == "":
		l.event("INFO ", cs.userText(), text)
	case command != cs.statement: // which the message can quote
		l.event("ERROR", cs.userText(), text+": ******")
	default:
		l.event("ERROR", cs.userText(), text+": "+cs.failure)
	}
}

// userText names the user of a connection, and the user that it impersonates.
func (cs *connState) userText() string {
	if cs.authPrincipal != "" && !strings.EqualFold(cs.authPrincipal, cs.principal) {
		return cs.authPrincipal + ":" + cs.principal
	}
	return cs.principal
}
