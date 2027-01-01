package main

import (
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/neo4j/neo4j-go-driver/v5/neo4j"
)

// metricsAt reads the metrics that a server has for Prometheus.
func metricsAt(t *testing.T, address string) map[string]float64 {
	t.Helper()
	answer, err := http.Get("http://" + address + "/metrics")
	if err != nil {
		t.Fatal(err)
	}
	defer answer.Body.Close()
	text, err := io.ReadAll(answer.Body)
	if err != nil {
		t.Fatal(err)
	}
	values := map[string]float64{}
	for _, line := range regexp.MustCompile(`(?m)^(\S+) (\S+)$`).FindAllSubmatch(text, -1) {
		if values[string(line[1])], err = strconv.ParseFloat(string(line[2]), 64); err != nil {
			t.Error(err)
		}
	}
	return values
}

func freeAddress(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "localhost:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()
	return listener.Addr().String()
}

func TestMetricsForPrometheus(t *testing.T) {
	address := freeAddress(t)
	server := startAlone(t, "server.metrics.prometheus.enabled=true", "server.metrics.prometheus.endpoint="+address, "server.metrics.filter=*",
		"server.metrics.deny_filter=*vm.heap.max")
	server.run("bolt", "neo4j", `CREATE (:A)-[:B {c: 1}]->(:D)`)
	server.run("bolt", "neo4j", `MATCH (n) RETURN n`)
	if _, err := server.runOnce("bolt", "neo4j", `RETURN 1 / 0`); err == nil {
		t.Error("1 / 0 has a result")
	}
	server.run("bolt", "system", `CREATE DATABASE other WAIT`)

	ctx := context.Background()
	driver, err := neo4j.NewDriverWithContext("bolt://localhost:"+server.ports[0], neo4j.BasicAuth("neo4j", "secret-of-all", ""))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = driver.Close(ctx) }()
	session := driver.NewSession(ctx, neo4j.SessionConfig{DatabaseName: "other"})
	for _, commit := range []bool{true, false} {
		transaction, err := session.BeginTransaction(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if result, err := transaction.Run(ctx, `CREATE ()`, nil); err != nil {
			t.Fatal(err)
		} else if _, err := result.Consume(ctx); err != nil {
			t.Fatal(err)
		}
		if got := metricsAt(t, address); got["neo4j_database_other_transaction_active"] != 1 || got["neo4j_database_other_transaction_active_write"] != 1 {
			t.Errorf("during a transaction: %v, %v", got["neo4j_database_other_transaction_active"], got["neo4j_database_other_transaction_active_write"])
		}
		if commit {
			err = transaction.Commit(ctx)
		} else {
			err = transaction.Rollback(ctx)
		}
		if err != nil {
			t.Fatal(err)
		}
	}

	const first, other = "neo4j_database_neo4j_", "neo4j_database_other_"
	want := map[string]float64{
		first + "transaction_started_total": 3, first + "transaction_committed_total": 2, first + "transaction_committed_read_total": 1,
		first + "transaction_committed_write_total": 1, first + "transaction_rollbacks_total": 1, first + "transaction_rollbacks_read_total": 1,
		first + "transaction_rollbacks_write_total": 0, first + "transaction_active": 0, first + "transaction_peak_concurrent_total": 1,
		first + "neo4j_count_node": 2, first + "neo4j_count_relationship": 1, first + "neo4j_count_relationship_types": 1,
		first + "ids_in_use_node": 2, first + "ids_in_use_relationship": 1, first + "ids_in_use_relationship_type": 1, first + "ids_in_use_property": 1,
		first + "db_query_execution_success_total": 2, first + "db_query_execution_failure_total": 1,
		first + "db_query_execution_latency_millis_count": 2,
		other + "transaction_committed_write_total":       1, other + "transaction_rollbacks_write_total": 1, other + "transaction_active_write": 0,
		other + "db_query_execution_success_total": 2, other + "neo4j_count_node": 1,
		"neo4j_dbms_db_state_count_hosted": 3, "neo4j_dbms_db_state_count_failed": 0, "neo4j_dbms_db_state_count_desired_started": 3,
		"neo4j_dbms_db_operation_count_create_total": 1, "neo4j_dbms_db_operation_count_stop_total": 0,
		"neo4j_dbms_bolt_connections_running": 0, "neo4j_dbms_bolt_connections_idle": 1,
		"neo4j_dbms_bolt_messages_failed_total": 1,
	}
	server.run("bolt", "system", `SHOW DATABASES`) // the connections of run are closed after it
	deadline := time.Now().Add(10 * time.Second)
	for {
		got := metricsAt(t, address)
		if (got["neo4j_dbms_bolt_connections_idle"] != 1 || got["neo4j_dbms_bolt_connections_running"] != 0) && time.Now().Before(deadline) {
			time.Sleep(20 * time.Millisecond)
			continue
		}
		for name, value := range want {
			if found, known := got[name]; !known || found != value {
				t.Errorf("%s: %v (known: %v), want %v", name, found, known, value)
			}
		}
		for _, name := range []string{first + "store_size_full", first + "store_size_database", first + "transaction_last_committed_tx_id_total",
			"neo4j_dbms_bolt_connections_opened_total", "neo4j_dbms_bolt_messages_received_total", "neo4j_dbms_bolt_messages_started_total",
			"neo4j_dbms_bolt_messages_done_total", "neo4j_dbms_bolt_accumulated_processing_time_total", "neo4j_dbms_vm_heap_used"} {
			if got[name] <= 0 {
				t.Errorf("%s: %v", name, got[name])
			}
		}
		if got["neo4j_dbms_bolt_connections_opened_total"] != got["neo4j_dbms_bolt_connections_closed_total"]+1 {
			t.Errorf("connections: %v opened, %v closed", got["neo4j_dbms_bolt_connections_opened_total"], got["neo4j_dbms_bolt_connections_closed_total"])
		}
		if _, known := got["neo4j_dbms_vm_heap_max"]; known {
			t.Error("the filter does not hide a metric")
		}
		break
	}
}

func TestMetricsForGraphiteAndFiles(t *testing.T) {
	graphite, err := net.Listen("tcp", "localhost:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = graphite.Close() }()
	directory := filepath.Join(t.TempDir(), "metrics")
	startAlone(t, "server.metrics.graphite.enabled=true", "server.metrics.graphite.server="+graphite.Addr().String(), "server.metrics.graphite.interval=20ms",
		"server.metrics.csv.interval=20ms", "server.directories.metrics="+directory, "server.metrics.prefix=mine")
	_ = graphite.(*net.TCPListener).SetDeadline(time.Now().Add(20 * time.Second))
	connection, err := graphite.Accept()
	if err != nil {
		t.Fatal(err)
	}
	text, _ := io.ReadAll(connection)
	if !regexp.MustCompile(`(?m)^mine\.database\.neo4j\.neo4j\.count\.node 0 \d{10}$`).Match(text) {
		t.Errorf("Graphite got %s", text)
	}
	path := filepath.Join(directory, "mine.database.neo4j.neo4j.count.node.csv")
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		content, _ := os.ReadFile(path)
		if regexp.MustCompile(`^t,value\n\d{10},0\n`).Match(content) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the file has %q", content)
		}
	}
}

func TestMetricsOfACluster(t *testing.T) {
	servers := newTestProcesses(t, 3, "initial.dbms.default_primaries_count=3", "server.metrics.prometheus.enabled=true", "server.metrics.filter=*")
	var addresses []string
	for _, server := range servers {
		address := freeAddress(t)
		addresses = append(addresses, address)
		server.args = append(server.args, "--setting", "server.metrics.prometheus.endpoint="+address)
		server.start()
	}
	servers[0].waitFor("system", `SHOW DATABASE neo4j YIELD currentPrimariesCount RETURN DISTINCT currentPrimariesCount`, int64(3))
	for range 3 {
		servers[0].run("neo4j", "neo4j", `CREATE ()`)
	}
	const raft = "neo4j_database_neo4j_cluster_raft_"
	sums := func() (sum map[string]float64, all []map[string]float64) {
		sum = map[string]float64{}
		for _, address := range addresses {
			one := metricsAt(t, address)
			all = append(all, one)
			for name, value := range one {
				sum[name] += value
			}
		}
		return sum, all
	}
	waitUntil := func(what string, holds func() bool) {
		t.Helper()
		for deadline := time.Now().Add(20 * time.Second); !holds(); time.Sleep(50 * time.Millisecond) {
			if time.Now().After(deadline) {
				sum, _ := sums()
				for name := range sum {
					if !strings.Contains(name, "cluster") {
						delete(sum, name)
					}
				}
				t.Fatalf("%s: %v", what, sum)
			}
		}
	}
	waitUntil("one leader, and the same changes everywhere", func() bool {
		sum, all := sums()
		for _, one := range all {
			if one[raft+"applied_index"] < 3 || one[raft+"applied_index"] != all[0][raft+"commit_index"] || one[raft+"append_index"] != one[raft+"commit_index"] ||
				one[raft+"term"] != all[0][raft+"term"] || one["neo4j_dbms_cluster_discovery_memberset_reachable"] != 3 {
				return false
			}
		}
		return sum[raft+"is_leader"] == 1 && sum["neo4j_database_system_cluster_raft_is_leader"] == 1 && sum[raft+"elections_triggered_total"] >= 1 &&
			sum[raft+"replication_success_total"] >= 3 && sum[raft+"replication_new_total"] == sum[raft+"replication_success_total"]+sum[raft+"replication_fail_total"]+sum[raft+"replication_maybe_total"]
	})
	servers[2].kill()
	addresses = addresses[:2]
	waitUntil("a server is missing", func() bool {
		sum, _ := sums()
		return sum["neo4j_dbms_cluster_discovery_memberset_unreachable"] == 2 && sum[raft+"is_leader"] == 1
	})
}

func TestCheckpointMetrics(t *testing.T) {
	address := freeAddress(t)
	server := startAlone(t, "server.metrics.prometheus.enabled=true", "server.metrics.prometheus.endpoint="+address)
	server.run("bolt", "neo4j", `CREATE ()`)
	server.run("bolt", "neo4j", `CALL db.checkpoint()`)
	server.run("bolt", "neo4j", `CALL db.checkpoint()`)
	got := metricsAt(t, address)
	if got["neo4j_database_neo4j_check_point_events_total"] != 2 || got["neo4j_database_neo4j_check_point_total_time_total"] <= 0 || got["neo4j_database_neo4j_check_point_duration"] <= 0 {
		t.Errorf("checkpoints: %v, %v ms, last %v ms", got["neo4j_database_neo4j_check_point_events_total"],
			got["neo4j_database_neo4j_check_point_total_time_total"], got["neo4j_database_neo4j_check_point_duration"])
	}
}

func TestIndexMetrics(t *testing.T) {
	address := freeAddress(t)
	settings := []string{"server.metrics.prometheus.enabled=true", "server.metrics.prometheus.endpoint=" + address, "server.metrics.filter=*index*"}
	server := startAlone(t, settings...)
	const prefix = "neo4j_database_neo4j_index_"
	check := func(name string, want float64) {
		t.Helper()
		got, known := metricsAt(t, address)[prefix+name+"_total"]
		if !known || got != want {
			t.Errorf("%s: %v, want %v (known: %t)", name, got, want, known)
		}
	}
	for _, query := range []string{
		`CREATE (:A {a: 1, t: 'one'})`, `CREATE INDEX ranged FOR (n:A) ON (n.a)`, `CREATE TEXT INDEX text FOR (n:A) ON (n.t)`,
		`CREATE CONSTRAINT one FOR (n:B) REQUIRE n.b IS UNIQUE`,
		`MATCH (n:A {a: 1}) RETURN count(n)`, `MATCH (n:A) WHERE n.t CONTAINS 'n' RETURN count(n)`, `MATCH (n:A) WHERE n.t CONTAINS 'o' RETURN count(n)`,
	} {
		server.run("bolt", "neo4j", query)
	}
	check("range_populated", 2)
	check("range_queried", 1)
	check("text_populated", 1)
	check("text_queried", 2)
	check("vector_queried", 0)
	server.run("bolt", "neo4j", `DROP INDEX text`)
	check("text_queried", 2) // a counter never falls
	check("text_populated", 1)
	server.kill()
	server.start()
	server.run("bolt", "neo4j", `RETURN 1`)
	check("range_populated", 0) // the indexes are not new
	check("range_queried", 0)
}
