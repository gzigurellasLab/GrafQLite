package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/neo4j/neo4j-go-driver/v5/neo4j"
)

// testAuthority signs the certificates of the servers of a cluster.
type testAuthority struct {
	t           *testing.T
	certificate *x509.Certificate
	key         *ecdsa.PrivateKey
}

func newTestAuthority(t *testing.T) *testAuthority {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "cluster"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageCRLSign, SubjectKeyId: []byte{1},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	certificate, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return &testAuthority{t: t, certificate: certificate, key: key}
}

func (a *testAuthority) write(path, kind string, der []byte) {
	a.t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		a.t.Fatal(err)
	}
	if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: der}), 0o600); err != nil {
		a.t.Fatal(err)
	}
}

// directory has what a server needs, with a certificate for a host.
func (a *testAuthority) directory(serial int64, host string) string {
	a.t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		a.t.Fatal(err)
	}
	der, err := x509.CreateCertificate(rand.Reader, &x509.Certificate{
		SerialNumber: big.NewInt(serial), NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), DNSNames: []string{host},
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
	}, a.certificate, &key.PublicKey, a.key)
	if err != nil {
		a.t.Fatal(err)
	}
	private, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		a.t.Fatal(err)
	}
	directory := a.t.TempDir()
	a.write(filepath.Join(directory, "private.key"), "PRIVATE KEY", private)
	a.write(filepath.Join(directory, "public.crt"), "CERTIFICATE", der)
	a.write(filepath.Join(directory, "trusted", "ca.crt"), "CERTIFICATE", a.certificate.Raw)
	return directory
}

func (a *testAuthority) revoke(directory string, serial int64) {
	a.t.Helper()
	der, err := x509.CreateRevocationList(rand.Reader, &x509.RevocationList{
		Number: big.NewInt(1), ThisUpdate: time.Now().Add(-time.Minute), NextUpdate: time.Now().Add(time.Hour),
		RevokedCertificateEntries: []x509.RevocationListEntry{{SerialNumber: big.NewInt(serial), RevocationTime: time.Now()}},
	}, a.certificate, a.key)
	if err != nil {
		a.t.Fatal(err)
	}
	a.write(filepath.Join(directory, "revoked", "list.crl"), "X509 CRL", der)
}

func TestClusterPolicy(t *testing.T) {
	ours, others := newTestAuthority(t), newTestAuthority(t)
	policy := func(directory string) clusterPolicy {
		return clusterPolicy{directory: directory, privateKey: "private.key", certificate: "public.crt", trusted: "trusted", revoked: "revoked", clientAuth: "REQUIRE", verifyHost: true, versions: []string{"TLSv1.2", "TLSv1.3"}}
	}
	revoking := ours.directory(2, "b.example")
	ours.revoke(revoking, 7)
	for _, c := range []struct {
		name           string
		client, server clusterPolicy
		change         func(client, server *clusterPolicy)
		refused        bool
	}{
		{name: "same authority", client: policy(ours.directory(1, "a.example")), server: policy(ours.directory(2, "b.example"))},
		{name: "client of another authority", client: policy(others.directory(1, "a.example")), server: policy(ours.directory(2, "b.example")), refused: true,
			change: func(client, _ *clusterPolicy) { client.trustAll = true }},
		{name: "server of another authority", client: policy(ours.directory(1, "a.example")), server: policy(others.directory(2, "b.example")), refused: true,
			change: func(_, server *clusterPolicy) { server.trustAll = true }},
		{name: "certificate of another host", client: policy(ours.directory(1, "a.example")), server: policy(ours.directory(2, "c.example")), refused: true},
		{name: "host not checked", client: policy(ours.directory(1, "a.example")), server: policy(ours.directory(2, "c.example")),
			change: func(client, _ *clusterPolicy) { client.verifyHost = false }},
		{name: "host not checked, another authority", client: policy(ours.directory(1, "a.example")), server: policy(others.directory(2, "b.example")), refused: true,
			change: func(client, server *clusterPolicy) { client.verifyHost, server.trustAll = false, true }},
		{name: "revoked certificate", client: policy(ours.directory(7, "a.example")), server: policy(revoking), refused: true},
		{name: "another certificate is revoked", client: policy(ours.directory(8, "a.example")), server: policy(revoking)},
		{name: "another authority, all trusted", client: policy(others.directory(1, "a.example")), server: policy(ours.directory(2, "b.example")),
			change: func(client, server *clusterPolicy) { client.trustAll, server.trustAll = true, true }},
		{name: "no common version", client: policy(ours.directory(1, "a.example")), server: policy(ours.directory(2, "b.example")), refused: true,
			change: func(client, server *clusterPolicy) {
				client.versions, server.versions = []string{"TLSv1.2"}, []string{"TLSv1.3"}
			}},
		{name: "no common cipher suite", client: policy(ours.directory(1, "a.example")), server: policy(ours.directory(2, "b.example")), refused: true,
			change: func(client, server *clusterPolicy) {
				client.versions = []string{"TLSv1.2"}
				client.ciphers, server.ciphers = []string{"TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256"}, []string{"TLS_ECDHE_ECDSA_WITH_AES_256_GCM_SHA384"}
			}},
	} {
		t.Run(c.name, func(t *testing.T) {
			if c.change != nil {
				c.change(&c.client, &c.server)
			}
			if err := handshake(t, c.client, c.server, "b.example"); (err != nil) != c.refused {
				t.Errorf("handshake: %v, want refused: %v", err, c.refused)
			}
		})
	}
}

// handshake connects two servers, and returns the first error of both.
func handshake(t *testing.T, client, server clusterPolicy, host string) error {
	t.Helper()
	configs := make([]*tls.Config, 2)
	for i, policy := range []clusterPolicy{client, server} {
		config, _, err := policy.open()
		if err != nil {
			t.Fatal(err)
		}
		configs[i] = config
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()
	result := make(chan error, 1)
	go func() {
		connection, err := listener.Accept()
		if err != nil {
			result <- err
			return
		}
		defer func() { _ = connection.Close() }()
		_ = connection.SetDeadline(time.Now().Add(10 * time.Second))
		result <- tls.Server(connection, configs[1]).Handshake()
	}()
	connection, err := net.Dial("tcp", listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	_ = connection.SetDeadline(time.Now().Add(10 * time.Second))
	config := configs[0].Clone()
	config.ServerName = host
	err = tls.Client(connection, config).Handshake()
	_ = connection.Close()
	if other := <-result; err == nil {
		err = other
	}
	return err
}

func TestClusterPolicyProblems(t *testing.T) {
	complete := newTestAuthority(t).directory(1, "localhost")
	for name, c := range map[string]struct {
		change func(*clusterPolicy)
		want   string
	}{
		"no key":          {func(p *clusterPolicy) { p.privateKey = "other.key" }, "other.key"},
		"no directory":    {func(p *clusterPolicy) { p.trusted = "other" }, "other"},
		"unknown version": {func(p *clusterPolicy) { p.versions = []string{"SSLv3"} }, "SSLv3"},
		"unknown cipher":  {func(p *clusterPolicy) { p.ciphers = []string{"TLS_NONE"} }, "TLS_NONE"},
		"nothing trusted": {func(p *clusterPolicy) { p.trusted = "empty" }, "certificate"},
	} {
		if err := os.MkdirAll(filepath.Join(complete, "empty"), 0o700); err != nil {
			t.Fatal(err)
		}
		policy := clusterPolicy{directory: complete, privateKey: "private.key", certificate: "public.crt", trusted: "trusted", revoked: "revoked", clientAuth: "REQUIRE", versions: []string{"TLSv1.3"}}
		c.change(&policy)
		if _, _, err := policy.open(); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestEncryptedCluster(t *testing.T) {
	authority := newTestAuthority(t)
	servers := newTestProcesses(t, 3, "initial.dbms.default_primaries_count=3", "dbms.ssl.policy.cluster.enabled=true",
		"dbms.routing.default_router=SERVER", "dbms.routing.client_side.enforce_for_domains=*.0.0.1")
	var directoryOfFirst string
	for i, server := range servers {
		directory := authority.directory(int64(i+1), "localhost")
		server.args = append(server.args, "--setting", "dbms.ssl.policy.cluster.base_directory="+directory)
		if i == 0 {
			directoryOfFirst = directory
			server.args = append(server.args, "--setting", "server.http.enabled=false", "--setting", "server.https.enabled=true",
				"--setting", "server.https.listen_address=:"+server.ports[4], "--setting", "server.https.advertised_address=:"+server.ports[4],
				"--setting", "dbms.ssl.policy.https.enabled=true", "--setting", "dbms.ssl.policy.https.base_directory="+directory)
		}
		server.start()
	}
	checkHTTPS(t, servers[0], authority, 1)
	// A new certificate for the same directory.
	if err := os.CopyFS(filepath.Join(directoryOfFirst, "new"), os.DirFS(authority.directory(10, "localhost"))); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"private.key", "public.crt"} {
		if err := os.Rename(filepath.Join(directoryOfFirst, "new", name), filepath.Join(directoryOfFirst, name)); err != nil {
			t.Fatal(err)
		}
	}
	servers[0].run("bolt", "system", `CALL dbms.security.reloadTLS()`)
	checkHTTPS(t, servers[0], authority, 10)
	servers[0].run("neo4j", "neo4j", `CREATE (:Movie)`)
	for _, server := range servers {
		server.waitFor("neo4j", `MATCH (m:Movie) RETURN count(m)`, int64(1))
	}
	ctx := context.Background()
	// Each server takes writes, and passes them to the leader.
	for _, server := range servers {
		server.run("neo4j", "neo4j", `MERGE (:Passed)`)
	}
	// Each server asks the others for the graphs of a composite database.
	servers[0].run("neo4j", "system", `CREATE COMPOSITE DATABASE films WAIT`)
	for _, name := range []string{"old", "new", "other"} {
		servers[0].run("neo4j", "system", `CREATE DATABASE `+name+` TOPOLOGY 1 PRIMARY WAIT`)
		servers[0].run("neo4j", "system", `CREATE ALIAS films.`+name+` FOR DATABASE `+name)
		servers[0].run("neo4j", "films", `USE films.`+name+` CREATE (:Movie)`)
	}
	for _, server := range servers {
		if got := server.run("neo4j", "films", `UNWIND graph.names() AS name CALL (name) { USE graph.byName(name) MATCH (m:Movie) RETURN count(m) AS n } RETURN sum(n)`); !slices.Equal(got, []any{int64(3)}) {
			t.Errorf("%v movies in the composite database, want 3", got)
		}
	}
	servers[0].waitFor("system", `SHOW DATABASE neo4j YIELD currentPrimariesCount RETURN DISTINCT currentPrimariesCount`, int64(3))
	// A driver repeats a transaction if the leader dies during it.
	leader := servers[0].run("bolt", "system", `SHOW DATABASE neo4j YIELD address, writer WHERE writer RETURN address`)[0]
	lost := slices.IndexFunc(servers, func(p *testProcess) bool { return leader == "localhost:"+p.ports[0] })
	driver, err := neo4j.NewDriverWithContext("neo4j://localhost:"+servers[(lost+1)%3].ports[0], neo4j.BasicAuth("neo4j", "secret-of-all", ""))
	if err != nil {
		t.Fatal(err)
	}
	session := driver.NewSession(ctx, neo4j.SessionConfig{DatabaseName: "neo4j"})
	attempts := 0
	_, err = session.ExecuteWrite(ctx, func(tx neo4j.ManagedTransaction) (any, error) {
		if _, err := tx.Run(ctx, `CREATE (:Repeated)`, nil); err != nil {
			return nil, err
		}
		if attempts++; attempts == 1 {
			servers[lost].kill()
		}
		return nil, nil
	})
	if err != nil || attempts < 2 {
		t.Errorf("transaction on a server that dies: %v after %d attempts", err, attempts)
	}
	_ = session.Close(ctx)
	_ = driver.Close(ctx)
	servers[lost].start()
	servers[lost].waitFor("neo4j", `MATCH (r:Repeated) RETURN count(r)`, int64(1))
	// A client that uses another name of the server finds the leader itself.
	for host, want := range map[string]int{"localhost": 1, "127.0.0.1": 3} {
		driver, err := neo4j.NewDriverWithContext("bolt://localhost:"+servers[0].ports[0], neo4j.BasicAuth("neo4j", "secret-of-all", ""))
		if err != nil {
			t.Fatal(err)
		}
		result, err := neo4j.ExecuteQuery(ctx, driver, `CALL dbms.routing.getRoutingTable({address: $address}, 'neo4j') YIELD servers UNWIND servers AS s UNWIND s.addresses AS a RETURN DISTINCT a`,
			map[string]any{"address": host + ":" + servers[0].ports[0]}, neo4j.EagerResultTransformer)
		if err != nil || len(result.Records) != want {
			t.Errorf("routing table for %s: %v, %v", host, result, err)
		}
		_ = driver.Close(ctx)
	}
	// Nobody without a certificate gets an answer.
	for _, port := range servers[0].ports[1:4] { // those for other servers
		connection, err := tls.Dial("tcp", "localhost:"+port, &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS12}) //nolint:gosec // a client that does not care
		if err != nil {
			continue
		}
		_ = connection.SetDeadline(time.Now().Add(10 * time.Second))
		if _, err := connection.Read(make([]byte, 1)); err == nil || !strings.Contains(err.Error(), "certificate") {
			t.Errorf("port %s answers a client without a certificate: %v", port, err)
		}
		_ = connection.Close()
	}
}

// checkHTTPS asks a server over HTTPS. The number is that of its certificate.
func checkHTTPS(t *testing.T, server *testProcess, authority *testAuthority, serial int64) {
	t.Helper()
	address := "localhost:" + server.ports[4]
	server.waitFor("system", `SHOW SERVERS YIELD httpAddress, httpsAddress WHERE httpAddress IS NULL RETURN httpsAddress`, address)
	roots := x509.NewCertPool()
	roots.AddCert(authority.certificate)
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}}}
	request, err := http.NewRequest(http.MethodGet, "https://"+address+"/db/system/cluster/available", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.SetBasicAuth("neo4j", "secret-of-all")
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Errorf("the server answers %s", response.Status)
	}
	if got := response.TLS.PeerCertificates[0].SerialNumber; got.Int64() != serial {
		t.Errorf("the server has certificate %v, want %d", got, serial)
	}
	client.CloseIdleConnections()
}
