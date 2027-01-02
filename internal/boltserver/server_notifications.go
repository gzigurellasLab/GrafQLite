package boltserver

import (
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
)

// topologyNotification is a notification about servers or where databases are.
// The reason is its description, and the last part of its status description.
func topologyNotification(severity, status, name, title, summary, reason string) map[string]any {
	return administrationNotification(severity, status, "Neo.ClientNotification.Cluster."+name, "TOPOLOGY", title, strings.ReplaceAll(reason, "'", "`"), summary+" "+reason)
}

func commandWithoutEffect(status, name, command, condition, reason string) map[string]any {
	return topologyNotification("INFORMATION", status, name, "`"+command+"` has no effect.",
		"note: successful completion - "+condition+". The command '"+command+"' has no effect.", reason)
}

func serverAlreadyEnabled(server string) map[string]any {
	return commandWithoutEffect("00N80", "ServerAlreadyEnabled", "ENABLE SERVER", "server already enabled", "Server '"+server+"' is already enabled. Verify that this is the intended server.")
}

func serverAlreadyCordoned(server string) map[string]any {
	return commandWithoutEffect("00N81", "ServerAlreadyCordoned", "CORDON SERVER", "server already cordoned", "Server '"+server+"' is already cordoned. Verify that this is the intended server.")
}

func nothingReallocated() map[string]any {
	return commandWithoutEffect("00N82", "NoDatabasesReallocated", "REALLOCATE DATABASES", "no databases reallocated", "No databases were reallocated. No better allocation is currently possible.")
}

func sameTopology() map[string]any {
	return commandWithoutEffect("00N84", "RequestedTopologyMatchedCurrentTopology", "ALTER DATABASE", "requested topology matched current topology", "The requested topology matched the current topology. No allocations were changed.")
}

// cordonedServers is for commands that choose servers for databases. It returns
// nothing if all servers can get some.
func (s *Server) cordonedServers() []any {
	servers := s.manager.ServersInState("Cordoned")
	if len(servers) == 0 {
		return nil
	}
	const title = "Cordoned servers existed when making an allocation decision."
	return []any{topologyNotification("INFORMATION", "00N83", "CordonedServersExistedDuringAllocation", title,
		"note: successful completion - cordoned servers existed during allocation. "+title,
		"Server(s) '"+strings.Join(servers, "', '")+"' are cordoned. This can impact allocation decisions.")}
}

// serverProgress tells what a server did during WAIT.
func serverProgress(server db.ServerProgress, done bool) map[string]any {
	at := "Server '" + server.Server + "' at address '" + server.Address + "' "
	switch {
	case done:
		return topologyNotification("INFORMATION", "03N85", "ServerCaughtUp", "Server has caught up.", "info: server has caught up.", at+"has caught up.")
	case server.Live:
		return topologyNotification("WARNING", "01N81", "ServerCatchingUp", "Server is still catching up.", "warn: server is catching up.", at+"is still catching up.")
	}
	return topologyNotification("WARNING", "01N82", "ServerNotAvailable", "Server is not available.", "warn: server is not available.", "Server '"+server.Server+"' is not available.")
}

// allocationNotifications returns the notifications about the servers that a
// command on a database chooses. It looks at the state before the command.
func (s *Server) allocationNotifications(c *databaseCommand) []any {
	if s.manager == nil || c.Composite {
		return nil
	}
	switch {
	case c.Verb == "CREATE" && (c.Replace || !s.manager.HasDatabase(c.name)):
		return s.cordonedServers()
	case c.Verb == "ALTER" && c.HasTopology():
		primaries, secondaries := s.manager.RequestedTopology(c.name)
		if primaries == 0 {
			return nil // an error, or nothing with IF EXISTS
		}
		if primaries != max(c.primaries, 1) || secondaries != max(c.secondaries, 0) {
			return s.cordonedServers()
		}
		if c.Access == "" && c.Language == "" && !c.ChangesOptions() {
			return []any{sameTopology()}
		}
	}
	return nil
}

// notingCordonedServers returns the procedures about servers. They add to the
// notifications that a server was already cordoned.
func (s *Server) notingCordonedServers(notifications *[]any) cypher.ServerProcedures {
	return func(user, name string, arguments []any) ([][]any, error) {
		cordoned := name == "dbms.cluster.cordonServer" && s.manager != nil && s.manager.ServerState(arguments[0]) == "Cordoned"
		rows, err := s.callServerProcedure(user, name, arguments)
		if cordoned && err == nil {
			*notifications = append(*notifications, serverAlreadyCordoned(arguments[0].(string)))
		}
		return rows, err
	}
}
