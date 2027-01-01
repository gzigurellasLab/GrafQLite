package boltserver

import (
	"net"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
)

func TestConnectionSnapshotReadsCurrentQueryProgressAtomically(t *testing.T) {
	server := &Server{}
	progress := cypher.NewQueryProgress()
	state := &connState{connectionID: "progress", database: "neo4j", queryProgress: progress}
	server.updateConnection(state)
	cypher.RecordQueryProgress(cypher.Params{cypher.QueryProgressParam: progress}, "nodesCreated", 7)
	rows := server.connectionSnapshot()
	if len(rows) != 1 {
		t.Fatalf("connection snapshot rows = %#v", rows)
	}
	got, ok := rows[0]["currentQueryProgress"].(map[string]any)
	if !ok || got["nodesCreated"] != int64(7) {
		t.Fatalf("currentQueryProgress snapshot = %#v", rows[0]["currentQueryProgress"])
	}
}

type killRemoteTransaction struct{ cancelled atomic.Bool }

func (*killRemoteTransaction) Query(string, cypher.Params) (*cypher.Result, error) { return nil, nil }
func (*killRemoteTransaction) Commit() error                                       { return nil }
func (*killRemoteTransaction) Rollback() error                                     { return nil }
func (tx *killRemoteTransaction) CancelQuery()                                     { tx.cancelled.Store(true) }

func TestKillConnectionsCancelsActiveLocalAndRemoteQueries(t *testing.T) {
	server := &Server{connections: map[string]map[string]any{}, connectionStates: map[string]*connState{}}
	serverConn, clientConn := net.Pipe()
	defer clientConn.Close()
	state := &connState{connectionID: "bolt-active", principal: "alice", netConn: serverConn}
	queryCancel := &queryCancellation{}
	state.queryCancel.Store(queryCancel)
	remote := &killRemoteTransaction{}
	state.remoteTxCancel.Store(&remoteTransactionHandle{transaction: remote})
	server.registerConnection(state)

	rows, err := server.killConnections(nil, []string{"bolt-active"})
	if err != nil || len(rows) != 1 || rows[0][0] != "bolt-active" || rows[0][1] != "alice" {
		t.Fatalf("kill result=%#v err=%v", rows, err)
	}
	if !state.terminated.Load() || !queryCancel.Load() || !remote.cancelled.Load() {
		t.Fatalf("connection cancellation state: terminated=%v local=%v remote=%v", state.terminated.Load(), queryCancel.Load(), remote.cancelled.Load())
	}
	if _, err := clientConn.Write([]byte("probe")); err == nil {
		t.Fatal("network connection stayed open after termination")
	}
}

func TestUnscopedSubqueryDeprecationRecommendsActualImports(t *testing.T) {
	database, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	server := NewServer(database, "test")
	for _, test := range []struct {
		query, want string
		column      int64
	}{
		{`CALL { CREATE (:StandaloneSubquery) } RETURN 1`, "CALL subquery without a variable scope clause is now deprecated. Use CALL () { ... }", 1},
		{`UNWIND [1] AS x CALL { WITH x RETURN x } RETURN x`, "CALL subquery without a variable scope clause is now deprecated. Use CALL (x) { ... }", 17},
	} {
		notifications := server.queryNotifications(&connState{database: "neo4j"}, test.query, nil)
		if len(notifications) != 1 {
			t.Fatalf("queryNotifications(%q) = %#v, want one deprecation", test.query, notifications)
		}
		warning := notifications[0].(map[string]any)
		if warning["description"] != test.want {
			t.Errorf("notification description = %q, want %q", warning["description"], test.want)
		}
		diagnostic := warning["diagnostic_record"].(map[string]any)
		position := diagnostic["_position"].(map[string]any)
		if position["line"] != int64(1) || position["column"] != test.column {
			t.Errorf("notification position = %#v, want line 1 column %d", position, test.column)
		}
	}
	modern := server.queryNotifications(&connState{database: "neo4j"}, `CYPHER 25 UNWIND [1] AS x CALL (x) { RETURN x } RETURN x`, nil)
	if len(modern) != 0 {
		t.Fatalf("explicitly scoped CALL got a deprecation warning: %#v", modern)
	}
}

func TestRelationshipTypeWarningsIgnoreStringsCommentsAndQuotedNames(t *testing.T) {
	database, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	server := NewServer(database, "test")

	noPattern := `CYPHER 25 RETURN format(datetime('2024-01-02T03:04:05Z'), "yyyy-MM-dd'T'HH:mm:ss[.SSS]"), format(time('03:04'), 'HH:mm[ss]'), '[:STRING_TYPE]', s"pattern text [:INTERPOLATED_LITERAL] {1 + 1}" /* -[:BLOCK_COMMENT]-> */ // -[:LINE_COMMENT]->
`
	if got := server.queryNotifications(&connState{database: "neo4j"}, noPattern, nil); len(got) != 0 {
		t.Fatalf("string/comment pattern lookalikes produced warnings: %#v", got)
	}

	actualPattern := `MATCH ()-[:REAL_MISSING]->() RETURN '[:STRING_TYPE]' AS text // -[:COMMENT_TYPE]->
`
	warnings := server.queryNotifications(&connState{database: "neo4j"}, actualPattern, nil)
	if len(warnings) != 1 {
		t.Fatalf("real pattern plus quoted/comment lookalikes produced %#v; want only REAL_MISSING", warnings)
	}
	warning := warnings[0].(map[string]any)
	if warning["neo4j_code"] != "Neo.ClientNotification.Statement.UnknownRelationshipTypeWarning" ||
		warning["title"] != "The provided relationship type is not in the database." ||
		!strings.HasSuffix(warning["description"].(string), "(the missing relationship type is: REAL_MISSING)") ||
		warning["status_description"] != "warn: relationship type does not exist. The relationship type `REAL_MISSING` does not exist. Verify that the spelling is correct." {
		t.Fatalf("relationship warning = %v", warning)
	}

	quotedIdentifier := "MATCH ()-[r:`QUOTED TYPE`]->() RETURN r\n"
	quoted := server.queryNotifications(&connState{database: "neo4j"}, quotedIdentifier, nil)
	if len(quoted) != 1 || !strings.HasSuffix(quoted[0].(map[string]any)["description"].(string), "(the missing relationship type is: QUOTED TYPE)") {
		t.Fatalf("relationship type in backticks produced %#v; want one warning", quoted)
	}
}

func TestTransactionKnowsTheNamesItCreated(t *testing.T) {
	client := dialBolt(t, newProtocolServer(t))
	client.expect(msgSuccess, msgBegin, map[string]any{})
	client.run(msgSuccess, "CREATE (:Fresh {fresh: 1})-[:FRESH]->(:Fresh)")
	client.expect(msgSuccess, msgPullAll, map[string]any{"n": int64(-1)})
	client.run(msgSuccess, "MATCH (n:Fresh)-[:FRESH]->() RETURN n.fresh, n.stale")
	answer := client.expect(msgSuccess, msgPullAll, map[string]any{"n": int64(-1)})
	notifications, _ := answer.meta["notifications"].([]any)
	if len(notifications) != 1 || !strings.HasSuffix(notifications[0].(map[string]any)["description"].(string), "name is: stale)") {
		t.Fatalf("notifications = %v, want one for the property stale", notifications)
	}
}
