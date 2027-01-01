package boltserver

import (
	"regexp"
	"slices"
)

// noEffects collects the notifications about the parts of a command on roles
// that change nothing.
type noEffects struct {
	notifications []any
	commands      []string
}

var simpleQuotedName = regexp.MustCompile("`([A-Za-z][A-Za-z0-9_]*)`")

// add notes a command that changes nothing because the role or the privilege
// is already assigned, or is not.
func (n *noEffects) add(assigned bool, command, reason string) {
	command = simpleQuotedName.ReplaceAllString(command, "$1")
	if slices.Contains(n.commands, command) {
		return
	}
	n.commands = append(n.commands, command)
	status, state := "00N71", "not assigned"
	if assigned {
		status, state = "00N70", "already assigned"
	}
	n.notifications = append(n.notifications, administrationNotification("INFORMATION", status, "Neo.ClientNotification.Security.CommandHasNoEffect", "SECURITY",
		"`"+command+"` has no effect.",
		reason+" See Status Codes documentation for more information.",
		"note: successful completion - role or privilege "+state+". The command '"+command+"' has no effect. The role or privilege is "+state+"."))
}

// ofRole notes a role that the owner, a user or an auth rule, already has or
// does not have. Target is its name in the command.
func (n *noEffects) ofRole(grant, has bool, role, owner, target string) {
	switch {
	case grant && has:
		n.add(true, "GRANT ROLE "+quotedName(role)+" TO "+target, "The "+owner+" already has the role.")
	case !grant && !has:
		n.add(false, "REVOKE ROLE "+quotedName(role)+" FROM "+target, "The "+owner+" does not have the role.")
	}
}

// impossibleRevoke notes a REVOKE about something that does not exist.
func (n *noEffects) impossibleRevoke(command, reason string) {
	command = simpleQuotedName.ReplaceAllString(command, "$1")
	if slices.Contains(n.commands, command) {
		return
	}
	n.commands = append(n.commands, command)
	const future = "Make sure nothing is misspelled. This notification will become an error in a future major version."
	n.notifications = append(n.notifications, administrationNotification("WARNING", "01N70", "Neo.ClientNotification.Security.ImpossibleRevokeCommand", "SECURITY",
		"`"+command+"` has no effect.",
		reason+" "+future+" See Status Codes documentation for more information.",
		"warn: inoperational revoke command. The command '"+command+"' has no effect. "+future+" Cause: '"+reason+"'"))
}

// revoke notes a REVOKE of privileges that the role does not have.
func (n *noEffects) revoke(effect, role string, privileges []Privilege) {
	effects := []string{effect}
	if effect == "" {
		effects = []string{"GRANT", "DENY"}
	}
	for _, effect := range effects {
		for _, privilege := range privileges {
			privilege.Effect = effect
			n.add(false, privilegeRevokeCommand(role, privilege), "The role does not have the privilege.")
		}
	}
}
