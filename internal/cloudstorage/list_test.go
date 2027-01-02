package cloudstorage

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

// The signature is the one of the example "GET Bucket (List Objects)" in the
// documentation of Amazon S3.
func TestSignedRequestWithAQuery(t *testing.T) {
	request, err := http.NewRequest(http.MethodGet, "https://examplebucket.s3.amazonaws.com/?max-keys=2&prefix=J", nil)
	if err != nil {
		t.Fatal(err)
	}
	signS3(request, awsCredentials{key: "AKIAIOSFODNN7EXAMPLE", secret: "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY"},
		"us-east-1", time.Date(2013, 5, 24, 0, 0, 0, 0, time.UTC), emptyHash)
	const want = "34b48302e7b5fa45bde8084f4b7868a86f0a534bc59db6670ed5711ef69dc6f7"
	if got := request.Header.Get("Authorization"); !strings.HasSuffix(got, "Signature="+want) {
		t.Errorf("authorization %s, want %s", got, want)
	}
}

type fakeStorage func(address string) (answer string)

func (f fakeStorage) RoundTrip(request *http.Request) (*http.Response, error) {
	answer := f(request.URL.String())
	response := &http.Response{StatusCode: http.StatusOK, Status: "200 OK", Header: http.Header{}, Body: io.NopCloser(strings.NewReader(answer)), Request: request}
	if answer == "" {
		response.StatusCode, response.Status = http.StatusNotFound, "404 Not Found"
	}
	return response, nil
}

// TestList reads folders in two parts.
func TestList(t *testing.T) {
	withoutCredentials(t)
	t.Setenv("AWS_REGION", "eu-west-1")
	s3Part := func(name, next string) string {
		return fmt.Sprintf(`<?xml version="1.0"?><ListBucketResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/">
			<Contents><Key>%s</Key><LastModified>2027-01-31T10:20:30.000Z</LastModified></Contents>
			<CommonPrefixes><Prefix>my backups/old/</Prefix></CommonPrefixes>
			<IsTruncated>%t</IsTruncated><NextContinuationToken>%s</NextContinuationToken></ListBucketResult>`, name, next != "", next)
	}
	azurePart := func(name, next string) string {
		return fmt.Sprintf("\ufeff"+`<?xml version="1.0" encoding="utf-8"?><EnumerationResults><Blobs>
			<Blob><Name>%s</Name><Properties><Last-Modified>Sun, 31 Jan 2027 10:20:30 GMT</Last-Modified></Properties></Blob>
			<BlobPrefix><Name>my backups/old/</Name></BlobPrefix></Blobs><NextMarker>%s</NextMarker></EnumerationResults>`, name, next)
	}
	const s3Query = "delimiter=%2F&list-type=2&prefix=my%20backups%2F"
	answers := map[string]string{
		"https://films.s3.eu-west-1.amazonaws.com/?" + s3Query:                                                                    s3Part("my backups/", "a+/="),
		"https://films.s3.eu-west-1.amazonaws.com/?continuation-token=a%2B%2F%3D&" + s3Query:                                      s3Part("my backups/a b.backup", ""),
		"https://films.s3.eu-west-1.amazonaws.com/?delimiter=%2F&list-type=2&prefix=":                                             s3Part("top.backup", ""),
		"https://storage.googleapis.com/films/?" + s3Query:                                                                        s3Part("my backups/a b.backup", ""),
		"https://films.blob.core.windows.net/store?comp=list&delimiter=%2F&prefix=my%20backups%2F&restype=container":              azurePart("my backups/", "2!x"),
		"https://films.blob.core.windows.net/store?comp=list&delimiter=%2F&marker=2%21x&prefix=my%20backups%2F&restype=container": azurePart("my backups/a b.backup", ""),
	}
	options := Options{Client: &http.Client{Transport: fakeStorage(func(address string) string {
		if answers[address] == "" {
			t.Errorf("unexpected request %s", address)
		}
		return answers[address]
	})}}
	moment := time.Date(2027, 1, 31, 10, 20, 30, 0, time.UTC)
	for folder, want := range map[string]string{
		"s3://films/my backups/":        "s3://films/my%20backups/a%20b.backup",
		"s3://films/my backups":         "s3://films/my%20backups/a%20b.backup",
		"s3://films//my backups//":      "s3://films/my%20backups/a%20b.backup",
		"s3://films":                    "s3://films/top.backup",
		"gs://films/my%20backups/":      "gs://films/my%20backups/a%20b.backup",
		"azb://films/store/my backups/": "azb://films/store/my%20backups/a%20b.backup",
	} {
		got, err := List(context.Background(), folder, options)
		if err != nil || len(got) != 1 || got[0].URI != want || !got[0].Modified.Equal(moment) {
			t.Errorf("%s: %v, %v", folder, got, err)
		}
	}
	for folder, want := range map[string]string{"s3://": "no bucket", "azb://films/": "no container", "http://films/x/": "unknown protocol"} {
		if err := CheckFolder(folder); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", folder, err, want)
		}
	}
	missing := Options{Client: &http.Client{Transport: fakeStorage(func(string) string { return "" })}}
	if _, err := List(context.Background(), "s3://films/x/", missing); err == nil || err.Error() != "the storage answers 404 Not Found" {
		t.Errorf("missing bucket: %v", err)
	}
}
