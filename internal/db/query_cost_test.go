package db

import (
	"fmt"
	"testing"
)

// A query that does not ask for the schema does not pay for a large one.
func TestQueriesDoNotReadTheWholeSchema(t *testing.T) {
	database := openTestDB(t)
	allocations := func() float64 {
		return testing.AllocsPerRun(20, func() { mustQuery(t, database, `RETURN 1`) })
	}
	before := allocations()
	for i := range 50 {
		mustQuery(t, database, fmt.Sprintf(`CREATE INDEX i%d FOR (n:L%d) ON (n.p)`, i, i))
		mustQuery(t, database, fmt.Sprintf(`CREATE CONSTRAINT c%d FOR (n:L%d) REQUIRE n.q IS UNIQUE`, i, i))
	}
	if after := allocations(); after > before+20 {
		t.Errorf("%v allocations for a query, and %v with a schema", before, after)
	}
}
