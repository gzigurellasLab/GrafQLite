package tck

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDiag(t *testing.T) {
	path := os.Getenv("OPENCYPHER_TCK")
	if path == "" {
		t.Skip("set OPENCYPHER_TCK to run the optional parser diagnostic")
	}
	path = filepath.Join(path, "features", "clauses", "call", "Call1.feature")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read diagnostic fixture %s: %v", path, err)
	}
	lines := strings.Split(string(data), "\n")
	var cur *Scenario
	var feats []Scenario
	stepcount := 0
	for i, line := range lines {
		switch {
		case scenRe.MatchString(line):
			cur = &Scenario{Name: scenRe.FindStringSubmatch(line)[1]}
			feats = append(feats, *cur)
			t.Logf("scenario@%d: %s", i, cur.Name)
		case stepRe.MatchString(line):
			stepcount++
			if cur == nil {
				t.Logf("STEP WITHOUT SCENARIO @%d: %q", i, line)
				break
			}
			cur.Steps = append(cur.Steps, Step{})
		}
	}
	if len(feats) == 0 {
		t.Fatal("diagnostic fixture contains no scenarios")
	}
	t.Logf("stepcount=%d feats=%d firstFeatSteps=%d", stepcount, len(feats), len(feats[0].Steps))
}
