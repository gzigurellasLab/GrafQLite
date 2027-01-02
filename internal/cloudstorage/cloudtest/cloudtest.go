// Package cloudtest imitates cloud storage for tests.
package cloudtest

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
)

// Storage answers as Amazon S3 and Google Cloud Storage do, whose addresses
// begin with the name of a bucket, and as Azure for addresses with a container.
type Storage struct {
	// Refuse makes requests fail, if it is not nil.
	Refuse func(*http.Request) bool

	mu       sync.Mutex
	objects  map[string][]byte
	parts    map[string][]byte
	requests []string
}

var modified = time.Date(2027, 1, 31, 10, 20, 30, 0, time.UTC)

// Objects returns the objects by path, such as /bucket/folder/name.
func (s *Storage) Objects() map[string][]byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	return maps.Clone(s.objects)
}

// Requests returns the methods and the addresses of all requests.
func (s *Storage) Requests() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.requests)
}

// Parts returns how many parts are neither in an object nor removed.
func (s *Storage) Parts() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.parts)
}

func (s *Storage) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.objects == nil {
		s.objects, s.parts = map[string][]byte{}, map[string][]byte{}
	}
	s.requests = append(s.requests, r.Method+" "+r.URL.RequestURI())
	var body []byte
	if r.Body != nil {
		body, _ = io.ReadAll(r.Body)
	}
	if sum := sha256.Sum256(body); r.Header.Get("X-Amz-Content-Sha256") != "" && r.Header.Get("X-Amz-Content-Sha256") != hex.EncodeToString(sum[:]) {
		refuse(w, http.StatusBadRequest, "XAmzContentSHA256Mismatch")
		return
	}
	if s.Refuse != nil && s.Refuse(r) {
		refuse(w, http.StatusForbidden, "AccessDenied")
		return
	}
	path, query := r.URL.Path, r.URL.Query()
	part := path + "?" + query.Get("uploadId") + "&" + query.Get("partNumber") + query.Get("blockid")
	switch {
	case r.Method == http.MethodGet && (query.Has("list-type") || query.Get("comp") == "list"):
		s.list(w, strings.TrimSuffix(path, "/")+"/", query.Get("prefix"), query.Get("comp") == "list")
	case r.Method == http.MethodGet:
		data, found := s.objects[path]
		if !found {
			refuse(w, http.StatusNotFound, "NoSuchKey")
			return
		}
		http.ServeContent(w, r, "", modified, bytes.NewReader(data))
	case r.Method == http.MethodPost && query.Has("uploads"):
		_, _ = fmt.Fprintf(w, "<InitiateMultipartUploadResult><UploadId>up/%d</UploadId></InitiateMultipartUploadResult>", len(s.requests))
	case r.Method == http.MethodPut && (query.Has("partNumber") || query.Get("comp") == "block"):
		s.parts[part] = body
		w.Header().Set("ETag", fmt.Sprintf("%q", part))
		w.WriteHeader(http.StatusCreated)
	case r.Method == http.MethodPost && query.Has("uploadId"), r.Method == http.MethodPut && query.Get("comp") == "blocklist":
		s.join(w, path, body)
	case r.Method == http.MethodDelete && query.Has("uploadId"):
		maps.DeleteFunc(s.parts, func(name string, _ []byte) bool {
			return strings.HasPrefix(name, path+"?"+query.Get("uploadId")+"&")
		})
		w.WriteHeader(http.StatusNoContent)
	case r.Method == http.MethodDelete:
		delete(s.objects, path)
		w.WriteHeader(http.StatusNoContent)
	case r.Method == http.MethodPut:
		if _, exists := s.objects[path]; exists && (r.Header.Get("If-None-Match") == "*" || r.Header.Get("X-Goog-If-Generation-Match") == "0") {
			refuse(w, http.StatusPreconditionFailed, "PreconditionFailed")
			return
		}
		s.objects[path] = body
		w.WriteHeader(http.StatusCreated)
	default:
		refuse(w, http.StatusMethodNotAllowed, "MethodNotAllowed")
	}
}

func refuse(w http.ResponseWriter, status int, code string) {
	w.WriteHeader(status)
	_, _ = fmt.Fprintf(w, "<Error><Code>%s</Code></Error>", code)
}

func (s *Storage) list(w io.Writer, folder, prefix string, azure bool) {
	root := "ListBucketResult"
	if azure {
		root = "EnumerationResults"
	}
	_, _ = fmt.Fprintf(w, "<%s>", root)
	if azure {
		_, _ = fmt.Fprint(w, "<Blobs>")
	}
	for _, path := range slices.Sorted(maps.Keys(s.objects)) {
		name, inside := strings.CutPrefix(path, folder)
		if rest, listed := strings.CutPrefix(name, prefix); !inside || !listed || strings.Contains(rest, "/") {
			continue
		}
		size := len(s.objects[path])
		if azure {
			_, _ = fmt.Fprintf(w, "<Blob><Name>%s</Name><Properties><Last-Modified>%s</Last-Modified><Content-Length>%d</Content-Length></Properties></Blob>",
				name, modified.Format(http.TimeFormat), size)
		} else {
			_, _ = fmt.Fprintf(w, "<Contents><Key>%s</Key><LastModified>%s</LastModified><Size>%d</Size></Contents>", name, modified.Format(time.RFC3339), size)
		}
	}
	if azure {
		_, _ = fmt.Fprint(w, "</Blobs>")
	}
	_, _ = fmt.Fprintf(w, "</%s>", root)
}

// join makes an object of parts. Amazon S3 says 200 even if that fails.
func (s *Storage) join(w http.ResponseWriter, path string, body []byte) {
	var list struct {
		Part []struct {
			PartNumber int
			ETag       string
		}
		Latest []string
	}
	err := xml.Unmarshal(body, &list)
	names := list.Latest
	for i, name := range names {
		names[i] = path + "?&" + name
	}
	for _, part := range list.Part {
		names = append(names, strings.Trim(part.ETag, `"`))
	}
	var joined []byte
	for _, name := range names {
		if s.parts[name] == nil {
			err = fmt.Errorf("no part %s", name)
		}
		joined = append(joined, s.parts[name]...)
	}
	if err != nil || len(names) == 0 {
		_, _ = fmt.Fprint(w, "<Error><Code>InvalidPart</Code></Error>")
		return
	}
	for _, name := range names {
		delete(s.parts, name)
	}
	s.objects[path] = joined
	_, _ = fmt.Fprint(w, "<CompleteMultipartUploadResult></CompleteMultipartUploadResult>")
}
