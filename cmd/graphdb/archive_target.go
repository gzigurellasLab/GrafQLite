package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/db"
)

// archiveTarget is where a command writes an archive in place of a database.
type archiveTarget struct {
	folder    string
	compress  bool
	temporary string // a directory for an archive that goes to a cloud, or ""
}

// write calls a function that makes a database, and returns the name of the
// archive of it. The database does not stay.
func (t archiveTarget) write(name string, makeDatabase func(file string) error) (string, error) {
	folder, err := openBackupFolder(t.folder)
	if err != nil {
		return "", err
	}
	workplace, err := folder.workplace(t.temporary)
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(workplace) //nolint:errcheck
	file, part := filepath.Join(workplace, name+".gqlite"), filepath.Join(workplace, "archive")
	if err := makeDatabase(file); err != nil {
		return "", err
	}
	if err := db.WriteArchive(file, name, part, t.compress); err != nil {
		return "", err
	}
	return folder.add(context.Background(), part, name)
}

// isBackup reads --source-format or --target-format, which a location has to go
// with.
func isBackup(side, format, location string) (bool, error) {
	backup := strings.EqualFold(format, "backup")
	switch {
	case !backup && !strings.EqualFold(format, "database"):
		return false, fmt.Errorf("--%s-format: the format is database or backup", side)
	case backup && location == "":
		return false, fmt.Errorf("--%s-format=backup needs --%[1]s-location, where the archive is", side)
	case !backup && location != "":
		return false, fmt.Errorf("--%s-location is only with --%[1]s-format=backup", side)
	}
	return backup, nil
}

// databaseName returns the name of the database in a file.
func databaseName(path string) string { return strings.TrimSuffix(filepath.Base(path), ".gqlite") }
