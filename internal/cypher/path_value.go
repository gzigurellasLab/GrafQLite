package cypher

import (
	"slices"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// pathValue is the name that the constructor PATH [a, r, b] has as a call.
const pathValue = "__path"

// atPathValue tells whether the parser is after the word PATH of a constructor.
// A path has at least three elements, so path[0] is an element of a variable.
func (p *parser) atPathValue(word token) bool {
	if word.quoted || !p.at(tLBracket) || p.cypherVersion != "25" || !strings.EqualFold(word.text, "path") {
		return false
	}
	depth := 0
	for _, t := range p.toks[p.pos:] {
		switch t.kind {
		case tLBracket, tLBrace, tLParen:
			depth++
		case tRBracket, tRBrace, tRParen:
			if depth--; depth == 0 {
				return false
			}
		case tComma:
			if depth == 1 {
				return true
			}
		}
	}
	return false
}

// parsePathValue reads the elements after the word PATH.
func (p *parser) parsePathValue() (Expr, error) {
	start := p.pos - 1
	list, err := p.parseListOrComp()
	if err != nil {
		return nil, err
	}
	elements, ok := list.(ListExpr)
	if !ok {
		p.pos = start + 1
		return nil, p.unexpected("an expression")
	}
	return p.readExpression(start, start, CallExpr{Name: pathValue, Args: elements.Elems}), nil
}

// checkPathValue finds paths that are wrong whatever the values are.
func checkPathValue(s *semScope, call CallExpr) error {
	alternates := len(call.Args)%2 == 1 && len(call.Args) >= 3
	for i, element := range call.Args {
		if err := checkStaticType(s, element, "NODE", "RELATIONSHIP"); err != nil {
			return err
		}
		wanted := []string{"NODE", "RELATIONSHIP"}[i%2]
		alternates = alternates && (checkStaticType(s, element, wanted) == nil)
	}
	if !alternates {
		return &placedError{place: place{offset: -1}, about: call, fromStart: true, message: pathRule, code: "22G0Z"}
	}
	return nil
}

const pathRule = "A path must alternate between nodes and relationships, starting and ending with a node."

// newPath returns the path with these elements.
func newPath(elements []any) (any, error) {
	for i, element := range elements {
		var isNode bool
		switch element.(type) {
		case nil:
			return nil, describeError(argumentError("A path cannot have an element that is null."), "22G0Z", "22004")
		case *graph.Node:
			isNode = true
		case *graph.Relationship:
		default:
			return nil, wrongValueType(element, "NODE or RELATIONSHIP", "Type mismatch: expected a node or a relationship but was %s", ValueText(element))
		}
		if isNode != (i%2 == 0) {
			return nil, &describedError{argumentError(pathRule), gqlstatus.New("22G0Z")}
		}
		if i%2 == 0 && i > 0 {
			before, relationship, after := elements[i-2].(*graph.Node).ID, elements[i-1].(*graph.Relationship), element.(*graph.Node).ID
			if relationship.Start != before && relationship.End != before {
				return nil, notConnected(i - 2)
			}
			if relationship.Start+relationship.End-before != after {
				return nil, notConnected(i - 1)
			}
		}
	}
	return PathValue(elements), nil
}

// joinPaths returns the two paths as one. The last node of the first path must be
// the first node of the second one.
func joinPaths(a, b PathValue) (any, error) {
	if a[len(a)-1].(*graph.Node).ID != b[0].(*graph.Node).ID {
		return nil, notConnected(len(a) - 1)
	}
	return append(slices.Clip(a), b[1:]...), nil
}

// notConnected is the error for the element with this index and the next one.
func notConnected(index int) error {
	return describeError(argumentError("The elements at positions %d and %d of the path are not connected.", index, index+1), "22G0Z", "22NDA", index, index+1)
}
