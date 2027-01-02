package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/db"
	"github.com/gzigurellasLab/GrafQLite/internal/storage"
)

// writeBackups writes archives of a database: a full one, and then count ones
// that each have another node.
func writeBackups(t *testing.T, folder, name string, count int) []string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name+".gqlite")
	request := storage.BackupRequest{Database: name, DatabaseID: "0123456789ABCDEF0123456789ABCDEF", Compress: true}
	var archives []string
	for i := range count + 1 {
		d, err := db.OpenSingleFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := d.Query(`CREATE ()`); err != nil {
			t.Fatal(err)
		}
		if err := d.Close(); err != nil {
			t.Fatal(err)
		}
		store, err := storage.OpenSingleFile(path, 0)
		if err != nil {
			t.Fatal(err)
		}
		archive, err := store.OnlineBackup(request)
		if err := errors.Join(err, store.Close()); err != nil {
			t.Fatal(err)
		}
		file := filepath.Join(folder, name+"-2027-01-0"+string(rune('1'+i))+"T10-00-00.backup")
		if err := os.WriteFile(file, archive, 0o600); err != nil {
			t.Fatal(err)
		}
		information, err := storage.ReadBackupInformation(file)
		if err != nil {
			t.Fatal(err)
		}
		request.After, request.Metadata, archives = &information.Position, information.Metadata, append(archives, file)
	}
	return archives
}

func TestAggregateBackup(t *testing.T) {
	folder := t.TempDir()
	first, second := writeBackups(t, folder, "first", 2), writeBackups(t, folder, "second", 1)
	run := func(arguments ...string) string {
		t.Helper()
		output, err := gqlCommand(append([]string{"aggregate-backup"}, arguments...)...).CombinedOutput()
		if err != nil {
			return "error: " + string(output)
		}
		return string(output)
	}
	count := func(pattern string) int {
		found, _ := filepath.Glob(filepath.Join(folder, pattern))
		return len(found)
	}
	for _, wrong := range [][]string{
		{}, {"--from-path", folder}, {"--from-path", folder, "third"}, {"--from-path", first[2], "first"}, {"--from-path", folder + "/nothing"},
	} {
		if output := run(wrong...); !strings.HasPrefix(output, "error: ") {
			t.Errorf("%q: %s", wrong, output)
		}
	}
	if output := run("--from-path", first[1], "--keep-old-backup"); !strings.Contains(output, "from 2 archives") || count("first-*") != 4 {
		t.Errorf("%s, %d files", output, count("first-*"))
	}
	if output := run("--from-path="+folder, "*"); !strings.Contains(output, "backup OK") || count("second-*") != 1 {
		t.Errorf("%s, %d files", output, count("second-*"))
	}
	if _, err := os.Stat(second[0]); err == nil {
		t.Error("the old archive is there")
	}
	files, _, err := storage.BackupsIn(folder)
	if err != nil {
		t.Fatal(err)
	}
	last, err := latestBackups(files, "FIRST")
	if err != nil || len(last) != 1 || !last[0].Full {
		t.Fatalf("%+v, %v", last, err)
	}
	(&backedUp{t: t}).wantNodes(last[0].Path, 3)
	if output := run("--from-path", folder, "first"); !strings.Contains(output, "already") {
		t.Error(output)
	}
	if hidden := count(".*"); hidden != 0 {
		t.Errorf("%d temporary files", hidden)
	}
}
