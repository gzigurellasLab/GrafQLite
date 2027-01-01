package cloudstorage

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

type awsCredentials struct {
	key, secret, token string
	expires            time.Time // zero if they last
}

// awsProfile has the settings of a profile in the files of the AWS tools.
type awsProfile map[string]string

func loadAWSProfile() awsProfile {
	name := cmp.Or(os.Getenv("AWS_PROFILE"), "default")
	profile := awsProfile{}
	home, _ := os.UserHomeDir()
	// The file of credentials wins over the configuration.
	section := "profile " + name
	if name == "default" {
		section = name
	}
	profile.read(cmp.Or(os.Getenv("AWS_CONFIG_FILE"), filepath.Join(home, ".aws", "config")), section)
	profile.read(cmp.Or(os.Getenv("AWS_SHARED_CREDENTIALS_FILE"), filepath.Join(home, ".aws", "credentials")), name)
	return profile
}

// read adds the settings of a section of a file. A missing file has none.
func (p awsProfile) read(path, section string) {
	file, err := os.Open(path)
	if err != nil {
		return
	}
	defer file.Close()
	inside := false
	for lines := bufio.NewScanner(file); lines.Scan(); {
		line := strings.TrimSpace(lines.Text())
		if line == "" || line[0] == '#' || line[0] == ';' {
			continue
		}
		if line[0] == '[' {
			inside = strings.Join(strings.Fields(strings.Trim(line, "[]")), " ") == section
			continue
		}
		if name, value, found := strings.Cut(line, "="); found && inside {
			p[strings.TrimSpace(name)] = strings.TrimSpace(value)
		}
	}
}

func (p awsProfile) region() string {
	return cmp.Or(os.Getenv("AWS_REGION"), os.Getenv("AWS_DEFAULT_REGION"), p["region"], "us-east-1")
}

func (p awsProfile) endpoint() string {
	return cmp.Or(os.Getenv("AWS_ENDPOINT_URL_S3"), os.Getenv("AWS_ENDPOINT_URL"), p["endpoint_url"])
}

// lentCredentials are the last ones that a service gave for some time.
var lentCredentials struct {
	sync.Mutex
	awsCredentials
	unknown time.Time // no service has any, until then
}

func forgetCredentials() {
	lentCredentials.Lock()
	defer lentCredentials.Unlock()
	lentCredentials.awsCredentials, lentCredentials.unknown = awsCredentials{}, time.Time{}
}

// findAWSCredentials looks for credentials in the environment, in the files of
// the AWS tools, and at the container or the machine at Amazon that runs the
// server. Without any it returns none.
func findAWSCredentials(ctx context.Context, profile awsProfile) (awsCredentials, error) {
	if key, secret := os.Getenv("AWS_ACCESS_KEY_ID"), os.Getenv("AWS_SECRET_ACCESS_KEY"); key != "" && secret != "" {
		return awsCredentials{key: key, secret: secret, token: os.Getenv("AWS_SESSION_TOKEN")}, nil
	}
	if key, secret := profile["aws_access_key_id"], profile["aws_secret_access_key"]; key != "" && secret != "" {
		return awsCredentials{key: key, secret: secret, token: profile["aws_session_token"]}, nil
	}
	lentCredentials.Lock()
	defer lentCredentials.Unlock()
	now := time.Now()
	if now.Before(lentCredentials.expires.Add(-time.Minute)) || now.Before(lentCredentials.unknown) {
		return lentCredentials.awsCredentials, nil
	}
	found, err := lendAWSCredentials(ctx)
	if err != nil {
		return awsCredentials{}, err
	}
	lentCredentials.awsCredentials = found
	if found.key == "" {
		lentCredentials.unknown = now.Add(time.Minute)
	}
	return found, nil
}

func lendAWSCredentials(ctx context.Context) (awsCredentials, error) {
	const containers, machine = "http://169.254.170.2", "http://169.254.169.254"
	address := os.Getenv("AWS_CONTAINER_CREDENTIALS_FULL_URI")
	if path := os.Getenv("AWS_CONTAINER_CREDENTIALS_RELATIVE_URI"); path != "" {
		address = containers + path
	}
	if address != "" {
		token := os.Getenv("AWS_CONTAINER_AUTHORIZATION_TOKEN")
		if path := os.Getenv("AWS_CONTAINER_AUTHORIZATION_TOKEN_FILE"); path != "" {
			text, err := os.ReadFile(path)
			if err != nil {
				return awsCredentials{}, errors.New("the file with the token of the container cannot be read")
			}
			token = strings.TrimSpace(string(text))
		}
		answer, err := askMetadata(ctx, http.MethodGet, address, "Authorization", token)
		if err != nil {
			return awsCredentials{}, err
		}
		return decodeAWSCredentials(answer)
	}

	if strings.EqualFold(os.Getenv("AWS_EC2_METADATA_DISABLED"), "true") {
		return awsCredentials{}, nil
	}
	token, err := askMetadata(ctx, http.MethodPut, machine+"/latest/api/token", "X-aws-ec2-metadata-token-ttl-seconds", "300")
	if err != nil {
		return awsCredentials{}, ctx.Err() // not a machine at Amazon
	}
	const roles = machine + "/latest/meta-data/iam/security-credentials/"
	role, err := askMetadata(ctx, http.MethodGet, roles, "X-aws-ec2-metadata-token", string(token))
	if err != nil {
		return awsCredentials{}, ctx.Err() // a machine without a role
	}
	name, _, _ := strings.Cut(strings.TrimSpace(string(role)), "\n")
	answer, err := askMetadata(ctx, http.MethodGet, roles+name, "X-aws-ec2-metadata-token", string(token))
	if err != nil {
		return awsCredentials{}, err
	}
	return decodeAWSCredentials(answer)
}

func decodeAWSCredentials(answer []byte) (awsCredentials, error) {
	var given struct {
		AccessKeyID     string `json:"AccessKeyId"`
		SecretAccessKey string
		Token           string
		Expiration      time.Time
	}
	if err := json.Unmarshal(answer, &given); err != nil || given.AccessKeyID == "" || given.SecretAccessKey == "" {
		return awsCredentials{}, errors.New("the service that lends credentials gave an unexpected answer")
	}
	return awsCredentials{given.AccessKeyID, given.SecretAccessKey, given.Token, given.Expiration}, nil
}

// metadataClient asks services of the machine itself, never through a proxy.
var metadataClient = &http.Client{Timeout: 2 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}

func askMetadata(ctx context.Context, method, address, header, value string) ([]byte, error) {
	request, err := http.NewRequestWithContext(ctx, method, address, nil)
	if err != nil {
		return nil, errors.New("the address of the service that lends credentials is wrong")
	}
	if value != "" {
		request.Header.Set(header, value)
	}
	response, err := metadataClient.Do(request)
	if err != nil {
		return nil, errors.New("the service that lends credentials does not answer")
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("the service that lends credentials answers %s", response.Status)
	}
	return io.ReadAll(io.LimitReader(response.Body, 1<<16))
}
