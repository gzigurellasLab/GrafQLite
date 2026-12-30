package cypher

import (
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func TestInvalidEpochFunctions(t *testing.T) {
	g := graph.New()
	for _, query := range []string{
		`RETURN datetime.fromEpoch('1', 0)`,
		`RETURN datetime.fromEpoch(1, true)`,
		`RETURN datetime.fromEpochMillis(false)`,
		`RETURN datetime.fromEpochSeconds(1)`,
		`RETURN datetime.fromMicroseconds(1)`,
		`RETURN localdatetime.fromEpoch(1, 0)`,
		`RETURN localdatetime.fromEpochMillis(1)`,
	} {
		if err := runErr(t, g, query); err == nil {
			t.Errorf("invalid epoch query succeeded: %s", query)
		}
	}
}

func TestDateTimeEpochFunctionCatalogSignatures(t *testing.T) {
	want := map[string]string{
		"datetime.fromepoch":       "datetime.fromepoch(seconds :: INTEGER | FLOAT, nanoseconds :: INTEGER | FLOAT) :: ZONED DATETIME",
		"datetime.fromepochmillis": "datetime.fromepochmillis(milliseconds :: INTEGER | FLOAT) :: ZONED DATETIME",
	}
	for _, function := range RegisteredFunctions() {
		if signature, ok := want[function.Name]; ok {
			if function.Signature != signature {
				t.Errorf("%s signature = %q, want %q", function.Name, function.Signature, signature)
			}
			delete(want, function.Name)
		}
	}
	if len(want) != 0 {
		t.Fatalf("epoch functions missing from catalog: %v", want)
	}
}
