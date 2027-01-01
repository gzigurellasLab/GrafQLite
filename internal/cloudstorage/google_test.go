package cloudstorage

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAddressOfAnObjectInGoogleCloud(t *testing.T) {
	withoutCredentials(t)
	address := func() string {
		request, err := NewRequest(context.Background(), "gs://my_bands/2026/artists of rock.csv", Options{})
		if err != nil {
			t.Fatal(err)
		}
		if given := request.Header.Get("Authorization"); given != "" {
			t.Errorf("authorization %q without credentials", given)
		}
		return request.URL.String()
	}
	if got, want := address(), "https://storage.googleapis.com/my_bands/2026/artists%20of%20rock.csv"; got != want {
		t.Errorf("address %s, want %s", got, want)
	}
	for endpoint, want := range map[string]string{
		"localhost:9023":         "http://localhost:9023/my_bands/2026/artists%20of%20rock.csv",
		"https://localhost:9023": "https://localhost:9023/my_bands/2026/artists%20of%20rock.csv",
	} {
		t.Setenv("STORAGE_EMULATOR_HOST", endpoint)
		if got := address(); got != want {
			t.Errorf("address %s, want %s", got, want)
		}
	}
}

// signedBy tells whether a token was signed with a key for the address, and
// by whom.
func signedBy(t *testing.T, token string, key *rsa.PublicKey, address string) string {
	t.Helper()
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return ""
	}
	signature, err := base64.RawURLEncoding.DecodeString(parts[2])
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err != nil || rsa.VerifyPKCS1v15(key, crypto.SHA256, digest[:], signature) != nil {
		return ""
	}
	text, _ := base64.RawURLEncoding.DecodeString(parts[1])
	var claims struct {
		Iss, Aud, Scope string
		Iat, Exp        int64
	}
	if json.Unmarshal(text, &claims) != nil || claims.Aud != address || claims.Exp-claims.Iat != 3600 ||
		claims.Scope != "https://www.googleapis.com/auth/devstorage.read_only" {
		return ""
	}
	return claims.Iss
}

func TestWhereTokensOfGoogleComeFrom(t *testing.T) {
	withoutCredentials(t)
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	asked := 0
	var service *httptest.Server
	service = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked++
		switch {
		case r.URL.Path == "/computeMetadata/v1/instance/service-accounts/default/token" && r.Header.Get("Metadata-Flavor") == "Google":
			_, _ = w.Write([]byte(`{"access_token": "machine", "expires_in": 3599, "token_type": "Bearer"}`))
		case r.URL.Path == "/token" && r.FormValue("grant_type") == "urn:ietf:params:oauth:grant-type:jwt-bearer" &&
			signedBy(t, r.FormValue("assertion"), &key.PublicKey, service.URL+"/token") == "loader@bands.example":
			_, _ = w.Write([]byte(`{"access_token": "service", "expires_in": 3599}`))
		case r.URL.Path == "/token" && r.FormValue("grant_type") == "refresh_token" && r.FormValue("refresh_token") == "again" &&
			r.FormValue("client_id") == "id" && r.FormValue("client_secret") == "s":
			_, _ = w.Write([]byte(`{"access_token": "person", "expires_in": 3599}`))
		default:
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error": "invalid_grant", "error_description": "secret details"}`))
		}
	}))
	defer service.Close()

	use := func(credentials map[string]string) {
		text, _ := json.Marshal(credentials)
		path := filepath.Join(t.TempDir(), "key.json")
		if err := os.WriteFile(path, text, 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", path)
	}
	check := func(what, want, wantError string) {
		t.Helper()
		forgetCredentials()
		request, err := NewRequest(context.Background(), "gs://bands/artists.csv", Options{})
		if err != nil {
			if wantError == "" || !strings.Contains(err.Error(), wantError) || strings.Contains(err.Error(), "secret") {
				t.Errorf("%s: %v, want %q", what, err, wantError)
			}
			return
		}
		if got := request.Header.Get("Authorization"); got != want || wantError != "" {
			t.Errorf("%s: authorization %q, want %q and error %q", what, got, want, wantError)
		}
	}

	check("nothing", "", "")
	t.Setenv("GCE_METADATA_HOST", strings.TrimPrefix(service.URL, "http://"))
	check("machine", "Bearer machine", "")
	if _, err := NewRequest(context.Background(), "gs://bands/artists.csv", Options{}); err != nil || asked != 1 {
		t.Errorf("asked %d times for a token that lasts, %v", asked, err)
	}

	use(map[string]string{"type": "authorized_user", "client_id": "id", "client_secret": "s", "refresh_token": "again", "token_uri": service.URL + "/token"})
	check("person", "Bearer person", "")
	use(map[string]string{"type": "authorized_user", "client_id": "id", "client_secret": "s", "refresh_token": "old", "token_uri": service.URL + "/token"})
	check("old token", "", "400 Bad Request (invalid_grant)")

	encoded, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	account := map[string]string{
		"type": "service_account", "client_email": "loader@bands.example", "private_key_id": "1", "token_uri": service.URL + "/token",
		"private_key": string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: encoded})),
	}
	use(account)
	check("service account", "Bearer service", "")
	account["private_key"] = "secret"
	use(account)
	check("broken key", "", "private key")
	use(map[string]string{"type": "external_account"})
	check("other kind", "", "external_account")
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", filepath.Join(t.TempDir(), "missing.json"))
	check("missing file", "", "GOOGLE_APPLICATION_CREDENTIALS")
}
