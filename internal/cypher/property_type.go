package cypher

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
)

// propertyType is one alternative of the type that a constraint requires.
type propertyType struct {
	name string
	// elements are the alternatives for the elements of a LIST.
	elements []propertyType
	// coordinate and dimension belong to a VECTOR that defines them.
	coordinate, dimension string
	notNull               bool
}

func (t propertyType) String() string {
	text := t.name
	if t.name == "LIST" {
		text += "<" + typeText(t.elements) + ">"
	}
	if t.coordinate != "" {
		text += "<" + t.coordinate + " NOT NULL>"
	}
	if t.dimension != "" {
		text += "(" + t.dimension + ")"
	}
	if t.notNull {
		text += " NOT NULL"
	}
	return text
}

func typeText(alternatives []propertyType) string {
	texts := make([]string, len(alternatives))
	for i, alternative := range alternatives {
		texts[i] = alternative.String()
	}
	return strings.Join(texts, " | ")
}

// typeOrder is the order in which Neo4j writes the alternatives. A property can
// have the types up to VECTOR, and lists of them.
var typeOrder = []string{
	"BOOLEAN", "STRING", "UUID", "INTEGER8", "INTEGER16", "INTEGER32", "INTEGER", "FLOAT32", "FLOAT", "DATE", "LOCAL TIME",
	"ZONED TIME", "LOCAL DATETIME", "ZONED DATETIME", "DURATION", "POINT", "VECTOR",
	"NODE", "RELATIONSHIP", "MAP", "LIST", "PATH", "PROPERTY VALUE", "ANY", "NOTHING", "NULL",
}

func compareTypes(a, b propertyType) int {
	dimension := func(t propertyType) int { n, _ := strconv.Atoi(t.dimension); return n }
	return cmp.Or(
		cmp.Compare(slices.Index(typeOrder, a.name), slices.Index(typeOrder, b.name)),
		slices.CompareFunc(a.elements, b.elements, compareTypes),
		cmp.Compare(slices.Index(typeOrder, a.coordinate), slices.Index(typeOrder, b.coordinate)),
		cmp.Compare(dimension(a), dimension(b)),
		strings.Compare(a.String(), b.String()),
	)
}

func isPropertyType(name string) bool {
	return slices.Index(typeOrder, name) <= slices.Index(typeOrder, "VECTOR")
}

// normalizeType orders the alternatives and leaves out those without effect.
func normalizeType(alternatives []propertyType) []propertyType {
	slices.SortFunc(alternatives, compareTypes)
	alternatives = slices.CompactFunc(alternatives, func(a, b propertyType) bool { return compareTypes(a, b) == 0 })
	some := slices.DeleteFunc(slices.Clone(alternatives), func(t propertyType) bool { return t.name == "NOTHING" || t.name == "NULL" })
	if len(some) == 0 {
		return alternatives
	}
	return some
}

// invalidPropertyType reports whether a constraint cannot require the type, and
// the reason if there is one to tell, as a text and as a status.
func invalidPropertyType(alternatives []propertyType) (reason string, status *gqlstatus.Status, invalid bool) {
	for _, t := range alternatives {
		dimension, _ := strconv.Atoi(t.dimension)
		switch {
		case t.notNull || !isPropertyType(t.name) && t.name != "LIST":
			return "", nil, true
		case t.name == "VECTOR" && (t.coordinate == "" || t.dimension == ""):
			return " Property type constraints for vectors need to define both coordinate type and dimension.", gqlstatus.New("22NBA"), true
		case t.name == "VECTOR" && (dimension < 1 || dimension > 4096):
			return " The dimension of property type constraints for vectors needs to be between 1 and 4096.",
				gqlstatus.New("42N31", "DIMENSION", "INTEGER NOT NULL", 1, 4096, t.dimension), true
		case t.name != "LIST":
			continue
		}
		element := t.elements[0]
		switch {
		case len(t.elements) > 1 && mixesNullability(t.elements):
			return "", nil, true
		case len(t.elements) > 1:
			return " Lists cannot have a union of types as an inner type.", gqlstatus.New("22NB9", "a union of types"), true
		case element.name == "LIST":
			return " Lists cannot have lists as an inner type.", gqlstatus.New("22NB9", "a list"), true
		case element.name == "VECTOR":
			return " Lists cannot have a vector as an inner type.", gqlstatus.New("22NB9", "a vector"), true
		case !element.notNull:
			return " Lists cannot have nullable inner types.", gqlstatus.New("22NB9", "a nullable type"), true
		case !isPropertyType(element.name):
			return "", nil, true
		}
	}
	return "", nil, false
}

// checkPropertyType returns the error for a type that the constraint cannot
// require. The alternatives are without what only GrafQLite allows.
func checkPropertyType(at sourceOffset, constraint, text string, alternatives []propertyType) error {
	reason, status, invalid := invalidPropertyType(alternatives)
	if !invalid {
		return nil
	}
	return &placedError{
		place: place{offset: int(at) - 1}, status: "50N11", statusArgs: []any{constraint},
		code: "22N90", args: []any{text}, reason: status,
		message: fmt.Sprintf("Failed to create %s: Invalid property type `%s`.%s", constraint, text, reason),
	}
}

var typeNames = map[string]string{
	"BOOL": "BOOLEAN", "BOOLEAN": "BOOLEAN", "VARCHAR": "STRING", "STRING": "STRING", "INT": "INTEGER", "INTEGER": "INTEGER",
	"FLOAT": "FLOAT", "DATE": "DATE", "DURATION": "DURATION", "POINT": "POINT", "MAP": "MAP", "NODE": "NODE", "VERTEX": "NODE",
	"RELATIONSHIP": "RELATIONSHIP", "EDGE": "RELATIONSHIP", "PATH": "PATH", "PATHS": "PATH", "NOTHING": "NOTHING", "NULL": "NULL",
	"INT64": "INTEGER", "INTEGER64": "INTEGER", "FLOAT64": "FLOAT", "UUID": "UUID", "VECTOR": "VECTOR",
	"DATETIME": "ZONED DATETIME", // an extension of GrafQLite
}

// The words that start a type of more than one word.
var compoundTypes = map[string]bool{
	"ANY": true, "ARRAY": true, "LIST": true, "LOCAL": true, "PROPERTY": true, "SIGNED": true, "TIME": true, "TIMESTAMP": true, "ZONED": true,
}

const (
	afterType       = "'!', 'ARRAY', 'LIST', 'NOT NULL', 'OPTIONS', '|' or <EOF>"
	afterValueType  = "" // the caller has the error for the next token
	afterListedType = "'!', '>', 'ARRAY', 'LIST', 'NOT NULL' or '|'"
)

// atType reports whether a type starts at the offset. As an extension, Cypher 5
// has the types of Cypher 25 too.
func (p *parser) atType(offset int) bool {
	t := p.peekN(offset)
	if t.kind != tIdent && t.kind != tKeyword || t.quoted {
		return false
	}
	word := strings.ToUpper(t.text)
	return typeNames[word] != "" || compoundTypes[word] && (word != "PROPERTY" || p.wordAt(offset+1, "value"))
}

func (p *parser) unexpectedType() *versionedError {
	return &versionedError{
		p.unexpected("'ARRAY', 'LIST', 'ANY', 'BOOL', 'BOOLEAN', 'DATE', 'DURATION', 'EDGE', 'FLOAT', 'INT', 'INTEGER', 'LOCAL', 'MAP', 'NODE', 'NOTHING', 'NULL', 'PATH', 'PATHS', 'POINT', 'RELATIONSHIP', 'SIGNED', 'STRING', 'TIME', 'TIMESTAMP', 'PROPERTY VALUE', 'VARCHAR', 'VERTEX' or 'ZONED'"),
		p.unexpected("'ANY', 'ARRAY', 'BOOL', 'BOOLEAN', 'DATE', 'DURATION', 'EDGE', 'FLOAT', 'FLOAT64', 'INT', 'INT64', 'INTEGER', 'INTEGER64', 'LIST', 'LOCAL', 'MAP', 'NODE', 'NOTHING', 'NULL', 'PATH', 'PATHS', 'POINT', 'RELATIONSHIP', 'SIGNED', 'STRING', 'TIME', 'TIMESTAMP', 'UUID', 'PROPERTY VALUE', 'VARCHAR', 'VECTOR', 'VERTEX' or 'ZONED'"),
	}
}

// parsePropertyType reads the type of a constraint, with all its alternatives.
// The expected text is for a token that can neither end nor continue the type.
func (p *parser) parsePropertyType(expected string) ([]propertyType, error) {
	depth := p.depth
	defer p.restoreDepth(depth)
	p.deepen()
	start := p.sourceOffset(p.pos)
	var alternatives []propertyType
	for {
		if !p.atType(0) {
			return nil, p.unexpectedType()
		}
		next, err := p.parseSingleType(expected)
		if err != nil {
			return nil, err
		}
		alternatives = append(alternatives, next...)
		if p.inTypePredicate && mixesNullability(alternatives) {
			return nil, errorAt(start, "42N63", nil, "All types in a Closed Dynamic Union must be nullable, or be appended with `NOT NULL`")
		}
		if !p.at(tPipe) {
			return normalizeType(alternatives), nil
		}
		if !p.atType(1) {
			if expected == afterValueType {
				return normalizeType(alternatives), nil
			}
			return nil, p.unexpected(expected)
		}
		p.pos++
	}
}

// mixesNullability reports whether some alternatives accept null and some do
// not. NOTHING goes with both.
func mixesNullability(alternatives []propertyType) bool {
	accepting := func(t propertyType) bool { return !t.notNull && t.name != "NOTHING" }
	return slices.ContainsFunc(alternatives, accepting) &&
		slices.ContainsFunc(alternatives, func(t propertyType) bool { return t.notNull })
}

// parseSingleType reads a type without | outside of brackets. ANY<...> has
// several alternatives nevertheless.
func (p *parser) parseSingleType(expected string) ([]propertyType, error) {
	alternatives, err := p.parseNamedType(expected)
	if err != nil {
		return nil, err
	}
	for {
		switch {
		case p.at(tBang) || p.wordAt(0, "not") && p.wordAt(1, "null"):
			if len(alternatives) > 1 {
				return nil, errorAt(p.sourceOffset(p.pos), "42I33", nil, "Closed Dynamic Union Types can not be appended with `NOT NULL`, specify `NOT NULL` on all inner types instead.")
			}
			if alternatives[0].notNull {
				if expected == afterValueType {
					return alternatives, nil
				}
				return nil, p.unexpected(expected)
			}
			if !p.takeWords("not", "null") {
				p.pos++
			}
			alternatives[0].notNull = true
		case p.takeWords("list") || p.takeWords("array"):
			p.deepen()
			alternatives = []propertyType{{name: "LIST", elements: alternatives}}
		default:
			return alternatives, nil
		}
	}
}

func (p *parser) parseNamedType(expected string) ([]propertyType, error) {
	word := strings.ToUpper(p.next().text)
	name := typeNames[word]
	switch word {
	case "LIST", "ARRAY":
		elements, err := p.parseTypeArgument()
		return []propertyType{{name: "LIST", elements: elements}}, err
	case "VECTOR":
		vector, err := p.parseVectorType(expected)
		return []propertyType{vector}, err
	case "ANY":
		inner := strings.ToUpper(p.peek().text)
		switch {
		case p.takeWords("property", "value"):
			name = "PROPERTY VALUE"
		case p.takeWords("node"), p.takeWords("vertex"), p.takeWords("relationship"), p.takeWords("edge"), p.takeWords("map"):
			name = typeNames[inner]
		default:
			name = "ANY"
			p.takeWords("value")
			if p.at(tLt) {
				return p.parseTypeArgument()
			}
		}
	case "PROPERTY":
		name = "PROPERTY VALUE"
		p.pos++ // VALUE
	case "SIGNED":
		if !p.takeWords("integer") {
			return nil, p.unexpected("'INTEGER'")
		}
		name = "INTEGER"
	case "LOCAL", "ZONED":
		switch {
		case p.takeWords("time"):
			name = word + " TIME"
		case p.takeWords("datetime"):
			name = word + " DATETIME"
		default:
			return nil, p.unexpected("'DATETIME' or 'TIME'")
		}
	case "TIME", "TIMESTAMP":
		zone := "LOCAL "
		if p.wordAt(0, "with") {
			zone = "ZONED "
		}
		if !p.takeWords("with") && !p.takeWords("without") {
			return nil, p.unexpected("'WITH' or 'WITHOUT'")
		}
		if !p.takeWords("timezone") && !p.takeWords("time", "zone") {
			return nil, p.unexpected("'TIMEZONE' or 'TIME ZONE'")
		}
		name = zone + strings.Replace(word, "STAMP", "", 1)
		if word == "TIMESTAMP" {
			name = zone + "DATETIME"
		}
	}
	return []propertyType{{name: name}}, nil
}

func (p *parser) parseTypeArgument() ([]propertyType, error) {
	if err := p.take(tLt, "'<'"); err != nil {
		return nil, err
	}
	argument, err := p.parsePropertyType(afterListedType)
	if err != nil {
		return nil, err
	}
	return argument, p.take(tGt, afterListedType)
}

// parseVectorType reads <coordinate>(dimension) or (dimension, coordinate)
// after VECTOR. Each part can be missing.
func (p *parser) parseVectorType(expected string) (propertyType, error) {
	if expected == afterValueType {
		start := p.pos
		vector, err := p.parseVectorType(afterType)
		var placed *placedError
		if errors.As(err, &placed) && placed.code == "51N26" {
			return vector, err
		}
		if err != nil { // the '<' or '(' is not part of the type
			p.pos = start
			return propertyType{name: "VECTOR"}, nil
		}
		return vector, nil
	}
	vector := propertyType{name: "VECTOR"}
	if p.at(tLt) {
		if err := p.unsupportedCoordinateType(p.pos + 1); err != nil {
			return vector, err
		}
	}
	invalid := p.unexpected("'!', '(', '<', " + strings.TrimPrefix(expected, "'!', "))
	var valid bool
	if p.at(tLt) {
		p.pos++
		if vector.coordinate, valid = p.takeCoordinateType(); !valid || !p.at(tGt) {
			return vector, invalid
		}
		p.pos++
	}
	if !p.at(tLParen) {
		return vector, nil
	}
	p.pos++
	if p.at(tMinus) {
		vector.dimension = "-"
		p.pos++
	}
	number := p.next()
	if _, err := strconv.Atoi(number.text); number.kind != tNumber || err != nil {
		return vector, invalid
	}
	vector.dimension += number.text
	if p.at(tComma) && vector.coordinate == "" {
		p.pos++
		if vector.coordinate, valid = p.takeCoordinateType(); !valid {
			return vector, invalid
		}
	}
	if !p.at(tRParen) {
		return vector, invalid
	}
	p.pos++
	return vector, nil
}

// unsupportedCoordinateType is the error for a type at the position that Neo4j
// knows and does not support.
func (p *parser) unsupportedCoordinateType(position int) error {
	if word := strings.ToUpper(p.toks[position].text); word != "FLOAT16" && word != "BFLOAT16" {
		return nil
	}
	const types = "FLOAT16 and BFLOAT16 coordinate types"
	return errorAt(p.sourceOffset(position), "51N26", []any{types, types}, "The "+types+" are not supported.")
}

// parseCoordinateType reads the third argument of vector().
func (p *parser) parseCoordinateType() (Expr, error) {
	start := p.pos
	if err := p.unsupportedCoordinateType(start); err != nil {
		return nil, err
	}
	name, valid := p.takeCoordinateType()
	if !valid || !p.at(tRParen) {
		return nil, errorAt(p.sourceOffset(start), "42I53", []any{p.toks[start].text},
			"Invalid vector inner type, expected INTEGER64, INTEGER32, INTEGER16, INTEGER8, FLOAT64, FLOAT32, FLOAT16 or BFLOAT16")
	}
	if name == "INTEGER" || name == "FLOAT" {
		name += "64"
	}
	return LitExpr{Val: name}, nil
}

func (p *parser) takeCoordinateType() (name string, valid bool) {
	word := strings.ToUpper(p.next().text)
	if word == "SIGNED" {
		if !p.wordAt(0, "integer") {
			return "", false
		}
		word = strings.ToUpper(p.next().text)
	}
	switch word {
	case "INT8", "INT16", "INT32":
		word = strings.Replace(word, "INT", "INTEGER", 1)
	case "INTEGER8", "INTEGER16", "INTEGER32", "FLOAT32":
	default:
		word = typeNames[word]
		if word != "INTEGER" && word != "FLOAT" {
			return "", false
		}
	}
	if p.at(tBang) {
		p.pos++
	} else {
		p.takeWords("not", "null")
	}
	return word, true
}

// takePropertyType reads the type and checks that a constraint can require it.
func (p *parser) takePropertyType(c *SchemaCommand) error {
	at := p.sourceOffset(p.pos)
	alternatives, err := p.parsePropertyType(afterType)
	if err != nil {
		return err
	}
	if len(alternatives) == 1 && alternatives[0].name == "PROPERTY VALUE" {
		alternatives[0].name = "ANY"
	}
	c.PropertyType = typeText(alternatives)
	c.propertyType = checkPropertyType(at, c.Subject("", true), c.PropertyType, withExtensions(alternatives))
	return nil
}

// withExtensions leaves out what a constraint can require in GrafQLite only: a
// single type with NOT NULL, which also requires the property, and ANY.
func withExtensions(alternatives []propertyType) []propertyType {
	if len(alternatives) != 1 {
		return alternatives
	}
	single := alternatives[0]
	single.notNull = false
	if single.name == "ANY" {
		return nil
	}
	return []propertyType{single}
}
