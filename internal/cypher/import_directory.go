package cypher

import (
	"fmt"
	"os"
	"path/filepath"
)

const importDirectorySetting = "server.directories.import"

// SetImportDirectory makes a directory the root of the files that LOAD CSV can
// read. Call it before the first query runs.
func SetImportDirectory(directory string) error {
	info, err := os.Stat(directory)
	if err != nil {
		return fmt.Errorf("import directory: %w", err)
	}
	if !info.IsDir() {
		return fmt.Errorf("import directory: %s is not a directory", directory)
	}
	absolute, err := filepath.Abs(directory)
	if err != nil {
		return fmt.Errorf("import directory: %w", err)
	}
	configEntry(importDirectorySetting).startup = absolute
	return nil
}

func configEntry(name string) *dbmsConfigEntry {
	for i := range dbmsConfigEntries {
		if dbmsConfigEntries[i].name == name {
			return &dbmsConfigEntries[i]
		}
	}
	panic("no setting " + name)
}

// importPath returns where a path of LOAD CSV is. With an import directory, no
// path leaves it, however many ".." it has; as in Neo4j, links in it can.
func importPath(path string) string {
	directory := configEntry(importDirectorySetting).startup
	if directory == "" {
		return path
	}
	return filepath.Join(directory, filepath.Clean("/"+path))
}
