package boltserver

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"strings"
	"testing"

	neo4j "github.com/neo4j/neo4j-go-driver/v5/neo4j"

	bolt "github.com/gzigurella/GrafQLite/internal/bolt"
	"github.com/gzigurella/GrafQLite/internal/db"
)

// startServer opens a fresh database, starts the Bolt server on an ephemeral localhost
// port, and returns the connectable bolt:// URI plus a cleanup function. It lets us drive a
// real neo4j driver against the in-process server for genuine wire-protocol interop.
func startServer(t *testing.T) (string, func()) {
	t.Helper()
	d, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	srv := NewServer(d, "graphdb 1.0")
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	go srv.Serve(ln)
	cleanup := func() { _ = ln.Close(); d.Close() }
	return fmt.Sprintf("bolt://127.0.0.1:%d", ln.Addr().(*net.TCPAddr).Port), cleanup
}

func TestBoltAgainstSingleFileDatabase(t *testing.T) {
	path := t.TempDir() + "/bolt.gqlite"
	d, err := db.OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	srv := NewServer(d, "graphdb 1.0")
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		_ = d.Close()
		t.Fatal(err)
	}
	go srv.Serve(ln)
	uri := fmt.Sprintf("bolt://127.0.0.1:%d", ln.Addr().(*net.TCPAddr).Port)
	drv := newDriver(t, uri)
	session := drv.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	if _, err := session.Run("CREATE (:SingleFile {ok: true})", nil); err != nil {
		t.Fatalf("single-file Bolt write: %v", err)
	}
	result, err := session.Run("MATCH (n:SingleFile) RETURN n.ok", nil)
	if err != nil {
		t.Fatalf("single-file Bolt read: %v", err)
	}
	records, err := result.Collect()
	if err != nil || len(records) != 1 || records[0].Values[0] != true {
		t.Fatalf("single-file Bolt result=%#v err=%v", records, err)
	}
	_ = session.Close()
	_ = drv.Close()
	_ = ln.Close()
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := db.OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close() //nolint:errcheck
	if err := reopened.CheckIntegrity(); err != nil {
		t.Fatal(err)
	}
}

// newDriver connects a real neo4j driver and forces the handshake + HELLO now, so any setup
// failure surfaces here rather than mid-query.
func newDriver(t *testing.T, uri string) neo4j.Driver {
	t.Helper()
	drv, err := neo4j.NewDriver(uri, neo4j.BasicAuth("neo4j", "password", ""))
	if err != nil {
		t.Fatalf("new driver: %v", err)
	}
	if err := drv.VerifyConnectivity(); err != nil {
		t.Fatalf("connect (handshake/HELLO failed): %v", err)
	}
	session := drv.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	result, err := session.Run("RETURN 1", nil)
	if err != nil {
		t.Fatalf("server info probe: %v", err)
	}
	summary, err := result.Consume()
	_ = session.Close()
	if err != nil {
		t.Fatalf("consume server info probe: %v", err)
	}
	info := summary.Server()
	if !strings.HasPrefix(info.Agent(), "Neo4j/") {
		t.Fatalf("Bolt HELLO server agent = %q, want Neo4j-compatible prefix", info.Agent())
	}
	return drv
}

func startAuthServer(t *testing.T) (string, func()) {
	t.Helper()
	d, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	srv := NewServerWithAuth(d, "graphdb 1.0", "gql", "secret")
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		d.Close()
		t.Fatalf("listen: %v", err)
	}
	go srv.Serve(ln)
	return fmt.Sprintf("bolt://127.0.0.1:%d", ln.Addr().(*net.TCPAddr).Port), func() {
		_ = ln.Close()
		_ = d.Close()
	}
}

func TestBoltAuthentication(t *testing.T) {
	uri, cleanup := startAuthServer(t)
	defer cleanup()

	bad, err := neo4j.NewDriver(uri, neo4j.BasicAuth("gql", "wrong", ""))
	if err != nil {
		t.Fatalf("new bad-auth driver: %v", err)
	}
	if err := bad.VerifyConnectivity(); err == nil {
		t.Fatal("bad credentials unexpectedly authenticated")
	} else if neoErr, ok := err.(*neo4j.Neo4jError); !ok || neoErr.Code != "Neo.ClientError.Security.Unauthorized" {
		t.Fatalf("bad credentials returned error %T with code %q, want Neo.ClientError.Security.Unauthorized", err, func() string {
			if neoErr, ok := err.(*neo4j.Neo4jError); ok {
				return neoErr.Code
			}
			return ""
		}())
	}
	_ = bad.Close()

	good, err := neo4j.NewDriver(uri, neo4j.BasicAuth("gql", "secret", ""))
	if err != nil {
		t.Fatalf("new good-auth driver: %v", err)
	}
	defer good.Close()
	if err := good.VerifyConnectivity(); err != nil {
		t.Fatalf("valid credentials rejected: %v", err)
	}
}

func TestBoltRejectsNonStructMessage(t *testing.T) {
	d, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	srv := NewServer(d, "graphdb 1.0")
	serverConn, clientConn := net.Pipe()
	defer clientConn.Close()
	go srv.serveConn(serverConn)

	handshake := make([]byte, 20)
	copy(handshake[:4], []byte{0x60, 0x60, 0xb0, 0x17})
	handshake[7] = 5 // offer Bolt 5.0 in the first slot
	if _, err := clientConn.Write(handshake); err != nil {
		t.Fatal(err)
	}
	var response [4]byte
	if _, err := io.ReadFull(clientConn, response[:]); err != nil {
		t.Fatal(err)
	}

	writer := bufio.NewWriter(clientConn)
	packer := bolt.NewPacker()
	packer.PackString("not-a-bolt-struct")
	if err := bolt.WriteChunk(writer, packer.Bytes()); err != nil {
		t.Fatal(err)
	}
	if err := bolt.WriteEmptyChunk(writer); err != nil {
		t.Fatal(err)
	}
	message, err := bolt.ReadMessage(bufio.NewReader(clientConn))
	if err != nil {
		t.Fatal(err)
	}
	value, err := bolt.NewUnpacker(message).ReadValue()
	if err != nil {
		t.Fatal(err)
	}
	failure, ok := value.(*bolt.PackStruct)
	if !ok || failure.Tag != msgFailure {
		t.Fatalf("response = %#v, want FAILURE struct", value)
	}
	fields, ok := fieldAt(failure, 0).(map[string]any)
	if !ok || fields["code"] != "Neo.ClientError.Request.Invalid" {
		t.Fatalf("failure fields = %#v, want invalid-request code", fieldAt(failure, 0))
	}
}

func TestAuthenticatedStandaloneShowDatabases(t *testing.T) {
	uri, cleanup := startAuthServer(t)
	defer cleanup()
	drv, err := neo4j.NewDriver(uri, neo4j.BasicAuth("gql", "secret", ""))
	if err != nil {
		t.Fatalf("new driver: %v", err)
	}
	defer drv.Close()
	session := drv.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer session.Close()
	result, err := session.Run("SHOW DATABASES", nil)
	if err != nil {
		t.Fatalf("SHOW DATABASES rejected: %v", err)
	}
	records, err := result.Collect()
	if err != nil {
		t.Fatalf("SHOW DATABASES consume failed: %v", err)
	}
	if len(records) != 1 || records[0].Values[0] != "gql" {
		t.Fatalf("SHOW DATABASES = %#v, want one gql row", records)
	}
}

func TestAuthenticatedDynamicTokenAuthorization(t *testing.T) {
	d, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := d.Query("CREATE (:Existing)-[:KnownType]->(:Existing)"); err != nil {
		t.Fatal(err)
	}
	srv := NewServerWithUsers(d, "graphdb 1.0", map[string]User{
		"editor": {Password: "secret", Roles: []string{"editor"}},
	})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go srv.Serve(ln)
	defer ln.Close()
	drv, err := neo4j.NewDriver(fmt.Sprintf("bolt://127.0.0.1:%d", ln.Addr().(*net.TCPAddr).Port), neo4j.BasicAuth("editor", "secret", ""))
	if err != nil {
		t.Fatal(err)
	}
	defer drv.Close()
	if err := drv.VerifyConnectivity(); err != nil {
		t.Fatal(err)
	}
	session := drv.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer session.Close()
	if _, err := session.Run(
		"WITH $label AS label, $typ AS typ CREATE (a:$(label))-[:$(typ)]->(b:$(label))",
		map[string]any{"label": "Existing", "typ": "KnownType"},
	); err != nil {
		t.Fatalf("existing dynamic tokens rejected: %v", err)
	}
	if _, err := session.Run(
		"WITH $label AS label CREATE (n:$(label))",
		map[string]any{"label": "NewDynamic"},
	); err == nil {
		t.Fatal("editor unexpectedly created a new dynamic label")
	}
}

func TestAuthenticatedCurrentUserProcedure(t *testing.T) {
	uri, cleanup := startAuthServer(t)
	defer cleanup()
	drv, err := neo4j.NewDriver(uri, neo4j.BasicAuth("gql", "secret", ""))
	if err != nil {
		t.Fatalf("new driver: %v", err)
	}
	if err := drv.VerifyConnectivity(); err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer drv.Close()
	session := drv.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer session.Close()
	result, err := session.Run("CALL dbms.showCurrentUser()", nil)
	if err != nil {
		t.Fatalf("dbms.showCurrentUser rejected: %v", err)
	}
	records, err := result.Collect()
	if err != nil || len(records) != 1 {
		t.Fatalf("dbms.showCurrentUser records=%#v err=%v", records, err)
	}
	if records[0].Values[0] != "gql" {
		t.Fatalf("current username=%#v, want gql", records[0].Values[0])
	}
	if records[0].Values[1] != nil {
		t.Fatalf("current roles=%#v, want null for Community-compatible metadata", records[0].Values[1])
	}
}

func TestBoltSessionRecoversAfterFailure(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()
	drv := newDriver(t, uri)
	defer drv.Close()
	session := drv.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer session.Close()

	failed, err := session.Run("RETURN duration.inYears(date('2020-01-01'), date('2021-01-01')) AS invalid", nil)
	if err == nil {
		_, err = failed.Consume()
	}
	if err == nil {
		t.Fatal("unsupported function unexpectedly succeeded")
	}

	recovered, err := session.Run("RETURN 42 AS answer", nil)
	if err != nil {
		t.Fatalf("session did not recover after RESET: %v", err)
	}
	record, err := recovered.Single()
	if err != nil {
		t.Fatalf("recovery result failed: %v", err)
	}
	if got := record.Values[0]; got != int64(42) {
		t.Fatalf("recovery answer=%#v, want 42", got)
	}
}

func TestAuthenticatedShowCurrentUser(t *testing.T) {
	uri, cleanup := startAuthServer(t)
	defer cleanup()
	drv, err := neo4j.NewDriver(uri, neo4j.BasicAuth("gql", "secret", ""))
	if err != nil {
		t.Fatalf("new driver: %v", err)
	}
	defer drv.Close()
	session := drv.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer session.Close()
	result, err := session.Run("SHOW CURRENT USER", nil)
	if err != nil {
		t.Fatalf("SHOW CURRENT USER rejected: %v", err)
	}
	records, err := result.Collect()
	if err != nil || len(records) != 1 {
		t.Fatalf("SHOW CURRENT USER records=%#v err=%v", records, err)
	}
	if got := records[0].Values[0]; got != "gql" {
		t.Fatalf("SHOW CURRENT USER username=%#v, want gql", got)
	}
	if len(records[0].Values) != 5 || records[0].Values[1] != nil || records[0].Values[3] != nil || records[0].Values[4] != nil {
		t.Fatalf("SHOW CURRENT USER row=%#v, want Community-compatible null metadata", records[0].Values)
	}
}

func TestAuthenticatedShowUsersYieldProjection(t *testing.T) {
	uri, cleanup := startAuthServer(t)
	defer cleanup()
	drv, err := neo4j.NewDriver(uri, neo4j.BasicAuth("gql", "secret", ""))
	if err != nil {
		t.Fatalf("new driver: %v", err)
	}
	defer drv.Close()
	session := drv.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer session.Close()
	result, err := session.Run("SHOW USERS YIELD user RETURN user ORDER BY user", nil)
	if err != nil {
		t.Fatalf("SHOW USERS projection rejected: %v", err)
	}
	records, err := result.Collect()
	if err != nil || len(records) != 1 || records[0].Values[0] != "gql" {
		t.Fatalf("SHOW USERS projection records=%#v err=%v", records, err)
	}
}

func TestRoleChangesApplyToExistingBoltSession(t *testing.T) {
	d, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	srv := NewServerWithUsers(d, "graphdb 1.0", map[string]User{
		"admin": {Password: "secret", Roles: []string{"admin"}},
		"alice": {Password: "secret", Roles: nil},
	})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go srv.Serve(ln)
	uri := fmt.Sprintf("bolt://127.0.0.1:%d", ln.Addr().(*net.TCPAddr).Port)
	admin, err := neo4j.NewDriver(uri, neo4j.BasicAuth("admin", "secret", ""))
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	alice, err := neo4j.NewDriver(uri, neo4j.BasicAuth("alice", "secret", ""))
	if err != nil {
		t.Fatal(err)
	}
	defer alice.Close()
	if err := admin.VerifyConnectivity(); err != nil {
		t.Fatal(err)
	}
	if err := alice.VerifyConnectivity(); err != nil {
		t.Fatal(err)
	}
	adminSession := admin.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer adminSession.Close()
	aliceSession := alice.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer aliceSession.Close()
	if result, err := aliceSession.Run("RETURN 1", nil); err == nil {
		if _, consumeErr := result.Consume(); consumeErr == nil {
			t.Fatal("role-less session unexpectedly read data")
		}
	}
	if result, err := adminSession.Run("GRANT ROLE reader TO alice", nil); err != nil {
		t.Fatal(err)
	} else if _, err := result.Consume(); err != nil {
		t.Fatal(err)
	}
	if result, err := aliceSession.Run("RETURN 1", nil); err != nil {
		t.Fatalf("granted reader role rejected on existing session: %v", err)
	} else if _, err := result.Single(); err != nil {
		t.Fatalf("granted reader role failed on existing session: %v", err)
	}
	if result, err := adminSession.Run("REVOKE ROLE reader FROM alice", nil); err != nil {
		t.Fatal(err)
	} else if _, err := result.Consume(); err != nil {
		t.Fatal(err)
	}
	if result, err := aliceSession.Run("RETURN 1", nil); err == nil {
		if _, consumeErr := result.Consume(); consumeErr == nil {
			t.Fatal("revoked reader role remained effective on existing session")
		}
	}
}

func TestListConnectionsReportsCurrentBoltSession(t *testing.T) {
	uri, cleanup := startAuthServer(t)
	defer cleanup()
	drv, err := neo4j.NewDriver(uri, neo4j.BasicAuth("gql", "secret", ""))
	if err != nil {
		t.Fatalf("new driver: %v", err)
	}
	if err := drv.VerifyConnectivity(); err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer drv.Close()
	peer, err := neo4j.NewDriver(uri, neo4j.BasicAuth("gql", "secret", ""))
	if err != nil {
		t.Fatalf("new peer driver: %v", err)
	}
	defer peer.Close()
	if err := peer.VerifyConnectivity(); err != nil {
		t.Fatalf("peer connect: %v", err)
	}
	peerSession := peer.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer peerSession.Close()
	peerResult, err := peerSession.Run("RETURN 1", nil)
	if err != nil {
		t.Fatalf("peer session: %v", err)
	}
	if _, err := peerResult.Consume(); err != nil {
		t.Fatalf("peer session result: %v", err)
	}
	session := drv.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer session.Close()
	result, err := session.Run("CALL dbms.listConnections()", nil)
	if err != nil {
		t.Fatalf("dbms.listConnections rejected: %v", err)
	}
	records, err := result.Collect()
	if err != nil || len(records) < 2 || len(records[0].Values) != 7 {
		t.Fatalf("dbms.listConnections records=%#v err=%v", records, err)
	}
	if records[0].Values[3] != "gql" || records[0].Values[2] != "bolt" {
		t.Fatalf("connection metadata=%#v", records[0].Values)
	}
	if records[0].Values[4] == "" {
		t.Fatalf("connection user agent is empty: %#v", records[0].Values)
	}
}

func TestBoltRoleAuthorization(t *testing.T) {
	t.Helper()
	m, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	srv := NewServerWithManagerUsers(m, "graphdb 1.0", map[string]User{
		"admin":  {Password: "admin-pass", Roles: []string{"admin"}},
		"writer": {Password: "writer-pass", Roles: []string{"writer"}},
		"reader": {Password: "reader-pass", Roles: []string{"reader"}},
	})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		m.Close()
		t.Fatal(err)
	}
	go srv.Serve(ln)
	defer func() { _ = ln.Close(); _ = m.Close() }()
	uri := fmt.Sprintf("bolt://127.0.0.1:%d", ln.Addr().(*net.TCPAddr).Port)
	open := func(name, password string) neo4j.Driver {
		driver, err := neo4j.NewDriver(uri, neo4j.BasicAuth(name, password, ""))
		if err != nil {
			t.Fatalf("new %s driver: %v", name, err)
		}
		if err := driver.VerifyConnectivity(); err != nil {
			driver.Close()
			t.Fatalf("connect %s: %v", name, err)
		}
		return driver
	}

	reader := open("reader", "reader-pass")
	defer reader.Close()
	readSession := reader.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	if result, err := readSession.Run("RETURN 1 AS value", nil); err != nil {
		t.Fatalf("reader read rejected: %v", err)
	} else if _, err := result.Consume(); err != nil {
		t.Fatalf("reader read consume failed: %v", err)
	}
	writeResult, err := readSession.Run("CREATE (:ReaderBlocked)", nil)
	if err == nil {
		_, err = writeResult.Consume()
	}
	readSession.Close()
	if neoErr, ok := err.(*neo4j.Neo4jError); !ok || neoErr.Code != "Neo.ClientError.Security.Forbidden" {
		t.Fatalf("reader write error = %v, want Security.Forbidden", err)
	}

	writer := open("writer", "writer-pass")
	defer writer.Close()
	writerSession := writer.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	if _, err := writerSession.Run("CREATE (:WriterAllowed)", nil); err != nil {
		t.Fatalf("writer mutation rejected: %v", err)
	}
	adminResult, err := writerSession.Run("SHOW DATABASES", nil)
	if err == nil {
		_, err = adminResult.Consume()
	}
	if neoErr, ok := err.(*neo4j.Neo4jError); !ok || neoErr.Code != "Neo.ClientError.Security.Forbidden" {
		t.Fatalf("writer admin error = %v, want Security.Forbidden", err)
	}
	infoResult, err := writerSession.Run("CALL dbms.info()", nil)
	if err != nil {
		t.Fatalf("writer dbms.info rejected: %v", err)
	}
	if _, err := infoResult.Consume(); err != nil {
		t.Fatalf("writer dbms.info consume failed: %v", err)
	}
	configResult, err := writerSession.Run("CALL dbms.listConfig()", nil)
	if err == nil {
		_, err = configResult.Consume()
	}
	if neoErr, ok := err.(*neo4j.Neo4jError); !ok || neoErr.Code != "Neo.ClientError.Security.Forbidden" {
		t.Fatalf("writer admin procedure error = %v, want Security.Forbidden", err)
	}
	writerSession.Close()

	admin := open("admin", "admin-pass")
	defer admin.Close()
	adminSession := admin.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	if _, err := adminSession.Run("SHOW DATABASES", nil); err != nil {
		t.Fatalf("admin query rejected: %v", err)
	}
	adminSession.Close()
}

func TestBoltRejectsUnknownDatabase(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()
	drv := newDriver(t, uri)
	defer drv.Close()
	sess := drv.NewSession(neo4j.SessionConfig{DatabaseName: "missing"})
	defer sess.Close()
	res, err := sess.Run(`RETURN 1`, nil)
	if err == nil {
		_, err = res.Consume()
	}
	if err == nil {
		t.Fatal("unknown database unexpectedly accepted")
	}
	neoErr, ok := err.(*neo4j.Neo4jError)
	if !ok || neoErr.Code != "Neo.ClientError.Database.DatabaseNotFound" {
		t.Fatalf("unknown database error = %T/%v, want Neo.ClientError.Database.DatabaseNotFound", err, err)
	}
}

func TestBoltAcceptsExplicitGqlDatabase(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()
	drv := newDriver(t, uri)
	defer drv.Close()
	sess := drv.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	defer sess.Close()
	res, err := sess.Run(`RETURN 1 AS value`, nil)
	if err != nil {
		t.Fatalf("explicit gql database rejected: %v", err)
	}
	records, err := res.Collect()
	if err != nil || len(records) != 1 {
		t.Fatalf("explicit gql result = %d records, err=%v", len(records), err)
	}
	assertVal(t, col(t, records[0], "value"), int64(1))
}

func TestBoltRoutesNamedDatabases(t *testing.T) {
	m, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	if err := m.Create("analytics"); err != nil {
		t.Fatal(err)
	}
	srv := NewServerWithManager(m, "graphdb 1.0")
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go srv.Serve(ln)
	defer ln.Close()
	uri := fmt.Sprintf("bolt://127.0.0.1:%d", ln.Addr().(*net.TCPAddr).Port)
	drv := newDriver(t, uri)
	defer drv.Close()
	for _, tc := range []struct {
		name string
		want int64
	}{
		{"gql", 1}, {"analytics", 2},
	} {
		sess := drv.NewSession(neo4j.SessionConfig{DatabaseName: tc.name})
		res, err := sess.Run("CREATE (n:Probe {value: $value}) RETURN n.value AS value", map[string]any{"value": tc.want})
		if err != nil {
			sess.Close()
			t.Fatalf("run in %s: %v", tc.name, err)
		}
		records, err := res.Collect()
		sess.Close()
		if err != nil || len(records) != 1 || col(t, records[0], "value") != tc.want {
			t.Fatalf("database %s result = %#v, err=%v", tc.name, records, err)
		}
	}
	for _, tc := range []struct {
		name string
		want int64
	}{
		{"gql", 1}, {"analytics", 1},
	} {
		sess := drv.NewSession(neo4j.SessionConfig{DatabaseName: tc.name})
		res, err := sess.Run("MATCH (n:Probe) RETURN count(n) AS count", nil)
		records, collectErr := res.Collect()
		sess.Close()
		if err != nil || collectErr != nil || len(records) != 1 || col(t, records[0], "count") != tc.want {
			t.Fatalf("database %s isolation result = %#v, err=%v/%v", tc.name, records, err, collectErr)
		}
	}
}

func TestBoltDatabaseLifecycleCommands(t *testing.T) {
	m, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	srv := NewServerWithManager(m, "graphdb 1.0")
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go srv.Serve(ln)
	defer ln.Close()
	drv := newDriver(t, fmt.Sprintf("bolt://127.0.0.1:%d", ln.Addr().(*net.TCPAddr).Port))
	defer drv.Close()
	sess := drv.NewSession(neo4j.SessionConfig{DatabaseName: "gql"})
	if _, err := sess.Run("CREATE DATABASE reporting", nil); err != nil {
		sess.Close()
		t.Fatal(err)
	}
	if _, err := sess.Run("CREATE ALIAS reports FOR DATABASE reporting", nil); err != nil {
		sess.Close()
		t.Fatal(err)
	}
	aliasSession := drv.NewSession(neo4j.SessionConfig{DatabaseName: "reports"})
	aliasResult, err := aliasSession.Run("RETURN 7 AS value", nil)
	if err != nil {
		aliasSession.Close()
		sess.Close()
		t.Fatal(err)
	}
	aliasRecords, err := aliasResult.Collect()
	aliasSession.Close()
	if err != nil || len(aliasRecords) != 1 || col(t, aliasRecords[0], "value") != int64(7) {
		sess.Close()
		t.Fatalf("alias routing result = %#v, err=%v", aliasRecords, err)
	}
	rows, err := sess.Run("SHOW DATABASES", nil)
	if err != nil {
		sess.Close()
		t.Fatal(err)
	}
	records, err := rows.Collect()
	if err != nil || len(records) != 2 {
		sess.Close()
		t.Fatalf("SHOW DATABASES = %#v, err=%v", records, err)
	}
	if _, err := sess.Run("ALTER DATABASE reporting SET ACCESS READ ONLY", nil); err != nil {
		sess.Close()
		t.Fatal(err)
	}
	readOnlySession := drv.NewSession(neo4j.SessionConfig{DatabaseName: "reporting"})
	readOnlyResult, err := readOnlySession.Run("CREATE (:Blocked)", nil)
	if err == nil {
		_, err = readOnlyResult.Consume()
	}
	readOnlySession.Close()
	if err == nil || !strings.Contains(err.Error(), "read-only") {
		sess.Close()
		t.Fatalf("read-only database accepted a write: %v", err)
	}
	if _, err := sess.Run("ALTER DATABASE reporting SET ACCESS READ WRITE", nil); err != nil {
		sess.Close()
		t.Fatal(err)
	}
	// A failed Bolt RUN leaves that physical session in a failed state until
	// RESET; use a fresh driver here to verify the next connection's routing.
	rwDrv := newDriver(t, fmt.Sprintf("bolt://127.0.0.1:%d", ln.Addr().(*net.TCPAddr).Port))
	defer rwDrv.Close()
	readWriteSession := rwDrv.NewSession(neo4j.SessionConfig{DatabaseName: "reporting"})
	if _, err := readWriteSession.Run("CREATE (:Allowed)", nil); err != nil {
		readWriteSession.Close()
		sess.Close()
		t.Fatalf("read-write database rejected a write: %v", err)
	}
	readWriteSession.Close()
	if _, err := sess.Run("DROP DATABASE reporting", nil); err != nil {
		sess.Close()
		t.Fatal(err)
	}
	sess.Close()
	missing := drv.NewSession(neo4j.SessionConfig{DatabaseName: "reporting"})
	res, err := missing.Run("RETURN 1", nil)
	if err == nil {
		_, err = res.Consume()
	}
	missing.Close()
	if err == nil {
		t.Fatal("dropped database remained routable")
	}
}

func TestE2EIndexProcedures(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()
	drv := newDriver(t, uri)
	defer drv.Close()
	runQuery(t, drv, `CREATE FULLTEXT INDEX docs FOR (n:Doc) ON EACH [n.title]`, nil)
	runQuery(t, drv, `CREATE VECTOR INDEX embeddings FOR (n:Doc) ON (n.embedding) OPTIONS {indexConfig: {'vector.dimensions': 2}}`, nil)
	runQuery(t, drv, `CREATE (:Doc {title: "Graph", embedding: [1.0, 0.0]})`, nil)
	text := runQuery(t, drv, `CALL db.index.fulltext.queryNodes("docs", "graph") YIELD node RETURN node.title AS title`, nil)
	if len(text) != 1 || col(t, text[0], "title") != "Graph" {
		t.Fatalf("fulltext procedure returned %#v", text)
	}
	vector := runQuery(t, drv, `CALL db.index.vector.queryNodes("embeddings", 1, [1.0, 0.0]) YIELD node RETURN node.title AS title`, nil)
	if len(vector) != 1 || col(t, vector[0], "title") != "Graph" {
		t.Fatalf("vector procedure returned %#v", vector)
	}
}

// runQuery executes an auto-commit statement and collects all records.
func runQuery(t *testing.T, drv neo4j.Driver, q string, params map[string]any) []*neo4j.Record {
	t.Helper()
	sess := drv.NewSession(neo4j.SessionConfig{AccessMode: neo4j.AccessModeWrite})
	defer sess.Close()
	res, err := sess.Run(q, params)
	if err != nil {
		t.Fatalf("run %q: %v", q, err)
	}
	recs, err := res.Collect()
	if err != nil {
		t.Fatalf("collect for %q: %v", q, err)
	}
	return recs
}

// col returns the named column's value from a record, failing if it is absent.
func col(t *testing.T, r *neo4j.Record, key string) any {
	t.Helper()
	v, ok := r.Get(key)
	if !ok {
		t.Fatalf("column %q not found in result keys", key)
	}
	return v
}

// TestE2EScalars roundtrips every scalar value type and query parameters through a real driver.
func TestE2EScalars(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()
	drv := newDriver(t, uri)
	defer drv.Close()

	recs := runQuery(t, drv, `RETURN 42 AS i, -7 AS neg, 3.5 AS f, "hello" AS s, true AS b, false AS bf`, nil)
	if len(recs) != 1 {
		t.Fatalf("want 1 record, got %d", len(recs))
	}
	r := recs[0]
	assertVal(t, col(t, r, "i"), int64(42))
	assertVal(t, col(t, r, "neg"), int64(-7))
	assertFloat(t, col(t, r, "f"), 3.5)
	assertVal(t, col(t, r, "s"), "hello")
	assertVal(t, col(t, r, "b"), true)
	assertVal(t, col(t, r, "bf"), false)

	// Parameters roundtrip in both directions (client -> server -> client).
	recs = runQuery(t, drv, `RETURN $a AS a, $b AS b, $c AS c`, map[string]any{"a": int64(123), "b": "world", "c": true})
	assertVal(t, col(t, recs[0], "a"), int64(123))
	assertVal(t, col(t, recs[0], "b"), "world")
	assertVal(t, col(t, recs[0], "c"), true)
}

func TestE2ETemporalValues(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()
	drv := newDriver(t, uri)
	defer drv.Close()
	sess := drv.NewSession(neo4j.SessionConfig{AccessMode: neo4j.AccessModeRead})
	defer sess.Close()
	res, err := sess.Run(`RETURN datetime('2020-02-29T12:34:56.123Z') AS dt, datetime('2015-07-21T21:40:32.142+08:45[Australia/Eucla]') AS named, duration('P1Y2DT3.5S') AS dur`, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := res.Collect(); err != nil {
		t.Fatalf("temporal values failed to hydrate: %v", err)
	}
}

// TestE2ECollections roundtrips lists and maps.
func TestE2ECollections(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()
	drv := newDriver(t, uri)
	defer drv.Close()

	recs := runQuery(t, drv, `RETURN [10, 20, "x"] AS l, {a: 1, b: "y"} AS m`, nil)
	lst, ok := col(t, recs[0], "l").([]any)
	if !ok || len(lst) != 3 {
		t.Fatalf("want list of 3, got %#v", col(t, recs[0], "l"))
	}
	assertVal(t, lst[0], int64(10))
	assertVal(t, lst[2], "x")

	mp, ok := col(t, recs[0], "m").(map[string]any)
	if !ok || len(mp) != 2 {
		t.Fatalf("want map of 2, got %#v", col(t, recs[0], "m"))
	}
	assertVal(t, mp["a"], int64(1))
	assertVal(t, mp["b"], "y")
}

// TestE2ENodesRelsPaths exercises node creation (with params), relationship traversal, and
// path construction — the graph-specific value types.
func TestE2ENodesRelsPaths(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()
	drv := newDriver(t, uri)
	defer drv.Close()

	runQuery(t, drv, `CREATE (p:Person {name: $n}) RETURN p.name AS name`, map[string]any{"n": "Alice"})
	runQuery(t, drv, `CREATE (:Person {name: "Bob"})`, nil)
	runQuery(t, drv, `MATCH (a:Person {name:"Alice"}), (b:Person {name:"Bob"}) CREATE (a)-[:KNOWS {since: 2020}]->(b)`, nil)

	// Read a node back as a full Node value.
	recs := runQuery(t, drv, `MATCH (p:Person {name:"Alice"}) RETURN p`, nil)
	if len(recs) != 1 {
		t.Fatalf("want 1 person, got %d", len(recs))
	}
	nv, ok := col(t, recs[0], "p").(neo4j.Node)
	if !ok {
		t.Fatalf("want neo4j.Node, got %T", col(t, recs[0], "p"))
	}
	foundLabel := false
	for _, l := range nv.Labels {
		if l == "Person" {
			foundLabel = true
		}
	}
	if !foundLabel {
		t.Errorf("node missing Person label; got %v", nv.Labels)
	}
	assertVal(t, nv.Props["name"], "Alice")

	// Relationship traversal.
	recs = runQuery(t, drv, `MATCH (a:Person)-[r:KNOWS]->(b:Person) RETURN a.name AS an, b.name AS bn, type(r) AS t`, nil)
	if len(recs) != 1 {
		t.Fatalf("want 1 traversal row, got %d", len(recs))
	}
	assertVal(t, col(t, recs[0], "an"), "Alice")
	assertVal(t, col(t, recs[0], "bn"), "Bob")
	assertVal(t, col(t, recs[0], "t"), "KNOWS")

	// Standalone relationship value roundtrip (including its properties).
	recs = runQuery(t, drv, `MATCH ()-[r:KNOWS]->() RETURN r`, nil)
	if len(recs) != 1 {
		t.Fatalf("want 1 rel row, got %d", len(recs))
	}
	rv, ok := col(t, recs[0], "r").(neo4j.Relationship)
	if !ok {
		t.Fatalf("want neo4j.Relationship, got %T", col(t, recs[0], "r"))
	}
	assertVal(t, rv.Type, "KNOWS")
	assertVal(t, rv.Props["since"], int64(2020))

	// Path value roundtrip (2 nodes, 1 relationship).
	recs = runQuery(t, drv, `MATCH p=()-[:KNOWS]->() RETURN p`, nil)
	if len(recs) != 1 {
		t.Fatalf("want 1 path row, got %d", len(recs))
	}
	pv, ok := col(t, recs[0], "p").(neo4j.Path)
	if !ok {
		t.Fatalf("want neo4j.Path, got %T", col(t, recs[0], "p"))
	}
	if len(pv.Nodes) != 2 || len(pv.Relationships) != 1 {
		t.Errorf("path shape: want 2 nodes / 1 rel, got %d nodes / %d rels", len(pv.Nodes), len(pv.Relationships))
	}
}

// TestE2EMultiRow verifies that a multi-row result streams back completely and in order.
func TestE2EMultiRow(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()
	drv := newDriver(t, uri)
	defer drv.Close()

	const N = 50 // more than one chunk's worth of small records
	recs := runQuery(t, drv, `UNWIND range(1, `+fmt.Sprint(N)+`) AS x RETURN x`, nil)
	if len(recs) != N {
		t.Fatalf("want %d rows, got %d", N, len(recs))
	}
	for i := 0; i < N; i++ {
		assertVal(t, recs[i].Values[0], int64(i+1))
	}
}

func assertVal(t *testing.T, got any, want any) {
	t.Helper()
	if got != want {
		t.Errorf("value mismatch: got %#v (%T), want %#v (%T)", got, got, want, want)
	}
}

func assertFloat(t *testing.T, got any, want float64) {
	t.Helper()
	f, ok := got.(float64)
	if !ok || f != want {
		t.Errorf("float mismatch: got %#v (%T), want %v", got, got, want)
	}
}
