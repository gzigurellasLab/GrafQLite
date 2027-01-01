package boltserver

import "testing"

func TestStartAndStopCompositeDatabase(t *testing.T) {
	run := compositeServer(t)
	const state = "SHOW DATABASE films YIELD type, requestedStatus, currentStatus, address, role, writer, constituents"
	for _, test := range []struct{ database, query, want string }{
		{"system", "STOP DATABASE films", ""},
		{"system", state, "composite offline offline <nil>  false [films.new films.old]"},
		{"films", "RETURN 1", unavailable("films")},
		{"neo4j", "USE films.old MATCH (m:Movie) RETURN m.title", unavailable("films")},
		{"neo4j", "CALL dbms.routing.getRoutingTable({}, 'films') YIELD ttl", unavailableError("Unable to get a routing table for database 'films' because this database is unavailable")},
		{"old", "MATCH (m:Movie) RETURN m.title", "Metropolis"},
		{"system", "START DATABASE films", ""},
		{"films", "USE films.old MATCH (m:Movie) RETURN m.title", "Metropolis"},
		{"system", "STOP DATABASE old", ""},
		{"old", "RETURN 1", unavailable("old")},
		{"films", "USE films.old MATCH (m:Movie) RETURN m.title", unavailable("old")},
	} {
		if got := run(test.database, test.query); got != test.want {
			t.Errorf("%s on %s:\n got %s\nwant %s", test.query, test.database, got, test.want)
		}
	}
}

func unavailable(name string) string {
	return unavailableError("Database '" + name + "' is unavailable.")
}

func unavailableError(text string) string {
	return "Neo4jError: Neo.TransientError.General.DatabaseUnavailable (" + text + ")"
}
