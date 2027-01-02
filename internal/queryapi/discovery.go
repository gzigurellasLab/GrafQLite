package queryapi

import (
	"encoding/json"
	"net"
	"net/http"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
)

// discovery is the answer for /. Its fields are in the manual of Neo4j.
type discovery struct {
	BoltRouting      string   `json:"bolt_routing"`
	BoltDirect       string   `json:"bolt_direct"`
	Query            string   `json:"query,omitempty"`
	QueryAPI         string   `json:"query_api,omitempty"`
	Transaction      string   `json:"transaction,omitempty"`
	QueryAPIVersions []string `json:"query_api_versions"`
	ServerCluster    string   `json:"dbms/cluster,omitempty"`
	DatabaseCluster  string   `json:"db/cluster,omitempty"`
	Version          string   `json:"neo4j_version"`
	Edition          string   `json:"neo4j_edition"`
}

// discover tells everybody where the services of the server are.
func (a *api) discover(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Vary", "Accept")
	switch r.Method {
	case "GET", "HEAD":
	case "OPTIONS":
		answerPreflight(w, r, []string{"HEAD", "GET", "OPTIONS"})
		return
	default:
		w.Header().Set("Allow", "GET,OPTIONS")
		refuse(w, http.StatusMethodNotAllowed)
		return
	}
	if wanted, ok := wantedForm(r.Header.Values("Accept")); !ok || wanted.contentType != jsonType {
		refuse(w, http.StatusNotAcceptable)
		return
	}
	scheme, asked := a.Forwarding.address(r)
	web := scheme + "://" + asked
	host, port, err := net.SplitHostPort(a.BoltAddress)
	if err == nil && host == "" {
		host = hostOf(asked)
	}
	bolt := net.JoinHostPort(host, port)
	answer := discovery{
		BoltRouting: "neo4j://" + bolt, BoltDirect: "bolt://" + bolt,
		QueryAPIVersions: []string{}, Version: cypher.NewestVersion, Edition: "community",
	}
	if !a.WithoutQueryAPI {
		answer.Query, answer.QueryAPI = web+"/db/{databaseName}/query/v2", web+"/db/{databaseName}/query/v{queryApiMajorVersion}"
		answer.QueryAPIVersions = []string{"2.1"}
	}
	if !a.WithoutOlderAPI {
		answer.Transaction = web + "/db/{databaseName}/tx"
	}
	if a.InCluster {
		answer.ServerCluster, answer.DatabaseCluster = web+"/dbms/cluster", web+"/db/{databaseName}/cluster"
	}
	w.Header().Set("Content-Type", jsonType)
	_ = json.NewEncoder(w).Encode(answer)
}

// hostOf returns the host of an address that may have a port.
func hostOf(address string) string {
	if host, _, err := net.SplitHostPort(address); err == nil {
		return host
	}
	return strings.Trim(address, "[]")
}
