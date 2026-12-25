// Command tck runs the openCypher TCK feature files against GrafQLite
// engine and reports pass/fail/skip per scenario.
//
// Usage: tck <features-dir> [<features-dir>...]
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/tck"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: tck <features-dir> [...]")
		os.Exit(2)
	}
	var featurePaths []string
	for _, dir := range os.Args[1:] {
		filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
			if err == nil && strings.HasSuffix(path, ".feature") {
				featurePaths = append(featurePaths, path)
			}
			return nil
		})
	}
	sort.Strings(featurePaths)

	runner := tck.NewRunner()
	runner.Strict = os.Getenv("TCK_STRICT") == "1"
	parseFailed := false
	for _, p := range featurePaths {
		f, err := tck.ParseFile(p)
		if err != nil {
			fmt.Printf("PARSE-ERR %s: %v\n", p, err)
			parseFailed = true
			continue
		}
		runner.RunFeature(f)
	}

	fmt.Printf("\n=== TCK SUMMARY ===\n")
	fmt.Printf("passed: %d  failed: %d  skipped: %d\n", runner.Passed, runner.Failed, runner.Skipped)
	fmt.Printf("run total (non-skipped): %d\n", runner.Passed+runner.Failed)

	if runner.Failed > 0 {
		fmt.Printf("\n=== FAILURES (%d) ===\n", runner.Failed)
		for _, res := range runner.Failures {
			if res.Failed {
				fmt.Printf("FAIL %s :: %s\n  %s\n", res.Feature, res.Scenario, res.Reason)
			}
		}
	}
	if runner.Failed > 0 || parseFailed {
		os.Exit(1)
	}
}
