package main

import (
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestHTTPLog(t *testing.T) {
	logs := t.TempDir()
	address := freeAddress(t)
	startAlone(t, "server.directories.logs="+logs, "dbms.logs.http.enabled=true", "server.http.listen_address="+address)
	client := &httpClient{t: t, url: "http://" + address, login: "neo4j:secret-of-all"}
	client.wait()
	_, answer := client.ask(http.MethodPost, "/db/neo4j/query/v2?a=b%20c", `{"statement": "RETURN 1"}`, `User-Agent: my "agent"`, "Referer: http://site.example/")
	client.login = "neo4j:wrong"
	client.ask(http.MethodPost, "/db/neo4j/query/v2", `{"statement": "RETURN 1"}`)

	// The server writes an entry after the client has its answer.
	var lines []string
	for begin := time.Now(); ; time.Sleep(10 * time.Millisecond) {
		file, err := os.ReadFile(filepath.Join(logs, "http.log"))
		if err != nil {
			t.Fatal(err)
		}
		lines = strings.Split(strings.TrimSpace(string(file)), "\n")
		if strings.Contains(lines[len(lines)-1], `query/v2" 401`) {
			break
		}
		if time.Since(begin) > 10*time.Second {
			t.Fatalf("%s", file)
		}
	}
	start := `^\d{4}-\d\d-\d\d \d\d:\d\d:\d\d\.\d{3}\+0000 INFO  127\.0\.0\.1 - 0 \[\w{3} \w{3} \d\d \d\d:\d\d:\d\d UTC \d{4}\] "http://` + regexp.QuoteMeta(address)
	for i, want := range []string{
		`/db/neo4j/query/v2\?a=b%20c" 202 ` + strconv.Itoa(len(answer)) + ` "http://site\.example/" "my \\"agent\\"" \d+$`,
		`/db/neo4j/query/v2" 401 \d+ "" "Go-http-client/1\.1" \d+$`,
	} {
		if got := lines[len(lines)-2+i]; !regexp.MustCompile(start + want).MatchString(got) {
			t.Errorf("%s\ndoes not match\n%s", got, start+want)
		}
	}
}
