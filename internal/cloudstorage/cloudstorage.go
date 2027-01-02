// Package cloudstorage reads and writes objects of cloud storage.
package cloudstorage

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"slices"
	"strings"
)

// IsURI tells whether a URI names an object of cloud storage.
func IsURI(uri string) bool {
	scheme, _, _ := strings.Cut(uri, "://")
	return slices.Contains([]string{"s3", "gs", "azb"}, strings.ToLower(scheme))
}

// object is what a URI such as s3://bucket/folder/name names. At Azure, the
// bucket is an account, and the key begins with the name of a container.
type object struct {
	scheme, bucket, key string
	// The rest is about the request, which reads the object if it is empty.
	method, query string
	headers       []string // names and values
	body          *io.SectionReader
}

// Check says what is wrong with a URI, if anything is.
func Check(uri string) error {
	_, err := parse(uri)
	return err
}

func parse(uri string) (object, error) {
	parsed, err := url.Parse(uri)
	switch {
	case err != nil:
		return object{}, errors.Unwrap(err)
	case !IsURI(uri):
		return object{}, fmt.Errorf("unknown protocol: %s", parsed.Scheme)
	case parsed.User != nil:
		return object{}, errors.New("no user is allowed")
	case parsed.Hostname() == "":
		if strings.EqualFold(parsed.Scheme, "azb") {
			return object{}, errors.New("no account")
		}
		return object{}, errors.New("no bucket")
	case parsed.Port() != "":
		return object{}, errors.New("no port is allowed")
	case parsed.RawQuery != "" || parsed.ForceQuery:
		return object{}, errors.New("no query is allowed, write ? as %3F")
	case strings.EqualFold(parsed.Scheme, "azb"):
		if container, blob, _ := strings.Cut(strings.TrimPrefix(parsed.Path, "/"), "/"); container == "" {
			return object{}, errors.New("no container")
		} else if blob == "" {
			return object{}, errors.New("no object")
		}
	case parsed.Path == "" || parsed.Path == "/":
		return object{}, errors.New("no object")
	}
	return object{scheme: parsed.Scheme, bucket: parsed.Hostname(), key: strings.TrimPrefix(parsed.Path, "/")}, nil
}

// Address returns the web address of an object, without asking for it.
func Address(uri string, options Options) (*url.URL, error) {
	named, err := parse(uri)
	if err != nil {
		return nil, err
	}
	switch named.scheme {
	case "gs":
		return googleAddress(named)
	case "azb":
		return azureAddress(named, options)
	}
	profile := loadAWSProfile()
	return s3Address(named, profile, profile.region())
}

// Options say how to read an object.
type Options struct {
	Client *http.Client // nil for the default one
	// OtherRegions also reads buckets of Amazon S3 in another region than the
	// configured one.
	OtherRegions bool
	// AzureSuffix ends the host names of accounts at Azure. It is empty for the
	// public cloud, as is AzureAuthority, the address that gives tokens.
	AzureSuffix, AzureAuthority string
	// Region, Key, and Secret are for Amazon S3. They win over the
	// configuration of the server if they are not empty.
	Region, Key, Secret string
}

// Get asks for an object. The caller closes the body of the response.
func Get(ctx context.Context, uri string, options Options) (*http.Response, error) {
	named, err := parse(uri)
	if err != nil {
		return nil, err
	}
	return get(ctx, named, options)
}

func get(ctx context.Context, named object, options Options) (*http.Response, error) {
	request, err := newRequest(ctx, named, options)
	if err != nil {
		return nil, err
	}
	client := options.Client
	if client == nil {
		client = http.DefaultClient
	}
	response, err := client.Do(request)
	if err != nil {
		return nil, err
	}
	if region := response.Header.Get("X-Amz-Bucket-Region"); options.OtherRegions && region != "" && movedRegion(response) {
		_ = response.Body.Close()
		if request, err = newS3Request(ctx, named, region, options); err != nil {
			return nil, err
		}
		if response, err = client.Do(request); err != nil {
			return nil, err
		}
	}
	switch response.StatusCode {
	case http.StatusOK, http.StatusCreated, http.StatusNoContent, http.StatusPartialContent:
		return response, nil
	}
	defer response.Body.Close()
	message := "the storage answers " + response.Status
	var reason struct{ Code string }
	if xml.NewDecoder(io.LimitReader(response.Body, 1<<16)).Decode(&reason) == nil && reason.Code != "" {
		message += " (" + reason.Code + ")"
	}
	return nil, &refusal{response.StatusCode, message}
}

// refusal is an answer of the storage other than success.
type refusal struct {
	status  int
	message string
}

func (r *refusal) Error() string { return r.message }

// Is makes the refusal to replace an object an fs.ErrExist.
func (r *refusal) Is(target error) bool {
	return target == fs.ErrExist && r.status == http.StatusPreconditionFailed
}

// NewRequest returns the request that reads an object, with the credentials
// that the server has for it. Without any it asks for a public object.
func NewRequest(ctx context.Context, uri string, options Options) (*http.Request, error) {
	named, err := parse(uri)
	if err != nil {
		return nil, err
	}
	return newRequest(ctx, named, options)
}

func newRequest(ctx context.Context, named object, options Options) (*http.Request, error) {
	switch named.scheme {
	case "gs":
		return newGoogleRequest(ctx, named)
	case "azb":
		return newAzureRequest(ctx, named, options)
	}
	return newS3Request(ctx, named, options.Region, options)
}

// addressAt returns the address of what an endpoint has under a path.
func addressAt(endpoint, path string) (*url.URL, error) {
	base, err := url.Parse(endpoint)
	if err != nil || base.Host == "" || base.Scheme != "http" && base.Scheme != "https" {
		return nil, fmt.Errorf("the endpoint of the storage is not a web address: %q", endpoint)
	}
	return base.Parse(strings.TrimSuffix(base.EscapedPath(), "/") + "/" + escapePath(path))
}

// escapePath writes the name of an object in a web address. Cloud storage
// signs the address, so each byte must be written as it expects.
func escapePath(path string) string {
	const plain = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-._~/"
	var escaped strings.Builder
	for i := range len(path) {
		if strings.IndexByte(plain, path[i]) >= 0 {
			escaped.WriteByte(path[i])
		} else {
			fmt.Fprintf(&escaped, "%%%02X", path[i])
		}
	}
	return escaped.String()
}
