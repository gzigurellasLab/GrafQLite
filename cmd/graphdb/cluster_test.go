package main

import (
	"context"
	"fmt"
	"math/rand/v2"
	"net"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/neo4j/neo4j-go-driver/v5/neo4j"
)

// TestMain runs gql instead of the tests if a test starts this program again.
func TestMain(m *testing.M) {
	if os.Getenv("GQL_TEST_COMMAND") != "" {
		main()
		return
	}
	os.Exit(m.Run())
}

// testProcess is a server of a cluster in a process of its own.
type testProcess struct {
	t       *testing.T
	root    string
	ports   [5]string // Bolt, cluster, Raft, routing, and HTTP
	args    []string
	command *exec.Cmd
	output  processOutput
}

// processOutput can be read while the process still writes.
type processOutput struct {
	mu   sync.Mutex
	text strings.Builder
}

func (o *processOutput) Write(text []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.text.Write(text)
}

func (o *processOutput) String() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.text.String()
}

func newTestProcesses(t *testing.T, count int, settings ...string) []*testProcess {
	t.Helper()
	var processes []*testProcess
	var endpoints []string
	for range count {
		process := &testProcess{t: t, root: t.TempDir()}
		for i := range process.ports {
			// The system does not give a port below 32768 to a connection, so a
			// server that starts again can use it.
			for process.ports[i] == "" {
				port := strconv.Itoa(21000 + rand.IntN(11000))
				if listener, err := net.Listen("tcp", "127.0.0.1:"+port); err == nil {
					process.ports[i] = port
					defer func() { _ = listener.Close() }()
				}
			}
		}
		endpoints = append(endpoints, "localhost:"+process.ports[1])
		processes = append(processes, process)
	}
	for _, process := range processes {
		process.args = []string{"serve-root", process.root, "--port", process.ports[0], "--user", "neo4j", "--password", "secret-of-all"}
		for _, setting := range append([]string{
			"dbms.cluster.endpoints=" + strings.Join(endpoints, ","),
			"server.cluster.listen_address=:" + process.ports[1],
			"server.cluster.advertised_address=:" + process.ports[1],
			"server.cluster.raft.listen_address=:" + process.ports[2],
			"server.cluster.raft.advertised_address=:" + process.ports[2],
			"server.routing.listen_address=:" + process.ports[3],
			"server.routing.advertised_address=:" + process.ports[3],
			"server.http.listen_address=:" + process.ports[4],
		}, settings...) {
			process.args = append(process.args, "--setting", setting)
		}
	}
	t.Cleanup(func() {
		for i, process := range processes {
			process.kill()
			if t.Failed() {
				t.Logf("output of server %d:\n%s", i, process.output.String())
			}
		}
	})
	return processes
}

func (p *testProcess) start() {
	p.t.Helper()
	program, err := os.Executable()
	if err != nil {
		p.t.Fatal(err)
	}
	p.command = exec.Command(program, p.args...)
	p.command.Env = append(os.Environ(), "GQL_TEST_COMMAND=1")
	p.command.Stdout, p.command.Stderr = &p.output, &p.output
	if err := p.command.Start(); err != nil {
		p.t.Fatal(err)
	}
}

// kill stops the process without a chance to say goodbye.
func (p *testProcess) kill() {
	if p.command != nil {
		_ = p.command.Process.Kill()
		_ = p.command.Wait()
		p.command = nil
	}
}

// run executes a query until it succeeds, and returns its first column.
func (p *testProcess) run(scheme, database, query string) []any {
	p.t.Helper()
	var err error
	for deadline := time.Now().Add(40 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		var values []any
		if values, err = p.runOnce(scheme, database, query); err == nil {
			return values
		}
	}
	p.t.Fatalf("%s: %v", query, err)
	return nil
}

func (p *testProcess) runOnce(scheme, database, query string) ([]any, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	driver, err := neo4j.NewDriverWithContext(scheme+"://localhost:"+p.ports[0], neo4j.BasicAuth("neo4j", "secret-of-all", ""))
	if err != nil {
		return nil, err
	}
	defer func() { _ = driver.Close(ctx) }()
	result, err := neo4j.ExecuteQuery(ctx, driver, query, nil, neo4j.EagerResultTransformer, neo4j.ExecuteQueryWithDatabase(database))
	if err != nil {
		return nil, err
	}
	var values []any
	for _, record := range result.Records {
		values = append(values, record.Values[0])
	}
	return values, nil
}

// waitFor runs a query until it returns the values.
func (p *testProcess) waitFor(database, query string, want ...any) {
	p.t.Helper()
	var got []any
	for deadline := time.Now().Add(40 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		if got = p.run("bolt", database, query); slices.Equal(got, want) {
			return
		}
	}
	p.t.Fatalf("%s: got %v, want %v", query, got, want)
}

func TestServeRootFormsACluster(t *testing.T) {
	servers := newTestProcesses(t, 3, "initial.dbms.default_primaries_count=3", "initial.server.tags=test,local")
	for _, server := range servers {
		server.start()
	}
	servers[0].run("neo4j", "neo4j", `CREATE (:Movie {title: 'The Matrix'})`)
	const count = `MATCH (m:Movie) RETURN count(m)`
	for _, server := range servers {
		server.waitFor("neo4j", count, int64(1))
	}
	servers[0].waitFor("system", `SHOW SERVERS YIELD tags RETURN DISTINCT tags[0] + ' ' + tags[1]`, "local test")

	available := "http://localhost:" + servers[0].ports[4] + "/db/neo4j/cluster/available"
	if answer, err := http.Get(available); err != nil || answer.StatusCode != http.StatusUnauthorized {
		t.Errorf("without a user: %v, %v", answer, err)
	}
	if answer, err := http.Get(strings.Replace(available, "//", "//neo4j:secret-of-all@", 1)); err != nil || answer.StatusCode != http.StatusOK {
		t.Errorf("available: %v, %v", answer, err)
	}

	// The process that takes the writes dies. The others need both votes.
	servers[0].waitFor("system", `SHOW DATABASE neo4j YIELD currentStatus RETURN currentStatus`, "online", "online", "online")
	leader := servers[0].run("bolt", "system", `SHOW DATABASE neo4j YIELD address, writer WHERE writer RETURN address`)[0]
	lost := slices.IndexFunc(servers, func(p *testProcess) bool { return leader == "localhost:"+p.ports[0] })
	if lost < 0 {
		t.Fatalf("no server has the address %v", leader)
	}
	servers[lost].kill()
	others := slices.Delete(slices.Clone(servers), lost, lost+1)
	others[0].run("neo4j", "neo4j", `MERGE (:Movie {title: 'Speed'})`)
	servers[lost].start()
	for _, server := range servers {
		server.waitFor("neo4j", count, int64(2))
	}
}

// Two of three servers are lost. The third one founds a cluster with a new one.
// The first example for analytics in the manual of Neo4j: one server writes, and
// it knows only itself.
func TestClusterWithOneWriter(t *testing.T) {
	processes := newTestProcesses(t, 3)
	for i, process := range processes {
		if i == 0 {
			process.args = append(process.args, "--setting", "dbms.cluster.endpoints=localhost:"+process.ports[1])
		} else {
			process.args = append(process.args, "--setting", "initial.server.mode_constraint=SECONDARY", "--setting", "server.cluster.system_database_mode=SECONDARY")
		}
		process.start()
	}
	states := `SHOW SERVERS YIELD state, modeConstraint RETURN state + ' ' + modeConstraint AS one ORDER BY one`
	processes[2].waitFor("system", states, "Enabled NONE", "Free SECONDARY", "Free SECONDARY")
	writer := processes[0]
	for _, id := range writer.run("bolt", "system", `SHOW SERVERS YIELD serverId, state WHERE state = 'Free' RETURN serverId`) {
		writer.run("bolt", "system", fmt.Sprintf(`ENABLE SERVER '%s'`, id))
	}
	writer.run("bolt", "system", `CREATE DATABASE films TOPOLOGY 1 PRIMARY 2 SECONDARIES WAIT`)
	writer.run("bolt", "films", `CREATE (:Film)`)
	for _, process := range processes {
		process.waitFor("films", `MATCH (n:Film) RETURN count(n)`, int64(1))
	}
	rows := writer.run("bolt", "system", `SHOW DATABASE films YIELD role, writer RETURN role + ' ' + toString(writer) AS one ORDER BY one`)
	if want := []any{"primary true", "secondary false", "secondary false"}; !slices.Equal(rows, want) {
		t.Errorf("got %v, want %v", rows, want)
	}
}

func TestUnbindCommands(t *testing.T) {
	servers := newTestProcesses(t, 3, "initial.dbms.default_primaries_count=3", "dbms.cluster.minimum_initial_system_primaries_count=3")
	for _, server := range servers {
		server.start()
	}
	servers[0].run("neo4j", "system", `CREATE ALIAS cinema FOR DATABASE neo4j`)
	for _, server := range servers {
		server.waitFor("system", `SHOW ALIASES FOR DATABASE YIELD name`, "cinema")
	}
	gql := func(works bool, args ...string) string {
		t.Helper()
		command := exec.Command(os.Args[0], args...)
		command.Env = append(os.Environ(), "GQL_TEST_COMMAND=1")
		output, err := command.CombinedOutput()
		if (err == nil) != works {
			t.Fatalf("%v: %v, %s", args, err, output)
		}
		return string(output)
	}
	gql(false, "unbind-system-db", servers[2].root) // it runs
	for _, server := range servers {
		server.kill()
	}
	gql(false, "unbind-system-db")
	gql(false, "unbind-system-db", t.TempDir())
	archives := t.TempDir()
	if output := gql(true, "unbind-system-db", servers[2].root, "--archive-path", archives); !strings.Contains(output, "archive: "+archives) {
		t.Error(output)
	}
	if output := gql(true, "unbind-server", servers[1].root); !strings.Contains(output, "databases: "+servers[1].root) {
		t.Error(output)
	}
	for _, server := range servers[:2] {
		server.root = t.TempDir()
		server.args[1] = server.root
	}
	for _, server := range servers {
		server.start()
	}
	for _, server := range servers {
		server.waitFor("system", `SHOW ALIASES FOR DATABASE YIELD name`, "cinema")
	}
}

func TestClusterSettings(t *testing.T) {
	for _, c := range []struct{ setting, problem string }{
		{"dbms.cluster.endpoints=a:1:2", "dbms.cluster.endpoints"},
		{"dbms.cluster.minimum_initial_system_primaries_count=0", "minimum"},
		{"initial.dbms.default_primaries_count=12", "maximum"},
		{"initial.server.mode_constraint=BOTH", "PRIMARY, SECONDARY, NONE"},
	} {
		command := exec.Command(os.Args[0], "serve-root", t.TempDir(), "--port", "0", "--setting", c.setting)
		command.Env = append(os.Environ(), "GQL_TEST_COMMAND=1")
		output, err := command.CombinedOutput()
		if err == nil || !strings.Contains(string(output), c.problem) {
			t.Errorf("%s: %v, %s", c.setting, err, output)
		}
	}
	// One file has no other servers.
	command := exec.Command(os.Args[0], "serve", t.TempDir()+"/a.gqlite", "--port", "0", "--setting", "dbms.cluster.endpoints=localhost:6000")
	command.Env = append(os.Environ(), "GQL_TEST_COMMAND=1")
	if output, err := command.CombinedOutput(); err == nil || !strings.Contains(string(output), "serve-root") {
		t.Errorf("serve in a cluster: %v, %s", err, output)
	}
}

// testNames answers in place of a DNS server.
type testNames struct{}

func (testNames) LookupHost(_ context.Context, host string) ([]string, error) {
	if host != "cluster.example" {
		return nil, &net.DNSError{Name: host, IsNotFound: true}
	}
	return []string{"192.0.2.2", "192.0.2.1", "2001:db8::1"}, nil
}

func (testNames) LookupSRV(_ context.Context, service, proto, name string) (string, []*net.SRV, error) {
	if service != "" || proto != "" || name != "cluster.example" {
		return "", nil, &net.DNSError{Name: name, IsNotFound: true}
	}
	return name, []*net.SRV{{Target: "b.example.", Port: 6001}, {Target: "a.example.", Port: 6000}}, nil
}

func TestFindServers(t *testing.T) {
	for _, c := range []struct {
		kind, endpoint string
		want           []string
	}{
		{"LIST", "b.example:6001", []string{"b.example:6001"}},
		{"LIST", "b.example", []string{"b.example:6000"}},
		{"LIST", "[2001:db8::1]:6001", []string{"[2001:db8::1]:6001"}},
		{"DNS", "cluster.example:6001", []string{"192.0.2.1:6001", "192.0.2.2:6001", "[2001:db8::1]:6001"}},
		{"SRV", "cluster.example:0", []string{"a.example:6000", "b.example:6001"}},
	} {
		got, err := findServers(t.Context(), testNames{}, c.kind, []string{c.endpoint})
		if err != nil || !slices.Equal(got, c.want) {
			t.Errorf("%s %s: got %v, %v, want %v", c.kind, c.endpoint, got, err, c.want)
		}
	}
	if got, err := findServers(t.Context(), testNames{}, "DNS", []string{"other.example:6000"}); err == nil {
		t.Errorf("unknown name: %v", got)
	}
}
