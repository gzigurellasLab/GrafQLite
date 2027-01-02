package main

import (
	"crypto/tls"
	"crypto/x509"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestHTTPSettings(t *testing.T) {
	address, encrypted := freeAddress(t), strings.Replace(freeAddress(t), "127.0.0.1", "localhost", 1)
	authority := newTestAuthority(t)
	server := startAlone(t, "server.http.listen_address="+address, "server.https.enabled=true", "server.https.listen_address="+encrypted,
		"dbms.ssl.policy.https.enabled=true", "dbms.ssl.policy.https.base_directory="+authority.directory(1, "localhost"),
		"dbms.security.http_access_control_allow_origin=https://example.com", "dbms.security.http_strict_transport_security=max-age=500",
		"server.http_enabled_transports=HTTP1_1", "server.queryapi.transaction_idle_timeout=1s", "server.http.x_forward.allow_hosts=db.example.com")
	server.run("bolt", "neo4j", "RETURN 1")
	roots := x509.NewCertPool()
	roots.AddCert(authority.certificate)
	client := http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}, ForceAttemptHTTP2: true}}
	for url, security := range map[string]string{"http://" + address: "", "https://" + encrypted: "max-age=500"} {
		response, err := client.Get(url)
		if err != nil {
			t.Fatal(err)
		}
		_ = response.Body.Close()
		if origin := response.Header.Get("Access-Control-Allow-Origin"); origin != "https://example.com" || response.Header.Get("Strict-Transport-Security") != security || response.ProtoMajor != 1 {
			t.Errorf("%s: %s %v", url, response.Proto, response.Header)
		}
	}
	requests := &httpClient{t: t, url: "http://" + address, login: "neo4j:secret-of-all"}
	for host, want := range map[string]bool{"db.example.com": true, "other.example.com": false} {
		if _, text := requests.ask("GET", "/", "", "X-Forwarded-Host: "+host); strings.Contains(text, "bolt://"+host) != want {
			t.Errorf("through %s: %s", host, text)
		}
	}
	if status, text := requests.ask("POST", queryPath+"/tx", oneRow); status != 202 {
		t.Fatalf("transaction: %d %s", status, text)
	}
	started := time.Now()
	server.waitFor("neo4j", "SHOW TRANSACTIONS YIELD currentQuery WHERE NOT currentQuery STARTS WITH 'SHOW' RETURN count(*)", int64(0))
	if took := time.Since(started); took > 15*time.Second {
		t.Errorf("an idle transaction ended after %s", took)
	}
}

func TestHTTPModules(t *testing.T) {
	address := freeAddress(t)
	server := startAlone(t, "server.http.listen_address="+address, "server.http_enabled_modules=BROWSER,TRANSACTIONAL_ENDPOINTS")
	server.run("bolt", "neo4j", "RETURN 1")
	client := &httpClient{t: t, url: "http://" + address, login: "neo4j:secret-of-all"}
	if status, _ := client.ask("POST", queryPath, oneRow); status != 404 {
		t.Errorf("statement: %d", status)
	}
	if status, _ := client.ask("GET", "/", ""); status != 200 {
		t.Errorf("addresses: %d", status)
	}
}

// Without users, one site can be allowed by its name.
func TestAllowedSiteWithoutUsers(t *testing.T) {
	address := freeAddress(t)
	command := gqlCommand("serve-root", t.TempDir(), "--port", "0", "--setting", "server.http.listen_address="+address,
		"--setting", "dbms.security.http_access_control_allow_origin=https://example.com")
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = command.Process.Kill(); _ = command.Wait() }()
	client := &httpClient{t: t, url: "http://" + address}
	client.wait()
	for origin, want := range map[string]int{"https://example.com": 202, "https://example.org": 403} {
		if status, text := client.ask("POST", queryPath, oneRow, "Origin: "+origin); status != want {
			t.Errorf("%s: %d %s", origin, status, text)
		}
	}
}
