package main

import (
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestFindServersInKubernetes(t *testing.T) {
	answer, status := `{"kind": "ServiceList", "items": [
		{"metadata": {"name": "server-2"}, "spec": {"ports": [{"name": "bolt", "port": 7687}, {"name": "cluster", "port": 6001}]}},
		{"metadata": {"name": "server-1"}, "spec": {"ports": [{"name": "cluster", "port": 6000}]}},
		{"metadata": {"name": "other"}, "spec": {"ports": [{"name": "http", "port": 80}]}}]}`, http.StatusOK
	api := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/namespaces/graphs/services" || r.FormValue("labelSelector") != "app=grafqlite,tier in (a, b)" || r.Header.Get("Authorization") != "Bearer the-token" {
			t.Errorf("request %s with authorization %q", r.URL, r.Header.Get("Authorization"))
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(answer))
	}))
	defer api.Close()
	directory := t.TempDir()
	write := func(name, content string) string {
		path := filepath.Join(directory, name)
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	source := kubernetes{
		address:   strings.TrimPrefix(api.URL, "https://"),
		authority: write("ca.crt", string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: api.Certificate().Raw}))),
		token:     write("token", "the-token\n"), namespace: write("namespace", "graphs\n"),
		domain: "cluster.local", labels: "app=grafqlite,tier in (a, b)", port: "cluster",
	}
	got, err := source.findServers(t.Context())
	if want := []string{"server-1.graphs.svc.cluster.local:6000", "server-2.graphs.svc.cluster.local:6001"}; err != nil || !slices.Equal(got, want) {
		t.Errorf("got %v, %v, want %v", got, err, want)
	}

	answer, status = `{"kind": "Status", "message": "services is forbidden"}`, http.StatusForbidden
	if _, err := source.findServers(t.Context()); err == nil || !strings.Contains(err.Error(), "services is forbidden") {
		t.Errorf("refused request: %v", err)
	}
	source.authority = write("empty.crt", "")
	if _, err := source.findServers(t.Context()); err == nil || !strings.Contains(err.Error(), "empty.crt") {
		t.Errorf("no certificate: %v", err)
	}
}
