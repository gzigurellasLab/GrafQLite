package db

import (
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/gzigurella/GrafQLite/internal/cypher"
)

func TestUniqueConstraintEnforcedAndPersisted(t *testing.T) {
	path := t.TempDir()
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE CONSTRAINT person_email FOR (p:Person) REQUIRE p.email IS UNIQUE`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE CONSTRAINT person_email FOR (p:Person) REQUIRE p.email IS UNIQUE`); err == nil {
		t.Fatal("duplicate constraint should fail without IF NOT EXISTS")
	}
	if _, err := d.Query(`CREATE CONSTRAINT person_email IF NOT EXISTS FOR (p:Person) REQUIRE p.email IS UNIQUE`); err != nil {
		t.Fatal(err)
	}
	shown, err := d.Query(`SHOW CONSTRAINTS`)
	if err != nil || shown.RowCount() != 1 || shown.Columns[1] != "name" {
		t.Fatalf("SHOW CONSTRAINTS mismatch: result=%+v err=%v", shown, err)
	}
	if _, err := d.Query(`CREATE (:Person {email: "a@example.com"})`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE (:Person {email: "a@example.com"})`); err == nil || !strings.Contains(err.Error(), "unique constraint") {
		t.Fatalf("duplicate should fail with constraint error, got %v", err)
	}
	if got := d.Stats().Nodes; got != 1 {
		t.Fatalf("failed write must be atomic, got %d nodes", got)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}

	d, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := d.Query(`CREATE (:Person {email: "a@example.com"})`); err == nil {
		t.Fatal("constraint should survive restart")
	}
	if _, err := d.Query(`DROP CONSTRAINT person_email`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`DROP CONSTRAINT person_email IF EXISTS`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE (:Person {email: "a@example.com"})`); err != nil {
		t.Fatalf("drop should remove enforcement: %v", err)
	}
}

func TestUniqueConstraintRejectsDuplicateWorkingTransaction(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	if _, err := d.Query(`CREATE CONSTRAINT person_email FOR (p:Person) REQUIRE p.email IS UNIQUE`); err != nil {
		t.Fatal(err)
	}
	txn := d.BeginWorking()
	q, err := cypher.Parse(`CREATE (:Person {email: "x"})`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cypher.ExecParams(txn.Work, q, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := cypher.ExecParams(txn.Work, q, nil); err != nil {
		t.Fatal(err)
	}
	if err := d.CommitWorking(txn); err == nil {
		t.Fatal("duplicate transaction should fail at commit")
	}
	if got := d.Stats().Nodes; got != 0 {
		t.Fatalf("failed transaction must not publish writes, got %d nodes", got)
	}
}

func TestCompositeAndRelationshipUniquenessConstraints(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	if _, err := d.Query(`CREATE CONSTRAINT person_pair FOR (p:Person) REQUIRE (p.first, p.last) IS UNIQUE`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE CONSTRAINT knows_pair FOR ()-[r:KNOWS]-() REQUIRE (r.source, r.target) IS UNIQUE`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE (:Person {first: "Ada", last: "Lovelace"}), (:Person {first: "Ada"})`); err != nil {
		t.Fatalf("missing composite uniqueness values should be allowed: %v", err)
	}
	if _, err := d.Query(`CREATE (:Person {first: "Ada", last: "Lovelace"})`); err == nil || !strings.Contains(err.Error(), "unique constraint") {
		t.Fatalf("duplicate composite uniqueness should fail, got %v", err)
	}
	if _, err := d.Query(`CREATE (a:Person {first: "Grace", last: "Hopper"})-[:KNOWS {source: "a", target: "b"}]->(b:Person {first: "Alan", last: "Turing"})`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`MATCH (a:Person {first: "Grace"}), (b:Person {first: "Alan"}) CREATE (a)-[:KNOWS {source: "a", target: "b"}]->(b)`); err == nil || !strings.Contains(err.Error(), "unique constraint") {
		t.Fatalf("duplicate relationship uniqueness should fail, got %v", err)
	}
	shown, err := d.Query(`SHOW CONSTRAINTS`)
	if err != nil || shown.RowCount() != 2 {
		t.Fatalf("SHOW CONSTRAINTS mismatch: result=%+v err=%v", shown, err)
	}
	seenRelationship := false
	for _, row := range shown.Rows {
		if row[1] == "knows_pair" {
			seenRelationship = row[3] == "RELATIONSHIP" && row[2] == "RELATIONSHIP_UNIQUENESS"
		}
	}
	if !seenRelationship {
		t.Fatalf("relationship uniqueness metadata missing: %+v", shown.Rows)
	}
	ranges, err := d.Query(`SHOW RANGE INDEXES`)
	if err != nil || ranges.RowCount() != 2 {
		t.Fatalf("constraint-owned range indexes missing: result=%+v err=%v", ranges, err)
	}
}

func TestPropertyExistenceConstraintIsAtomicAndPersistent(t *testing.T) {
	path := t.TempDir()
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE CONSTRAINT person_name FOR (p:Person) REQUIRE p.name IS NOT NULL`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE (:Person)`); err == nil || !strings.Contains(err.Error(), "is required") {
		t.Fatalf("missing required property should fail, got %v", err)
	}
	if got := d.Stats().Nodes; got != 0 {
		t.Fatalf("failed existence write must be atomic, got %d nodes", got)
	}
	if _, err := d.Query(`CREATE (:Person {name: "Ada"})`); err != nil {
		t.Fatal(err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	d, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := d.Query(`MATCH (p:Person {name: "Ada"}) SET p.name = null`); err == nil {
		t.Fatal("existence constraint should survive restart and reject SET null")
	}
}

func TestRelationshipPropertyExistenceConstraintIsAtomicAndPersistent(t *testing.T) {
	path := t.TempDir()
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE CONSTRAINT knows_since FOR ()-[r:KNOWS]-() REQUIRE r.since IS NOT NULL`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE (:Person {name: "Ada"})-[:KNOWS]->(:Person {name: "Grace"})`); err == nil || !strings.Contains(err.Error(), "is required") {
		t.Fatalf("missing relationship property should fail, got %v", err)
	}
	if got := d.Stats().Relationships; got != 0 {
		t.Fatalf("failed relationship write must be atomic, got %d relationships", got)
	}
	if _, err := d.Query(`CREATE (:Person {name: "Ada"})-[:KNOWS {since: 1843}]->(:Person {name: "Grace"})`); err != nil {
		t.Fatal(err)
	}
	shown, err := d.Query(`SHOW CONSTRAINTS`)
	if err != nil || shown.RowCount() != 1 || shown.Rows[0][2] != "RELATIONSHIP_PROPERTY_EXISTENCE" || shown.Rows[0][3] != "RELATIONSHIP" {
		t.Fatalf("relationship existence metadata mismatch: result=%+v err=%v", shown, err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	d, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := d.Query(`MATCH (a:Person {name: "Ada"}), (g:Person {name: "Grace"}) CREATE (a)-[:KNOWS]->(g)`); err == nil {
		t.Fatal("relationship existence constraint should survive restart")
	}
}

func TestPropertyTypeConstraintIsEnforced(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	if _, err := d.Query(`CREATE CONSTRAINT person_age FOR (p:Person) REQUIRE p.age IS :: INTEGER`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE (:Person {age: "not-an-integer"})`); err == nil || !strings.Contains(err.Error(), "must be INTEGER") {
		t.Fatalf("wrong property type should fail, got %v", err)
	}
	if _, err := d.Query(`CREATE (:Person {age: 42})`); err != nil {
		t.Fatal(err)
	}
	shown, err := d.Query(`SHOW CONSTRAINTS`)
	if err != nil || shown.Rows[0][7] != "INTEGER" {
		t.Fatalf("SHOW CONSTRAINTS should report property type: %+v err=%v", shown, err)
	}
}

func TestConcurrentUniqueConstraintWritesHaveSingleWinner(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	if _, err := d.Query(`CREATE CONSTRAINT account_email FOR (a:Account) REQUIRE a.email IS UNIQUE`); err != nil {
		t.Fatal(err)
	}
	const workers = 12
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := d.Query(`CREATE (:Account {email: "same@example.com"})`)
			if err != nil {
				errs <- err
			}
		}()
	}
	wg.Wait()
	close(errs)
	failed := 0
	for err := range errs {
		if !strings.Contains(err.Error(), "unique constraint") {
			t.Errorf("unexpected concurrent error: %v", err)
		}
		failed++
	}
	if failed != workers-1 || d.Stats().Nodes != 1 {
		t.Fatalf("concurrent unique writes: failed=%d nodes=%d, want %d and 1", failed, d.Stats().Nodes, workers-1)
	}
}

func TestNodeKeyConstraintIsCompositeAndAtomic(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	if _, err := d.Query(`CREATE CONSTRAINT person_key FOR (p:Person) REQUIRE (p.first, p.middle, p.last) IS NODE KEY`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE (:Person {first: "Ada", middle: "Byron", last: "Lovelace"}), (:Person {first: "Ada", middle: "Byron", last: "Lovelace"})`); err == nil || !strings.Contains(err.Error(), "node key constraint") {
		t.Fatalf("duplicate composite key should fail, got %v", err)
	}
	if got := d.Stats().Nodes; got != 0 {
		t.Fatalf("failed node-key write must be atomic, got %d nodes", got)
	}
	if _, err := d.Query(`CREATE (:Person {first: "Ada", middle: "Byron"})`); err == nil {
		t.Fatal("partial node key should fail")
	}
}

func TestTemporalAndSpatialPropertyTypes(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	if _, err := d.Query(`CREATE CONSTRAINT event_when FOR (e:Event) REQUIRE e.when IS :: DATE`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE (:Event {when: "2024-01-01"})`); err == nil {
		t.Fatal("date constraint should reject a string")
	}
	if _, err := d.Query(`CREATE (:Event {when: date("2024-01-01")})`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE CONSTRAINT place FOR (p:Place) REQUIRE p.location IS :: POINT`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE (:Place {location: point({x: 1.0, y: 2.0})})`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE CONSTRAINT meeting_at FOR (m:Meeting) REQUIRE m.at IS :: ZONED DATETIME`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE (:Meeting {at: datetime("2024-01-01T12:00:00+02:00")})`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE CONSTRAINT alarm_at FOR (a:Alarm) REQUIRE a.at IS :: ZONED TIME`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE (:Alarm {at: time("23:59:59.999999999-02:00")})`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE CONSTRAINT local_alarm_at FOR (a:LocalAlarm) REQUIRE a.at IS :: LOCAL TIME`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE (:LocalAlarm {at: localtime("23:59:59.999999999")})`); err != nil {
		t.Fatal(err)
	}
}

func TestPropertyIndexDDLIsPersisted(t *testing.T) {
	path := t.TempDir()
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE INDEX person_name FOR (p:Person) ON (p.name)`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE INDEX person_name IF NOT EXISTS FOR (p:Person) ON (p.name)`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE INDEX rel_email FOR ()-[r:KNOWS]-() ON (r.email)`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE INDEX rel_email IF NOT EXISTS FOR ()-[r:KNOWS]-() ON (r.email)`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE RANGE INDEX person_age FOR (p:Person) ON (p.age)`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE RANGE INDEX person_age IF NOT EXISTS FOR (p:Person) ON (p.age)`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE TEXT INDEX person_text FOR (p:Person) ON (p.name)`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE INDEX rel_multi FOR ()-[r:KNOWS|LIKES]-() ON (r.email)`); err == nil {
		t.Fatal("multi-type range index should match Neo4j's unsupported syntax")
	}
	shown, err := d.Query(`SHOW INDEXES`)
	if err != nil || shown.RowCount() != 6 || shown.Columns[1] != "name" {
		t.Fatalf("SHOW INDEXES mismatch: result=%+v err=%v", shown, err)
	}
	if shown.Rows[1][5] != "RELATIONSHIP" || !reflect.DeepEqual(shown.Rows[1][6], []any{"KNOWS"}) {
		t.Fatalf("relationship index metadata = %v, want RELATIONSHIP/KNOWS", shown.Rows[1])
	}
	ranges, err := d.Query(`SHOW RANGE INDEXES`)
	if err != nil || ranges.RowCount() != 3 {
		t.Fatalf("SHOW RANGE INDEXES mismatch: result=%+v err=%v", ranges, err)
	}
	texts, err := d.Query(`SHOW TEXT INDEXES`)
	if err != nil || texts.RowCount() != 1 || texts.Rows[0][4] != "TEXT" {
		t.Fatalf("SHOW TEXT INDEXES mismatch: result=%+v err=%v", texts, err)
	}
	lookups, err := d.Query(`SHOW LOOKUP INDEXES`)
	if err != nil || lookups.RowCount() != 2 || lookups.Rows[0][4] != "LOOKUP" || lookups.Rows[1][5] != "RELATIONSHIP" {
		t.Fatalf("SHOW LOOKUP INDEXES mismatch: result=%+v err=%v", lookups, err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	d, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := d.Query(`DROP INDEX person_name`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`DROP INDEX person_name IF EXISTS`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`DROP INDEX rel_email`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`DROP INDEX person_text`); err != nil {
		t.Fatal(err)
	}
}

func TestShowDatabasesReportsSingleOnlineDatabase(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	res, err := d.Query(`SHOW DATABASES`)
	if err != nil || res.RowCount() != 1 || res.Rows[0][0] != "gql" || res.Rows[0][8] != "online" {
		t.Fatalf("SHOW DATABASES mismatch: result=%+v err=%v", res, err)
	}
	filtered, err := d.Query("SHOW DATABASES YIELD name WHERE name = 'gql' RETURN name ORDER BY name")
	if err != nil || filtered.RowCount() != 1 || filtered.Columns[0] != "name" || filtered.Rows[0][0] != "gql" {
		t.Fatalf("SHOW DATABASES projection mismatch: result=%+v err=%v", filtered, err)
	}
}

func TestShowTransactionsExposesNeo4jShapedCatalog(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	res, err := d.Query(`SHOW TRANSACTIONS`)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"database", "transactionId", "currentQueryId", "connectionId", "clientAddress", "username", "currentQuery", "startTime", "status", "elapsedTime"}
	if !reflect.DeepEqual(res.Columns, want) || res.RowCount() != 0 {
		t.Fatalf("SHOW TRANSACTIONS = columns=%v rows=%v, want empty catalog with Neo4j columns", res.Columns, res.Rows)
	}
	filtered, err := d.Query(`SHOW TRANSACTIONS YIELD database, status RETURN database, status ORDER BY database`)
	if err != nil || !reflect.DeepEqual(filtered.Columns, []string{"database", "status"}) || filtered.RowCount() != 0 {
		t.Fatalf("SHOW TRANSACTIONS projection = %#v err=%v", filtered, err)
	}
}

func TestShowTransactionsFiltersByTransactionID(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	params := cypher.Params{
		"__gql.connections": []map[string]any{
			{
				"database":     "gql",
				"connectionId": "bolt-peer",
				"connectTime":  "2026-01-01T00:00:00Z",
			},
			{
				"database":     "gql",
				"connectionId": "bolt-other",
				"connectTime":  "2026-01-01T00:00:00Z",
			},
		},
		"__gql.transactionIDs": []string{"gql-transaction-bolt-peer"},
	}
	res := d.showTransactions(params)
	if res.RowCount() != 1 || res.Rows[0][1] != "gql-transaction-bolt-peer" {
		t.Fatalf("filtered SHOW TRANSACTIONS = %#v", res)
	}
}

func TestStatsGraphCountsExposeSchemaCatalog(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	if _, err := d.Query("CREATE INDEX stats_name FOR (n:Stats) ON (n.name)"); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query("CREATE CONSTRAINT stats_email FOR (n:Stats) REQUIRE n.email IS UNIQUE"); err != nil {
		t.Fatal(err)
	}
	res, err := d.Query("CALL db.stats.retrieve('GRAPH COUNTS') YIELD data RETURN data")
	if err != nil || res.RowCount() != 1 {
		t.Fatalf("graph stats result=%#v err=%v", res, err)
	}
	data := res.Rows[0][0].(map[string]any)
	indexes := data["indexes"].([]any)
	constraints := data["constraints"].([]any)
	if len(indexes) < 3 { // two token lookups plus the explicit range indexes
		t.Fatalf("graph stats indexes=%#v", indexes)
	}
	for _, raw := range indexes {
		index := raw.(map[string]any)
		if index["indexType"] == "LOOKUP" {
			if _, ok := index["properties"].([]any); !ok {
				t.Fatalf("lookup index properties should be an empty list: %#v", index)
			}
			if index["labels"] == nil && index["relationshipTypes"] == nil {
				t.Fatalf("lookup index schema names missing: %#v", index)
			}
		}
	}
	if len(constraints) != 1 {
		t.Fatalf("graph stats constraints=%#v", constraints)
	}
	constraint := constraints[0].(map[string]any)
	if constraint["label"] != "Stats" || constraint["properties"].([]string)[0] != "email" {
		t.Fatalf("graph stats constraint=%#v", constraint)
	}
}

func TestDatabaseInfoIsPersistent(t *testing.T) {
	path := t.TempDir()
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	first, err := d.Query("CALL db.info()")
	if err != nil || first.RowCount() != 1 {
		t.Fatalf("db.info initial result=%+v err=%v", first, err)
	}
	id, date := first.Rows[0][0], first.Rows[0][2]
	if id == "" || date == "" {
		t.Fatalf("db.info missing metadata: %+v", first.Rows[0])
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	d, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	second, err := d.Query("CALL db.info()")
	if err != nil || second.Rows[0][0] != id || second.Rows[0][2] != date {
		t.Fatalf("db.info did not persist: first=%+v second=%+v err=%v", first.Rows[0], second.Rows, err)
	}
}

func TestShowProceduresUsesLiveRegistry(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	res, err := d.Query(`SHOW PROCEDURES`)
	if err != nil || res.RowCount() == 0 {
		t.Fatalf("SHOW PROCEDURES should list built-ins: result=%+v err=%v", res, err)
	}
	found := false
	for _, row := range res.Rows {
		if row[0] == "db.labels" {
			if row[1] != "db.labels() :: (label :: STRING)" || row[2] != "List all labels attached to nodes within a database according to the user's access rights. The procedure returns empty results if the user is not authorized to view those labels." || row[3] != "READ" {
				t.Fatalf("db.labels signature mismatch: %v", row)
			}
			if row[4] != true || row[5] != false || row[6] != false {
				t.Fatalf("db.labels administrative metadata mismatch: %v", row)
			}
			if options, ok := row[7].(map[string]any); !ok || options["deprecated"] != false {
				t.Fatalf("db.labels options mismatch: %v", row)
			}
			found = true
			break
		}
	}
	if !found {
		t.Fatal("SHOW PROCEDURES missing db.labels")
	}
	filtered, err := d.Query("SHOW PROCEDURES YIELD name WHERE name IN ['db.ping', 'db.labels'] RETURN name ORDER BY name")
	if err != nil || filtered.RowCount() != 2 || filtered.Rows[0][0] != "db.labels" || filtered.Rows[1][0] != "db.ping" {
		t.Fatalf("SHOW PROCEDURES projection mismatch: result=%+v err=%v", filtered, err)
	}
	aliased, err := d.Query("SHOW PROCEDURES YIELD name AS procedureName WHERE name = 'db.ping' RETURN procedureName")
	if err != nil || aliased.RowCount() != 1 || aliased.Rows[0][0] != "db.ping" {
		t.Fatalf("SHOW PROCEDURES alias mismatch: result=%+v err=%v", aliased, err)
	}
	withoutReturn, err := d.Query("SHOW PROCEDURES YIELD name WHERE name = 'db.ping'")
	if err != nil || withoutReturn.RowCount() != 1 || withoutReturn.Columns[0] != "name" || withoutReturn.Rows[0][0] != "db.ping" {
		t.Fatalf("SHOW PROCEDURES YIELD-only mismatch: result=%+v err=%v", withoutReturn, err)
	}
	if _, err := d.Query("CREATE CONSTRAINT person_email FOR (p:Person) REQUIRE p.email IS UNIQUE"); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query("CREATE INDEX person_name FOR (p:Person) ON (p.name)"); err != nil {
		t.Fatal(err)
	}
	indexes, err := d.Query("SHOW INDEXES YIELD name WHERE name = 'person_name' RETURN name")
	if err != nil || indexes.RowCount() != 1 || indexes.Rows[0][0] != "person_name" {
		t.Fatalf("SHOW INDEXES projection mismatch: result=%+v err=%v", indexes, err)
	}
	constraints, err := d.Query("SHOW CONSTRAINTS YIELD name WHERE name = 'person_email' RETURN name")
	if err != nil || constraints.RowCount() != 1 || constraints.Rows[0][0] != "person_email" {
		t.Fatalf("SHOW CONSTRAINTS projection mismatch: result=%+v err=%v", constraints, err)
	}
}

func TestFulltextAndVectorIndexDDLBindProcedures(t *testing.T) {
	path := t.TempDir()
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE FULLTEXT INDEX docs FOR (n:Doc) ON EACH [n.title, n.body]`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE FULLTEXT INDEX docs IF NOT EXISTS FOR (n:Doc) ON EACH [n.title, n.body]`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE FULLTEXT INDEX all_docs FOR (n:Doc|Article) ON EACH [n.title]`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query("CREATE FULLTEXT INDEX whitespace_docs FOR (n:Doc) ON EACH [n.title] OPTIONS {indexConfig: {'fulltext.analyzer': 'whitespace'}}"); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query("CREATE FULLTEXT INDEX english_docs FOR (n:Doc) ON EACH [n.title] OPTIONS {indexConfig: {'fulltext.analyzer': 'english'}}"); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE FULLTEXT INDEX rel_docs FOR ()-[r:KNOWS|LIKES]-() ON EACH [r.note]`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query("CREATE FULLTEXT INDEX eventual_docs FOR (n:Doc) ON EACH [n.body] OPTIONS {indexConfig: {'fulltext.eventually_consistent': true}}"); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query("CREATE VECTOR INDEX embeddings FOR (n:Doc) ON (n.embedding) OPTIONS {indexConfig: {'vector.dimensions': 2, 'vector.similarity_function': 'euclidean', 'vector.quantization.enabled': true, 'vector.hnsw.m': 16, 'vector.hnsw.ef_construction': 200}}"); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query("CREATE VECTOR INDEX embeddings IF NOT EXISTS FOR (n:Doc) ON (n.embedding) OPTIONS {indexConfig: {'vector.dimensions': 2, 'vector.similarity_function': 'euclidean', 'vector.quantization.enabled': true, 'vector.hnsw.m': 16, 'vector.hnsw.ef_construction': 200}}"); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query("CREATE VECTOR INDEX rel_embeddings FOR ()-[r:KNOWS]-() ON (r.embedding) OPTIONS {indexConfig: {'vector.dimensions': 2, 'vector.similarity_function': 'cosine'}}"); err != nil {
		t.Fatal(err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	d, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	indexes, err := d.Query(`SHOW INDEXES`)
	if err != nil {
		t.Fatal(err)
	}
	var vectorOptions map[string]any
	for _, row := range indexes.Rows {
		if row[1] == "embeddings" {
			vectorOptions = row[10].(map[string]any)["indexConfig"].(map[string]any)
		}
	}
	if vectorOptions["vector.quantization.enabled"] != true || vectorOptions["vector.hnsw.m"] != int64(16) || vectorOptions["vector.hnsw.ef_construction"] != int64(200) {
		t.Fatalf("vector options were not persisted: %v", vectorOptions)
	}
	fulltextOnly, err := d.Query(`SHOW FULLTEXT INDEXES`)
	if err != nil || fulltextOnly.RowCount() != 6 {
		t.Fatalf("SHOW FULLTEXT INDEXES mismatch: rows=%d err=%v", fulltextOnly.RowCount(), err)
	}
	vectorOnly, err := d.Query(`SHOW VECTOR INDEXES`)
	if err != nil || vectorOnly.RowCount() != 2 {
		t.Fatalf("SHOW VECTOR INDEXES mismatch: rows=%d err=%v", vectorOnly.RowCount(), err)
	}
	var eventualOptions map[string]any
	for _, row := range indexes.Rows {
		if row[1] == "eventual_docs" {
			eventualOptions = row[10].(map[string]any)["indexConfig"].(map[string]any)
		}
	}
	if eventualOptions["fulltext.eventually_consistent"] != true {
		t.Fatalf("full-text eventual consistency option was not persisted: %v", eventualOptions)
	}
	var relationshipVectorRow []any
	for _, row := range indexes.Rows {
		if row[1] == "rel_embeddings" {
			relationshipVectorRow = row
		}
	}
	if len(relationshipVectorRow) == 0 || relationshipVectorRow[5] != "RELATIONSHIP" || fmt.Sprint(relationshipVectorRow[6]) != "[KNOWS]" {
		t.Fatalf("relationship vector index metadata mismatch: %v", relationshipVectorRow)
	}
	if _, err := d.Query(`CREATE (:Doc {title: "Graph search", body: "fast", embedding: [1.0, 0.0]})`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE (:Article {title: "Graph article"})`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE (:Doc)-[:KNOWS {note: "Graph edge", embedding: [1.0, 0.0]}]->(:Doc)`); err != nil {
		t.Fatal(err)
	}
	text, err := d.Query(`CALL db.index.fulltext.queryNodes("docs", "graph") YIELD node RETURN node.title AS title`)
	if err != nil || text.RowCount() != 1 || text.Rows[0][0] != "Graph search" {
		t.Fatalf("fulltext binding mismatch: result=%+v err=%v", text, err)
	}
	multi, err := d.Query(`CALL db.index.fulltext.queryNodes("all_docs", "article") YIELD node RETURN node.title AS title`)
	if err != nil || multi.RowCount() != 1 || multi.Rows[0][0] != "Graph article" {
		t.Fatalf("multi-label fulltext binding mismatch: result=%+v err=%v", multi, err)
	}
	rels, err := d.Query(`CALL db.index.fulltext.queryRelationships("rel_docs", "graph") YIELD relationship RETURN relationship.note AS note`)
	if err != nil || rels.RowCount() != 1 || rels.Rows[0][0] != "Graph edge" {
		t.Fatalf("relationship fulltext binding mismatch: result=%+v err=%v", rels, err)
	}
	analyzers, err := d.Query(`CALL db.index.fulltext.listAvailableAnalyzers() YIELD analyzer RETURN analyzer`)
	if err != nil || analyzers.RowCount() != 45 {
		t.Fatalf("fulltext analyzer catalog mismatch: rows=%d err=%v", analyzers.RowCount(), err)
	}
	if _, err := d.Query("CREATE FULLTEXT INDEX bad_docs FOR (n:Doc) ON EACH [n.title] OPTIONS {indexConfig: {'fulltext.analyzer': 'not-an-analyzer'}}"); err == nil {
		t.Fatal("unknown fulltext analyzer accepted")
	}
	vector, err := d.Query(`CALL db.index.vector.queryNodes("embeddings", 1, [1.0, 0.0]) YIELD node RETURN node.title AS title`)
	if err != nil || vector.RowCount() != 1 || vector.Rows[0][0] != "Graph search" {
		t.Fatalf("vector binding mismatch: result=%+v err=%v", vector, err)
	}
	if _, err := d.Query(`CALL db.index.vector.queryNodes("embeddings", 1, [1.0, 0.0, 0.0]) YIELD node RETURN node`); err == nil {
		t.Fatal("vector dimension mismatch should fail")
	}
	relVector, err := d.Query(`CALL db.index.vector.queryRelationships("rel_embeddings", 1, [1.0, 0.0]) YIELD relationship RETURN relationship.note AS note`)
	if err != nil || relVector.RowCount() != 1 || relVector.Rows[0][0] != "Graph edge" {
		t.Fatalf("relationship vector binding mismatch: result=%+v err=%v", relVector, err)
	}
	if _, err := d.Query(`DROP INDEX docs`); err != nil {
		t.Fatalf("generic DROP INDEX should remove a full-text index: %v", err)
	}
	if _, err := d.Query(`DROP FULLTEXT INDEX docs IF EXISTS`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`DROP FULLTEXT INDEX all_docs`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`DROP FULLTEXT INDEX whitespace_docs`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`DROP FULLTEXT INDEX english_docs`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`DROP FULLTEXT INDEX rel_docs`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`DROP INDEX embeddings`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`DROP VECTOR INDEX embeddings IF EXISTS`); err != nil {
		t.Fatal(err)
	}
}

func TestVectorIndexRejectsInvalidAdvancedOptions(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	for _, query := range []string{
		`CREATE VECTOR INDEX bad_m FOR (n:Doc) ON (n.embedding) OPTIONS {indexConfig: {'vector.hnsw.m': 0}}`,
		`CREATE VECTOR INDEX bad_ef FOR (n:Doc) ON (n.embedding) OPTIONS {indexConfig: {'vector.hnsw.ef_construction': 0}}`,
	} {
		if _, err := d.Query(query); err == nil {
			t.Fatalf("invalid vector option accepted: %s", query)
		}
	}
}

func TestVectorIndexQuantizationTypeIsPersistedAndValidated(t *testing.T) {
	path := t.TempDir()
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query("CREATE VECTOR INDEX binary_embeddings FOR (n:Doc) ON (n.embedding) OPTIONS {indexConfig: {'vector.dimensions': 2, 'vector.quantization.type': 'binary'}}"); err != nil {
		t.Fatal(err)
	}
	indexes, err := d.Query("SHOW VECTOR INDEXES YIELD name, options WHERE name = 'binary_embeddings' RETURN name, options")
	if err != nil || indexes.RowCount() != 1 {
		t.Fatalf("quantization type index metadata = %#v err=%v", indexes, err)
	}
	options := indexes.Rows[0][1].(map[string]any)["indexConfig"].(map[string]any)
	if options["vector.quantization.type"] != "BINARY" || options["vector.quantization.enabled"] != true {
		t.Fatalf("quantization type metadata = %#v", options)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	d, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	for _, query := range []string{
		"CREATE VECTOR INDEX bad_type FOR (n:Doc) ON (n.embedding) OPTIONS {indexConfig: {'vector.quantization.type': 'product'}}",
		"CREATE VECTOR INDEX conflicting_type FOR (n:Doc) ON (n.embedding) OPTIONS {indexConfig: {'vector.quantization.type': 'none', 'vector.quantization.enabled': true}}",
	} {
		if _, err := d.Query(query); err == nil {
			t.Fatalf("invalid vector quantization option accepted: %s", query)
		}
	}
}
