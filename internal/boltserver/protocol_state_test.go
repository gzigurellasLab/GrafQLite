package boltserver

import (
	"bufio"
	"errors"
	"io"
	"maps"
	"net"
	"path/filepath"
	"slices"
	"testing"
	"time"

	bolt "github.com/gzigurellasLab/GrafQLite/internal/bolt"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
)

// boltClient sends single Bolt 5.0 messages, which the drivers do not allow.
type boltClient struct {
	t      *testing.T
	conn   net.Conn
	reader *bufio.Reader
}

type boltAnswer struct {
	tag     byte
	records [][]any
	meta    map[string]any
}

func dialBolt(t *testing.T, server *Server) *boltClient {
	t.Helper()
	client := connectBolt(t, server, 0)
	client.expect(msgSuccess, msgHello, map[string]any{"user_agent": "test/1", "scheme": "none"})
	return client
}

// connectBolt opens a connection with a minor version of Bolt 5.
func connectBolt(t *testing.T, server *Server, minor byte) *boltClient {
	t.Helper()
	return connectBoltVersion(t, server, boltVersion{5, minor})
}

func connectBoltVersion(t *testing.T, server *Server, want boltVersion) *boltClient {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	go server.Serve(listener)
	conn, err := net.Dial("tcp", listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	_ = conn.SetDeadline(time.Now().Add(20 * time.Second))
	client := &boltClient{t: t, conn: conn, reader: bufio.NewReader(conn)}
	if _, err := conn.Write(append(append([]byte{}, handshakeMagic[:]...), 0, 0, want.minor, want.major, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0)); err != nil {
		t.Fatal(err)
	}
	version := make([]byte, 4)
	if _, err := client.reader.Read(version); err != nil || version[3] != want.major || version[2] != want.minor {
		t.Fatalf("handshake version = %v, %v", version, err)
	}
	return client
}

func (c *boltClient) ask(tag byte, fields ...any) boltAnswer {
	c.t.Helper()
	packer := bolt.NewPacker()
	packer.PackStructStart(tag, len(fields))
	for _, field := range fields {
		bolt.EncodeValue(packer, field)
	}
	writer := bufio.NewWriter(c.conn)
	if err := bolt.WriteMessage(writer, packer.Bytes()); err != nil {
		c.t.Fatal(err)
	}
	var answer boltAnswer
	for {
		message, err := bolt.ReadMessage(c.reader)
		if err != nil {
			return answer // the server closed the connection
		}
		value, err := bolt.NewUnpacker(message).ReadValue()
		if err != nil {
			c.t.Fatal(err)
		}
		structure := value.(*bolt.PackStruct)
		if structure.Tag == msgRecord {
			answer.records = append(answer.records, structure.Fields[0].([]any))
			continue
		}
		answer.tag = structure.Tag
		answer.meta, _ = fieldAt(structure, 0).(map[string]any)
		return answer
	}
}

func (c *boltClient) expect(want, tag byte, fields ...any) boltAnswer {
	c.t.Helper()
	answer := c.ask(tag, fields...)
	if answer.tag != want {
		c.t.Fatalf("message 0x%02X %v: answer 0x%02X %v; want 0x%02X", tag, fields, answer.tag, answer.meta, want)
	}
	return answer
}

func (c *boltClient) run(want byte, query string) boltAnswer {
	c.t.Helper()
	return c.expect(want, msgRun, query, map[string]any{}, map[string]any{})
}

func newProtocolServer(t *testing.T) *Server {
	t.Helper()
	database, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close() })
	return NewServer(database, "graphdb 1.0")
}

func TestFailedTransactionIsNotCommitted(t *testing.T) {
	client := dialBolt(t, newProtocolServer(t))
	all := map[string]any{"n": int64(-1)}
	client.expect(msgSuccess, msgBegin, map[string]any{})
	client.run(msgSuccess, "CREATE (:Half)")
	client.expect(msgSuccess, msgPullAll, all)
	client.run(msgFailure, "RETUR 1")
	client.run(msgIgnored, "CREATE (:Half)")
	client.expect(msgIgnored, msgPullAll, all)
	client.expect(msgIgnored, msgCommit)
	client.expect(msgSuccess, msgReset)
	client.run(msgSuccess, "MATCH (n:Half) RETURN count(n)")
	if answer := client.expect(msgSuccess, msgPullAll, all); answer.records[0][0] != int64(0) {
		t.Fatalf("%v nodes of the failed transaction were committed", answer.records[0][0])
	}
}

func TestMessageInTheWrongStateClosesTheConnection(t *testing.T) {
	server := newProtocolServer(t)
	run := func(client *boltClient) { client.run(msgSuccess, "RETURN 1") }
	begin := func(client *boltClient) { client.expect(msgSuccess, msgBegin, map[string]any{}) }
	for name, test := range map[string]struct {
		prepare func(*boltClient)
		tag     byte
		fields  []any
		state   string
	}{
		"pull without a result":        {nil, msgPullAll, []any{map[string]any{"n": int64(1)}}, "READY"},
		"discard without a result":     {nil, msgDiscardAll, []any{map[string]any{"n": int64(1)}}, "READY"},
		"commit without a transaction": {nil, msgCommit, nil, "READY"},
		"rollback without transaction": {nil, msgRollback, nil, "READY"},
		"begin in a transaction":       {begin, msgBegin, []any{map[string]any{}}, "IN_TRANSACTION"},
		"run with an unread result":    {run, msgRun, []any{"RETURN 2", map[string]any{}, map[string]any{}}, "AUTO_COMMIT"},
		"begin with an unread result":  {run, msgBegin, []any{map[string]any{}}, "AUTO_COMMIT"},
		"second hello":                 {nil, msgHello, []any{map[string]any{}}, "READY"},
		"route in a transaction":       {begin, msgRoute, []any{map[string]any{}, []any{}, map[string]any{}}, "IN_TRANSACTION"},
		"commit with an unread result": {run, msgCommit, nil, "AUTO_COMMIT"},
	} {
		t.Run(name, func(t *testing.T) {
			client := dialBolt(t, server)
			if test.prepare != nil {
				test.prepare(client)
			}
			answer := client.expect(msgFailure, test.tag, test.fields...)
			want := "cannot be handled by a session in the " + test.state + " state."
			if message, _ := answer.meta["message"].(string); answer.meta["code"] != "Neo.ClientError.Request.Invalid" || len(message) < len(want) || message[len(message)-len(want):] != want {
				t.Errorf("failure = %v; want a message that ends with %q", answer.meta, want)
			}
			if _, err := client.reader.ReadByte(); err != io.EOF {
				t.Errorf("the connection is still open: %v", err)
			}
		})
	}
}

// The answers are those of Neo4j 5.26.31.
func TestLogoffChangesTheUser(t *testing.T) {
	database, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close() })
	server := NewServerWithAuth(database, "graphdb 1.0", "neo4j", "password")
	admin := &connState{principal: "neo4j", roles: []string{"admin"}, database: "neo4j"}
	if _, _, err := server.executeAdminQueryWithParams(admin, "CREATE USER ada SET PASSWORD 'lovelace1' CHANGE NOT REQUIRED", nil); err != nil {
		t.Fatal(err)
	}
	logon := func(user, password string) map[string]any {
		return map[string]any{"scheme": "basic", "principal": user, "credentials": password}
	}
	open := func() *boltClient {
		client := connectBolt(t, server, 7)
		client.expect(msgSuccess, msgHello, map[string]any{"user_agent": "test/1"})
		client.expect(msgSuccess, msgLogon, logon("neo4j", "password"))
		return client
	}
	currentUser := func(client *boltClient) any {
		client.run(msgSuccess, "SHOW CURRENT USER YIELD user")
		return client.expect(msgSuccess, msgPullAll, map[string]any{"n": int64(-1)}).records[0][0]
	}

	client := open()
	client.expect(msgSuccess, msgLogoff)
	client.expect(msgSuccess, msgLogon, logon("ada", "lovelace1"))
	if user := currentUser(client); user != "ada" {
		t.Errorf("user after the second LOGON = %v", user)
	}
	for _, message := range [][]any{{msgRun, "RETURN 1", map[string]any{}, map[string]any{}}, {msgBegin, map[string]any{}}, {msgReset}, {msgLogoff}} {
		client := open()
		client.expect(msgSuccess, msgLogoff)
		if answer := client.expect(msgFailure, message[0].(byte), message[1:]...); answer.meta["neo4j_code"] != "Neo.ClientError.Request.Invalid" {
			t.Errorf("0x%02X after LOGOFF: %v", message[0], answer.meta)
		}
		if _, err := client.reader.ReadByte(); err != io.EOF {
			t.Errorf("0x%02X after LOGOFF: the connection is still open: %v", message[0], err)
		}
	}
	client = open()
	client.expect(msgSuccess, msgLogoff)
	if answer := client.expect(msgFailure, msgLogon, logon("neo4j", "wrong")); answer.meta["neo4j_code"] != "Neo.ClientError.Security.Unauthorized" {
		t.Errorf("LOGON with a wrong password: %v", answer.meta)
	}
}

func TestTelemetry(t *testing.T) {
	client := connectBolt(t, newProtocolServer(t), 7)
	client.expect(msgSuccess, msgHello, map[string]any{"user_agent": "test/1"})
	client.expect(msgSuccess, msgLogon, map[string]any{"scheme": "none"})
	client.expect(msgSuccess, msgTelemetry, int64(3))
	client.expect(msgFailure, msgTelemetry, int64(4))
	client.expect(msgSuccess, msgReset)
	client.expect(msgFailure, msgTelemetry)
	client.expect(msgSuccess, msgReset)
	client.run(msgSuccess, "RETURN 1")

	old := dialBolt(t, newProtocolServer(t)) // Bolt 5.0
	if answer := old.ask(msgTelemetry, int64(0)); answer.tag != 0 {
		t.Errorf("TELEMETRY in Bolt 5.0: %v; want a closed connection", answer)
	}
}

func TestFailureLayout(t *testing.T) {
	keys := func(client *boltClient) []string {
		return slices.Sorted(maps.Keys(client.run(msgFailure, "RETURN").meta))
	}
	server := newProtocolServer(t)
	if got := keys(dialBolt(t, server)); !slices.Equal(got, []string{"code", "message"}) {
		t.Errorf("failure of Bolt 5.0 has %v", got)
	}
	client := connectBolt(t, server, 7)
	client.expect(msgSuccess, msgHello, map[string]any{"user_agent": "test/1"})
	client.expect(msgSuccess, msgLogon, map[string]any{"scheme": "none"})
	if got := keys(client); !slices.Equal(got, []string{"cause", "description", "diagnostic_record", "gql_status", "message", "neo4j_code"}) {
		t.Errorf("failure of Bolt 5.7 has %v", got)
	}
}

func TestOnlyUnauthenticatedConnectionsTimeOut(t *testing.T) {
	server := newProtocolServer(t)
	server.loginTimeout = 100 * time.Millisecond
	client := dialBolt(t, server)
	silent, err := net.Dial("tcp", client.conn.RemoteAddr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer silent.Close()
	_ = silent.SetDeadline(time.Now().Add(10 * time.Second))
	if _, err := silent.Read(make([]byte, 1)); err != io.EOF {
		t.Fatalf("a client that sends nothing is not disconnected: %v", err)
	}
	time.Sleep(200 * time.Millisecond)
	client.run(msgSuccess, "RETURN 1")
}

func TestPullReturnsTheRequestedNumberOfRecords(t *testing.T) {
	client := dialBolt(t, newProtocolServer(t))
	step := func(tag byte, metadata map[string]any, records []int64, more bool) {
		t.Helper()
		answer := client.expect(msgSuccess, tag, metadata)
		var got []int64
		for _, record := range answer.records {
			got = append(got, record[0].(int64))
		}
		if !slices.Equal(got, records) || (answer.meta["has_more"] == true) != more {
			t.Fatalf("0x%02X %v: records %v, metadata %v; want %v, more %t", tag, metadata, got, answer.meta, records, more)
		}
		if _, summary := answer.meta["type"]; summary == more {
			t.Fatalf("0x%02X %v: metadata %v; the summary comes with the last block only", tag, metadata, answer.meta)
		}
	}
	client.run(msgSuccess, "UNWIND range(1, 5) AS x RETURN x")
	step(msgPullAll, map[string]any{"n": int64(2)}, []int64{1, 2}, true)
	step(msgDiscardAll, map[string]any{"n": int64(1)}, nil, true)
	client.expect(msgFailure, msgPullAll, map[string]any{"n": int64(0)})
	step(msgPullAll, map[string]any{"n": int64(2)}, []int64{4, 5}, false)

	client.expect(msgSuccess, msgBegin, map[string]any{})
	for qid, query := range []string{"UNWIND range(1, 3) AS x RETURN x", "UNWIND range(11, 13) AS x RETURN x"} {
		if answer := client.run(msgSuccess, query); answer.meta["qid"] != int64(qid) {
			t.Fatalf("RUN metadata = %v; want qid %d", answer.meta, qid)
		}
	}
	step(msgPullAll, map[string]any{"n": int64(2), "qid": int64(0)}, []int64{1, 2}, true)
	step(msgPullAll, map[string]any{"n": int64(2)}, []int64{11, 12}, true)
	step(msgPullAll, map[string]any{"n": int64(-1), "qid": int64(0)}, []int64{3}, false)
	step(msgPullAll, map[string]any{"n": int64(-1), "qid": int64(1)}, []int64{13}, false)
	if answer := client.expect(msgFailure, msgPullAll, map[string]any{"n": int64(1), "qid": int64(0)}); answer.meta["message"] != "No such statement: 0" {
		t.Fatalf("failure = %v", answer.meta)
	}
}

func TestBookmarksFollowCommittedTransactions(t *testing.T) {
	t.Run("file", func(t *testing.T) { testBookmarks(t, filepath.Join(t.TempDir(), "test.gqlite"), true) })
	t.Run("directory", func(t *testing.T) { testBookmarks(t, t.TempDir(), false) })
}

func testBookmarks(t *testing.T, path string, refusesLater bool) {
	database, err := db.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	client := dialBolt(t, NewServer(database, "graphdb 1.0"))
	all := map[string]any{"n": int64(-1)}
	with := func(bookmark any) map[string]any { return map[string]any{"bookmarks": []any{bookmark}} }
	bookmark := func(answer boltAnswer) string {
		t.Helper()
		text, _ := answer.meta["bookmark"].(string)
		if text == "" {
			t.Fatalf("no bookmark in %v", answer.meta)
		}
		return text
	}
	client.run(msgSuccess, "RETURN 1")
	read := bookmark(client.expect(msgSuccess, msgPullAll, all))
	client.expect(msgSuccess, msgBegin, with(read))
	client.run(msgSuccess, "CREATE (:Marked)")
	if answer := client.expect(msgSuccess, msgPullAll, all); answer.meta["bookmark"] != nil {
		t.Fatalf("bookmark before COMMIT: %v", answer.meta)
	}
	written := bookmark(client.expect(msgSuccess, msgCommit))
	if written == read {
		t.Fatalf("a write did not change the bookmark %s", read)
	}
	client.expect(msgSuccess, msgBegin, map[string]any{})
	if answer := client.expect(msgSuccess, msgRollback); answer.meta["bookmark"] != nil {
		t.Fatalf("bookmark after ROLLBACK: %v", answer.meta)
	}

	invalid := map[string]string{
		"nonsense": "Neo.ClientError.Transaction.InvalidBookmark",
	}
	if refusesLater {
		invalid[later(t, written, 1)] = "Neo.TransientError.Transaction.BookmarkTimeout"
	}
	for text, code := range invalid {
		for _, message := range [][]any{{msgBegin, with(text)}, {msgRun, "RETURN 1", map[string]any{}, with(text)}} {
			if answer := client.expect(msgFailure, message[0].(byte), message[1:]...); answer.meta["code"] != code {
				t.Errorf("bookmark %q: %v; want %s", text, answer.meta, code)
			}
			client.expect(msgSuccess, msgReset)
		}
	}

	// The bookmark stays valid when the database is opened again.
	if err := errors.Join(database.Checkpoint(), database.Close()); err != nil {
		t.Fatal(err)
	}
	if database, err = db.Open(path); err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	client = dialBolt(t, NewServer(database, "graphdb 1.0"))
	client.expect(msgSuccess, msgRun, "RETURN 1", map[string]any{}, with(written))
}

// later returns a bookmark for a transaction after the given one.
func later(t *testing.T, text string, transactions int64) string {
	t.Helper()
	bookmark, err := bolt.ParseBookmark(text)
	if err != nil {
		t.Fatal(err)
	}
	for id := range bookmark {
		bookmark[id] += transactions
	}
	return bookmark.String()
}
