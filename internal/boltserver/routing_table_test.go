package boltserver

import (
	"reflect"
	"strings"
	"testing"
)

func TestRoutingTableProcedure(t *testing.T) {
	const (
		own        = ""
		badAddress = "Neo.ClientError.Procedure.ProcedureCallFailed: An address key is included in the query string provided to the GetRoutingTableProcedure, but its value could not be parsed."
	)
	for kind, server := range showDatabaseServers(t) {
		client := connectBolt(t, server, 0)
		client.expect(msgSuccess, msgHello, map[string]any{"user_agent": "test/1", "scheme": "basic", "principal": "neo4j", "credentials": "password"})
		for _, database := range []string{"neo4j", "system"} {
			for query, want := range map[string]string{
				"CALL dbms.routing.getRoutingTable({}) YIELD servers":                            own,
				"CALL dbms.routing.getRoutingTable(null) YIELD servers":                          own,
				"CALL dbms.routing.getRoutingTable({}, null) YIELD servers":                      own,
				"CALL dbms.routing.getRoutingTable({}, 'GQL') YIELD servers":                     own,
				"CALL dbms.routing.getRoutingTable({other: 1}, 'system') YIELD servers":          own,
				"CALL dbms.cluster.routing.getRoutingTable({}) YIELD servers":                    own,
				"CYPHER 25 CALL dbms.cluster.routing.getRoutingTable({}) YIELD servers":          own,
				"CALL dbms.routing.getRoutingTable({address: 'example.com:9999'}) YIELD servers": "example.com:9999",
				"CALL dbms.routing.getRoutingTable({address: 'example.com'}) YIELD servers":      "example.com:7687",
				"CALL dbms.routing.getRoutingTable({address: ''}) YIELD servers":                 badAddress,
				"CALL dbms.routing.getRoutingTable({address: 1}) YIELD servers":                  badAddress,
				"CALL dbms.routing.getRoutingTable({}, 'nope') YIELD servers": "Neo.ClientError.Database.DatabaseNotFound: " +
					"Unable to get a routing table for database 'nope' because this database does not exist",
				"UNWIND [1] AS x CALL dbms.routing.getRoutingTable({}) YIELD servers RETURN servers": own,
			} {
				if database == "system" && strings.HasPrefix(query, "UNWIND") {
					continue // the system database does not take it
				}
				client.expect(msgSuccess, msgReset)
				answer := client.ask(msgRun, query, map[string]any{}, map[string]any{"db": database})
				if answer.tag == msgSuccess {
					answer = client.ask(msgPullAll, map[string]any{"n": int64(-1)})
				}
				if answer.tag != msgSuccess {
					if got := answer.meta["code"].(string) + ": " + answer.meta["message"].(string); got != want {
						t.Errorf("%s, %s: %s\n got %s\nwant %s", kind, database, query, got, want)
					}
					continue
				}
				if want == own {
					want = client.conn.RemoteAddr().String()
				}
				var roles []string
				for _, server := range answer.records[0][0].([]any) {
					group := server.(map[string]any)
					roles = append(roles, group["role"].(string))
					if !reflect.DeepEqual(group["addresses"], []any{want}) {
						t.Errorf("%s, %s: %s: got %v, want the address %s", kind, database, query, group, want)
					}
				}
				if !reflect.DeepEqual(roles, []string{"WRITE", "READ", "ROUTE"}) {
					t.Errorf("%s: got the roles %v", query, roles)
				}
			}
		}
	}
}
