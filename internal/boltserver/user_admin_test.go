package boltserver

import (
	"bufio"
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/bolt"
	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func TestUserAuthRemovalParsingAndStateHelpers(t *testing.T) {
	parseRemoval := func(t *testing.T, raw string, initial userAlterations) (int, bool, error, userAlterations) {
		t.Helper()
		tokens, err := tokenizeUserOptions(raw)
		if err != nil {
			return 0, false, err, initial
		}
		fields := make([]string, len(tokens))
		for index := range tokens {
			fields[index] = tokens[index].value
		}
		next, matched, err := parseUserAuthRemovalOptions(fields, tokens, 0, &initial)
		return next, matched, err, initial
	}

	for _, test := range []struct {
		query       string
		wantNext    int
		wantAll     bool
		wantRemoved []string
	}{
		{"REMOVE AUTH 'native'", 3, false, []string{"native"}},
		{"REMOVE AUTH PROVIDER 'native'", 4, false, []string{"native"}},
		{"REMOVE AUTH PROVIDERS 'native' SET STATUS ACTIVE", 4, false, []string{"native"}},
		{"REMOVE ALL AUTH", 3, true, nil},
		{"REMOVE ALL AUTH PROVIDERS SET STATUS ACTIVE", 4, true, nil},
	} {
		t.Run(test.query, func(t *testing.T) {
			next, matched, err, got := parseRemoval(t, test.query, userAlterations{})
			if err != nil || !matched || next != test.wantNext || got.removeAllAuth != test.wantAll || !reflect.DeepEqual(got.removeAuth, test.wantRemoved) || !got.setAuth {
				t.Fatalf("parsed removal = next:%d matched:%v state:%#v err:%v", next, matched, got, err)
			}
		})
	}
	for _, raw := range []string{"REMOVE HOME DATABASE", "SET AUTH 'native' { SET PASSWORD 'x' }"} {
		if _, matched, err, _ := parseRemoval(t, raw, userAlterations{}); err != nil || matched {
			t.Errorf("non-removal %q: matched=%v err=%v", raw, matched, err)
		}
	}
	for _, raw := range []string{"REMOVE AUTH", "REMOVE AUTH native", "REMOVE AUTH 'native',"} {
		if _, matched, err, _ := parseRemoval(t, raw, userAlterations{}); !matched || err == nil {
			t.Errorf("malformed removal %q: matched=%v err=%v", raw, matched, err)
		}
	}
	for _, state := range []userAlterations{
		{removeAllAuth: true},
		{removeAuth: []string{"native"}},
	} {
		if _, matched, err, _ := parseRemoval(t, "REMOVE ALL AUTH", state); !matched || err == nil {
			t.Errorf("duplicate removal with state %#v: matched=%v err=%v", state, matched, err)
		}
	}
	if _, matched, err := parseUserAuthRemovalOptions(nil, nil, -1, &userAlterations{}); err != nil || matched {
		t.Fatalf("invalid parser position: matched=%v err=%v", matched, err)
	}
	if _, matched, err, _ := parseRemoval(t, "REMOVE ALL AUTH", userAlterations{removeAuth: []string{"native"}}); !matched || err == nil {
		t.Fatalf("REMOVE ALL after a named removal: matched=%v err=%v", matched, err)
	}

	for _, test := range []struct {
		name    string
		user    User
		changes userAlterations
		wantErr bool
	}{
		{"matching native removal plus replacement", User{}, userAlterations{removeAuth: []string{"native"}, authProviderSet: true}, false},
		{"matching case-insensitive OIDC removal", User{AuthProvider: "OIDC"}, userAlterations{removeAuth: []string{"oidc"}, password: stringPointer("next")}, false},
		{"non-matching provider", User{AuthProvider: "oidc"}, userAlterations{removeAuth: []string{"native"}, password: stringPointer("next")}, true},
		{"one missing provider in list", User{AuthProvider: "native"}, userAlterations{removeAuth: []string{"native", "oidc"}, password: stringPointer("next")}, true},
		{"remove all without replacement", User{}, userAlterations{removeAllAuth: true}, true},
		{"remove all with native password", User{}, userAlterations{removeAllAuth: true, password: stringPointer("next")}, false},
		{"no auth removal", User{}, userAlterations{}, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := validateUserAuthRemoval(test.name, test.user, test.changes)
			if (err != nil) != test.wantErr {
				t.Fatalf("validate auth removal error = %v, wantErr=%v", err, test.wantErr)
			}
		})
	}

	var nilUser *User
	applyUserAuthChanges(nilUser, userAlterations{password: stringPointer("ignored")})
	user := User{Password: "legacy", AuthProvider: "oidc", AuthProviderID: "old", PasswordHash: "old-hash", PasswordSalt: "old-salt"}
	applyUserAuthChanges(&user, userAlterations{password: stringPointer("native-secret")})
	if !userHasAuthProvider(user, "native") || user.Password != "" || !verifyPassword(user, "native-secret") {
		t.Fatalf("native auth application = %#v", user)
	}
	applyUserAuthChanges(&user, userAlterations{authProviderSet: true, authProvider: "OIDC:work", authProviderID: "subject-1"})
	if !userHasAuthProvider(user, "oidc:work") || !userHasAuthProvider(user, "native") || !verifyPassword(user, "native-secret") || user.Password != "" {
		t.Fatalf("OIDC auth application = %#v", user)
	}
	applyUserAuthChanges(&user, userAlterations{authProviderSet: true, authProvider: "native"})
	if !userHasAuthProvider(user, "native") || !userHasAuthProvider(user, "oidc:work") {
		t.Fatalf("native provider selection = %#v", user)
	}
}

func TestMultiProviderUserAuthLifecycle(t *testing.T) {
	changes, err := parseAlterUserOptions("SET AUTH 'oidc:work' { SET ID 'work-subject' } SET AUTH 'oidc:personal' { SET ID 'personal-subject' } SET AUTH 'native' { SET PASSWORD 'local-secret' }", nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(changes.setAuthProviders) != 3 || changes.password == nil || *changes.password != "local-secret" {
		t.Fatalf("parsed authentication providers = %#v", changes)
	}
	user := User{}
	applyUserAuthChanges(&user, changes)
	if !verifyPassword(user, "local-secret") || !userHasAuthProvider(user, "oidc:work") || !userHasAuthProvider(user, "oidc:personal") {
		t.Fatalf("multiple provider setup = %#v", user)
	}
	if err := validateUserAuthRemoval("alice", user, userAlterations{removeAuth: []string{"oidc:work"}, setAuthProviders: []UserAuthProvider{{Name: "oidc:work", ID: "replacement"}}}); err != nil {
		t.Fatalf("replace one configured provider: %v", err)
	}
	applyUserAuthChanges(&user, userAlterations{removeAuth: []string{"oidc:work"}, setAuthProviders: []UserAuthProvider{{Name: "oidc:work", ID: "replacement"}}})
	if !verifyPassword(user, "local-secret") || !containsAuthProvider(authProvidersForUser(user), "oidc:personal") || !containsAuthProvider(authProvidersForUser(user), "oidc:work") {
		t.Fatalf("selective provider replacement = %#v", user)
	}
	if _, err := parseAlterUserOptions("SET AUTH 'oidc:work' { SET ID 'a' } SET AUTH 'oidc:work' { SET ID 'b' }", nil); err == nil {
		t.Fatal("duplicate provider configuration was accepted")
	}
	applyUserAuthChanges(&user, userAlterations{setAuthProviders: []UserAuthProvider{{Name: "unsupported-provider"}}})
	if userHasAuthProvider(user, "unsupported-provider") {
		t.Fatal("unsupported provider bypassed parser validation")
	}
}

func TestExtractMultipleOIDCUserAuthValidatesSubjectsAndDuplicates(t *testing.T) {
	providers, remaining, err := extractOIDCUserAuth("SET AUTH 'oidc:work' { SET ID 'work' } SET AUTH 'oidc:personal' { SET ID 'personal' } SET STATUS ACTIVE")
	if err != nil || len(providers) != 2 || remaining != "SET STATUS ACTIVE" {
		t.Fatalf("multiple OIDC extraction = %#v, %q, %v", providers, remaining, err)
	}
	if _, _, err := extractOIDCUserAuth("SET AUTH 'oidc' { SET ID '' }"); err == nil {
		t.Fatal("empty OIDC subject was accepted")
	}
	if _, _, err := extractOIDCUserAuth("SET AUTH 'oidc:work' { SET ID 'one' } SET AUTH 'OIDC:WORK' { SET ID 'two' }"); err == nil {
		t.Fatal("duplicate OIDC provider was accepted")
	}
}

func TestParseAlterUserAuthOptionSyntaxAndState(t *testing.T) {
	parse := func(raw string, start int, changes *userAlterations) (int, bool, error) {
		tokens, err := tokenizeUserOptions(raw)
		if err != nil {
			return start, false, err
		}
		fields := make([]string, len(tokens))
		for index, token := range tokens {
			fields[index] = token.value
		}
		return parseAlterUserAuthOption(fields, tokens, start, changes)
	}
	for _, tc := range []struct {
		name    string
		query   string
		start   int
		changes *userAlterations
		matched bool
		wantErr bool
	}{
		{name: "nil state", query: "SET AUTH 'oidc' { SET ID 'id' }", start: 0, matched: false},
		{name: "invalid start", query: "SET AUTH 'oidc' { SET ID 'id' }", start: -1, changes: &userAlterations{}, matched: false},
		{name: "short fields", query: "SET", start: 0, changes: &userAlterations{}, matched: false},
		{name: "non auth clause", query: "SET STATUS ACTIVE", start: 0, changes: &userAlterations{}, matched: false},
		{name: "provider must be quoted", query: "SET AUTH native { SET PASSWORD 'x' }", start: 0, changes: &userAlterations{}, matched: true, wantErr: true},
		{name: "configuration must be braced", query: "SET AUTH 'oidc' SET ID 'x'", start: 0, changes: &userAlterations{}, matched: true, wantErr: true},
		{name: "oidc requires set id", query: "SET AUTH 'oidc' { }", start: 0, changes: &userAlterations{}, matched: true, wantErr: true},
		{name: "oidc id must be quoted", query: "SET AUTH 'oidc' { SET ID subject }", start: 0, changes: &userAlterations{}, matched: true, wantErr: true},
		{name: "native requires password", query: "SET AUTH 'native' { }", start: 0, changes: &userAlterations{}, matched: true, wantErr: true},
		{name: "native password must be quoted", query: "SET AUTH 'native' { SET PASSWORD x }", start: 0, changes: &userAlterations{}, matched: true, wantErr: true},
		{name: "unsupported provider", query: "SET AUTH 'saml' { SET ID 'x' }", start: 0, changes: &userAlterations{}, matched: true, wantErr: true},
		{name: "unsupported provider option", query: "SET AUTH 'oidc' { SET ID 'x' SET EXTRA 'y' }", start: 0, changes: &userAlterations{}, matched: true, wantErr: true},
		{name: "duplicate native provider", query: "SET AUTH 'native' { SET PASSWORD 'x' }", start: 0, changes: &userAlterations{password: stringPointer("existing")}, matched: true, wantErr: true},
		{name: "duplicate password change", query: "SET AUTH 'native' { SET PASSWORD 'x' CHANGE REQUIRED }", start: 0, changes: &userAlterations{changeRequired: boolPointer(false)}, matched: true, wantErr: true},
		{name: "bad password change", query: "SET AUTH 'native' { SET PASSWORD 'x' CHANGE SOMETIMES }", start: 0, changes: &userAlterations{}, matched: true, wantErr: true},
		{name: "duplicate OIDC provider", query: "SET AUTH 'oidc' { SET ID 'x' }", start: 0, changes: &userAlterations{setAuthProviders: []UserAuthProvider{{Name: "OIDC"}}}, matched: true, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, matched, err := parse(tc.query, tc.start, tc.changes)
			if matched != tc.matched || (err != nil) != tc.wantErr {
				t.Fatalf("parse result matched=%v err=%v; want matched=%v wantErr=%v", matched, err, tc.matched, tc.wantErr)
			}
		})
	}
	changes := userAlterations{}
	next, matched, err := parse("SET AUTH 'oidc:work' { SET ID 'subject' }", 0, &changes)
	if err != nil || !matched || next != 8 || len(changes.setAuthProviders) != 1 || changes.setAuthProviders[0].ID != "subject" {
		t.Fatalf("valid OIDC option next=%d matched=%v changes=%#v err=%v", next, matched, changes, err)
	}
	changes = userAlterations{}
	next, matched, err = parse("SET AUTH 'native' { SET PASSWORD 'secret' SET PASSWORD CHANGE NOT REQUIRED }", 0, &changes)
	if err != nil || !matched || next == 0 || changes.password == nil || *changes.password != "secret" || changes.passwordsPrivilege || changes.changeRequired == nil || *changes.changeRequired {
		t.Fatalf("valid native option next=%d matched=%v changes=%#v err=%v", next, matched, changes, err)
	}
}

func TestAuthProviderCompatibilityMirrorClearingAndOIDCName(t *testing.T) {
	setUserAuthProviders(nil, []UserAuthProvider{{Name: "native"}})
	user := User{AuthProvider: "oidc", AuthProviderID: "old"}
	setUserAuthProviders(&user, []UserAuthProvider{{Name: "oidc:work", ID: "subject"}})
	if user.AuthProvider != "work" || user.AuthProviderID != "subject" || len(authProvidersForUser(user)) != 1 || authProvidersForUser(user)[0].Name != "oidc:work" {
		t.Fatalf("legacy OIDC mirror = %#v", user)
	}
	setUserAuthProviders(&user, nil)
	if user.AuthProvider != "" || user.AuthProviderID != "" || len(user.AuthProviders) != 0 {
		t.Fatalf("cleared provider mirror = %#v", user)
	}
}

func TestVerifyPasswordRejectsMalformedHashAndNonNativeProvider(t *testing.T) {
	if verifyPassword(User{AuthProvider: "oidc", Password: "secret"}, "secret") {
		t.Fatal("OIDC-only account accepted native password authentication")
	}
	if verifyPassword(User{AuthProvider: "native", PasswordHash: "not-hex", PasswordSalt: "00"}, "secret") {
		t.Fatal("malformed stored password hash was accepted")
	}
	if verifyPassword(User{AuthProvider: "native", PasswordHash: "00", PasswordSalt: "not-hex"}, "secret") {
		t.Fatal("malformed stored password salt was accepted")
	}
}

func TestMultiProviderUserAuthAdminAndPersistence(t *testing.T) {
	manager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	server := NewServerWithManagerUsers(manager, "neo4j", map[string]User{"admin": {Password: "admin", Roles: []string{"admin"}}})
	admin := &connState{principal: "admin", roles: []string{"admin"}}
	query := "CREATE USER multi SET AUTH 'oidc:work' { SET ID 'work-subject' } SET AUTH 'oidc:personal' { SET ID 'personal-subject' } SET AUTH 'native' { SET PASSWORD 'local-secret' }"
	if _, handled, err := server.executeAdminQueryWithParams(admin, query, nil); err != nil || !handled {
		t.Fatalf("CREATE USER with multiple providers: handled=%v err=%v", handled, err)
	}
	user, ok := server.lookupUser("multi")
	if !ok || !verifyPassword(user, "local-secret") || len(authProvidersForUser(user)) != 3 {
		t.Fatalf("persisted user providers = %#v exists=%v", user, ok)
	}
	for provider, subject := range map[string]string{"work": "work-subject", "personal": "personal-subject"} {
		name, _, matched := server.lookupOIDCUser(provider, subject, nil)
		if !matched || name != "multi" {
			t.Errorf("OIDC provider %q subject %q match = %q, %v", provider, subject, name, matched)
		}
	}
	rows := server.showUsersWithOptions(false, false, true)
	var providers []string
	for _, row := range rows.Rows {
		if row[0] == "multi" {
			providers = append(providers, row[5].(string))
		}
	}
	if !reflect.DeepEqual(providers, []string{"oidc:work", "oidc:personal", "native"}) {
		t.Fatalf("SHOW USERS WITH AUTH providers = %#v", providers)
	}
	reopened := NewServerWithManagerUsers(manager, "neo4j", nil)
	user, ok = reopened.lookupUser("multi")
	if !ok || !verifyPassword(user, "local-secret") || len(authProvidersForUser(user)) != 3 {
		t.Fatalf("reloaded provider catalog = %#v exists=%v", user, ok)
	}
	if _, handled, err := reopened.executeAdminQueryWithParams(admin, "ALTER USER multi REMOVE AUTH 'oidc:work'", nil); err != nil || !handled {
		t.Fatalf("REMOVE AUTH for one provider: handled=%v err=%v", handled, err)
	}
	user, _ = reopened.lookupUser("multi")
	if !verifyPassword(user, "local-secret") || !userHasAuthProvider(user, "oidc:personal") || userHasAuthProvider(user, "oidc:work") {
		t.Fatalf("selective auth provider removal = %#v", user)
	}
}

func TestCreateUserExistingCatalogAndSingleFileHomeBranches(t *testing.T) {
	server := &Server{users: map[string]User{"alice": {Password: "existing", AuthProvider: "native"}}}
	if _, handled, err := server.createUser(false, "alice", true, "ignored", nil, false, "", nil, []UserAuthProvider{{Name: "native"}}); err != nil || !handled {
		t.Fatalf("CREATE USER IF NOT EXISTS existing user: handled=%v err=%v", handled, err)
	}
	if user, _ := server.lookupUser("alice"); user.Password != "existing" {
		t.Fatalf("IF NOT EXISTS changed the existing user: %#v", user)
	}
	if _, handled, err := server.createUser(false, "alice", false, "ignored", nil, false, "", nil, []UserAuthProvider{{Name: "native"}}); err == nil || !handled {
		t.Fatalf("duplicate user creation: handled=%v err=%v", handled, err)
	}
	if _, handled, err := server.createUser(true, "alice", false, "new-password", nil, false, "", nil, []UserAuthProvider{{Name: "native"}}); err != nil || !handled {
		t.Fatalf("replace existing user: handled=%v err=%v", handled, err)
	}
	if user, _ := server.lookupUser("alice"); !verifyPassword(user, "new-password") {
		t.Fatalf("replacement credentials were not installed: %#v", user)
	}
	if _, handled, err := (&Server{}).createUser(false, "invalid-home", false, "", nil, false, "reports", nil, []UserAuthProvider{{Name: "oidc", ID: "subject"}}); err == nil || !handled {
		t.Fatalf("unmanaged home database was accepted: handled=%v err=%v", handled, err)
	}
	manager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	managed := &Server{manager: manager}
	if _, handled, err := managed.createUser(false, "invalid-managed-home", false, "", nil, false, "reports", nil, []UserAuthProvider{{Name: "oidc", ID: "subject"}}); err == nil || !handled {
		t.Fatalf("unknown managed home database was accepted: handled=%v err=%v", handled, err)
	}
	standalone := &Server{}
	if _, handled, err := standalone.createUser(false, "standalone-home", false, "", nil, false, "neo4j", nil, []UserAuthProvider{{Name: "oidc", ID: "subject"}}); err != nil || !handled {
		t.Fatalf("default single-file home database: handled=%v err=%v", handled, err)
	}
	if user, ok := standalone.lookupUser("standalone-home"); !ok || user.HomeDatabase != "neo4j" {
		t.Fatalf("standalone home assignment = %#v exists=%v", user, ok)
	}
}

func stringPointer(value string) *string { return &value }

func TestCanShowUserMetadataRequiresGrantAndHonorsDeny(t *testing.T) {
	server := &Server{rolePrivileges: map[string][]Privilege{"reader": {}}}
	if server.canShowUserMetadata(nil) {
		t.Fatal("nil requester unexpectedly has user-metadata visibility")
	}
	requester := &connState{principal: "alice", roles: []string{"reader"}}
	if server.canShowUserMetadata(requester) {
		t.Fatal("user-metadata visibility was granted without SHOW USER METADATA")
	}
	server.rolePrivileges["reader"] = []Privilege{{Effect: "GRANT", Scope: "DBMS", Action: "SHOW USER METADATA"}}
	if !server.canShowUserMetadata(requester) {
		t.Fatal("SHOW USER METADATA grant did not enable metadata visibility")
	}
	server.rolePrivileges["reader"] = append(server.rolePrivileges["reader"], Privilege{Effect: "DENY", Scope: "DBMS", Action: "SHOW USER METADATA"})
	if server.canShowUserMetadata(requester) {
		t.Fatal("DENY SHOW USER METADATA did not override grant")
	}
}

func TestUnfilteredPatternPrivilegeSelectorsAreAcceptedAndEnforced(t *testing.T) {
	d, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := d.Query(`CREATE (:Person {name: 'Ada'})-[:KNOWS]->(:Person {name: 'Grace'}), (:Company {name: 'Acme'})`); err != nil {
		t.Fatal(err)
	}
	s := NewServerWithUsers(d, "neo4j", map[string]User{
		"admin": {Password: "secret", Roles: []string{"admin"}},
		"alice": {Password: "secret", Roles: []string{"pattern_reader"}},
	})
	admin := &connState{principal: "admin", roles: []string{"admin"}, database: "neo4j"}
	alice := &connState{principal: "alice", roles: []string{"pattern_reader"}, database: "neo4j"}
	for _, statement := range []string{
		"CREATE ROLE pattern_reader",
		"GRANT MATCH ON GRAPH neo4j FOR (n:Person) TO pattern_reader",
		"GRANT TRAVERSE ON GRAPH neo4j FOR ()-[r:KNOWS]-() TO pattern_reader",
	} {
		if _, handled, err := s.executeAdminQueryWithParams(admin, statement, nil); err != nil || !handled {
			t.Fatalf("admin statement %q: handled=%v err=%v", statement, handled, err)
		}
	}
	for _, test := range []struct {
		element string
		want    bool
	}{{element: "Person", want: true}, {element: "Company", want: false}} {
		granted, denied := s.rolePrivilegeFlagsForUser(alice.roles, alice.principal, "neo4j", privilegeRequirement{
			Scope: "GRAPH", Action: "MATCH", EntityKind: "NODE", Element: test.element,
		})
		if denied || granted != test.want {
			t.Errorf("unfiltered node-pattern privilege for %s: granted=%v denied=%v, want granted=%v", test.element, granted, denied, test.want)
		}
	}
	for _, test := range []struct {
		element string
		want    bool
	}{{element: "KNOWS", want: true}, {element: "WORKS_AT", want: false}} {
		granted, denied := s.rolePrivilegeFlagsForUser(alice.roles, alice.principal, "neo4j", privilegeRequirement{
			Scope: "GRAPH", Action: "TRAVERSE", EntityKind: "RELATIONSHIP", Element: test.element,
		})
		if denied || granted != test.want {
			t.Errorf("unfiltered relationship-pattern privilege for %s: granted=%v denied=%v, want granted=%v", test.element, granted, denied, test.want)
		}
	}
	shown, handled, err := s.executeAdminQueryWithParams(admin, "SHOW ROLE pattern_reader PRIVILEGES AS COMMANDS", nil)
	if err != nil || !handled || shown.RowCount() != 2 || shown.Rows[0][0] != "GRANT MATCH ON GRAPH neo4j NODE Person TO pattern_reader" || shown.Rows[1][0] != "GRANT TRAVERSE ON GRAPH neo4j RELATIONSHIP KNOWS TO pattern_reader" {
		t.Fatalf("unfiltered pattern privilege round trip=%#v handled=%v err=%v", shown, handled, err)
	}
}

func TestPluralGraphPrivilegeSelectorsRoundTripAndEnforce(t *testing.T) {
	d, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	s := NewServerWithUsers(d, "neo4j", map[string]User{
		"admin": {Password: "secret", Roles: []string{"admin"}},
		"alice": {Password: "secret", Roles: []string{"analyst"}},
	})
	admin := &connState{principal: "admin", roles: []string{"admin"}, database: "neo4j"}
	if _, handled, err := s.executeAdminQueryWithParams(admin, "CREATE ROLE analyst", nil); err != nil || !handled {
		t.Fatalf("CREATE ROLE analyst: handled=%v err=%v", handled, err)
	}

	grant := "GRANT READ {name} ON GRAPHS neo4j, analytics NODES Person TO analyst"
	if _, handled, err := s.executeAdminQueryWithParams(admin, grant, nil); err != nil || !handled {
		t.Fatalf("plural graph grant: handled=%v err=%v", handled, err)
	}
	for _, test := range []struct {
		graph    string
		action   string
		property string
		want     bool
	}{
		{graph: "neo4j", action: "READ", property: "name", want: true},
		{graph: "analytics", action: "READ", property: "name", want: true},
		{graph: "other", action: "READ", property: "name", want: false},
		{graph: "neo4j", action: "READ", property: "secret", want: false},
	} {
		granted, denied := s.rolePrivilegeFlagsForUser([]string{"analyst"}, "alice", test.graph, privilegeRequirement{
			Scope: "GRAPH", Action: test.action, EntityKind: "NODE", Element: "Person", Property: test.property,
		})
		if denied || granted != test.want {
			t.Errorf("plural graph privilege on %s for %s.%s = granted:%v denied:%v, want granted:%v",
				test.graph, test.action, test.property, granted, denied, test.want)
		}
	}

	shown, handled, err := s.executeAdminQueryWithParams(admin, "SHOW ROLE analyst PRIVILEGES AS COMMANDS", nil)
	if err != nil || !handled || shown.RowCount() != 1 {
		t.Fatalf("SHOW ROLE analyst PRIVILEGES AS COMMANDS = %#v handled=%v err=%v", shown, handled, err)
	}
	command, _ := shown.Rows[0][0].(string)
	if !strings.Contains(command, "ON GRAPHS analytics, neo4j NODE Person") {
		t.Fatalf("plural graph grant did not round-trip both canonical graph names: %q", command)
	}

	revoke := "REVOKE GRANT READ {name} ON GRAPHS neo4j, analytics NODES Person FROM analyst"
	if _, handled, err := s.executeAdminQueryWithParams(admin, revoke, nil); err != nil || !handled {
		t.Fatalf("plural graph revoke: handled=%v err=%v", handled, err)
	}
	for _, graphName := range []string{"neo4j", "analytics"} {
		granted, denied := s.rolePrivilegeFlagsForUser([]string{"analyst"}, "alice", graphName, privilegeRequirement{
			Scope: "GRAPH", Action: "READ", EntityKind: "NODE", Element: "Person", Property: "name",
		})
		if granted || denied {
			t.Errorf("plural graph revoke left privilege on %s: granted=%v denied=%v", graphName, granted, denied)
		}
	}

	before := append([]Privilege(nil), s.rolePrivileges["analyst"]...)
	if _, handled, err := s.executeAdminQueryWithParams(admin, "GRANT MATCH ON GRAPHS *, neo4j NODES Person TO analyst", nil); err == nil || !handled {
		t.Fatalf("wildcard-plus-named graph selector should be rejected: handled=%v err=%v", handled, err)
	}
	if len(s.rolePrivileges["analyst"]) != len(before) || (len(before) > 0 && !reflect.DeepEqual(s.rolePrivileges["analyst"], before)) {
		t.Fatalf("rejected wildcard-plus-named selector mutated privileges: %#v, before %#v", s.rolePrivileges["analyst"], before)
	}
}

func TestPluralDatabasePrivilegeSelectorsRoundTripAndEnforce(t *testing.T) {
	d, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	s := NewServerWithUsers(d, "neo4j", map[string]User{
		"admin": {Password: "secret", Roles: []string{"admin"}},
		"alice": {Password: "secret", Roles: []string{"analyst"}},
	})
	admin := &connState{principal: "admin", roles: []string{"admin"}, database: "neo4j"}
	if _, handled, err := s.executeAdminQueryWithParams(admin, "CREATE ROLE analyst", nil); err != nil || !handled {
		t.Fatalf("CREATE ROLE analyst: handled=%v err=%v", handled, err)
	}
	grant := "GRANT ACCESS ON DATABASES neo4j, analytics TO analyst"
	if _, handled, err := s.executeAdminQueryWithParams(admin, grant, nil); err != nil || !handled {
		t.Fatalf("plural database grant: handled=%v err=%v", handled, err)
	}
	for _, database := range []string{"neo4j", "analytics"} {
		granted, denied := s.rolePrivilegeFlagsForUser([]string{"analyst"}, "alice", database, privilegeRequirement{
			Scope: "DATABASE", Action: "ACCESS",
		})
		if !granted || denied {
			t.Errorf("plural database grant on %s = granted:%v denied:%v", database, granted, denied)
		}
	}
	if granted, denied := s.rolePrivilegeFlagsForUser([]string{"analyst"}, "alice", "other", privilegeRequirement{
		Scope: "DATABASE", Action: "ACCESS",
	}); granted || denied {
		t.Fatalf("plural database grant leaked to other: granted=%v denied=%v", granted, denied)
	}
	shown, handled, err := s.executeAdminQueryWithParams(admin, "SHOW ROLE analyst PRIVILEGES AS COMMANDS", nil)
	if err != nil || !handled || shown.RowCount() != 1 {
		t.Fatalf("SHOW ROLE analyst PRIVILEGES AS COMMANDS = %#v handled=%v err=%v", shown, handled, err)
	}
	command, _ := shown.Rows[0][0].(string)
	if !strings.Contains(command, "ON DATABASES analytics, neo4j") {
		t.Fatalf("plural database grant did not round-trip canonical database names: %q", command)
	}
	revoke := "REVOKE GRANT ACCESS ON DATABASES neo4j, analytics FROM analyst"
	if _, handled, err := s.executeAdminQueryWithParams(admin, revoke, nil); err != nil || !handled {
		t.Fatalf("plural database revoke: handled=%v err=%v", handled, err)
	}
	for _, database := range []string{"neo4j", "analytics"} {
		granted, denied := s.rolePrivilegeFlagsForUser([]string{"analyst"}, "alice", database, privilegeRequirement{
			Scope: "DATABASE", Action: "ACCESS",
		})
		if database == "analytics" && (granted || denied) {
			t.Errorf("plural database revoke left privilege on %s: granted=%v denied=%v", database, granted, denied)
		}
	}
	if privileges := s.rolePrivileges["analyst"]; len(privileges) != 0 {
		t.Fatalf("plural database revoke left explicit role privileges: %#v", privileges)
	}
}

func TestConjunctiveLabelExpressionPrivilegeSelectorIsEnforced(t *testing.T) {
	d, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := d.Query(`CREATE (:Person:Employee {name: 'Ada', active: true}), (:Person:Employee {name: 'Kim', active: false}), (:Person:Employee:Contractor {name: 'Hal', active: true}), (:Person {name: 'Lin', active: true})`); err != nil {
		t.Fatal(err)
	}
	s := NewServerWithUsers(d, "neo4j", map[string]User{
		"admin": {Password: "secret", Roles: []string{"admin"}},
		"alice": {Password: "secret", Roles: []string{"analyst"}},
	})
	admin := &connState{principal: "admin", roles: []string{"admin"}, database: "neo4j"}
	alice := &connState{principal: "alice", roles: []string{"analyst"}, database: "neo4j"}
	for _, command := range []string{
		"CREATE ROLE analyst",
		"GRANT MATCH ON GRAPH neo4j FOR (n:Person&Employee&!Contractor) TO analyst",
		"DENY MATCH ON GRAPH neo4j FOR (n:Person&Employee&!Contractor {active: false}) TO analyst",
	} {
		if _, handled, err := s.executeAdminQueryWithParams(admin, command, nil); err != nil || !handled {
			t.Fatalf("admin command %q: handled=%v err=%v", command, handled, err)
		}
	}
	query := `MATCH (n:Person) RETURN n.name ORDER BY n.name`
	params := cypher.Params{}
	if err := s.authorizeQueryWithParams(alice, query, params); err != nil {
		t.Fatalf("authorize conjunctive-label selector query: %v", err)
	}
	result, err := d.QueryParams(query, params)
	if err != nil || !reflect.DeepEqual(result.Rows, [][]any{{"Ada"}}) {
		t.Fatalf("conjunctive-label GRANT and property-map DENY visible rows=%#v err=%v", result.Rows, err)
	}
	shown, handled, err := s.executeAdminQueryWithParams(admin, "SHOW ROLE analyst PRIVILEGES AS COMMANDS YIELD command RETURN command", nil)
	if err != nil || !handled || !reflect.DeepEqual(shown.Rows, [][]any{{"DENY MATCH ON GRAPH neo4j FOR (n:Person&Employee&!Contractor {active: false}) TO analyst"}, {"GRANT MATCH ON GRAPH neo4j FOR (n:Person&Employee&!Contractor) TO analyst"}}) {
		t.Fatalf("conjunctive-label privilege command round trip=%#v handled=%v err=%v", shown, handled, err)
	}
	reopened := NewServerWithUsers(d, "neo4j", map[string]User{
		"admin": {Password: "secret", Roles: []string{"admin"}},
		"alice": {Password: "secret", Roles: []string{"analyst"}},
	})
	reopenedParams := cypher.Params{}
	if err := reopened.authorizeQueryWithParams(alice, query, reopenedParams); err != nil {
		t.Fatalf("authorize conjunctive-label selector after catalog reload: %v", err)
	}
	reopenedRows, err := d.QueryParams(query, reopenedParams)
	if err != nil || !reflect.DeepEqual(reopenedRows.Rows, [][]any{{"Ada"}}) {
		t.Fatalf("persisted conjunctive-label GRANT/DENY rows=%#v err=%v", reopenedRows.Rows, err)
	}
	revoke := "REVOKE DENY MATCH ON GRAPH neo4j FOR (n:Person&Employee&!Contractor {active: false}) FROM analyst"
	if _, handled, err := reopened.executeAdminQueryWithParams(admin, revoke, nil); err != nil || !handled {
		t.Fatalf("revoke conjunctive-label DENY: handled=%v err=%v", handled, err)
	}
	afterRevokeParams := cypher.Params{}
	if err := reopened.authorizeQueryWithParams(alice, query, afterRevokeParams); err != nil {
		t.Fatalf("authorize after exact conjunctive-label DENY revoke: %v", err)
	}
	afterRevoke, err := d.QueryParams(query, afterRevokeParams)
	if err != nil || !reflect.DeepEqual(afterRevoke.Rows, [][]any{{"Ada"}, {"Kim"}}) {
		t.Fatalf("revoke did not remove only the exact DENY selector: rows=%#v err=%v", afterRevoke.Rows, err)
	}
}

func TestUserAndRoleAdministration(t *testing.T) {
	d, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	s := NewServerWithUsers(d, "neo4j", map[string]User{
		"admin": {Password: "secret", Roles: []string{"admin"}},
	})
	admin := &connState{principal: "admin", roles: []string{"admin"}}
	run := func(query string) *cypher.Result {
		result, handled, err := s.executeAdminQueryWithParams(admin, query, nil)
		if err != nil || !handled {
			t.Fatalf("admin query %q: handled=%v err=%v", query, handled, err)
		}
		return result
	}

	run("CREATE USER alice SET PASSWORD 'password-one' CHANGE REQUIRED")
	run("GRANT ROLE reader TO alice")
	result := run("SHOW USERS")
	if len(result.Rows) != 2 || result.Rows[0][0] != "admin" || result.Rows[1][0] != "alice" {
		t.Fatalf("SHOW USERS rows = %#v", result.Rows)
	}
	filteredUsers := run("SHOW USERS WHERE user = 'alice'")
	if filteredUsers.RowCount() != 1 || filteredUsers.Rows[0][0] != "alice" {
		t.Fatalf("SHOW USERS without YIELD filter = %#v", filteredUsers.Rows)
	}
	filteredUsersOut := run("SHOW USERS WHERE user = 'missing'")
	if filteredUsersOut.RowCount() != 0 {
		t.Fatalf("nonmatching SHOW USERS filter = %#v", filteredUsersOut.Rows)
	}
	if required, ok := result.Rows[1][2].(bool); !ok || !required {
		t.Fatalf("passwordChangeRequired = %#v", result.Rows[1][2])
	}
	current := &connState{principal: "alice", roles: []string{"reader"}}
	currentResult, handled, err := s.executeAdminQueryWithParams(current, "SHOW CURRENT USER", nil)
	if err != nil || !handled || len(currentResult.Rows) != 1 || currentResult.Rows[0][2] != true {
		t.Fatalf("SHOW CURRENT USER passwordChangeRequired = %#v, handled=%v err=%v", currentResult, handled, err)
	}
	projected, handled, err := s.executeAdminQueryWithParams(current, "SHOW CURRENT USER YIELD passwordChangeRequired RETURN passwordChangeRequired", nil)
	if err != nil || !handled || len(projected.Rows) != 1 || projected.Rows[0][0] != true {
		t.Fatalf("SHOW CURRENT USER projection = %#v, handled=%v err=%v", projected, handled, err)
	}
	filteredCurrent, handled, err := s.executeAdminQueryWithParams(current, "SHOW CURRENT USER WHERE user = 'alice'", nil)
	if err != nil || !handled || filteredCurrent.RowCount() != 1 || filteredCurrent.Rows[0][0] != "alice" {
		t.Fatalf("filtered SHOW CURRENT USER = %#v, handled=%v err=%v", filteredCurrent, handled, err)
	}
	filteredOutCurrent, handled, err := s.executeAdminQueryWithParams(current, "SHOW CURRENT USER WHERE user = 'nobody'", nil)
	if err != nil || !handled || filteredOutCurrent.RowCount() != 0 {
		t.Fatalf("nonmatching SHOW CURRENT USER = %#v, handled=%v err=%v", filteredOutCurrent, handled, err)
	}
	if len(result.Columns) != 5 || result.Rows[1][4] != nil {
		t.Fatalf("SHOW USERS home column = %#v, want null Community field", result)
	}
	if _, ok := s.lookupUser("alice"); !ok {
		t.Fatal("created user is not available for authentication")
	}
	run("ALTER USER alice SET PASSWORD 'password-two' CHANGE NOT REQUIRED")
	user, _ := s.lookupUser("alice")
	if user.PasswordChangeRequired || !verifyPassword(user, "password-two") || verifyPassword(user, "password-one") {
		t.Fatal("updated password was not persisted as a valid replacement")
	}
	// Role changes must take effect on an already-open session, not only after
	// a new Bolt HELLO exchange.
	if err := s.authorizeQuery(current, "MATCH (n) RETURN n"); err != nil {
		t.Fatalf("granted reader role was not visible on existing session: %v", err)
	}
	run("ALTER USER alice SET STATUS SUSPENDED")
	user, _ = s.lookupUser("alice")
	if !user.Suspended {
		t.Fatal("user was not suspended")
	}
	if err := s.authorizeQuery(&connState{principal: "alice", roles: []string{"reader"}}, "MATCH (n) RETURN n"); err == nil {
		t.Fatal("suspended user retained access on an existing connection")
	}
	run("ALTER USER alice SET STATUS ACTIVE")
	user, _ = s.lookupUser("alice")
	if user.Suspended {
		t.Fatal("user was not reactivated")
	}
	run("REVOKE ROLE reader FROM alice")
	user, _ = s.lookupUser("alice")
	if len(user.Roles) != 0 {
		t.Fatalf("revoked roles = %#v", user.Roles)
	}
	if err := s.authorizeQuery(current, "MATCH (n) RETURN n"); err == nil {
		t.Fatal("revoked reader role remained effective on existing session")
	}
	run("DROP USER alice")
	if _, ok := s.lookupUser("alice"); ok {
		t.Fatal("dropped user remains in auth catalog")
	}
}

func TestShowUsersWithAuthAndPipeline(t *testing.T) {
	d, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	server := NewServerWithUsers(d, "neo4j", map[string]User{
		"admin":        {Password: "admin secret", Roles: []string{"admin"}},
		"alice":        {Password: "alice secret", Roles: []string{"reader"}, PasswordChangeRequired: true},
		"unconfigured": {Roles: []string{"reader"}},
	})
	admin := &connState{principal: "admin", roles: []string{"admin"}}

	result, handled, err := server.executeAdminQueryWithParams(admin, "SHOW USERS WITH AUTH", nil)
	if err != nil || !handled {
		t.Fatalf("SHOW USERS WITH AUTH: handled=%v err=%v", handled, err)
	}
	wantColumns := []string{"user", "roles", "passwordChangeRequired", "suspended", "home", "provider", "auth"}
	if !reflect.DeepEqual(result.Columns, wantColumns) {
		t.Fatalf("SHOW USERS WITH AUTH columns = %v, want %v", result.Columns, wantColumns)
	}
	if len(result.Rows) != 2 {
		t.Fatalf("SHOW USERS WITH AUTH rows = %#v, want only credential-backed users", result.Rows)
	}
	for _, row := range result.Rows {
		if row[5] != "native" {
			t.Errorf("provider = %#v, want native", row[5])
		}
		auth, ok := row[6].(map[string]any)
		if !ok || auth["password"] != "***" {
			t.Errorf("auth = %#v, want masked native credentials", row[6])
		}
		if strings.Contains(fmt.Sprint(row), "secret") {
			t.Errorf("SHOW USERS WITH AUTH leaked a password: %#v", row)
		}
	}
	if result.Rows[0][0] != "admin" || result.Rows[1][0] != "alice" || result.Rows[1][6].(map[string]any)["changeRequired"] != true {
		t.Fatalf("SHOW USERS WITH AUTH credential rows = %#v", result.Rows)
	}

	projected, handled, err := server.executeAdminQueryWithParams(admin,
		"SHOW USERS WITH AUTH YIELD user, provider, auth WHERE provider = 'native' AND user = 'alice' RETURN user, provider, auth", nil)
	if err != nil || !handled {
		t.Fatalf("SHOW USERS WITH AUTH pipeline: handled=%v err=%v", handled, err)
	}
	if !reflect.DeepEqual(projected.Columns, []string{"user", "provider", "auth"}) || len(projected.Rows) != 1 || projected.Rows[0][0] != "alice" || projected.Rows[0][1] != "native" {
		t.Fatalf("SHOW USERS WITH AUTH pipeline result = %#v", projected)
	}
	projectedAuth, ok := projected.Rows[0][2].(map[string]any)
	if !ok || projectedAuth["password"] != "***" {
		t.Fatalf("projected auth = %#v, want masked password", projected.Rows[0][2])
	}
	filteredWithoutYield, handled, err := server.executeAdminQueryWithParams(admin, "SHOW USERS WITH AUTH WHERE user = 'alice'", nil)
	if err != nil || !handled || filteredWithoutYield.RowCount() != 1 || filteredWithoutYield.Rows[0][0] != "alice" {
		t.Fatalf("SHOW USERS WITH AUTH without YIELD = %#v handled=%v err=%v", filteredWithoutYield, handled, err)
	}
	filteredOut, handled, err := server.executeAdminQueryWithParams(admin, "SHOW USERS WITH AUTH WHERE user = 'missing'", nil)
	if err != nil || !handled || filteredOut.RowCount() != 0 {
		t.Fatalf("nonmatching SHOW USERS WITH AUTH = %#v handled=%v err=%v", filteredOut, handled, err)
	}
}

func TestShowUsersAuthStatusFieldsFollowProviderAndSuspension(t *testing.T) {
	server := &Server{users: map[string]User{
		"external": {
			Roles:          []string{"reader"},
			Suspended:      true,
			AuthProvider:   "oidc:corp",
			AuthProviderID: "external-subject",
		},
		"mixed": {
			Password:               "local-secret",
			Roles:                  []string{"reader"},
			PasswordChangeRequired: true,
			Tags:                   []string{"ops"},
			AuthProviders: []UserAuthProvider{
				{Name: "oidc:corp", ID: "mixed-subject"},
				{Name: "native"},
			},
		},
		"unconfigured": {Roles: []string{"reader"}},
	}}

	plain := server.showUsersWithOptions(false, false, false)
	if len(plain.Rows) != 3 {
		t.Fatalf("SHOW USERS rows = %#v", plain.Rows)
	}
	if got := plain.Rows[0]; got[0] != "external" || got[2] != nil || got[3] != true {
		t.Errorf("SHOW USERS OIDC-only status = %#v, want passwordChangeRequired null and suspended true", got)
	}
	if got := plain.Rows[1]; got[0] != "mixed" || got[2] != true || got[3] != false {
		t.Errorf("SHOW USERS mixed-provider status = %#v, want passwordChangeRequired true and suspended false", got)
	}
	if got := plain.Rows[2]; got[0] != "unconfigured" || got[2] != false {
		t.Errorf("SHOW USERS unconfigured native status = %#v, want passwordChangeRequired false", got)
	}
	redactedTags := server.showUsersWithOptions(true, false, false)
	visibleTags := server.showUsersWithOptions(true, true, false)
	if len(redactedTags.Columns) != 6 || redactedTags.Rows[1][5] != nil {
		t.Errorf("SHOW USERS without metadata privilege = %#v, want null tags", redactedTags)
	}
	if !reflect.DeepEqual(visibleTags.Rows[1][5], []string{"ops"}) {
		t.Errorf("SHOW USERS with metadata privilege tags = %#v, want [ops]", visibleTags.Rows[1][5])
	}

	withAuth := server.showUsersWithOptions(false, false, true)
	if len(withAuth.Rows) != 3 {
		t.Fatalf("SHOW USERS WITH AUTH rows = %#v", withAuth.Rows)
	}
	for _, row := range withAuth.Rows {
		switch row[0] {
		case "external":
			if row[2] != nil || row[3] != true || row[5] != "oidc:corp" {
				t.Errorf("OIDC-only auth row = %#v, want null password-change status and suspended=true", row)
			}
		case "mixed":
			if row[2] != true || row[3] != false {
				t.Errorf("mixed-provider auth row = %#v, want password-change status=true and suspended=false", row)
			}
		default:
			t.Errorf("unexpected SHOW USERS WITH AUTH row: %#v", row)
		}
	}
	withVisibleTags := server.showUsersWithOptions(true, true, true)
	if len(withVisibleTags.Columns) != 8 || !reflect.DeepEqual(withVisibleTags.Rows[1][7], []string{"ops"}) {
		t.Errorf("SHOW USERS WITH AUTH visible tags = %#v, want provider rows with tags", withVisibleTags)
	}
}

func TestShowUsersAsCommandsAuthorizationAndRoundTrip(t *testing.T) {
	d, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	s := NewServerWithUsers(d, "neo4j", map[string]User{
		"admin":  {Password: "admin-secret", Roles: []string{"admin"}},
		"viewer": {Password: "viewer-secret", Roles: []string{"viewer"}},
	})
	admin := &connState{principal: "admin", roles: []string{"admin"}}
	viewer := &connState{principal: "viewer", roles: []string{"viewer"}}
	for _, statement := range []string{
		"CREATE USER alice SET PASSWORD 'alice-secret' CHANGE REQUIRED SET STATUS SUSPENDED SET HOME DATABASE neo4j SET TAGS ['ops', 'on-call']",
		"GRANT ROLE reader TO alice",
	} {
		if _, handled, err := s.executeAdminQueryWithParams(admin, statement, nil); err != nil || !handled {
			t.Fatalf("admin statement %q: handled=%v err=%v", statement, handled, err)
		}
	}
	if err := s.authorizeQuery(viewer, "SHOW USERS AS COMMANDS"); err == nil {
		t.Fatal("SHOW USERS AS COMMANDS succeeded without either required privilege")
	}
	s.rolePrivileges["viewer"] = []Privilege{{Effect: "GRANT", Scope: "DBMS", Action: "SHOW USER"}}
	if err := s.authorizeQuery(viewer, "SHOW USERS AS COMMANDS"); err == nil {
		t.Fatal("SHOW USER alone authorized credential export")
	}
	s.rolePrivileges["viewer"] = append(s.rolePrivileges["viewer"], Privilege{Effect: "GRANT", Scope: "DBMS", Action: "SHOW USER CREDENTIALS"})
	if err := s.authorizeQuery(viewer, "SHOW USERS AS COMMANDS"); err != nil {
		t.Fatalf("both required grants rejected SHOW USERS AS COMMANDS: %v", err)
	}
	s.rolePrivileges["viewer"] = []Privilege{{Effect: "GRANT", Scope: "DBMS", Action: "USER MANAGEMENT"}}
	if err := s.authorizeQuery(viewer, "SHOW USERS AS COMMANDS"); err != nil {
		t.Fatalf("USER MANAGEMENT did not include SHOW USER CREDENTIALS and SHOW USER: %v", err)
	}
	s.rolePrivileges["viewer"] = append(s.rolePrivileges["viewer"], Privilege{Effect: "DENY", Scope: "DBMS", Action: "SHOW USER CREDENTIALS"})
	if err := s.authorizeQuery(viewer, "SHOW USERS AS COMMANDS"); err == nil {
		t.Fatal("DENY SHOW USER CREDENTIALS did not prevent credential export")
	}

	result, handled, err := s.executeAdminQueryWithParams(admin, "SHOW USERS AS COMMANDS", nil)
	if err != nil || !handled || !reflect.DeepEqual(result.Columns, []string{"command"}) || len(result.Rows) != 3 {
		t.Fatalf("SHOW USERS AS COMMANDS result=%#v handled=%v err=%v", result, handled, err)
	}
	commands, handled, err := s.executeAdminQueryWithParams(admin,
		"SHOW USERS AS COMMANDS YIELD user, roles, tags, command WHERE user = 'alice' RETURN command, user, roles, tags", nil)
	if err != nil || !handled || len(commands.Rows) != 1 || commands.Rows[0][1] != "alice" {
		t.Fatalf("SHOW USERS AS COMMANDS pipeline=%#v handled=%v err=%v", commands, handled, err)
	}
	filteredCommands, handled, err := s.executeAdminQueryWithParams(admin, "SHOW USERS AS COMMANDS WHERE command CONTAINS 'alice'", nil)
	if err != nil || !handled || !reflect.DeepEqual(filteredCommands.Columns, []string{"command"}) || filteredCommands.RowCount() != 1 || !strings.Contains(filteredCommands.Rows[0][0].(string), "alice") {
		t.Fatalf("SHOW USERS AS COMMANDS without YIELD = %#v handled=%v err=%v", filteredCommands, handled, err)
	}
	command, _ := commands.Rows[0][0].(string)
	if !strings.Contains(command, "SET ENCRYPTED PASSWORD 'gql2,") || !strings.Contains(command, "SET STATUS SUSPENDED") || !strings.Contains(command, "SET TAGS ['ops', 'on-call']") {
		t.Fatalf("user recreation command omitted encrypted credentials or metadata: %q", command)
	}
	withAuth, handled, err := s.executeAdminQueryWithParams(admin, "SHOW USERS WITH AUTH AS COMMANDS YIELD user, provider, auth WHERE user = 'alice' RETURN provider, auth", nil)
	if err != nil || !handled || len(withAuth.Rows) != 1 || withAuth.Rows[0][0] != "native" || withAuth.Rows[0][1].(map[string]any)["changeRequired"] != true {
		t.Fatalf("SHOW USERS WITH AUTH AS COMMANDS pipeline=%#v handled=%v err=%v", withAuth, handled, err)
	}
	if _, handled, err := s.executeAdminQueryWithParams(admin, "DROP USER alice", nil); err != nil || !handled {
		t.Fatalf("drop original user: handled=%v err=%v", handled, err)
	}
	if _, handled, err := s.executeAdminQueryWithParams(admin, command, nil); err != nil || !handled {
		t.Fatalf("replay exported command %q: handled=%v err=%v", command, handled, err)
	}
	recreated, ok := s.lookupUser("alice")
	if !ok || !verifyPassword(recreated, "alice-secret") || !recreated.PasswordChangeRequired || !recreated.Suspended || recreated.HomeDatabase != "neo4j" || !reflect.DeepEqual(recreated.Tags, []string{"ops", "on-call"}) {
		t.Fatalf("replayed account did not preserve credentials/state: %#v", recreated)
	}
	s.usersMu.Lock()
	s.users["unconfigured"] = User{}
	s.usersMu.Unlock()
	if _, handled, err := s.executeAdminQueryWithParams(admin, "SHOW USERS AS COMMANDS", nil); !handled || err == nil || !strings.Contains(err.Error(), "native credentials are not configured") {
		t.Fatalf("credential export silently omitted an unconfigured user: handled=%v err=%v", handled, err)
	}
}

func TestAuthRuleLifecyclePersistenceAndTagBasedRoleEnforcement(t *testing.T) {
	d, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	server := NewServerWithUsers(d, "neo4j", map[string]User{
		"admin": {Password: "secret", Roles: []string{"admin"}},
		"alice": {Password: "alice-secret"},
		"bob":   {Password: "bob-secret"},
	})
	if err := server.ConfigureABACAuthorizationProviders("native"); err != nil {
		t.Fatal(err)
	}
	admin := &connState{principal: "admin", roles: []string{"admin"}}
	run := func(query string, params cypher.Params) *cypher.Result {
		t.Helper()
		result, handled, err := server.executeAdminQueryWithParams(admin, query, params)
		if err != nil || !handled {
			t.Fatalf("auth administration %q: handled=%v err=%v", query, handled, err)
		}
		return result
	}
	run("CREATE AUTH RULE finance SET CONDITION 'finance' IN abac.native.user_tags() SET ENABLED true", nil)
	run("CREATE ROLE finance_reader", nil)
	run("GRANT ROLE reader TO AUTH RULE finance", nil)
	run("GRANT ROLE finance_reader TO AUTH RULE finance", nil)
	for _, query := range []string{
		"DENY READ ON GRAPH * TO finance_reader",
		"DENY READ ON GRAPH * TO reader",
	} {
		if _, handled, err := server.executeAdminQueryWithParams(admin, query, nil); err == nil || !handled {
			t.Fatalf("auth-rule role anti-escalation accepted %q: handled=%v err=%v", query, handled, err)
		}
	}
	run("CREATE ROLE restricted_role", nil)
	run("DENY READ ON GRAPH * TO restricted_role", nil)
	if _, handled, err := server.executeAdminQueryWithParams(admin, "GRANT ROLE restricted_role TO AUTH RULE finance", nil); err == nil || !handled {
		t.Fatalf("auth rule accepted role with DENY privileges: handled=%v err=%v", handled, err)
	}
	run("ALTER USER alice SET TAGS $tags", cypher.Params{"tags": []any{"finance", "auditor"}})
	lookup := func(server *Server, name string) User {
		t.Helper()
		user, ok := server.lookupUser(name)
		if !ok {
			t.Fatalf("user %q is missing", name)
		}
		return user
	}
	if roles := lookup(server, "alice").Roles; !reflect.DeepEqual(roles, []string{"reader", "finance_reader"}) {
		t.Fatalf("tag-matching auth rule did not assign reader role: %#v", roles)
	}
	if roles := lookup(server, "bob").Roles; len(roles) != 0 {
		t.Fatalf("auth rule assigned a role to an untagged user: %#v", roles)
	}
	listed := run("SHOW USERS YIELD user, tags RETURN user, tags", nil)
	if !reflect.DeepEqual(listed.Columns, []string{"user", "tags"}) || !reflect.DeepEqual(listed.Rows[0], []any{"admin", []string(nil)}) {
		found := false
		for _, row := range listed.Rows {
			if row[0] == "alice" && reflect.DeepEqual(row[1], []string{"finance", "auditor"}) {
				found = true
			}
		}
		if !found {
			t.Fatalf("SHOW USERS did not expose persisted tags: %#v", listed.Rows)
		}
	}
	alice := &connState{principal: "alice", database: "neo4j"}
	if err := server.authorizeQuery(alice, "SHOW INDEXES"); err != nil {
		t.Fatalf("tag-matched reader role did not authorize SHOW INDEXES: %v", err)
	}
	bob := &connState{principal: "bob", database: "neo4j"}
	if err := server.authorizeQuery(bob, "SHOW INDEXES"); err == nil {
		t.Fatal("untagged user unexpectedly gained access to SHOW INDEXES")
	}
	show := run("SHOW AUTH RULES YIELD name, condition, enabled, roles RETURN name, enabled, roles", nil)
	if show.RowCount() != 1 || show.Rows[0][0] != "finance" || show.Rows[0][1] != true || !reflect.DeepEqual(show.Rows[0][2], []string{"finance_reader", "reader"}) {
		t.Fatalf("SHOW AUTH RULES projection = %#v", show.Rows)
	}
	run("CREATE ROLE rule_inspector", nil)
	run("GRANT SHOW AUTH RULE ON DBMS TO rule_inspector", nil)
	run("GRANT SHOW USER ON DBMS TO rule_inspector", nil)
	inspector := &connState{principal: "bob", roles: []string{"rule_inspector"}}
	redacted, handled, err := server.executeAdminQueryWithParams(inspector, "SHOW AUTH RULES YIELD roles RETURN roles", nil)
	if err != nil || !handled || redacted.RowCount() != 1 || redacted.Rows[0][0] != nil {
		t.Fatalf("SHOW AUTH RULES exposed roles without SHOW ROLE: %#v handled=%v err=%v", redacted, handled, err)
	}
	redactedUsers, handled, err := server.executeAdminQueryWithParams(inspector, "SHOW USERS YIELD user, tags WHERE user = 'alice' RETURN tags", nil)
	if err != nil || !handled || redactedUsers.RowCount() != 1 || redactedUsers.Rows[0][0] != nil {
		t.Fatalf("SHOW USERS exposed tags without SHOW USER METADATA: %#v handled=%v err=%v", redactedUsers, handled, err)
	}
	run("GRANT USER METADATA MANAGEMENT ON DBMS TO rule_inspector", nil)
	visibleUsers, handled, err := server.executeAdminQueryWithParams(inspector, "SHOW USERS YIELD user, tags WHERE user = 'alice' RETURN tags", nil)
	if err != nil || !handled || visibleUsers.RowCount() != 1 || !reflect.DeepEqual(visibleUsers.Rows[0][0], []string{"finance", "auditor"}) {
		t.Fatalf("SHOW USERS did not reveal tags with USER METADATA MANAGEMENT: %#v handled=%v err=%v", visibleUsers, handled, err)
	}
	run("GRANT SHOW ROLE ON DBMS TO rule_inspector", nil)
	visible, handled, err := server.executeAdminQueryWithParams(inspector, "SHOW AUTH RULES YIELD roles RETURN roles", nil)
	if err != nil || !handled || visible.RowCount() != 1 || !reflect.DeepEqual(visible.Rows[0][0], []string{"finance_reader", "reader"}) {
		t.Fatalf("SHOW AUTH RULES did not expose roles with SHOW ROLE: %#v handled=%v err=%v", visible, handled, err)
	}
	run("CREATE AUTH RULE regional SET CONDITION 'regional' IN abac.native.user_tags()", nil)
	run("GRANT ROLES reader, finance_reader TO AUTH RULES finance, regional", nil)
	if got := server.authRules["regional"].Roles; !reflect.DeepEqual(got, []string{"reader", "finance_reader"}) {
		t.Fatalf("multi-role/multi-rule GRANT roles=%#v", got)
	}
	run("REVOKE ROLES reader, finance_reader FROM AUTH RULES finance, regional", nil)
	if len(server.authRules["regional"].Roles) != 0 || len(server.authRules["finance"].Roles) != 0 {
		t.Fatalf("multi-role/multi-rule REVOKE left assignments: finance=%#v regional=%#v", server.authRules["finance"].Roles, server.authRules["regional"].Roles)
	}
	run("GRANT ROLE reader TO AUTH RULE finance", nil)
	run("GRANT ROLE finance_reader TO AUTH RULE finance", nil)
	run("DROP AUTH RULE regional", nil)
	run("ALTER AUTH RULE finance SET ENABLED false", nil)
	if roles := lookup(server, "alice").Roles; len(roles) != 0 {
		t.Fatalf("disabled auth rule still assigned roles: %#v", roles)
	}
	run("ALTER AUTH RULE finance SET ENABLED true SET CONDITION 'auditor' IN abac.native.user_tags()", nil)
	if roles := lookup(server, "alice").Roles; !reflect.DeepEqual(roles, []string{"reader", "finance_reader"}) {
		t.Fatalf("altered auth rule did not refresh role assignment: %#v", roles)
	}

	reopened := NewServerWithUsers(d, "neo4j", map[string]User{"admin": {Roles: []string{"admin"}}})
	if err := reopened.ConfigureABACAuthorizationProviders("native"); err != nil {
		t.Fatal(err)
	}
	if roles := lookup(reopened, "alice").Roles; !reflect.DeepEqual(roles, []string{"reader", "finance_reader"}) {
		t.Fatalf("persisted auth rule/tags were not enforced after reopen: %#v", roles)
	}
	requester := &connState{principal: "admin", roles: []string{"admin"}}
	if _, handled, err := reopened.executeAdminQueryWithParams(requester, "DROP ROLE finance_reader", nil); err == nil || !handled {
		t.Fatalf("DROP ROLE ignored an auth-rule assignment: handled=%v err=%v", handled, err)
	}
	for _, query := range []string{"RENAME ROLE finance_reader TO analyst", "RENAME ROLE analyst TO finance_reader"} {
		if _, handled, err := reopened.executeAdminQueryWithParams(requester, query, nil); err != nil || !handled {
			t.Fatalf("role rename with auth-rule assignment %q: handled=%v err=%v", query, handled, err)
		}
	}
	if roles := lookup(reopened, "alice").Roles; !reflect.DeepEqual(roles, []string{"reader", "finance_reader"}) {
		t.Fatalf("role rename did not update auth-rule assignment: %#v", roles)
	}
	for _, query := range []string{"RENAME AUTH RULE finance TO audit", "REVOKE ROLE reader FROM AUTH RULE audit", "DROP AUTH RULE audit"} {
		if _, handled, err := reopened.executeAdminQueryWithParams(requester, query, nil); err != nil || !handled {
			t.Fatalf("auth rule lifecycle %q: handled=%v err=%v", query, handled, err)
		}
	}

}

func TestMultiRoleAssignmentToMultipleUsersIsAtomicAndPersistent(t *testing.T) {
	d, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	server := NewServerWithUsers(d, "neo4j", map[string]User{
		"admin": {Roles: []string{"admin"}},
		"alice": {},
		"bob":   {},
	})
	admin := &connState{principal: "admin", roles: []string{"admin"}}
	run := func(query string) {
		t.Helper()
		if _, handled, err := server.executeAdminQueryWithParams(admin, query, nil); err != nil || !handled {
			t.Fatalf("role administration %q: handled=%v err=%v", query, handled, err)
		}
	}
	run("CREATE ROLE analyst")
	run("CREATE ROLE auditor")
	run("GRANT ROLES analyst, auditor TO alice, bob")
	for _, username := range []string{"alice", "bob"} {
		user, ok := server.lookupUser(username)
		if !ok || !reflect.DeepEqual(user.Roles, []string{"analyst", "auditor"}) {
			t.Fatalf("%s roles after multi-assignment = %#v, exists=%v", username, user.Roles, ok)
		}
	}
	if _, handled, err := server.executeAdminQueryWithParams(admin, "REVOKE ROLES analyst, missing FROM alice, bob", nil); err == nil || !handled {
		t.Fatalf("multi-user revoke accepted missing role: handled=%v err=%v", handled, err)
	}
	for _, username := range []string{"alice", "bob"} {
		user, _ := server.lookupUser(username)
		if !reflect.DeepEqual(user.Roles, []string{"analyst", "auditor"}) {
			t.Fatalf("failed multi-user revoke partially mutated %s: %#v", username, user.Roles)
		}
	}
	run("REVOKE ROLE auditor FROM alice, bob")
	reopened := NewServerWithUsers(d, "neo4j", nil)
	for _, username := range []string{"alice", "bob"} {
		user, ok := reopened.lookupUser(username)
		if !ok || !reflect.DeepEqual(user.Roles, []string{"analyst"}) {
			t.Fatalf("%s roles after persistent revoke = %#v, exists=%v", username, user.Roles, ok)
		}
	}
}

func TestShowFunctionsExecutableByUserRequiresShowUserAndFiltersRoles(t *testing.T) {
	d, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	s := NewServerWithUsers(d, "neo4j", map[string]User{
		"admin": {Password: "secret", Roles: []string{"admin"}},
		"alice": {Password: "secret", Roles: []string{"analyst"}},
	})
	admin := &connState{principal: "admin", roles: []string{"admin"}, database: "neo4j"}
	alice := &connState{principal: "alice", roles: []string{"analyst"}, database: "neo4j"}
	query := "SHOW FUNCTIONS EXECUTABLE BY alice"
	if err := s.authorizeQueryWithParams(alice, query, nil); err == nil {
		t.Fatal("named-user function listing did not require SHOW USER")
	}
	for _, command := range []string{"CREATE ROLE analyst", "GRANT SHOW USER ON DBMS TO analyst"} {
		if _, handled, err := s.executeAdminQueryWithParams(admin, command, nil); err != nil || !handled {
			t.Fatalf("admin command %q: handled=%v err=%v", command, handled, err)
		}
	}
	if err := s.authorizeQueryWithParams(alice, query, nil); err != nil {
		t.Fatalf("SHOW USER grant did not authorize named-user function listing: %v", err)
	}
	result, handled, err := s.executeAdminQueryWithParams(alice, query, nil)
	if err != nil || !handled || !reflect.DeepEqual(result.Columns, []string{"name", "category", "description"}) || result.RowCount() == 0 {
		t.Fatalf("SHOW FUNCTIONS EXECUTABLE BY alice = %#v, handled=%v err=%v", result, handled, err)
	}
	for _, query := range []string{"SHOW FUNCTIONS EXECUTABLE BY nobody", "SHOW FUNCTIONS EXECUTABLE BY `no body`", "SHOW PROCEDURES EXECUTABLE BY nobody"} {
		if result, handled, err := s.executeAdminQueryWithParams(alice, query, nil); !handled || err != nil || result.RowCount() == 0 {
			t.Fatalf("%s: handled=%v err=%v, want what everyone can execute", query, handled, err)
		}
	}
	rolesView, handled, err := s.executeAdminQueryWithParams(alice, "SHOW FUNCTIONS EXECUTABLE BY alice YIELD rolesExecution, rolesBoostedExecution", nil)
	if err != nil || !handled || rolesView.RowCount() == 0 || rolesView.Rows[0][0] != nil || rolesView.Rows[0][1] != nil {
		t.Fatalf("execution-role metadata without SHOW ROLE = %#v, handled=%v err=%v", rolesView, handled, err)
	}

	catalog := &cypher.Result{
		Columns: []string{"name", "isBuiltIn", "rolesExecution"},
		Rows: [][]any{
			{"unrestricted", true, nil},
			{"editor_only", true, []any{"editor"}},
			{"analyst_only", false, []string{"analyst"}},
		},
	}
	readerView := filterExecutableFunctions(catalog, []string{"reader"}, "ALL")
	if readerView.RowCount() != 1 || readerView.Rows[0][0] != "unrestricted" {
		t.Fatalf("reader executable function view = %#v", readerView.Rows)
	}
	analystBuiltIns := filterExecutableFunctions(catalog, []string{"analyst"}, "BUILT IN")
	if analystBuiltIns.RowCount() != 1 || analystBuiltIns.Rows[0][0] != "unrestricted" {
		t.Fatalf("analyst built-in function view = %#v", analystBuiltIns.Rows)
	}
}

func TestAuthorizeQueryHandlesCommentsAndSelfExecutableCatalog(t *testing.T) {
	d, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	s := NewServerWithUsers(d, "neo4j", map[string]User{
		"alice": {Password: "secret", Roles: []string{"analyst"}},
	})
	alice := &connState{principal: "alice", roles: []string{"analyst"}, database: "neo4j"}

	if err := s.authorizeQuery(alice, "SHOW FUNCTIONS EXECUTABLE BY CURRENT USER"); err != nil {
		t.Fatalf("self executable-function catalog was denied: %v", err)
	}
	if err := s.authorizeQuery(alice, "SHOW PROCEDURES EXECUTABLE BY CURRENT USER"); err != nil {
		t.Fatalf("self executable-procedure catalog was denied: %v", err)
	}
	if err := s.authorizeQuery(alice, "SHOW CURRENT USER YIELD user"); err != nil {
		t.Fatalf("self current-user YIELD was denied: %v", err)
	}
	if err := s.authorizeQuery(alice, "SHOW CURRENT USER"); err != nil {
		t.Fatalf("self current-user record was denied without SHOW USER: %v", err)
	}
	if err := s.authorizeQuery(alice, "SHOW CURRENT USER YIELD user WITH user MATCH (n) RETURN n"); err == nil || !strings.Contains(err.Error(), "unexpected clause WITH") {
		t.Fatalf("unsupported SHOW CURRENT USER continuation = %v, want syntax error", err)
	}
	if err := s.authorizeQuery(alice, "GRANT READ ON GRAPH * TO analyst"); err == nil || !strings.Contains(err.Error(), "ASSIGN PRIVILEGE") {
		t.Fatalf("privilege grant without ASSIGN PRIVILEGE = %v, want authorization denial", err)
	}
	if err := s.authorizeQuery(alice, "MATCH (n) RETURN n"); err == nil || !strings.Contains(err.Error(), "reader role") {
		t.Fatalf("graph read without reader role = %v, want authorization denial", err)
	}
	if err := s.authorizeQuery(alice, "CREATE (:AuthorizationWriteGuard)"); err == nil || !strings.Contains(err.Error(), "writer role") {
		t.Fatalf("graph write without writer role = %v, want authorization denial", err)
	}
	if err := s.authorizeQueryWithParams(alice, "USE $database RETURN 1", cypher.Params{"database": 42}); err == nil || !strings.Contains(err.Error(), "must resolve to a non-empty string") {
		t.Fatalf("invalid USE parameter error = %v, want a non-string database error", err)
	}
	if err := s.authorizeQuery(alice, "/* unfinished"); err == nil || !strings.Contains(err.Error(), "unterminated block comment") {
		t.Fatalf("malformed comment error = %v, want unterminated block comment", err)
	}
}

func TestAuthorizeQueryHandlesManagerFunctionCatalogContinuation(t *testing.T) {
	manager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	if !manager.HasDatabase("neo4j") {
		if err := manager.Create("neo4j"); err != nil {
			t.Fatal(err)
		}
	}
	server := NewServerWithManagerUsers(manager, "test", map[string]User{
		"admin": {Password: "secret", Roles: []string{"admin"}},
	})
	admin := &connState{principal: "admin", roles: []string{"admin"}, database: "neo4j"}
	if err := server.authorizeQuery(admin, "SHOW FUNCTIONS YIELD name RETURN name"); err != nil {
		t.Fatalf("authorized function catalog continuation was denied: %v", err)
	}
	for _, query := range []string{
		"ALTER DATABASE missing IF EXISTS SET OPTION txLogEnrichment 'FULL'",
		"ALTER DATABASE missing IF EXISTS REMOVE OPTION txLogEnrichment",
	} {
		if err := server.authorizeQuery(admin, query); err != nil {
			t.Errorf("missing-database IF EXISTS authorization for %q: %v", query, err)
		}
	}
}

func TestExecutableProcedureCatalogHonorsRegisteredRoles(t *testing.T) {
	cypher.ResetProcedures()
	t.Cleanup(cypher.ResetProcedures)
	cypher.RegisterFn(&cypher.Procedure{
		Name:                  "test.roleRestricted",
		RolesExecution:        []string{"editor"},
		RolesBoostedExecution: []string{"publisher"},
		Fn: func(*cypher.Tx, []any) ([][]any, error) {
			return nil, nil
		},
	})
	catalog := &cypher.Result{
		Columns: []string{"name", "rolesExecution", "rolesBoostedExecution"},
		Rows:    [][]any{{"test.roleRestricted", nil, nil}},
	}
	denied := filterExecutableProcedures(catalog, []string{"reader"}, "ALL", true)
	if denied.RowCount() != 0 {
		t.Fatalf("reader could execute a restricted procedure: %#v", denied.Rows)
	}
	visible := filterExecutableProcedures(catalog, []string{"editor"}, "ALL", true)
	if visible.RowCount() != 1 || !reflect.DeepEqual(visible.Rows[0][1], []string{"editor"}) || !reflect.DeepEqual(visible.Rows[0][2], []string{"publisher"}) {
		t.Fatalf("editor procedure metadata = %#v", visible.Rows)
	}
	hidden := filterExecutableProcedures(catalog, []string{"editor"}, "ALL", false)
	if hidden.RowCount() != 1 || hidden.Rows[0][1] != nil || hidden.Rows[0][2] != nil {
		t.Fatalf("procedure role metadata leaked without SHOW ROLE: %#v", hidden.Rows)
	}
}

func TestPatternPrivilegePredicatesFilterMatchedRows(t *testing.T) {
	d, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := d.Query(`CREATE (:Person {name: 'Ada', age: 36}), (:Person {name: 'Grace', age: 22}), (:Person {name: 'Lin', age: 15}), (:Person:Employee {name: 'Staff', age: 16}), (:Person:Contractor {name: 'Temp', age: 16})`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE (:Email {address: 'a@example.com', domain: 'example.com'}), (:Website {url: 'https://example.com', domain: 'example.com'}), (:Email {address: 'b@private.test', domain: 'private.test'})`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE (:Actor {name: 'A'})-[:KNOWS {since: 2019}]->(:Actor {name: 'B'}), (:Actor {name: 'C'})-[:KNOWS {since: 2022}]->(:Actor {name: 'D'})`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE (:RegionAccess {name: 'allowed', risk: 3, regions: ['EU']}), (:RegionAccess {name: 'wrong-region', risk: 3, regions: ['US']}), (:RegionAccess {name: 'high-risk', risk: 12, regions: ['EU']})`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE (:NonEURegion {name: 'wrong-region', regions: ['US']}), (:NonEURegion {name: 'europe', regions: ['EU']}), (:NonEURegion {name: 'scalar-region', regions: 'US'}), (:NonEURegion {name: 'missing-region'})`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE (:NestedRegionAccess {name: 'nested-allowed', regions: [1]}), (:NestedRegionAccess {name: 'nested-scalar', regions: 1}), (:NestedRegionAccess {name: 'nested-missing'})`); err != nil {
		t.Fatal(err)
	}
	s := NewServerWithUsers(d, "neo4j", map[string]User{
		"admin": {Password: "secret", Roles: []string{"admin"}},
		"alice": {Password: "secret", Roles: []string{"analyst"}},
	})
	admin := &connState{principal: "admin", roles: []string{"admin"}, database: "neo4j"}
	for _, query := range []string{
		"CREATE ROLE analyst",
		"GRANT MATCH ON GRAPH neo4j FOR (n:Person) WHERE n.age >= $minimumAge TO analyst",
		"GRANT MATCH ON GRAPH neo4j FOR (n:Person&Employee) TO analyst",
	} {
		params := cypher.Params{"minimumAge": int64(18)}
		if _, handled, err := s.executeAdminQueryWithParams(admin, query, params); err != nil || !handled {
			t.Fatalf("admin query %q: handled=%v err=%v", query, handled, err)
		}
	}
	alice := &connState{principal: "alice", roles: []string{"analyst"}, database: "neo4j"}
	query := `MATCH (n:Person) RETURN n.name ORDER BY n.name`
	params := cypher.Params{"minimumAge": int64(18)}
	if err := s.authorizeQueryWithParams(alice, query, params); err != nil {
		t.Fatalf("authorize filtered read: %v", err)
	}
	result, err := d.QueryParams(query, params)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(result.Rows, [][]any{{"Ada"}, {"Grace"}, {"Staff"}}) {
		t.Fatalf("combined label and property privilege visible rows = %#v", result.Rows)
	}
	cypher25Predicate := "GRANT MATCH ON GRAPH neo4j FOR (n:RegionAccess) WHERE 10 > n.risk AND 'EU' IN n.regions TO analyst"
	if _, handled, err := s.executeAdminQueryWithParams(admin, cypher25Predicate, nil); err != nil || !handled {
		t.Fatalf("admin Cypher 25 property predicate %q: handled=%v err=%v", cypher25Predicate, handled, err)
	}
	regionQuery := `MATCH (n:RegionAccess) RETURN n.name ORDER BY n.name`
	regionAnalyst := &connState{principal: "alice", roles: []string{"analyst"}, database: "neo4j"}
	regionParams := cypher.Params{}
	if err := s.authorizeQueryWithParams(regionAnalyst, regionQuery, regionParams); err != nil {
		t.Fatalf("authorize Cypher 25 right-hand property/list-membership predicate: %v", err)
	}
	regionResult, err := d.QueryParams(regionQuery, regionParams)
	if err != nil || !reflect.DeepEqual(regionResult.Rows, [][]any{{"allowed"}}) {
		t.Fatalf("Cypher 25 property predicate visible rows=%#v err=%v", regionResult.Rows, err)
	}
	if _, handled, err := s.executeAdminQueryWithParams(admin, "GRANT MATCH ON GRAPH neo4j FOR (n:NonEURegion) WHERE NOT 'EU' IN n.regions TO analyst", nil); err != nil || !handled {
		t.Fatalf("admin negative-list-membership privilege: handled=%v err=%v", handled, err)
	}
	nonEUQuery := `MATCH (n:NonEURegion) RETURN n.name ORDER BY n.name`
	nonEUParams := cypher.Params{}
	if err := s.authorizeQueryWithParams(alice, nonEUQuery, nonEUParams); err != nil {
		t.Fatalf("non-list/missing ABAC properties must not fail query authorization: %v", err)
	}
	nonEUResult, err := d.QueryParams(nonEUQuery, nonEUParams)
	if err != nil || !reflect.DeepEqual(nonEUResult.Rows, [][]any{{"wrong-region"}}) {
		t.Fatalf("negative list-membership privilege visible rows=%#v err=%v, want only a present non-matching list", nonEUResult.Rows, err)
	}
	nestedListGrant := "GRANT MATCH ON GRAPH neo4j FOR (n:NestedRegionAccess) WHERE any(x IN [1] WHERE x IN n.regions) TO analyst"
	if _, handled, err := s.executeAdminQueryWithParams(admin, nestedListGrant, nil); err != nil || !handled {
		t.Fatalf("admin nested list-membership privilege: handled=%v err=%v", handled, err)
	}
	nestedListQuery := `MATCH (n:NestedRegionAccess) RETURN n.name ORDER BY n.name`
	nestedListParams := cypher.Params{}
	if err := s.authorizeQueryWithParams(alice, nestedListQuery, nestedListParams); err != nil {
		t.Fatalf("authorize nested list-membership predicate: %v", err)
	}
	nestedListResult, err := d.QueryParams(nestedListQuery, nestedListParams)
	if err != nil || !reflect.DeepEqual(nestedListResult.Rows, [][]any{{"nested-allowed"}}) {
		t.Fatalf("nested list-membership visible rows=%#v err=%v, want only the matching list", nestedListResult.Rows, err)
	}
	patternMapGrant := "GRANT MATCH ON GRAPH neo4j FOR (:Email|Website {domain: 'example.com'}) TO analyst"
	if _, handled, err := s.executeAdminQueryWithParams(admin, patternMapGrant, nil); err != nil || !handled {
		t.Fatalf("admin property-map privilege query: handled=%v err=%v", handled, err)
	}
	patternMapQuery := `MATCH (n:Email|Website) RETURN n.domain ORDER BY n.domain`
	patternMapParams := cypher.Params{}
	if err := s.authorizeQueryWithParams(alice, patternMapQuery, patternMapParams); err != nil {
		t.Fatalf("authorize label-union/property-map query: %v", err)
	}
	result, err = d.QueryParams(patternMapQuery, patternMapParams)
	if err != nil || !reflect.DeepEqual(result.Rows, [][]any{{"example.com"}, {"example.com"}}) {
		t.Fatalf("label-union/property-map filtered rows = %#v, err=%v", result, err)
	}
	if _, handled, err := s.executeAdminQueryWithParams(admin, "GRANT ROLE reader TO alice", nil); err != nil || !handled {
		t.Fatalf("grant built-in reader role: handled=%v err=%v", handled, err)
	}
	params = cypher.Params{"minimumAge": int64(18)}
	if err := s.authorizeQueryWithParams(alice, query, params); err != nil {
		t.Fatalf("authorize combined reader/predicate role: %v", err)
	}
	result, err = d.QueryParams(query, params)
	if err != nil || !reflect.DeepEqual(result.Rows, [][]any{{"Ada"}, {"Grace"}, {"Lin"}, {"Staff"}, {"Temp"}}) {
		t.Fatalf("unconditional reader grant combined with predicate = %#v, err=%v", result.Rows, err)
	}
	if _, handled, err := s.executeAdminQueryWithParams(admin, "REVOKE ROLE reader FROM alice", nil); err != nil || !handled {
		t.Fatalf("revoke built-in reader role: handled=%v err=%v", handled, err)
	}
	for _, query := range []string{
		"GRANT TRAVERSE ON GRAPH neo4j NODES Person TO analyst",
		"GRANT TRAVERSE ON GRAPH neo4j NODES Actor TO analyst",
		"GRANT MATCH ON GRAPH neo4j FOR ()-[r:KNOWS]->() WHERE r.since >= $minimumYear TO analyst",
	} {
		params := cypher.Params{"minimumYear": int64(2020)}
		if _, handled, err := s.executeAdminQueryWithParams(admin, query, params); err != nil || !handled {
			t.Fatalf("admin relationship privilege query %q: handled=%v err=%v", query, handled, err)
		}
	}
	relationshipQuery := `MATCH (:Actor)-[r:KNOWS]->(:Actor) RETURN r.since ORDER BY r.since`
	params = cypher.Params{"minimumYear": int64(2020)}
	if err := s.authorizeQueryWithParams(alice, relationshipQuery, params); err != nil {
		t.Fatalf("authorize relationship-filtered query: %v", err)
	}
	result, err = d.QueryParams(relationshipQuery, params)
	if err != nil {
		t.Fatalf("execute relationship-filtered query: %v", err)
	}
	if !reflect.DeepEqual(result.Rows, [][]any{{int64(2022)}}) {
		t.Fatalf("relationship predicate visible rows = %#v, err=%v", result.Rows, err)
	}
	relationshipMapDeny := "DENY MATCH ON GRAPH neo4j FOR ()-[r:KNOWS {since: 2019}]-() TO analyst"
	if _, handled, err := s.executeAdminQueryWithParams(admin, relationshipMapDeny, nil); err != nil || !handled {
		t.Fatalf("admin relationship property-map deny: handled=%v err=%v", handled, err)
	}
	params = cypher.Params{"minimumYear": int64(2020)}
	if err := s.authorizeQueryWithParams(alice, relationshipQuery, params); err != nil {
		t.Fatalf("authorize query with relationship property-map deny: %v", err)
	}
	result, err = d.QueryParams(relationshipQuery, params)
	if err != nil || !reflect.DeepEqual(result.Rows, [][]any{{int64(2022)}}) {
		t.Fatalf("relationship property-map deny rows = %#v, err=%v", result, err)
	}

	deny := "DENY MATCH ON GRAPH neo4j FOR (n:Person) WHERE n.name = 'Ada' TO analyst"
	if _, handled, err := s.executeAdminQueryWithParams(admin, deny, nil); err != nil || !handled {
		t.Fatalf("admin query %q: handled=%v err=%v", deny, handled, err)
	}
	params = cypher.Params{"minimumAge": int64(18)}
	if err := s.authorizeQueryWithParams(alice, query, params); err != nil {
		t.Fatalf("authorize grant and deny filtered read: %v", err)
	}
	result, err = d.QueryParams(query, params)
	if err != nil {
		t.Fatal(err)
	}
	// TRAVERSE keeps every Person entity discoverable, while the selective
	// MATCH grants still mask name reads for Lin and Temp; DENY hides Ada.
	if !reflect.DeepEqual(result.Rows, [][]any{{"Grace"}, {"Staff"}, {nil}, {nil}}) {
		t.Fatalf("DENY predicate visible rows = %#v", result.Rows)
	}

	shown, handled, err := s.executeAdminQueryWithParams(admin, "SHOW ROLE analyst PRIVILEGES AS COMMANDS YIELD command RETURN command", nil)
	if err != nil || !handled || len(shown.Rows) != 11 {
		t.Fatalf("SHOW PRIVILEGES AS COMMANDS = %#v handled=%v err=%v", shown, handled, err)
	}
	var shownCommands []string
	for _, row := range shown.Rows {
		shownCommands = append(shownCommands, row[0].(string))
	}
	for _, fragment := range []string{
		"FOR (n:Person) WHERE n.age >= $minimumAge",
		"FOR (n:RegionAccess) WHERE n.risk < 10 AND 'EU' IN n.regions",
		"FOR (n:NonEURegion) WHERE NOT 'EU' IN n.regions",
		"FOR (n:NestedRegionAccess) WHERE any(x IN [1] WHERE x IN n.regions)",
		"FOR (:Email|Website {domain: 'example.com'})",
		"FOR ()-[r:KNOWS]->() WHERE r.since >= $minimumYear",
		"FOR ()-[r:KNOWS {since: 2019}]->()",
	} {
		found := false
		for _, command := range shownCommands {
			found = found || strings.Contains(command, fragment)
		}
		if !found {
			t.Errorf("SHOW PRIVILEGES AS COMMANDS omitted %q: %v", fragment, shownCommands)
		}
	}
	reloaded := NewServerWithUsers(d, "neo4j", map[string]User{
		"admin": {Password: "secret", Roles: []string{"admin"}},
		"alice": {Password: "secret", Roles: []string{"analyst"}},
	})
	params = cypher.Params{"minimumAge": int64(18)}
	if err := reloaded.authorizeQueryWithParams(alice, query, params); err != nil {
		t.Fatalf("authorize read after reloading predicate catalog: %v", err)
	}
	result, err = d.QueryParams(query, params)
	if err != nil || !reflect.DeepEqual(result.Rows, [][]any{{"Grace"}, {"Staff"}, {nil}, {nil}}) {
		t.Fatalf("persisted predicate visible rows = %#v, err=%v", result.Rows, err)
	}
	params = cypher.Params{"minimumYear": int64(2020)}
	if err := reloaded.authorizeQueryWithParams(alice, relationshipQuery, params); err != nil {
		t.Fatalf("authorize relationship predicate after reload: %v", err)
	}
	result, err = d.QueryParams(relationshipQuery, params)
	if err != nil || !reflect.DeepEqual(result.Rows, [][]any{{int64(2022)}}) {
		t.Fatalf("persisted relationship predicate visible rows = %#v, err=%v", result.Rows, err)
	}
	patternMapParams = cypher.Params{}
	if err := reloaded.authorizeQueryWithParams(alice, patternMapQuery, patternMapParams); err != nil {
		t.Fatalf("authorize property-map predicate after reload: %v", err)
	}
	result, err = d.QueryParams(patternMapQuery, patternMapParams)
	if err != nil || !reflect.DeepEqual(result.Rows, [][]any{{"example.com"}, {"example.com"}}) {
		t.Fatalf("persisted property-map privilege rows = %#v, err=%v", result, err)
	}
}

func TestCanonicalizePrivilegePredicatePropertyRightComparison(t *testing.T) {
	for _, tc := range []struct{ input, want string }{
		{"3 < n.securityLevel", "n.securityLevel > 3"},
		{"3 <= n.securityLevel", "n.securityLevel >= 3"},
		{"3 > n.securityLevel", "n.securityLevel < 3"},
		{"3 >= n.securityLevel", "n.securityLevel <= 3"},
		{"3 = n.securityLevel", "n.securityLevel = 3"},
		{"3 <> n.securityLevel", "n.securityLevel <> 3"},
		{"10 > n.risk AND 'EU' IN n.regions", "n.risk < 10 AND 'EU' IN n.regions"},
		{"n.securityLevel > 3", "n.securityLevel > 3"},
	} {
		t.Run(tc.input, func(t *testing.T) {
			if got := canonicalizePrivilegePredicate(tc.input); got != tc.want {
				t.Fatalf("canonicalizePrivilegePredicate(%q) = %q, want %q", tc.input, got, tc.want)
			}
		})
	}
}

func TestRelationshipPrivilegeEndpointSelectorsFilterAndRevoke(t *testing.T) {
	d, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := d.Query(`
		CREATE (:Person {name: 'Ada', active: true})-[:KNOWS {since: 2022}]->(:Company {region: 'EU'}),
		       (:Person {name: 'Grace', active: false})-[:KNOWS {since: 2023}]->(:Company {region: 'EU'}),
		       (:Person {name: 'Lin', active: true})-[:KNOWS {since: 2024}]->(:Company {region: 'US'})`); err != nil {
		t.Fatal(err)
	}
	s := NewServerWithUsers(d, "neo4j", map[string]User{
		"admin": {Password: "secret", Roles: []string{"admin"}},
		"alice": {Password: "secret", Roles: []string{"analyst"}},
	})
	admin := &connState{principal: "admin", roles: []string{"admin"}, database: "neo4j"}
	alice := &connState{principal: "alice", roles: []string{"analyst"}, database: "neo4j"}
	if _, handled, err := s.executeAdminQueryWithParams(admin, "CREATE ROLE analyst", nil); err != nil || !handled {
		t.Fatalf("create analyst role: handled=%v err=%v", handled, err)
	}
	if _, handled, err := s.executeAdminQueryWithParams(admin, "GRANT TRAVERSE ON GRAPH neo4j NODES * TO analyst", nil); err != nil || !handled {
		t.Fatalf("grant node traversal: handled=%v err=%v", handled, err)
	}
	grant := "GRANT MATCH ON GRAPH neo4j FOR (a:Person)-[r:KNOWS]->(b:Company) WHERE a.active = true AND b.region = 'EU' TO analyst"
	if _, handled, err := s.executeAdminQueryWithParams(admin, grant, nil); err != nil || !handled {
		t.Fatalf("grant endpoint-scoped relationship privilege: handled=%v err=%v", handled, err)
	}
	query := `MATCH (a)-[r:KNOWS]->(b) RETURN r.since ORDER BY r.since`
	params := cypher.Params{}
	if err := s.authorizeQueryWithParams(alice, query, params); err != nil {
		t.Fatalf("authorize endpoint-scoped query: %v", err)
	}
	result, err := d.QueryParams(query, params)
	if err != nil || !reflect.DeepEqual(result.Rows, [][]any{{int64(2022)}}) {
		t.Fatalf("endpoint-scoped relationship rows=%#v err=%v", result.Rows, err)
	}
	shown, handled, err := s.executeAdminQueryWithParams(admin, "SHOW ROLE analyst PRIVILEGES AS COMMANDS YIELD command RETURN command", nil)
	containsGrant := false
	for _, row := range shown.Rows {
		containsGrant = containsGrant || len(row) > 0 && row[0] == grant
	}
	if err != nil || !handled || len(shown.Rows) != 2 || !containsGrant {
		t.Fatalf("endpoint selector command round trip=%#v handled=%v err=%v", shown, handled, err)
	}
	reopened := NewServerWithUsers(d, "neo4j", map[string]User{
		"admin": {Password: "secret", Roles: []string{"admin"}},
		"alice": {Password: "secret", Roles: []string{"analyst"}},
	})
	reopenedParams := cypher.Params{}
	if err := reopened.authorizeQueryWithParams(alice, query, reopenedParams); err != nil {
		t.Fatalf("authorize endpoint-scoped query after auth-catalog reload: %v", err)
	}
	reopenedResult, err := d.QueryParams(query, reopenedParams)
	if err != nil || !reflect.DeepEqual(reopenedResult.Rows, [][]any{{int64(2022)}}) {
		t.Fatalf("persisted endpoint selector rows=%#v err=%v", reopenedResult.Rows, err)
	}
	revoke := strings.Replace(grant, "GRANT MATCH", "REVOKE GRANT MATCH", 1)
	revoke = strings.Replace(revoke, " TO analyst", " FROM analyst", 1)
	if _, handled, err := s.executeAdminQueryWithParams(admin, revoke, nil); err != nil || !handled {
		t.Fatalf("revoke endpoint-scoped relationship privilege: handled=%v err=%v", handled, err)
	}
	revokedParams := cypher.Params{}
	if err := s.authorizeQueryWithParams(alice, query, revokedParams); err != nil {
		t.Fatalf("scoped traversal should preserve query execution after MATCH revoke: %v", err)
	}
	revokedResult, err := d.QueryParams(query, revokedParams)
	if err != nil || len(revokedResult.Rows) != 0 {
		t.Fatalf("endpoint-selector revoke rows=%#v err=%v, want no paths without relationship traversal", revokedResult.Rows, err)
	}
}

func TestSingleHopPathPrivilegeSelectorFiltersMatchedRows(t *testing.T) {
	d, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := d.Query(`CREATE (:Person {name: 'Ada'})-[:KNOWS {since: 2022}]->(:Company {region: 'EU'}), (:Person {name: 'Grace'})-[:KNOWS {since: 2023}]->(:Company {region: 'EU'}), (:Person {name: 'Lin'})-[:KNOWS {since: 2024}]->(:Company {region: 'US'})`); err != nil {
		t.Fatal(err)
	}
	s := NewServerWithUsers(d, "neo4j", map[string]User{
		"admin": {Password: "secret", Roles: []string{"admin"}},
		"alice": {Password: "secret", Roles: []string{"analyst"}},
	})
	admin := &connState{principal: "admin", roles: []string{"admin"}, database: "neo4j"}
	alice := &connState{principal: "alice", roles: []string{"analyst"}, database: "neo4j"}
	for _, command := range []string{
		"CREATE ROLE analyst",
		"GRANT MATCH ON GRAPH neo4j FOR (a:Person {name: 'Ada'})-[r:KNOWS]->(b:Company {region: 'EU'}) TO analyst",
	} {
		if _, handled, err := s.executeAdminQueryWithParams(admin, command, nil); err != nil || !handled {
			t.Fatalf("%s: handled=%v err=%v", command, handled, err)
		}
	}
	query := `MATCH (a:Person)-[r:KNOWS]->(b:Company) RETURN a.name, r.since, b.region ORDER BY r.since`
	params := cypher.Params{}
	if err := s.authorizeQueryWithParams(alice, query, params); err != nil {
		t.Fatalf("authorize one-hop path selector: %v", err)
	}
	result, err := d.QueryParams(query, params)
	want := [][]any{{"Ada", int64(2022), "EU"}}
	if err != nil || !reflect.DeepEqual(result.Rows, want) {
		t.Fatalf("one-hop path-selector rows=%#v err=%v, want %#v", result.Rows, err, want)
	}
	shown, handled, err := s.executeAdminQueryWithParams(admin, "SHOW ROLE analyst PRIVILEGES AS COMMANDS YIELD command RETURN command", nil)
	pathGrantShown := false
	for _, row := range shown.Rows {
		pathGrantShown = pathGrantShown || len(row) > 0 && row[0] == "GRANT MATCH ON GRAPH neo4j FOR (a:Person {name: 'Ada'})-[r:KNOWS]->(b:Company {region: 'EU'}) TO analyst"
	}
	if err != nil || !handled || len(shown.Rows) != 1 || !pathGrantShown {
		t.Fatalf("one-hop path selector command round trip=%#v handled=%v err=%v", shown.Rows, handled, err)
	}
	reopened := NewServerWithUsers(d, "neo4j", map[string]User{
		"admin": {Password: "secret", Roles: []string{"admin"}},
		"alice": {Password: "secret", Roles: []string{"analyst"}},
	})
	reopenedParams := cypher.Params{}
	if err := reopened.authorizeQueryWithParams(alice, query, reopenedParams); err != nil {
		t.Fatalf("authorize persisted one-hop selector: %v", err)
	}
	reopenedResult, err := d.QueryParams(query, reopenedParams)
	if err != nil || !reflect.DeepEqual(reopenedResult.Rows, want) {
		t.Fatalf("persisted one-hop path-selector rows=%#v err=%v, want %#v", reopenedResult.Rows, err, want)
	}
	revoke := "REVOKE GRANT MATCH ON GRAPH neo4j FOR (a:Person {name: 'Ada'})-[r:KNOWS]->(b:Company {region: 'EU'}) FROM analyst"
	if _, handled, err := s.executeAdminQueryWithParams(admin, revoke, nil); err != nil || !handled {
		t.Fatalf("revoke one-hop path selector: handled=%v err=%v", handled, err)
	}
	if err := s.authorizeQueryWithParams(alice, query, cypher.Params{}); err == nil {
		t.Fatal("query remained authorized after one-hop path-selector revoke")
	}
}

func TestSingleFilePathScopedTraverseRunsWithoutBuiltInReaderRole(t *testing.T) {
	d, err := db.OpenSingleFile(filepath.Join(t.TempDir(), "path-traverse.gqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := d.Query(`CREATE (:PathStart {name: 'start'})-[:PATH_LINK]->(:PathEnd {name: 'end'})`); err != nil {
		t.Fatal(err)
	}

	s := NewServerWithUsers(d, "neo4j", map[string]User{
		"admin": {Password: "secret", Roles: []string{"admin"}},
		"alice": {Password: "secret", Roles: []string{"analyst"}},
	})
	admin := &connState{principal: "admin", roles: []string{"admin"}, database: "neo4j"}
	alice := &connState{principal: "alice", roles: []string{"analyst"}, database: "neo4j"}
	grant := "GRANT TRAVERSE ON GRAPH neo4j FOR (a:PathStart)-[r:PATH_LINK]->(b:PathEnd) TO analyst"
	for _, command := range []string{
		"CREATE ROLE analyst",
		"GRANT ACCESS ON DATABASE neo4j TO analyst",
		grant,
	} {
		if _, handled, err := s.executeAdminQueryWithParams(admin, command, nil); err != nil || !handled {
			t.Fatalf("%s: handled=%v err=%v", command, handled, err)
		}
	}

	query := `MATCH (a:PathStart)-[r:PATH_LINK]->(b:PathEnd) RETURN count(*) AS paths`
	assertPathCount := func(want int64) {
		t.Helper()
		params := cypher.Params{}
		if err := s.authorizeQueryWithParams(alice, query, params); err != nil {
			t.Fatalf("authorize path-count query without reader role: %v", err)
		}
		result, err := d.QueryParams(query, params)
		if err != nil || !reflect.DeepEqual(result.Rows, [][]any{{want}}) {
			t.Fatalf("path-count rows=%#v err=%v, want %d", result.Rows, err, want)
		}
	}
	assertPathCount(1)

	deny := "DENY TRAVERSE ON GRAPH neo4j FOR (a:PathStart)-[r:PATH_LINK]->(b:PathEnd) TO analyst"
	if _, handled, err := s.executeAdminQueryWithParams(admin, deny, nil); err != nil || !handled {
		t.Fatalf("%s: handled=%v err=%v", deny, handled, err)
	}
	assertPathCount(0)

	revoke := "REVOKE DENY TRAVERSE ON GRAPH neo4j FOR (a:PathStart)-[r:PATH_LINK]->(b:PathEnd) FROM analyst"
	if _, handled, err := s.executeAdminQueryWithParams(admin, revoke, nil); err != nil || !handled {
		t.Fatalf("%s: handled=%v err=%v", revoke, handled, err)
	}
	assertPathCount(1)
}

func TestReverseDirectedRelationshipPrivilegeSelector(t *testing.T) {
	d, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := d.Query(`CREATE (:Person {active: true})-[:KNOWS {since: 2024}]->(:Company {region: 'EU'})`); err != nil {
		t.Fatal(err)
	}
	s := NewServerWithUsers(d, "neo4j", map[string]User{
		"admin": {Password: "secret", Roles: []string{"admin"}},
		"alice": {Password: "secret", Roles: []string{"analyst"}},
	})
	admin := &connState{principal: "admin", roles: []string{"admin"}, database: "neo4j"}
	alice := &connState{principal: "alice", roles: []string{"analyst"}, database: "neo4j"}
	for _, statement := range []string{
		"CREATE ROLE analyst",
		"GRANT TRAVERSE ON GRAPH neo4j NODES * TO analyst",
		"GRANT MATCH ON GRAPH neo4j FOR (b:Company)<-[r:KNOWS]-(a:Person) WHERE a.active = true AND b.region = 'EU' TO analyst",
	} {
		if _, handled, err := s.executeAdminQueryWithParams(admin, statement, nil); err != nil || !handled {
			t.Fatalf("admin statement %q: handled=%v err=%v", statement, handled, err)
		}
	}
	query := `MATCH (a)-[r:KNOWS]->(b) RETURN r.since`
	params := cypher.Params{}
	if err := s.authorizeQueryWithParams(alice, query, params); err != nil {
		t.Fatalf("authorize reverse-directed relationship selector: %v", err)
	}
	result, err := d.QueryParams(query, params)
	if err != nil || !reflect.DeepEqual(result.Rows, [][]any{{int64(2024)}}) {
		t.Fatalf("reverse-directed selector result=%#v err=%v", result, err)
	}
	shown, handled, err := s.executeAdminQueryWithParams(admin, "SHOW ROLE analyst PRIVILEGES AS COMMANDS YIELD command RETURN command", nil)
	containsGrant := false
	for _, row := range shown.Rows {
		containsGrant = containsGrant || len(row) > 0 && row[0] == "GRANT MATCH ON GRAPH neo4j FOR (b:Company)<-[r:KNOWS]-(a:Person) WHERE a.active = true AND b.region = 'EU' TO analyst"
	}
	if err != nil || !handled || !containsGrant {
		t.Fatalf("reverse selector command round trip=%#v handled=%v err=%v", shown, handled, err)
	}
}

func TestMultiHopPathPrivilegeFiltersAndPersists(t *testing.T) {
	d, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := d.Query(`CREATE (:Person {name: 'Ada', active: true})-[:KNOWS {since: 2020}]->(:Person {name: 'Bea'})-[:WORKS_AT]->(:Company {name: 'Acme', region: 'EU'}), (:Person {name: 'Lin', active: false})-[:KNOWS {since: 2021}]->(:Person {name: 'Mira'})-[:WORKS_AT]->(:Company {name: 'Elsewhere', region: 'US'}), (:Person {name: 'Orphan'})`); err != nil {
		t.Fatal(err)
	}
	s := NewServerWithUsers(d, "neo4j", map[string]User{
		"admin": {Password: "secret", Roles: []string{"admin"}},
		"alice": {Password: "secret", Roles: []string{"analyst"}},
	})
	admin := &connState{principal: "admin", roles: []string{"admin"}, database: "neo4j"}
	alice := &connState{principal: "alice", roles: []string{"analyst"}, database: "neo4j"}
	grant := "GRANT MATCH ON GRAPH neo4j FOR (a:Person)-[r:KNOWS]->(b:Person)-[s:WORKS_AT]->(c:Company) WHERE a.active = true AND c.region = 'EU' TO analyst"
	for _, statement := range []string{"CREATE ROLE analyst", grant} {
		if _, handled, err := s.executeAdminQueryWithParams(admin, statement, nil); err != nil || !handled {
			t.Fatalf("admin statement %q: handled=%v err=%v", statement, handled, err)
		}
	}
	query := `MATCH (n) RETURN n.name ORDER BY n.name`
	params := cypher.Params{}
	if err := s.authorizeQueryWithParams(alice, query, params); err != nil {
		t.Fatalf("authorize multi-hop path query: %v", err)
	}
	result, err := d.QueryParams(query, params)
	if err != nil || !reflect.DeepEqual(result.Rows, [][]any{{"Acme"}, {"Ada"}, {"Bea"}}) {
		t.Fatalf("multi-hop path grant rows=%#v err=%v", result.Rows, err)
	}
	traverse := "GRANT TRAVERSE ON GRAPH neo4j NODES Company TO analyst"
	if _, handled, err := s.executeAdminQueryWithParams(admin, traverse, nil); err != nil || !handled {
		t.Fatalf("grant unconditional traversal alongside path selector: handled=%v err=%v", handled, err)
	}
	params = cypher.Params{}
	if err := s.authorizeQueryWithParams(alice, query, params); err != nil {
		t.Fatalf("authorize path selector with unconditional traversal: %v", err)
	}
	result, err = d.QueryParams(query, params)
	if err != nil || !reflect.DeepEqual(result.Rows, [][]any{{"Acme"}, {"Ada"}, {"Bea"}, {nil}}) {
		t.Fatalf("unconditional traversal did not union with path grant: rows=%#v err=%v", result.Rows, err)
	}
	revokeTraverse := strings.Replace(strings.Replace(traverse, "GRANT TRAVERSE", "REVOKE GRANT TRAVERSE", 1), " TO analyst", " FROM analyst", 1)
	if _, handled, err := s.executeAdminQueryWithParams(admin, revokeTraverse, nil); err != nil || !handled {
		t.Fatalf("revoke unconditional traversal: handled=%v err=%v", handled, err)
	}
	deny := "DENY MATCH ON GRAPH neo4j FOR (a:Person)-[r:KNOWS]->(b:Person)-[s:WORKS_AT]->(c:Company) WHERE c.region = 'EU' TO analyst"
	if _, handled, err := s.executeAdminQueryWithParams(admin, deny, nil); err != nil || !handled {
		t.Fatalf("create multi-hop path deny: handled=%v err=%v", handled, err)
	}
	params = cypher.Params{}
	if err := s.authorizeQueryWithParams(alice, query, params); err != nil {
		t.Fatalf("authorize query with multi-hop DENY: %v", err)
	}
	result, err = d.QueryParams(query, params)
	if err != nil || len(result.Rows) != 0 {
		t.Fatalf("multi-hop DENY did not override grant: rows=%#v err=%v", result.Rows, err)
	}
	revokeDeny := strings.Replace(strings.Replace(deny, "DENY MATCH", "REVOKE DENY MATCH", 1), " TO analyst", " FROM analyst", 1)
	if _, handled, err := s.executeAdminQueryWithParams(admin, revokeDeny, nil); err != nil || !handled {
		t.Fatalf("revoke multi-hop path deny: handled=%v err=%v", handled, err)
	}
	shown, handled, err := s.executeAdminQueryWithParams(admin, "SHOW ROLE analyst PRIVILEGES AS COMMANDS", nil)
	if err != nil || !handled || len(shown.Rows) != 1 || shown.Rows[0][0] != grant {
		t.Fatalf("multi-hop privilege command round trip=%#v handled=%v err=%v", shown, handled, err)
	}
	structured, handled, err := s.executeAdminQueryWithParams(admin, "SHOW PRIVILEGES YIELD role, pathPattern WHERE role = 'analyst' RETURN role, pathPattern", nil)
	if err != nil || !handled || !reflect.DeepEqual(structured.Rows, [][]any{{"analyst", "(a:Person)-[r:KNOWS]->(b:Person)-[s:WORKS_AT]->(c:Company)"}}) {
		t.Fatalf("structured multi-hop privilege view=%#v handled=%v err=%v", structured, handled, err)
	}
	reloaded := NewServerWithUsers(d, "neo4j", map[string]User{
		"admin": {Password: "secret", Roles: []string{"admin"}},
		"alice": {Password: "secret", Roles: []string{"analyst"}},
	})
	params = cypher.Params{}
	if err := reloaded.authorizeQueryWithParams(alice, query, params); err != nil {
		t.Fatalf("authorize after privilege catalog reload: %v", err)
	}
	result, err = d.QueryParams(query, params)
	if err != nil || !reflect.DeepEqual(result.Rows, [][]any{{"Acme"}, {"Ada"}, {"Bea"}}) {
		t.Fatalf("persisted multi-hop path grant rows=%#v err=%v", result.Rows, err)
	}
	revoke := strings.Replace(strings.Replace(grant, "GRANT MATCH", "REVOKE GRANT MATCH", 1), " TO analyst", " FROM analyst", 1)
	if _, handled, err := reloaded.executeAdminQueryWithParams(admin, revoke, nil); err != nil || !handled {
		t.Fatalf("revoke multi-hop path privilege: handled=%v err=%v", handled, err)
	}
	if err := reloaded.authorizeQueryWithParams(alice, query, cypher.Params{}); err == nil {
		t.Fatal("query remained authorized after multi-hop path privilege revoke")
	}
}

func TestMultiplePathPrivilegeSelectorFiltersMatchedRows(t *testing.T) {
	d, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := d.Query(`CREATE (:Person {name: 'Ada', active: true})-[:KNOWS]->(:Person {name: 'Bea'}), (:Person {name: 'Lin', active: false})-[:KNOWS]->(:Person {name: 'Mira'}), (:Company {name: 'Acme'})-[:LOCATED_IN]->(:Region {name: 'EU'}), (:Company {name: 'Elsewhere'})-[:LOCATED_IN]->(:Region {name: 'US'})`); err != nil {
		t.Fatal(err)
	}
	s := NewServerWithUsers(d, "neo4j", map[string]User{
		"admin": {Password: "secret", Roles: []string{"admin"}},
		"alice": {Password: "secret", Roles: []string{"analyst"}},
	})
	admin := &connState{principal: "admin", roles: []string{"admin"}, database: "neo4j"}
	alice := &connState{principal: "alice", roles: []string{"analyst"}, database: "neo4j"}
	grant := "GRANT MATCH ON GRAPH neo4j FOR (a:Person)-[r:KNOWS]->(b:Person), (c:Company)-[s:LOCATED_IN]->(d:Region) WHERE a.active = true AND d.name = 'EU' TO analyst"
	for _, statement := range []string{"CREATE ROLE analyst", grant} {
		if _, handled, err := s.executeAdminQueryWithParams(admin, statement, nil); err != nil || !handled {
			t.Fatalf("admin statement %q: handled=%v err=%v", statement, handled, err)
		}
	}
	query := `MATCH (n) RETURN n.name ORDER BY n.name`
	params := cypher.Params{}
	if err := s.authorizeQueryWithParams(alice, query, params); err != nil {
		t.Fatalf("authorize multiple-path query: %v", err)
	}
	result, err := d.QueryParams(query, params)
	if err != nil || !reflect.DeepEqual(result.Rows, [][]any{{"Acme"}, {"Ada"}, {"Bea"}, {"EU"}}) {
		t.Fatalf("multiple-path selector rows=%#v err=%v", result.Rows, err)
	}
}

func TestAnonymousElementsInPathPrivilegeSelectorsAreEnforced(t *testing.T) {
	d, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := d.Query(`CREATE (:Person {name: 'Ada', active: true})-[:KNOWS]->(:Person {name: 'Bea'})-[:WORKS_AT]->(:Company {name: 'Acme'}), (:Person {name: 'Lin', active: false})-[:KNOWS]->(:Person {name: 'Mira'})-[:WORKS_AT]->(:Company {name: 'Elsewhere'}), (:Person {name: 'Orphan'})`); err != nil {
		t.Fatal(err)
	}
	s := NewServerWithUsers(d, "neo4j", map[string]User{
		"admin": {Password: "secret", Roles: []string{"admin"}},
		"alice": {Password: "secret", Roles: []string{"analyst"}},
	})
	admin := &connState{principal: "admin", roles: []string{"admin"}, database: "neo4j"}
	alice := &connState{principal: "alice", roles: []string{"analyst"}, database: "neo4j"}
	grant := "GRANT MATCH ON GRAPH neo4j FOR (__gql_priv_path_0:Person)-[:KNOWS]->(:Person)-[:WORKS_AT]->(:Company) WHERE __gql_priv_path_0.active = true TO analyst"
	for _, statement := range []string{"CREATE ROLE analyst", grant} {
		if _, handled, err := s.executeAdminQueryWithParams(admin, statement, nil); err != nil || !handled {
			t.Fatalf("admin statement %q: handled=%v err=%v", statement, handled, err)
		}
	}
	query := `MATCH (n) RETURN n.name ORDER BY n.name`
	params := cypher.Params{}
	if err := s.authorizeQueryWithParams(alice, query, params); err != nil {
		t.Fatalf("authorize path with unnamed elements: %v", err)
	}
	result, err := d.QueryParams(query, params)
	if err != nil || !reflect.DeepEqual(result.Rows, [][]any{{"Acme"}, {"Ada"}, {"Bea"}}) {
		t.Fatalf("anonymous path selector rows=%#v err=%v", result.Rows, err)
	}
	relationshipQuery := `MATCH ()-[r]->() RETURN type(r) ORDER BY type(r)`
	relationshipParams := cypher.Params{}
	if err := s.authorizeQueryWithParams(alice, relationshipQuery, relationshipParams); err != nil {
		t.Fatalf("authorize relationship query with unnamed selector elements: %v", err)
	}
	relationships, err := d.QueryParams(relationshipQuery, relationshipParams)
	if err != nil || !reflect.DeepEqual(relationships.Rows, [][]any{{"KNOWS"}, {"WORKS_AT"}}) {
		t.Fatalf("anonymous relationship selector rows=%#v err=%v", relationships.Rows, err)
	}
	shown, handled, err := s.executeAdminQueryWithParams(admin, "SHOW ROLE analyst PRIVILEGES AS COMMANDS", nil)
	if err != nil || !handled || len(shown.Rows) != 1 || shown.Rows[0][0] != grant {
		t.Fatalf("generated internal bindings leaked into privilege command: %#v handled=%v err=%v", shown, handled, err)
	}
	reloaded := NewServerWithUsers(d, "neo4j", map[string]User{
		"admin": {Password: "secret", Roles: []string{"admin"}},
		"alice": {Password: "secret", Roles: []string{"analyst"}},
	})
	params = cypher.Params{}
	if err := reloaded.authorizeQueryWithParams(alice, query, params); err != nil {
		t.Fatalf("authorize unnamed selector after catalog reload: %v", err)
	}
	result, err = d.QueryParams(query, params)
	if err != nil || !reflect.DeepEqual(result.Rows, [][]any{{"Acme"}, {"Ada"}, {"Bea"}}) {
		t.Fatalf("persisted anonymous path selector rows=%#v err=%v", result.Rows, err)
	}
	revoke := strings.Replace(strings.Replace(grant, "GRANT MATCH", "REVOKE GRANT MATCH", 1), " TO analyst", " FROM analyst", 1)
	if _, handled, err := reloaded.executeAdminQueryWithParams(admin, revoke, nil); err != nil || !handled {
		t.Fatalf("revoke privilege with unnamed elements: handled=%v err=%v", handled, err)
	}
	if err := reloaded.authorizeQueryWithParams(alice, query, cypher.Params{}); err == nil {
		t.Fatal("anonymous path privilege remained active after revoke")
	}
}

func TestQuantifiedPathPrivilegeSelectorsEnforceGroupVariables(t *testing.T) {
	d, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := d.Query(`CREATE (:Seed {name: 'Seed'})-[:ANCHOR]->(:Person {name: 'Ada'})-[:KNOWS]->(:Person {name: 'Bea'})-[:KNOWS]->(:Person {name: 'Cy'}), (:Person {name: 'Orphan'})`); err != nil {
		t.Fatal(err)
	}
	s := NewServerWithUsers(d, "neo4j", map[string]User{
		"admin": {Password: "secret", Roles: []string{"admin"}},
		"alice": {Password: "secret", Roles: []string{"analyst"}},
	})
	admin := &connState{principal: "admin", roles: []string{"admin"}, database: "neo4j"}
	alice := &connState{principal: "alice", roles: []string{"analyst"}, database: "neo4j"}
	grant := "GRANT MATCH ON GRAPH neo4j FOR (:Seed)-[:ANCHOR]->(root:Person) ((a:Person)-[r:KNOWS]->(b:Person))+ WHERE a[0].name = 'Ada' TO analyst"
	for _, statement := range []string{"CREATE ROLE analyst", grant} {
		if _, handled, err := s.executeAdminQueryWithParams(admin, statement, nil); err != nil || !handled {
			t.Fatalf("admin statement %q: handled=%v err=%v", statement, handled, err)
		}
	}
	query := `MATCH (n) RETURN n.name ORDER BY n.name`
	params := cypher.Params{}
	if err := s.authorizeQueryWithParams(alice, query, params); err != nil {
		t.Fatalf("authorize quantified path match: %v", err)
	}
	result, err := d.QueryParams(query, params)
	if err != nil || !reflect.DeepEqual(result.Rows, [][]any{{"Ada"}, {"Bea"}, {"Cy"}, {"Seed"}}) {
		t.Fatalf("quantified path selector rows=%#v err=%v", result.Rows, err)
	}
	relationshipQuery := `MATCH ()-[r]->() RETURN type(r) ORDER BY type(r)`
	relationshipParams := cypher.Params{}
	if err := s.authorizeQueryWithParams(alice, relationshipQuery, relationshipParams); err != nil {
		t.Fatalf("authorize quantified relationship matches: %v", err)
	}
	relationships, err := d.QueryParams(relationshipQuery, relationshipParams)
	if err != nil || !reflect.DeepEqual(relationships.Rows, [][]any{{"ANCHOR"}, {"KNOWS"}, {"KNOWS"}}) {
		t.Fatalf("quantified relationship selector rows=%#v err=%v", relationships.Rows, err)
	}
	shown, handled, err := s.executeAdminQueryWithParams(admin, "SHOW ROLE analyst PRIVILEGES AS COMMANDS", nil)
	if err != nil || !handled || len(shown.Rows) != 1 || shown.Rows[0][0] != grant {
		t.Fatalf("quantified selector command round trip=%#v handled=%v err=%v", shown, handled, err)
	}
}

func TestImmutablePrivilegesPersistAndRequireAuthDisabledToMutate(t *testing.T) {
	d, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	bootstrap := NewServerWithUsers(d, "neo4j", nil)
	immutableGrant := "GRANT IMMUTABLE TRAVERSE ON GRAPH neo4j NODE Person TO reader"
	mutableGrant := "GRANT TRAVERSE ON GRAPH neo4j NODES Person TO reader"
	immutableDeny := "DENY IMMUTABLE READ ON GRAPH neo4j NODE Person TO reader"
	for _, command := range []string{immutableGrant, immutableDeny} {
		if _, handled, err := bootstrap.executeAdminQueryWithParams(nil, command, nil); err != nil || !handled {
			t.Fatalf("bootstrap privilege command %q: handled=%v err=%v", command, handled, err)
		}
	}
	shown := bootstrap.showPrivileges("reader", false)
	var immutableRows [][]any
	for _, row := range shown.Rows {
		if row[13] == true {
			immutableRows = append(immutableRows, []any{row[1], row[8], row[13]})
		}
	}
	if !reflect.DeepEqual(immutableRows, [][]any{{"READ", "DENY", true}, {"TRAVERSE", "GRANT", true}}) {
		t.Fatalf("immutable privilege structured view=%#v", shown)
	}
	commands := bootstrap.showPrivileges("reader", true)
	if len(commands.Rows) != 7 {
		t.Fatalf("immutable privilege command view=%#v", commands)
	}
	commandSet := map[string]bool{}
	for _, row := range commands.Rows {
		commandSet[row[0].(string)] = true
	}
	for _, want := range []string{immutableGrant, immutableDeny} {
		if !commandSet[want] {
			t.Errorf("SHOW PRIVILEGES AS COMMANDS omitted %q: %#v", want, commandSet)
		}
	}
	inspector := NewServerWithUsers(d, "neo4j", map[string]User{
		"admin": {Roles: []string{"admin"}},
		"alice": {Roles: []string{"reader"}},
	})
	admin := &connState{principal: "admin", roles: []string{"admin"}}
	revokes, handled, err := inspector.executeAdminQueryWithParams(admin, "SHOW ROLE reader PRIVILEGES AS REVOKE COMMANDS", nil)
	if err != nil || !handled || len(revokes.Rows) != 7 {
		t.Fatalf("SHOW ROLE PRIVILEGES AS REVOKE COMMANDS = %#v handled=%v err=%v", revokes, handled, err)
	}
	revokeSet := map[string]bool{}
	for _, row := range revokes.Rows {
		revokeSet[row[0].(string)] = true
	}
	for _, want := range []string{
		"REVOKE IMMUTABLE DENY READ ON GRAPH neo4j NODE Person FROM reader",
		"REVOKE IMMUTABLE GRANT TRAVERSE ON GRAPH neo4j NODE Person FROM reader",
	} {
		if !revokeSet[want] {
			t.Errorf("SHOW ... AS REVOKE COMMANDS omitted %q: %#v", want, revokeSet)
		}
	}
	userRevokes, handled, err := inspector.executeAdminQueryWithParams(&connState{principal: "alice", roles: []string{"reader"}}, "SHOW USER alice PRIVILEGES AS REVOKE COMMANDS YIELD command RETURN command ORDER BY command", nil)
	if err != nil || !handled || len(userRevokes.Rows) != 11 {
		t.Fatalf("SHOW USER PRIVILEGES pipeline = %#v handled=%v err=%v", userRevokes, handled, err)
	}

	adminServer := inspector
	admin.database = "neo4j"
	if _, handled, err := adminServer.executeAdminQueryWithParams(admin, mutableGrant, nil); err != nil || !handled {
		t.Fatalf("authenticated mutable grant: handled=%v err=%v", handled, err)
	}
	for _, command := range []string{
		immutableGrant,
		"REVOKE IMMUTABLE GRANT TRAVERSE ON GRAPH neo4j NODES Person FROM reader",
		"REVOKE GRANT TRAVERSE ON GRAPH neo4j NODES Person FROM reader",
	} {
		if _, handled, err := adminServer.executeAdminQueryWithParams(admin, command, nil); !handled || err == nil {
			t.Errorf("authenticated immutable mutation %q: handled=%v err=%v, want rejection", command, handled, err)
		}
	}
	if got := len(adminServer.rolePrivileges["reader"]); got != 3 {
		t.Fatalf("failed authenticated mutations changed privilege catalog: got %d entries", got)
	}

	maintenance := &Server{db: d, version: "neo4j", usersPath: d.Path() + ".auth.json", rolePrivileges: map[string][]Privilege{}, immutableRoles: map[string]bool{}}
	maintenance.loadUsers()
	maintenance.users = map[string]User{} // Simulate auth being disabled while retaining the durable catalog.
	for _, command := range []string{
		"REVOKE IMMUTABLE DENY READ ON GRAPH neo4j NODES Person FROM reader",
		"REVOKE IMMUTABLE GRANT TRAVERSE ON GRAPH neo4j NODES Person FROM reader",
	} {
		if _, handled, err := maintenance.executeAdminQueryWithParams(nil, command, nil); err != nil || !handled {
			t.Fatalf("auth-disabled immutable revoke %q: handled=%v err=%v", command, handled, err)
		}
	}
	remaining := maintenance.showPrivileges("reader", false)
	mutableTraverse, immutableRemaining := false, false
	for _, row := range remaining.Rows {
		if row[1] == "TRAVERSE" && row[13] == false {
			mutableTraverse = true
		}
		if row[13] == true {
			immutableRemaining = true
		}
	}
	if !mutableTraverse || immutableRemaining {
		t.Fatalf("immutable-specific revokes removed mutable privilege or kept immutable one: %#v", remaining.Rows)
	}
	remaining = maintenance.showPrivileges("reader", false)
	if !mutableTraverse || immutableRemaining {
		t.Fatalf("auth-disabled immutable revoke did not preserve only mutable privilege: %#v", remaining.Rows)
	}
}

func TestShowUserPrivilegesScopesAccessToSelfOrShowUser(t *testing.T) {
	d, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	s := NewServerWithUsers(d, "neo4j", map[string]User{
		"admin": {Roles: []string{"admin"}},
		"alice": {Roles: []string{"auditor", "reader"}},
		"bob":   {Roles: []string{"reader"}},
	})
	admin := &connState{principal: "admin", roles: []string{"admin"}, database: "neo4j"}
	for _, command := range []string{
		"CREATE ROLE auditor",
		"GRANT SHOW PRIVILEGE ON DBMS TO auditor",
	} {
		if _, handled, err := s.executeAdminQueryWithParams(admin, command, nil); !handled || err != nil {
			t.Fatalf("admin command %q handled=%v err=%v", command, handled, err)
		}
	}
	alice := &connState{principal: "alice", roles: []string{"auditor", "reader"}, database: "neo4j"}
	self, handled, err := s.executeAdminQueryWithParams(alice, "SHOW USER alice PRIVILEGES", nil)
	if !handled || err != nil {
		t.Fatalf("user cannot inspect own privileges: handled=%v err=%v", handled, err)
	}
	wantColumns := []string{"access", "action", "resource", "graph", "segment", "role", "immutable", "user"}
	if !reflect.DeepEqual(self.Columns, wantColumns) {
		t.Fatalf("SHOW USER PRIVILEGES columns = %v; want %v", self.Columns, wantColumns)
	}
	if _, handled, err := s.executeAdminQueryWithParams(alice, "SHOW USER bob PRIVILEGES", nil); !handled || err == nil {
		t.Fatal("user inspected another user's privileges without SHOW USER")
	}
	if _, handled, err := s.executeAdminQueryWithParams(admin, "GRANT SHOW USER ON DBMS TO auditor", nil); !handled || err != nil {
		t.Fatalf("grant SHOW USER handled=%v err=%v", handled, err)
	}
	if _, handled, err := s.executeAdminQueryWithParams(alice, "SHOW USER bob PRIVILEGES", nil); !handled || err != nil {
		t.Fatalf("SHOW USER was granted but other user's privileges remain inaccessible: handled=%v err=%v", handled, err)
	}
}

func TestShowUserPrivilegesValidationAndCommandViews(t *testing.T) {
	s := &Server{
		users: map[string]User{
			"alice": {Roles: []string{"inspector"}},
			"bob":   {Roles: []string{"inspector"}},
		},
		rolePrivileges: map[string][]Privilege{
			"inspector": {{Effect: "GRANT", Action: "SHOW USER", Scope: "DBMS"}},
		},
	}
	if _, err := s.showUserPrivileges(nil, "alice", "SHOW USER alice PRIVILEGES"); err == nil {
		t.Fatal("unauthenticated privilege listing succeeded")
	}
	if _, err := s.showUserPrivileges(&connState{}, "alice", "SHOW USER alice PRIVILEGES"); err == nil {
		t.Fatal("privilege listing without a principal succeeded")
	}
	alice := &connState{principal: "alice", roles: []string{"inspector"}}
	if _, err := s.showUserPrivileges(alice, ", ,", "SHOW USER alice PRIVILEGES"); err == nil {
		t.Fatal("empty user selector succeeded")
	}
	if _, err := s.showUserPrivileges(alice, "missing", "SHOW USER missing PRIVILEGES"); err == nil {
		t.Fatal("nonexistent user selector succeeded")
	}
	structured, err := s.showUserPrivileges(alice, "", "SHOW USER PRIVILEGES")
	if err != nil || len(structured.Rows) != 5 || structured.Rows[0][0] != "alice" {
		t.Fatalf("own structured privileges = %#v err=%v", structured, err)
	}
	commands, err := s.showUserPrivileges(alice, "alice, bob", "SHOW USERS alice, bob PRIVILEGES AS COMMANDS")
	if err != nil || len(commands.Rows) != 5 || !reflect.DeepEqual(commands.Columns, []string{"command", "users"}) {
		t.Fatalf("multi-user command privileges = %#v err=%v", commands, err)
	}
	if !strings.Contains(commands.Rows[0][0].(string), "TO $role") || !reflect.DeepEqual(commands.Rows[0][1], []string{"alice", "bob"}) {
		t.Fatalf("multi-user privilege command was not parameterized/grouped: %#v", commands.Rows[0])
	}
	details, err := s.showUserPrivileges(alice, "alice, bob", "SHOW USERS alice, bob PRIVILEGES AS COMMANDS YIELD *")
	if err != nil || len(details.Rows) != 5 || !reflect.DeepEqual(details.Columns, []string{"command", "access", "action", "roles", "immutable", "users"}) {
		t.Fatalf("multi-user command privilege details = %#v err=%v", details, err)
	}
	revokes, err := s.showUserPrivileges(alice, "alice", "SHOW USER alice PRIVILEGES AS REVOKE COMMANDS")
	if err != nil || len(revokes.Rows) != 5 {
		t.Fatalf("revoke command privileges = %#v err=%v", revokes, err)
	}
}

func TestConditionalReadPrivilegeMasksPropertiesWithoutHidingEntities(t *testing.T) {
	d, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := d.Query(`CREATE (:Email {address: 'a@example.com', domain: 'example.com'}), (:Email {address: 'b@private.test', domain: 'private.test'})`); err != nil {
		t.Fatal(err)
	}
	s := NewServerWithUsers(d, "neo4j", map[string]User{"admin": {Roles: []string{"admin"}}, "alice": {Roles: []string{"analyst"}}})
	admin := &connState{principal: "admin", roles: []string{"admin"}, database: "neo4j"}
	for _, command := range []string{
		"CREATE ROLE analyst",
		"GRANT TRAVERSE ON GRAPH neo4j NODES Email TO analyst",
		"GRANT READ {address} ON GRAPH neo4j FOR (n:Email) WHERE n.domain = 'example.com' TO analyst",
	} {
		if _, handled, err := s.executeAdminQueryWithParams(admin, command, nil); err != nil || !handled {
			t.Fatalf("admin query %q handled=%v err=%v", command, handled, err)
		}
	}
	alice := &connState{principal: "alice", roles: []string{"analyst"}, database: "neo4j"}
	query := `MATCH (n:Email) RETURN n.address`
	params := cypher.Params{}
	if err := s.authorizeQueryWithParams(alice, query, params); err != nil {
		t.Fatalf("authorize conditional property read: %v", err)
	}
	result, err := d.QueryParams(query, params)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(result.Rows, [][]any{{"a@example.com"}, {nil}}) {
		t.Fatalf("conditional property results = %#v", result.Rows)
	}
	query = `MATCH (n:Email) RETURN n`
	params = cypher.Params{}
	if err := s.authorizeQueryWithParams(alice, query, params); err != nil {
		t.Fatalf("authorize entity projection: %v", err)
	}
	result, err = d.QueryParams(query, params)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.RawRows) != 2 {
		t.Fatalf("READ policy unexpectedly filtered entities: %#v", result.Rows)
	}
	for i, row := range result.RawRows {
		node, ok := row[0].(*graph.Node)
		if !ok {
			t.Fatalf("row %d entity has type %T", i, row[0])
		}
		_, hasAddress := node.Props["address"]
		if hasAddress != (i == 0) {
			t.Fatalf("row %d visible properties = %#v", i, node.Props)
		}
		if node.Props["domain"] != nil {
			t.Fatalf("ungranted domain leaked in row %d: %#v", i, node.Props)
		}
	}
}

func TestHomeDatabaseAdministrationPersistenceAndDefaultRouting(t *testing.T) {
	manager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	if err := manager.Create("analytics"); err != nil {
		t.Fatal(err)
	}
	if err := manager.CreateAlias("reports", "analytics"); err != nil {
		t.Fatal(err)
	}
	server := NewServerWithManagerUsers(manager, "neo4j", map[string]User{
		"admin": {Password: "secret", Roles: []string{"admin"}},
		"alice": {Password: "secret", Roles: []string{"reader"}},
		"carol": {Password: "secret", Roles: []string{"reader"}, HomeDatabase: "analytics"},
	})
	admin := &connState{principal: "admin", roles: []string{"admin"}}
	var response bytes.Buffer
	created, handled, err := server.executeAdminQueryWithParams(admin, "CREATE USER bob SET HOME DATABASE reports SET STATUS SUSPENDED SET PASSWORD 'two words' SET PASSWORD CHANGE REQUIRED", nil)
	if err != nil || !handled || created == nil {
		t.Fatalf("CREATE USER with reordered attributes: handled=%v result=%#v err=%v", handled, created, err)
	}
	bob, ok := server.lookupUser("bob")
	if !ok || !bob.Suspended || bob.HomeDatabase != "reports" || !bob.PasswordChangeRequired || !verifyPassword(bob, "two words") {
		t.Fatalf("created user attributes = %#v exists=%v", bob, ok)
	}
	if _, handled, err := server.executeAdminQueryWithParams(admin, "CREATE USER missing_password SET HOME DATABASE reports", nil); err == nil || !handled {
		t.Fatalf("CREATE USER without auth provider should fail; handled=%v err=%v", handled, err)
	}
	if _, handled, err := server.executeAdminQueryWithParams(admin, "CREATE OR REPLACE USER conflict IF NOT EXISTS SET PASSWORD 'secret'", nil); err == nil || !handled {
		t.Fatalf("CREATE OR REPLACE USER with IF NOT EXISTS should fail; handled=%v err=%v", handled, err)
	}
	if _, handled, err := server.executeAdminQueryWithParams(admin, "CREATE USER dave SET STATUS ACTIVE SET AUTH 'native' { SET PASSWORD 'auth pass' SET PASSWORD CHANGE NOT REQUIRED } SET HOME DATABASE reports", nil); err != nil || !handled {
		t.Fatalf("CREATE USER with native auth provider: handled=%v err=%v", handled, err)
	}
	if _, handled, err := server.executeAdminQueryWithParams(admin, "ALTER USER dave SET AUTH 'native' { SET PASSWORD 'rotated pass' }", nil); err != nil || !handled {
		t.Fatalf("ALTER USER with native auth provider: handled=%v err=%v", handled, err)
	}
	dave, ok := server.lookupUser("dave")
	if !ok || !verifyPassword(dave, "rotated pass") || verifyPassword(dave, "auth pass") || dave.HomeDatabase != "reports" {
		t.Fatalf("native provider credential rotation = %#v exists=%v", dave, ok)
	}
	daveConnection := &connState{}
	if !server.dispatchHello(bufio.NewWriter(&response), daveConnection, &bolt.PackStruct{Fields: []any{map[string]any{"principal": "dave", "credentials": "rotated pass"}}}) || daveConnection.database != "reports" {
		t.Fatalf("native provider login/default route failed: accepted connection=%#v", daveConnection)
	}
	if _, handled, err := server.executeAdminQueryWithParams(admin, "CREATE USER external SET AUTH 'oidc' { SET ID 'subject-42' }", nil); err != nil || !handled {
		t.Fatalf("CREATE USER with OIDC auth provider: handled=%v err=%v", handled, err)
	}
	external, ok := server.lookupUser("external")
	if !ok || external.AuthProvider != "oidc" || external.AuthProviderID != "subject-42" || external.PasswordHash != "" {
		t.Fatalf("OIDC user mapping = %#v exists=%v", external, ok)
	}
	if _, handled, err := server.executeAdminQueryWithParams(admin, "ALTER USER external SET AUTH 'oidc' { SET ID 'subject-43' }", nil); err != nil || !handled {
		t.Fatalf("ALTER USER with OIDC auth provider: handled=%v err=%v", handled, err)
	}
	external, _ = server.lookupUser("external")
	if external.AuthProviderID != "subject-43" {
		t.Fatalf("ALTER USER did not update OIDC subject: %#v", external)
	}
	reopened := NewServerWithManagerUsers(manager, "neo4j", nil)
	persistedExternal, persisted := reopened.lookupUser("external")
	if !persisted || persistedExternal.AuthProvider != "oidc" || persistedExternal.AuthProviderID != "subject-43" {
		t.Fatalf("OIDC auth mapping did not survive auth-catalog reload: %#v exists=%v", persistedExternal, persisted)
	}
	usersWithAuth := reopened.showUsersWithOptions(false, false, true)
	foundOIDC := false
	for _, row := range usersWithAuth.Rows {
		if row[0] == "external" {
			auth, _ := row[6].(map[string]any)
			foundOIDC = row[5] == "oidc" && auth["id"] == "subject-43"
		}
	}
	if !foundOIDC {
		t.Fatalf("SHOW USERS WITH AUTH omitted persisted OIDC mapping: %#v", usersWithAuth.Rows)
	}
	if _, handled, err := server.executeAdminQueryWithParams(admin, "ALTER USER external REMOVE AUTH 'oidc'", nil); err == nil || !handled {
		t.Fatalf("removing the only authentication provider should fail; handled=%v err=%v", handled, err)
	}
	if _, handled, err := server.executeAdminQueryWithParams(admin, "ALTER USER external REMOVE AUTH 'native' SET PASSWORD 'unexpected pass'", nil); err == nil || !handled {
		t.Fatalf("removing a provider the user does not have should fail; handled=%v err=%v", handled, err)
	}
	if _, handled, err := server.executeAdminQueryWithParams(admin, "ALTER USER external REMOVE AUTH 'oidc' SET AUTH 'native' { SET PASSWORD 'migrated native pass' }", nil); err != nil || !handled {
		t.Fatalf("replace OIDC auth with native auth: handled=%v err=%v", handled, err)
	}
	migrated, ok := server.lookupUser("external")
	if !ok || migrated.AuthProvider != "native" || migrated.AuthProviderID != "" || !verifyPassword(migrated, "migrated native pass") {
		t.Fatalf("migrated user auth = %#v exists=%v", migrated, ok)
	}
	reopenedAfterAuthMigration := NewServerWithManagerUsers(manager, "neo4j", nil)
	persistedMigration, persisted := reopenedAfterAuthMigration.lookupUser("external")
	if !persisted || persistedMigration.AuthProvider != "native" || persistedMigration.AuthProviderID != "" || !verifyPassword(persistedMigration, "migrated native pass") {
		t.Fatalf("auth-provider migration did not survive auth-catalog reload: %#v exists=%v", persistedMigration, persisted)
	}
	if _, handled, err := server.executeAdminQueryWithParams(admin, "ALTER USER external REMOVE AUTH PROVIDERS 'native' SET AUTH 'oidc' { SET ID 'subject-44' }", nil); err != nil || !handled {
		t.Fatalf("replace listed auth providers with OIDC: handled=%v err=%v", handled, err)
	}
	listedAuthMigration, ok := server.lookupUser("external")
	if !ok || listedAuthMigration.AuthProvider != "oidc" || listedAuthMigration.AuthProviderID != "subject-44" || listedAuthMigration.PasswordHash != "" {
		t.Fatalf("listed REMOVE AUTH migration = %#v exists=%v", listedAuthMigration, ok)
	}
	if _, handled, err := server.executeAdminQueryWithParams(admin, "ALTER USER external REMOVE ALL AUTH SET AUTH 'native' { SET PASSWORD 'restored native pass' }", nil); err != nil || !handled {
		t.Fatalf("replace all auth providers with native: handled=%v err=%v", handled, err)
	}
	allAuthMigration, ok := server.lookupUser("external")
	if !ok || allAuthMigration.AuthProvider != "native" || !verifyPassword(allAuthMigration, "restored native pass") {
		t.Fatalf("REMOVE ALL AUTH migration = %#v exists=%v", allAuthMigration, ok)
	}
	if rows := server.showUsers(); rows.Rows[2][0] != "bob" || rows.Rows[2][4] != "reports" {
		t.Fatalf("SHOW USERS home database projection = %#v", rows.Rows)
	}
	for _, query := range []string{"ALTER USER alice SET HOME DATABASE reports"} {
		if _, handled, err := server.executeAdminQueryWithParams(admin, query, nil); err != nil || !handled {
			t.Fatalf("%s: handled=%v err=%v", query, handled, err)
		}
	}
	if rows := server.showUsers(); rows.Rows[1][0] != "alice" || rows.Rows[1][4] != "reports" {
		t.Fatalf("ALTER USER did not update SHOW USERS home column: %#v", rows.Rows)
	}
	if got, _, err := server.executeAdminQueryWithParams(&connState{principal: "alice"}, "SHOW HOME DATABASE", nil); err != nil || got.RowCount() != 1 || got.Rows[0][0] != "analytics" {
		t.Fatalf("SHOW HOME DATABASE = %#v", got.Rows)
	} else if strings.Contains(strings.Join(got.Columns, ","), "default") || got.Columns[len(got.Columns)-1] != "constituents" {
		t.Fatalf("SHOW HOME DATABASE columns = %v", got.Columns)
	}
	projected, handled, err := server.executeAdminQueryWithParams(&connState{principal: "alice"}, "SHOW HOME DATABASE YIELD name RETURN name", nil)
	if err != nil || !handled {
		t.Fatalf("SHOW HOME DATABASE pipeline: handled=%v err=%v", handled, err)
	}
	if projected.RowCount() != 1 || projected.Rows[0][0] != "analytics" {
		t.Fatalf("SHOW HOME DATABASE pipeline rows = %#v", projected.Rows)
	}
	filtered, handled, err := server.executeAdminQueryWithParams(
		&connState{principal: "alice"},
		"SHOW HOME DATABASE WHERE name = 'analytics'",
		nil,
	)
	if err != nil || !handled || filtered.RowCount() != 1 || filtered.Rows[0][0] != "analytics" {
		t.Fatalf("filtered SHOW HOME DATABASE = %#v handled=%v err=%v", filtered, handled, err)
	}
	filteredOut, handled, err := server.executeAdminQueryWithParams(
		&connState{principal: "alice"},
		"SHOW HOME DATABASE WHERE name = 'neo4j'",
		nil,
	)
	if err != nil || !handled || filteredOut.RowCount() != 0 {
		t.Fatalf("nonmatching SHOW HOME DATABASE = %#v handled=%v err=%v", filteredOut, handled, err)
	}
	if err := server.authorizeQuery(&connState{principal: "alice", roles: []string{"catalog-reader"}}, "SHOW HOME DATABASE WHERE name = 'analytics'"); err == nil {
		t.Fatal("filtered SHOW HOME DATABASE bypassed SHOW DATABASE privilege authorization")
	}
	user, ok := server.lookupUser("alice")
	if !ok || user.HomeDatabase != "reports" {
		t.Fatalf("persisted user home database = %#v, exists=%v", user, ok)
	}
	cs := &connState{}
	if !server.dispatchHello(bufio.NewWriter(&response), cs, &bolt.PackStruct{Fields: []any{map[string]any{"principal": "alice", "credentials": "secret"}}}) {
		t.Fatal("HELLO rejected a valid user")
	}
	if cs.database != "reports" {
		t.Fatalf("Bolt default database = %q, want home alias reports", cs.database)
	}
	current := server.showCurrentUser(&connState{principal: "alice"})
	if current.Rows[0][4] != "reports" {
		t.Fatalf("SHOW CURRENT USER home database = %#v", current.Rows[0][4])
	}
	if err := manager.Stop("analytics"); err != nil {
		t.Fatal(err)
	}
	response.Reset()
	if server.dispatchHello(bufio.NewWriter(&response), &connState{}, &bolt.PackStruct{Fields: []any{map[string]any{"principal": "carol", "credentials": "secret"}}}) {
		t.Fatal("HELLO accepted a user whose home database is stopped")
	}
	server = NewServerWithManagerUsers(manager, "neo4j", nil)
	admin = &connState{principal: "admin", roles: []string{"admin"}}
	if _, handled, err := server.executeAdminQueryWithParams(admin, "ALTER USER alice REMOVE HOME DATABASE", nil); err != nil || !handled {
		t.Fatalf("remove home database: handled=%v err=%v", handled, err)
	}
	user, ok = server.lookupUser("alice")
	if !ok || user.HomeDatabase != "" {
		t.Fatalf("removed home database = %#v, exists=%v", user, ok)
	}
}

func TestCustomRolePrivilegeLifecycleAndCommandRendering(t *testing.T) {
	d, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	s := NewServerWithUsers(d, "neo4j", map[string]User{
		"admin": {Password: "secret", Roles: []string{"admin"}},
		"alice": {Password: "secret", Roles: []string{"reader"}},
	})
	admin := &connState{principal: "admin", roles: []string{"admin"}}
	run := func(query string, wantErr bool) *cypher.Result {
		result, handled, err := s.executeAdminQueryWithParams(admin, query, nil)
		if !handled || (err != nil) != wantErr {
			t.Fatalf("query %q handled=%v err=%v, want error=%v", query, handled, err, wantErr)
		}
		return result
	}
	run("CREATE ROLE auditors", false)
	run("CREATE ROLE auditors IF NOT EXISTS", false)
	run("CREATE ROLE auditors", true)
	run("CREATE ROLE reader", true)
	run("GRANT SHOW DATABASE ON DBMS TO auditors", false)
	shown := run("SHOW ROLE auditors PRIVILEGES AS COMMANDS", false)
	if shown == nil || len(shown.Rows) != 1 || !strings.Contains(shown.Rows[0][0].(string), "ON DBMS") {
		t.Fatalf("custom role commands = %#v", shown)
	}
	run("GRANT ROLE auditors TO alice", false)
	run("DROP ROLE auditors", true)
	run("REVOKE ROLE auditors FROM alice", false)
	run("DROP ROLE auditors", false)
	run("DROP ROLE auditors IF EXISTS", false)
	run("DROP ROLE missing IF EXISTS", false)
	run("DROP ROLE missing", true)
	run("DROP ROLE reader", true)
	run("CREATE IMMUTABLE ROLE protected", false)
	run("CREATE IMMUTABLE ROLE protected IF NOT EXISTS", false)
	immutable := run("SHOW ROLES YIELD role, immutable WHERE role = 'protected' RETURN role, immutable", false)
	if !reflect.DeepEqual(immutable.Rows, [][]any{{"protected", true}}) {
		t.Fatalf("immutable role metadata = %#v", immutable.Rows)
	}
	filteredRoles, handled, err := s.executeAdminQueryWithParams(admin, "SHOW ROLES WHERE role = 'protected'", nil)
	if err != nil || !handled || !reflect.DeepEqual(filteredRoles.Rows, [][]any{{"protected"}}) {
		t.Fatalf("SHOW ROLES without YIELD filter = %#v handled=%v err=%v", filteredRoles, handled, err)
	}
	filteredRoleCommands, handled, err := s.executeAdminQueryWithParams(admin, "SHOW ROLES AS COMMANDS WHERE role = 'protected'", nil)
	if err != nil || !handled || filteredRoleCommands.RowCount() != 1 || filteredRoleCommands.Rows[0][1] != "protected" {
		t.Fatalf("SHOW ROLES AS COMMANDS without YIELD filter = %#v handled=%v err=%v", filteredRoleCommands, handled, err)
	}
	run("GRANT READ ON GRAPH * TO protected", true)
	run("DROP ROLE protected", true)
	run("RENAME ROLE protected TO protected_renamed", true)
	reloaded := NewServerWithUsers(d, "neo4j", map[string]User{"admin": {Password: "secret", Roles: []string{"admin"}}})
	restored := reloaded.showRoles(false, false, false, true, false)
	foundImmutable := false
	for _, row := range restored.Rows {
		if row[0] == "protected" && row[1] == true {
			foundImmutable = true
		}
	}
	if !foundImmutable {
		t.Fatalf("immutable role flag did not survive reload: %#v", restored)
	}
	run("CREATE ROLE rollback_role", false)
	s.usersPath = filepath.Join(t.TempDir(), "missing", "auth.json")
	run("DROP ROLE rollback_role", true)
	if _, exists := s.rolePrivileges["rollback_role"]; !exists {
		t.Fatal("failed role persistence did not restore the role in memory")
	}

	broken := &Server{users: map[string]User{"admin": {Roles: []string{"admin"}}}, usersPath: filepath.Join(t.TempDir(), "missing", "auth.json")}
	if _, handled, err := broken.createRole("unpersisted", false); !handled || err == nil {
		t.Fatalf("failed custom-role persistence handled=%v err=%v", handled, err)
	}
	if _, exists := broken.rolePrivileges["unpersisted"]; exists {
		t.Fatal("failed custom-role persistence left an in-memory role")
	}
}

func TestRoleRenamePersistsPrivilegesAndAssignments(t *testing.T) {
	d, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	s := NewServerWithUsers(d, "neo4j", map[string]User{
		"admin":    {Password: "secret", Roles: []string{"admin"}},
		"alice":    {Password: "secret", Roles: []string{"reader"}},
		"operator": {Password: "secret", Roles: []string{"renamer"}},
	})
	admin := &connState{principal: "admin", roles: []string{"admin"}}
	run := func(query string, wantErr bool) {
		_, handled, err := s.executeAdminQueryWithParams(admin, query, nil)
		if !handled || (err != nil) != wantErr {
			t.Fatalf("query %q handled=%v err=%v; want error=%v", query, handled, err, wantErr)
		}
	}
	run("CREATE ROLE analysts", false)
	run("CREATE ROLE renamer", false)
	run("GRANT SHOW DATABASE ON DBMS TO analysts", false)
	run("GRANT ROLE analysts TO alice", false)
	run("GRANT RENAME ROLE ON DBMS TO renamer", false)
	if err := s.authorizeQuery(&connState{principal: "operator", roles: []string{"renamer"}}, "RENAME ROLE analysts TO analysts_v2"); err != nil {
		t.Fatalf("RENAME ROLE privilege was not enforced: %v", err)
	}
	run("RENAME ROLE analysts TO analysts_v2", false)
	if err := s.authorizeQuery(&connState{principal: "alice", roles: []string{"reader"}}, "SHOW DATABASES"); err != nil {
		t.Fatalf("renamed role lost the assigned privilege: %v", err)
	}
	alice, ok := s.lookupUser("alice")
	if !ok || !reflect.DeepEqual(alice.Roles, []string{"reader", "analysts_v2"}) {
		t.Fatalf("role assignment after rename = %#v, exists=%v", alice.Roles, ok)
	}
	commands, handled, err := s.executeAdminQueryWithParams(admin, "SHOW ROLE analysts_v2 PRIVILEGES AS COMMANDS", nil)
	if err != nil || !handled || len(commands.Rows) != 1 || !strings.Contains(commands.Rows[0][0].(string), "TO analysts_v2") {
		t.Fatalf("renamed role privileges = %#v handled=%v err=%v", commands, handled, err)
	}
	run("RENAME ROLE missing IF EXISTS TO unused", false)
	run("RENAME ROLE analysts_v2 TO reader", true)
	run("RENAME ROLE reader TO reader_v2", true)
	reloaded := NewServerWithUsers(d, "neo4j", nil)
	restoredAlice, ok := reloaded.lookupUser("alice")
	if !ok || !reflect.DeepEqual(restoredAlice.Roles, []string{"reader", "analysts_v2"}) {
		t.Fatalf("renamed role assignment after reload = %#v, exists=%v", restoredAlice.Roles, ok)
	}
	if _, exists := reloaded.rolePrivileges["analysts"]; exists {
		t.Fatal("old role name remained after reload")
	}
	if privileges := reloaded.rolePrivileges["analysts_v2"]; len(privileges) != 1 || privileges[0].Action != "SHOW DATABASE" {
		t.Fatalf("renamed role privileges after reload = %#v", privileges)
	}
}

func TestCreateRoleCopiesPrivilegeSnapshot(t *testing.T) {
	d, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	s := NewServerWithUsers(d, "neo4j", map[string]User{
		"admin": {Password: "secret", Roles: []string{"admin"}},
		"alice": {Password: "secret", Roles: []string{"reader"}},
	})
	admin := &connState{principal: "admin", roles: []string{"admin"}}
	run := func(query string, wantErr bool) {
		_, handled, err := s.executeAdminQueryWithParams(admin, query, nil)
		if !handled || (err != nil) != wantErr {
			t.Fatalf("query %q handled=%v err=%v; want error=%v", query, handled, err, wantErr)
		}
	}
	run("CREATE ROLE source", false)
	run("GRANT SHOW DATABASE ON DBMS TO source", false)
	run("CREATE ROLE clone AS COPY OF source", false)
	run("GRANT ROLE clone TO alice", false)
	run("REVOKE GRANT SHOW DATABASE ON DBMS FROM source", false)
	if err := s.authorizeQuery(&connState{principal: "alice", roles: []string{"reader"}}, "SHOW DATABASES"); err != nil {
		t.Fatalf("copied privilege changed when source changed: %v", err)
	}
	run("CREATE ROLE read_copy AS COPY OF reader", false)
	run("REVOKE ROLE reader FROM alice", false)
	run("GRANT ROLE read_copy TO alice", false)
	if err := s.authorizeQuery(&connState{principal: "alice", roles: []string{"reader"}}, "MATCH (n) RETURN n"); err != nil {
		t.Fatalf("copy of built-in reader lost data-read capability: %v", err)
	}
	run("CREATE IMMUTABLE ROLE frozen_clone AS COPY OF source", false)
	run("GRANT SHOW DATABASE ON DBMS TO frozen_clone", true)
	reloaded := NewServerWithUsers(d, "neo4j", nil)
	restoredAlice, ok := reloaded.lookupUser("alice")
	if !ok || !reflect.DeepEqual(restoredAlice.Roles, []string{"clone", "read_copy"}) {
		t.Fatalf("copied roles after reload = %#v, exists=%v", restoredAlice.Roles, ok)
	}
	if got := reloaded.rolePrivileges["clone"]; len(got) != 1 || got[0].Action != "SHOW DATABASE" {
		t.Fatalf("copied custom privilege after reload = %#v", got)
	}
	if got := reloaded.rolePrivileges["read_copy"]; len(got) != 5 || got[0].Action != "ACCESS" {
		t.Fatalf("copied built-in privilege profile after reload = %#v", got)
	}
}

func TestCreateOrReplaceRoleIsAtomicAndAuthorized(t *testing.T) {
	d, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	s := NewServerWithUsers(d, "neo4j", map[string]User{
		"admin":    {Password: "secret", Roles: []string{"admin"}},
		"alice":    {Password: "secret", Roles: []string{"reader"}},
		"operator": {Password: "secret", Roles: []string{"role_creator"}},
	})
	admin := &connState{principal: "admin", roles: []string{"admin"}}
	run := func(query string, wantErr bool) {
		_, handled, err := s.executeAdminQueryWithParams(admin, query, nil)
		if !handled || (err != nil) != wantErr {
			t.Fatalf("query %q handled=%v err=%v; want error=%v", query, handled, err, wantErr)
		}
	}
	run("CREATE ROLE role_creator", false)
	run("GRANT CREATE ROLE ON DBMS TO role_creator", false)
	run("CREATE ROLE replaceable", false)
	run("GRANT SHOW DATABASE ON DBMS TO replaceable", false)
	run("CREATE ROLE replacement_source", false)
	run("GRANT SHOW USER ON DBMS TO replacement_source", false)
	if err := s.authorizeQuery(&connState{principal: "operator", roles: []string{"role_creator"}}, "CREATE OR REPLACE ROLE replaceable AS COPY OF replacement_source"); err == nil {
		t.Fatal("CREATE OR REPLACE ROLE succeeded without DROP ROLE")
	}
	run("GRANT DROP ROLE ON DBMS TO role_creator", false)
	if err := s.authorizeQuery(&connState{principal: "operator", roles: []string{"role_creator"}}, "CREATE OR REPLACE ROLE replaceable AS COPY OF replacement_source"); err != nil {
		t.Fatalf("CREATE OR REPLACE ROLE rejected both required privileges: %v", err)
	}
	run("CREATE OR REPLACE ROLE replaceable AS COPY OF replacement_source", false)
	if got := s.rolePrivileges["replaceable"]; len(got) != 1 || got[0].Action != "SHOW USER" {
		t.Fatalf("replaced role privilege snapshot = %#v", got)
	}
	run("GRANT ROLE replaceable TO alice", false)
	run("CREATE OR REPLACE ROLE replaceable", true)
	run("CREATE OR REPLACE IMMUTABLE ROLE frozen", false)
	run("CREATE OR REPLACE ROLE frozen", true)
	reloaded := NewServerWithUsers(d, "neo4j", nil)
	if got := reloaded.rolePrivileges["replaceable"]; len(got) != 1 || got[0].Action != "SHOW USER" {
		t.Fatalf("replaced role was not durably committed: %#v", got)
	}
	if !reloaded.immutableRoles["frozen"] {
		t.Fatal("CREATE OR REPLACE IMMUTABLE ROLE did not persist immutable state")
	}
	if _, exists := reloaded.rolePrivileges["replaceable"]; !exists {
		t.Fatal("role replacement lost the target role")
	}
}

func TestPrivilegeAdministrationAndEnforcement(t *testing.T) {
	d, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	s := NewServerWithUsers(d, "neo4j", map[string]User{
		"admin": {Password: "secret", Roles: []string{"admin"}},
		"alice": {Password: "secret", Roles: []string{"reader"}},
	})
	admin := &connState{principal: "admin", roles: []string{"admin"}}
	if _, handled, err := s.executeAdminQueryWithParams(admin, "DENY READ ON GRAPH * TO reader", nil); err != nil || !handled {
		t.Fatalf("DENY privilege: handled=%v err=%v", handled, err)
	}
	if err := s.authorizeQuery(&connState{principal: "alice", roles: []string{"reader"}}, "MATCH (n) RETURN n.secret"); err != nil {
		t.Fatalf("DENY READ should mask the property rather than reject the query: %v", err)
	}
	if _, handled, err := s.executeAdminQueryWithParams(admin, "GRANT READ ON GRAPH * TO reader", nil); err != nil || !handled {
		t.Fatalf("GRANT privilege: handled=%v err=%v", handled, err)
	}
	if _, handled, err := s.executeAdminQueryWithParams(admin, "REVOKE DENY READ ON GRAPH * FROM reader", nil); err != nil || !handled {
		t.Fatalf("REVOKE DENY privilege: handled=%v err=%v", handled, err)
	}
	if err := s.authorizeQuery(&connState{principal: "alice", roles: []string{"reader"}}, "MATCH (n) RETURN n.secret"); err != nil {
		t.Fatalf("GRANT did not allow READ after DENY was revoked: %v", err)
	}
	shown, handled, err := s.executeAdminQueryWithParams(admin, "SHOW PRIVILEGES", nil)
	if err != nil || !handled || len(shown.Rows) < 5 {
		t.Fatalf("SHOW PRIVILEGES = %#v handled=%v err=%v", shown, handled, err)
	}
	wantPrivilegeColumns := []string{"access", "action", "resource", "graph", "segment", "role", "immutable"}
	if !reflect.DeepEqual(shown.Columns, wantPrivilegeColumns) {
		t.Fatalf("SHOW PRIVILEGES columns = %v; want Neo4j columns %v", shown.Columns, wantPrivilegeColumns)
	}
	showAll, handled, err := s.executeAdminQueryWithParams(admin, "SHOW ALL PRIVILEGES", nil)
	if err != nil || !handled || !reflect.DeepEqual(showAll.Rows, shown.Rows) {
		t.Fatalf("SHOW ALL PRIVILEGES = %#v handled=%v err=%v; SHOW PRIVILEGES = %#v", showAll, handled, err, shown)
	}
	showAllPipeline, handled, err := s.executeAdminQueryWithParams(admin, "SHOW ALL PRIVILEGES YIELD role, action, resource, segment WHERE role = 'reader' RETURN role, action, resource, segment ORDER BY action, segment", nil)
	if err != nil || !handled || len(showAllPipeline.Rows) != 6 {
		t.Fatalf("SHOW ALL PRIVILEGES pipeline = %#v handled=%v err=%v", showAllPipeline, handled, err)
	}
	filtered, handled, err := s.executeAdminQueryWithParams(admin, "SHOW PRIVILEGES YIELD role, action, resource, segment WHERE role = 'reader' RETURN role, action, resource, segment ORDER BY action, segment", nil)
	if err != nil || !handled || len(filtered.Rows) != 6 {
		t.Fatalf("SHOW PRIVILEGES pipeline = %#v handled=%v err=%v", filtered, handled, err)
	}
	filteredWithoutYield, handled, err := s.executeAdminQueryWithParams(admin, "SHOW PRIVILEGES WHERE role = 'reader'", nil)
	if err != nil || !handled || len(filteredWithoutYield.Rows) != 6 {
		t.Fatalf("SHOW PRIVILEGES without YIELD filter = %#v handled=%v err=%v", filteredWithoutYield, handled, err)
	}
	for _, row := range filteredWithoutYield.Rows {
		if row[5] != "reader" {
			t.Errorf("SHOW PRIVILEGES without YIELD returned other role: %#v", row)
		}
	}
	filteredCommandRows, handled, err := s.executeAdminQueryWithParams(admin, "SHOW PRIVILEGES AS COMMANDS WHERE command CONTAINS 'MATCH'", nil)
	if err != nil || !handled || filteredCommandRows.RowCount() == 0 {
		t.Fatalf("SHOW PRIVILEGES AS COMMANDS without YIELD = %#v handled=%v err=%v", filteredCommandRows, handled, err)
	}
	readGrantFound := false
	for _, row := range filtered.Rows {
		if row[1] == "match" && row[2] == "all_properties" && row[3] == "ELEMENT(*)" {
			readGrantFound = true
		}
	}
	if !readGrantFound {
		t.Fatalf("SHOW PRIVILEGES pipeline omitted custom READ grant: %#v", filtered.Rows)
	}
	commands, handled, err := s.executeAdminQueryWithParams(admin, "SHOW ROLE reader PRIVILEGES AS COMMANDS YIELD command RETURN command", nil)
	if err != nil || !handled || len(commands.Rows) != 6 {
		t.Fatalf("SHOW ROLE PRIVILEGES AS COMMANDS pipeline = %#v handled=%v err=%v", commands, handled, err)
	}
	readCommandFound := false
	for _, row := range commands.Rows {
		if strings.Contains(row[0].(string), "GRANT READ") {
			readCommandFound = true
		}
	}
	if !readCommandFound {
		t.Fatalf("SHOW ROLE PRIVILEGES omitted custom READ grant: %#v", commands.Rows)
	}
	commandMetadata, handled, err := s.executeAdminQueryWithParams(admin, "SHOW ROLE reader PRIVILEGES AS COMMANDS", nil)
	wantCommandColumns := []string{"command"}
	if err != nil || !handled || !reflect.DeepEqual(commandMetadata.Columns, wantCommandColumns) {
		t.Fatalf("SHOW ROLE PRIVILEGES AS COMMANDS columns = %#v handled=%v err=%v; want %v", commandMetadata, handled, err, wantCommandColumns)
	}
	commandDetails, handled, err := s.executeAdminQueryWithParams(admin, "SHOW ROLE reader PRIVILEGES AS COMMANDS YIELD *", nil)
	wantCommandDetailColumns := []string{"command", "access", "action", "roles", "immutable"}
	if err != nil || !handled || !reflect.DeepEqual(commandDetails.Columns, wantCommandDetailColumns) {
		t.Fatalf("SHOW ROLE PRIVILEGES AS COMMANDS YIELD * columns = %#v handled=%v err=%v; want %v", commandDetails, handled, err, wantCommandDetailColumns)
	}
	multipleRolePrivileges, handled, err := s.executeAdminQueryWithParams(admin, "SHOW ROLES reader, editor PRIVILEGES", nil)
	if err != nil || !handled || len(multipleRolePrivileges.Rows) == 0 {
		t.Fatalf("SHOW ROLES with privilege selectors = %#v handled=%v err=%v", multipleRolePrivileges, handled, err)
	}
	shownRoles := map[string]bool{}
	for _, row := range multipleRolePrivileges.Rows {
		shownRoles[row[5].(string)] = true
	}
	if !shownRoles["reader"] || !shownRoles["editor"] || len(shownRoles) != 2 {
		t.Fatalf("SHOW ROLES privileges selected the wrong roles: %#v", shownRoles)
	}
	multipleRoleCommands, handled, err := s.executeAdminQueryWithParams(admin, "SHOW ROLES reader, editor PRIVILEGES AS COMMANDS YIELD command RETURN command", nil)
	if err != nil || !handled || len(multipleRoleCommands.Rows) == 0 {
		t.Fatalf("SHOW ROLES privileges command pipeline = %#v handled=%v err=%v", multipleRoleCommands, handled, err)
	}
	readerCommand, editorCommand := false, false
	for _, row := range multipleRoleCommands.Rows {
		command := row[0].(string)
		readerCommand = readerCommand || strings.HasSuffix(command, " TO reader")
		editorCommand = editorCommand || strings.HasSuffix(command, " TO editor")
	}
	if !readerCommand || !editorCommand {
		t.Fatalf("SHOW ROLES privileges command output omitted a requested role: %#v", multipleRoleCommands.Rows)
	}
	roles, handled, err := s.executeAdminQueryWithParams(admin, "SHOW ROLES", nil)
	if err != nil || !handled || len(roles.Rows) < 6 {
		t.Fatalf("SHOW ROLES = %#v handled=%v err=%v", roles, handled, err)
	}
	roleMembers, handled, err := s.executeAdminQueryWithParams(admin, "SHOW POPULATED ROLES WITH USERS YIELD role, member WHERE member = 'alice' RETURN role, member ORDER BY role", nil)
	if err != nil || !handled || !reflect.DeepEqual(roleMembers.Rows, [][]any{{"PUBLIC", "alice"}, {"reader", "alice"}}) {
		t.Fatalf("SHOW POPULATED ROLES WITH USERS pipeline = %#v handled=%v err=%v", roleMembers, handled, err)
	}
	roleCommands, handled, err := s.executeAdminQueryWithParams(admin, "SHOW POPULATED ROLES WITH USERS AS COMMANDS YIELD command, role, member WHERE member = 'alice' RETURN command", nil)
	if err != nil || !handled || !reflect.DeepEqual(roleCommands.Rows, [][]any{{"GRANT ROLE reader TO alice"}}) {
		t.Fatalf("SHOW POPULATED ROLES WITH USERS AS COMMANDS = %#v handled=%v err=%v", roleCommands, handled, err)
	}
}

func TestShowOwnPrivilegesNeedsNoShowPrivilegeGrant(t *testing.T) {
	database, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	server := NewServerWithUsers(database, "neo4j", map[string]User{
		"alice": {Password: "alice-secret", Roles: []string{"reader"}},
		"bob":   {Password: "bob-secret", Roles: []string{"reader"}},
	})
	alice := &connState{principal: "alice", roles: []string{"reader"}}
	for _, query := range []string{"SHOW USER PRIVILEGES", "SHOW USER alice PRIVILEGES"} {
		if err := server.authorizeQuery(alice, query); err != nil {
			t.Errorf("own-privilege query %q rejected without grants: %v", query, err)
		}
	}
	if err := server.authorizeQuery(alice, "SHOW USER bob PRIVILEGES"); err == nil {
		t.Fatal("showing another user's privileges succeeded without grants")
	}
	server.rolePrivileges["reader"] = []Privilege{{Effect: "GRANT", Scope: "DBMS", Action: "SHOW PRIVILEGE"}}
	if err := server.authorizeQuery(alice, "SHOW USER bob PRIVILEGES"); err == nil {
		t.Fatal("SHOW PRIVILEGE alone authorized listing another user's privileges")
	}
	server.rolePrivileges["reader"] = append(server.rolePrivileges["reader"], Privilege{Effect: "GRANT", Scope: "DBMS", Action: "SHOW USER"})
	if err := server.authorizeQuery(alice, "SHOW USER bob PRIVILEGES"); err != nil {
		t.Fatalf("both SHOW PRIVILEGE and SHOW USER grants rejected another user's privileges: %v", err)
	}
}

func TestGranularAlterUserPrivilegesAreEnforcedByField(t *testing.T) {
	database, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	server := NewServerWithUsers(database, "neo4j", map[string]User{
		"admin":  {Password: "secret", Roles: []string{"admin"}},
		"alice":  {Password: "secret", Roles: []string{"user_operator"}},
		"target": {Password: "secret", Roles: []string{"reader"}},
	})
	admin := &connState{principal: "admin", roles: []string{"admin"}, database: "neo4j"}
	alice := &connState{principal: "alice", roles: []string{"user_operator"}, database: "neo4j"}
	for _, statement := range []string{
		"CREATE ROLE user_operator",
		"GRANT SET USER STATUS ON DBMS TO user_operator",
	} {
		if _, handled, err := server.executeAdminQueryWithParams(admin, statement, nil); err != nil || !handled {
			t.Fatalf("admin statement %q handled=%v err=%v", statement, handled, err)
		}
	}
	if err := server.authorizeQuery(alice, "ALTER USER target SET STATUS SUSPENDED"); err != nil {
		t.Fatalf("SET USER STATUS privilege rejected its operation: %v", err)
	}
	combined := "ALTER USER target SET PASSWORD 'combined-secret' CHANGE NOT REQUIRED SET STATUS SUSPENDED SET HOME DATABASE neo4j"
	if err := server.authorizeQuery(alice, combined); err == nil {
		t.Fatal("SET USER STATUS alone authorized a combined password/status/home mutation")
	}
	for _, query := range []string{
		"ALTER USER target SET PASSWORD 'new-secret'",
		"ALTER USER target IF EXISTS SET PASSWORD 'new-secret'",
		"ALTER USER target SET AUTH 'native' { SET PASSWORD 'new-secret' }",
		"ALTER USER target IF EXISTS SET AUTH 'native' { SET PASSWORD 'new-secret' }",
		"ALTER USER target SET HOME DATABASE neo4j",
		"ALTER USER target IF EXISTS SET HOME DATABASE neo4j",
	} {
		if err := server.authorizeQuery(alice, query); err == nil {
			t.Errorf("status-only privilege authorized unrelated user mutation %q", query)
		}
	}
	for _, action := range []string{"SET PASSWORDS", "SET AUTH", "SET USER HOME DATABASE"} {
		statement := "GRANT " + action + " ON DBMS TO user_operator"
		if _, handled, err := server.executeAdminQueryWithParams(admin, statement, nil); err != nil || !handled {
			t.Fatalf("grant %q handled=%v err=%v", action, handled, err)
		}
	}
	for _, query := range []string{
		"ALTER USER target SET PASSWORD 'new-secret'",
		"ALTER USER target IF EXISTS SET PASSWORD 'new-secret'",
		"ALTER USER target SET AUTH 'native' { SET PASSWORD 'new-secret' }",
		"ALTER USER target IF EXISTS SET AUTH 'native' { SET PASSWORD 'new-secret' }",
		"ALTER USER target REMOVE HOME DATABASE",
		"ALTER USER target IF EXISTS REMOVE HOME DATABASE",
	} {
		if err := server.authorizeQuery(alice, query); err != nil {
			t.Errorf("specific privilege rejected authorized user mutation %q: %v", query, err)
		}
	}
	if err := server.authorizeQuery(alice, combined); err != nil {
		t.Fatalf("combined ALTER USER with all granular privileges was rejected: %v", err)
	}
	if _, handled, err := server.executeAdminQueryWithParams(admin, combined, nil); err != nil || !handled {
		t.Fatalf("combined ALTER USER handled=%v err=%v", handled, err)
	}
	updated, ok := server.lookupUser("target")
	if !ok || !verifyPassword(updated, "combined-secret") || updated.PasswordChangeRequired || !updated.Suspended || updated.HomeDatabase != "neo4j" {
		t.Fatalf("combined ALTER USER did not atomically update requested fields: %#v", updated)
	}
	if _, handled, err := server.executeAdminQueryWithParams(admin, "ALTER USER missing IF EXISTS SET STATUS ACTIVE", nil); err != nil || !handled {
		t.Fatalf("ALTER USER IF EXISTS for missing user handled=%v err=%v", handled, err)
	}
	privileges, handled, err := server.executeAdminQueryWithParams(admin, "SHOW SUPPORTED PRIVILEGES", nil)
	if err != nil || !handled {
		t.Fatalf("SHOW SUPPORTED PRIVILEGES handled=%v err=%v", handled, err)
	}
	wanted := map[string]bool{"set passwords": false, "set auth": false, "set user status": false, "set user home database": false}
	for _, row := range privileges.Rows {
		if action, ok := row[0].(string); ok {
			if _, exists := wanted[action]; exists {
				wanted[action] = true
			}
		}
	}
	for action, seen := range wanted {
		if !seen {
			t.Errorf("SHOW SUPPORTED PRIVILEGES omitted %q", action)
		}
	}
}

func TestDynamicLabelPrivilegesResolveConstantExpressionsAndFailClosed(t *testing.T) {
	d, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := d.Query(`CREATE (:Existing {nextLabel: 'Other', existingProp: 'before'}), (:Existing {nextLabel: 'Secret'}), (:Source {nextType: 'Knows'}), (:Source {nextType: 'Secret'}), (:Target)`); err != nil {
		t.Fatal(err)
	}
	s := NewServerWithUsers(d, "neo4j", map[string]User{
		"admin": {Password: "secret", Roles: []string{"admin"}},
		"alice": {Password: "secret", Roles: []string{"analyst"}},
	})
	admin := &connState{principal: "admin", roles: []string{"admin"}, database: "neo4j"}
	alice := &connState{principal: "alice", roles: []string{"analyst"}, database: "neo4j"}
	baseline := d.GraphSnapshot()
	baselineNodeCount, baselineRelCount := len(baseline.Nodes()), len(baseline.Rels())
	for _, statement := range []string{
		"CREATE ROLE analyst",
		"GRANT TRAVERSE ON GRAPH neo4j NODES Existing TO analyst",
		"GRANT SET LABEL ON GRAPH neo4j NODES OTHER TO analyst",
		"GRANT SET LABEL ON GRAPH neo4j NODES Other TO analyst",
		"GRANT REMOVE LABEL ON GRAPH neo4j NODES existing TO analyst",
		"GRANT READ {nextLabel} ON GRAPH neo4j NODES Existing TO analyst",
		"GRANT SET PROPERTY {existingProp} ON GRAPH neo4j NODES Existing TO analyst",
		"GRANT CREATE ON GRAPH neo4j NODES * TO analyst",
		"GRANT CREATE ON GRAPH neo4j RELATIONSHIPS KNOWS TO analyst",
		"GRANT CREATE ON GRAPH neo4j RELATIONSHIPS Knows TO analyst",
		"GRANT TRAVERSE ON GRAPH neo4j NODES Source TO analyst",
		"GRANT TRAVERSE ON GRAPH neo4j NODES Target TO analyst",
		"GRANT READ {nextType} ON GRAPH neo4j NODES Source TO analyst",
	} {
		if _, handled, err := s.executeAdminQueryWithParams(admin, statement, nil); err != nil || !handled {
			t.Fatalf("admin statement %q handled=%v err=%v", statement, handled, err)
		}
	}

	if err := s.authorizeQueryWithParams(alice, `MATCH (n:Existing) SET n:$(toUpper($label))`, cypher.Params{"label": "other"}); err != nil {
		t.Fatalf("parameter-derived dynamic SET LABEL denied despite exact privilege: %v", err)
	}
	if err := s.authorizeQueryWithParams(alice, `MATCH (n:Existing) REMOVE n:$(toLower($label))`, cypher.Params{"label": "EXISTING"}); err != nil {
		t.Fatalf("parameter-derived dynamic REMOVE LABEL denied despite exact privilege: %v", err)
	}
	if err := s.authorizeQueryWithParams(alice, `MATCH (n:Existing) SET n:$(toUpper($label))`, cypher.Params{"label": "secret"}); err == nil {
		t.Fatal("dynamic SET LABEL bypassed label-scoped privilege")
	}
	if err := s.authorizeQueryWithParams(alice, `MATCH (n:Existing) SET n[$property] = 'after'`, cypher.Params{"property": "existingProp"}); err != nil {
		t.Fatalf("constant dynamic property key denied despite exact SET PROPERTY grant: %v", err)
	}
	if err := s.authorizeQueryWithParams(alice, `MATCH (n:Existing) SET n[$property] = 'blocked'`, cypher.Params{"property": "otherProp"}); err == nil {
		t.Fatal("constant dynamic property key bypassed exact SET PROPERTY grant")
	}
	if err := s.authorizeQuery(alice, `MATCH (n:Existing) SET n[n.nextLabel] = 'blocked'`); err == nil {
		t.Fatal("row-dependent dynamic property key bypassed exact SET PROPERTY grant")
	}
	if err := s.authorizeQuery(alice, `MATCH (n:Existing) WHERE n.nextLabel = 'Other' SET n:$(n.nextLabel)`); err != nil {
		t.Fatalf("row-derived token with its specific SET LABEL grant was denied: %v", err)
	}
	if err := s.authorizeQueryWithParams(alice, `MATCH (n:Existing) SET n:$(n.nextLabel)`, cypher.Params{}); err == nil {
		t.Fatal("row-derived dynamic SET LABEL bypassed label-scoped privilege")
	}
	if err := s.authorizeQueryWithParams(alice, `CREATE ()-[:$(toUpper($typ))]->()`, cypher.Params{"typ": "knows"}); err != nil {
		t.Fatalf("parameter-derived dynamic relationship type denied despite exact privilege: %v", err)
	}
	if err := s.authorizeQueryWithParams(alice, `CREATE ()-[:$(toUpper($typ))]->()`, cypher.Params{"typ": "secret"}); err == nil {
		t.Fatal("dynamic relationship type bypassed type-scoped CREATE privilege")
	}
	relationshipWrite := `MATCH (a:Source) WHERE a.nextType = 'Knows' MATCH (b:Target) CREATE (a)-[:$(a.nextType)]->(b)`
	parsedRelationshipWrite, parseErr := cypher.Parse(relationshipWrite)
	if parseErr != nil {
		t.Fatal(parseErr)
	}
	if err := s.authorizeQuery(alice, relationshipWrite); err != nil {
		base := queryPrivilegeRequirements(parsedRelationshipWrite, relationshipWrite, nil)
		resolved, supported := s.resolveDynamicWritePrivilegeRequirements(alice, parsedRelationshipWrite, relationshipWrite, nil, base)
		t.Fatalf("row-derived relationship type with its specific CREATE grant was denied: %v; requirements=%#v resolved=%#v supported=%t", err, base, resolved, supported)
	}
	afterPreflight := d.GraphSnapshot()
	if gotNodes, gotRels := len(afterPreflight.Nodes()), len(afterPreflight.Rels()); gotNodes != baselineNodeCount || gotRels != baselineRelCount {
		t.Fatalf("authorization preflight mutated the database: nodes %d -> %d, relationships %d -> %d", baselineNodeCount, gotNodes, baselineRelCount, gotRels)
	}
	if err := s.authorizeQuery(alice, `MATCH (a:Source) MATCH (b:Target) CREATE (a)-[:$(a.nextType)]->(b)`); err == nil {
		t.Fatal("row-derived relationship type bypassed the type-scoped CREATE privilege")
	}
}

func TestComplexDynamicLabelExpressionUsesWildcardPrivilege(t *testing.T) {
	query, err := cypher.Parse(`MATCH (n:Public|$(toUpper($label))) RETURN n`)
	if err != nil {
		t.Fatal(err)
	}
	requirements := queryPrivilegeRequirements(query, `MATCH (n:Public|$(toUpper($label))) RETURN n`, cypher.Params{"label": "private"})
	for _, requirement := range requirements {
		if requirement.Scope == "GRAPH" && requirement.Action == "TRAVERSE" && requirement.EntityKind == "NODE" && requirement.Element == "*" {
			return
		}
	}
	t.Fatalf("complex dynamic label expression lacked wildcard traversal requirement: %#v", requirements)
}

func TestHomeGraphAndDatabasePrivilegesFollowUserHomeDatabase(t *testing.T) {
	manager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	if err := manager.Create("analytics"); err != nil {
		t.Fatal(err)
	}
	if err := manager.CreateAlias("reports", "analytics"); err != nil {
		t.Fatal(err)
	}
	server := NewServerWithManagerUsers(manager, "neo4j", map[string]User{
		"admin": {Password: "secret", Roles: []string{"admin"}},
		"alice": {Password: "secret", Roles: []string{"home_reader"}, HomeDatabase: "reports"},
		"bob":   {Password: "secret", Roles: []string{"home_reader"}},
	})
	admin := &connState{principal: "admin", roles: []string{"admin"}}
	for _, query := range []string{
		"CREATE ROLE home_reader",
		"GRANT READ ON HOME GRAPH TO home_reader",
		"GRANT SHOW TRANSACTION (bob) ON HOME DATABASE TO home_reader",
		"GRANT SET DATABASE ACCESS ON HOME DATABASE TO home_reader",
	} {
		if _, handled, err := server.executeAdminQueryWithParams(admin, query, nil); err != nil || !handled {
			t.Fatalf("admin query %q: handled=%v err=%v", query, handled, err)
		}
	}
	read := privilegeRequirement{Scope: "GRAPH", Action: "READ", Element: "*"}
	if granted, denied := server.rolePrivilegeFlagsForUser([]string{"home_reader"}, "alice", "analytics", read); !granted || denied {
		t.Fatalf("HOME GRAPH did not follow alias to analytics: granted=%v denied=%v", granted, denied)
	}
	if granted, denied := server.rolePrivilegeFlagsForUser([]string{"home_reader"}, "alice", "neo4j", read); granted || denied {
		t.Fatalf("HOME GRAPH leaked to the non-home graph: granted=%v denied=%v", granted, denied)
	}
	alice := &connState{principal: "alice", roles: []string{"home_reader"}, database: "analytics"}
	if !server.transactionPrivilegeAllows(alice, "analytics", "bob", "SHOW TRANSACTION") {
		t.Fatal("HOME DATABASE transaction grant did not follow Alice's home database")
	}
	if server.transactionPrivilegeAllows(alice, "neo4j", "bob", "SHOW TRANSACTION") {
		t.Fatal("HOME DATABASE transaction grant leaked outside Alice's home database")
	}
	if err := server.authorizeQuery(alice, "ALTER DATABASE analytics SET ACCESS READ ONLY"); err != nil {
		t.Fatalf("HOME DATABASE SET DATABASE ACCESS grant did not follow alias to analytics: %v", err)
	}
	if err := server.authorizeQuery(alice, "ALTER DATABASE neo4j SET ACCESS READ ONLY"); err == nil {
		t.Fatal("HOME DATABASE SET DATABASE ACCESS grant leaked to the non-home database")
	}
	if _, handled, err := server.executeAdminQueryWithParams(admin, "ALTER USER alice SET HOME DATABASE neo4j", nil); err != nil || !handled {
		t.Fatalf("change Alice's home database: handled=%v err=%v", handled, err)
	}
	if err := server.authorizeQuery(alice, "ALTER DATABASE analytics SET ACCESS READ ONLY"); err == nil {
		t.Fatal("HOME DATABASE SET DATABASE ACCESS grant remained on Alice's former home database")
	}
	if err := server.authorizeQuery(alice, "ALTER DATABASE neo4j SET ACCESS READ ONLY"); err != nil {
		t.Fatalf("HOME DATABASE SET DATABASE ACCESS grant did not follow updated home database: %v", err)
	}
	if granted, denied := server.rolePrivilegeFlagsForUser([]string{"home_reader"}, "alice", "neo4j", read); !granted || denied {
		t.Fatalf("HOME GRAPH did not follow updated home database: granted=%v denied=%v", granted, denied)
	}
	if granted, denied := server.rolePrivilegeFlagsForUser([]string{"home_reader"}, "bob", "neo4j", read); !granted || denied {
		t.Fatalf("unset home database did not resolve to manager default: granted=%v denied=%v", granted, denied)
	}
}

func TestHomeGraphPatternPrivilegeFollowsUserHomeDatabase(t *testing.T) {
	manager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	if err := manager.Create("analytics"); err != nil {
		t.Fatal(err)
	}
	for database, nodes := range map[string]string{
		"analytics": `CREATE (:Person {name: 'Alice-analytics', owner: 'alice'})-[:KNOWS]->(:Person {name: 'Peer-analytics'})-[:WORKS_AT]->(:Company {name: 'Acme-analytics'}), (:Person {name: 'Bob-analytics', owner: 'bob'})`,
		"neo4j":     `CREATE (:Person {name: 'Alice-gql', owner: 'alice'})-[:KNOWS]->(:Person {name: 'Peer-gql'})-[:WORKS_AT]->(:Company {name: 'Acme-gql'}), (:Person {name: 'Bob-gql', owner: 'bob'})`,
	} {
		if _, err := manager.QueryParams(database, nodes, nil); err != nil {
			t.Fatalf("seed %s: %v", database, err)
		}
	}
	server := NewServerWithManagerUsers(manager, "neo4j", map[string]User{
		"admin": {Password: "secret", Roles: []string{"admin"}},
		"alice": {Password: "secret", Roles: []string{"home_reader"}, HomeDatabase: "analytics"},
	})
	admin := &connState{principal: "admin", roles: []string{"admin"}}
	for _, query := range []string{
		"CREATE ROLE home_reader",
		"GRANT MATCH ON HOME GRAPH FOR (n:Person) WHERE n.owner = 'alice' TO home_reader",
		"GRANT MATCH ON HOME GRAPH FOR (a:Person)-[r:KNOWS]->(b:Person)-[s:WORKS_AT]->(c:Company) WHERE a.owner = 'alice' TO home_reader",
	} {
		if _, handled, err := server.executeAdminQueryWithParams(admin, query, nil); err != nil || !handled {
			t.Fatalf("admin query %q: handled=%v err=%v", query, handled, err)
		}
	}
	shown, handled, err := server.executeAdminQuery("SHOW ROLE home_reader PRIVILEGES AS COMMANDS")
	foundPathGrant := false
	if shown != nil {
		for _, row := range shown.Rows {
			foundPathGrant = foundPathGrant || len(row) > 0 && strings.Contains(fmt.Sprint(row[0]), "FOR (a:Person)-[r:KNOWS]->(b:Person)-[s:WORKS_AT]->(c:Company)")
		}
	}
	if err != nil || !handled || shown.RowCount() != 2 || !foundPathGrant {
		t.Fatalf("HOME GRAPH pattern command round-trip = %#v, handled=%v err=%v", shown, handled, err)
	}

	query := `MATCH (n:Person) RETURN n.name ORDER BY n.name`
	for _, test := range []struct {
		database string
		want     [][]any
	}{
		{"analytics", [][]any{{"Alice-analytics"}, {"Peer-analytics"}}},
	} {
		alice := &connState{principal: "alice", roles: []string{"home_reader"}, database: test.database}
		params := cypher.Params{}
		if err := server.authorizeQueryWithParams(alice, query, params); err != nil {
			t.Fatalf("authorize HOME GRAPH pattern on %s: %v", test.database, err)
		}
		result, err := manager.QueryParams(test.database, query, params)
		if err != nil || !reflect.DeepEqual(result.Rows, test.want) {
			t.Fatalf("HOME GRAPH pattern rows on %s = %#v, want %#v, err=%v", test.database, result.Rows, test.want, err)
		}
	}
	pathQuery := `MATCH (a:Person)-[:KNOWS]->(b:Person)-[:WORKS_AT]->(c:Company) RETURN c.name`
	pathParams := cypher.Params{}
	aliceOnAnalytics := &connState{principal: "alice", roles: []string{"home_reader"}, database: "analytics"}
	if err := server.authorizeQueryWithParams(aliceOnAnalytics, pathQuery, pathParams); err != nil {
		t.Fatalf("authorize multi-hop HOME GRAPH selector: %v", err)
	}
	pathResult, err := manager.QueryParams("analytics", pathQuery, pathParams)
	if err != nil || !reflect.DeepEqual(pathResult.Rows, [][]any{{"Acme-analytics"}}) {
		t.Fatalf("multi-hop HOME GRAPH rows = %#v err=%v", pathResult.Rows, err)
	}
	if _, handled, err := server.executeAdminQueryWithParams(admin, "ALTER USER alice SET HOME DATABASE neo4j", nil); err != nil || !handled {
		t.Fatalf("change Alice's home database: handled=%v err=%v", handled, err)
	}
	alice := &connState{principal: "alice", roles: []string{"home_reader"}, database: "neo4j"}
	params := cypher.Params{}
	if err := server.authorizeQueryWithParams(alice, query, params); err != nil {
		t.Fatalf("authorize HOME GRAPH pattern after home database change: %v", err)
	}
	result, err := manager.QueryParams("neo4j", query, params)
	if err != nil || !reflect.DeepEqual(result.Rows, [][]any{{"Alice-gql"}, {"Peer-gql"}}) {
		t.Fatalf("HOME GRAPH pattern did not follow the new home database: %#v, err=%v", result, err)
	}
	pathParams = cypher.Params{}
	if err := server.authorizeQueryWithParams(alice, pathQuery, pathParams); err != nil {
		t.Fatalf("authorize multi-hop HOME GRAPH selector after home change: %v", err)
	}
	pathResult, err = manager.QueryParams("neo4j", pathQuery, pathParams)
	if err != nil || !reflect.DeepEqual(pathResult.Rows, [][]any{{"Acme-gql"}}) {
		t.Fatalf("multi-hop HOME GRAPH selector did not follow new home database: %#v err=%v", pathResult.Rows, err)
	}
	deny := "DENY MATCH ON HOME GRAPH FOR (n:Person) WHERE n.owner = 'alice' TO home_reader"
	if _, handled, err := server.executeAdminQueryWithParams(admin, deny, nil); err != nil || !handled {
		t.Fatalf("deny HOME GRAPH pattern: handled=%v err=%v", handled, err)
	}
	params = cypher.Params{}
	if err := server.authorizeQueryWithParams(alice, query, params); err != nil {
		t.Fatalf("authorize HOME GRAPH pattern with matching DENY: %v", err)
	}
	result, err = manager.QueryParams("neo4j", query, params)
	if err != nil || !reflect.DeepEqual(result.Rows, [][]any{{"Peer-gql"}}) {
		t.Fatalf("HOME GRAPH DENY rows = %#v, err=%v; want only the path-accessible peer", result.Rows, err)
	}
	revoke := "REVOKE DENY MATCH ON HOME GRAPH FOR (n:Person) WHERE n.owner = 'alice' FROM home_reader"
	if _, handled, err := server.executeAdminQueryWithParams(admin, revoke, nil); err != nil || !handled {
		t.Fatalf("revoke HOME GRAPH pattern DENY: handled=%v err=%v", handled, err)
	}
	params = cypher.Params{}
	if err := server.authorizeQueryWithParams(alice, query, params); err != nil {
		t.Fatalf("authorize HOME GRAPH pattern after REVOKE: %v", err)
	}
	result, err = manager.QueryParams("neo4j", query, params)
	if err != nil || !reflect.DeepEqual(result.Rows, [][]any{{"Alice-gql"}, {"Peer-gql"}}) {
		t.Fatalf("HOME GRAPH REVOKE did not restore granted visibility: %#v, err=%v", result.Rows, err)
	}
}

func TestDatabaseAndDBMSPrivilegeScopesAndTransactionUsers(t *testing.T) {
	d, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	s := NewServerWithUsers(d, "neo4j", map[string]User{
		"admin": {Password: "secret", Roles: []string{"admin"}},
		"alice": {Password: "secret", Roles: []string{"reader"}},
	})
	admin := &connState{principal: "admin", roles: []string{"admin"}}
	alice := &connState{principal: "alice", roles: []string{"reader"}, database: "neo4j"}

	if err := s.authorizeQuery(alice, "SHOW ROLES WITH USERS"); err == nil {
		t.Fatal("SHOW ROLES WITH USERS succeeded without SHOW ROLE and SHOW USER")
	}
	if _, handled, err := s.executeAdminQueryWithParams(admin, "GRANT SHOW ROLE ON DBMS TO reader", nil); err != nil || !handled {
		t.Fatalf("grant SHOW ROLE: handled=%v err=%v", handled, err)
	}
	if err := s.authorizeQuery(alice, "SHOW ROLES WITH USERS"); err == nil {
		t.Fatal("SHOW ROLES WITH USERS succeeded without SHOW USER")
	}
	if _, handled, err := s.executeAdminQueryWithParams(admin, "GRANT SHOW USER ON DBMS TO reader", nil); err != nil || !handled {
		t.Fatalf("grant SHOW USER: handled=%v err=%v", handled, err)
	}
	if err := s.authorizeQuery(alice, "SHOW ROLES WITH USERS"); err != nil {
		t.Fatalf("SHOW ROLES WITH USERS rejected both required privileges: %v", err)
	}

	if err := s.authorizeQuery(alice, "SHOW DATABASES"); err == nil {
		t.Fatal("reader without DBMS privilege was allowed to show databases")
	}
	if _, handled, err := s.executeAdminQueryWithParams(admin, "GRANT SHOW DATABASE ON DBMS TO reader", nil); err != nil || !handled {
		t.Fatalf("grant DBMS scope: handled=%v err=%v", handled, err)
	}
	if _, handled, err := s.executeAdminQueryWithParams(admin, "GRANT ALL ON DATABASES * TO reader", nil); err != nil || !handled {
		t.Fatalf("grant ALL database scope: handled=%v err=%v", handled, err)
	}
	if _, handled, err := s.executeAdminQueryWithParams(admin, "GRANT ALL ON DBMS TO reader", nil); err != nil || !handled {
		t.Fatalf("grant ALL DBMS scope: handled=%v err=%v", handled, err)
	}
	if _, handled, err := s.executeAdminQueryWithParams(admin, "REVOKE GRANT ALL ON DATABASES * FROM reader", nil); err != nil || !handled {
		t.Fatalf("revoke ALL database scope: handled=%v err=%v", handled, err)
	}
	if err := s.authorizeQuery(alice, "SHOW DATABASES"); err != nil {
		t.Fatalf("DBMS SHOW DATABASE grant was not enforced: %v", err)
	}

	if _, handled, err := s.executeAdminQueryWithParams(admin, "GRANT SHOW TRANSACTION (alice) ON DATABASE neo4j TO reader", nil); err != nil || !handled {
		t.Fatalf("grant user-filtered transaction visibility: handled=%v err=%v", handled, err)
	}
	if !s.transactionPrivilegeAllows(alice, "neo4j", "alice", "SHOW TRANSACTION") {
		t.Fatal("transaction selector did not allow its named user")
	}
	if !s.transactionPrivilegeAllows(alice, "", "alice", "SHOW TRANSACTION") {
		t.Fatal("empty database selector did not resolve to the default database")
	}
	if s.transactionPrivilegeAllows(alice, "neo4j", "bob", "SHOW TRANSACTION") {
		t.Fatal("transaction selector exposed another user's transaction")
	}
	if !s.transactionPrivilegeAllows(alice, "analytics", "alice", "SHOW TRANSACTION") {
		t.Fatal("users must be able to inspect their own transactions across databases")
	}
	if _, handled, err := s.executeAdminQueryWithParams(admin, "GRANT TERMINATE TRANSACTION (alice) ON DATABASE neo4j TO reader", nil); err != nil || !handled {
		t.Fatalf("grant user-filtered termination: handled=%v err=%v", handled, err)
	}
	if !s.transactionPrivilegeAllows(alice, "neo4j", "alice", "TERMINATE TRANSACTION") || s.transactionPrivilegeAllows(alice, "neo4j", "bob", "TERMINATE TRANSACTION") {
		t.Fatal("termination selector did not enforce the transaction owner")
	}
	if _, handled, err := s.executeAdminQueryWithParams(admin, "DENY SHOW TRANSACTION (alice) ON DATABASE neo4j TO reader", nil); err != nil || !handled {
		t.Fatalf("deny transaction visibility: handled=%v err=%v", handled, err)
	}
	if !s.transactionPrivilegeAllows(alice, "neo4j", "alice", "SHOW TRANSACTION") {
		t.Fatal("transaction visibility DENY blocked the user's own transaction")
	}
	if _, handled, err := s.executeAdminQueryWithParams(admin, "DENY TERMINATE TRANSACTION (alice) ON DATABASE neo4j TO reader", nil); err != nil || !handled {
		t.Fatalf("deny own transaction termination: handled=%v err=%v", handled, err)
	}
	if !s.transactionPrivilegeAllows(alice, "neo4j", "alice", "TERMINATE TRANSACTION") {
		t.Fatal("termination DENY blocked the user's own transaction")
	}
	if !s.transactionPrivilegeAllows(admin, "other", "bob", "TERMINATE TRANSACTION") {
		t.Fatal("admin default transaction-management privilege was not applied")
	}
	if _, handled, err := s.executeAdminQueryWithParams(admin, "DENY TERMINATE TRANSACTION (bob) ON DATABASE other TO admin", nil); err != nil || !handled {
		t.Fatalf("deny admin transaction privilege: handled=%v err=%v", handled, err)
	}
	if s.transactionPrivilegeAllows(admin, "other", "bob", "TERMINATE TRANSACTION") {
		t.Fatal("admin bypassed explicit transaction-management deny")
	}
	if NewServer(d, "neo4j").transactionPrivilegeAllows(nil, "other", "bob", "SHOW TRANSACTION") != true {
		t.Fatal("unauthenticated compatibility server enforced optional privilege state")
	}
}

func TestPluralTransactionPrivilegeActionAliases(t *testing.T) {
	for _, test := range []struct {
		action, canonical string
	}{
		{"SHOW TRANSACTIONS", "SHOW TRANSACTION"},
		{"TERMINATE TRANSACTIONS", "TERMINATE TRANSACTION"},
	} {
		if got := normalizePrivilegeAction(test.action); got != test.canonical {
			t.Fatalf("normalizePrivilegeAction(%q) = %q, want %q", test.action, got, test.canonical)
		}
	}

	d, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	s := NewServerWithUsers(d, "neo4j", map[string]User{
		"admin": {Password: "secret", Roles: []string{"admin"}},
		"alice": {Password: "secret", Roles: []string{"reader"}},
	})
	admin := &connState{principal: "admin", roles: []string{"admin"}}
	alice := &connState{principal: "alice", roles: []string{"reader"}}
	for _, test := range []struct {
		query, canonical string
	}{
		{"GRANT SHOW TRANSACTIONS (alice) ON DATABASE neo4j TO reader", "SHOW TRANSACTION"},
		{"GRANT TERMINATE TRANSACTIONS (alice) ON DATABASE neo4j TO reader", "TERMINATE TRANSACTION"},
	} {
		if _, handled, err := s.executeAdminQueryWithParams(admin, test.query, nil); !handled || err != nil {
			t.Fatalf("execute %q: handled=%v err=%v", test.query, handled, err)
		}
		found := false
		for _, privilege := range s.rolePrivileges["reader"] {
			if privilege.Action == test.canonical && privilege.Scope == "DATABASE" {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("%q was not stored as canonical %q", test.query, test.canonical)
		}
		if !s.transactionPrivilegeAllows(alice, "neo4j", "alice", test.canonical) {
			t.Fatalf("self-transaction exception was blocked for %s after plural syntax", test.canonical)
		}
	}
}

func TestDatabaseLifecyclePrivilegeTargeting(t *testing.T) {
	d, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	s := NewServerWithUsers(d, "neo4j", map[string]User{
		"admin": {Password: "secret", Roles: []string{"admin"}},
		"alice": {Password: "secret", Roles: []string{"reader"}},
	})
	admin := &connState{principal: "admin", roles: []string{"admin"}}
	alice := &connState{principal: "alice", roles: []string{"reader"}, database: "neo4j"}
	if _, handled, err := s.executeAdminQueryWithParams(admin, "GRANT DATABASE MANAGEMENT ON DBMS TO reader", nil); err != nil || !handled {
		t.Fatalf("grant DATABASE MANAGEMENT: handled=%v err=%v", handled, err)
	}
	for _, query := range []string{"START DATABASE analytics", "STOP DATABASE analytics"} {
		if err := s.authorizeQuery(alice, query); err == nil {
			t.Errorf("DATABASE MANAGEMENT unexpectedly authorized %q without a target-scoped lifecycle grant", query)
		}
	}
	if _, handled, err := s.executeAdminQueryWithParams(admin, "REVOKE DATABASE MANAGEMENT ON DBMS FROM reader", nil); err != nil || !handled {
		t.Fatalf("revoke DATABASE MANAGEMENT: handled=%v err=%v", handled, err)
	}
	if _, handled, err := s.executeAdminQueryWithParams(admin, "GRANT START ON DATABASE analytics TO reader", nil); err != nil || !handled {
		t.Fatalf("grant START: handled=%v err=%v", handled, err)
	}
	if err := s.authorizeQuery(alice, "START DATABASE analytics"); err != nil {
		t.Fatalf("database-specific START grant rejected: %v", err)
	}
	for _, query := range []string{"START DATABASE analytics WAIT", "START DATABASE analytics WAIT 5", "START DATABASE analytics WAIT 5 SECONDS", "START DATABASE analytics NOWAIT"} {
		if err := s.authorizeQuery(alice, query); err != nil {
			t.Errorf("database-specific START grant rejected %q: %v", query, err)
		}
	}
	if err := s.authorizeQuery(alice, "START DATABASE other"); err == nil {
		t.Fatal("START privilege leaked to an unselected database")
	}
	if err := s.authorizeQuery(alice, "STOP DATABASE analytics"); err == nil {
		t.Fatal("START privilege incorrectly authorized STOP")
	}
	for _, query := range []string{"STOP DATABASE analytics WAIT 5 SECONDS", "STOP DATABASE analytics NOWAIT"} {
		if err := s.authorizeQuery(alice, query); err == nil {
			t.Errorf("START privilege incorrectly authorized %q", query)
		}
	}
	if _, handled, err := s.executeAdminQueryWithParams(admin, "GRANT STOP ON DATABASE analytics TO reader", nil); err != nil || !handled {
		t.Fatalf("grant STOP: handled=%v err=%v", handled, err)
	}
	for _, query := range []string{"STOP DATABASE analytics", "STOP DATABASE analytics WAIT 5 SECONDS", "STOP DATABASE analytics NOWAIT"} {
		if err := s.authorizeQuery(alice, query); err != nil {
			t.Errorf("database-specific STOP grant rejected %q: %v", query, err)
		}
	}
	if err := s.authorizeQuery(alice, "STOP DATABASE other"); err == nil {
		t.Fatal("STOP privilege leaked to an unselected database")
	}

	for _, test := range []struct {
		grant, query, otherDatabase string
	}{
		{"ALTER DATABASE", "ALTER DATABASE neo4j SET OPTION txLogEnrichment 'FULL'", "ALTER DATABASE analytics SET OPTION txLogEnrichment 'FULL'"},
		{"SET DATABASE ACCESS", "ALTER DATABASE neo4j SET ACCESS READ ONLY", "ALTER DATABASE analytics SET ACCESS READ ONLY"},
		{"SET DATABASE DEFAULT LANGUAGE", "ALTER DATABASE `neo4j` SET DEFAULT LANGUAGE CYPHER 25", "ALTER DATABASE `analytics` SET DEFAULT LANGUAGE CYPHER 25"},
	} {
		if _, handled, err := s.executeAdminQueryWithParams(admin, "GRANT "+test.grant+" ON DATABASE neo4j TO reader", nil); err != nil || !handled {
			t.Fatalf("grant database-scoped %s: handled=%v err=%v", test.grant, handled, err)
		}
		if err := s.authorizeQuery(alice, test.query); err != nil {
			t.Errorf("database-scoped %s grant rejected its target: %v", test.grant, err)
		}
		if err := s.authorizeQuery(alice, test.otherDatabase); err == nil {
			t.Errorf("database-scoped %s grant leaked to another database", test.grant)
		}
		if test.grant == "ALTER DATABASE" {
			if _, handled, err := s.executeAdminQueryWithParams(admin, "DENY ALTER DATABASE ON DBMS TO reader", nil); err != nil || !handled {
				t.Fatalf("deny DBMS-wide ALTER DATABASE: handled=%v err=%v", handled, err)
			}
			if err := s.authorizeQuery(alice, test.query); err == nil {
				t.Fatal("DBMS-wide DENY did not override the database-scoped ALTER DATABASE grant")
			}
			if _, handled, err := s.executeAdminQueryWithParams(admin, "REVOKE DENY ALTER DATABASE ON DBMS FROM reader", nil); err != nil || !handled {
				t.Fatalf("revoke DBMS-wide ALTER DATABASE deny: handled=%v err=%v", handled, err)
			}
			if err := s.authorizeQuery(alice, test.query); err != nil {
				t.Fatalf("database-scoped ALTER DATABASE grant not restored after revoke: %v", err)
			}
		}
	}

	manager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	if err := manager.CreateComposite("composite"); err != nil {
		t.Fatal(err)
	}
	compositeServer := NewServerWithManagerUsers(manager, "neo4j", map[string]User{
		"admin": {Password: "secret", Roles: []string{"admin"}},
		"alice": {Password: "secret", Roles: []string{"reader"}},
	})
	compositeAdmin := &connState{principal: "admin", roles: []string{"admin"}}
	compositeAlice := &connState{principal: "alice", roles: []string{"reader"}, database: "neo4j"}
	if _, handled, err := compositeServer.executeAdminQueryWithParams(compositeAdmin, "GRANT ALTER COMPOSITE DATABASE ON DATABASE composite TO reader", nil); err != nil || !handled {
		t.Fatalf("grant database-scoped ALTER COMPOSITE DATABASE: handled=%v err=%v", handled, err)
	}
	changeLanguage := "ALTER DATABASE composite SET DEFAULT LANGUAGE CYPHER 25"
	if err := compositeServer.authorizeQuery(compositeAlice, changeLanguage); err != nil {
		t.Fatalf("database-scoped ALTER COMPOSITE DATABASE grant rejected its target: %v", err)
	}
	if _, handled, err := compositeServer.executeAdminQueryWithParams(compositeAlice, changeLanguage, nil); err != nil || !handled {
		t.Fatalf("execute authorized composite default-language change: handled=%v err=%v", handled, err)
	}
	languageProbe, err := manager.QueryParams("composite", `RETURN allReduce(acc = 0, value IN [1, 2] | acc + value, true) AS result`, nil)
	if err != nil || languageProbe.RowCount() != 1 || languageProbe.Rows[0][0] != true {
		t.Fatalf("authorized composite change was not applied: %#v err=%v", languageProbe, err)
	}
	if err := compositeServer.authorizeQuery(compositeAlice, "ALTER DATABASE other SET DEFAULT LANGUAGE CYPHER 25"); err == nil {
		t.Fatal("database-scoped ALTER COMPOSITE DATABASE grant leaked to another database")
	}
}

func TestCreateOrReplaceDatabaseRequiresCreateAndDropPrivileges(t *testing.T) {
	d, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	s := NewServerWithUsers(d, "neo4j", map[string]User{
		"admin":    {Password: "secret", Roles: []string{"admin"}},
		"operator": {Password: "secret", Roles: []string{"database_creator"}},
	})
	admin := &connState{principal: "admin", roles: []string{"admin"}}
	for _, query := range []string{
		"CREATE ROLE database_creator",
		"GRANT CREATE DATABASE ON DBMS TO database_creator",
	} {
		if _, handled, err := s.executeAdminQueryWithParams(admin, query, nil); !handled || err != nil {
			t.Fatalf("%s handled=%v err=%v", query, handled, err)
		}
	}
	operator := &connState{principal: "operator", roles: []string{"database_creator"}}
	query := `CREATE OR REPLACE DATABASE analytics`
	if err := s.authorizeQuery(operator, query); err == nil {
		t.Fatal("CREATE OR REPLACE DATABASE succeeded with CREATE but without DROP privilege")
	}
	if _, handled, err := s.executeAdminQueryWithParams(admin, "GRANT DROP DATABASE ON DBMS TO database_creator", nil); !handled || err != nil {
		t.Fatalf("grant DROP DATABASE handled=%v err=%v", handled, err)
	}
	if err := s.authorizeQuery(operator, query); err != nil {
		t.Fatalf("CREATE OR REPLACE DATABASE rejected with both required privileges: %v", err)
	}
}

func TestCreateOrReplaceUserRequiresCreateAndDropPrivileges(t *testing.T) {
	d, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	s := NewServerWithUsers(d, "neo4j", map[string]User{
		"admin":    {Password: "secret", Roles: []string{"admin"}},
		"operator": {Password: "secret", Roles: []string{"user_creator"}},
	})
	admin := &connState{principal: "admin", roles: []string{"admin"}}
	for _, query := range []string{
		"CREATE USER target SET PASSWORD 'old-secret'",
		"CREATE ROLE user_creator",
		"GRANT CREATE USER ON DBMS TO user_creator",
	} {
		if _, handled, err := s.executeAdminQueryWithParams(admin, query, nil); !handled || err != nil {
			t.Fatalf("admin query %q: handled=%v err=%v", query, handled, err)
		}
	}
	operator := &connState{principal: "operator", roles: []string{"user_creator"}}
	query := "CREATE OR REPLACE USER target SET PASSWORD 'new-secret'"
	if err := s.authorizeQuery(operator, query); err == nil {
		t.Fatal("CREATE OR REPLACE USER succeeded with CREATE USER but without DROP USER")
	}
	unchanged, ok := s.lookupUser("target")
	if !ok || !verifyPassword(unchanged, "old-secret") {
		t.Fatalf("rejected replacement modified the existing user: %#v", unchanged)
	}
	if _, handled, err := s.executeAdminQueryWithParams(admin, "GRANT DROP USER ON DBMS TO user_creator", nil); !handled || err != nil {
		t.Fatalf("grant DROP USER: handled=%v err=%v", handled, err)
	}
	if err := s.authorizeQuery(operator, query); err != nil {
		t.Fatalf("CREATE OR REPLACE USER rejected with both required privileges: %v", err)
	}
	if _, handled, err := s.executeAdminQueryWithParams(operator, query, nil); !handled || err != nil {
		t.Fatalf("execute authorized replacement: handled=%v err=%v", handled, err)
	}
	replaced, ok := s.lookupUser("target")
	if !ok || !verifyPassword(replaced, "new-secret") {
		t.Fatalf("authorized replacement was not committed: %#v", replaced)
	}
}

func TestCompositeReplacementDropRequirementTracksTargetType(t *testing.T) {
	manager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	if err := manager.Create("standard_target"); err != nil {
		t.Fatal(err)
	}
	if err := manager.CreateComposite("composite_target"); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name     string
		manager  *db.Manager
		database string
		want     string
	}{
		{name: "missing target", manager: manager, database: "missing", want: "DROP COMPOSITE DATABASE"},
		{name: "nil manager fails closed as composite", database: "missing", want: "DROP COMPOSITE DATABASE"},
		{name: "standard database", manager: manager, database: "standard_target", want: "DROP DATABASE"},
		{name: "composite database", manager: manager, database: "composite_target", want: "DROP COMPOSITE DATABASE"},
	} {
		t.Run(test.name, func(t *testing.T) {
			got := compositeReplacementDropRequirement(test.manager, test.database)
			if got != (privilegeRequirement{Scope: "DBMS", Action: test.want, Element: test.database}) {
				t.Fatalf("compositeReplacementDropRequirement() = %#v, want action %q for %q", got, test.want, test.database)
			}
		})
	}
}

func TestCreateOrReplaceCompositeDatabaseRequiresDropForExistingAndMissingTargets(t *testing.T) {
	manager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	if err := manager.Create("standard_target"); err != nil {
		t.Fatal(err)
	}
	if err := manager.CreateComposite("composite_target"); err != nil {
		t.Fatal(err)
	}
	server := NewServerWithManagerUsers(manager, "neo4j", map[string]User{
		"admin":    {Password: "secret", Roles: []string{"admin"}},
		"operator": {Password: "secret", Roles: []string{"composite_creator"}},
	})
	admin := &connState{principal: "admin", roles: []string{"admin"}}
	operator := &connState{principal: "operator", roles: []string{"composite_creator"}}
	for _, query := range []string{
		"CREATE ROLE composite_creator",
		"GRANT CREATE COMPOSITE DATABASE ON DBMS TO composite_creator",
	} {
		if _, handled, err := server.executeAdminQueryWithParams(admin, query, nil); !handled || err != nil {
			t.Fatalf("%s handled=%v err=%v", query, handled, err)
		}
	}
	standardReplace := `CREATE OR REPLACE COMPOSITE DATABASE standard_target`
	if err := server.authorizeQuery(operator, standardReplace); err == nil {
		t.Fatal("replacing a standard database succeeded without DROP DATABASE")
	}
	if _, handled, err := server.executeAdminQueryWithParams(admin, "GRANT DROP DATABASE ON DBMS TO composite_creator", nil); !handled || err != nil {
		t.Fatalf("grant DROP DATABASE handled=%v err=%v", handled, err)
	}
	if err := server.authorizeQuery(operator, standardReplace); err != nil {
		t.Fatalf("standard-to-composite replacement rejected with DROP DATABASE: %v", err)
	}
	absentReplace := `CREATE OR REPLACE COMPOSITE DATABASE absent_target`
	if err := server.authorizeQuery(operator, absentReplace); err == nil {
		t.Fatal("creating an absent composite target with OR REPLACE succeeded with DROP DATABASE but without DROP COMPOSITE DATABASE")
	}
	compositeReplace := `CREATE OR REPLACE COMPOSITE DATABASE composite_target`
	if err := server.authorizeQuery(operator, compositeReplace); err == nil {
		t.Fatal("replacing a composite database succeeded without DROP COMPOSITE DATABASE")
	}
	if _, handled, err := server.executeAdminQueryWithParams(admin, "GRANT DROP COMPOSITE DATABASE ON DBMS TO composite_creator", nil); !handled || err != nil {
		t.Fatalf("grant DROP COMPOSITE DATABASE for absent target: handled=%v err=%v", handled, err)
	}
	if err := server.authorizeQuery(operator, absentReplace); err != nil {
		t.Fatalf("absent composite target rejected with CREATE and DROP COMPOSITE DATABASE: %v", err)
	}
	if _, handled, err := server.executeAdminQueryWithParams(operator, absentReplace, nil); !handled || err != nil || !manager.IsCompositeDatabase("absent_target") {
		t.Fatalf("create absent composite target with OR REPLACE: handled=%v err=%v composite=%v", handled, err, manager.IsCompositeDatabase("absent_target"))
	}
	if err := server.authorizeQuery(operator, compositeReplace); err != nil {
		t.Fatalf("composite replacement rejected with DROP COMPOSITE DATABASE: %v", err)
	}
}

func TestCreateOrReplaceCompositeDatabaseStillRequiresCreatePrivilege(t *testing.T) {
	manager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	if err := manager.CreateComposite("target"); err != nil {
		t.Fatal(err)
	}
	server := NewServerWithManagerUsers(manager, "neo4j", map[string]User{
		"operator": {Password: "secret", Roles: []string{"drop_only"}},
	})
	server.rolePrivileges["drop_only"] = []Privilege{{
		Effect: "GRANT", Scope: "DBMS", Action: "DROP COMPOSITE DATABASE", Graph: "*", Elements: []string{"target"},
	}}
	requester := &connState{principal: "operator", roles: []string{"drop_only"}, database: "neo4j"}
	query := `CREATE OR REPLACE COMPOSITE DATABASE target`
	if err := server.authorizeQuery(requester, query); err == nil {
		t.Fatal("DROP COMPOSITE DATABASE alone authorized CREATE OR REPLACE")
	}
	server.rolePrivileges["drop_only"] = append(server.rolePrivileges["drop_only"], Privilege{
		Effect: "GRANT", Scope: "DBMS", Action: "CREATE COMPOSITE DATABASE", Graph: "*", Elements: []string{"target"},
	})
	if err := server.authorizeQuery(requester, query); err != nil {
		t.Fatalf("CREATE plus target-scoped DROP COMPOSITE DATABASE did not authorize replacement: %v", err)
	}
}

func TestCreateOrReplaceDatabaseReplacingCompositeRequiresDropCompositePrivilege(t *testing.T) {
	manager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	const target = "replace_composite_as_standard"
	if err := manager.CreateComposite(target); err != nil {
		t.Fatal(err)
	}
	server := NewServerWithManagerUsers(manager, "neo4j", map[string]User{
		"admin":    {Password: "secret", Roles: []string{"admin"}},
		"operator": {Password: "secret", Roles: []string{"database_replacer"}},
	})
	admin := &connState{principal: "admin", roles: []string{"admin"}}
	operator := &connState{principal: "operator", roles: []string{"database_replacer"}}
	for _, statement := range []string{
		"CREATE ROLE database_replacer",
		"GRANT CREATE DATABASE ON DBMS TO database_replacer",
		"GRANT DROP COMPOSITE DATABASE ON DBMS TO database_replacer",
		"DENY DROP COMPOSITE DATABASE ON DBMS TO database_replacer",
	} {
		if _, handled, err := server.executeAdminQueryWithParams(admin, statement, nil); !handled || err != nil {
			t.Fatalf("%s: handled=%v err=%v", statement, handled, err)
		}
	}
	query := "CREATE OR REPLACE DATABASE " + target
	if err := server.authorizeQuery(operator, query); err == nil {
		t.Fatal("CREATE OR REPLACE DATABASE replaced a composite despite DENY DROP COMPOSITE DATABASE")
	}
	if !manager.IsCompositeDatabase(target) {
		t.Fatal("denied replacement changed the composite catalog entry")
	}
	if _, handled, err := server.executeAdminQueryWithParams(admin, "REVOKE DENY DROP COMPOSITE DATABASE ON DBMS FROM database_replacer", nil); !handled || err != nil {
		t.Fatalf("revoke targeted denial: handled=%v err=%v", handled, err)
	}
	if err := server.authorizeQuery(operator, query); err != nil {
		t.Fatalf("replacement rejected with CREATE DATABASE and DROP COMPOSITE DATABASE: %v", err)
	}
	if _, handled, err := server.executeAdminQueryWithParams(operator, query, nil); !handled || err != nil {
		t.Fatalf("replace composite with standard database: handled=%v err=%v", handled, err)
	}
	if manager.IsCompositeDatabase(target) || !manager.HasDatabase(target) {
		t.Fatalf("replacement catalog state: composite=%v standard=%v; want composite=false standard=true", manager.IsCompositeDatabase(target), manager.HasDatabase(target))
	}
}

func TestQuotedUserAndRoleIdentifiersRoundTripThroughAdministration(t *testing.T) {
	database, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	server := NewServerWithUsers(database, "test", map[string]User{
		"admin": {Password: "secret", Roles: []string{"admin"}},
	})
	for _, query := range []string{
		"CREATE ROLE `auditor team`",
		"CREATE USER `alice.smith` SET PASSWORD 'secret-password' CHANGE NOT REQUIRED",
		"GRANT ROLE `auditor team` TO `alice.smith`",
		"RENAME ROLE `auditor team` TO `audit reviewers`",
	} {
		if _, handled, err := server.executeAdminQuery(query); !handled || err != nil {
			t.Fatalf("%s: handled=%v err=%v", query, handled, err)
		}
	}
	user, ok := server.lookupUser("alice.smith")
	hasRole := false
	for _, role := range user.Roles {
		if strings.EqualFold(role, "audit reviewers") {
			hasRole = true
		}
	}
	if !ok || !hasRole {
		t.Fatalf("quoted user role assignment after rename = %#v, exists=%v", user.Roles, ok)
	}
	userCommands, err := server.showUsersAsCommands(false, false)
	if err != nil {
		t.Fatal(err)
	}
	userCommandFound := false
	expectedUserCommand := "CREATE USER `alice.smith` SET ENCRYPTED PASSWORD 'gql2," + user.PasswordHash + "," + user.PasswordSalt + "' CHANGE NOT REQUIRED SET STATUS ACTIVE"
	for _, row := range userCommands.Rows {
		if row[1] == "alice.smith" {
			userCommandFound = true
			if row[0] != expectedUserCommand {
				t.Fatalf("SHOW USERS AS COMMANDS emitted %q, want %q", row[0], expectedUserCommand)
			}
		}
	}
	if !userCommandFound {
		t.Fatal("SHOW USERS AS COMMANDS omitted the quoted user")
	}
	var roleCommand, assignmentCommand string
	for _, row := range server.showRoles(true, false, true, false, false).Rows {
		if row[1] == "audit reviewers" {
			roleCommand = row[0].(string)
		}
	}
	for _, row := range server.showRoles(true, true, true, false, false).Rows {
		if row[1] == "audit reviewers" && row[2] == "alice.smith" {
			assignmentCommand = row[0].(string)
		}
	}
	if roleCommand != "CREATE ROLE `audit reviewers`" || assignmentCommand != "GRANT ROLE `audit reviewers` TO `alice.smith`" {
		t.Fatalf("quoted SHOW ROLES commands: role=%q assignment=%q", roleCommand, assignmentCommand)
	}
	server.users["operator"] = User{Roles: []string{"limited"}}
	server.rolePrivileges["limited"] = nil
	operator := &connState{principal: "operator", roles: []string{"limited"}, database: "neo4j"}
	statusQuery := "ALTER USER `alice.smith` SET STATUS SUSPENDED"
	if err := server.authorizeQuery(operator, statusQuery); err == nil {
		t.Fatal("quoted ALTER USER bypassed SET USER STATUS authorization")
	}
	server.rolePrivileges["limited"] = append(server.rolePrivileges["limited"], Privilege{Effect: "GRANT", Scope: "DBMS", Action: "SET USER STATUS"})
	if err := server.authorizeQuery(operator, statusQuery); err != nil {
		t.Fatalf("quoted ALTER USER rejected with SET USER STATUS grant: %v", err)
	}
	if _, handled, err := server.executeAdminQuery("ALTER USER `alice.smith` SET STATUS SUSPENDED"); !handled || err != nil {
		t.Fatalf("quoted ALTER USER: handled=%v err=%v", handled, err)
	}
	user, _ = server.lookupUser("alice.smith")
	if !user.Suspended {
		t.Fatal("quoted ALTER USER did not update the normalized user record")
	}
	if requirement, ok := adminPrivilegeRequirement("DROP USER `alice.smith`"); !ok || requirement.Action != "DROP USER" {
		t.Fatalf("quoted DROP USER privilege requirement = %#v, %v", requirement, ok)
	}
	if _, handled, err := server.executeAdminQuery("RENAME USER `alice.smith` TO `alicia.doe`"); !handled || err != nil {
		t.Fatalf("quoted RENAME USER: handled=%v err=%v", handled, err)
	}
	if _, ok := server.lookupUser("alicia.doe"); !ok {
		t.Fatal("quoted RENAME USER did not preserve the normalized record")
	}
	if _, handled, err := server.executeAdminQuery("DROP USER `alicia.doe`"); !handled || err != nil {
		t.Fatalf("quoted DROP USER: handled=%v err=%v", handled, err)
	}
	if _, ok := server.lookupUser("alicia.doe"); ok {
		t.Fatal("quoted DROP USER left the record in the user catalog")
	}
	if _, handled, err := server.executeAdminQuery("DROP ROLE `audit reviewers`"); !handled || err != nil {
		t.Fatalf("quoted DROP ROLE: handled=%v err=%v", handled, err)
	}
}

func TestPrivilegeMutationValidationDeduplicationAndRollback(t *testing.T) {
	d, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	s := NewServerWithUsers(d, "neo4j", map[string]User{
		"admin": {Password: "secret", Roles: []string{"admin"}},
		"alice": {Password: "secret", Roles: []string{"reader"}},
	})
	admin := &connState{principal: "admin", roles: []string{"admin"}}
	if _, _, err := s.changePrivilege("GRANT", "READ", "GRAPH", "neo4j", "", "", ""); err == nil {
		t.Fatal("privilege mutation without a target role was accepted")
	}
	if _, _, err := s.changePrivilege("GRANT", "SHOW USER (alice)", "DBMS", "", "", "", "reader"); err == nil {
		t.Fatal("user selector was accepted for a non-transaction DBMS action")
	}
	if _, _, err := s.changePrivilege("GRANT", "READ", "DATABASE", "neo4j", "NODE", "Person", "reader"); err == nil {
		t.Fatal("graph entity selector was accepted at database scope")
	}
	for _, query := range []string{
		"GRANT UNKNOWN ACTION ON GRAPH * TO reader",
		"GRANT SHOW TRANSACTION (alice) ON GRAPH * TO reader",
		"GRANT READ ON DATABASE neo4j NODES Person TO reader",
		"GRANT READ ON GRAPH * TO missing_role",
	} {
		if _, handled, err := s.executeAdminQueryWithParams(admin, query, nil); !handled || err == nil {
			t.Errorf("invalid privilege command %q handled=%v err=%v", query, handled, err)
		}
	}
	grant := "GRANT READ ON GRAPH * TO reader"
	for range 2 {
		if _, handled, err := s.executeAdminQueryWithParams(admin, grant, nil); !handled || err != nil {
			t.Fatalf("repeat grant handled=%v err=%v", handled, err)
		}
	}
	if got := len(s.rolePrivileges["reader"]); got != 1 {
		t.Fatalf("duplicate grants stored %d privileges, want 1", got)
	}
	if _, handled, err := s.executeAdminQueryWithParams(admin, "REVOKE GRANT READ ON GRAPH * FROM reader", nil); !handled || err != nil {
		t.Fatalf("revoke grant handled=%v err=%v", handled, err)
	}
	for _, query := range []string{
		"GRANT READ ON GRAPHS analytics, reports TO reader",
		"GRANT READ ON GRAPH reports, analytics TO reader",
	} {
		if _, handled, err := s.executeAdminQueryWithParams(admin, query, nil); !handled || err != nil {
			t.Fatalf("multi-graph grant %q handled=%v err=%v", query, handled, err)
		}
	}
	if got := len(s.rolePrivileges["reader"]); got != 1 {
		t.Fatalf("equivalent multi-graph grants stored %d privileges, want 1", got)
	}
	for _, graphName := range []string{"analytics", "reports"} {
		if granted, denied := s.rolePrivilegeFlagsFor([]string{"reader"}, graphName, privilegeRequirement{Scope: "GRAPH", Action: "READ", Element: "*"}); !granted || denied {
			t.Fatalf("multi-graph grant did not cover %q: granted=%v denied=%v", graphName, granted, denied)
		}
	}
	if _, handled, err := s.executeAdminQueryWithParams(admin, "REVOKE GRANT READ ON GRAPHS reports, analytics FROM reader", nil); !handled || err != nil {
		t.Fatalf("order-independent multi-graph revoke handled=%v err=%v", handled, err)
	}
	if len(s.rolePrivileges["reader"]) != 0 {
		t.Fatalf("multi-graph revoke left privileges: %#v", s.rolePrivileges["reader"])
	}
	if _, handled, err := s.executeAdminQueryWithParams(admin, "GRANT READ ON GRAPHS *, analytics TO reader", nil); !handled || err == nil {
		t.Fatalf("mixed wildcard/name selector handled=%v err=%v", handled, err)
	}
	s.usersPath = filepath.Join(t.TempDir(), "missing", "auth.json")
	if _, handled, err := s.executeAdminQueryWithParams(admin, grant, nil); !handled || err == nil {
		t.Fatalf("persistence failure handled=%v err=%v", handled, err)
	}
	if granted, denied := s.rolePrivilegeFlagsFor([]string{"reader"}, "neo4j", privilegeRequirement{Scope: "GRAPH", Action: "READ", Element: "*"}); granted || denied {
		t.Fatalf("failed grant mutated in-memory authorization state: granted=%v denied=%v", granted, denied)
	}
	scratch := &Server{users: map[string]User{"admin": {Roles: []string{"admin"}}}}
	if _, handled, err := scratch.changePrivilege("GRANT", "ALL", "DATABASES", "*", "", "", "reader"); !handled || err != nil {
		t.Fatalf("plural database scope with lazy catalog: handled=%v err=%v", handled, err)
	}
	if got := scratch.rolePrivileges["reader"][0].Action; got != "ALL DATABASE PRIVILEGES" {
		t.Fatalf("ALL database action normalized to %q", got)
	}
}

func TestUserCatalogSurvivesDatabaseRestart(t *testing.T) {
	path := t.TempDir() + "/graph.db"
	d, err := db.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	s := NewServerWithUsers(d, "neo4j", map[string]User{
		"admin": {Password: "secret", Roles: []string{"admin"}},
	})
	admin := &connState{principal: "admin", roles: []string{"admin"}}
	if _, _, err := s.executeAdminQueryWithParams(admin, "CREATE USER restartable SET PASSWORD 'persisted'", nil); err != nil {
		t.Fatal(err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	d2, err := db.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d2.Close()
	restarted := NewServerWithUsers(d2, "neo4j", nil)
	user, ok := restarted.lookupUser("restartable")
	if !ok || !verifyPassword(user, "persisted") {
		t.Fatalf("persisted user unavailable after restart: ok=%v user=%#v", ok, user)
	}
	data, err := os.ReadFile(path + ".auth.json")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "persisted") {
		t.Fatal("auth catalog contains a plaintext password")
	}
}

func TestAuthCatalogPersistenceFailureIsReturned(t *testing.T) {
	d, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close() //nolint:errcheck
	s := NewServerWithUsers(d, "neo4j", map[string]User{
		"admin": {Password: "secret", Roles: []string{"admin"}},
	})
	s.usersPath = filepath.Join(t.TempDir(), "missing", "auth.json")
	if _, handled, err := s.executeAdminQueryWithParams(&connState{principal: "admin", roles: []string{"admin"}}, "CREATE USER alice SET PASSWORD 'secret-password'", nil); !handled || err == nil {
		t.Fatalf("persistence failure handled=%v err=%v, want an error", handled, err)
	}
	if _, ok := s.lookupUser("alice"); ok {
		t.Fatal("failed user creation remained in the live catalog")
	}
	if _, err := os.Stat(s.usersPath + ".tmp"); !os.IsNotExist(err) {
		t.Fatalf("persistence failure left temporary auth file: %v", err)
	}
}

func TestCurrentUserPasswordChangeRequiredWorkflow(t *testing.T) {
	d, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	s := NewServerWithUsers(d, "neo4j", map[string]User{
		"alice": {Password: "old", Roles: []string{"reader"}, PasswordChangeRequired: true},
	})
	current := &connState{principal: "alice", roles: []string{"reader"}}
	if err := s.authorizeQuery(current, "MATCH (n) RETURN n"); err == nil {
		t.Fatal("query was allowed before required password change")
	}
	if _, _, err := s.executeAdminQueryWithParams(current, "ALTER CURRENT USER SET PASSWORD FROM 'old' TO 'new-password'", nil); err != nil {
		t.Fatal(err)
	}
	if err := s.authorizeQuery(current, "MATCH (n) RETURN n"); err != nil {
		t.Fatalf("query remained blocked after password change: %v", err)
	}
	user, _ := s.lookupUser("alice")
	if user.PasswordChangeRequired || !verifyPassword(user, "new-password") {
		t.Fatalf("password-change state = %#v", user)
	}
}

func TestAlterUserRejectsUnchangedPasswordWithoutMutatingUser(t *testing.T) {
	database, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	server := NewServerWithUsers(database, "neo4j", map[string]User{
		"admin": {Password: "admin-secret", Roles: []string{"admin"}},
		"alice": {Password: "same-secret", Roles: []string{"reader"}},
	})
	admin := &connState{principal: "admin", roles: []string{"admin"}}
	unchanged, _ := server.lookupUser("alice")
	result, handled, err := server.executeAdminQueryWithParams(admin, "ALTER USER alice SET PASSWORD 'same-secret' CHANGE NOT REQUIRED", nil)
	if !handled || result != nil || err == nil {
		t.Fatalf("unchanged password alteration = result:%#v handled:%v err:%v; want handled ArgumentError", result, handled, err)
	}
	if code := boltErrorCode(err); code != "Neo.ClientError.Statement.ArgumentError" {
		t.Fatalf("unchanged password error code = %q, want Neo.ClientError.Statement.ArgumentError (%v)", code, err)
	}
	got, _ := server.lookupUser("alice")
	if got.PasswordHash != unchanged.PasswordHash || got.PasswordSalt != unchanged.PasswordSalt || !verifyPassword(got, "same-secret") {
		t.Fatalf("rejected unchanged password mutated user credentials: before=%#v after=%#v", unchanged, got)
	}
	result, handled, err = server.executeAdminQueryWithParams(admin, "ALTER USER alice SET PASSWORD 'same-secret' SET STATUS ACTIVE", nil)
	if !handled || result != nil || err == nil || boltErrorCode(err) != "Neo.ClientError.Statement.ArgumentError" {
		t.Fatalf("combined unchanged password alteration = result:%#v handled:%v err:%v", result, handled, err)
	}
	if _, handled, err := server.executeAdminQueryWithParams(admin, "ALTER USER alice SET PASSWORD 'rotated-secret' CHANGE NOT REQUIRED", nil); !handled || err != nil {
		t.Fatalf("different password rotation = handled:%v err:%v", handled, err)
	}
	rotated, _ := server.lookupUser("alice")
	if !verifyPassword(rotated, "rotated-secret") || verifyPassword(rotated, "same-secret") {
		t.Fatal("successful password rotation did not replace the old credential")
	}
}
