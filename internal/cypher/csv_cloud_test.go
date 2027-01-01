package cypher

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// serveObjects answers for Amazon S3 with the objects, by bucket and name.
func serveObjects(t *testing.T, objects map[string]string) {
	t.Helper()
	storage := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		object, found := objects[strings.TrimPrefix(r.URL.Path, "/")]
		if !found || !strings.Contains(r.Header.Get("Authorization"), "Credential=KEY/") {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte("<Error><Code>AccessDenied</Code></Error>"))
			return
		}
		_, _ = w.Write([]byte(object))
	}))
	t.Cleanup(storage.Close)
	t.Setenv("AWS_ENDPOINT_URL_S3", storage.URL)
	t.Setenv("AWS_ACCESS_KEY_ID", "KEY")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "secret")
}

func TestLoadCSVFromGoogleCloud(t *testing.T) {
	storage := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(r.URL.Path))
	}))
	t.Cleanup(storage.Close)
	t.Setenv("STORAGE_EMULATOR_HOST", storage.URL)
	t.Setenv("CLOUDSDK_CONFIG", t.TempDir())
	t.Setenv("GCE_METADATA_HOST", "none")
	result := run(t, graph.New(), "LOAD CSV FROM 'gs://bands/2026/artists.csv' AS line RETURN line[0]")
	if got := fmt.Sprint(result.Rows); got != "[[/bands/2026/artists.csv]]" {
		t.Errorf("rows %s", got)
	}
}

func TestLoadCSVFromS3(t *testing.T) {
	serveObjects(t, map[string]string{"bands/2026/artists.csv": "name,year\nABBA,1992\nRoxette,1986\n"})
	g := graph.New()
	result := run(t, g, "LOAD CSV WITH HEADERS FROM 's3://bands/2026/artists.csv' AS line RETURN line.name, line.year, linenumber()")
	want := "[[ABBA 1992 2] [Roxette 1986 3]]"
	if got := fmt.Sprint(result.Rows); got != want {
		t.Errorf("rows %s, want %s", got, want)
	}
	for query, want := range map[string]string{
		"LOAD CSV FROM 's3://bands/other.csv' AS line RETURN line": "Cannot load from URL 's3://bands/other.csv': Couldn't load the external resource at: s3://bands/other.csv (the storage answers 403 Forbidden (AccessDenied))",
		"LOAD CSV FROM 's3://bands' AS line RETURN line":           "Invalid URL 's3://bands': no object",
	} {
		if err := runErr(t, g, query); !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", query, err, want)
		}
	}
}

// The settings decide which host has the objects of Azure.
func TestAddressOfCSVInAzure(t *testing.T) {
	startWith(t, azureSuffixSetting+"=blob.example")
	address, err := CloudAddress("azb://music/bands/2026/artists.csv")
	if err != nil || address.String() != "https://music.blob.example/bands/2026/artists.csv" {
		t.Errorf("address %v, %v", address, err)
	}
}
