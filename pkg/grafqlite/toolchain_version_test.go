package grafqlite_test

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// stdlibFixFloor is the lowest Go release that fixes the standard library
// vulnerabilities govulncheck reports as reachable from GrafQLite (issue #46).
var stdlibFixFloor = [3]int{1, 26, 11}

var goDirectivePattern = regexp.MustCompile(`(?m)^go\s+(\d+)\.(\d+)(?:\.(\d+))?\s*$`)

func TestGoDirectiveMeetsStdlibFixFloor(t *testing.T) {
	goMod, err := os.ReadFile(filepath.Join("..", "..", "go.mod"))
	if err != nil {
		t.Fatal(err)
	}

	match := goDirectivePattern.FindStringSubmatch(string(goMod))
	if match == nil {
		t.Fatal("go.mod has no parseable go directive")
	}

	directive := [3]int{}
	for i := 0; i < 3; i++ {
		if match[i+1] == "" {
			continue
		}
		directive[i], err = strconv.Atoi(match[i+1])
		if err != nil {
			t.Fatalf("parse go directive %q: %v", match[0], err)
		}
	}

	if compareVersions(directive, stdlibFixFloor) < 0 {
		t.Fatalf("go directive %q is below the stdlib fix floor go%s; "+
			"pin Go 1.26.11 or later to clear reachable standard library advisories",
			strings.TrimSpace(match[0]), formatVersion(stdlibFixFloor))
	}
}

func compareVersions(a, b [3]int) int {
	for i := range a {
		switch {
		case a[i] < b[i]:
			return -1
		case a[i] > b[i]:
			return 1
		}
	}
	return 0
}

func formatVersion(v [3]int) string {
	return strconv.Itoa(v[0]) + "." + strconv.Itoa(v[1]) + "." + strconv.Itoa(v[2])
}
