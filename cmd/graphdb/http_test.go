package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"io"
	"net"
	"net/http"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/neo4j/neo4j-go-driver/v5/neo4j"
)

// httpClient sends requests to a server.
type httpClient struct {
	t      *testing.T
	client http.Client
	url    string
	login  string // user:password
}

// ask returns the status and the answer. Headers are like "Accept: text/plain".
func (c *httpClient) ask(method, path, body string, headers ...string) (int, string) {
	c.t.Helper()
	status, answer, err := c.try(method, path, body, headers...)
	if err != nil {
		c.t.Fatal(err)
	}
	return status, answer
}

func (c *httpClient) try(method, path, body string, headers ...string) (int, string, error) {
	request, err := http.NewRequest(method, c.url+path, strings.NewReader(body))
	if err != nil {
		return 0, "", err
	}
	if user, password, given := strings.Cut(c.login, ":"); given {
		request.SetBasicAuth(user, password)
	}
	request.Header.Set("Content-Type", "application/json")
	for _, header := range headers {
		name, value, _ := strings.Cut(header, ": ")
		request.Header.Set(name, value)
		if name == "Host" {
			request.Host = value
		}
	}
	response, err := c.client.Do(request)
	if err != nil {
		return 0, "", err
	}
	defer func() { _ = response.Body.Close() }()
	text, err := io.ReadAll(response.Body)
	return response.StatusCode, string(text), err
}

// wait returns when the server answers.
func (c *httpClient) wait() {
	c.t.Helper()
	for start := time.Now(); ; time.Sleep(20 * time.Millisecond) {
		_, _, err := c.try("GET", "/", "")
		if err == nil {
			return
		}
		if time.Since(start) > 20*time.Second {
			c.t.Fatal(err)
		}
	}
}

const (
	queryPath = "/db/neo4j/query/v2"
	oneRow    = `{"statement":"RETURN 1 AS x"}`
)

func TestQueryAPIOfServers(t *testing.T) {
	address := freeAddress(t)
	server := startAlone(t, "server.http.listen_address="+address)
	server.run("bolt", "neo4j", "CREATE (:Movie)")
	client := &httpClient{t: t, url: "http://" + address}
	if status, text := client.ask("GET", "/", ""); status != 200 || !strings.Contains(text, `"bolt_direct":"bolt://127.0.0.1:`+server.ports[0]+`"`) || strings.Contains(text, "cluster") {
		t.Errorf("addresses: %d %s", status, text)
	}
	for login, want := range map[string]int{"neo4j:secret-of-all": 202, "neo4j:wrong": 401, "": 401} {
		client.login = login
		status, text := client.ask("POST", queryPath, `{"statement":"MATCH (m:Movie) RETURN count(m) AS movies"}`)
		if status != want || want == 202 && !strings.Contains(text, `"values":[[1]]`) {
			t.Errorf("login %q: %d %s", login, status, text)
		}
	}
	client.login = "neo4j:secret-of-all"
	if status, _ := client.ask("GET", "/db/neo4j/cluster/available", ""); status != 404 {
		t.Errorf("outside a cluster: %d", status)
	}
	if status, _ := client.ask("POST", queryPath, oneRow, "Origin: https://example.com"); status != 202 {
		t.Errorf("another site with a login: %d", status)
	}
}

func TestQueryAPIOverHTTPS(t *testing.T) {
	address, plain := strings.Replace(freeAddress(t), "127.0.0.1", "localhost", 1), freeAddress(t)
	authority := newTestAuthority(t)
	server := startAlone(t, "server.http.enabled=false", "server.http.listen_address="+plain, "server.https.enabled=true", "server.https.listen_address="+address,
		"dbms.ssl.policy.https.enabled=true", "dbms.ssl.policy.https.base_directory="+authority.directory(1, "localhost"))
	server.run("bolt", "neo4j", "RETURN 1")
	roots := x509.NewCertPool()
	roots.AddCert(authority.certificate)
	client := &httpClient{t: t, url: "https://" + address, login: "neo4j:secret-of-all"}
	client.client.Transport = &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}, ForceAttemptHTTP2: true}
	if status, text := client.ask("GET", "/", ""); status != 200 || !strings.Contains(text, `"query":"https://`+address+"/db/") {
		t.Errorf("addresses: %d %s", status, text)
	}
	if status, _ := client.ask("POST", queryPath, oneRow); status != 202 {
		t.Errorf("statement: %d", status)
	}
	response, err := client.client.Get(client.url)
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	if response.ProtoMajor != 2 {
		t.Errorf("protocol %s", response.Proto)
	}
	if conn, err := net.Dial("tcp", plain); err == nil {
		_ = conn.Close()
		t.Error("the server waits without encryption too")
	}
}

// Servers on one computer have the same address by default. The second does
// without it, unless a setting asks for it.
func TestAddressForHTTPIsTaken(t *testing.T) {
	if listener, err := net.Listen("tcp", "localhost:7474"); err == nil { // otherwise another program has it
		defer func() { _ = listener.Close() }()
	}
	server := startAlone(t)
	server.run("bolt", "neo4j", "RETURN 1")
	if output := server.output.String(); !strings.Contains(output, "no HTTP at localhost:7474") {
		t.Errorf("output %s", output)
	}
	listener, err := net.Listen("tcp", "localhost:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()
	command := gqlCommand("serve-root", t.TempDir(), "--port", "0", "--setting", "server.http.listen_address="+listener.Addr().String())
	if output, err := command.CombinedOutput(); err == nil || !strings.Contains(string(output), "server.http.listen_address") {
		t.Errorf("a server with a given address: %v %s", err, output)
	}
}

// A server without users accepts everybody at this computer, but not the pages
// of other sites in a browser.
func TestQueryAPIWithoutUsers(t *testing.T) {
	address := freeAddress(t)
	command := gqlCommand("serve", t.TempDir()+"/a.gqlite", "--port", "0", "--setting", "server.http.listen_address="+address)
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = command.Process.Kill(); _ = command.Wait() }()
	client := &httpClient{t: t, url: "http://" + address}
	client.wait()
	if status, text := client.ask("POST", queryPath, oneRow); status != 202 {
		t.Errorf("without a browser: %d %s", status, text)
	}
	for _, header := range []string{"Origin: https://example.com", "Sec-Fetch-Site: cross-site", "Host: example.com"} {
		if status, text := client.ask("POST", queryPath, oneRow, header); status != 403 || !strings.Contains(text, "Neo.ClientError.Security.Forbidden") {
			t.Errorf("%s: %d %s", header, status, text)
		}
	}
	output, err := gqlCommand("serve-root", t.TempDir(), "--port", "0", "--setting", "server.http.listen_address=0.0.0.0:0").CombinedOutput()
	if _, failed := err.(*exec.ExitError); !failed || !strings.Contains(string(output), "refusing") {
		t.Errorf("for everybody: %v %s", err, output)
	}
}

// A stopping server finishes the requests that it has.
func TestStopWithHTTPRequests(t *testing.T) {
	address := freeAddress(t)
	server := startAlone(t, "server.http.listen_address="+address)
	server.run("bolt", "neo4j", "CREATE (:Movie)")
	ctx := context.Background()
	session := connect(t, server, "neo4j", "secret-of-all").NewSession(ctx, neo4j.SessionConfig{})
	defer func() { _ = session.Close(ctx) }()
	first, err := session.BeginTransaction(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := first.Run(ctx, "MATCH (m:Movie) SET m.year = 1999", nil); err != nil {
		t.Fatal(err)
	}
	client := &httpClient{t: t, url: "http://" + address, login: "neo4j:secret-of-all"}
	answered := make(chan string, 1)
	go func() {
		status, text, err := client.try("POST", queryPath, `{"statement":"MATCH (m:Movie) SET m.seen = true RETURN m.year"}`)
		answered <- fmt.Sprint(status, text, err)
	}()
	server.waitFor("neo4j", "SHOW TRANSACTIONS YIELD currentQuery WHERE currentQuery CONTAINS 'm.seen =' AND NOT currentQuery STARTS WITH 'SHOW' RETURN count(*)", int64(1))
	ended := server.stop()
	for start := time.Now(); !strings.Contains(server.output.String(), "stopping"); time.Sleep(10 * time.Millisecond) {
		if time.Since(start) > 20*time.Second {
			t.Fatal("the server does not stop")
		}
	}
	if err := first.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if got := <-answered; !strings.HasPrefix(got, "202") || !strings.Contains(got, `"values":[[1999]]`) {
		t.Errorf("the client got %s", got)
	}
	ends(t, ended, 15*time.Second)
}
