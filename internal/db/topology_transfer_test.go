package db

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func TestTopologyVectorIndexTransferPreservesSearchFilterProperties(t *testing.T) {
	tests := []graph.VectorIndex{
		{Name: "documents", Label: "Document", Property: "embedding", FilterProperties: []string{"releaseYear", "rating"}, Dimensions: 3, Similarity: "euclidean"},
		{Name: "edges", EntityType: "RELATIONSHIP", RelationshipTypes: []string{"RELATED_TO"}, Property: "embedding", FilterProperties: []string{"confidence"}, Dimensions: 2},
	}
	for _, original := range tests {
		statement, transferred := transferVectorIndex(t, original)
		wantSimilarity := original.Similarity
		if wantSimilarity == "" {
			wantSimilarity = "cosine"
		}
		if transferred.Name != original.Name || transferred.Label != original.Label || transferred.Property != original.Property ||
			transferred.EntityType != original.EntityType || !reflect.DeepEqual(transferred.RelationshipTypes, original.RelationshipTypes) ||
			!reflect.DeepEqual(transferred.FilterProperties, original.FilterProperties) || transferred.Dimensions != original.Dimensions ||
			transferred.Similarity != wantSimilarity {
			t.Fatalf("vector index metadata changed during transfer: original=%+v transferred=%+v statement=%s", original, transferred, statement)
		}
	}
}

func TestPrimaryMoveTargetPrefersSpareThenPromotesHealthyReplica(t *testing.T) {
	catalog := topologyCatalog{
		Servers: []ManagedServer{
			{ID: "source", Name: "source", State: "Enabled", Local: true},
			{ID: "replica", Name: "replica", Address: "bolt://127.0.0.1:7687", State: "Enabled", Health: "available"},
			{ID: "unhealthy", Name: "unhealthy", Address: "bolt://127.0.0.1:7688", State: "Enabled", Health: "Unavailable"},
			{ID: "spare-a", Name: "spare-a", Address: "bolt://127.0.0.1:7689", State: "Enabled"},
			{ID: "spare-b", Name: "spare-b", Address: "bolt://127.0.0.1:7690", State: "Enabled"},
			{ID: "spare-c", Name: "spare-c", Address: "bolt://127.0.0.1:7691", State: "Enabled"},
		},
		Allocations: map[string]string{"analytics": "source", "other": "spare-a"},
		Replicas:    map[string][]string{"analytics": {"replica", "unhealthy"}},
	}

	target, ok := primaryMoveTarget(catalog, "analytics", map[string]bool{"source": true})
	if !ok || target.ID != "spare-b" {
		t.Fatalf("target with spare primary host = %q, ok=%v; want least-loaded spare-b", target.ID, ok)
	}
	target, ok = primaryMoveTarget(catalog, "analytics", map[string]bool{"source": true, "spare-a": true, "spare-b": true, "spare-c": true})
	if !ok || target.ID != "replica" {
		t.Fatalf("target without spare primary host = %q, ok=%v; want healthy replica", target.ID, ok)
	}
	if _, ok := primaryMoveTarget(catalog, "analytics", map[string]bool{"source": true, "spare-a": true, "spare-b": true, "spare-c": true, "replica": true}); ok {
		t.Fatal("unhealthy replica was eligible for promotion")
	}
}

func TestTopologyVectorIndexTransferPreservesMultipleTokens(t *testing.T) {
	statement, index := transferVectorIndex(t, graph.VectorIndex{
		Name: "media_vectors", Labels: []string{"Movie", "Actor"}, Label: "Movie",
		Property: "embedding", FilterProperties: []string{"title"},
	})
	want := "CYPHER 25 CREATE VECTOR INDEX media_vectors IF NOT EXISTS FOR (n:`Movie`|`Actor`) ON (n.`embedding`) WITH [n.`title`]"
	if statement != want {
		t.Fatalf("topology transfer vector DDL = %q, want %q", statement, want)
	}
	if !reflect.DeepEqual(index.Labels, []string{"Movie", "Actor"}) || !reflect.DeepEqual(index.FilterProperties, []string{"title"}) {
		t.Fatalf("round-trip multi-label vector schema = %#v", index)
	}
	_, index = transferVectorIndex(t, graph.VectorIndex{
		Name: "links", EntityType: "RELATIONSHIP", RelationshipTypes: []string{"LIKES", "KNOWS"}, Property: "embedding",
	})
	if !reflect.DeepEqual(index.RelationshipTypes, []string{"LIKES", "KNOWS"}) {
		t.Fatalf("round-trip relationship types = %#v", index)
	}
}

func TestTopologyVectorIndexTransferReplacesTheOldEuclideanName(t *testing.T) {
	_, index := transferVectorIndex(t, graph.VectorIndex{Name: "old", Labels: []string{"A"}, Label: "A", Property: "a", Similarity: "l2"})
	if !strings.EqualFold(index.Similarity, "euclidean") {
		t.Fatalf("similarity function = %q, want euclidean", index.Similarity)
	}
}

// transferVectorIndex creates the index from the command of a transfer.
func transferVectorIndex(t *testing.T, index graph.VectorIndex) (string, graph.VectorIndex) {
	t.Helper()
	statements, err := topologySchemaStatements(topologySchemaSnapshot{vector: []graph.VectorIndex{index}})
	if err != nil || len(statements) != 1 {
		t.Fatalf("render vector index %q for transfer: %q, %v", index.Name, statements, err)
	}
	d := openTestDB(t)
	defer d.Close()
	if _, err := d.Query(statements[0]); err != nil {
		t.Fatalf("%s: %v", statements[0], err)
	}
	return statements[0], d.vector[0]
}

func TestTopologyReplicaAPIsValidateRequestsAndEmptySyncIsNoop(t *testing.T) {
	manager, err := OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	if err := manager.Create("analytics"); err != nil {
		t.Fatal(err)
	}

	if err := manager.AddSecondaryReplica("analytics", ""); err == nil {
		t.Fatal("secondary replica accepted an empty server selector")
	}
	if err := manager.AddSecondaryReplica("missing", "worker"); err == nil {
		t.Fatal("secondary replica accepted an unknown database")
	}
	if err := manager.AddSecondaryReplicas("analytics", -1); err == nil {
		t.Fatal("negative secondary replica count was accepted")
	}
	if err := manager.SetDatabaseTopology("analytics", -1, 0); err == nil {
		t.Fatal("negative primary count was accepted")
	}
	if err := manager.SetDatabaseTopology("analytics", 1, -1); err == nil {
		t.Fatal("negative secondary count was accepted")
	}
	for _, options := range []map[string]any{
		{"primaries": int64(2)},
		{"secondaries": int64(-1)},
		{"propertyShardReplicas": int64(1)},
		{"primaries": "one"},
	} {
		if err := manager.PromoteReplicaDatabase("analytics", options); err == nil {
			t.Fatalf("unsupported promotion options were accepted: %#v", options)
		}
	}
	if err := manager.PromoteReplicaDatabase("analytics", map[string]any{}); err == nil {
		t.Fatal("promotion without a managed secondary succeeded")
	}
	if err := manager.SyncSecondaryReplicas("analytics"); err != nil {
		t.Fatalf("synchronizing a database with no configured replicas: %v", err)
	}
	if _, err := manager.Get("analytics"); err != nil {
		t.Fatalf("rejected topology requests changed database availability: %v", err)
	}
}

func TestPromoteReplicaDatabaseRejectsUnavailableCatalogPlacements(t *testing.T) {
	tests := []struct {
		name  string
		setup func(*testing.T, *Manager)
		db    string
		want  string
	}{
		{
			name: "missing database",
			db:   "missing",
			want: "does not exist",
		},
		{
			name: "composite database",
			setup: func(t *testing.T, manager *Manager) {
				if err := manager.CreateComposite("federated"); err != nil {
					t.Fatal(err)
				}
			},
			db:   "federated",
			want: "cannot be promoted",
		},
		{
			name: "invalid primary allocation",
			setup: func(t *testing.T, manager *Manager) {
				if err := manager.Create("analytics"); err != nil {
					t.Fatal(err)
				}
				manager.mu.Lock()
				manager.topology.Allocations["analytics"] = "missing-server"
				manager.topology.Replicas["analytics"] = []string{"replica-server"}
				manager.mu.Unlock()
			},
			db:   "analytics",
			want: "no valid primary allocation",
		},
		{
			name: "stale replica allocation",
			setup: func(t *testing.T, manager *Manager) {
				if err := manager.Create("analytics"); err != nil {
					t.Fatal(err)
				}
				manager.mu.Lock()
				manager.topology.Replicas["analytics"] = []string{"missing-server"}
				manager.mu.Unlock()
			},
			db:   "analytics",
			want: "no healthy secondary",
		},
		{
			name: "unhealthy replica",
			setup: func(t *testing.T, manager *Manager) {
				seedPromotionReplica(t, manager, "analytics", map[string]any{"allowedDatabases": []any{"analytics"}}, "Unavailable")
			},
			db:   "analytics",
			want: "no healthy secondary",
		},
		{
			name: "replica disallows database",
			setup: func(t *testing.T, manager *Manager) {
				seedPromotionReplica(t, manager, "analytics", map[string]any{"allowedDatabases": []any{"other"}}, "Available")
			},
			db:   "analytics",
			want: "no healthy secondary",
		},
		{
			name: "unrecovered earlier move",
			setup: func(t *testing.T, manager *Manager) {
				seedPromotionReplica(t, manager, "analytics", map[string]any{"allowedDatabases": []any{"analytics"}}, "Available")
				journal := filepath.Join(manager.root, topologyMoveFile)
				if err := os.WriteFile(journal, []byte(`{"database":"analytics"}`), 0o600); err != nil {
					t.Fatal(err)
				}
			},
			db:   "analytics",
			want: "requires recovery",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			manager, err := OpenManager(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			defer manager.Close()
			if tc.setup != nil {
				tc.setup(t, manager)
			}
			err = manager.PromoteReplicaDatabase(tc.db, map[string]any{})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("promotion error = %v, want substring %q", err, tc.want)
			}
		})
	}
}

func TestTopologyCountOptionAcceptsSupportedIntegerRepresentations(t *testing.T) {
	tests := []struct {
		name     string
		value    any
		want     int
		wantFail bool
	}{
		{name: "int", value: int(2), want: 2},
		{name: "int32", value: int32(3), want: 3},
		{name: "int64", value: int64(4), want: 4},
		{name: "json number", value: json.Number("5"), want: 5},
		{name: "fraction", value: json.Number("1.5"), wantFail: true},
		{name: "string", value: "2", wantFail: true},
		{name: "negative", value: int64(-1), wantFail: true},
		{name: "overflow", value: json.Number("9223372036854775808"), wantFail: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := topologyCountOption(map[string]any{"secondaries": tc.value}, "secondaries", 0)
			if tc.wantFail {
				if err == nil {
					t.Fatalf("topologyCountOption accepted %T(%v)", tc.value, tc.value)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("topologyCountOption = %d, %v; want %d", got, err, tc.want)
			}
		})
	}
	if got, err := topologyCountOption(nil, "primaries", 1); err != nil || got != 1 {
		t.Fatalf("omitted topology option = %d, %v; want fallback 1", got, err)
	}
}

func seedPromotionReplica(t *testing.T, manager *Manager, database string, options map[string]any, health string) {
	t.Helper()
	if err := manager.Create(database); err != nil {
		t.Fatal(err)
	}
	serverID, err := manager.CreateServerWithOptions("secondary", map[string]any{"address": "127.0.0.1:1"})
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.EnableServer(serverID, options); err != nil {
		t.Fatal(err)
	}
	manager.mu.Lock()
	index := findManagedServer(manager.topology, serverID)
	manager.topology.Servers[index].Health = health
	manager.topology.Replicas[database] = []string{serverID}
	manager.mu.Unlock()
}

func TestManagedServerCatalogProjectionsAndCreateOptions(t *testing.T) {
	manager, err := OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	if err := manager.Create("analytics"); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.CreateServerWithOptions("missing-address", map[string]any{"tags": []any{"zone-a"}}); err == nil {
		t.Fatal("CREATE SERVER OPTIONS accepted a missing address")
	}
	if _, err := manager.CreateServerWithOptions("conflicting", map[string]any{
		"address": "worker:7687", "allowedDatabases": []any{"analytics"}, "deniedDatabases": []any{"system"},
	}); err == nil {
		t.Fatal("CREATE SERVER OPTIONS accepted mutually exclusive placement rules")
	}
	id, err := manager.CreateServerWithOptions("worker", map[string]any{
		"address": "worker:7687", "modeConstraint": "SECONDARY", "tags": []any{"zone-a"},
		"allowedDatabases": []any{"analytics"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.AddAnySecondaryReplica("analytics"); err == nil {
		t.Fatal("secondary replica was added when no eligible server hosts the database")
	}
	defaults := manager.ShowServersDefault()
	wantDefaultColumns := []string{"name", "address", "state", "health", "hosting"}
	if !reflect.DeepEqual(defaults.Columns, wantDefaultColumns) || defaults.RowCount() != 2 {
		t.Fatalf("SHOW SERVERS default projection = %#v, want columns %v and two rows", defaults, wantDefaultColumns)
	}
	details := manager.ShowServersWithDetails()
	wantDetailColumns := []string{"serverId", "name", "address", "httpAddress", "httpsAddress", "state", "health", "hosting", "requestedHosting", "tags", "allowedDatabases", "deniedDatabases", "modeConstraint", "version"}
	if !reflect.DeepEqual(details.Columns, wantDetailColumns) || details.RowCount() != 2 {
		t.Fatalf("SHOW SERVERS YIELD * projection = %#v, want columns %v and two rows", details, wantDetailColumns)
	}
	for _, row := range details.Rows {
		if row[0] != id {
			continue
		}
		if row[2] != "worker:7687" || row[5] != "Free" || row[9].([]any)[0] != "zone-a" || row[12] != "SECONDARY" {
			t.Fatalf("worker server details = %#v", row)
		}
		if !reflect.DeepEqual(row[7], row[8]) {
			t.Fatalf("requestedHosting differs from logical hosting: hosting=%#v requested=%#v", row[7], row[8])
		}
		return
	}
	t.Fatalf("SHOW SERVERS YIELD * omitted created server %q: %#v", id, details.Rows)
}

func TestManagedServerDriverOptionsPersistAndRoute(t *testing.T) {
	root := t.TempDir()
	manager, err := OpenManager(root)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	if err := manager.Create("analytics"); err != nil {
		t.Fatal(err)
	}
	workerID, err := manager.CreateServerWithOptions("worker", map[string]any{
		"address": "bolt+s://worker.example:7687",
		"driver": map[string]any{
			"connection_timeout":       cypher.DurationValue{Seconds: 3},
			"connection_pool_max_size": int64(16),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	manager.mu.Lock()
	placement := cloneTopology(manager.topology)
	placement.Allocations["analytics"] = workerID
	if err := manager.saveTopologyLocked(placement); err != nil {
		manager.mu.Unlock()
		t.Fatal(err)
	}
	manager.mu.Unlock()
	if err := manager.EnableServer(workerID, nil); err != nil {
		t.Fatal(err)
	}

	alias, found, err := manager.getRemoteAlias("analytics")
	if err != nil || !found {
		t.Fatalf("managed server routing alias = %#v, found=%v, err=%v", alias, found, err)
	}
	if alias.Driver["connection_timeout"] != int64(3*time.Second) || alias.Driver["connection_pool_max_size"] != int64(16) {
		t.Fatalf("managed server driver options were not normalized and routed: %#v", alias.Driver)
	}

	if err := manager.Close(); err != nil {
		t.Fatal(err)
	}
	manager, err = OpenManager(root)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	alias, found, err = manager.getRemoteAlias("analytics")
	if err != nil || !found || alias.Driver["connection_timeout"] != int64(3*time.Second) || alias.Driver["connection_pool_max_size"] != int64(16) {
		t.Fatalf("persisted managed server driver options = %#v, found=%v, err=%v", alias.Driver, found, err)
	}
	if err := manager.AlterServer(workerID, map[string]any{"address": "bolt+s://worker.example:7687"}); err != nil {
		t.Fatal(err)
	}
	alias, _, err = manager.getRemoteAlias("analytics")
	if err != nil || len(alias.Driver) != 0 {
		t.Fatalf("ALTER SERVER did not replace omitted driver options: %#v err=%v", alias.Driver, err)
	}
}

func TestApplyServerOptionsRejectsInvalidValuesAtomically(t *testing.T) {
	cases := []struct {
		name    string
		options map[string]any
	}{
		{"mode type", map[string]any{"modeConstraint": 1}},
		{"mode value", map[string]any{"modeConstraint": "leader"}},
		{"tags type", map[string]any{"tags": "zone-a"}},
		{"tag element type", map[string]any{"tags": []any{"zone-a", 1}}},
		{"tag comma", map[string]any{"tags": []any{"zone,a"}}},
		{"tag duplicate", map[string]any{"tags": []any{"zone-a", "zone-a"}}},
		{"allowed pattern", map[string]any{"allowedDatabases": []any{"bad/name"}}},
		{"denied pattern", map[string]any{"deniedDatabases": []any{""}}},
		{"address type", map[string]any{"address": 123}},
		{"username type", map[string]any{"username": 123}},
		{"password type", map[string]any{"password": 123}},
		{"unknown option", map[string]any{"priority": 1}},
		{"allowed denied conflict", map[string]any{"allowedDatabases": []any{"*"}, "deniedDatabases": []any{"system"}}},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			server := ManagedServer{ModeConstraint: "NONE", Options: map[string]any{"preserve": true}}
			if err := applyServerOptions(&server, test.options); err == nil {
				t.Fatalf("invalid server options were accepted: %#v", test.options)
			}
		})
	}

	server := ManagedServer{}
	if err := applyServerOptions(&server, map[string]any{
		"modeConstraint": "secondary", "tags": []any{"zone-b", "zone-a"},
		"allowedDatabases": []any{"analytics-*", "system"}, "username": "admin", "password": "secret",
	}); err != nil {
		t.Fatalf("valid options rejected: %v", err)
	}
	if server.ModeConstraint != "SECONDARY" || !reflect.DeepEqual(server.Tags, []string{"zone-a", "zone-b"}) ||
		!reflect.DeepEqual(server.AllowedDatabases, []string{"analytics-*", "system"}) || string(server.Password) != "secret" {
		t.Fatalf("valid options not normalized/applied: %+v", server)
	}
	if _, ok := server.Options["password"]; ok {
		t.Fatal("plaintext password leaked into the display options")
	}
}
