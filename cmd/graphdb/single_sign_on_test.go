package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/neo4j/neo4j-go-driver/v5/neo4j"
)

// testIssuer is an identity provider.
type testIssuer struct {
	t      *testing.T
	key    *ecdsa.PrivateKey
	server *httptest.Server
}

func newTestIssuer(t *testing.T) *testIssuer {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	issuer := &testIssuer{t: t, key: key}
	answer := func(w http.ResponseWriter, value any) {
		if err := json.NewEncoder(w).Encode(value); err != nil {
			t.Error(err)
		}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/discovery", func(w http.ResponseWriter, _ *http.Request) {
		answer(w, map[string]any{"issuer": "test", "jwks_uri": issuer.server.URL + "/keys", "userinfo_endpoint": issuer.server.URL + "/user"})
	})
	mux.HandleFunc("/keys", func(w http.ResponseWriter, _ *http.Request) {
		answer(w, jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &key.PublicKey, KeyID: "one", Algorithm: "ES256", Use: "sig"}}})
	})
	mux.HandleFunc("/user", func(w http.ResponseWriter, r *http.Request) {
		token, err := jose.ParseSigned(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), []jose.SignatureAlgorithm{jose.ES256})
		if err != nil {
			http.Error(w, err.Error(), http.StatusUnauthorized)
			return
		}
		claims := map[string]any{}
		_ = json.Unmarshal(token.UnsafePayloadWithoutVerification(), &claims)
		answer(w, map[string]any{"sub": claims["sub"], "teams": "admin"})
	})
	issuer.server = httptest.NewServer(mux)
	t.Cleanup(issuer.server.Close)
	return issuer
}

// token is for a user who has these claims, and for the application grafqlite.
func (i *testIssuer) token(user string, claims map[string]any) neo4j.AuthToken {
	i.t.Helper()
	all := map[string]any{"iss": "test", "aud": "grafqlite", "sub": user, "iat": time.Now().Unix(), "exp": time.Now().Add(time.Hour).Unix()}
	maps.Copy(all, claims)
	payload, err := json.Marshal(all)
	if err != nil {
		i.t.Fatal(err)
	}
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.ES256, Key: i.key}, (&jose.SignerOptions{}).WithHeader("kid", "one"))
	if err != nil {
		i.t.Fatal(err)
	}
	signed, err := signer.Sign(payload)
	if err != nil {
		i.t.Fatal(err)
	}
	compact, err := signed.CompactSerialize()
	if err != nil {
		i.t.Fatal(err)
	}
	return neo4j.BearerAuth(compact)
}

func codeOf(err error) string {
	var failure *neo4j.Neo4jError
	if errors.As(err, &failure) {
		return failure.Code
	}
	return ""
}

const rolesOfUser = `SHOW CURRENT USER YIELD user, roles RETURN reduce(text = user, role IN roles | text + ' ' + role)`

func TestSingleSignOn(t *testing.T) {
	issuer := newTestIssuer(t)
	server := startAlone(t, "dbms.security.authentication_providers=oidc-work,oidc-info,oidc-gone,native", "dbms.security.authorization_providers=native,oidc-work,oidc-info",
		"dbms.security.abac.authorization_providers=oidc-work",
		"dbms.security.oidc.work.display_name=Work", "dbms.security.oidc.work.well_known_discovery_uri="+issuer.server.URL+"/discovery",
		"dbms.security.oidc.work.audience=other,grafqlite", "dbms.security.oidc.work.claims.username=mail", "dbms.security.oidc.work.claims.groups=teams",
		"dbms.security.oidc.work.authorization.group_to_role_mapping=readers=reader;'the=writers'=publisher,auditor",
		"dbms.security.oidc.info.issuer=test", "dbms.security.oidc.info.jwks_uri="+issuer.server.URL+"/keys", "dbms.security.oidc.info.audience=info",
		"dbms.security.oidc.info.user_info_uri="+issuer.server.URL+"/user", "dbms.security.oidc.info.claims.groups=teams", "dbms.security.oidc.info.get_groups_from_user_info=true",
		"dbms.security.oidc.gone.issuer=test", "dbms.security.oidc.gone.jwks_uri=http://localhost:1/", "dbms.security.oidc.gone.audience=gone")
	for _, command := range []string{
		`CREATE ROLE auditor`, `CREATE ROLE tester`, `CREATE USER max SET PASSWORD 'secret-of-max'`, `GRANT ROLE tester TO max`,
		`CREATE AUTH RULE paris SET CONDITION abac.oidc.user_attribute('city') = 'Paris'`, `GRANT ROLE architect TO AUTH RULE paris`,
	} {
		server.run("bolt", "system", command)
	}
	for _, test := range []struct {
		name string
		with neo4j.AuthToken
		want string // the user and the roles, or the code of the error
	}{
		{"a group", issuer.token("1", map[string]any{"mail": "ann", "teams": "readers"}), "ann reader PUBLIC"},
		{"groups and a role that does not exist", issuer.token("2", map[string]any{"mail": "ben", "teams": []string{"the=writers", "readers", "admin"}}), "ben auditor publisher reader PUBLIC"},
		{"a role that was granted here", issuer.token("3", map[string]any{"mail": "max"}), "max tester PUBLIC"},
		{"an auth rule", issuer.token("4", map[string]any{"mail": "eve", "city": "Paris"}), "eve architect PUBLIC"},
		{"groups from the user info endpoint", issuer.token("5", map[string]any{"aud": "info"}), "5 admin PUBLIC"},
		{"no name", issuer.token("6", nil), "Neo.ClientError.Security.Unauthorized"},
		{"another application", issuer.token("7", map[string]any{"mail": "ann", "aud": "x"}), "Neo.ClientError.Security.Unauthorized"},
		{"another issuer", issuer.token("8", map[string]any{"mail": "ann", "iss": "x"}), "Neo.ClientError.Security.Unauthorized"},
		{"another signature", newTestIssuer(t).token("9", map[string]any{"mail": "ann"}), "Neo.ClientError.Security.Unauthorized"},
		{"an old token", issuer.token("10", map[string]any{"mail": "ann", "exp": 1}), "Neo.ClientError.Security.TokenExpired"},
		{"a password", neo4j.BasicAuth("neo4j", "secret-of-all", ""), "neo4j admin PUBLIC"},
	} {
		got, err := server.runAs(test.with, rolesOfUser)
		if err != nil {
			got = []any{codeOf(err)}
		}
		if !slices.Equal(got, []any{test.want}) {
			t.Errorf("%s: got %v, %v, want %s", test.name, got, err, test.want)
		}
	}
}

// A login holds for a time. After it, drivers log in again on their own.
func TestLoginOfAnotherSystemExpires(t *testing.T) {
	issuer := newTestIssuer(t)
	server := startAlone(t, "dbms.security.authentication_providers=native,oidc-work", "dbms.security.authorization_providers=oidc-work,native", "dbms.security.auth_cache_ttl=1s",
		"dbms.security.require_local_user=true", "dbms.security.oidc.work.issuer=test", "dbms.security.oidc.work.jwks_uri="+issuer.server.URL+"/keys",
		"dbms.security.oidc.work.audience=grafqlite", "dbms.security.oidc.work.claims.groups=teams")
	server.run("bolt", "system", `CREATE USER ann SET AUTH 'oidc-work' {SET ID '1'}`)
	if _, err := server.runAs(issuer.token("2", map[string]any{"teams": "reader"}), rolesOfUser); codeOf(err) != "Neo.ClientError.Security.Unauthorized" {
		t.Errorf("a user that does not exist here: %v", err)
	}
	ctx := context.Background()
	driver, err := neo4j.NewDriverWithContext("bolt://localhost:"+server.ports[0], issuer.token("1", map[string]any{"teams": "reader"}))
	if err != nil {
		t.Fatal(err)
	}
	defer driver.Close(ctx) //nolint:errcheck
	session := driver.NewSession(ctx, neo4j.SessionConfig{})
	defer session.Close(ctx) //nolint:errcheck
	ask := func() error {
		result, err := session.Run(ctx, rolesOfUser, nil)
		if err != nil {
			return err
		}
		record, err := result.Single(ctx)
		if err == nil && record.Values[0] != "ann reader PUBLIC" {
			t.Errorf("got %v", record.Values)
		}
		return err
	}
	if err := ask(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(1200 * time.Millisecond)
	if err := ask(); codeOf(err) != "Neo.ClientError.Security.AuthorizationExpired" {
		t.Errorf("after the time of the login: %v", err)
	}
	if err := ask(); err != nil {
		t.Errorf("after a new login: %v", err)
	}
	server.run("bolt", "system", `CALL dbms.setConfigValue('dbms.security.oidc.work.audience', 'others')`)
	if err := ask(); err == nil {
		t.Error("the login still holds after a change of the settings")
	}
	if err := ask(); codeOf(err) != "Neo.ClientError.Security.Unauthorized" {
		t.Errorf("a token for an audience that is not allowed any more: %v", err)
	}
}

// Each server passes writes to the leader, for users whom none of them knows.
func TestSingleSignOnInACluster(t *testing.T) {
	issuer := newTestIssuer(t)
	servers := newTestProcesses(t, 3, "initial.dbms.default_primaries_count=3", "dbms.routing.default_router=SERVER",
		"dbms.security.authentication_providers=native,oidc-work", "dbms.security.authorization_providers=oidc-work,native", "dbms.security.oidc.work.issuer=test",
		"dbms.security.oidc.work.jwks_uri="+issuer.server.URL+"/keys", "dbms.security.oidc.work.audience=grafqlite", "dbms.security.oidc.work.claims.groups=teams")
	for _, server := range servers {
		server.start()
	}
	servers[0].run("neo4j", "neo4j", `CREATE (:Movie)`)
	for _, server := range servers {
		server.waitFor("neo4j", `MATCH (m:Movie) RETURN count(m)`, int64(1))
		if _, err := server.runWith("neo4j", issuer.token("ann", map[string]any{"teams": "publisher"}), `CREATE (:Passed)`); err != nil {
			t.Errorf("a publisher cannot write: %v", err)
		}
		if _, err := server.runWith("neo4j", issuer.token("ben", map[string]any{"teams": "reader"}), `CREATE (:Passed)`); codeOf(err) != "Neo.ClientError.Security.Forbidden" {
			t.Errorf("a reader writes: %v", err)
		}
	}
}
