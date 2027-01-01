package boltserver

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
	boltneo4j "github.com/neo4j/neo4j-go-driver/v5/neo4j"
)

// useAttributes lets rules read the attributes of users of these providers.
func (s *Server) useAttributes(providers ...string) { s.providers.Attributes = providers }

// useIdentityProvider lets the users log in with tokens of an issuer. As in
// Neo4j, the users need to exist with a setting that this sets.
func (s *Server) useIdentityProvider(name string, issuer *httptest.Server, audience string) {
	if s.providers.identity == nil {
		s.providers.identity = map[string]*identityProvider{}
		s.providers.Authentication, s.providers.Authorization = []string{"native"}, []string{"native"}
	}
	s.providers.NeedsLocalUser, s.providers.fixed = true, true
	s.providers.Authentication = append(s.providers.Authentication, "oidc-"+name)
	s.providers.identity["oidc-"+name] = &identityProvider{client: issuer.Client(), settings: &cypher.SingleSignOn{
		Discovery: issuer.URL + "/.well-known/openid-configuration", Audiences: []string{audience}, UserClaim: "sub",
	}}
}

func signedOIDCTestToken(t *testing.T, key *rsa.PrivateKey, issuer, audience, subject string, expiry time.Time) string {
	t.Helper()
	payload := []byte(fmt.Sprintf(`{"iss":%q,"aud":%q,"sub":%q,"iat":%d,"exp":%d,"department":"finance"}`,
		issuer, audience, subject, time.Now().Unix(), expiry.Unix()))
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: key}, (&jose.SignerOptions{}).WithType("JWT").WithHeader("kid", "test-key"))
	if err != nil {
		t.Fatal(err)
	}
	signed, err := signer.Sign(payload)
	if err != nil {
		t.Fatal(err)
	}
	compact, err := signed.CompactSerialize()
	if err != nil {
		t.Fatal(err)
	}
	return compact
}

func newOIDCTestIssuer(t *testing.T, key *rsa.PrivateKey) *httptest.Server {
	t.Helper()
	var issuer *httptest.Server
	issuer = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			_, _ = fmt.Fprintf(w, `{"issuer":%q,"authorization_endpoint":%q,"token_endpoint":%q,"jwks_uri":%q}`, issuer.URL, issuer.URL+"/authorize", issuer.URL+"/token", issuer.URL+"/keys")
		case "/keys":
			encoded, err := json.Marshal(map[string]any{"keys": []jose.JSONWebKey{{Key: &key.PublicKey, KeyID: "test-key", Algorithm: "RS256", Use: "sig"}}})
			if err != nil {
				t.Errorf("marshal OIDC JWKS: %v", err)
				http.Error(w, "JWKS failure", http.StatusInternalServerError)
				return
			}
			_, _ = w.Write(encoded)
		default:
			http.NotFound(w, r)
		}
	}))
	return issuer
}

func TestBoltOIDCBearerAuthenticationUsesVerifiedIdentity(t *testing.T) {
	privateKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	const clientID, subject = "grafqlite", "subject-42"
	discovery := newOIDCTestIssuer(t, privateKey)
	defer discovery.Close()
	issuer := discovery.URL
	database, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	server := NewServerWithUsers(database, "neo4j", map[string]User{
		"admin": {Password: "admin-secret", Roles: []string{"admin"}},
	})
	server.authRules = map[string]AuthRule{
		"finance-role": {Name: "finance-role", Enabled: true, Condition: "abac.oidc.user_attribute('department') = 'finance'", Roles: []string{"finance_reader"}},
	}
	server.useIdentityProvider("oidc", discovery, clientID)
	server.useAttributes("oidc")
	if _, handled, err := server.executeAdminQueryWithParams(&connState{principal: "admin", roles: []string{"admin"}}, "CREATE USER external_alice SET AUTH 'oidc' { SET ID 'subject-42' }", nil); err != nil || !handled {
		t.Fatalf("create OIDC-mapped principal through admin Cypher: handled=%v err=%v", handled, err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go server.Serve(listener)
	defer listener.Close()
	uri := fmt.Sprintf("bolt://%s", listener.Addr().String())
	open := func(token string) boltneo4j.Driver {
		driver, err := boltneo4j.NewDriver(uri, boltneo4j.BearerAuth(token))
		if err != nil {
			t.Fatal(err)
		}
		return driver
	}
	valid := signedOIDCTestToken(t, privateKey, issuer, clientID, subject, time.Now().Add(time.Minute))
	if name, _, err := server.loginWithToken(context.Background(), "", valid); err != nil || name != "external_alice" {
		t.Fatalf("login with a token: %s, %v", name, err)
	}
	driver := open(valid)
	if err := driver.VerifyConnectivity(); err != nil {
		t.Fatalf("signed OIDC bearer token was not accepted over Bolt: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	for {
		server.connectionsMu.RLock()
		matched := false
		for _, state := range server.connectionStates {
			if state.principal == "external_alice" && slices.Contains(state.roles, "finance_reader") {
				matched = true
			}
		}
		server.connectionsMu.RUnlock()
		if matched {
			break
		}
		select {
		case <-ctx.Done():
			driver.Close()
			t.Fatal("Bolt session was not associated with the configured local principal")
		case <-time.After(10 * time.Millisecond):
		}
	}
	if err := driver.Close(); err != nil {
		t.Fatal(err)
	}

	otherKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	for _, invalid := range []string{
		signedOIDCTestToken(t, privateKey, issuer, "wrong-client", subject, time.Now().Add(time.Minute)),
		signedOIDCTestToken(t, privateKey, issuer, clientID, subject, time.Now().Add(-time.Minute)),
		signedOIDCTestToken(t, privateKey, "https://other-issuer.example.test", clientID, subject, time.Now().Add(time.Minute)),
		signedOIDCTestToken(t, otherKey, issuer, clientID, subject, time.Now().Add(time.Minute)),
	} {
		badDriver := open(invalid)
		err := badDriver.VerifyConnectivity()
		_ = badDriver.Close()
		if err == nil {
			t.Fatal("invalid OIDC token was accepted over Bolt")
		}
	}
}

// The first provider in the setting wins, unless the client names another one.
func TestSeveralIdentityProvidersForAToken(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	discovery := newOIDCTestIssuer(t, key)
	defer discovery.Close()
	server := NewServer(nil, "neo4j")
	server.useIdentityProvider("first", discovery, "shared-client")
	server.useIdentityProvider("second", discovery, "shared-client")
	server.providers.NeedsLocalUser = false
	token := signedOIDCTestToken(t, key, discovery.URL, "shared-client", "subject", time.Now().Add(time.Minute))
	for realm, want := range map[string]string{"": "oidc-first", "second": "oidc-second", "oidc-Second": "oidc-second"} {
		if name, client, err := server.loginWithToken(context.Background(), realm, token); err != nil || name != "subject" || client.Provider != want {
			t.Errorf("realm %q: %s, %v, %v", realm, name, client, err)
		}
	}
	if _, _, err := server.loginWithToken(context.Background(), "third", token); err == nil {
		t.Error("an unknown realm is accepted")
	}
}

func TestBoltOIDCSelectsBetweenConfiguredIssuers(t *testing.T) {
	firstKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	secondKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	firstIssuer := newOIDCTestIssuer(t, firstKey)
	defer firstIssuer.Close()
	secondIssuer := newOIDCTestIssuer(t, secondKey)
	defer secondIssuer.Close()
	database, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	server := NewServerWithUsers(database, "neo4j", map[string]User{"admin": {Password: "admin-secret", Roles: []string{"admin"}}})
	server.useIdentityProvider("oidc", firstIssuer, "first-client")
	server.useIdentityProvider("workforce", secondIssuer, "second-client")
	admin := &connState{principal: "admin", roles: []string{"admin"}}
	for _, query := range []string{
		`CREATE USER first_identity SET AUTH 'oidc' { SET ID 'shared-subject' }`,
		`CREATE USER second_identity SET AUTH PROVIDER 'oidc:workforce' { SET ID 'shared-subject' }`,
	} {
		if _, handled, err := server.executeAdminQueryWithParams(admin, query, nil); err != nil || !handled {
			t.Fatalf("create issuer-bound OIDC user %q: handled=%v err=%v", query, handled, err)
		}
	}
	exportedUsers, err := server.showUsersAsCommands(false, true)
	if err != nil {
		t.Fatalf("export multiple OIDC users: %v", err)
	}
	foundWorkforceMapping := false
	for _, row := range exportedUsers.Rows {
		if row[1] == "second_identity" && strings.Contains(row[0].(string), `SET AUTH PROVIDER 'oidc:workforce'`) {
			foundWorkforceMapping = true
		}
	}
	if !foundWorkforceMapping {
		t.Fatalf("user command export lost named OIDC provider: %#v", exportedUsers.Rows)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go server.Serve(listener)
	defer listener.Close()
	uri := fmt.Sprintf("bolt://%s", listener.Addr())
	for _, test := range []struct {
		name, issuer, audience, want string
		key                          *rsa.PrivateKey
	}{
		{name: "first", issuer: firstIssuer.URL, audience: "first-client", want: "first_identity", key: firstKey},
		{name: "workforce", issuer: secondIssuer.URL, audience: "second-client", want: "second_identity", key: secondKey},
	} {
		t.Run(test.name, func(t *testing.T) {
			token := signedOIDCTestToken(t, test.key, test.issuer, test.audience, "shared-subject", time.Now().Add(time.Minute))
			driver, err := boltneo4j.NewDriver(uri, boltneo4j.BearerAuth(token))
			if err != nil {
				t.Fatal(err)
			}
			defer driver.Close()
			if err := driver.VerifyConnectivity(); err != nil {
				t.Fatalf("authenticate with issuer %q: %v", test.name, err)
			}
			session := driver.NewSession(boltneo4j.SessionConfig{DatabaseName: "neo4j"})
			defer session.Close()
			result, err := session.Run(`SHOW CURRENT USER`, nil)
			if err != nil {
				t.Fatal(err)
			}
			record, err := result.Single()
			if err != nil || record.Values[0] != test.want {
				t.Fatalf("issuer %q mapped to user %#v, err=%v; want %q", test.name, record, err, test.want)
			}
		})
	}
}

func TestBoltOIDCBearerForwardsToCredentiallessRemoteAlias(t *testing.T) {
	const allowed = "dbms.security.allow_oidc_credential_forwarding_enabled"
	t.Cleanup(func() { _ = cypher.SetAtStartup(allowed + "=false") })
	if err := cypher.SetAtStartup(allowed + "=true"); err != nil {
		t.Fatal(err)
	}
	privateKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	discovery := newOIDCTestIssuer(t, privateKey)
	defer discovery.Close()
	const clientID, subject = "grafqlite", "federated-subject"
	token := signedOIDCTestToken(t, privateKey, discovery.URL, clientID, subject, time.Now().Add(time.Minute))
	users := map[string]User{
		"federated_alice": {Roles: []string{"reader"}, AuthProvider: "oidc", AuthProviderID: subject},
	}

	targetManager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer targetManager.Close()
	targetServer := NewServerWithManagerUsers(targetManager, "target", users)
	targetServer.useIdentityProvider("oidc", discovery, clientID)
	targetListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go targetServer.Serve(targetListener)
	defer targetListener.Close()
	remoteURI := fmt.Sprintf("bolt://%s", targetListener.Addr())

	sourceManager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer sourceManager.Close()
	sourceUsers := make(map[string]User, len(users)+1)
	for username, user := range users {
		sourceUsers[username] = user
	}
	sourceUsers["source_admin"] = User{Password: "source-secret", Roles: []string{"admin"}}
	sourceServer := NewServerWithManagerUsers(sourceManager, "source", sourceUsers)
	sourceServer.useIdentityProvider("oidc", discovery, clientID)
	sourceListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go sourceServer.Serve(sourceListener)
	defer sourceListener.Close()
	sourceAdminDriver, err := boltneo4j.NewDriver(fmt.Sprintf("bolt://%s", sourceListener.Addr()), boltneo4j.BasicAuth("source_admin", "source-secret", ""))
	if err != nil {
		t.Fatal(err)
	}
	defer sourceAdminDriver.Close()
	sourceAdminSession := sourceAdminDriver.NewSession(boltneo4j.SessionConfig{DatabaseName: "neo4j"})
	defer sourceAdminSession.Close()
	query := fmt.Sprintf("CREATE ALIAS remote FOR DATABASE neo4j AT '%s' OIDC CREDENTIAL FORWARDING DRIVER {ssl_enforced: false}", remoteURI)
	if _, err := sourceAdminSession.Run(query, nil); err != nil {
		t.Fatalf("create OIDC-forwarding remote alias over Bolt: %v", err)
	}
	query = fmt.Sprintf("CREATE OR REPLACE ALIAS remote FOR DATABASE neo4j AT '%s' OIDC CREDENTIAL FORWARDING DRIVER {ssl_enforced: false}", remoteURI)
	if _, err := sourceAdminSession.Run(query, nil); err != nil {
		t.Fatalf("replace OIDC-forwarding remote alias over Bolt: %v", err)
	}

	driver, err := boltneo4j.NewDriver(fmt.Sprintf("bolt://%s", sourceListener.Addr()), boltneo4j.BearerAuth(token))
	if err != nil {
		t.Fatal(err)
	}
	defer driver.Close()
	session := driver.NewSession(boltneo4j.SessionConfig{DatabaseName: "remote"})
	defer session.Close()
	assertRemotePrincipal := func(record *boltneo4j.Record, err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("run through remote OIDC alias: %v", err)
		}
		if record.Values[0] != "federated_alice" {
			t.Fatalf("remote server observed principal %v; want federated_alice", record.Values)
		}
	}
	result, err := session.Run(`CALL dbms.showCurrentUser() YIELD username RETURN username`, nil)
	if err != nil {
		t.Fatalf("auto-commit query through remote OIDC alias: %v", err)
	}
	assertRemotePrincipal(result.Single())

	transaction, err := session.BeginTransaction()
	if err != nil {
		t.Fatalf("begin remote OIDC transaction: %v", err)
	}
	result, err = transaction.Run(`CALL dbms.showCurrentUser() YIELD username RETURN username`, nil)
	if err != nil {
		_ = transaction.Rollback()
		t.Fatalf("query in remote OIDC transaction: %v", err)
	}
	assertRemotePrincipal(result.Single())
	if err := transaction.Rollback(); err != nil {
		t.Fatalf("rollback remote OIDC transaction: %v", err)
	}

	defaultSession := driver.NewSession(boltneo4j.SessionConfig{DatabaseName: "neo4j"})
	defer defaultSession.Close()
	batched, err := defaultSession.Run(`UNWIND [1, 2] AS item CALL (item) { USE remote CALL dbms.showCurrentUser() YIELD username RETURN username AS username } IN TRANSACTIONS OF 1 ROW RETURN item, username ORDER BY item`, nil)
	if err != nil {
		t.Fatalf("transactional subquery through remote OIDC alias: %v", err)
	}
	rows, err := batched.Collect()
	if err != nil || len(rows) != 2 {
		t.Fatalf("remote OIDC transactional batches rows=%#v err=%v", rows, err)
	}
	for _, row := range rows {
		if row.Values[1] != "federated_alice" {
			t.Fatalf("transactional batch used remote principal %v; want federated_alice", row.Values[1])
		}
	}

	// Without the setting, no token leaves this server.
	if err := cypher.SetAtStartup(allowed + "=false"); err != nil {
		t.Fatal(err)
	}
	outcomes := map[string]func() error{
		"query": func() error { _, err := session.Run(`RETURN 1`, nil); return err },
		"transaction": func() error {
			tx, err := session.BeginTransaction()
			if err == nil {
				defer func() { _ = tx.Close() }()
				_, err = tx.Run(`RETURN 1`, nil)
			}
			return err
		},
		"subquery": func() error {
			result, err := defaultSession.Run(`CALL () { USE remote RETURN 1 AS one } RETURN one`, nil)
			if err == nil {
				_, err = result.Consume()
			}
			return err
		},
	}
	for name, run := range outcomes {
		if err := run(); err == nil || codeOf(err) != "Neo.ClientError.Security.Forbidden" || !strings.Contains(err.Error(), allowed) {
			t.Errorf("%s: got %v", name, err)
		}
	}
}

func TestBoltOIDCBearerForwardsToManagedDatabaseLifecycle(t *testing.T) {
	privateKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	discovery := newOIDCTestIssuer(t, privateKey)
	defer discovery.Close()
	const clientID, subject = "grafqlite", "lifecycle-subject"
	token := signedOIDCTestToken(t, privateKey, discovery.URL, clientID, subject, time.Now().Add(time.Minute))

	targetManager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer targetManager.Close()
	targetServer := NewServerWithManagerUsers(targetManager, "target", map[string]User{
		"allocation_admin": {Password: "allocation-secret", Roles: []string{"admin"}},
		"federated_alice":  {Roles: []string{"admin"}, AuthProvider: "oidc", AuthProviderID: subject},
	})
	targetServer.useIdentityProvider("oidc", discovery, clientID)
	targetListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go targetServer.Serve(targetListener)
	defer targetListener.Close()
	targetURI := fmt.Sprintf("bolt://%s", targetListener.Addr())

	sourceManager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer sourceManager.Close()
	if err := sourceManager.Create("analytics"); err != nil {
		t.Fatal(err)
	}
	serverID, err := sourceManager.CreateServer("oidc-worker", targetURI)
	if err != nil {
		t.Fatal(err)
	}
	if err := sourceManager.EnableServer(serverID, map[string]any{"username": "allocation_admin", "password": "allocation-secret"}); err != nil {
		t.Fatal(err)
	}
	if _, err := sourceManager.DeallocateDatabaseFromServer("local", "analytics", false); err != nil {
		t.Fatalf("allocate database using configured bootstrap credentials: %v", err)
	}
	// Lifecycle calls must now authenticate as the caller, not the bootstrap account.
	if err := sourceManager.AlterServer("oidc-worker", map[string]any{"username": "", "password": ""}); err != nil {
		t.Fatal(err)
	}
	sourceServer := NewServerWithManagerUsers(sourceManager, "source", map[string]User{
		"federated_alice": {Roles: []string{"admin"}, AuthProvider: "oidc", AuthProviderID: subject},
	})
	sourceServer.useIdentityProvider("oidc", discovery, clientID)
	sourceListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go sourceServer.Serve(sourceListener)
	defer sourceListener.Close()
	driver, err := boltneo4j.NewDriver(fmt.Sprintf("bolt://%s", sourceListener.Addr()), boltneo4j.BearerAuth(token))
	if err != nil {
		t.Fatal(err)
	}
	defer driver.Close()
	session := driver.NewSession(boltneo4j.SessionConfig{DatabaseName: "system"})
	defer session.Close()
	for _, command := range []string{"STOP DATABASE analytics WAIT", "START DATABASE analytics WAIT"} {
		result, err := session.Run(command, nil)
		if err != nil {
			t.Fatalf("%s should forward the verified bearer token: %v", command, err)
		}
		if _, err := result.Consume(); err != nil {
			t.Fatalf("consume %s result: %v", command, err)
		}
	}
}
