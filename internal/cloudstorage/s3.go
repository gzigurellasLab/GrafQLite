package cloudstorage

import (
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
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
func newS3Request(ctx context.Context, named object, region string, options Options) (*http.Request, error) {
	profile := loadAWSProfile()
	region = cmp.Or(region, profile.region())
	address, err := s3Address(named, profile, region)
	if err != nil {
		return nil, err
	}
	address.RawQuery = named.query
	request, err := named.request(ctx, address.String())
	if err != nil {
		return nil, err
	}
	credentials := awsCredentials{key: options.Key, secret: options.Secret}
	if credentials.key == "" {
		if credentials, err = findAWSCredentials(ctx, profile); err != nil {
			return nil, fmt.Errorf("credentials of Amazon S3: %w", err)
		}
	}
	if credentials.key != "" {
		hash, err := hashOf(named.body)
		if err != nil {
			return nil, err
		}
		signS3(request, credentials, region, time.Now(), hash)
	}
	return request, nil
}

// s3Address returns the address of an object at Amazon, or at the endpoint
// that the environment names instead, such as a server of MinIO.
func s3Address(named object, profile awsProfile, region string) (*url.URL, error) {
	if endpoint := profile.endpoint(); endpoint != "" {
		return addressAt(endpoint, named.bucket+"/"+named.key)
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
	return addressAt("https://"+host, path)
}

const emptyHash = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"

func hashOf(body *io.SectionReader) (string, error) {
	if body == nil {
		return emptyHash, nil
	}
	hash := sha256.New()
	_, err := io.Copy(hash, io.NewSectionReader(body, 0, body.Size()))
	return hex.EncodeToString(hash.Sum(nil)), err
}

// signS3 signs a request with version 4 of the signatures of Amazon. The query
// must be in the order of its names, and the hash is the one of the body.
func signS3(request *http.Request, credentials awsCredentials, region string, now time.Time, hash string) {
	moment := now.UTC().Format("20060102T150405Z")
	request.Header.Set("X-Amz-Content-Sha256", hash)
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
		request.Method, request.URL.EscapedPath(), request.URL.RawQuery, strings.Join(headers, "\n") + "\n", signed, hash,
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
