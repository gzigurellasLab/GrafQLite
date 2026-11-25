package main

import "testing"

func TestPrivilegeCatalogMultisetComparison(t *testing.T) {
	neoRow := privilegeRow{action: "read", qualifier: "property", target: "graph", scope: "NODE", description: "read"}
	localRow := privilegeRow{action: "create new name", target: "database", description: "extension"}
	missing := multisetDifference([]privilegeRow{neoRow, neoRow}, []privilegeRow{neoRow})
	if len(missing) != 1 || missing[neoRow] != 1 {
		t.Fatalf("missing rows = %#v, want one duplicate Neo4j row", missing)
	}
	duplicates := duplicateRows([]privilegeRow{neoRow, neoRow, localRow})
	if len(duplicates) != 1 || duplicates[neoRow] != 2 {
		t.Fatalf("duplicate rows = %#v, want only the repeated row", duplicates)
	}
	extra := multisetDifference([]privilegeRow{neoRow, localRow}, []privilegeRow{neoRow})
	if len(extra) != 1 || extra[localRow] != 1 {
		t.Fatalf("extension rows = %#v, want one GrafQLite extension", extra)
	}
}
