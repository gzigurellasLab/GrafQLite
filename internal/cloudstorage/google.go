package cloudstorage

import (
	"cmp"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func newGoogleRequest(ctx context.Context, named object) (*http.Request, error) {
	address, err := googleAddress(named)
	if err != nil {
		return nil, err
	}
	tokens, scope := &googleTokens, "https://www.googleapis.com/auth/devstorage.read_only"
	if named.method != "" {
		tokens, scope = &googleWriteTokens, "https://www.googleapis.com/auth/devstorage.read_write"
	}
	token, err := tokens.get(func() (string, time.Time, error) { return lendGoogleToken(ctx, scope) })
	if err != nil {
		return nil, fmt.Errorf("credentials of Google Cloud Storage: %w", err)
	}
	address.RawQuery = named.query
	return named.bearerRequest(ctx, address, token)
}

// bearerRequest returns a request with a token, if there is one.
func (o object) bearerRequest(ctx context.Context, address *url.URL, token string) (*http.Request, error) {
	request, err := o.request(ctx, address.String())
	if err == nil && token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	return request, err
}

func googleAddress(named object) (*url.URL, error) {
	endpoint := cmp.Or(os.Getenv("STORAGE_EMULATOR_HOST"), "https://storage.googleapis.com")
	if !strings.Contains(endpoint, "://") {
		endpoint = "http://" + endpoint
	}
	return addressAt(endpoint, named.bucket+"/"+named.key)
}

// A token for reading does not allow more.
var googleTokens, googleWriteTokens lent[string]

// lendGoogleToken asks for a token with the credentials of the file that the
// environment names, of the gcloud tool, or of the machine at Google that runs
// the server. Without any it returns none.
func lendGoogleToken(ctx context.Context, scope string) (string, time.Time, error) {
	const variable = "GOOGLE_APPLICATION_CREDENTIALS"
	path := os.Getenv(variable)
	named := path != ""
	if !named {
		folder := os.Getenv("CLOUDSDK_CONFIG")
		if folder == "" {
			home, _ := os.UserHomeDir()
			folder = filepath.Join(home, ".config", "gcloud")
		}
		path = filepath.Join(folder, "application_default_credentials.json")
	}
	text, err := os.ReadFile(path)
	switch {
	case err == nil:
		return tokenOfGoogleFile(ctx, text, scope)
	case named:
		return "", time.Time{}, errors.New("the file that " + variable + " names cannot be read")
	}

	host := os.Getenv("GCE_METADATA_HOST")
	if strings.EqualFold(host, "none") {
		return "", time.Time{}, nil
	}
	answer, err := askMetadata(ctx, http.MethodGet, "http://"+cmp.Or(host, "169.254.169.254")+
		"/computeMetadata/v1/instance/service-accounts/default/token", "Metadata-Flavor", "Google")
	if err != nil {
		return "", time.Time{}, ctx.Err() // not a machine at Google, or one without an account
	}
	return decodeToken(answer)
}

func tokenOfGoogleFile(ctx context.Context, text []byte, scope string) (string, time.Time, error) {
	var file struct {
		Type         string `json:"type"`
		ClientEmail  string `json:"client_email"`
		PrivateKey   string `json:"private_key"`
		PrivateKeyID string `json:"private_key_id"`
		TokenURI     string `json:"token_uri"`
		ClientID     string `json:"client_id"`
		ClientSecret string `json:"client_secret"`
		RefreshToken string `json:"refresh_token"`
	}
	if json.Unmarshal(text, &file) != nil {
		return "", time.Time{}, errors.New("the file with the credentials is not valid")
	}
	address := cmp.Or(file.TokenURI, "https://oauth2.googleapis.com/token")
	switch file.Type {
	case "authorized_user":
		return askForToken(ctx, address, url.Values{
			"grant_type": {"refresh_token"}, "refresh_token": {file.RefreshToken},
			"client_id": {file.ClientID}, "client_secret": {file.ClientSecret},
		})
	case "service_account":
		now := time.Now().Unix()
		assertion, err := signToken(file.PrivateKey, file.PrivateKeyID, map[string]any{
			"iss": file.ClientEmail, "aud": address, "iat": now, "exp": now + 3600,
			"scope": scope,
		})
		if err != nil {
			return "", time.Time{}, err
		}
		return askForToken(ctx, address, url.Values{
			"grant_type": {"urn:ietf:params:oauth:grant-type:jwt-bearer"}, "assertion": {assertion},
		})
	}
	return "", time.Time{}, fmt.Errorf("credentials of the type %q are not supported", file.Type)
}

// signToken returns a JSON web token, signed with the key of a PEM text.
func signToken(key, name string, claims map[string]any) (string, error) {
	wrong := errors.New("the private key of the credentials is not valid")
	block, _ := pem.Decode([]byte(key))
	if block == nil {
		return "", wrong
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	private, ok := parsed.(*rsa.PrivateKey)
	if err != nil || !ok {
		return "", wrong
	}
	header, err := json.Marshal(map[string]string{"alg": "RS256", "typ": "JWT", "kid": name})
	if err != nil {
		return "", err
	}
	body, err := json.Marshal(claims)
	if err != nil {
		return "", err
	}
	text := base64.RawURLEncoding.EncodeToString(header) + "." + base64.RawURLEncoding.EncodeToString(body)
	digest := sha256.Sum256([]byte(text))
	signature, err := rsa.SignPKCS1v15(rand.Reader, private, crypto.SHA256, digest[:])
	if err != nil {
		return "", wrong
	}
	return text + "." + base64.RawURLEncoding.EncodeToString(signature), nil
}

var tokenClient = &http.Client{Timeout: 30 * time.Second}

// askForToken asks a service of OAuth 2.0 for a token.
func askForToken(ctx context.Context, address string, form url.Values) (string, time.Time, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, address, strings.NewReader(form.Encode()))
	if err != nil {
		return "", time.Time{}, errors.New("the address of the service that gives tokens is wrong")
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response, err := tokenClient.Do(request)
	if err != nil {
		return "", time.Time{}, errors.New("the service that gives tokens does not answer")
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(io.LimitReader(response.Body, 1<<16))
	if err != nil {
		return "", time.Time{}, err
	}
	if response.StatusCode != http.StatusOK {
		message := "the service that gives tokens answers " + response.Status
		var reason struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(answer, &reason) == nil && reason.Error != "" {
			message += " (" + reason.Error + ")"
		}
		return "", time.Time{}, errors.New(message)
	}
	return decodeToken(answer)
}

func decodeToken(answer []byte) (string, time.Time, error) {
	var given struct {
		AccessToken string      `json:"access_token"`
		ExpiresIn   json.Number `json:"expires_in"`
	}
	if json.Unmarshal(answer, &given) != nil || given.AccessToken == "" {
		return "", time.Time{}, errors.New("the service that gives tokens gave an unexpected answer")
	}
	seconds, _ := given.ExpiresIn.Int64()
	return given.AccessToken, time.Now().Add(time.Duration(seconds) * time.Second), nil
}
