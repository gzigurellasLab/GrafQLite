package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestValidateConfig(t *testing.T) {
	for _, test := range []struct {
		name, content string
		arguments     []string
		status        int
		want          string // FILE is the path
	}{
		{"good", "db.transaction.timeout=5s\n", nil, 0, "FILE: no problems found.\n"},
		{"ignored", "db.transaction.timeout=5s\nserver.jvm.additional=-XX:+UseG1GC\n", nil, 0,
			"GrafQLite has no use for these settings and ignores them: server.jvm.additional\nFILE: no problems found.\n"},
		{"unknown names are allowed", "a.b=1\nserver.config.strict_validation.enabled=false\n", nil, 0,
			"GrafQLite has no use for these settings and ignores them: a.b\nFILE: no problems found.\n"},
		{"a line", "db.transaction.timeout\n", nil, 78, "FILE, line 1: expected NAME=VALUE\n"},
		{"a command that is not allowed", "db.transaction.timeout=$(echo 5s)\n", nil, 78,
			"FILE, line 1: db.transaction.timeout has a command, which needs --expand-commands\n"},
		{"a command", "db.transaction.timeout=$(echo 5s)\n", []string{"--expand-commands"}, 0, "FILE: no problems found.\n"},
	} {
		file := filepath.Join(t.TempDir(), "neo4j.conf")
		if err := os.WriteFile(file, []byte(test.content), 0o600); err != nil {
			t.Fatal(err)
		}
		output, status := validate(t, file, test.arguments...)
		if output != test.want || status != test.status {
			t.Errorf("%s: got status %d and\n%s\nwant %d and\n%s", test.name, status, output, test.status, test.want)
		}
	}
}

// All problems are in one answer, so that one can correct them together.
func TestValidateConfigFindsAllProblems(t *testing.T) {
	file := filepath.Join(t.TempDir(), "neo4j.conf")
	if err := os.WriteFile(file, []byte("a.b=1\ndb.transaction.timeout=soon\nserver.bolt.listen_address=:7777\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	output, status := validate(t, file)
	for _, part := range []string{"a.b", "db.transaction.timeout", "FILE: 2 problems found.\n"} {
		if !strings.Contains(output, part) {
			t.Errorf("%q is not in\n%s", part, output)
		}
	}
	if status != 78 {
		t.Errorf("status %d", status)
	}
	if output, status := validate(t, file+".missing"); status == 0 {
		t.Errorf("a missing file is valid: %s", output)
	}
}

// validate returns the output, with FILE in place of the path, and the status.
func validate(t *testing.T, file string, arguments ...string) (string, int) {
	t.Helper()
	output, err := gqlCommand(append([]string{"validate-config", file}, arguments...)...).CombinedOutput()
	var failed *exec.ExitError
	if err != nil && !errors.As(err, &failed) {
		t.Fatal(err)
	}
	status := 0
	if failed != nil {
		status = failed.ExitCode()
	}
	return strings.ReplaceAll(string(output), file, "FILE"), status
}
