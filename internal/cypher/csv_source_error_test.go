package cypher

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
)

func TestErrorsOfCSVSources(t *testing.T) {
	server := httptest.NewServer(http.NotFoundHandler())
	defer server.Close()
	unused := httptest.NewServer(http.NotFoundHandler())
	closed := unused.URL
	unused.Close()
	missing := filepath.Join(t.TempDir(), "missing.csv")
	notRead := func(source, cause string) string {
		return "Cannot load from URL '" + source + "': Couldn't load the external resource at: " + source + " (" + cause + ")"
	}
	directory := filepath.ToSlash(t.TempDir())
	for source, want := range map[string]string{
		"":                    "Invalid URL '': no protocol: ",
		"http://":             "Invalid URL 'http://': Expected authority at index 7: http://",
		"https:///x":          "Invalid URL 'https:///x': Expected authority at index 8: https:///x",
		"gopher://x":          "Invalid URL 'gopher://x': unknown protocol: gopher",
		"http://a b/x":        "Invalid URL 'http://a b/x': Illegal character in authority at index 8: http://a b/x",
		"http://h/𝒳 b":        "Invalid URL 'http://h/𝒳 b': Illegal character in path at index 11: http://h/𝒳 b",
		"http://h/a[":         "Invalid URL 'http://h/a[': Illegal character in path at index 10: http://h/a[",
		"http://h/a?b[ c":     "Invalid URL 'http://h/a?b[ c': Illegal character in query at index 13: http://h/a?b[ c",
		"http://h/a#b#c":      "Invalid URL 'http://h/a#b#c': Illegal character in fragment at index 12: http://h/a#b#c",
		"http://h/a%2":        "Invalid URL 'http://h/a%2': Malformed escape pair at index 10: http://h/a%2",
		"file:///no file":     "Invalid URL 'file:///no file': Illegal character in path at index 10: file:///no file",
		closed + "/x":         notRead(closed+"/x", "connection refused"),
		"file:x":              "Cannot load from URL 'file:x': URI is not hierarchical",
		"file://host/x":       "Cannot load from URL 'file://host/x': file URL may not contain an authority section (i.e. it should be 'file:///')",
		missing:               notRead(missing, "no such file or directory"),
		"file://" + missing:   notRead("file://"+missing, "no such file or directory"),
		"file://" + directory: notRead("file://"+directory, "is a directory"),
		server.URL + "/x":     notRead(server.URL+"/x", "HTTP status 404 Not Found"),
	} {
		_, err := ExecParams(fixture(t), mustParse(t, "LOAD CSV FROM $source AS record RETURN record"), Params{"source": source})
		if err == nil || err.Error() != "cypher: "+want {
			t.Errorf("%q: got %v, want %s", source, err, want)
			continue
		}
		if !errors.As(err, new(*CSVSourceError)) {
			t.Errorf("%q: got a %T", source, err)
		}
		if status := gqlstatus.Of(err); status == nil || status.Code != "22000" || status.Cause == nil || status.Cause.Code != "22N43" {
			t.Errorf("%q: got the status %v", source, status)
		}
	}
}

func TestFileURLsOfCSV(t *testing.T) {
	path := writeCSV(t, "a\n")
	for _, source := range []string{path, "file://" + path, "file:" + path, "FILE://" + path, "file://localhost" + path} {
		result, err := ExecParams(fixture(t), mustParse(t, "LOAD CSV FROM $source AS record RETURN record[0], file()"), Params{"source": source})
		if err != nil {
			t.Errorf("%s: %v", source, err)
		} else if result.Rows[0][0] != "a" || result.Rows[0][1] != path {
			t.Errorf("%s: got %v", source, result.Rows)
		}
	}
}

func TestWrongValuesOfLoadCSV(t *testing.T) {
	testExplainedErrors(t, []explainedError{
		{"CYPHER 25 LOAD CSV FROM 'x' AS r FIELDTERMINATOR ',,' RETURN r", "syntax", "CSV field terminator can only be one character wide", "42001", "42I05 The FIELDTERMINATOR"},
		{"CYPHER 25 UNWIND [1, 'a'] AS u LOAD CSV FROM u AS r RETURN r", "type", "Expected the URL of LOAD CSV to be a String, but got: Long(1)", "22G03", "22N01 Expected the value 1 to be of type STRING"},
		{"CYPHER 25 LOAD CSV FROM null AS r RETURN r", "type", "Expected the URL of LOAD CSV to be a String, but got: NO_VALUE", "22G03", "22N01 Expected the value NO_VALUE to be of type STRING"},
	})
	path := writeCSV(t, "a\n")
	for _, terminator := range []any{"", ",,", 1, nil} {
		_, err := ExecParams(fixture(t), mustParse(t, "LOAD CSV FROM $file AS r FIELDTERMINATOR $terminator RETURN r"), Params{"file": path, "terminator": terminator})
		if err == nil || err.Error() != "cypher: CSV field terminator can only be one character wide" {
			t.Errorf("%v: got %v", terminator, err)
		}
	}
}
