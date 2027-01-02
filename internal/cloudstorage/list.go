package cloudstorage

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"
)

// Entry is an object in a folder.
type Entry struct {
	URI      string
	Modified time.Time
	Size     int64
}

// CheckFolder says what is wrong with the URI of a folder, if anything is.
func CheckFolder(uri string) error {
	_, _, err := parseFolder(uri)
	return err
}

// parseFolder returns where the objects of a folder are listed, and how their
// names begin.
func parseFolder(uri string) (where object, prefix string, err error) {
	scheme, path, _ := strings.Cut(uri, "://")
	path = strings.TrimRight(path, "/")
	if strings.EqualFold(scheme, "azb") && path != "" && !strings.Contains(path, "/") {
		return where, "", errors.New("no container")
	}
	// It is right if an object in it has a right name.
	if where, err = parse(scheme + "://" + path + "/x"); err != nil {
		return where, "", err
	}
	prefix = strings.TrimLeft(strings.TrimSuffix(where.key, "x"), "/")
	where.key = ""
	if strings.EqualFold(where.scheme, "azb") {
		where.key, prefix, _ = strings.Cut(prefix, "/") // the container
	}
	return where, prefix, nil
}

// maxList is the size of an answer, which has at most some thousand names.
const maxList = 64 << 20

// List returns the objects in a folder, without those in its folders.
func List(ctx context.Context, folder string, options Options) ([]Entry, error) {
	where, prefix, err := parseFolder(folder)
	if err != nil {
		return nil, err
	}
	azure := strings.EqualFold(where.scheme, "azb")
	parameters := map[string]string{"list-type": "2", "delimiter": "/", "prefix": prefix}
	if azure {
		parameters = map[string]string{"restype": "container", "comp": "list", "delimiter": "/", "prefix": prefix}
	}
	var entries []Entry
	for {
		where.query = encodeQuery(parameters)
		response, err := get(ctx, where, options)
		if err != nil {
			return nil, err
		}
		found, next, err := readList(response, azure)
		if err != nil {
			return nil, fmt.Errorf("the list of the storage: %w", err)
		}
		for name, entry := range found {
			if name == prefix || strings.HasSuffix(name, "/") {
				continue // the folder itself
			}
			if azure {
				name = where.key + "/" + name
			}
			entry.URI = where.scheme + "://" + where.bucket + "/" + escapePath(name)
			entries = append(entries, entry)
		}
		if next == "" {
			return entries, nil
		}
		if azure {
			parameters["marker"] = next
		} else {
			parameters["continuation-token"] = next
		}
	}
}

// readList returns the objects of an answer by name, without their addresses,
// and where the next answer begins.
func readList(response *http.Response, azure bool) (found map[string]Entry, next string, err error) {
	defer response.Body.Close()
	text, err := io.ReadAll(io.LimitReader(response.Body, maxList))
	if err != nil {
		return nil, "", err
	}
	text = bytes.TrimPrefix(text, []byte("\ufeff"))
	found = map[string]Entry{}
	if azure {
		var list struct {
			Blobs []struct {
				Name     string
				Modified string `xml:"Properties>Last-Modified"`
				Size     int64  `xml:"Properties>Content-Length"`
			} `xml:"Blobs>Blob"`
			NextMarker string
		}
		if err := xml.Unmarshal(text, &list); err != nil {
			return nil, "", err
		}
		for _, blob := range list.Blobs {
			modified, err := http.ParseTime(blob.Modified)
			if err != nil {
				return nil, "", err
			}
			found[blob.Name] = Entry{Modified: modified, Size: blob.Size}
		}
		return found, list.NextMarker, nil
	}
	var list struct {
		Contents []struct {
			Key          string
			LastModified time.Time
			Size         int64
		}
		IsTruncated           bool
		NextContinuationToken string
	}
	if err := xml.Unmarshal(text, &list); err != nil {
		return nil, "", err
	}
	for _, one := range list.Contents {
		found[one.Key] = Entry{Modified: one.LastModified, Size: one.Size}
	}
	if !list.IsTruncated {
		return found, "", nil
	}
	return found, list.NextContinuationToken, nil
}

// encodeQuery writes the parameters in the order that the signature needs.
func encodeQuery(parameters map[string]string) string {
	var parts []string
	for name, value := range parameters {
		parts = append(parts, name+"="+strings.ReplaceAll(escapePath(value), "/", "%2F"))
	}
	slices.Sort(parts)
	return strings.Join(parts, "&")
}
