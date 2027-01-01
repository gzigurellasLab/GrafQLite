package cloudstorage

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAddressOfABlobInAzure(t *testing.T) {
	withoutCredentials(t)
	for _, test := range []struct{ uri, suffix, want string }{
		{"azb://music/bands/2026/artists of rock.csv", "", "https://music.blob.core.windows.net/bands/2026/artists%20of%20rock.csv"},
		{"azb://music/bands/artists.csv", "blob.core.usgovcloudapi.net", "https://music.blob.core.usgovcloudapi.net/bands/artists.csv"},
	} {
		request, err := NewRequest(context.Background(), test.uri, Options{AzureSuffix: test.suffix})
		if err != nil {
			t.Errorf("%s: %v", test.uri, err)
			continue
		}
		if got := request.URL.String(); got != test.want {
			t.Errorf("%s: %s, want %s", test.uri, got, test.want)
		}
		if request.Header.Get("X-Ms-Version") == "" || request.Header.Get("Authorization") != "" {
			t.Errorf("%s: headers %v", test.uri, request.Header)
		}
	}
	for uri, want := range map[string]string{"azb://music": "no container", "azb://music/bands": "no object", "azb://music/bands/": "no object", "azb:///bands/a.csv": "no account"} {
		if err := Check(uri); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", uri, err, want)
		}
	}
}

func TestWhereTokensOfAzureComeFrom(t *testing.T) {
	withoutCredentials(t)
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		const storage = "https://storage.azure.com/"
		application := r.URL.Path == "/tenant/oauth2/v2.0/token" && r.FormValue("grant_type") == "client_credentials" &&
			r.FormValue("client_id") == "app" && r.FormValue("scope") == storage+".default"
		token := ""
		switch {
		case r.URL.Path == "/identity" && r.Header.Get("X-Identity-Header") == "let me in" && r.FormValue("resource") == storage:
			token = "machine " + r.FormValue("client_id")
		case application && r.FormValue("client_secret") == "s":
			token = "application"
		case application && r.FormValue("client_assertion") == "proof" &&
			r.FormValue("client_assertion_type") == "urn:ietf:params:oauth:client-assertion-type:jwt-bearer":
			token = "workload"
		default:
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error": "invalid_client"}`))
			return
		}
		_, _ = w.Write([]byte(`{"access_token": "` + token + `", "expires_in": "3599"}`))
	}))
	defer service.Close()
	check := func(what, want, wantError string) {
		t.Helper()
		forgetCredentials()
		request, err := NewRequest(context.Background(), "azb://music/bands/artists.csv", Options{AzureAuthority: service.URL + "/"})
		if err != nil {
			if wantError == "" || !strings.Contains(err.Error(), wantError) {
				t.Errorf("%s: %v, want %q", what, err, wantError)
			}
			return
		}
		if got := request.Header.Get("Authorization"); got != want || wantError != "" {
			t.Errorf("%s: authorization %q, want %q and error %q", what, got, want, wantError)
		}
	}

	check("nothing", "", "")

	tools := t.TempDir()
	script := "#!/bin/sh\n[ \"$*\" = 'account get-access-token --output json --resource https://storage.azure.com/' ] && echo '{\"accessToken\": \"person\", \"expires_on\": 4102444800}'\n"
	if err := os.WriteFile(filepath.Join(tools, "az"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", tools+":/bin:/usr/bin")
	check("az login", "Bearer person", "")

	t.Setenv("IDENTITY_ENDPOINT", service.URL+"/identity")
	t.Setenv("IDENTITY_HEADER", "let me in")
	check("machine", "Bearer machine ", "")
	t.Setenv("AZURE_CLIENT_ID", "app")
	check("named identity of the machine", "Bearer machine app", "")

	t.Setenv("AZURE_TENANT_ID", "tenant")
	proof := filepath.Join(tools, "proof")
	if err := os.WriteFile(proof, []byte("proof\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AZURE_FEDERATED_TOKEN_FILE", proof)
	check("workload", "Bearer workload", "")
	t.Setenv("AZURE_CLIENT_SECRET", "s")
	check("application", "Bearer application", "")
	t.Setenv("AZURE_CLIENT_SECRET", "wrong")
	check("wrong password", "", "401 Unauthorized (invalid_client)")
}
