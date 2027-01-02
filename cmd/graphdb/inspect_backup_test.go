package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestInspectBackup(t *testing.T) {
	folder := t.TempDir()
	first, second := writeBackups(t, folder, "first", 2), writeBackups(t, folder, "second", 0)
	if err := os.WriteFile(filepath.Join(folder, "broken.backup"), []byte("nothing"), 0o600); err != nil {
		t.Fatal(err)
	}
	run := func(arguments ...string) (output, problems string, err error) {
		t.Helper()
		var out, other strings.Builder
		command := gqlCommand(arguments...)
		command.Stdout, command.Stderr = &out, &other
		err = command.Run()
		return out.String(), other.String(), err
	}
	files := func(arguments ...string) []string {
		t.Helper()
		output, _, err := run(append([]string{"inspect-backup", "--format=json"}, arguments...)...)
		if err != nil {
			t.Fatalf("%q: %v", arguments, err)
		}
		var backups []struct{ File string }
		if err := json.Unmarshal([]byte(output), &backups); err != nil {
			t.Fatalf("%q: %v in %s", arguments, err, output)
		}
		names := []string{}
		for _, backup := range backups {
			names = append(names, strings.TrimPrefix(backup.File, "file://"))
		}
		return names
	}
	for _, test := range []struct {
		arguments, want []string
	}{
		{[]string{folder}, []string{second[0], first[2], first[1], first[0]}},
		{[]string{folder, "--database=first"}, []string{first[2], first[1], first[0]}},
		{[]string{folder, "--latest-backup"}, []string{second[0], first[2]}},
		{[]string{folder, "--latest-chain", "--database", "first"}, first},
		{[]string{first[1], "--latest-chain"}, first[:2]},
		{[]string{first[1]}, first[1:2]},
	} {
		if got := files(test.arguments...); !slices.Equal(got, test.want) {
			t.Errorf("%q: %q\nwant %q", test.arguments, got, test.want)
		}
	}

	output, problems, err := run("inspect-backup", folder)
	lines := strings.Split(strings.TrimSpace(output), "\n")
	if err != nil || len(lines) != 5 || !strings.Contains(problems, "broken.backup") {
		t.Fatalf("%v, %s%s", err, output, problems)
	}
	var head, row []string
	for i, line := range lines {
		if len(line) != len(lines[0]) {
			t.Errorf("line %d is not as long as the first one", i)
		}
		var cells []string
		for cell := range strings.SplitSeq(strings.Trim(line, "|"), "|") {
			cells = append(cells, strings.TrimSpace(cell))
		}
		if i == 0 {
			head = cells
		} else if strings.HasSuffix(cells[0], filepath.Base(first[1])) {
			row = cells
		}
	}
	if want := []string{"FILE", "DATABASE", "DATABASE ID", "TIME (UTC)", "FULL", "COMPRESSED", "LOWEST TX", "HIGHEST TX", "STORE ID HASH", "RECOVERED", "LOWEST LOG POSITION", "HIGHEST LOG POSITION"}; !slices.Equal(head, want) {
		t.Errorf("head %q", head)
	}
	if len(row) != 12 {
		t.Fatalf("row %q", row)
	}
	row[3], row[8] = "", ""
	if want := []string{"file://" + first[1], "first", "01234567-89ab-cdef-0123-456789abcdef", "", "false", "true", "2", "2", "", "false", "2", "2"}; !slices.Equal(row, want) {
		t.Errorf("row %q", row)
	}
	if older, _, err := run("backup", "--inspect-path="+folder); err != nil || older != output {
		t.Errorf("gql backup --inspect-path: %v, %s", err, older)
	}

	for _, wrong := range [][]string{
		{}, {folder, "--latest-backup", "--latest-chain"}, {folder + "/nothing"}, {folder, "--format=xml"}, {filepath.Join(folder, "broken.backup")},
	} {
		if output, _, err := run(append([]string{"inspect-backup"}, wrong...)...); err == nil {
			t.Errorf("%q: %s", wrong, output)
		}
	}
}
