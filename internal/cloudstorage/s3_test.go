package cloudstorage

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// withoutCredentials clears what the environment says about cloud storage.
func withoutCredentials(t *testing.T) {
	t.Helper()
	for _, name := range []string{
		"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN", "AWS_REGION", "AWS_DEFAULT_REGION", "AWS_PROFILE",
		"AWS_ENDPOINT_URL", "AWS_ENDPOINT_URL_S3", "AWS_CONTAINER_CREDENTIALS_RELATIVE_URI", "AWS_CONTAINER_CREDENTIALS_FULL_URI",
		"AWS_CONTAINER_AUTHORIZATION_TOKEN", "AWS_CONTAINER_AUTHORIZATION_TOKEN_FILE",
	} {
		t.Setenv(name, "")
	}
	for _, name := range []string{
		"GOOGLE_APPLICATION_CREDENTIALS", "STORAGE_EMULATOR_HOST",
		"AZURE_CLIENT_ID", "AZURE_TENANT_ID", "AZURE_CLIENT_SECRET", "AZURE_FEDERATED_TOKEN_FILE", "AZURE_AUTHORITY_HOST", "IDENTITY_HEADER",
	} {
		t.Setenv(name, "")
	}
	missing := filepath.Join(t.TempDir(), "missing")
	t.Setenv("CLOUDSDK_CONFIG", missing)
	t.Setenv("GCE_METADATA_HOST", "none")
	t.Setenv("IDENTITY_ENDPOINT", "http://127.0.0.1:1")
	t.Setenv("PATH", missing) // without the az tool
	t.Setenv("AWS_CONFIG_FILE", missing)
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", missing)
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")
	forgetCredentials()
	t.Cleanup(forgetCredentials)
}

// forgetCredentials makes the next request ask for credentials again.
func forgetCredentials() {
	awsRole.forget()
	googleTokens.forget()
	googleWriteTokens.forget()
	azureTokens.forget()
}

// The signature is the one of the example "GET Object" in the documentation
// of Amazon S3.
func TestSignedRequest(t *testing.T) {
	request, err := http.NewRequest(http.MethodGet, "https://examplebucket.s3.amazonaws.com/test.txt", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Range", "bytes=0-9")
	signS3(request, awsCredentials{key: "AKIAIOSFODNN7EXAMPLE", secret: "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY"},
		"us-east-1", time.Date(2013, 5, 24, 0, 0, 0, 0, time.UTC), emptyHash)
	want := "AWS4-HMAC-SHA256 Credential=AKIAIOSFODNN7EXAMPLE/20130524/us-east-1/s3/aws4_request," +
		"SignedHeaders=host;range;x-amz-content-sha256;x-amz-date," +
		"Signature=f0e8bdb87c964420e857bd35b5d6ed310bd44f0170aba48dd91039c6036bdb41"
	if got := request.Header.Get("Authorization"); got != want {
		t.Errorf("authorization\n %s, want\n %s", got, want)
	}
}

func TestAddressOfAnObjectInS3(t *testing.T) {
	for _, test := range []struct {
		uri, region, endpoint, want string
	}{
		{"s3://bands/artists.csv", "", "", "https://bands.s3.us-east-1.amazonaws.com/artists.csv"},
		{"s3://bands/2026/artists of rock.csv", "eu-south-1", "", "https://bands.s3.eu-south-1.amazonaws.com/2026/artists%20of%20rock.csv"},
		{"s3://bands/a%2Bb=c.csv", "", "", "https://bands.s3.us-east-1.amazonaws.com/a%2Bb%3Dc.csv"},
		{"s3://my.bands/artists.csv", "eu-south-1", "", "https://s3.eu-south-1.amazonaws.com/my.bands/artists.csv"},
		{"s3://bands/artists.csv", "cn-north-1", "", "https://bands.s3.cn-north-1.amazonaws.com.cn/artists.csv"},
		{"s3://bands/artists.csv", "", "http://localhost:9000", "http://localhost:9000/bands/artists.csv"},
		{"s3://bands/artists.csv", "", "http://localhost:9000/store/", "http://localhost:9000/store/bands/artists.csv"},
	} {
		withoutCredentials(t)
		t.Setenv("AWS_REGION", test.region)
		t.Setenv("AWS_ENDPOINT_URL_S3", test.endpoint)
		request, err := NewRequest(context.Background(), test.uri, Options{})
		if err != nil {
			t.Errorf("%s: %v", test.uri, err)
			continue
		}
		if got := request.URL.String(); got != test.want {
			t.Errorf("%s: %s, want %s", test.uri, got, test.want)
		}
		if request.Header.Get("Authorization") != "" {
			t.Errorf("%s: signed without credentials", test.uri)
		}
	}
}

func TestWrongAddresses(t *testing.T) {
	withoutCredentials(t)
	for uri, want := range map[string]string{
		"s3://":               "no bucket",
		"s3://bands":          "no object",
		"s3://bands/":         "no object",
		"s3:///artists.csv":   "no bucket",
		"s3://a@b/c.csv":      "no user",
		"s3://bands:80/c.csv": "no port",
		"s3://bands/c.csv?x":  "no query",
		"http://bands/c.csv":  "unknown protocol",
	} {
		if _, err := NewRequest(context.Background(), uri, Options{}); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", uri, err, want)
		}
	}
}

// keyUsed returns the access key that signs a request, and its token.
func keyUsed(t *testing.T) (key, region, token string) {
	t.Helper()
	request, err := NewRequest(context.Background(), "s3://bands/artists.csv", Options{})
	if err != nil {
		t.Fatal(err)
	}
	_, credential, _ := strings.Cut(request.Header.Get("Authorization"), "Credential=")
	parts := strings.Split(credential, "/")
	if len(parts) < 4 {
		return "", "", ""
	}
	return parts[0], parts[2], request.Header.Get("X-Amz-Security-Token")
}

func TestWhereCredentialsComeFrom(t *testing.T) {
	withoutCredentials(t)
	folder := t.TempDir()
	write := func(name, text string) string {
		path := filepath.Join(folder, name)
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	check := func(what, wantKey, wantRegion, wantToken string) {
		t.Helper()
		forgetCredentials()
		if key, region, token := keyUsed(t); key != wantKey || region != wantRegion || token != wantToken {
			t.Errorf("%s: key %q, region %q, token %q, want %q, %q, %q", what, key, region, token, wantKey, wantRegion, wantToken)
		}
	}

	check("nothing", "", "", "")

	asked := 0
	metadata := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked++
		if r.URL.Path != "/role" || r.Header.Get("Authorization") != "let me in" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{"AccessKeyId": "CONTAINER", "SecretAccessKey": "s", "Token": "t", "Expiration": "2100-01-01T00:00:00Z"}`))
	}))
	defer metadata.Close()
	t.Setenv("AWS_CONTAINER_CREDENTIALS_FULL_URI", metadata.URL+"/role")
	t.Setenv("AWS_CONTAINER_AUTHORIZATION_TOKEN", "let me in")
	check("container", "CONTAINER", "us-east-1", "t")
	if keyUsed(t); asked != 1 {
		t.Errorf("asked the container %d times for credentials that last", asked)
	}

	t.Setenv("AWS_CONFIG_FILE", write("config", "[default]\nregion = eu-west-1\n\n[profile music]\nregion=eu-west-2\naws_access_key_id=CONFIG\naws_secret_access_key=s\n"))
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", write("credentials", "# mine\n[default]\naws_access_key_id=FILE\naws_secret_access_key=s\n[other]\naws_access_key_id=OTHER\naws_secret_access_key=s\naws_session_token=o\n"))
	check("credentials file", "FILE", "eu-west-1", "")
	t.Setenv("AWS_PROFILE", "music")
	check("profile of the configuration", "CONFIG", "eu-west-2", "")
	t.Setenv("AWS_PROFILE", "other")
	check("profile of the credentials", "OTHER", "us-east-1", "o")

	t.Setenv("AWS_ACCESS_KEY_ID", "ENVIRONMENT")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "s")
	t.Setenv("AWS_DEFAULT_REGION", "ap-south-1")
	check("environment", "ENVIRONMENT", "ap-south-1", "")
}

func TestReadFromS3(t *testing.T) {
	withoutCredentials(t)
	t.Setenv("AWS_ACCESS_KEY_ID", "KEY")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "s")
	storage := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.Header.Get("Authorization"), "/eu-west-1/s3/") {
			w.Header().Set("X-Amz-Bucket-Region", "eu-west-1")
			w.WriteHeader(http.StatusMovedPermanently)
			_, _ = w.Write([]byte("<?xml version=\"1.0\"?><Error><Code>PermanentRedirect</Code></Error>"))
			return
		}
		if r.URL.Path != "/bands/artists.csv" {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte("<?xml version=\"1.0\"?><Error><Code>NoSuchKey</Code><Message>...</Message></Error>"))
			return
		}
		_, _ = w.Write([]byte("1,ABBA"))
	}))
	defer storage.Close()
	t.Setenv("AWS_ENDPOINT_URL", storage.URL)

	read := func(uri string, options Options) (string, error) {
		response, err := Get(context.Background(), uri, options)
		if err != nil {
			return "", err
		}
		defer response.Body.Close()
		text, err := io.ReadAll(response.Body)
		return string(text), err
	}
	if _, err := read("s3://bands/artists.csv", Options{}); err == nil || err.Error() != "the storage answers 301 Moved Permanently (PermanentRedirect)" {
		t.Errorf("other region: %v", err)
	}
	if text, err := read("s3://bands/artists.csv", Options{OtherRegions: true}); text != "1,ABBA" || err != nil {
		t.Errorf("other region allowed: %q, %v", text, err)
	}
	t.Setenv("AWS_REGION", "eu-west-1")
	if text, err := read("s3://bands/artists.csv", Options{}); text != "1,ABBA" || err != nil {
		t.Errorf("same region: %q, %v", text, err)
	}
	if _, err := read("s3://bands/nobody.csv", Options{}); err == nil || err.Error() != "the storage answers 404 Not Found (NoSuchKey)" {
		t.Errorf("missing object: %v", err)
	}
}
