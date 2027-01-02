package db

import (
	"strings"
	"testing"
)

func TestStripRemoteUseClauseBalancesGraphReferenceExpressions(t *testing.T) {
	tests := []struct {
		name, query, want string
	}{
		{
			name:  "nested function expression",
			query: `USE graph.byName(toLower($target)) MATCH (n) RETURN n`,
			want:  `MATCH (n) RETURN n`,
		},
		{
			name:  "nested calls and quoted parentheses",
			query: `USE graph.byName(coalesce(toLower($target), 'db (archive)')) MATCH (n) RETURN n`,
			want:  `MATCH (n) RETURN n`,
		},
		{
			name:  "comments inside graph expression",
			query: `USE graph.byName(toLower(/* ignored ) */ $target)) MATCH (n) RETURN n`,
			want:  `MATCH (n) RETURN n`,
		},
		{
			name:  "cypher prefix and options preserved",
			query: `CYPHER 25 runtime=pipelined USE graph.byName(toLower($target)) MATCH (n) RETURN n`,
			want:  `CYPHER 25 runtime=pipelined MATCH (n) RETURN n`,
		},
		{
			name:  "escaped quoted graph reference",
			query: "USE `db``archive`.constituent MATCH (n) RETURN n",
			want:  "MATCH (n) RETURN n",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := stripRemoteUseClause(test.query); got != test.want {
				t.Fatalf("stripRemoteUseClause() = %q, want %q", got, test.want)
			}
		})
	}
}

func TestStripRemoteUseClauseLeavesUnmatchedOrNonLeadingUseUntouched(t *testing.T) {
	for _, query := range []string{
		`MATCH (n) USE graph.byName($target) RETURN n`,
		`USE graph.byName(toLower($target) MATCH (n) RETURN n`,
		`USE graph.byName(toLower($target))`,
	} {
		if got := stripRemoteUseClause(query); got != query {
			t.Errorf("stripRemoteUseClause(%q) = %q, want unchanged", query, got)
		}
	}
}

func TestRemoteQueryLanguageStripsNestedUseAndAppliesDefault(t *testing.T) {
	got := remoteQueryLanguage(`USE graph.byName(toLower($target)) MATCH (n) RETURN n`, "25")
	if strings.TrimSpace(got) != `CYPHER 25 MATCH (n) RETURN n` {
		t.Fatalf("remoteQueryLanguage() = %q", got)
	}

	got = remoteQueryLanguage(`CYPHER 5 USE graph.byName(coalesce($target, 'db (archive)')) MATCH (n) RETURN n`, "25")
	if strings.TrimSpace(got) != `CYPHER 5 MATCH (n) RETURN n` {
		t.Fatalf("explicit language prefix was not preserved: %q", got)
	}
}

// A query has one version, also if its prefix says something else too.
func TestRemoteQueryLanguageWithPrefix(t *testing.T) {
	for query, want := range map[string]string{
		"RETURN 1":                                "CYPHER 25 RETURN 1",
		"cypher 5 RETURN 1":                       "cypher 5 RETURN 1",
		"EXPLAIN RETURN 1":                        "CYPHER 25 EXPLAIN RETURN 1",
		"EXPLAIN CYPHER 5 RETURN 1":               "EXPLAIN CYPHER 5 RETURN 1",
		"CYPHER runtime=slotted RETURN 1":         "CYPHER 25 runtime=slotted RETURN 1",
		"PROFILE CYPHER runtime=slotted RETURN 1": "PROFILE CYPHER 25 runtime=slotted RETURN 1",
	} {
		if got := remoteQueryLanguage(query, "25"); got != want {
			t.Errorf("%s: %s", query, got)
		}
	}
}
