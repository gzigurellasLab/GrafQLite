package cypher

import (
	"os"
	"path/filepath"
	"testing"
)

func setImportDirectory(t *testing.T, directory string) {
	t.Helper()
	if err := SetImportDirectory(directory); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { findDBMSConfigEntry(t, importDirectorySetting).startup = "" })
}

func TestImportDirectoryIsTheRootOfFileURLs(t *testing.T) {
	home := t.TempDir()
	directory := filepath.Join(home, "import")
	if err := os.MkdirAll(filepath.Join(directory, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	for path, content := range map[string]string{"secret.csv": "secret", "import/a.csv": "a", "import/sub/b.csv": "b"} {
		if err := os.WriteFile(filepath.Join(home, path), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	setImportDirectory(t, directory)
	for source, want := range map[string]string{
		"file:///a.csv":                  "a.csv",
		"file:/a.csv":                    "a.csv",
		"a.csv":                          "a.csv",
		"/a.csv":                         "a.csv",
		"file:///sub/b.csv":              "sub/b.csv",
		"file:///sub/../a.csv":           "a.csv",
		"file:///../secret.csv":          "",
		"file:///%2e%2e/secret.csv":      "",
		"file:///..%2fsecret.csv":        "",
		"../secret.csv":                  "",
		"sub/../../secret.csv":           "",
		"file://" + home + "/secret.csv": "",
		home + "/secret.csv":             "",
	} {
		result, err := ExecParams(fixture(t), mustParse(t, "LOAD CSV FROM $source AS record RETURN file()"), Params{"source": source})
		if want == "" {
			if err == nil {
				t.Errorf("%s: read a file outside the import directory: %v", source, result.Rows)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: %v", source, err)
		} else if got, want := result.Rows[0][0], filepath.Join(directory, want); got != want {
			t.Errorf("%s: read %v, want %s", source, got, want)
		}
	}
}

func TestImportDirectoryIsASetting(t *testing.T) {
	row := func() []any {
		return ConfigurationSettingsResult([]string{"server.directories.import"}).Rows[0]
	}
	if got := row(); got[1] != nil || got[3] != nil || got[5] != nil || got[6] != false {
		t.Errorf("without a directory: %v", got)
	}
	directory := t.TempDir()
	setImportDirectory(t, directory)
	if got := row(); got[1] != directory || got[3] != nil || got[5] != directory || got[6] != true {
		t.Errorf("with a directory: %v", got)
	}
}

func TestImportDirectoryMustExist(t *testing.T) {
	file := writeCSV(t, "")
	for _, path := range []string{file, filepath.Join(t.TempDir(), "missing")} {
		if err := SetImportDirectory(path); err == nil {
			t.Errorf("accepted %s", path)
		}
	}
}
