package db

import (
	"os"
	"path/filepath"
	"testing"
)

// A damaged catalog must not be taken for a shorter or an empty one.
func TestManagerRefusesDamagedCatalogs(t *testing.T) {
	for _, name := range []string{
		aliasesCatalog, remoteAliasesFile, compositesCatalog, offlineCatalog, defaultDatabaseCatalog,
		defaultLanguagesCatalog, databaseOptionsCatalog, quarantineCatalog, databaseLifecycleCatalogFile, topologyCatalogFile,
	} {
		for _, content := range []string{"", "{", "{} {}", "[1]"} {
			root := t.TempDir()
			if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			if m, err := OpenManager(root); err == nil {
				_ = m.Close()
				t.Errorf("%s with %q is accepted", name, content)
			}
		}
	}
}
