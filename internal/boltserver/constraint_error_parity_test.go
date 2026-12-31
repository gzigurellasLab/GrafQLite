package boltserver

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"testing"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/db"
	"github.com/neo4j/neo4j-go-driver/v5/neo4j"
)

func TestRelationshipConstraintGQLErrorsMatchNeo4jEnterprise(t *testing.T) {
	neoURI := os.Getenv("NEO4J_ENTERPRISE_URI")
	if neoURI == "" {
		t.Skip("set NEO4J_ENTERPRISE_URI to run the schema error parity test")
	}
	neoUser := os.Getenv("NEO4J_ENTERPRISE_USER")
	if neoUser == "" {
		neoUser = "neo4j"
	}
	neoPassword := os.Getenv("NEO4J_ENTERPRISE_PASSWORD")
	if neoPassword == "" {
		neoPassword = "password"
	}
	neoDriver, err := neo4j.NewDriver(neoURI, neo4j.BasicAuth(neoUser, neoPassword, ""))
	if err != nil {
		t.Fatalf("connect Neo4j Enterprise oracle: %v", err)
	}
	defer neoDriver.Close()
	if err := neoDriver.VerifyConnectivity(); err != nil {
		t.Fatalf("verify Neo4j Enterprise oracle: %v", err)
	}

	path := filepath.Join(t.TempDir(), "constraint-parity.gqlite")
	database, err := db.OpenSingleFile(path)
	if err != nil {
		t.Fatalf("open single-file database: %v", err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		_ = database.Close()
		t.Fatalf("listen for local Bolt: %v", err)
	}
	go NewServer(database, "graphdb 1.0").Serve(listener)
	defer func() {
		_ = listener.Close()
		_ = database.Close()
	}()
	localURI := fmt.Sprintf("bolt://127.0.0.1:%d", listener.Addr().(*net.TCPAddr).Port)
	localDriver := newDriver(t, localURI)
	defer localDriver.Close()

	suffix := fmt.Sprintf("%x", time.Now().UnixNano())
	relType, compositeType, relExistenceType, nodeLabel := "ParityRel"+suffix, "ParityCompositeRel"+suffix, "ParityRelExistence"+suffix, "ParityNode"+suffix
	badNodeLabel, badRelType, badRelExistenceType := "ParityBadNode"+suffix, "ParityBadRel"+suffix, "ParityBadRelExistence"+suffix
	keyName, typeName, compositeName := "parity_key_"+suffix, "parity_type_"+suffix, "parity_composite_"+suffix
	nodeUniqueName, nodeTypeName, nodeExistenceName := "parity_node_unique_"+suffix, "parity_node_type_"+suffix, "parity_node_existence_"+suffix
	relExistenceName := "parity_rel_existence_" + suffix
	createUniqueName, createExistenceName := "parity_create_unique_"+suffix, "parity_create_existence_"+suffix
	createTypeName, createRelKeyName := "parity_create_type_"+suffix, "parity_create_rel_key_"+suffix
	createRelExistenceName := "parity_create_rel_existence_" + suffix
	vectorIndexNames := []string{"parity_bad_dimensions_" + suffix, "parity_bad_hnsw_m_" + suffix, "parity_bad_hnsw_ef_" + suffix, "parity_bad_expansion_" + suffix, "parity_unknown_config_" + suffix, "parity_bad_quantization_" + suffix, "parity_bad_quantization_type_" + suffix, "parity_conflicting_quantization_" + suffix, "parity_bad_similarity_" + suffix, "parity_bad_dimensions_type_" + suffix, "parity_bad_hnsw_type_" + suffix, "parity_bad_expansion_type_" + suffix}
	constraints := []string{
		fmt.Sprintf("CREATE CONSTRAINT %s FOR ()-[r:%s]-() REQUIRE r.id IS RELATIONSHIP KEY", keyName, relType),
		fmt.Sprintf("CYPHER 25 CREATE CONSTRAINT %s FOR ()-[r:%s]-() REQUIRE r.value IS :: INTEGER", typeName, relType),
		fmt.Sprintf("CREATE CONSTRAINT %s FOR ()-[r:%s]-() REQUIRE (r.tenant, r.asset) IS RELATIONSHIP KEY", compositeName, compositeType),
		fmt.Sprintf("CREATE CONSTRAINT %s FOR (n:%s) REQUIRE n.email IS UNIQUE", nodeUniqueName, nodeLabel),
		fmt.Sprintf("CYPHER 25 CREATE CONSTRAINT %s FOR (n:%s) REQUIRE n.value IS :: INTEGER", nodeTypeName, nodeLabel),
		fmt.Sprintf("CREATE CONSTRAINT %s FOR (n:%s) REQUIRE n.required IS NOT NULL", nodeExistenceName, nodeLabel),
		fmt.Sprintf("CREATE CONSTRAINT %s FOR ()-[r:%s]-() REQUIRE r.required IS NOT NULL", relExistenceName, relExistenceType),
	}
	cleanup := func(driver neo4j.Driver, dbName string) {
		session := driver.NewSession(neo4j.SessionConfig{DatabaseName: dbName})
		defer session.Close()
		for _, name := range vectorIndexNames {
			if result, runErr := session.Run("DROP INDEX "+name+" IF EXISTS", nil); runErr == nil {
				_, _ = result.Consume()
			}
		}
		for _, name := range []string{keyName, typeName, compositeName, nodeUniqueName, nodeTypeName, nodeExistenceName, relExistenceName, createUniqueName, createExistenceName, createTypeName, createRelKeyName, createRelExistenceName} {
			if result, runErr := session.Run("DROP CONSTRAINT "+name+" IF EXISTS", nil); runErr == nil {
				_, _ = result.Consume()
			}
		}
		for _, typ := range []string{relType, compositeType, relExistenceType, badRelType, badRelExistenceType} {
			if result, runErr := session.Run("MATCH ()-[r:"+typ+"]-() DELETE r", nil); runErr == nil {
				_, _ = result.Consume()
			}
		}
		if result, runErr := session.Run("MATCH (n:`"+nodeLabel+"`) DETACH DELETE n", nil); runErr == nil {
			_, _ = result.Consume()
		}
		if result, runErr := session.Run("MATCH (n:`"+badNodeLabel+"`) DETACH DELETE n", nil); runErr == nil {
			_, _ = result.Consume()
		}
	}
	defer cleanup(neoDriver, "neo4j")
	defer cleanup(localDriver, "neo4j")

	run := func(driver neo4j.Driver, dbName, query string) error {
		session := driver.NewSession(neo4j.SessionConfig{DatabaseName: dbName})
		defer session.Close()
		result, err := session.Run(query, nil)
		if err != nil {
			return err
		}
		_, err = result.Consume()
		return err
	}
	for index, query := range constraints {
		for _, endpoint := range []struct {
			name, database string
			driver         neo4j.Driver
		}{{"Neo4j", "neo4j", neoDriver}, {"GrafQLite single-file", "neo4j", localDriver}} {
			if err := run(endpoint.driver, endpoint.database, query); err != nil {
				t.Fatalf("create %s parity constraint %d: %v", endpoint.name, index, err)
			}
		}
	}
	seeds := []string{
		fmt.Sprintf("CREATE ()-[:%s {id: 'existing', value: 1}]->()", relType),
		fmt.Sprintf("CREATE ()-[:%s {tenant: 'acme', asset: 'invoice-1'}]->()", compositeType),
		fmt.Sprintf("CREATE ()-[:%s {required: 'present'}]->()", relExistenceType),
		fmt.Sprintf("CREATE (:`%s` {email: 'known@example.test', value: 1, required: 'present'})", nodeLabel),
		fmt.Sprintf("CREATE (:`%s` {email: 'duplicate@example.test'}), (:`%s` {email: 'duplicate@example.test'})", badNodeLabel, badNodeLabel),
		fmt.Sprintf("CREATE (:`%s`), (:`%s` {value: 'wrong'})", badNodeLabel, badNodeLabel),
		fmt.Sprintf("CREATE ()-[:%s {id: 'duplicate'}]->(), ()-[:%s {id: 'duplicate'}]->()", badRelType, badRelType),
		fmt.Sprintf("CREATE ()-[:%s]->()", badRelExistenceType),
	}
	for _, query := range seeds {
		for _, endpoint := range []struct {
			database string
			driver   neo4j.Driver
		}{{"neo4j", neoDriver}, {"neo4j", localDriver}} {
			if err := run(endpoint.driver, endpoint.database, query); err != nil {
				t.Fatalf("seed %s: %v", endpoint.database, err)
			}
		}
	}

	type failure struct {
		name, query string
	}
	failures := []failure{
		{"required property", fmt.Sprintf("CREATE ()-[:%s {value: 2}]->()", relType)},
		{"property type", fmt.Sprintf("CREATE ()-[:%s {id: 'new', value: 'wrong'}]->()", relType)},
		{"single relationship key", fmt.Sprintf("CREATE ()-[:%s {id: 'existing', value: 3}]->()", relType)},
		{"composite key missing property", fmt.Sprintf("CREATE ()-[:%s {tenant: 'acme'}]->()", compositeType)},
		{"composite relationship key", fmt.Sprintf("CREATE ()-[:%s {tenant: 'acme', asset: 'invoice-1'}]->()", compositeType)},
		{"relationship required property", fmt.Sprintf("CREATE ()-[:%s]->()", relExistenceType)},
		{"node required property", fmt.Sprintf("CREATE (:`%s` {email: 'new@example.test', value: 2})", nodeLabel)},
		{"node property type", fmt.Sprintf("CYPHER 25 CREATE (:`%s` {email: 'new@example.test', value: 'wrong', required: 'present'})", nodeLabel)},
		{"node uniqueness", fmt.Sprintf("CREATE (:`%s` {email: 'known@example.test', value: 2, required: 'present'})", nodeLabel)},
	}
	for _, test := range failures {
		neoErr := runForError(t, neoDriver, "neo4j", test.query)
		localErr := runForError(t, localDriver, "neo4j", test.query)
		if neoErr.Code != localErr.Code || neoErr.GqlStatus != localErr.GqlStatus {
			t.Errorf("%s error code/status: Neo4j=(%s,%s: %v) GrafQLite=(%s,%s: %v)", test.name, neoErr.Code, neoErr.GqlStatus, neoErr, localErr.Code, localErr.GqlStatus, localErr)
		}
		if normalizeConstraintErrorDescription(neoErr.GqlStatusDescription) != normalizeConstraintErrorDescription(localErr.GqlStatusDescription) {
			t.Errorf("%s GQL description mismatch:\n  Neo4j:     %s\n  GrafQLite: %s", test.name, neoErr.GqlStatusDescription, localErr.GqlStatusDescription)
		}
		if !reflect.DeepEqual(neoErr.GqlDiagnosticRecord, localErr.GqlDiagnosticRecord) {
			t.Errorf("%s diagnostic record mismatch:\n  Neo4j:     %#v\n  GrafQLite: %#v", test.name, neoErr.GqlDiagnosticRecord, localErr.GqlDiagnosticRecord)
		}
	}

	creationFailures := []failure{
		{"create uniqueness constraint over existing duplicates", fmt.Sprintf("CREATE CONSTRAINT %s FOR (n:`%s`) REQUIRE n.email IS UNIQUE", createUniqueName, badNodeLabel)},
		{"create existence constraint over missing properties", fmt.Sprintf("CREATE CONSTRAINT %s FOR (n:`%s`) REQUIRE n.required IS NOT NULL", createExistenceName, badNodeLabel)},
		{"create type constraint over invalid values", fmt.Sprintf("CYPHER 25 CREATE CONSTRAINT %s FOR (n:`%s`) REQUIRE n.value IS :: INTEGER", createTypeName, badNodeLabel)},
		{"create relationship key over existing duplicates", fmt.Sprintf("CREATE CONSTRAINT %s FOR ()-[r:%s]-() REQUIRE r.id IS RELATIONSHIP KEY", createRelKeyName, badRelType)},
		{"create relationship existence constraint over missing property", fmt.Sprintf("CREATE CONSTRAINT %s FOR ()-[r:%s]-() REQUIRE r.required IS NOT NULL", createRelExistenceName, badRelExistenceType)},
	}
	for _, test := range creationFailures {
		neoErr := runForError(t, neoDriver, "neo4j", test.query)
		localErr := runForError(t, localDriver, "neo4j", test.query)
		if neoErr.Code != localErr.Code || neoErr.GqlStatus != localErr.GqlStatus {
			t.Errorf("%s error code/status: Neo4j=(%s,%s) GrafQLite=(%s,%s)", test.name, neoErr.Code, neoErr.GqlStatus, localErr.Code, localErr.GqlStatus)
		}
		if normalizeConstraintErrorDescription(neoErr.GqlStatusDescription) != normalizeConstraintErrorDescription(localErr.GqlStatusDescription) {
			t.Errorf("%s GQL description mismatch:\n  Neo4j:     %s\n  GrafQLite: %s", test.name, neoErr.GqlStatusDescription, localErr.GqlStatusDescription)
		}
		if !reflect.DeepEqual(neoErr.GqlDiagnosticRecord, localErr.GqlDiagnosticRecord) {
			t.Errorf("%s diagnostic record mismatch:\n  Neo4j:     %#v\n  GrafQLite: %#v", test.name, neoErr.GqlDiagnosticRecord, localErr.GqlDiagnosticRecord)
		}
	}

	vectorConfigurationFailures := []failure{
		{"vector dimensions below minimum", fmt.Sprintf("CREATE VECTOR INDEX %s FOR (n:ParityVector%s) ON (n.embedding) OPTIONS {indexConfig: {`vector.dimensions`: -1}}", vectorIndexNames[0], suffix)},
		{"vector dimensions above maximum", fmt.Sprintf("CREATE VECTOR INDEX %s FOR (n:ParityVector%s) ON (n.embedding) OPTIONS {indexConfig: {`vector.dimensions`: 4097}}", vectorIndexNames[0], suffix)},
		{"HNSW M above maximum", fmt.Sprintf("CREATE VECTOR INDEX %s FOR (n:ParityVector%s) ON (n.embedding) OPTIONS {indexConfig: {`vector.hnsw.m`: 513}}", vectorIndexNames[1], suffix)},
		{"HNSW ef_construction above maximum", fmt.Sprintf("CREATE VECTOR INDEX %s FOR (n:ParityVector%s) ON (n.embedding) OPTIONS {indexConfig: {`vector.hnsw.ef_construction`: 3201}}", vectorIndexNames[2], suffix)},
		{"vector expansion above maximum", fmt.Sprintf("CREATE VECTOR INDEX %s FOR (n:ParityVector%s) ON (n.embedding) OPTIONS {indexConfig: {`vector.default_search_expansion_factor`: 10000.1}}", vectorIndexNames[3], suffix)},
		{"unknown vector configuration setting", fmt.Sprintf("CREATE VECTOR INDEX %s FOR (n:ParityVector%s) ON (n.embedding) OPTIONS {indexConfig: {`vector.hnsw.unknown`: 16}}", vectorIndexNames[4], suffix)},
		{"nonboolean quantization configuration", fmt.Sprintf("CREATE VECTOR INDEX %s FOR (n:ParityVector%s) ON (n.embedding) OPTIONS {indexConfig: {`vector.quantization.enabled`: 1}}", vectorIndexNames[5], suffix)},
		{"unsupported quantization type", fmt.Sprintf("CREATE VECTOR INDEX %s FOR (n:ParityVector%s) ON (n.embedding) OPTIONS {indexConfig: {`vector.quantization.type`: 'product'}}", vectorIndexNames[6], suffix)},
		{"conflicting quantization settings", fmt.Sprintf("CREATE VECTOR INDEX %s FOR (n:ParityVector%s) ON (n.embedding) OPTIONS {indexConfig: {`vector.quantization.type`: 'none', `vector.quantization.enabled`: true, `vector.default_search_expansion_factor`: 100}}", vectorIndexNames[7], suffix)},
		{"unsupported vector similarity function", fmt.Sprintf("CREATE VECTOR INDEX %s FOR (n:ParityVector%s) ON (n.embedding) OPTIONS {indexConfig: {`vector.similarity_function`: 'dot'}}", vectorIndexNames[8], suffix)},
		{"string vector dimensions", fmt.Sprintf("CREATE VECTOR INDEX %s FOR (n:ParityVector%s) ON (n.embedding) OPTIONS {indexConfig: {`vector.dimensions`: '2'}}", vectorIndexNames[9], suffix)},
		{"nonintegral HNSW M", fmt.Sprintf("CREATE VECTOR INDEX %s FOR (n:ParityVector%s) ON (n.embedding) OPTIONS {indexConfig: {`vector.hnsw.m`: 16.5}}", vectorIndexNames[10], suffix)},
	}
	for _, test := range vectorConfigurationFailures {
		neoErr := runForError(t, neoDriver, "neo4j", test.query)
		localErr := runForErrorOrNil(t, localDriver, "neo4j", test.query)
		if localErr == nil {
			t.Errorf("%s was rejected by Neo4j (%s, %s) but unexpectedly succeeded locally", test.name, neoErr.Code, neoErr.GqlStatus)
			continue
		}
		if neoErr.Code != localErr.Code || neoErr.GqlStatus != localErr.GqlStatus {
			t.Errorf("%s error code/status: Neo4j=(%s,%s: %v) GrafQLite=(%s,%s: %v)", test.name, neoErr.Code, neoErr.GqlStatus, neoErr, localErr.Code, localErr.GqlStatus, localErr)
		}
		if normalizeConstraintErrorDescription(neoErr.GqlStatusDescription) != normalizeConstraintErrorDescription(localErr.GqlStatusDescription) {
			t.Errorf("%s GQL description mismatch:\n  Neo4j:     %s\n  GrafQLite: %s", test.name, neoErr.GqlStatusDescription, localErr.GqlStatusDescription)
		}
		neoDiagnostic := make(map[string]any, len(neoErr.GqlDiagnosticRecord))
		for key, value := range neoErr.GqlDiagnosticRecord {
			if key != "_position" {
				neoDiagnostic[key] = value
			}
		}
		if !reflect.DeepEqual(neoDiagnostic, localErr.GqlDiagnosticRecord) {
			t.Errorf("%s diagnostic record mismatch (excluding Neo4j source position):\n  Neo4j:     %#v\n  GrafQLite: %#v", test.name, neoDiagnostic, localErr.GqlDiagnosticRecord)
		}
	}
}

func runForErrorOrNil(t *testing.T, driver neo4j.Driver, database, query string) *neo4j.Neo4jError {
	t.Helper()
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: database})
	defer session.Close()
	result, err := session.Run(query, nil)
	if err == nil {
		_, err = result.Consume()
	}
	if err == nil {
		return nil
	}
	neoErr, ok := err.(*neo4j.Neo4jError)
	if !ok {
		t.Fatalf("query %q returned %T %v; want Neo4j error", query, err, err)
	}
	return neoErr
}

func runForError(t *testing.T, driver neo4j.Driver, database, query string) *neo4j.Neo4jError {
	t.Helper()
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: database})
	defer session.Close()
	result, err := session.Run(query, nil)
	if err == nil {
		_, err = result.Consume()
	}
	neoErr, ok := err.(*neo4j.Neo4jError)
	if !ok {
		t.Fatalf("query %q returned %T %v; want Neo4j error", query, err, err)
	}
	return neoErr
}

var constraintEntityIDPattern = regexp.MustCompile(`(?i)(relationship|node)\s*\(\d+\)`)

func normalizeConstraintErrorDescription(description string) string {
	return constraintEntityIDPattern.ReplaceAllStringFunc(description, func(match string) string {
		entity := "Relationship"
		if len(match) >= 4 && (match[:4] == "node" || match[:4] == "NODE") {
			entity = "Node"
		}
		return entity + "(<id>)"
	})
}
