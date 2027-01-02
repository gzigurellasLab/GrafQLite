package bulkimport

import (
	"archive/zip"
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"unicode/utf16"
)

func TestFilePatterns(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"header.csv", "part1.csv", "part2.csv", "part10.csv", "part(1).csv", "2024/a_jan.csv", "2024/x/a_feb.csv", "2025/a_jan.csv", "a_mar.csv"} {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Chdir(root)
	for _, test := range []struct {
		style, pattern string
		want           string
	}{
		{"regex", `part\d+\.csv`, "part1.csv part2.csv part10.csv"},
		{"regex", `part\d{1}.csv`, "part1.csv part2.csv"},
		{"regex", `part(1).csv`, "part(1).csv"}, // a file that exists is no pattern
		{"regex", root + `/part.*[02].csv`, root + "/part2.csv " + root + "/part10.csv"},
		{"regex", `2024/.*`, "2024/a_jan.csv"},
		{"regex", `part\d`, `no file has a name like part\d`},
		{"regex", `part[`, "Unclosed character class"},
		{"regex", `nothing/.*`, "no file has a name like nothing/.*"},
		{"regex", `nothing.csv`, "no file has a name like nothing.csv"},
		{"glob", "part*.csv", "part(1).csv part1.csv part2.csv part10.csv"},
		{"glob", "part?.csv", "part1.csv part2.csv"},
		{"glob", "part[!1].csv", "part2.csv"},
		{"glob", "**/a_{jan,feb}.csv", "2024/a_jan.csv 2024/x/a_feb.csv 2025/a_jan.csv"},
		{"glob", "*/a_*.csv", "2024/a_jan.csv 2025/a_jan.csv"},
		{"glob", root + "/2024/**", root + "/2024/a_jan.csv " + root + "/2024/x/a_feb.csv"},
		{"glob", "./2025/*", "./2025/a_jan.csv"},
		{"glob", "part.+", "no file has a name like part.+"},
		{"none", "part*.csv", "part*.csv"},
	} {
		options := DefaultOptions()
		options.PatternStyle = test.style
		files, err := options.expand([]string{test.pattern})
		got := strings.Join(files, " ")
		if err != nil {
			got = err.Error()
		}
		if got != test.want && (err == nil || !strings.Contains(got, test.want)) {
			t.Errorf("%s %s: got %q, want %q", test.style, test.pattern, got, test.want)
		}
	}
	wrong := newTestImport(t).nodes("N", ":ID\n")
	wrong.options.PatternStyle = "sql"
	wrong.wantError(`"sql" is not a style for patterns`)
}

func TestFilesOfAPatternAreOneSource(t *testing.T) {
	i := newTestImport(t)
	i.file("part1.csv", "1\n")
	i.file("part2.csv", "2\n")
	header := i.file("header.csv", "id:ID\n")
	i.options.Nodes = []Source{{Names: []string{"N"}, Files: []string{header, filepath.Join(filepath.Dir(header), `part\d.csv`)}}}
	i.want(`0 :N id="1"`, `1 :N id="2"`)
}

// zippedFiles returns an archive with these files and folders.
func zippedFiles(t *testing.T, files map[string]string) string {
	t.Helper()
	var out bytes.Buffer
	archive := zip.NewWriter(&out)
	for name, text := range files {
		file, err := archive.Create(name)
		if err == nil && text != "" {
			_, err = file.Write([]byte(text))
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

func TestCompressedFiles(t *testing.T) {
	text := "id:ID\n1\n"
	var gzipped bytes.Buffer
	compress := gzip.NewWriter(&gzipped)
	if _, err := compress.Write([]byte(text)); err != nil {
		t.Fatal(err)
	}
	if err := compress.Close(); err != nil {
		t.Fatal(err)
	}
	for _, content := range []string{gzipped.String(), zippedFiles(t, map[string]string{"nodes.csv": text}), zippedFiles(t, map[string]string{"folder/": "", "folder/nodes.csv": text})} {
		newTestImport(t).nodes("N", content).want(`0 :N id="1"`)
	}
	newTestImport(t).nodes("N", zippedFiles(t, map[string]string{"a.csv": text, "b.csv": text})).wantError("nodes1.csv: the archive has 2 files, not one")
	newTestImport(t).nodes("N", "PK\x03\x04").wantError("nodes1.csv: zip: not a valid zip file")
}

func TestFilesInCloudStorage(t *testing.T) {
	archive := zippedFiles(t, map[string]string{"c.csv": "3\n"})
	files := map[string]string{"/data/in/header.csv": "id:ID\n", "/data/in/part2.csv": "2\n", "/data/in/part1.csv": "1\n", "/data/in/other.zip": archive}
	storage := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("list-type") == "" {
			if _, found := files[r.URL.Path]; !found {
				w.WriteHeader(http.StatusNotFound)
			}
			_, _ = fmt.Fprint(w, files[r.URL.Path])
			return
		}
		_, _ = fmt.Fprint(w, "<ListBucketResult>")
		for name := range files {
			if key := strings.TrimPrefix(name, "/data/"); strings.HasPrefix(key, r.URL.Query().Get("prefix")) {
				_, _ = fmt.Fprintf(w, "<Contents><Key>%s</Key><LastModified>2027-01-01T00:00:00Z</LastModified></Contents>", key)
			}
		}
		_, _ = fmt.Fprint(w, "</ListBucketResult>")
	}))
	defer storage.Close()
	t.Setenv("AWS_ENDPOINT_URL_S3", storage.URL)
	t.Setenv("AWS_ACCESS_KEY_ID", "KEY")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "secret")
	t.Setenv("AWS_REGION", "us-east-1")
	i := newTestImport(t)
	for _, test := range []struct{ style, pattern string }{{"regex", `part\d.csv`}, {"glob", "part*.csv"}} {
		i.options.PatternStyle = test.style
		i.options.Nodes = []Source{{Names: []string{"N"}, Files: []string{"s3://data/in/header.csv", "s3://data/in/" + test.pattern, "s3://data/in/other.zip"}}}
		i.want(`0 :N id="1"`, `1 :N id="2"`, `2 :N id="3"`)
	}
	i.options.Nodes[0].Files[0], i.options.PatternStyle = "s3://data/in/nothing.csv", "none"
	i.wantError("s3://data/in/nothing.csv: ")
}

func TestSplitFiles(t *testing.T) {
	for text, want := range map[string][]string{
		"a.csv, b.csv":             {"a.csv", "b.csv"},
		`a.csv,'b\d{1,5}.csv'`:     {"a.csv", `b\d{1,5}.csv`},
		`a.csv,b\d{1,5}.csv,c.csv`: {"a.csv", `b\d{1,5}.csv`, "c.csv"},
		`"a,b.csv",c`:              {"a,b.csv", "c"},
		"it's.csv,b.csv":           {"it's.csv", "b.csv"},
		"a{.csv,b.csv":             {"a{.csv,b.csv"},
		",,":                       nil,
	} {
		if got := SplitFiles(text); !slices.Equal(got, want) {
			t.Errorf("%s: got %q, want %q", text, got, want)
		}
	}
}

func TestImportOfOtherEncodings(t *testing.T) {
	for name, text := range map[string]string{
		"UTF-8":        "id:ID,name\n1,Zo\u00eb\n",
		"ISO-8859-1":   "id:ID,name\n1,Zo\xeb\n",
		"latin1":       "id:ID,name\n1,Zo\xeb\n",
		"windows-1252": "id:ID,name\n1,Zo\xeb\n",
		"IBM850":       "id:ID,name\n1,Zo\x89\n",
		"UTF-16LE":     littleEndian("id:ID,name\n1,Zo\u00eb\n"),
		"utf-16":       "\xff\xfe" + littleEndian("id:ID,name\n1,Zo\u00eb\n"),
	} {
		i := newTestImport(t).nodes("A", text)
		if err := i.options.SetEncoding(name); err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if got, want := i.run(), []string{`0 :A id="1" name="Zoë"`}; !slices.Equal(got, want) {
			t.Errorf("%s: got %q, want %q", name, got, want)
		}
	}
	options := DefaultOptions()
	for _, name := range []string{"latin99", "", "UTF-7"} {
		if err := options.SetEncoding(name); err == nil || !strings.Contains(err.Error(), "is not a character set that gql can read") {
			t.Errorf("%q: error %v", name, err)
		}
	}
}

func littleEndian(text string) string {
	var out []byte
	for _, unit := range utf16.Encode([]rune(text)) {
		out = binary.LittleEndian.AppendUint16(out, unit)
	}
	return string(out)
}
