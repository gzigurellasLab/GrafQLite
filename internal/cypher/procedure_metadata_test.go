package cypher

import "testing"

func TestProcedureMetadataLikeNeo4j(t *testing.T) {
	for _, name := range []string{"dbms.routing.getRoutingTable", "dbms.cluster.routing.getRoutingTable"} {
		_, worksOnSystem, _, admin := ProcedureMetadata(name)
		if !worksOnSystem || admin {
			t.Errorf("%s: works on system %v, admin %v", name, worksOnSystem, admin)
		}
	}
	options, _ := ProcedureOptions("dbms.cluster.routing.getRoutingTable")
	if options["deprecated"] != true {
		t.Errorf("dbms.cluster.routing.getRoutingTable: options %v", options)
	}
	if deprecated, by, _ := ProcedureDeprecation("db.create.setVectorProperty"); !deprecated || by != "db.create.setNodeVectorProperty" {
		t.Errorf("db.create.setVectorProperty: deprecated %v by %v", deprecated, by)
	}
	for name, want := range map[string]string{
		"db.awaitIndexes":              "DefaultParameterValue{value=300, type=INTEGER}",
		"db.stats.collect":             "DefaultParameterValue{value={}, type=MAP}",
		"dbms.listConfig":              "DefaultParameterValue{value=, type=STRING}",
		"dbms.routing.getRoutingTable": "DefaultParameterValue{value=null, type=STRING}",
	} {
		arguments, _ := ProcedureArgumentDescription(name)
		if got := arguments[len(arguments)-1].(map[string]any)["default"]; got != want {
			t.Errorf("%s: default %v, want %s", name, got, want)
		}
	}
}
