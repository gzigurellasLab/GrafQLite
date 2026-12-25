package db

import (
	"reflect"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
)

func TestSchemaTokenCreationProceduresPersistAndExposePropertyKeys(t *testing.T) {
	path := t.TempDir()
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = d.Close() }()
	if _, err := d.Query(`RETURN 1`); err != nil {
		t.Fatalf("ordinary query was intercepted: %v", err)
	}
	for _, query := range []string{
		`CALL db.createLabel($name)`,
		`CALL db.createProperty($name)`,
		`CALL db.createRelationshipType($name)`,
	} {
		result, err := d.QueryParams(query, cypher.Params{"name": "Tokenized"})
		if err != nil || result.RowCount() != 0 {
			t.Fatalf("%s = %+v, err=%v", query, result, err)
		}
	}
	if _, err := d.Query(`CALL db.createProperty('Tokenized')`); err != nil {
		t.Fatalf("recreating an existing property token should be idempotent: %v", err)
	}
	keys, err := d.Query(`CALL db.propertyKeys() YIELD propertyKey RETURN propertyKey`)
	if err != nil || keys.RowCount() != 1 || keys.Rows[0][0] != "Tokenized" {
		t.Fatalf("db.propertyKeys() did not expose the created property token: %+v, err=%v", keys, err)
	}
	labels, types, properties := d.SchemaTokens()
	if !reflect.DeepEqual(labels, []string{"Tokenized"}) || !reflect.DeepEqual(types, []string{"Tokenized"}) || !reflect.DeepEqual(properties, []string{"Tokenized"}) {
		t.Fatalf("schema token catalog = labels %v, relationship types %v, properties %v", labels, types, properties)
	}
	if _, err := d.Query(`CREATE (:Tokenized {Tokenized: true})-[:Tokenized]->(:Tokenized)`); err != nil {
		t.Fatalf("writes using pre-created schema tokens failed: %v", err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	d, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	labels, types, properties = d.SchemaTokens()
	if !reflect.DeepEqual(labels, []string{"Tokenized"}) || !reflect.DeepEqual(types, []string{"Tokenized"}) || !reflect.DeepEqual(properties, []string{"Tokenized"}) {
		t.Fatalf("schema token catalog did not survive reopen: labels %v, relationship types %v, properties %v", labels, types, properties)
	}
	for _, test := range []struct {
		query  string
		params cypher.Params
	}{
		{`CALL db.createLabel()`, nil},
		{`CALL db.createLabel(1)`, nil},
		{`CALL db.createProperty($missing)`, cypher.Params{}},
		{`CALL db.createRelationshipType(variable)`, nil},
		{`CALL db.createLabel('')`, nil},
		{`CALL db.createLabel('yielded') YIELD label`, nil},
	} {
		if _, err := d.QueryParams(test.query, test.params); err == nil {
			t.Errorf("expected invalid schema-token procedure call to fail: %s", test.query)
		}
	}
	if err := d.SetReadOnly(true); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CALL db.createLabel('read_only')`); err == nil {
		t.Fatal("read-only database accepted schema-token creation")
	}
}
