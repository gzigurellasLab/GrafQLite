package boltserver

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

// The privileges on address ranges count for the server that has the objects.
func TestLoadPrivilegesOfCloudStorage(t *testing.T) {
	storage := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("ABBA"))
	}))
	defer storage.Close()
	t.Setenv("AWS_ENDPOINT_URL_S3", storage.URL)
	t.Setenv("AWS_ACCESS_KEY_ID", "KEY")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "secret")

	server, run := roleServer(t)
	if got := run("ann> LOAD CSV FROM 's3://bands/artists.csv' AS line RETURN line[0]"); !slices.Equal(got, []string{"ABBA"}) {
		t.Fatalf("with the privileges of PUBLIC: %q", got)
	}
	ann := &connState{principal: "ann", roles: []string{"reader"}}
	for _, step := range []struct{ command, address string }{
		{"REVOKE LOAD ON ALL DATA FROM PUBLIC", ""},
		{"GRANT LOAD ON CIDR '10.0.0.0/8' TO reader", ""},
		{"GRANT LOAD ON CIDR '127.0.0.0/8' TO reader", "127.0.0.1"},
		{"DENY LOAD ON CIDR '127.0.0.1/32' TO reader", ""},
	} {
		run(step.command)
		access, err := server.authorizeLoadCSVSource(ann, "s3://bands/artists.csv")
		if access.ResolvedIP != step.address || (err == nil) != (step.address != "") {
			t.Errorf("after %s: %q, %v", step.command, access.ResolvedIP, err)
		}
	}
}

// A name can have another address after the check, and a server can redirect to
// another one. So LOAD CSV must connect to the address that was checked.
func TestDeniedAddressesKeepTheCheckedOne(t *testing.T) {
	server, run := roleServer(t)
	ann := &connState{principal: "ann", roles: []string{"reader"}}
	for _, step := range []struct{ command, source, address string }{
		{"RETURN 1", "http://localhost/artists.csv", ""},
		{"DENY LOAD ON CIDR '169.254.0.0/16' TO reader", "http://localhost/artists.csv", "127.0.0.1"},
		{"RETURN 1", "http://127.0.0.2/artists.csv", "127.0.0.2"},
		{"RETURN 1", "file:///artists.csv", ""},
	} {
		run(step.command)
		access, err := server.authorizeLoadCSVSource(ann, step.source)
		if got := strings.Replace(access.ResolvedIP, "::1", "127.0.0.1", 1); err != nil || got != step.address {
			t.Errorf("%s after %s: address %q, %v, want %q", step.source, step.command, got, err, step.address)
		}
	}
}
