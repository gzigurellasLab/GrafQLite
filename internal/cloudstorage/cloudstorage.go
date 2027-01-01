// Package cloudstorage reads objects of cloud storage.
package cloudstorage

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
)

// IsURI tells whether a URI names an object of cloud storage.
func IsURI(uri string) bool {
	scheme, _, _ := strings.Cut(uri, "://")
	return slices.Contains([]string{"s3", "gs"}, strings.ToLower(scheme))
}

// object is what a URI such as s3://bucket/folder/name names.
type object struct{ scheme, bucket, key string }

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
		return object{}, errors.New("no bucket")
	case parsed.Port() != "":
		return object{}, errors.New("no port is allowed")
	case parsed.RawQuery != "" || parsed.ForceQuery:
		return object{}, errors.New("no query is allowed, write ? as %3F")
	case parsed.Path == "" || parsed.Path == "/":
		return object{}, errors.New("no object")
	}
	return object{parsed.Scheme, parsed.Hostname(), strings.TrimPrefix(parsed.Path, "/")}, nil
}

// Address returns the web address of an object, without asking for it.
func Address(uri string) (*url.URL, error) {
	named, err := parse(uri)
	if err != nil {
		return nil, err
	}
	if named.scheme == "gs" {
		return googleAddress(named)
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
}

// Get asks for an object. The caller closes the body of the response.
func Get(ctx context.Context, uri string, options Options) (*http.Response, error) {
	request, err := NewRequest(ctx, uri)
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
		named, _ := parse(uri)
		if request, err = newS3Request(ctx, named, region); err != nil {
			return nil, err
		}
		if response, err = client.Do(request); err != nil {
			return nil, err
		}
	}
	if response.StatusCode == http.StatusOK {
		return response, nil
	}
	defer response.Body.Close()
	message := "the storage answers " + response.Status
	var reason struct{ Code string }
	if xml.NewDecoder(io.LimitReader(response.Body, 1<<16)).Decode(&reason) == nil && reason.Code != "" {
		message += " (" + reason.Code + ")"
	}
	return nil, errors.New(message)
}

// NewRequest returns the request that reads an object, with the credentials
// that the server has for it. Without any it asks for a public object.
func NewRequest(ctx context.Context, uri string) (*http.Request, error) {
	named, err := parse(uri)
	if err != nil {
		return nil, err
	}
	if named.scheme == "gs" {
		return newGoogleRequest(ctx, named)
	}
	return newS3Request(ctx, named, "")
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
