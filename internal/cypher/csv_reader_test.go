package cypher

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func writeCSV(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "file.csv")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// The records and errors are those of Neo4j 2026.11.
func TestRecordsOfCSV(t *testing.T) {
	for _, tc := range []struct {
		content string
		records [][]any
		message string
	}{
		{"a,b\r\n1,2\r\n", [][]any{{"a", "b"}, {"1", "2"}}, ""},
		{"a,b\r1,2\r", [][]any{{"a", "b"}, {"1", "2"}}, ""},
		{"a,b\n\n1,2\n\n", [][]any{{"a", "b"}, {"1", "2"}}, ""},
		{"a,b\n1\n1,2,3\n", [][]any{{"a", "b"}, {"1"}, {"1", "2", "3"}}, ""},
		{"a,b\n\"\",\n", [][]any{{"a", "b"}, {"", nil}}, ""},
		{"a,b\n,\"\"\n", [][]any{{"a", "b"}, {nil, ""}}, ""},
		{"a,b\n \"x\" , y \n", [][]any{{"a", "b"}, {" \"x\" ", " y "}}, ""},
		{"a,b\n\"x\"z,y\n", nil, "Characters after an ending quote in a CSV field are not supported. See 'FILE' at position 8. This is read as `x\"z`."},
		{"a,b\nx\"y,\"z\n", nil, "Missing end quote at position 12 in 'FILE'."},
		{"a,b\n\"x\ny\",2\n3,4\n", [][]any{{"a", "b"}, {"x\ny", "2"}, {"3", "4"}}, ""},
		{"a,b\n\"x\r\ny\",2\n3,4\n", [][]any{{"a", "b"}, {"x\r\ny", "2"}, {"3", "4"}}, ""},
		{"a,b\nx\\\"y,2\n", [][]any{{"a", "b"}, {"x\\\"y", "2"}}, ""},
		{"a,b\n\"x\\\\\",2\n", [][]any{{"a", "b"}, {"x\\", "2"}}, ""},
		{"\xef\xbb\xbfa,b\n1,2\n", [][]any{{"a", "b"}, {"1", "2"}}, ""},
		{"", nil, ""},
		{"\n", nil, ""},
		{"\n\na,b\n1,2\n", [][]any{{"a", "b"}, {"1", "2"}}, ""},
		{"a,b\n\xc3\xa9,\xf0\x9f\x98\x80\n", [][]any{{"a", "b"}, {"é", "😀"}}, ""},
		{"a,b\n1,\"2\n", nil, "Missing end quote at position 10 in 'FILE'."},
		{"a,b\n1,2\n\x00,3\n", [][]any{{"a", "b"}, {"1", "2"}, {"\u0000", "3"}}, ""},
		{"a,b\n\"\"\"x\"\"\",1\n", [][]any{{"a", "b"}, {"\"x\"", "1"}}, ""},
		{"a,b\n\"a\"b\"c\",1\n", nil, "Characters after an ending quote in a CSV field are not supported. See 'FILE' at position 8. This is read as `a\"b`."},
		{"a,b\n\"x\"\"\n", nil, "Missing end quote at position 10 in 'FILE'."},
		{"a,\"b\\", [][]any{{"a", "b\\"}}, ""},
		{"a\n1\n\n2\n", [][]any{{"a"}, {"1"}, {"2"}}, ""},
		{"a\n\"\"\n1\n", [][]any{{"a"}, {""}, {"1"}}, ""},
		{"\xff\xfea\x00\n\x001\x00\n\x00", [][]any{{"a"}, {"1"}}, ""},
		{"a,b\r\n\r\n1,2\r\n", [][]any{{"a", "b"}, {"1", "2"}}, ""},
		{"a,b\n1,2\n\r\n3,4", [][]any{{"a", "b"}, {"1", "2"}, {"3", "4"}}, ""},
	} {
		path := writeCSV(t, tc.content)
		result, err := ExecParams(fixture(t), mustParse(t, "LOAD CSV FROM $file AS record RETURN record, linenumber()"), Params{"file": path})
		if tc.message != "" {
			if want := "cypher: " + strings.Replace(tc.message, "FILE", path, 1); err == nil || err.Error() != want {
				t.Errorf("%q: got %v, want %s", tc.content, err, want)
			}
			continue
		}
		if err != nil {
			t.Errorf("%q: %v", tc.content, err)
			continue
		}
		var records [][]any
		for i, row := range result.Rows {
			records = append(records, row[0].([]any))
			if row[1] != int64(i+1) { // empty lines do not count
				t.Errorf("%q: record %d has the line number %v", tc.content, i, row[1])
			}
		}
		if !reflect.DeepEqual(records, tc.records) {
			t.Errorf("%q: got %#v, want %#v", tc.content, records, tc.records)
		}
	}
}

func TestMapsOfCSV(t *testing.T) {
	path := writeCSV(t, "a,,b,a\n\"\",2,,4\n1\n")
	result, err := ExecParams(fixture(t), mustParse(t, "LOAD CSV WITH HEADERS FROM $file AS record RETURN record, linenumber()"), Params{"file": path})
	if err != nil {
		t.Fatal(err)
	}
	want := [][]any{
		{map[string]any{"a": "4", "": "2", "b": nil}, int64(2)},
		{map[string]any{"a": nil, "": nil, "b": nil}, int64(3)},
	}
	if !reflect.DeepEqual(result.Rows, want) {
		t.Errorf("got %#v, want %#v", result.Rows, want)
	}
}

func TestEncodingsOfCSV(t *testing.T) {
	for name, content := range map[string]string{
		"UTF-16BE": "\xfe\xff\x00a\x00,\xd8\x3d\xde\x00",
		"UTF-16LE": "\xff\xfea\x00,\x00\x3d\xd8\x00\xde",
		"UTF-32BE": "\x00\x00\xfe\xff\x00\x00\x00a\x00\x00\x00,\x00\x01\xf6\x00",
		"UTF-32LE": "\xff\xfe\x00\x00a\x00\x00\x00,\x00\x00\x00\x00\xf6\x01\x00",
		"UTF-8":    "\xef\xbb\xbfa,😀",
	} {
		record, err := newCSVReader(strings.NewReader(content), "", ',').Read()
		if err != nil || !reflect.DeepEqual(record, []any{"a", "😀"}) {
			t.Errorf("%s: got %#v, %v", name, record, err)
		}
	}
	for content, want := range map[string]string{
		"\xff":                             "\uFFFD",
		"\xfe\xff\x00a\x00":                "a\uFFFD",
		"\xfe\xff\xd8\x3d\x00a":            "\uFFFDa",
		"\xfe\xff\xd8\x3d":                 "\uFFFD",
		"\x00\x00\xfe\xff\xff\xff\xff\xff": "\uFFFD",
	} {
		record, err := newCSVReader(strings.NewReader(content), "", ',').Read()
		if err != nil || !reflect.DeepEqual(record, []any{want}) {
			t.Errorf("%q: got %q, %v", content, record, err)
		}
	}
}

func TestCSVReaderReturnsErrorsOfItsSource(t *testing.T) {
	for _, content := range []string{"", "a", `"a`, `"a"`, `"a""`, `"\`, "a,"} {
		reader := newCSVReader(&failingCSVReader{remaining: []byte(content)}, "", ',')
		if _, err := reader.Read(); err == nil || !strings.Contains(err.Error(), "CSV source read failed") {
			t.Errorf("%q: got the error %v", content, err)
		}
	}
}
