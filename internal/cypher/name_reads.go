package cypher

import "fmt"

// nameRead is a label, relationship type or property key that a query refers
// to, with its byte offset in the text.
type nameRead struct {
	kind   nameKind
	name   string
	offset int
	// owner is the value that has the name, or nil when the syntax tells that
	// it is a node or a relationship.
	owner Expr
	use   *UseClause // of the part of the query, or nil if it has none
}

type nameKind int

const (
	undecidedName nameKind = iota // in a label expression that is still read
	labelName
	relationshipTypeName
	labelOrTypeName // of the owner, which is a node or a relationship
	propertyName
)

// readName records the name that ends before the current position.
func (p *parser) readName(kind nameKind, owner Expr) {
	last := p.toks[p.pos-1]
	p.names = append(p.names, nameRead{kind: kind, name: last.text, offset: last.start, owner: owner})
}

// decideNames gives a kind to the names of the label expression that starts at
// the mark, a former length of p.names.
func (p *parser) decideNames(mark int, kind nameKind, owner Expr) {
	for index := mark; index < len(p.names); index++ {
		if p.names[index].kind == undecidedName {
			p.names[index].kind, p.names[index].owner = kind, owner
		}
	}
}

// readIndexName records a property that is read as in n['name'].
func (p *parser) readIndexName(owner, index Expr) {
	literal, ok := index.(LitExpr)
	name, isText := literal.Val.(string)
	if !ok || !isText {
		return
	}
	at := p.pos - 1 // the ']'
	for at > 0 && p.toks[at].kind != tString {
		at--
	}
	p.names = append(p.names, nameRead{kind: propertyName, name: name, offset: p.toks[at].start, owner: owner})
}

// ownerTypes collects the types of the values that a query reads names of. The
// key is the expression in Go syntax.
type ownerTypes map[string]string

func ownerKey(owner Expr) string { return fmt.Sprintf("%#v", owner) }

// noteOwner keeps the type of a value that has properties or labels, when the
// caller of the analysis wants to know it.
func (s *semScope) noteOwner(owner Expr) {
	if s.owners == nil {
		return
	}
	if typ := inferStaticCypherType(s, owner); acceptsOnlyEntities(typ) {
		s.owners[ownerKey(owner)] = typ
	}
}

func acceptsOnlyEntities(typ string) bool {
	return typ == "NODE" || typ == "RELATIONSHIP" || typ == "NODE | RELATIONSHIP"
}
