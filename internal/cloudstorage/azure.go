package cloudstorage

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"time"
)

const azureStorage = "https://storage.azure.com/"

func newAzureRequest(ctx context.Context, named object, options Options) (*http.Request, error) {
	address, err := azureAddress(named, options)
	if err != nil {
		return nil, err
	}
	token, err := azureTokens.get(func() (string, time.Time, error) { return lendAzureToken(ctx, options.AzureAuthority) })
	if err != nil {
		return nil, fmt.Errorf("credentials of Azure: %w", err)
	}
	address.RawQuery = named.query
	request, err := named.bearerRequest(ctx, address, token)
	if err != nil {
		return nil, err
	}
	request.Header.Set("X-Ms-Version", "2021-12-02")
	return request, nil
}

func azureAddress(named object, options Options) (*url.URL, error) {
	return addressAt("https://"+named.bucket+"."+cmp.Or(options.AzureSuffix, "blob.core.windows.net"), named.key)
}

var azureTokens lent[string]

// lendAzureToken asks for a token as the application or the workload that the
// environment names, as the machine at Azure that runs the server, or as the
// person who logged in with the az tool. Without any it returns none.
func lendAzureToken(ctx context.Context, authority string) (string, time.Time, error) {
	client, tenant := os.Getenv("AZURE_CLIENT_ID"), os.Getenv("AZURE_TENANT_ID")
	if client != "" && tenant != "" {
		form := url.Values{"grant_type": {"client_credentials"}, "client_id": {client}, "scope": {azureStorage + ".default"}}
		if secret := os.Getenv("AZURE_CLIENT_SECRET"); secret != "" {
			form.Set("client_secret", secret)
		} else if path := os.Getenv("AZURE_FEDERATED_TOKEN_FILE"); path != "" {
			proof, err := os.ReadFile(path)
			if err != nil {
				return "", time.Time{}, errors.New("the file that AZURE_FEDERATED_TOKEN_FILE names cannot be read")
			}
			form.Set("client_assertion_type", "urn:ietf:params:oauth:client-assertion-type:jwt-bearer")
			form.Set("client_assertion", strings.TrimSpace(string(proof)))
		}
		if form.Has("client_secret") || form.Has("client_assertion") {
			authority = cmp.Or(authority, os.Getenv("AZURE_AUTHORITY_HOST"), "https://login.microsoftonline.com")
			return askForToken(ctx, strings.TrimSuffix(authority, "/")+"/"+url.PathEscape(tenant)+"/oauth2/v2.0/token", form)
		}
	}

	query := url.Values{"resource": {azureStorage}}
	if client != "" {
		query.Set("client_id", client)
	}
	address, header, value := "http://169.254.169.254/metadata/identity/oauth2/token", "Metadata", "true"
	query.Set("api-version", "2018-02-01")
	if endpoint := os.Getenv("IDENTITY_ENDPOINT"); endpoint != "" {
		address, header, value = endpoint, "X-IDENTITY-HEADER", os.Getenv("IDENTITY_HEADER")
		query.Set("api-version", "2019-08-01")
	}
	if answer, err := askMetadata(ctx, http.MethodGet, address+"?"+query.Encode(), header, value); err == nil {
		return decodeToken(answer)
	}
	return tokenOfAzureTool(ctx)
}

// tokenOfAzureTool asks the az tool, if it is installed and someone logged in.
func tokenOfAzureTool(ctx context.Context) (string, time.Time, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	answer, err := exec.CommandContext(ctx, "az", "account", "get-access-token", "--output", "json", "--resource", azureStorage).Output()
	if err != nil {
		return "", time.Time{}, ctx.Err()
	}
	var given struct {
		AccessToken string `json:"accessToken"`
		ExpiresOn   int64  `json:"expires_on"`
	}
	if json.Unmarshal(answer, &given) != nil || given.AccessToken == "" {
		return "", time.Time{}, errors.New("the az tool gave an unexpected answer")
	}
	return given.AccessToken, time.Unix(given.ExpiresOn, 0), nil
}
