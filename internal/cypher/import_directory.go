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
	importDirectoryEntry().startup = absolute
	return nil
}

func importDirectoryEntry() *dbmsConfigEntry {
	for i := range dbmsConfigEntries {
		if dbmsConfigEntries[i].name == importDirectorySetting {
			return &dbmsConfigEntries[i]
		}
	}
	panic("no setting " + importDirectorySetting)
}

// importPath returns where a path of LOAD CSV is. With an import directory, no
// path leaves it, however many ".." it has; as in Neo4j, links in it can.
func importPath(path string) string {
	directory := importDirectoryEntry().startup
	if directory == "" {
		return path
	}
	return filepath.Join(directory, filepath.Clean("/"+path))
}
