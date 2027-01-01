package main

import (
	"context"
	"crypto/tls"
	"io"
	"net"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	ber "github.com/go-asn1-ber/asn1-ber"
	"github.com/neo4j/neo4j-go-driver/v5/neo4j"
)

// testDirectory is an LDAP server with a few entries.
type testDirectory struct {
	t        *testing.T
	address  string
	secure   *tls.Config // for StartTLS
	mu       sync.Mutex
	entries  map[string]map[string][]string // the attributes of the distinguished names
	password map[string]string
	plain    bool // a password came without encryption
}

func newTestDirectory(t *testing.T) *testDirectory {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	person := func(uid string, groups ...string) map[string][]string {
		return map[string][]string{"objectClass": {"person"}, "uid": {uid}, "samaccountname": {uid}, "memberOf": groups}
	}
	d := &testDirectory{t: t, address: listener.Addr().String(), password: map[string]string{
		"uid=ann,ou=users,dc=example,dc=com": "ann-in-ldap", "uid=ben,ou=users,dc=example,dc=com": "ben-in-ldap", "cn=system": "system-in-ldap",
	}, entries: map[string]map[string][]string{
		"uid=ann,ou=users,dc=example,dc=com":    person("ann", "cn=Staff,dc=example,dc=com", "cn=all,dc=example,dc=com"),
		"uid=ben,ou=users,dc=example,dc=com":    person("ben", "cn=writers,dc=example,dc=com"),
		"uid=max,ou=users,dc=example,dc=com":    person("max", "cn=writers,dc=example,dc=com"),
		"cn=company,ou=users,dc=example,dc=com": {"objectClass": {"group"}, "member": {"uid=ann,ou=users,dc=example,dc=com"}},
	}}
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go d.serve(conn)
		}
	}()
	return d
}

func (d *testDirectory) serve(conn net.Conn) {
	defer conn.Close() //nolint:errcheck
	answer := func(id any, kind ber.Tag, result int64, more ...*ber.Packet) {
		message := ber.NewSequence("")
		message.AppendChild(ber.NewInteger(ber.ClassUniversal, ber.TypePrimitive, ber.TagInteger, id, ""))
		operation := ber.Encode(ber.ClassApplication, ber.TypeConstructed, kind, nil, "")
		if more == nil {
			operation.AppendChild(ber.NewInteger(ber.ClassUniversal, ber.TypePrimitive, ber.TagEnumerated, result, ""))
			more = []*ber.Packet{text(""), text("")}
		}
		for _, part := range more {
			operation.AppendChild(part)
		}
		message.AppendChild(operation)
		_, _ = conn.Write(message.Bytes())
	}
	for {
		message, err := ber.ReadPacket(conn)
		if err != nil {
			if err != io.EOF && !strings.Contains(err.Error(), "EOF") {
				d.t.Log(err)
			}
			return
		}
		id, operation := message.Children[0].Value, message.Children[1]
		d.mu.Lock()
		switch operation.Tag {
		case 0: // bind
			_, encrypted := conn.(*tls.Conn)
			d.plain = d.plain || !encrypted
			name, password := operation.Children[1].Data.String(), operation.Children[2].Data.String()
			result := int64(49) // wrong credentials
			if want, found := d.password[name]; found && want == password || password == "" {
				result = 0
			}
			answer(id, 1, result)
		case 3: // search
			for name, attributes := range d.entries {
				if !strings.HasSuffix(name, operation.Children[0].Data.String()) || !matches(operation.Children[6], attributes) {
					continue
				}
				list := ber.NewSequence("")
				for attribute, values := range attributes {
					one, set := ber.NewSequence(""), ber.Encode(ber.ClassUniversal, ber.TypeConstructed, ber.TagSet, nil, "")
					for _, value := range values {
						set.AppendChild(text(value))
					}
					one.AppendChild(text(attribute))
					one.AppendChild(set)
					list.AppendChild(one)
				}
				answer(id, 4, 0, text(name), list)
			}
			answer(id, 5, 0)
		case 23: // StartTLS
			answer(id, 24, 0)
			conn = tls.Server(conn, d.secure)
		}
		d.mu.Unlock()
	}
}

func text(value string) *ber.Packet {
	return ber.NewString(ber.ClassUniversal, ber.TypePrimitive, ber.TagOctetString, value, "")
}

func matches(filter *ber.Packet, attributes map[string][]string) bool {
	has := func(attribute, value string) bool { return slices.Contains(attributes[attribute], value) }
	switch filter.Tag {
	case 0: // and
		return !slices.ContainsFunc(filter.Children, func(one *ber.Packet) bool { return !matches(one, attributes) })
	case 3: // equal
		attribute := filter.Children[0].Data.String()
		if attribute == "objectclass" {
			attribute = "objectClass"
		}
		return has(attribute, filter.Children[1].Data.String())
	case 7: // present
		return attributes[filter.Data.String()] != nil
	case 9: // the rule for nested groups: 1 the rule, 2 the attribute, 3 the value
		return has(filter.Children[1].Data.String(), filter.Children[2].Data.String())
	}
	return false
}

func TestLogInWithLDAP(t *testing.T) {
	directory := newTestDirectory(t)
	authority := newTestAuthority(t)
	files := authority.directory(2, "localhost")
	certificate, err := tls.LoadX509KeyPair(filepath.Join(files, "public.crt"), filepath.Join(files, "private.key"))
	if err != nil {
		t.Fatal(err)
	}
	directory.secure = &tls.Config{Certificates: []tls.Certificate{certificate}, MinVersion: tls.VersionTLS12}
	authority.write(filepath.Join(files, "ca.pem"), "CERTIFICATE", authority.certificate.Raw)
	t.Setenv("SSL_CERT_FILE", filepath.Join(files, "ca.pem"))
	_, port, _ := net.SplitHostPort(directory.address)

	const ldap = "dbms.security.ldap."
	both := []string{"dbms.security.authentication_providers=ldap,native", "dbms.security.authorization_providers=ldap,native", ldap + "host=localhost:" + port, ldap + "use_starttls=true"}
	mapping := ldap + `authorization.group_to_role_mapping="cn=staff, dc=example,dc=com"=reader;"cn=writers,dc=example,dc=com"=publisher;"cn=company,ou=users,dc=example,dc=com"=architect`
	system := []string{ldap + "authorization.use_system_account=true", ldap + "authorization.system_username=cn=system", ldap + "authorization.system_password=system-in-ldap"}
	const refused = "Neo.ClientError.Security.Unauthorized"
	check := func(server *testProcess, want map[[2]string]string) {
		t.Helper()
		for login, want := range want {
			got, err := server.runAs(neo4j.BasicAuth(login[0], login[1], ""), rolesOfUser)
			if err != nil {
				got = []any{codeOf(err)}
			}
			if !slices.Equal(got, []any{want}) {
				t.Errorf("%v: got %v, %v, want %s", login, got, err, want)
			}
		}
	}

	t.Run("the account of the user", func(t *testing.T) {
		server := startAlone(t, append(both, mapping)...)
		server.run("bolt", "system", `CREATE USER ann SET PASSWORD 'ann-in-here' CHANGE NOT REQUIRED`)
		check(server, map[[2]string]string{
			{"ann", "ann-in-ldap"}: "ann reader PUBLIC", {"ben", "ben-in-ldap"}: "ben publisher PUBLIC", {"ann", "ann-in-here"}: "ann PUBLIC",
			{"neo4j", "secret-of-all"}: "neo4j admin PUBLIC", {"ben", ""}: refused, {"ben", "x"}: refused, {"*", "ben-in-ldap"}: refused,
			{"ben,ou=users,dc=example,dc=com", "ben-in-ldap"}: refused,
		})
	})
	t.Run("a system account", func(t *testing.T) {
		server := startAlone(t, slices.Concat(both, system, []string{mapping, ldap + "authentication.search_for_attribute=true"})...)
		server.run("bolt", "system", `CREATE USER max SET PASSWORD 'max-in-here' CHANGE NOT REQUIRED`)
		check(server, map[[2]string]string{{"ann", "ann-in-ldap"}: "ann reader PUBLIC", {"max", "max-in-here"}: "max publisher PUBLIC", {"*", "ann-in-ldap"}: refused})
		if got := server.run("bolt", "system", `SHOW SETTINGS 'dbms.security.ldap.authorization.system_password' YIELD value`); !slices.Equal(got, []any{"*******"}) {
			t.Errorf("the password of the system account is %v", got)
		}
	})
	t.Run("nested groups and one that can log in", func(t *testing.T) {
		server := startAlone(t, append(both, mapping, ldap+"authorization.nested_groups_enabled=true", ldap+"authorization.access_permitted_group=cn=company,ou=users,dc=example,dc=com")...)
		check(server, map[[2]string]string{{"ann", "ann-in-ldap"}: "ann architect PUBLIC", {"ben", "ben-in-ldap"}: refused})
	})
	t.Run("only users of the server", func(t *testing.T) {
		server := startAlone(t, append(both, mapping, "dbms.security.require_local_user=true")...)
		server.run("bolt", "system", `CREATE USER anna SET AUTH 'ldap' {SET ID 'UID=ann, ou=users, dc=example, dc=com'}`)
		check(server, map[[2]string]string{{"ann", "ann-in-ldap"}: "anna reader PUBLIC", {"ben", "ben-in-ldap"}: refused})
	})
	t.Run("no directory", func(t *testing.T) {
		server := startAlone(t, both[0], both[1], ldap+"host=localhost:1")
		check(server, map[[2]string]string{{"neo4j", "secret-of-all"}: "neo4j admin PUBLIC"})
		if err := connect(t, server, "ann", "ann-in-ldap").VerifyConnectivity(context.Background()); codeOf(err) != "Neo.TransientError.Security.AuthProviderFailed" {
			t.Error(err)
		}
	})
	t.Run("other groups during a session", func(t *testing.T) {
		server := startAlone(t, slices.Concat(both, system, []string{mapping, "dbms.security.auth_cache_ttl=1s"})...)
		server.run("bolt", "neo4j", `RETURN 1`) // it has started
		ctx := context.Background()
		session := connect(t, server, "ben", "ben-in-ldap").NewSession(ctx, neo4j.SessionConfig{})
		defer session.Close(ctx) //nolint:errcheck
		ask := func(want any) {
			t.Helper()
			result, err := session.Run(ctx, rolesOfUser, nil)
			if err != nil {
				t.Error(err)
			} else if record, err := result.Single(ctx); err != nil || record.Values[0] != want {
				t.Errorf("got %v, %v, want %v", record, err, want)
			}
		}
		ask("ben publisher PUBLIC")
		directory.mu.Lock()
		directory.entries["uid=ben,ou=users,dc=example,dc=com"]["memberOf"] = []string{"cn=staff,dc=example,dc=com"}
		directory.mu.Unlock()
		time.Sleep(1100 * time.Millisecond)
		ask("ben reader PUBLIC")
		directory.mu.Lock()
		delete(directory.entries, "uid=ben,ou=users,dc=example,dc=com")
		directory.mu.Unlock()
		time.Sleep(1100 * time.Millisecond)
		if _, err := session.Run(ctx, rolesOfUser, nil); err == nil {
			t.Error("the directory does not know the user any more")
		}
	})
	if directory.plain {
		t.Error("a password was not encrypted")
	}
}

func connect(t *testing.T, server *testProcess, user, password string) neo4j.DriverWithContext {
	t.Helper()
	driver, err := neo4j.NewDriverWithContext("bolt://localhost:"+server.ports[0], neo4j.BasicAuth(user, password, ""))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = driver.Close(context.Background()) })
	return driver
}
