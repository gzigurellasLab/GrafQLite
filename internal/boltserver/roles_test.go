package boltserver

import (
	"testing"

	"github.com/gzigurella/GrafQLite/internal/cypher"
	"github.com/gzigurella/GrafQLite/internal/db"
)

func TestRoleCapabilityHierarchy(t *testing.T) {
	d, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := d.Query("CREATE (:Existing)"); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query("CREATE (:Existing)-[:KnownType]->(:Existing)"); err != nil {
		t.Fatal(err)
	}
	s := &Server{db: d, users: map[string]User{"u": {Password: "p"}}}
	cases := []struct {
		name    string
		roles   []string
		query   string
		params  cypher.Params
		wantErr bool
	}{
		{name: "reader read", roles: []string{"reader"}, query: "MATCH (n) RETURN n"},
		{name: "reader schema show", roles: []string{"reader"}, query: "SHOW INDEXES"},
		{name: "reader write denied", roles: []string{"reader"}, query: "CREATE (:X)", wantErr: true},
		{name: "editor dynamic token denied", roles: []string{"editor"}, query: "WITH $label AS label CREATE (n:$(label))", wantErr: true},
		{name: "editor expression-derived known token denied", roles: []string{"editor"}, query: "WITH trim($label) AS label CREATE (n:$(label))", params: cypher.Params{"label": " Existing "}, wantErr: true},
		{name: "editor existing dynamic label", roles: []string{"editor"}, query: "WITH $label AS label CREATE (n:$(label))", params: cypher.Params{"label": "Existing"}},
		{name: "editor existing dynamic type", roles: []string{"editor"}, query: "WITH $typ AS typ CREATE (a:Existing)-[:$(typ)]->(b:Existing)", params: cypher.Params{"typ": "KnownType"}},
		{name: "editor new dynamic label denied", roles: []string{"editor"}, query: "WITH $label AS label CREATE (n:$(label))", params: cypher.Params{"label": "NewDynamic"}, wantErr: true},
		{name: "editor write", roles: []string{"editor"}, query: "CREATE (:Existing)"},
		{name: "editor schema create denied", roles: []string{"editor"}, query: "CREATE INDEX i FOR (n:X) ON (n.id)", wantErr: true},
		{name: "publisher write", roles: []string{"publisher"}, query: "CREATE (:X)"},
		{name: "publisher dynamic token", roles: []string{"publisher"}, query: "WITH $label AS label CREATE (n:$(label))", params: cypher.Params{"label": "PublisherNew"}},
		{name: "architect schema create", roles: []string{"architect"}, query: "CREATE INDEX i FOR (n:X) ON (n.id)"},
		{name: "architect database admin denied", roles: []string{"architect"}, query: "SHOW DATABASES", wantErr: true},
		{name: "admin database admin", roles: []string{"admin"}, query: "SHOW DATABASES"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var err error
			if tc.params == nil {
				err = s.authorizeQuery(&connState{roles: tc.roles}, tc.query)
			} else {
				err = s.authorizeQueryWithParams(&connState{roles: tc.roles}, tc.query, tc.params)
			}
			if (err != nil) != tc.wantErr {
				t.Fatalf("authorizeQuery(%q) error = %v, wantErr=%v", tc.query, err, tc.wantErr)
			}
		})
	}
}
