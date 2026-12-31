package db

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// OpenExisting opens the database at path. Unlike Open, it creates none.
func OpenExisting(path string) (*DB, error) {
	if err := checkExists(path); err != nil {
		return nil, err
	}
	return Open(path)
}

// checkExists returns an error if there is no database at path.
func checkExists(path string) error {
	info, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("there is no database at %s", path)
	}
	if err != nil {
		return err
	}
	if strings.HasSuffix(path, ".gqlite") {
		return nil // opening it checks the content
	}
	if info.IsDir() {
		for _, name := range []string{"wal", "snapshot.bin"} {
			if _, err := os.Stat(filepath.Join(path, name)); err == nil {
				return nil
			}
		}
	}
	return fmt.Errorf("%s is not a database", path)
}
