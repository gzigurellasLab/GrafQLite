package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestArgumentFiles(t *testing.T) {
	directory := t.TempDir()
	file := func(name, text string) string {
		path := filepath.Join(directory, name)
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	inner := file("inner", "--threads 4\n")
	path := file("arguments", `# the files
--nodes="Person=a file.csv"   '--relationships=KNOWS=b.csv'
a\d+ "b\d+" "c\\d" 'e"f' "i\"j" "k\tl" m#n o
@@p v\ "" x"y"
@`+inner+"\n")
	got, err := withArgumentFiles([]string{"x.gqlite", "@" + path, "@@y", "@/no/such/file", "--strict"})
	want := []string{"x.gqlite", "--nodes=Person=a file.csv", "--relationships=KNOWS=b.csv", `a\d+`, "bd+", `c\d`, `e"f`, `i"j`, "k\tl", "m",
		"@p", `v\`, "", "x", "y", "--threads", "4", "@y", "@/no/such/file", "--strict"}
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("got %q, %v, want %q", got, err, want)
	}
	loop := file("loop", "")
	file("loop", "@"+loop)
	for path, want := range map[string]string{file("open", "'a"): "a quote has no end", loop: "names itself"} {
		if _, err := withArgumentFiles([]string{"@" + path}); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %v, want %q", path, err, want)
		}
	}
}
