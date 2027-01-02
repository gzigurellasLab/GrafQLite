package cloudstorage

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/cloudstorage/cloudtest"
)

// The signature is the one of the example "PUT Object" in the documentation of
// Amazon S3.
func TestSignedRequestWithABody(t *testing.T) {
	request, err := http.NewRequest(http.MethodPut, "https://examplebucket.s3.amazonaws.com/test%24file.text", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Date", "Fri, 24 May 2013 00:00:00 GMT")
	request.Header.Set("X-Amz-Storage-Class", "REDUCED_REDUNDANCY")
	hash, err := hashOf(io.NewSectionReader(strings.NewReader("Welcome to Amazon S3."), 0, 21))
	if err != nil {
		t.Fatal(err)
	}
	signS3(request, awsCredentials{key: "AKIAIOSFODNN7EXAMPLE", secret: "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY"},
		"us-east-1", time.Date(2013, 5, 24, 0, 0, 0, 0, time.UTC), hash)
	const want = "98ad721746da40c64f1a55b78f14c238d841ea1380cd77a1b5971af0ece108bd"
	if got := request.Header.Get("Authorization"); !strings.HasSuffix(got, "Signature="+want) {
		t.Errorf("authorization %s, want %s", got, want)
	}
}

// inMemory sends all requests to a storage in this process.
type inMemory struct{ *cloudtest.Storage }

func (s inMemory) RoundTrip(request *http.Request) (*http.Response, error) {
	answer := httptest.NewRecorder()
	if request.ContentLength < 0 {
		answer.Code = http.StatusLengthRequired
	} else {
		if account, other := strings.CutSuffix(request.URL.Host, ".s3.eu-west-1.amazonaws.com"); other {
			request = request.Clone(request.Context())
			request.URL.Path = "/" + account + request.URL.Path
		}
		s.ServeHTTP(answer, request)
	}
	return answer.Result(), nil
}

func TestWrite(t *testing.T) {
	withoutCredentials(t)
	t.Setenv("AWS_REGION", "eu-west-1")
	t.Setenv("AWS_ACCESS_KEY_ID", "key")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "secret")
	defer func(size int64) { partSize = size }(partSize)
	partSize = 1000
	ctx := context.Background()
	for folder, path := range map[string]string{
		"s3://films/my backups": "/films/my backups/", "gs://films/my backups": "/films/my backups/", "azb://films/store/my backups": "/store/my backups/",
	} {
		storage := &cloudtest.Storage{}
		options := Options{Client: &http.Client{Transport: inMemory{storage}}}
		for name, size := range map[string]int{"empty": 0, "small": 1000, "large": 2500} {
			data := bytes.Repeat([]byte("0123456789"), size/10)
			for i := range data {
				data[i] += byte(i / 100)
			}
			if err := Write(ctx, folder+"/"+name, bytes.NewReader(data), int64(size), options); err != nil {
				t.Errorf("%s/%s: %v", folder, name, err)
				continue
			}
			if got := storage.Objects()[path+name]; !bytes.Equal(got, data) || got == nil {
				t.Errorf("%s/%s has %d bytes of %d", folder, name, len(got), size)
			}
			entries, err := List(ctx, folder, options)
			at := slices.IndexFunc(entries, func(entry Entry) bool { return strings.HasSuffix(entry.URI, "/"+name) })
			if err != nil || at < 0 || entries[at].Size != int64(size) {
				t.Fatalf("%s: %v, %v", folder, entries, err)
			}
			if size == 0 {
				continue
			}
			before := len(storage.Requests())
			file := At(ctx, entries[at], options)
			for _, offset := range []int{0, size / 2, size - 10} {
				part := make([]byte, 20)
				n, err := file.ReadAt(part, int64(offset))
				if want := data[offset:min(offset+20, size)]; !bytes.Equal(part[:n], want) || (err == io.EOF) != (len(want) < 20) || err != nil && err != io.EOF {
					t.Errorf("%s/%s at %d: %q, %v", folder, name, offset, part[:n], err)
				}
			}
			if asked := len(storage.Requests()) - before; asked != 1 {
				t.Errorf("%d requests for a small object", asked)
			}
		}
		if err := Write(ctx, folder+"/small", strings.NewReader("other"), 5, options); !errors.Is(err, fs.ErrExist) {
			t.Errorf("%s: the object was replaced: %v", folder, err)
		}
		// Nothing stays of an object that is not complete.
		storage.Refuse = func(request *http.Request) bool {
			return request.Method == http.MethodPut && (request.URL.Query().Get("partNumber") == "3" || request.URL.Query().Get("comp") == "blocklist")
		}
		if !strings.HasPrefix(folder, "gs") {
			if err := Write(ctx, folder+"/part", bytes.NewReader(make([]byte, 2500)), 2500, options); err == nil || !strings.Contains(err.Error(), "AccessDenied") {
				t.Errorf("%s: %v", folder, err)
			}
			if _, exists := storage.Objects()[path+"part"]; exists || strings.HasPrefix(folder, "s3") && storage.Parts() != 0 {
				t.Errorf("%s: %d parts stay", folder, storage.Parts())
			}
		}
		if err := Remove(ctx, folder+"/small", options); err != nil || storage.Objects()[path+"small"] != nil {
			t.Errorf("%s: the object is not removed: %v", folder, err)
		}
	}
}

// A range of a large object is not the whole object.
func TestReadPartsOfALargeObject(t *testing.T) {
	withoutCredentials(t)
	storage := &cloudtest.Storage{}
	options := Options{Client: &http.Client{Transport: inMemory{storage}}}
	data := bytes.Repeat([]byte("0123456789abcdef"), blockSize/4)
	ctx := context.Background()
	if err := Write(ctx, "gs://films/large", bytes.NewReader(data), int64(len(data)), options); err != nil {
		t.Fatal(err)
	}
	file := At(ctx, Entry{URI: "gs://films/large", Size: int64(len(data))}, options)
	part := make([]byte, 100)
	for _, offset := range []int{2*blockSize - 50, 2*blockSize - 51, len(data) - 100, 2*blockSize + 7} {
		if n, err := file.ReadAt(part, int64(offset)); n != 100 || err != nil || !bytes.Equal(part, data[offset:offset+100]) {
			t.Errorf("at %d: %q, %v", offset, part[:n], err)
		}
	}
	if asked := len(storage.Requests()); asked != 4 { // one to write, and three blocks
		t.Errorf("%d requests", asked)
	}
}
