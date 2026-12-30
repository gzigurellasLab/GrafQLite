package db

import (
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
)

func TestDropWithoutEffectIsReported(t *testing.T) {
	d := openTestDB(t)
	for _, test := range []struct{ command, shown, name string }{
		{"DROP INDEX nope IF EXISTS", "DROP INDEX nope IF EXISTS", "nope"},
		{"drop   constraint `nope`   if exists", "DROP CONSTRAINT nope IF EXISTS", "nope"},
		{"DROP CONSTRAINT `no``pe` IF EXISTS", "DROP CONSTRAINT `no``pe` IF EXISTS", "no`pe"},
		{"DROP INDEX $name IF EXISTS", "DROP INDEX `a b` IF EXISTS", "a b"},
		{"DROP CONSTRAINT $name IF EXISTS", "DROP CONSTRAINT `a b` IF EXISTS", "a b"},
	} {
		result, err := d.QueryParams(test.command, cypher.Params{"name": "a b"})
		if err != nil || len(result.Statuses) != 1 {
			t.Errorf("%s: got %+v, %v, want one status", test.command, result, err)
			continue
		}
		status := result.Statuses[0].(map[string]any)
		for key, want := range map[string]string{
			"gql_status":  "00NA1",
			"title":       "`" + test.shown + "` has no effect.",
			"description": "`" + test.name + "` does not exist.",
			"status_description": "note: successful completion - index or constraint does not exist. The command '" + test.shown +
				"' has no effect. The specified index or constraint `" + test.name + "` does not exist.",
		} {
			if status[key] != want {
				t.Errorf("%s: %s is %q, want %q", test.command, key, status[key], want)
			}
		}
	}
	for _, command := range []string{"CREATE INDEX there FOR (n:A) ON (n.x)", "DROP INDEX there IF EXISTS"} {
		if result, err := d.Query(command); err != nil || len(result.Statuses) != 0 {
			t.Errorf("%s: got %+v, %v, want no status", command, result, err)
		}
	}
}
