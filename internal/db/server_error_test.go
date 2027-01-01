package db

import (
	"errors"
	"testing"
)

func TestErrorsOfServerCommands(t *testing.T) {
	m := openManager(t, t.TempDir())
	local := m.topology.Servers[0].ID
	for _, name := range []string{"free", "other", "ready"} {
		if _, err := m.CreateServer(name, "127.0.0.1:1"); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"ready", "other"} {
		if err := m.EnableServer(name, map[string]any{"modeConstraint": "SECONDARY"}); err != nil {
			t.Fatal(err)
		}
	}
	alter := func(options map[string]any) func() error {
		return func() error { return m.AlterServer("ready", options) }
	}
	for _, test := range []struct {
		run                     func() error
		status, command, reason string
	}{
		{func() error { return m.EnableServer("nope", nil) }, "51N48", "enable server 'nope'.", "Server 'nope' does not exist."},
		{func() error { return m.AlterServer("free", nil) }, "51N46", "alter server 'free'.", "Server 'free' is not enabled."},
		{alter(map[string]any{"tags": []any{"eu,west"}}), "51N46", "alter server 'ready'.", `Server tag "eu,west" is invalid, due to the inclusion of ",".`},
		{alter(map[string]any{"colour": "red"}), "51N46", "alter server 'ready'.", "Unsupported server option 'colour'."},
		{func() error { return m.RenameServer("ready", "other") }, "51N47", "rename server 'ready'.", "Server 'other' already exists."},
		{func() error { return m.DropServer("ready") }, "51N44", "drop server 'ready'.", "Server 'ready' must be deallocated before it can be dropped."},
		{func() error { return m.DropServer(local) }, "51N44", "drop server '" + local + "'.", "The local server cannot be dropped."},
		{func() error { return m.CordonServer("free") }, "51N45", "cordon server 'free'.", "Server 'free' cannot be cordoned from state Free."},
		{func() error { _, err := m.DeallocateServers([]string{"ready", "nope"}, true); return err }, "51N43", "deallocate server(s) 'ready', 'nope'.", "Server 'nope' does not exist."},
		{func() error { _, err := m.DeallocateServers([]string{local}, false); return err }, "51N43", "deallocate server(s) '" + local + "'.", "Can't move databases with only one primary: [neo4j]."},
	} {
		err := test.run()
		var command *CommandError
		if !errors.As(err, &command) || command.GQLStatus() == nil || command.GQLStatus().Cause == nil {
			t.Errorf("%s: %v", test.reason, err)
			continue
		}
		status := command.GQLStatus()
		if want := "Could not " + test.command + " " + test.reason; err.Error() != want || command.Code != "Neo.ClientError.Statement.ArgumentError" {
			t.Errorf("got %s %q, want %q", command.Code, err, want)
		}
		if status.Code != test.status || status.Message != "Cannot "+test.command {
			t.Errorf("status %s %q, want %s %q", status.Code, status.Message, test.status, "Cannot "+test.command)
		}
		if want := "Server or database admin operation not possible. Reason: " + test.reason; status.Cause.Code != "51N41" || status.Cause.Message != want {
			t.Errorf("cause %s %q, want %q", status.Cause.Code, status.Cause.Message, want)
		}
	}
	m.topology.Servers[0].DeniedDatabases = []string{"neo4j"}
	_, reallocation := m.ReallocateDatabases(true)
	_, creation := m.CreateServer("ready", "127.0.0.1:1")
	for want, err := range map[string]error{
		"51N54 Failed to calculate reallocation for databases. No enabled server is eligible to host database 'neo4j'.": reallocation,
		"51N41 Server or database admin operation not possible. Reason: Server 'ready' already exists.":                 creation,
	} {
		var command *CommandError
		if !errors.As(err, &command) || command.GQLStatus().Code+" "+command.GQLStatus().Message != want {
			t.Errorf("got %v, want %s", err, want)
		}
	}
}
