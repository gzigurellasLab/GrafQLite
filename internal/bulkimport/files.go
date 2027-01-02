package bulkimport

import (
	"archive/zip"
	"bufio"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/javaregex"
)

// SplitFiles returns the names in a list with commas. A comma inside braces, or
// in a name with quotes around it, is part of the name.
func SplitFiles(text string) []string {
	var files []string
	for text = strings.TrimSpace(text); text != ""; text = strings.TrimSpace(text) {
		var file string
		if quote := text[:1]; quote == "'" || quote == `"` {
			if quoted, rest, found := strings.Cut(text[1:], quote); found && (rest == "" || rest[0] == ',') {
				files, text = append(files, quoted), strings.TrimPrefix(rest, ",")
				continue
			}
		}
		end, depth := len(text), 0
		for i, c := range text {
			switch {
			case c == '{':
				depth++
			case c == '}' && depth > 0:
				depth--
			case c == ',' && depth == 0:
				end = i
			}
			if end == i {
				break
			}
		}
		file, text = strings.TrimSpace(text[:end]), strings.TrimPrefix(text[end:], ",")
		if file != "" {
			files = append(files, file)
		}
	}
	return files
}

// expand replaces each pattern by the files that it matches.
func (o *Options) expand(files []string) ([]string, error) {
	var all []string
	for _, file := range files {
		if exists, err := isFile(file); err == nil && exists || o.PatternStyle == "none" {
			all = append(all, file)
			continue
		}
		pattern := file
		directory, name := path.Split(file)
		if o.PatternStyle == "glob" {
			pattern = globPattern(file)
			if special := strings.IndexAny(file, `*?[{\`); special >= 0 {
				directory = file[:strings.LastIndexByte(file[:special], '/')+1]
			}
		} else {
			// Only the name is a regular expression.
			pattern = literalPattern(directory) + "(?:" + name + ")"
		}
		found, err := matchingFiles(directory, pattern, o.PatternStyle == "glob")
		if err != nil {
			return nil, fmt.Errorf("the files %s: %w", file, err)
		}
		if len(found) == 0 {
			return nil, fmt.Errorf("no file has a name like %s", file)
		}
		all = append(all, found...)
	}
	return all, nil
}

// isFile reports whether a local file exists. An address is not one.
func isFile(name string) (bool, error) {
	if isAddress(name) {
		return false, nil
	}
	_, err := os.Stat(name)
	return err == nil, err
}

func isAddress(name string) bool {
	return strings.Contains(name, "://")
}

// matchingFiles returns the files in a directory, and maybe in those below it,
// whose whole path matches a regular expression. Numbers in names have the order
// of their values.
func matchingFiles(directory, pattern string, below bool) ([]string, error) {
	expression, err := javaregex.Compile(pattern)
	if err != nil {
		return nil, err
	}
	names, err := filesIn(directory, below)
	if err != nil {
		return nil, err
	}
	var found []string
	for _, name := range names {
		matches, err := expression.MatchWhole(name)
		if err != nil {
			return nil, err
		}
		if matches {
			found = append(found, name)
		}
	}
	slices.SortFunc(found, compareNames)
	return found, nil
}

// filesIn returns the files in a directory, which is a text with / at its end
// or an empty one.
func filesIn(directory string, below bool) ([]string, error) {
	if isAddress(directory) {
		return cypher.CloudFiles(context.Background(), directory)
	}
	root := directory
	if root == "" {
		root = "."
	}
	var names []string
	err := fs.WalkDir(os.DirFS(root), ".", func(name string, entry fs.DirEntry, err error) error {
		switch {
		case err != nil && name == "." && errors.Is(err, fs.ErrNotExist):
			return fs.SkipAll
		case err != nil:
			return err
		case !entry.IsDir():
			names = append(names, directory+name)
		case name != "." && !below:
			return fs.SkipDir
		}
		return nil
	})
	return names, err
}

// compareNames compares texts, and groups of digits in them by their value.
func compareNames(a, b string) int {
	for a != "" && b != "" {
		digitsA, digitsB := leadingDigits(a), leadingDigits(b)
		if digitsA == "" || digitsB == "" {
			if a[0] != b[0] {
				return int(a[0]) - int(b[0])
			}
			a, b = a[1:], b[1:]
			continue
		}
		numberA, numberB := strings.TrimLeft(digitsA, "0"), strings.TrimLeft(digitsB, "0")
		if len(numberA) != len(numberB) {
			return len(numberA) - len(numberB)
		}
		if order := strings.Compare(numberA, numberB); order != 0 {
			return order
		}
		a, b = a[len(digitsA):], b[len(digitsB):]
	}
	return len(a) - len(b)
}

func leadingDigits(text string) string {
	return text[:len(text)-len(strings.TrimLeft(text, "0123456789"))]
}

// literalPattern returns the regular expression that matches only this text.
func literalPattern(text string) string {
	var out strings.Builder
	for _, c := range text {
		if strings.ContainsRune(`\.+*?()|[]{}^$&-~#`, c) {
			out.WriteByte('\\')
		}
		out.WriteRune(c)
	}
	return out.String()
}

// globPattern returns the regular expression for a glob pattern. In it, * is a
// part of a name, ** can also have slashes, and ? is a character.
func globPattern(glob string) string {
	var out strings.Builder
	depth := 0
	for rest := glob; rest != ""; {
		switch c := rest[0]; {
		case strings.HasPrefix(rest, "**"):
			out.WriteString(".*")
			rest = rest[1:]
		case c == '*':
			out.WriteString("[^/]*")
		case c == '?':
			out.WriteString("[^/]")
		case c == '\\' && len(rest) > 1:
			rest = rest[1:]
			out.WriteString(literalPattern(rest[:1]))
		case c == '[' && strings.IndexByte(rest[1:], ']') > 0:
			end := strings.IndexByte(rest[1:], ']') + 1
			set := strings.ReplaceAll(rest[1:end], `\`, `\\`)
			if excluded, ok := strings.CutPrefix(set, "!"); ok {
				set = "^" + excluded
			}
			out.WriteString("[" + set + "]")
			rest = rest[end:]
		case c == '{' && strings.Contains(rest, "}"):
			depth++
			out.WriteString("(?:")
		case c == '}' && depth > 0:
			depth--
			out.WriteByte(')')
		case c == ',' && depth > 0:
			out.WriteByte('|')
		case c < 0x80:
			out.WriteString(literalPattern(rest[:1]))
		default:
			out.WriteByte(c) // a part of a character
		}
		rest = rest[1:]
	}
	return out.String()
}

// open returns the text of a file, which can be compressed or in cloud storage.
func open(name string) (io.ReadCloser, error) {
	source, err := openRaw(name)
	if err != nil {
		return nil, err
	}
	buffered := bufio.NewReaderSize(source, 1<<20)
	begin, err := buffered.Peek(4)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, errors.Join(fmt.Errorf("%s: %w", name, err), source.Close())
	}
	var content io.Reader = buffered
	closers := []io.Closer{source}
	switch {
	case strings.HasPrefix(string(begin), "\x1f\x8b"):
		content, err = gzip.NewReader(buffered)
	case string(begin) == "PK\x03\x04":
		var file io.ReadCloser
		if file, err = openZip(source, buffered); err == nil {
			content, closers = file, append([]io.Closer{file}, closers...)
		}
	default:
		err = nil
	}
	if err != nil {
		return nil, errors.Join(fmt.Errorf("%s: %w", name, err), source.Close())
	}
	return &openFile{content, closers}, nil
}

// openRaw opens a local file or one in cloud storage.
func openRaw(name string) (io.ReadCloser, error) {
	if !isAddress(name) {
		return os.Open(name)
	}
	source, err := cypher.OpenSeed(context.Background(), name, cypher.SeedOptions{})
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	return source, nil
}

// openZip opens the only file in an archive. As the list of files is at the end
// of an archive, one that is not a local file is copied to one.
func openZip(source io.Closer, content io.Reader) (io.ReadCloser, error) {
	archive, local := source.(*os.File)
	if !local {
		copied, err := os.CreateTemp("", "gql-import-*.zip")
		if err != nil {
			return nil, err
		}
		_ = os.Remove(filepath.Clean(copied.Name())) // it exists until it is closed
		if _, err := io.Copy(copied, content); err != nil {
			return nil, errors.Join(err, copied.Close())
		}
		archive = copied
	}
	file, err := onlyFile(archive)
	if local {
		return file, err
	}
	if err != nil {
		return nil, errors.Join(err, archive.Close())
	}
	return &openFile{file, []io.Closer{file, archive}}, nil
}

func onlyFile(archive *os.File) (io.ReadCloser, error) {
	information, err := archive.Stat()
	if err != nil {
		return nil, err
	}
	list, err := zip.NewReader(archive, information.Size())
	if err != nil {
		return nil, err
	}
	files := slices.DeleteFunc(slices.Clone(list.File), func(file *zip.File) bool { return file.FileInfo().IsDir() })
	if len(files) != 1 {
		return nil, fmt.Errorf("the archive has %d files, not one", len(files))
	}
	return files[0].Open()
}

// openFile is a text with all that must be closed after it.
type openFile struct {
	io.Reader
	closers []io.Closer
}

func (f *openFile) Close() error {
	var errs []error
	for _, closer := range f.closers {
		errs = append(errs, closer.Close())
	}
	return errors.Join(errs...)
}
