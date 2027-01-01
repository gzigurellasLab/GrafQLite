package boltserver

import (
	"net/http"
	"net/http/httptest"
	"slices"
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
