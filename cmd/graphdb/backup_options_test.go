package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Commands for neo4j-admin database backup work with all its options.
func TestBackupOptions(t *testing.T) {
	for _, options := range []string{
		"--pagecache=4G --parallel-download --parallel-recovery=false --remote-address-resolution=false --skip-recovery",
		"--additional-config=neo4j.conf --expand-commands --verbose --keep-failed --temp-path=/tmp --split-archive-part-size=0",
	} {
		if _, err := parseServerBackup(append(strings.Fields(options), "--from=localhost", "--to-path=backups", "films")); err != nil {
			t.Errorf("%s: %v", options, err)
		}
	}
	for options, want := range map[string]string{
		"--split-archive-part-size=5G": "does not split", "--unknown": "unknown", "--type=SOME": "SOME",
	} {
		if _, err := parseServerBackup([]string{options, "--from=localhost", "--to-path=backups"}); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", options, err)
		}
	}
}

func TestKeepFailedBackup(t *testing.T) {
	server := startAlone(t)
	folder := t.TempDir()
	server.run("bolt", "neo4j", `CREATE ()`)
	// This user can back up databases, but not read the other users.
	for _, command := range []string{
		`CREATE USER keeper SET PASSWORD 'secret-of-all' CHANGE NOT REQUIRED`, `CREATE ROLE backups`, `GRANT ROLE backups TO keeper`,
		`GRANT ACCESS ON DATABASE * TO backups`, `GRANT EXECUTE ADMIN PROCEDURES ON DBMS TO backups`,
	} {
		server.run("bolt", "system", command)
	}
	for _, option := range []string{"--keep-failed=false", "--keep-failed"} {
		output, err := gqlCommand("backup", "--from", "localhost:"+server.ports[0], "--user", "keeper", "--password", "secret-of-all", "--to-path", folder, option,
			"--include-metadata=users").CombinedOutput()
		if err == nil {
			t.Fatalf("%s", output)
		}
		left, _ := filepath.Glob(filepath.Join(folder, ".backup-*", "*"))
		if keep := option == "--keep-failed"; (len(left) != 0) != keep || keep && !strings.Contains(string(output), filepath.Dir(left[0])) {
			t.Errorf("%s: %s leaves %q", option, output, left)
		}
	}
	if entries, _ := os.ReadDir(folder); len(entries) != 1 {
		t.Errorf("%d directories", len(entries))
	}
}
