package cypher

import (
	"strings"
	"testing"
)

// The tables are those of Neo4j for plans with the same operators.
func TestServerPlan(t *testing.T) {
	g := fixture(t)
	explained := run(t, g, "CYPHER 25 EXPLAIN MATCH (a:Person), (b:Person) RETURN a.name AS `a name`, count(*) AS n ORDER BY n LIMIT 2")
	plan := ServerPlan(explained.Plan, "neo4j")
	if again := ServerPlan(explained.Plan, "neo4j"); again["operatorType"] != "ProduceResults@neo4j" {
		t.Errorf("second call: %v", again["operatorType"])
	}
	arguments := plan["args"].(map[string]any)
	if arguments["version"] != "25" || arguments["planner-version"] != NewestVersion || arguments["runtime-version"] != NewestVersion {
		t.Errorf("arguments %v", arguments)
	}
	if got := plan["identifiers"]; len(got.([]any)) != 2 || got.([]any)[0] != "`a name`" {
		t.Errorf("identifiers %v", got)
	}
	wantText(t, arguments["string-representation"], `
Cypher 25

Planner COST

Runtime SLOTTED

Runtime version 2026.11.0

+--------------------+----+---------------------------------+----------------+------------+
| Operator           | Id | Details                         | Estimated Rows | Ordered by |
+--------------------+----+---------------------------------+----------------+------------+
| +ProduceResults    |  0 | `+"`a name`"+`, n                     |              2 |            |
| |                  +----+---------------------------------+----------------+            |
| +Top               |  1 | n ASC LIMIT 2                   |              2 | n ASC      |
| |                  +----+---------------------------------+----------------+------------+
| +EagerAggregation  |  2 | a.name AS a name, count(*) AS n |             10 |            |
| |                  +----+---------------------------------+----------------+------------+
| +CartesianProduct  |  3 |                                 |            100 |            |
| |\                 +----+---------------------------------+----------------+------------+
| | +NodeByLabelScan |  4 | b:Person                        |            100 |            |
| |                  +----+---------------------------------+----------------+------------+
| +CacheProperties   |  5 | cache[a.name]                   |             10 |            |
| |                  +----+---------------------------------+----------------+------------+
| +NodeByLabelScan   |  6 | a:Person                        |             10 |            |
+--------------------+----+---------------------------------+----------------+------------+

Total database accesses: ?
`)
}

// An operator with several lines, and nested ones at the right side.
func TestPlanTable(t *testing.T) {
	operator := func(name, details string, hits int64, children ...any) map[string]any {
		return map[string]any{"operatorType": name, "children": children, "args": map[string]any{
			"Details": details, "Rows": int64(1), "DbHits": hits, "PageCacheHits": int64(0), "PageCacheMisses": int64(0)}}
	}
	long := strings.Repeat("cache[n.property], ", 7) + "last"
	plan := operator("Apply", "", 0,
		operator("Filter", long, 6),
		operator("SemiApply", "", 0, operator("NodeByLabelScan", "c:Hq", 9), operator("Argument", "c, b", 1234567)))
	plan["args"].(map[string]any)["planner"], plan["args"].(map[string]any)["runtime"] = "COST", "SLOTTED"
	plan["args"].(map[string]any)["version"] = "5"
	wantText(t, ServerPlan(plan, "neo4j")["args"].(map[string]any)["string-representation"], `
Cypher 5

Planner COST

Runtime SLOTTED

Runtime version 5.26.31

+--------------------+----+------------------------------------------------------------------------------------------------+------+---------+------------------------+
| Operator           | Id | Details                                                                                        | Rows | DB Hits | Page Cache Hits/Misses |
+--------------------+----+------------------------------------------------------------------------------------------------+------+---------+------------------------+
| +Apply             |  0 |                                                                                                |    1 |       0 |                    0/0 |
| |\                 +----+------------------------------------------------------------------------------------------------+------+---------+------------------------+
| | +SemiApply       |  1 |                                                                                                |    1 |       0 |                    0/0 |
| | |\               +----+------------------------------------------------------------------------------------------------+------+---------+------------------------+
| | | +Argument      |  2 | c, b                                                                                           |    1 | 1234567 |                    0/0 |
| | |                +----+------------------------------------------------------------------------------------------------+------+---------+------------------------+
| | +NodeByLabelScan |  3 | c:Hq                                                                                           |    1 |       9 |                    0/0 |
| |                  +----+------------------------------------------------------------------------------------------------+------+---------+------------------------+
| +Filter            |  4 | cache[n.property], cache[n.property], cache[n.property], cache[n.property], cache[n.property], |    1 |       6 |                    0/0 |
|                    |    | cache[n.property], cache[n.property], last                                                     |      |         |                        |
+--------------------+----+------------------------------------------------------------------------------------------------+------+---------+------------------------+

Total database accesses: 1234582
`)
}

func wantText(t *testing.T, got any, want string) {
	t.Helper()
	if want = strings.TrimPrefix(want, "\n"); got != want {
		t.Errorf("got\n%v\nwant\n%s", got, want)
	}
}
