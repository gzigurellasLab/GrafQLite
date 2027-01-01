package db

import (
	"reflect"
	"testing"
)

// The values were observed on Neo4j 5.26.31 and 2026.11.
func TestShowProceduresFollowsTheCypherVersion(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	for query, want := range map[string][][]any{
		`SHOW PROCEDURES YIELD name, isDeprecated, deprecatedBy, option WHERE isDeprecated AND name STARTS WITH 'db.' RETURN name, deprecatedBy, option.deprecated`: {
			{"db.create.setVectorProperty", "db.create.setNodeVectorProperty", true},
			{"db.index.vector.createNodeIndex", "CREATE VECTOR INDEX", true},
		},
		`CYPHER 25 SHOW PROCEDURES YIELD name, isDeprecated, deprecatedBy, option WHERE isDeprecated AND name STARTS WITH 'db.' RETURN name, deprecatedBy, option.deprecated`: {
			{"db.index.fulltext.queryNodes", "SEARCH", true},
			{"db.index.fulltext.queryRelationships", "SEARCH", true},
			{"db.index.vector.queryNodes", "SEARCH", true},
			{"db.index.vector.queryRelationships", "SEARCH", true},
		},
		`SHOW PROCEDURES YIELD name WHERE name STARTS WITH 'dbms.upgrade' RETURN name`:           {{"dbms.upgrade"}, {"dbms.upgradeStatus"}},
		`CYPHER 25 SHOW PROCEDURES YIELD name WHERE name STARTS WITH 'dbms.upgrade' RETURN name`: {},
		`SHOW PROCEDURES YIELD name, signature WHERE name = 'db.schema.visualization' RETURN signature`: {
			{"db.schema.visualization() :: (nodes :: LIST<NODE>, relationships :: LIST<RELATIONSHIP>)"},
		},
		`CYPHER 25 SHOW PROCEDURES YIELD name, signature WHERE name = 'db.schema.visualization' RETURN signature`: {
			{"db.schema.visualization(estimate = true :: BOOLEAN) :: (nodes :: LIST<NODE>, relationships :: LIST<RELATIONSHIP>)"},
		},
		`SHOW FUNCTIONS YIELD name, isDeprecated, deprecatedBy, rolesExecution, rolesBoostedExecution WHERE isDeprecated RETURN name, deprecatedBy, rolesExecution, rolesBoostedExecution`: {
			{"id", nil, nil, nil},
		},
		`CYPHER 25 SHOW FUNCTIONS YIELD name, isDeprecated, deprecatedBy WHERE isDeprecated RETURN name, deprecatedBy`: {
			{"id", "elementId or consider using an application-generated id"}, {"stdev_pop", "stdDev_pop"}, {"stdev_samp", "stdDev_samp"},
		},
	} {
		result, err := d.Query(query)
		if err != nil {
			t.Errorf("%s: %v", query, err)
			continue
		}
		if len(result.Rows) != len(want) || len(want) > 0 && !reflect.DeepEqual(result.Rows, want) {
			t.Errorf("%s\n got %v\nwant %v", query, result.Rows, want)
		}
	}
}
