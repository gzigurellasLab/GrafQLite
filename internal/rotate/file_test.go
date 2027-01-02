package rotate

import (
	"archive/zip"
	"bytes"
	"compress/gzip"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// contents returns the files of a directory with what they have.
func contents(t *testing.T, directory string) string {
	t.Helper()
	files, err := os.ReadDir(directory)
	if err != nil {
		t.Fatal(err)
	}
	var got strings.Builder
	for _, file := range files {
		content, err := os.ReadFile(filepath.Join(directory, file.Name()))
		if err != nil {
			t.Fatal(err)
		}
		switch filepath.Ext(file.Name()) {
		case ".gz":
			unpacked, err := gzip.NewReader(bytes.NewReader(content))
			if err != nil {
				t.Fatal(err)
			}
			content, _ = io.ReadAll(unpacked)
		case ".zip":
			archive, err := zip.NewReader(bytes.NewReader(content), int64(len(content)))
			if err != nil || len(archive.File) != 1 {
				t.Fatal(err, archive)
			}
			entry, err := archive.File[0].Open()
			if err != nil {
				t.Fatal(err)
			}
			content, _ = io.ReadAll(entry)
			content = append([]byte(archive.File[0].Name+":"), content...)
		}
		got.WriteString(file.Name() + "=" + strings.ReplaceAll(string(content), "\n", ";") + " ")
	}
	return got.String()
}

func TestFileStartsAgain(t *testing.T) {
	for _, test := range []struct {
		name, header, compression string
		want                      string
	}{
		{"log", "", "", "log=ee; log.01=dddddddddddd; log.02=bbbb;cccc; "},
		{"header", "h\n", "", "header=h;ee; header.01=h;dddddddddddd; header.02=h;cccc; "},
		{"gzip", "", "GZ", "gzip=ee; gzip.01.gz=dddddddddddd; gzip.02.gz=bbbb;cccc; "},
		{"zip", "", "zip", "zip=ee; zip.01.zip=zip:dddddddddddd; zip.02.zip=zip:bbbb;cccc; "},
		{"none", "", "NONE", "none=ee; none.01=dddddddddddd; none.02=bbbb;cccc; "},
	} {
		directory := t.TempDir()
		for range 2 { // also after the server has started again
			file := &File{Path: filepath.Join(directory, test.name), Limit: 10, Kept: 2, Header: test.header, Compression: test.compression}
			for _, entry := range []string{"aaaa\n", "bbbb\n", "cccc\n", "dddddddddddd\n", "ee\n"} {
				if _, err := file.Write([]byte(entry)); err != nil {
					t.Fatal(err)
				}
			}
			if err := file.Close(); err != nil {
				t.Fatal(err)
			}
		}
		if got := contents(t, directory); got != test.want {
			t.Errorf("files %q, want %q", got, test.want)
		}
	}
	directory := t.TempDir()
	endless := &File{Path: filepath.Join(directory, "endless"), Kept: 1}
	for range 100 {
		if _, err := endless.Write([]byte("aaaa\n")); err != nil {
			t.Fatal(err)
		}
	}
	_ = endless.Close()
	if got := contents(t, directory); len(got) != 509 {
		t.Errorf("without a limit: %q", got)
	}
}
