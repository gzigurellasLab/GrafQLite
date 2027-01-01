package boltserver

import (
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// loggedServer returns a client of a server with a query log, and a function
// that returns the new entries, without what differs between two runs.
func loggedServer(t *testing.T) (*boltClient, func() []string) {
	t.Helper()
	directory := t.TempDir()
	server := newProtocolServer(t)
	if err := server.OpenQueryLog(directory); err != nil {
		t.Fatal(err)
	}
	varying := regexp.MustCompile(`^\d{4}-\d\d-\d\d \d\d:\d\d:\d\d\.\d{3}\+0000 |\b\d+ ms|\bid:\d+|/127\.0\.0\.1:\d+`)
	read := 0
	return dialBolt(t, server), func() []string {
		content, err := os.ReadFile(filepath.Join(directory, "query.log"))
		if err != nil {
			t.Fatal(err)
		}
		entries := strings.Split(string(content), "\n")
		entries = entries[:len(entries)-1]
		added := slices.Clone(entries[read:])
		read = len(entries)
		for i, entry := range added {
			if !varying.MatchString(entry) {
				t.Errorf("no time in %q", entry)
			}
			added[i] = varying.ReplaceAllStringFunc(entry, func(text string) string {
				return strings.TrimLeft(regexp.MustCompile(`\d`).ReplaceAllString(text, ""), "-+:. ")
			})
		}
		return added
	}
}

func changeSetting(t *testing.T, client *boltClient, name, value string) {
	t.Helper()
	set := func(value string) {
		client.expect(msgSuccess, msgRun, "CALL dbms.setConfigValue($name, $value)", map[string]any{"name": name, "value": value}, map[string]any{})
		client.expect(msgSuccess, msgReset)
	}
	set(value)
	t.Cleanup(func() {
		client.ask(msgReset) // after an error
		set("")
	})
}

func TestQueryLog(t *testing.T) {
	const session = "bolt-session\tbolt\ttest/1\t\tclient/...:\tserver/...:>\tneo4j -  - "
	for _, test := range []struct {
		name     string
		settings []string
		query    string
		fails    bool
		want     []string // without the part with the session
	}{
		{"start and end", nil, "RETURN $a AS x", false, []string{
			"INFO  Query started: |RETURN $a AS x - {a: 'it\\'s', b: [1, {c: null}]} - {app: 'test'}",
			"INFO  |RETURN $a AS x - {a: 'it\\'s', b: [1, {c: null}]} - {app: 'test'}"}},
		{"only the end", []string{"db.logs.query.enabled=INFO"}, "RETURN 1 AS x", false, []string{
			"INFO  |RETURN 1 AS x - {a: 'it\\'s', b: [1, {c: null}]} - {app: 'test'}"}},
		{"nothing", []string{"db.logs.query.enabled=OFF"}, "RETURN 1 AS x", false, nil},
		{"fast query", []string{"db.logs.query.enabled=INFO", "db.logs.query.threshold=1h"}, "RETURN 1 AS x", false, nil},
		{"no parameters", []string{"db.logs.query.enabled=INFO", "db.logs.query.parameter_logging_enabled=false"}, "RETURN 1 AS x", false, []string{
			"INFO  |RETURN 1 AS x - {app: 'test'}"}},
		{"long parameters", []string{"db.logs.query.enabled=INFO", "db.logs.query.max_parameter_length=4"}, "RETURN 1 AS x", false, []string{
			"INFO  |RETURN 1 AS x - {a: 'it\\..., b: [1, ...} - {app: 'test'}"}},
		{"error", []string{"db.logs.query.enabled=INFO"}, "RETURN 1 / 0", true, []string{
			"ERROR |RETURN 1 / 0 - {a: 'it\\'s', b: [1, {c: null}]} - {app: 'test'} - / by zero"}},
		{"hidden error", []string{"db.logs.query.enabled=INFO", "db.logs.query.obfuscate_errors=true"}, "RETURN 1 / 0", true, []string{
			"ERROR |RETURN 1 / 0 - {a: 'it\\'s', b: [1, {c: null}]} - {app: 'test'} - ******"}},
		{"no literals", []string{"db.logs.query.enabled=INFO", "db.logs.query.obfuscate_literals=true"}, "RETURN 'x' AS x SKIP 1", false, []string{
			"INFO  |RETURN ****** AS x SKIP 1 - {a: 'it\\'s', b: [1, {c: null}]} - {app: 'test'}"}},
		// An entry is a line, so a query cannot pretend to be another entry.
		{"lines", []string{"db.logs.query.enabled=INFO"}, "RETURN 1\nAS x", false, []string{
			"INFO  |RETURN 1\\nAS x - {a: 'it\\'s', b: [1, {c: null}]} - {app: 'test'}"}},
		{"password", []string{"db.logs.query.enabled=INFO", "db.logs.query.parameter_logging_enabled=false"}, "CREATE USER a SET PASSWORD 'top secret' NOPE", true, []string{
			"ERROR |CREATE USER a SET PASSWORD ****** NOPE - {app: 'test'} - ******"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			client, entries := loggedServer(t)
			for _, setting := range test.settings {
				name, value, _ := strings.Cut(setting, "=")
				changeSetting(t, client, name, value)
			}
			entries()
			want := byte(msgSuccess)
			if test.fails {
				want = msgFailure
			}
			client.expect(want, msgRun, test.query, map[string]any{"a": "it's", "b": []any{int64(1), map[string]any{"c": nil}}},
				map[string]any{"tx_metadata": map[string]any{"app": "test"}})
			client.expect(msgSuccess, msgReset) // after the end of the query
			got := entries()
			if len(got) != len(test.want) {
				t.Fatalf("entries %q, want %q", got, test.want)
			}
			for i, want := range test.want {
				want = strings.Replace(want, "|", "id: - transaction id: - ms: "+session, 1)
				if got[i] != want {
					t.Errorf("entry %d:\n got %q\nwant %q", i, got[i], want)
				}
			}
		})
	}
}

func TestQueryLogHasTransactions(t *testing.T) {
	client, entries := loggedServer(t)
	changeSetting(t, client, "db.logs.query.enabled", "INFO")
	want := func(want ...string) {
		t.Helper()
		got := entries()
		for i, entry := range got {
			before, after, _ := strings.Cut(entry, "id: - transaction id: - ms: bolt-session\tbolt\ttest/1\t\tclient/...:\tserver/...:>\tneo4j -  - ")
			got[i] = before + after
		}
		if !slices.Equal(got, want) {
			t.Errorf("entries\n%q, want\n%q", got, want)
		}
	}
	transaction := func(last byte) {
		client.expect(msgSuccess, msgBegin, map[string]any{"tx_metadata": map[string]any{"app": "test"}})
		client.expect(msgSuccess, msgRun, "RETURN 1 AS x", map[string]any{}, map[string]any{})
		client.ask(msgPullAll, map[string]any{"n": int64(-1)})
		client.expect(msgSuccess, last)
	}
	entries()
	transaction(msgCommit)
	want("INFO  RETURN 1 AS x - {} - {app: 'test'}")

	changeSetting(t, client, "db.logs.query.transaction.enabled", "VERBOSE")
	entries()
	for _, last := range []byte{msgCommit, msgRollback, msgReset} {
		transaction(last)
		want("INFO  Transaction started: {app: 'test'}", "INFO  RETURN 1 AS x - {} - {app: 'test'}", "INFO  Transaction ended: {app: 'test'}")
	}
	client.expect(msgFailure, msgRun, "RETURN 1 / 0", map[string]any{}, map[string]any{})
	client.expect(msgSuccess, msgReset)
	want("INFO  Transaction started: {}", "ERROR RETURN 1 / 0 - {} - {} - / by zero", "INFO  Transaction ended: {}")

	// A transaction that cannot begin.
	client.expect(msgFailure, msgBegin, map[string]any{"db": "nope"})
	client.expect(msgSuccess, msgReset)
	want()

	changeSetting(t, client, "db.logs.query.transaction.enabled", "INFO")
	entries()
	transaction(msgCommit)
	want("INFO  RETURN 1 AS x - {} - {app: 'test'}", "INFO  Transaction ended: {app: 'test'}")
	changeSetting(t, client, "db.logs.query.transaction.threshold", "1h")
	entries()
	transaction(msgCommit)
	want("INFO  RETURN 1 AS x - {} - {app: 'test'}")
}

func TestLogFileStartsAgain(t *testing.T) {
	path := filepath.Join(t.TempDir(), "query.log")
	for range 2 { // also after the server has started again
		log := &logFile{path: path, limit: 10, kept: 2}
		for _, entry := range []string{"aaaa\n", "bbbb\n", "cccc\n", "dddddddddddd\n", "ee\n"} {
			if _, err := log.Write([]byte(entry)); err != nil {
				t.Fatal(err)
			}
		}
		log.Close()
	}
	files, _ := filepath.Glob(path + "*")
	var got bytes.Buffer
	for _, file := range files {
		content, _ := os.ReadFile(file)
		got.WriteString(filepath.Base(file) + "=" + strings.ReplaceAll(string(content), "\n", ";") + " ")
	}
	if want := "query.log=ee; query.log.01=dddddddddddd; query.log.02=bbbb;cccc; "; got.String() != want {
		t.Errorf("files %q, want %q", got.String(), want)
	}
}
