package main

import (
	"io"
	"os"
	"strings"
	"testing"
)

func TestDescribeProfileMismatchOmitsIgnoredPhysicalPageCacheCounters(t *testing.T) {
	neo := result{profile: []operatorMetric{{
		operator: "NodeByLabelScan",
		arguments: map[string]any{
			"PageCacheHits": 2,
			"EstimatedRows": 4.0,
		},
	}}}
	gql := result{profile: []operatorMetric{{
		operator: "NodeByLabelScan",
		arguments: map[string]any{
			"PageCacheHits": 0,
			"EstimatedRows": 5.0,
		},
	}}}

	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	previousStderr := os.Stderr
	os.Stderr = write
	describeProfileMismatch(neo, gql, true)
	os.Stderr = previousStderr
	if err := write.Close(); err != nil {
		t.Fatal(err)
	}
	output, err := io.ReadAll(read)
	if err != nil {
		t.Fatal(err)
	}
	if err := read.Close(); err != nil {
		t.Fatal(err)
	}
	text := string(output)
	if strings.Contains(text, "PageCacheHits") || strings.Contains(text, "PageCacheMisses") {
		t.Fatalf("ignored physical counters appeared in diagnostics: %s", text)
	}
	if !strings.Contains(text, "estimate mismatch") {
		t.Fatalf("logical estimate mismatch missing from diagnostics: %s", text)
	}
}

func TestIgnorePhysicalPageCacheCountersDefaultsToLogicalParity(t *testing.T) {
	t.Setenv("QPP_IGNORE_PAGE_CACHE", "")
	if !ignorePhysicalPageCacheCounters() {
		t.Fatal("unset QPP_IGNORE_PAGE_CACHE should compare logical PROFILE metrics only")
	}
	t.Setenv("QPP_IGNORE_PAGE_CACHE", "0")
	if ignorePhysicalPageCacheCounters() {
		t.Fatal("QPP_IGNORE_PAGE_CACHE=0 should request strict physical-counter comparison")
	}
	t.Setenv("QPP_IGNORE_PAGE_CACHE", "false")
	if ignorePhysicalPageCacheCounters() {
		t.Fatal("QPP_IGNORE_PAGE_CACHE=false should request strict physical-counter comparison")
	}
	t.Setenv("QPP_IGNORE_PAGE_CACHE", "1")
	if !ignorePhysicalPageCacheCounters() {
		t.Fatal("QPP_IGNORE_PAGE_CACHE=1 should compare logical PROFILE metrics only")
	}
}
