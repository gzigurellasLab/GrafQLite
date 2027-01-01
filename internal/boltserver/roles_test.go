package boltserver

import (
	"net"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
)

func TestRoleCapabilityHierarchy(t *testing.T) {
	d, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := d.Query("CREATE (:Existing {name: 'seed'})"); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query("CREATE (:Existing)-[:KnownType]->(:Existing)"); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query("CREATE (:Existing)-[:KNOWNTYPE]->(:Existing)"); err != nil {
		t.Fatal(err)
	}
	s := &Server{db: d, users: map[string]User{"u": {Password: "p"}}}
	cases := []struct {
		name    string
		roles   []string
		query   string
		params  cypher.Params
		wantErr bool
		run     bool
	}{
		{name: "reader read", roles: []string{"reader"}, query: "MATCH (n) RETURN n"},
		{name: "reader schema show", roles: []string{"reader"}, query: "SHOW INDEXES"},
		{name: "reader write denied", roles: []string{"reader"}, query: "CREATE (:X)", wantErr: true},
		{name: "editor dynamic token denied", roles: []string{"editor"}, query: "WITH $label AS label CREATE (n:$(label))", wantErr: true},
		{name: "editor expression-derived known token", roles: []string{"editor"}, query: "WITH trim($label) AS label CREATE (n:$(label))", params: cypher.Params{"label": " Existing "}, run: true},
		{name: "editor expression-derived new token denied", roles: []string{"editor"}, query: "WITH trim($label) AS label CREATE (n:$(label))", params: cypher.Params{"label": " NewDynamic "}, wantErr: true},
		{name: "editor expression-derived known relationship type", roles: []string{"editor"}, query: "WITH toUpper($typ) AS typ CREATE (a:Existing)-[:$(typ)]->(b:Existing)", params: cypher.Params{"typ": "knowntype"}, run: true},
		{name: "editor expression-derived new relationship type denied", roles: []string{"editor"}, query: "WITH toUpper($typ) AS typ CREATE (a:Existing)-[:$(typ)]->(b:Existing)", params: cypher.Params{"typ": "newtype"}, wantErr: true},
		{name: "editor subquery existing dynamic label", roles: []string{"editor"}, query: "CALL { WITH $label AS label CREATE (n:$(label)) RETURN n } RETURN n", params: cypher.Params{"label": "Existing"}, run: true},
		{name: "editor subquery new dynamic label denied", roles: []string{"editor"}, query: "CALL { WITH $label AS label CREATE (n:$(label)) RETURN n } RETURN n", params: cypher.Params{"label": "NewSubqueryLabel"}, wantErr: true},
		{name: "editor read-only procedure-derived dynamic token", roles: []string{"editor"}, query: "CALL db.labels() YIELD label WITH trim($token) AS token CREATE (n:$(token))", params: cypher.Params{"token": "Existing"}, run: true},
		{name: "editor read-only procedure cannot create new token", roles: []string{"editor"}, query: "CALL db.labels() YIELD label WITH trim($token) AS token CREATE (n:$(token))", params: cypher.Params{"token": "NewDynamic"}, wantErr: true},
		{name: "editor graph-write procedure with known schema", roles: []string{"editor"}, query: "CALL db.createNode($label, $name) YIELD id RETURN id", params: cypher.Params{"label": "Existing", "name": "created"}, run: true},
		{name: "editor graph-write procedure cannot create label", roles: []string{"editor"}, query: "CALL db.createNode($label, $name) YIELD id RETURN id", params: cypher.Params{"label": "NewProcedureLabel", "name": "created"}, wantErr: true},
		{name: "editor graph-write procedure cannot create property", roles: []string{"editor"}, query: "MATCH (n:Existing) CALL db.create.setNodeVectorProperty(n, 'newVec', [1.0]) RETURN n", wantErr: true},
		{name: "editor existing dynamic label", roles: []string{"editor"}, query: "WITH $label AS label CREATE (n:$(label))", params: cypher.Params{"label": "Existing"}},
		{name: "editor existing dynamic type", roles: []string{"editor"}, query: "WITH $typ AS typ CREATE (a:Existing)-[:$(typ)]->(b:Existing)", params: cypher.Params{"typ": "KnownType"}},
		{name: "editor new dynamic label denied", roles: []string{"editor"}, query: "WITH $label AS label CREATE (n:$(label))", params: cypher.Params{"label": "NewDynamic"}, wantErr: true},
		{name: "editor static label creation denied", roles: []string{"editor"}, query: "CREATE (:NewStaticLabel)", wantErr: true},
		{name: "editor static relationship type creation denied", roles: []string{"editor"}, query: "CREATE (:Existing)-[:NewStaticType]->(:Existing)", wantErr: true},
		{name: "editor static property key creation denied", roles: []string{"editor"}, query: "MATCH (n:Existing) SET n.newStaticProperty = 'blocked'", wantErr: true},
		{name: "editor write", roles: []string{"editor"}, query: "CREATE (:Existing)"},
		{name: "editor schema create denied", roles: []string{"editor"}, query: "CREATE INDEX i FOR (n:X) ON (n.id)", wantErr: true},
		{name: "publisher write", roles: []string{"publisher"}, query: "CREATE (:X)"},
		{name: "publisher dynamic token", roles: []string{"publisher"}, query: "WITH $label AS label CREATE (n:$(label))", params: cypher.Params{"label": "PublisherNew"}},
		{name: "architect schema create", roles: []string{"architect"}, query: "CREATE INDEX i FOR (n:X) ON (n.id)"},
		{name: "architect database admin denied", roles: []string{"architect"}, query: "SHOW DATABASES", wantErr: true},
		{name: "admin database admin", roles: []string{"admin"}, query: "SHOW DATABASES"},
		{name: "admin procedure catalog", roles: []string{"admin"}, query: "SHOW PROCEDURES"},
		{name: "admin function catalog", roles: []string{"admin"}, query: "SHOW FUNCTIONS"},
		{name: "reader function catalog", roles: []string{"reader"}, query: "SHOW FUNCTIONS", run: true},
		{name: "reader procedure catalog", roles: []string{"reader"}, query: "SHOW PROCEDURES", run: true},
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
			if tc.run && err == nil {
				if _, err := d.QueryParams(tc.query, tc.params); err != nil {
					t.Fatalf("execute authorized dynamic-token query: %v", err)
				}
			}
		})
	}
	noAccessServer := &Server{
		db:             d,
		users:          map[string]User{"u": {Password: "p"}},
		rolePrivileges: map[string][]Privilege{"public": {{Effect: "DENY", Scope: "DATABASE", Action: "ACCESS", Graph: "neo4j"}}},
	}
	if err := noAccessServer.authorizeQuery(&connState{principal: "u", roles: []string{"analyst"}}, "SHOW PROCEDURES"); err == nil {
		t.Fatal("SHOW PROCEDURES authorized without database ACCESS")
	}
	labels, types, properties := d.SchemaTokens()
	for _, label := range labels {
		if label == "NewDynamic" || label == "NewSubqueryLabel" || label == "NewStaticLabel" {
			t.Fatal("dynamic-token authorization preflight persisted its cloned graph changes")
		}
	}
	for _, typ := range types {
		if typ == "NEWTYPE" || typ == "NewStaticType" {
			t.Fatal("dynamic-token authorization preflight persisted a new relationship type")
		}
	}
	for _, property := range properties {
		if property == "newVec" || property == "newStaticProperty" {
			t.Fatal("graph-write procedure preflight persisted a new property key")
		}
	}
	if nodes, err := d.Query("MATCH (n:NewProcedureLabel) RETURN n"); err != nil || nodes.RowCount() != 0 {
		t.Fatalf("rejected procedure preflight persisted its cloned node: rows=%#v err=%v", nodes, err)
	}
}

func TestEditorTokenAuthorizationResolvesManagedAndRemoteUseTargets(t *testing.T) {
	manager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	if err := manager.Create("analytics"); err != nil {
		t.Fatal(err)
	}
	analytics, err := manager.Get("analytics")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := analytics.Query(`CREATE (:Existing {name: 'seed'})`); err != nil {
		t.Fatal(err)
	}
	if err := manager.CreateRemoteAlias("remote_editor", "neo4j", "neo4j+s://127.0.0.1:1", "user", "password"); err != nil {
		t.Fatal(err)
	}
	server := &Server{manager: manager}
	requester := &connState{database: "neo4j"}

	for _, test := range []struct {
		name    string
		query   string
		wantErr bool
	}{
		{name: "selected local database known token", query: `USE analytics CREATE (:Existing)`},
		{name: "selected local database new token", query: `USE analytics CREATE (:NewManagedLabel)`, wantErr: true},
		{name: "missing selected database", query: `USE missing CREATE (:Existing)`, wantErr: true},
		{name: "remote alias delegates token authorization", query: `USE remote_editor CREATE (:RemoteLabel)`},
	} {
		t.Run(test.name, func(t *testing.T) {
			parsed, err := cypher.Parse(test.query)
			if err != nil {
				t.Fatal(err)
			}
			err = server.authorizeEditorTokens(requester, parsed, test.query, nil)
			if (err != nil) != test.wantErr {
				t.Fatalf("authorizeEditorTokens(%q) error = %v, wantErr=%v", test.query, err, test.wantErr)
			}
		})
	}

	singleFile := &Server{db: analytics}
	parsed, err := cypher.Parse(`USE other CREATE (:Existing)`)
	if err != nil {
		t.Fatal(err)
	}
	if err := singleFile.authorizeEditorTokens(&connState{database: "neo4j"}, parsed, `USE other CREATE (:Existing)`, nil); err == nil {
		t.Fatal("single-file token authorization accepted USE of a different database")
	}
}

func TestLoadCSVFTPAuthorizationUsesResolvedCIDRHost(t *testing.T) {
	database, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	server := NewServerWithUsers(database, "neo4j", map[string]User{
		"ftp-loader": {Password: "secret", Roles: []string{"ftp_loader"}},
	})
	server.rolePrivileges["ftp_loader"] = []Privilege{{
		Scope: "FILE", Action: "LOAD", Graph: "CIDR 127.0.0.1/32", Effect: "GRANT",
	}}
	server.rolePrivileges["public"] = nil
	connection := &connState{principal: "ftp-loader", roles: []string{"ftp_loader"}, database: "neo4j"}
	access, err := server.authorizeLoadCSVSource(connection, "ftp://127.0.0.1:2121/people.csv")
	if err != nil || access.ResolvedIP != "127.0.0.1" {
		t.Fatalf("FTP CIDR authorization = %+v, err=%v", access, err)
	}
	access, err = server.authorizeLoadCSVSource(connection, "ftp://localhost:2121/people.csv")
	if err != nil {
		t.Fatalf("FTP hostname CIDR authorization = %+v, err=%v", access, err)
	}
	resolvedIP := net.ParseIP(access.ResolvedIP)
	_, allowedNetwork, parseErr := net.ParseCIDR("127.0.0.0/8")
	if parseErr != nil || resolvedIP == nil || !allowedNetwork.Contains(resolvedIP) {
		t.Fatalf("FTP hostname resolved to %q outside the granted CIDR", access.ResolvedIP)
	}
	if _, err := server.authorizeLoadCSVSource(connection, "ftp://192.0.2.1:2121/people.csv"); err == nil {
		t.Fatal("FTP source outside granted CIDR was authorized")
	}
}

func TestLoadCSVAuthorizationHonorsCIDRDenyAlongsideAllDataGrant(t *testing.T) {
	server := &Server{rolePrivileges: map[string][]Privilege{
		"operator": {
			{Effect: "GRANT", Scope: "FILE", Action: "LOAD", Graph: "ALL DATA"},
			{Effect: "DENY", Scope: "FILE", Action: "LOAD", Graph: "CIDR 127.0.0.0/8"},
		},
		"public": nil,
	}}
	connection := &connState{principal: "operator", roles: []string{"operator"}}
	if _, err := server.authorizeLoadCSVSource(connection, "ftp://127.0.0.1:2121/people.csv"); err == nil {
		t.Fatal("matching CIDR DENY did not override LOAD ON ALL DATA")
	}
	if _, err := server.authorizeLoadCSVSource(connection, "ftp://192.0.2.1:2121/people.csv"); err != nil {
		t.Fatalf("non-matching CIDR DENY unexpectedly blocked LOAD ON ALL DATA: %v", err)
	}

	server.rolePrivileges["operator"] = append(server.rolePrivileges["operator"], Privilege{
		Effect: "DENY", Scope: "FILE", Action: "LOAD", Graph: "ALL DATA",
	})
	if _, err := server.authorizeLoadCSVSource(connection, "ftp://192.0.2.1:2121/people.csv"); err == nil {
		t.Fatal("LOAD ON ALL DATA DENY did not override a matching grant")
	}
}

func TestEditorDynamicTokenPreflightDoesNotRunUserFunction(t *testing.T) {
	d, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := d.Query("CREATE (:Existing)"); err != nil {
		t.Fatal(err)
	}
	calls := 0
	const functionName = "test.preflightToken"
	if err := cypher.RegisterUserFunction(functionName, "", "", "STRING", 1, 1, nil, func(args []any) (any, error) {
		calls++
		return "Existing", nil
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cypher.UnregisterUserFunction(functionName) })

	server := &Server{db: d, users: map[string]User{"editor": {Password: "secret"}}}
	query := "WITH test.preflightToken($label) AS label CREATE (n:$(label))"
	params := cypher.Params{"label": "ignored"}
	requester := &connState{principal: "editor", roles: []string{"editor"}, database: "neo4j"}
	if err := server.authorizeQueryWithParams(requester, query, params); err == nil {
		t.Fatal("editor dynamic-token preflight unexpectedly accepted a user-defined function")
	}
	parsed, err := cypher.Parse(query)
	if err != nil {
		t.Fatal(err)
	}
	if err := server.authorizeEditorTokens(requester, parsed, query, params); err == nil {
		t.Fatal("editor token preflight unexpectedly marked a user-defined function as safe")
	}
	if calls != 0 {
		t.Fatalf("authorization preflight invoked user-defined function %d times", calls)
	}
}

func TestAdminRoleHonorsExplicitDenyPrivileges(t *testing.T) {
	d, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	s := NewServerWithUsers(d, "neo4j", map[string]User{
		"root": {Password: "secret", Roles: []string{"admin"}},
	})
	root := &connState{principal: "root", roles: []string{"admin"}, database: "neo4j"}
	mutate := func(query string) {
		t.Helper()
		if _, handled, err := s.executeAdminQueryWithParams(root, query, nil); !handled || err != nil {
			t.Fatalf("admin mutation %q handled=%v err=%v", query, handled, err)
		}
	}
	cases := []struct {
		deny, query, revoke string
	}{
		{
			deny:   "DENY TRAVERSE ON GRAPH neo4j NODES * TO admin",
			query:  "MATCH (n) RETURN n",
			revoke: "REVOKE DENY TRAVERSE ON GRAPH neo4j NODES * FROM admin",
		},
		{
			deny:   "DENY EXECUTE PROCEDURE db.labels ON DBMS TO admin",
			query:  "CALL db.labels() YIELD label RETURN label",
			revoke: "REVOKE DENY EXECUTE PROCEDURE db.labels ON DBMS FROM admin",
		},
		{
			deny:   "DENY START ON DATABASE neo4j TO admin",
			query:  "START DATABASE neo4j",
			revoke: "REVOKE DENY START ON DATABASE neo4j FROM admin",
		},
	}
	for _, tc := range cases {
		t.Run(tc.query, func(t *testing.T) {
			mutate(tc.deny)
			if err := s.authorizeQuery(root, tc.query); err == nil {
				t.Fatalf("admin bypassed explicit deny for %q", tc.query)
			}
			mutate(tc.revoke)
			if err := s.authorizeQuery(root, tc.query); err != nil {
				t.Fatalf("admin default privileges did not authorize %q after revoke: %v", tc.query, err)
			}
		})
	}
	mutate("DENY LOAD ON ALL DATA TO admin")
	if _, err := s.authorizeLoadCSVSource(root, "file:///tmp/input.csv"); err == nil {
		t.Fatal("admin bypassed explicit LOAD deny")
	}
	mutate("REVOKE DENY LOAD ON ALL DATA FROM admin")
	if _, err := s.authorizeLoadCSVSource(root, "file:///tmp/input.csv"); err != nil {
		t.Fatalf("admin default LOAD privilege did not authorize after revoke: %v", err)
	}
}

func TestSpecializedIndexShowCommandsUseShowIndexPrivilege(t *testing.T) {
	d, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	s := NewServerWithUsers(d, "neo4j", map[string]User{
		"admin":   {Password: "secret", Roles: []string{"admin"}},
		"auditor": {Password: "secret", Roles: []string{"index_auditor"}},
	})
	admin := &connState{principal: "admin", roles: []string{"admin"}}
	auditor := &connState{principal: "auditor", roles: []string{"index_auditor"}, database: "neo4j"}
	queries := []string{
		"SHOW INDEX", "SHOW INDEXES", "SHOW ALL INDEXES", "SHOW RANGE INDEX", "SHOW RANGE INDEXES",
		"SHOW TEXT INDEX", "SHOW TEXT INDEXES", "SHOW POINT INDEX", "SHOW POINT INDEXES",
		"SHOW LOOKUP INDEXES", "SHOW FULLTEXT INDEXES", "SHOW VECTOR INDEXES",
	}
	for _, query := range queries {
		if err := s.authorizeQuery(auditor, query); err == nil {
			t.Errorf("%s succeeded without SHOW INDEX privilege", query)
		}
	}
	if _, handled, err := s.executeAdminQueryWithParams(admin, "CREATE ROLE index_auditor", nil); err != nil || !handled {
		t.Fatalf("create index auditor role: handled=%v err=%v", handled, err)
	}
	if _, handled, err := s.executeAdminQueryWithParams(admin, "GRANT SHOW INDEX ON DATABASE neo4j TO index_auditor", nil); err != nil || !handled {
		t.Fatalf("grant SHOW INDEX: handled=%v err=%v", handled, err)
	}
	for _, query := range queries {
		if err := s.authorizeQuery(auditor, query); err != nil {
			t.Errorf("%s rejected despite SHOW INDEX privilege: %v", query, err)
		}
	}
}

func TestFilteredShowConstraintCommandsUseShowConstraintPrivilege(t *testing.T) {
	d, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	s := NewServerWithUsers(d, "neo4j", map[string]User{
		"admin":              {Password: "secret", Roles: []string{"admin"}},
		"constraint_auditor": {Password: "secret", Roles: []string{"constraint_auditor"}},
	})
	admin := &connState{principal: "admin", roles: []string{"admin"}, database: "neo4j"}
	auditor := &connState{principal: "constraint_auditor", roles: []string{"constraint_auditor"}, database: "neo4j"}
	queries := []string{
		"SHOW NODE KEY CONSTRAINTS",
		"SHOW RELATIONSHIP PROPERTY TYPE CONSTRAINTS YIELD name RETURN name",
		"SHOW PROPERTY EXISTENCE CONSTRAINTS WHERE type = 'NODE_PROPERTY_EXISTENCE'",
	}
	for _, query := range queries {
		if err := s.authorizeQuery(auditor, query); err == nil {
			t.Errorf("%s succeeded without SHOW CONSTRAINT privilege", query)
		}
	}
	if _, handled, err := s.executeAdminQueryWithParams(admin, "CREATE ROLE constraint_auditor", nil); err != nil || !handled {
		t.Fatalf("create constraint auditor role: handled=%v err=%v", handled, err)
	}
	if _, handled, err := s.executeAdminQueryWithParams(admin, "GRANT SHOW CONSTRAINT ON DATABASE neo4j TO constraint_auditor", nil); err != nil || !handled {
		t.Fatalf("grant SHOW CONSTRAINT: handled=%v err=%v", handled, err)
	}
	for _, query := range queries {
		if err := s.authorizeQuery(auditor, query); err != nil {
			t.Errorf("%s rejected despite SHOW CONSTRAINT privilege: %v", query, err)
		}
	}
}
