package grafqlite_test

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// TestPublicAPI compares the exported declarations of this package with those
// that docs/compatibility/go-api.txt lists. From 1.0 a line of that file goes
// or changes only in a major version. UPDATE_GO_API=1 writes the file.
func TestPublicAPI(t *testing.T) {
	const listed = "../../docs/compatibility/go-api.txt"
	api := publicAPI(t)
	if os.Getenv("UPDATE_GO_API") != "" {
		if err := os.WriteFile(listed, []byte(api), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	content, err := os.ReadFile(listed)
	if err != nil {
		t.Fatal(err)
	}
	if string(content) == api {
		return
	}
	before, after := strings.Split(string(content), "\n"), strings.Split(api, "\n")
	for _, line := range before {
		if !slices.Contains(after, line) {
			t.Errorf("removed or changed: %s", line)
		}
	}
	for _, line := range after {
		if !slices.Contains(before, line) {
			t.Errorf("not listed: %s", line)
		}
	}
	t.Error("the public Go API differs from docs/compatibility/go-api.txt, see docs/compatibility/versioning-policy.md")
}

// publicAPI returns the exported declarations without comments, sorted.
func publicAPI(t *testing.T) string {
	t.Helper()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	var declarations []string
	positions := token.NewFileSet()
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(positions, name, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		ast.FileExports(file)
		for _, declaration := range file.Decls {
			switch declaration := declaration.(type) {
			case *ast.FuncDecl:
				if declaration.Recv != nil && !ast.IsExported(receiver(declaration.Recv.List[0].Type)) {
					continue
				}
				declaration.Body = nil
				declarations = append(declarations, source(t, declaration))
			case *ast.GenDecl:
				for _, spec := range declaration.Specs {
					if declaration.Tok != token.IMPORT {
						declarations = append(declarations, specLines(t, declaration.Tok, spec)...)
					}
				}
			}
		}
	}
	slices.Sort(declarations)
	return strings.Join(declarations, "\n") + "\n"
}

// receiver returns the name of the type that a method belongs to.
func receiver(typ ast.Expr) string {
	if pointer, ok := typ.(*ast.StarExpr); ok {
		typ = pointer.X
	}
	name, _ := typ.(*ast.Ident)
	return name.String()
}

// specLines returns a line for a type, a variable or a constant, and one for
// each field of a struct.
func specLines(t *testing.T, kind token.Token, spec ast.Spec) []string {
	declared, ok := spec.(*ast.TypeSpec)
	if !ok {
		return []string{kind.String() + " " + source(t, spec)}
	}
	structure, ok := declared.Type.(*ast.StructType)
	if !ok {
		return []string{"type " + source(t, declared)}
	}
	lines := []string{"type " + declared.Name.Name + " struct"}
	for _, field := range structure.Fields.List {
		text := " " + source(t, field.Type)
		if field.Tag != nil {
			text += " " + field.Tag.Value
		}
		if field.Names == nil {
			lines = append(lines, lines[0]+", "+strings.TrimSpace(text))
		}
		for _, name := range field.Names {
			lines = append(lines, lines[0]+", "+name.Name+text)
		}
	}
	return lines
}

// source prints a declaration without the empty lines of its file.
func source(t *testing.T, node ast.Node) string {
	t.Helper()
	var text bytes.Buffer
	if err := printer.Fprint(&text, token.NewFileSet(), node); err != nil {
		t.Fatal(err)
	}
	return text.String()
}
