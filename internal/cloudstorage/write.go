package cloudstorage

import (
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
)

// partSize is how much one request writes of a larger object. Amazon allows
// 5 GiB and Azure 4,000 MiB, and both 10,000 parts.
var partSize int64 = 256 << 20

const maxParts = 10_000

// Write writes an object. It never replaces another one, and nothing is there
// before it is complete.
func Write(ctx context.Context, uri string, file io.ReaderAt, size int64, options Options) error {
	named, err := parse(uri)
	if err != nil {
		return err
	}
	w := writer{options: options}
	client := http.Client{}
	if options.Client != nil {
		client = *options.Client
	}
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse } // it would read
	w.options.Client = &client
	whole := io.NewSectionReader(file, 0, size)
	switch {
	case strings.EqualFold(named.scheme, "gs"):
		// Google takes up to 5 TiB at once.
		return w.send(ctx, named, http.MethodPut, nil, whole, "X-Goog-If-Generation-Match", "0")
	case size > partSize && strings.EqualFold(named.scheme, "azb"):
		return w.writeBlocks(ctx, named, whole)
	case size > partSize:
		return w.writeParts(ctx, named, whole)
	case strings.EqualFold(named.scheme, "azb"):
		return w.send(ctx, named, http.MethodPut, nil, whole, "If-None-Match", "*", "X-Ms-Blob-Type", "BlockBlob")
	}
	return w.sendOnce(ctx, named, http.MethodPut, nil, whole)
}

// Remove removes an object.
func Remove(ctx context.Context, uri string, options Options) error {
	named, err := parse(uri)
	if err != nil {
		return err
	}
	return (writer{options: options}).send(ctx, named, http.MethodDelete, nil, nil)
}

type writer struct{ options Options }

// ask sends a request with pairs of headers, and returns the response.
func (w writer) ask(ctx context.Context, named object, method string, parameters map[string]string, body *io.SectionReader, headers ...string) (*http.Response, []byte, error) {
	named.method, named.query, named.body, named.headers = method, encodeQuery(parameters), body, headers
	response, err := get(ctx, named, w.options)
	if err != nil {
		return nil, nil, err
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	return response, answer, err
}

func (w writer) send(ctx context.Context, named object, method string, parameters map[string]string, body *io.SectionReader, headers ...string) error {
	_, _, err := w.ask(ctx, named, method, parameters, body, headers...)
	return err
}

// sendOnce completes an object at Amazon S3 if there is none. Not every service
// that speaks its language knows this condition.
func (w writer) sendOnce(ctx context.Context, named object, method string, parameters map[string]string, body *io.SectionReader) error {
	_, answer, err := w.ask(ctx, named, method, parameters, body, "If-None-Match", "*")
	if refused := (*refusal)(nil); errors.As(err, &refused) && refused.status == http.StatusNotImplemented {
		_, answer, err = w.ask(ctx, named, method, parameters, body)
	}
	var failure struct {
		XMLName xml.Name
		Code    string
	}
	// The answer to the last request of an object can begin well and then fail.
	if err == nil && xml.Unmarshal(answer, &failure) == nil && failure.XMLName.Local == "Error" {
		err = errors.New("the storage answers " + failure.Code)
	}
	return err
}

// parts calls a function with each part of a file, and its number from 1 on.
func parts(file *io.SectionReader, write func(number int, part *io.SectionReader) error) error {
	size := max(partSize, (file.Size()+maxParts-1)/maxParts)
	for number, offset := 1, int64(0); offset < file.Size(); number, offset = number+1, offset+size {
		if err := write(number, io.NewSectionReader(file, offset, min(size, file.Size()-offset))); err != nil {
			return err
		}
	}
	return nil
}

func (w writer) writeParts(ctx context.Context, named object, file *io.SectionReader) (err error) {
	_, answer, err := w.ask(ctx, named, http.MethodPost, map[string]string{"uploads": ""}, nil)
	if err != nil {
		return err
	}
	var upload struct{ UploadId string } //nolint:revive,staticcheck // the name in the answer
	if err := xml.Unmarshal(answer, &upload); err != nil || upload.UploadId == "" {
		return errors.New("the storage gave an unexpected answer")
	}
	defer func() {
		if err != nil {
			// The storage would keep the parts, and their price.
			_ = w.send(context.WithoutCancel(ctx), named, http.MethodDelete, map[string]string{"uploadId": upload.UploadId}, nil)
		}
	}()
	type part struct {
		PartNumber int
		ETag       string
	}
	var list struct {
		XMLName xml.Name `xml:"CompleteMultipartUpload"`
		Part    []part
	}
	if err := parts(file, func(number int, body *io.SectionReader) error {
		response, _, err := w.ask(ctx, named, http.MethodPut, map[string]string{"uploadId": upload.UploadId, "partNumber": strconv.Itoa(number)}, body)
		if err != nil {
			return err
		}
		list.Part = append(list.Part, part{number, response.Header.Get("ETag")})
		return nil
	}); err != nil {
		return err
	}
	text, err := xml.Marshal(list)
	if err != nil {
		return err
	}
	return w.sendOnce(ctx, named, http.MethodPost, map[string]string{"uploadId": upload.UploadId}, sectionOf(text))
}

// writeBlocks writes an object at Azure, which forgets blocks without an object
// after a week.
func (w writer) writeBlocks(ctx context.Context, named object, file *io.SectionReader) error {
	var list struct {
		XMLName xml.Name `xml:"BlockList"`
		Latest  []string
	}
	if err := parts(file, func(number int, body *io.SectionReader) error {
		id := base64.StdEncoding.EncodeToString(fmt.Appendf(nil, "%06d", number))
		list.Latest = append(list.Latest, id)
		return w.send(ctx, named, http.MethodPut, map[string]string{"comp": "block", "blockid": id}, body)
	}); err != nil {
		return err
	}
	text, err := xml.Marshal(list)
	if err != nil {
		return err
	}
	return w.send(ctx, named, http.MethodPut, map[string]string{"comp": "blocklist"}, sectionOf(text), "If-None-Match", "*")
}

func sectionOf(data []byte) *io.SectionReader {
	return io.NewSectionReader(bytes.NewReader(data), 0, int64(len(data)))
}

// request returns a request about the object at an address.
func (o object) request(ctx context.Context, address string) (*http.Request, error) {
	request, err := http.NewRequestWithContext(ctx, cmp.Or(o.method, http.MethodGet), address, http.NoBody)
	if err != nil {
		return nil, err
	}
	if o.body != nil && o.body.Size() > 0 {
		request.ContentLength = o.body.Size()
		request.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(io.NewSectionReader(o.body, 0, o.body.Size())), nil }
		request.Body, _ = request.GetBody()
	}
	for i := 0; i < len(o.headers); i += 2 {
		request.Header.Set(o.headers[i], o.headers[i+1])
	}
	return request, nil
}
