package cloudstorage

import (
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

// movedRegion tells whether Amazon S3 refuses a request because the bucket is
// in another region.
func movedRegion(response *http.Response) bool {
	return response.StatusCode == http.StatusMovedPermanently || response.StatusCode == http.StatusBadRequest
}

// newS3Request returns the request that reads an object in a region, or in the
// configured one if it is empty.
func newS3Request(ctx context.Context, named object, region string) (*http.Request, error) {
	profile := loadAWSProfile()
	region = cmp.Or(region, profile.region())
	address, err := s3Address(named, profile, region)
	if err != nil {
		return nil, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, address.String(), nil)
	if err != nil {
		return nil, err
	}
	credentials, err := findAWSCredentials(ctx, profile)
	if err != nil {
		return nil, fmt.Errorf("credentials of Amazon S3: %w", err)
	}
	if credentials.key != "" {
		signS3(request, credentials, region, time.Now())
	}
	return request, nil
}

// s3Address returns the address of an object at Amazon, or at the endpoint
// that the environment names instead, such as a server of MinIO.
func s3Address(named object, profile awsProfile, region string) (*url.URL, error) {
	if endpoint := profile.endpoint(); endpoint != "" {
		base, err := url.Parse(endpoint)
		if err != nil || base.Host == "" || base.Scheme != "http" && base.Scheme != "https" {
			return nil, fmt.Errorf("the endpoint of Amazon S3 is not a web address: %q", endpoint)
		}
		return base.Parse(strings.TrimSuffix(base.EscapedPath(), "/") + "/" + escapePath(named.bucket+"/"+named.key))
	}
	host := "s3." + region + ".amazonaws.com"
	if strings.HasPrefix(region, "cn-") {
		host += ".cn"
	}
	path := named.key
	if strings.Contains(named.bucket, ".") {
		// The certificate of Amazon does not cover such a name as a host.
		path = named.bucket + "/" + path
	} else {
		host = named.bucket + "." + host
	}
	return url.Parse("https://" + host + "/" + escapePath(path))
}

// signS3 signs a request without a body, with version 4 of the signatures of
// Amazon.
func signS3(request *http.Request, credentials awsCredentials, region string, now time.Time) {
	const emptyBody = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
	moment := now.UTC().Format("20060102T150405Z")
	request.Header.Set("X-Amz-Content-Sha256", emptyBody)
	request.Header.Set("X-Amz-Date", moment)
	if credentials.token != "" {
		request.Header.Set("X-Amz-Security-Token", credentials.token)
	}

	headers := []string{"host:" + request.URL.Host}
	names := []string{"host"}
	for name, values := range request.Header {
		names = append(names, strings.ToLower(name))
		headers = append(headers, strings.ToLower(name)+":"+strings.TrimSpace(strings.Join(values, ",")))
	}
	slices.Sort(names)
	slices.SortFunc(headers, func(a, b string) int {
		nameOfA, _, _ := strings.Cut(a, ":")
		nameOfB, _, _ := strings.Cut(b, ":")
		return strings.Compare(nameOfA, nameOfB)
	})
	signed := strings.Join(names, ";")
	canonical := strings.Join([]string{
		request.Method, request.URL.EscapedPath(), "", strings.Join(headers, "\n") + "\n", signed, emptyBody,
	}, "\n")

	scope := moment[:8] + "/" + region + "/s3/aws4_request"
	digest := sha256.Sum256([]byte(canonical))
	toSign := "AWS4-HMAC-SHA256\n" + moment + "\n" + scope + "\n" + hex.EncodeToString(digest[:])
	key := []byte("AWS4" + credentials.secret)
	for _, part := range strings.Split(scope, "/") {
		key = hmacSHA256(key, part)
	}
	request.Header.Set("Authorization", "AWS4-HMAC-SHA256 Credential="+credentials.key+"/"+scope+
		",SignedHeaders="+signed+",Signature="+hex.EncodeToString(hmacSHA256(key, toSign)))
}

func hmacSHA256(key []byte, text string) []byte {
	hash := hmac.New(sha256.New, key)
	hash.Write([]byte(text))
	return hash.Sum(nil)
}
