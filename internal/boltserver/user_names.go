package boltserver

import (
	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
)

func noSuchUser(name string, text cypher.CommandText) *gqlstatus.Status {
	return noSuch("42N09", name, text)
}

func noSuchRole(name string, text cypher.CommandText) *gqlstatus.Status {
	return noSuch("42N10", name, text)
}

// noSuch describes the error about a user, role or auth rule that does not
// exist. Text is the name in the command.
func noSuch(code, name string, text cypher.CommandText) *gqlstatus.Status {
	status := gqlstatus.New("42001")
	last := status
	if parameter := text.Parameter(); parameter != "" {
		last = last.Because("42N51", parameter).Cause
	}
	last.Because(code, name)
	return status
}

func userExists(name string) *gqlstatus.Status {
	return gqlstatus.New("42001").Because("42N12", name)
}

// samePassword describes the error about a new password that is the old one.
func samePassword(user string) *gqlstatus.Status {
	return gqlstatus.New("22N05", "***", user+" password").Because("22N89")
}

func validateNewUserName(name string) error {
	if name == "" {
		return describedArgumentError(gqlstatus.New("22NB6", "Username"), "The provided username is empty.")
	}
	for _, char := range name {
		if char <= ' ' || char > '~' || char == ',' || char == ':' {
			return describedArgumentError(gqlstatus.New("22N05", name, "username").Because("22N82", name, "username"),
				"Username '%s' contains illegal characters.\nUse ascii characters that are not ',', ':' or whitespaces.", name)
		}
	}
	return nil
}

func isOwnUser(requester *connState, name string) bool {
	return requester != nil && requester.principal == name
}
