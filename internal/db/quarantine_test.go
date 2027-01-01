package db

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
)

func TestQuarantineOfDatabase(t *testing.T) {
	root := t.TempDir()
	m := openManager(t, root)
	for _, name := range []string{"films", "garden"} {
		if err := m.Create(name); err != nil {
			t.Fatal(err)
		}
	}
	rowsIn(t, m, "films", "CREATE (:Film {name: 'Alien'})")
	check := func(when, name, requested, current, message string) {
		t.Helper()
		got := statusOf(t, m, name)
		if got.RequestedStatus != requested || got.CurrentStatus != current || got.StatusMessage != message {
			t.Errorf("%s: %s is %s, %s, %q; want %s, %s, %q", when, name, got.RequestedStatus, got.CurrentStatus, got.StatusMessage, requested, current, message)
		}
	}
	restart := func() {
		t.Helper()
		if err := m.Close(); err != nil {
			t.Fatal(err)
		}
		m = openManager(t, root)
	}
	lift := func(name string) {
		t.Helper()
		if err := m.LiftQuarantine(m.LocalServerID(), name, "keepStateKeepStore"); err != nil {
			t.Fatal(err)
		}
	}
	at := time.Date(2026, 5, 4, 3, 2, 1, 41_000_000, time.UTC)
	if err := m.Quarantine("films", "ann", "disk", at); err != nil {
		t.Fatal(err)
	}
	const message = "By ann at 2026-05-04T03:02:01.041Z: disk"
	check("quarantine", "films", "online", "quarantined", message)
	check("quarantine", "garden", "online", "online", "")
	if got := statusOf(t, m, "films"); got.Role != "unknown" || got.Writer {
		t.Errorf("role %q, writer %v", got.Role, got.Writer)
	}
	var command *CommandError
	if _, err := m.QueryParams("films", "RETURN 1", nil); !errors.As(err, &command) || command.Code != "Neo.TransientError.General.DatabaseUnavailable" {
		t.Errorf("query: %v", err)
	}
	if err := m.Start("films"); err == nil || !strings.Contains(err.Error(), "quarantined") {
		t.Errorf("START: %v", err)
	}
	if err := m.RecreateDatabaseClearData("films"); err == nil || !strings.Contains(err.Error(), "quarantined") {
		t.Errorf("recreate: %v", err)
	}
	if err := m.Create("films"); err == nil {
		t.Error("created a second films")
	}
	restart()
	check("restart", "films", "online", "quarantined", message)
	lift("films")
	check("lifted", "films", "online", "online", "")
	if rows := rowsIn(t, m, "films", "MATCH (f:Film) RETURN f.name"); !strings.Contains(rows, "Alien") {
		t.Errorf("films after the quarantine: %s", rows)
	}
	restart()
	check("lifted and restarted", "films", "online", "online", "")

	// START and STOP change what happens afterwards.
	if err := m.Quarantine("films", "ann", "", at); err != nil {
		t.Fatal(err)
	}
	if err := m.Stop("films"); err != nil {
		t.Fatal(err)
	}
	restart()
	check("stopped", "films", "offline", "quarantined", "By ann at 2026-05-04T03:02:01.041Z: No reason given")
	lift("films")
	check("stopped and lifted", "films", "offline", "offline", "")
	if err := m.Quarantine("films", "ann", "", at); err != nil {
		t.Fatal(err)
	}
	if err := m.Start("films"); err == nil {
		t.Error("started in quarantine")
	}
	lift("films")
	check("started and lifted", "films", "online", "online", "")

	if err := m.Quarantine("films", "ann", "", at); err != nil {
		t.Fatal(err)
	}
	if err := m.Drop("films"); err != nil {
		t.Fatal(err)
	}
	if err := m.Create("films"); err != nil {
		t.Fatal(err)
	}
	restart()
	check("dropped and created", "films", "online", "online", "")
}

func TestErrorsOfQuarantine(t *testing.T) {
	m := openManager(t, t.TempDir())
	if err := m.CreateComposite("all"); err != nil {
		t.Fatal(err)
	}
	here := m.LocalServerID()
	at := time.Now()
	for _, test := range []struct {
		err       error
		procedure string
		reason    string
	}{
		{m.LiftQuarantine("0c000000", "neo4j", ""), "dbms.unquarantineDatabase", "Cannot find server: 0c000000"},
		{m.LiftQuarantine(here, "nope", ""), "dbms.unquarantineDatabase", "Database 'nope' does not exist"},
		{m.LiftQuarantine(here, "neo4j", ""), "dbms.unquarantineDatabase", "Database 'neo4j' is not quarantined"},
		{m.Quarantine("nope", "ann", "", at), "dbms.quarantineDatabase", "Database 'nope' does not exist"},
		{m.Quarantine("all", "ann", "", at), "dbms.quarantineDatabase", "'all' is a composite database"},
		{m.Quarantine("system", "ann", "", at), "dbms.quarantineDatabase", "The system database cannot be quarantined"},
	} {
		var command *CommandError
		if !errors.As(test.err, &command) {
			t.Errorf("%s: %v", test.reason, test.err)
			continue
		}
		if want := "Failed to invoke procedure `" + test.procedure + "`: Caused by: " + test.reason; command.Code != "Neo.ClientError.Procedure.ProcedureCallFailed" || command.Error() != want {
			t.Errorf("%s %s\nwant %s", command.Code, command, want)
		}
		var codes []string
		for status := gqlstatus.Of(test.err); status != nil; status = status.Cause {
			codes = append(codes, status.Code)
		}
		if !slices.Equal(codes, []string{"52N02", "52N17"}) {
			t.Errorf("%s: statuses %v", test.reason, codes)
		}
	}
	if err := m.Quarantine("neo4j", "ann", "", at); err != nil {
		t.Fatal(err)
	}
	for operation, want := range map[string]string{
		"replaceStateReplaceStore": "would delete the only copy", "nope": "Unknown operation 'nope'",
	} {
		if err := m.LiftQuarantine(here, "neo4j", operation); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", operation, err)
		}
	}
	if err := m.LiftQuarantine(here, "neo4j", "replaceStateKeepStore"); err != nil {
		t.Error(err)
	}
}
